package tui

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/tui/localization"
)

type viewMode int

const (
	viewBrowser viewMode = iota
	viewDashboard
	viewLogs
	viewSettings
	viewHelp

	viewModeCount = iota
)

// TUIModelConfig carries the narrow set of config fields the TUI Model reads.
type TUIModelConfig struct {
	DownloadExtrafanart bool
	Language            string
	MaxWorkers          int
	MoveFiles           bool
	NFOEnabled          *bool
}

type settingsSnapshot struct {
	DryRun              bool
	ForceUpdate         bool
	ForceRefresh        bool
	MoveFiles           bool
	ScrapeEnabled       bool
	DownloadEnabled     bool
	DownloadExtrafanart bool
	OrganizeEnabled     bool
	NFOEnabled          bool
	UpdateMode          bool
}

type manualSearchDeps struct {
	AddLog          func(level, message string)
	SortSvc         SortService
	OrganizeEnabled func() bool
	NFOEnabled      func() bool
	SetCurrentView  func(view viewMode)
	Width           func() int
	Height          func() int
}

type manualSearchModal struct {
	showing           bool
	input             textinput.Model
	scraperCheckboxes map[string]bool
	scraperList       []string
	cursor            int
	focusOnInput      bool
	deps              manualSearchDeps
}

type actressMergeDeps struct {
	AddLog      func(level, message string)
	ActressRepo func() database.ActressRepositoryInterface
	Width       func() int
	Height      func() int
}

type actressMergeModal struct {
	policy         string
	busy           bool
	showing        bool
	targetInput    textinput.Model
	sourceInput    textinput.Model
	focus          int
	step           string
	preview        *database.ActressMergePreview
	resolutions    map[string]string
	conflictCursor int
	result         *database.ActressMergeResult
	err            string
	mergeReqToken  uint64
	deps           actressMergeDeps //nolint:all
}

type folderPickerDeps struct {
	AddLog        func(level, message string)
	SetDestPath   func(path string)
	SetSourcePath func(path string)
	Width         func() int
	Height        func() int
}

type folderPickerModal struct {
	showing bool
	items   []folderItem
	cursor  int
	path    string
	mode    string
	deps    folderPickerDeps
}

type browserState struct {
	files         []fileItem
	selectedFiles map[string]bool
	matchResults  map[string]models.FileMatchInfo
	sourcePath    string
	destPath      string
	pathInput     textinput.Model
}

func newBrowserState() browserState {
	ti := textinput.New()
	ti.Placeholder = "Enter folder path..."
	ti.CharLimit = 256
	ti.Width = 50
	return browserState{
		files:         make([]fileItem, 0),
		selectedFiles: make(map[string]bool),
		matchResults:  make(map[string]models.FileMatchInfo),
		pathInput:     ti,
	}
}

func (bs *browserState) setSourcePath(path string) {
	bs.sourcePath = path
	bs.pathInput.SetValue(path)
}

func (bs *browserState) setDestPath(path string) {
	bs.destPath = path
}

func (bs *browserState) selectedCount() int {
	return len(bs.selectedFiles)
}

func (bs *browserState) toggleFileSelection(path string) {
	if bs.selectedFiles[path] {
		delete(bs.selectedFiles, path)
	} else {
		bs.selectedFiles[path] = true
	}
	for i := range bs.files {
		if bs.files[i].Path == path {
			bs.files[i].Selected = !bs.files[i].Selected
			break
		}
	}
}

func (bs *browserState) selectAll() {
	for i := range bs.files {
		bs.files[i].Selected = true
		bs.selectedFiles[bs.files[i].Path] = true
	}
}

func (bs *browserState) deselectAll() {
	for i := range bs.files {
		bs.files[i].Selected = false
	}
	bs.selectedFiles = make(map[string]bool)
}

type taskTracker struct {
	tasks              map[string]*taskState
	taskOrder          []string
	eventSub           SortEventSubscriber
	isProcessing       atomic.Bool
	processingComplete atomic.Bool
	completionTimeNano atomic.Int64
	totalFilesCount    int
}

func newTaskTracker() taskTracker {
	return taskTracker{
		tasks:     make(map[string]*taskState),
		taskOrder: make([]string, 0),
	}
}

func (tt *taskTracker) updateProgress(event SortEvent) {
	taskID := event.MovieID
	if taskID == "" {
		return
	}

	if _, exists := tt.tasks[taskID]; !exists {
		tt.taskOrder = append(tt.taskOrder, taskID)
	}

	tt.tasks = handleSortEvent(tt.tasks, event)
}

func (tt *taskTracker) startProcessing(totalFiles int) {
	tt.isProcessing.Store(true)
	tt.processingComplete.Store(false)
	tt.totalFilesCount = totalFiles
}

func (tt *taskTracker) finishProcessing() {
	tt.completionTimeNano.Store(time.Now().UnixNano())
	tt.processingComplete.Store(true)
	tt.isProcessing.Store(false)
}

func (tt *taskTracker) completionTime() time.Time {
	return time.Unix(0, tt.completionTimeNano.Load())
}

type logState struct {
	mu         sync.Mutex
	logs       []logEntry
	maxLogs    int
	autoScroll bool
	logScroll  int
}

func newLogState() *logState {
	return &logState{
		logs:       make([]logEntry, 0),
		maxLogs:    1000,
		autoScroll: true,
	}
}

func (ls *logState) add(entry logEntry) {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	ls.logs = append(ls.logs, entry)
	if len(ls.logs) > ls.maxLogs {
		ls.logs = ls.logs[len(ls.logs)-ls.maxLogs:]
	}
	if ls.autoScroll {
		ls.logScroll = len(ls.logs) - 1
	}
}

func (ls *logState) snapshot() ([]logEntry, int, bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	cp := make([]logEntry, len(ls.logs))
	copy(cp, ls.logs)
	return cp, ls.logScroll, ls.autoScroll
}

func (ls *logState) scrollUp() {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	if ls.logScroll > 0 {
		ls.logScroll--
	}
}

func (ls *logState) scrollDown() {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	maxScroll := len(ls.logs) - 10
	if maxScroll < 0 {
		maxScroll = 0
	}
	if ls.logScroll < maxScroll {
		ls.logScroll++
	}
}

func (ls *logState) scrollToTop() {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	ls.logScroll = 0
}

func (ls *logState) scrollToBottom() {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	maxScroll := len(ls.logs) - 10
	if maxScroll < 0 {
		maxScroll = 0
	}
	ls.logScroll = maxScroll
}

func (ls *logState) toggleAutoScroll() {
	ls.mu.Lock()
	defer ls.mu.Unlock()

	ls.autoScroll = !ls.autoScroll
}

// Model represents the TUI application state
type Model struct {
	modelCfg TUIModelConfig

	state *state

	viewMgr viewManager

	settingsMgr settingsManager

	linkMode organizer.LinkMode

	width  int
	height int

	browserState browserState

	processingCtl processingController
	browserCtl    browserController
	eventSub      eventSubscriber

	scanSvc     ScanService
	recursive   bool
	actressRepo database.ActressRepositoryInterface

	manualSearch manualSearchModal
	actressMerge actressMergeModal
	folderPicker folderPickerModal

	taskTracker taskTracker

	startTime time.Time

	logState *logState

	ready    bool
	quitting bool
	err      error

	header       *header
	browser      *browser
	taskList     *taskList
	console      *console
	dashboard    *dashboard
	logViewer    *logViewer
	settingsView *settingsView
	helpView     *helpView

	configPath string

	localizer atomic.Pointer[localization.Localizer]
}

type fileItem struct {
	Path     string
	Name     string
	Size     int64
	IsDir    bool
	Selected bool
	Matched  bool
	ID       string
	Depth    int
	Parent   string
}

type folderItem struct {
	Path  string
	Name  string
	IsDir bool
}

type logEntry struct {
	Level     string
	Message   string
	Timestamp time.Time
}

type taskState struct {
	ID        string
	Phase     SortEventPhase
	Step      SortEventStep
	Progress  float64
	Message   string
	UpdatedAt time.Time
}

type jobStats struct {
	Total           int
	Pending         int
	Running         int
	success         int
	Failed          int
	OverallProgress float64
}

// New creates a new TUI model
func New(cfg TUIModelConfig) *Model {
	m := &Model{
		modelCfg:     cfg,
		state:        newState(),
		viewMgr:      newViewManager(),
		settingsMgr:  newSettingsManager(settingsManagerDeps{}, cfg.DownloadExtrafanart, cfg.MoveFiles),
		browserState: newBrowserState(),
		taskTracker:  newTaskTracker(),
		logState:     newLogState(),
		startTime:    time.Now(),
	}
	m.settingsMgr.setLanguage(cfg.Language)
	if cfg.NFOEnabled != nil {
		m.settingsMgr.snapshot.NFOEnabled = *cfg.NFOEnabled
	}

	prefs := resolveLanguagePreferences(cfg.Language)
	if loc, err := localization.New(prefs...); err == nil {
		m.localizer.Store(loc)
	}

	wireModel(m)

	return m
}

// RuntimeOptions holds the startup dependencies, initial scan results, and mode flags applied to a Model before launching Bubble Tea.
type RuntimeOptions struct {
	ConfigPath      string
	SourcePath      string
	DestPath        string
	InitialScan     *ScanResult
	ScanService     ScanService
	Recursive       bool
	ActressRepo     database.ActressRepositoryInterface
	SortService     SortService
	EventSubscriber SortEventSubscriber
	MoveFiles       bool
	LinkMode        organizer.LinkMode
	DryRun          bool
	UpdateMode      bool
}

// Configure wires startup dependencies and mode settings onto the Model in the order required for settings propagation.
func (m *Model) Configure(opts RuntimeOptions) {
	if opts.ConfigPath != "" {
		m.SetConfigPath(opts.ConfigPath)
	}
	if opts.SourcePath != "" {
		m.SetSourcePath(opts.SourcePath)
	}
	if opts.InitialScan != nil {
		summary := buildScanSummary(opts.SourcePath, opts.InitialScan)
		m.SetFiles(summary.FileItems)
		m.SetMatchResults(summary.Files)
		m.AddLog("info", fmt.Sprintf("Scanned %d files", summary.TotalFiles))
		m.AddLog("info", fmt.Sprintf("Matched %d JAV IDs", summary.MatchedCount))
		if summary.Skipped > 0 {
			m.AddLog("warn", fmt.Sprintf("Skipped %d files", summary.Skipped))
		}
	}
	if opts.ScanService != nil {
		m.SetScanService(opts.ScanService, opts.Recursive)
	}
	if opts.ActressRepo != nil {
		m.SetActressRepo(opts.ActressRepo)
	}
	m.SetMoveFiles(opts.MoveFiles)
	m.SetLinkMode(opts.LinkMode)
	if opts.EventSubscriber != nil {
		m.SetEventSubscriber(opts.EventSubscriber)
	}
	if opts.SortService != nil {
		m.SetSortService(opts.SortService)
	}
	if opts.DestPath != "" {
		m.SetDestPath(opts.DestPath)
	}
	m.SetDryRun(opts.DryRun)
	m.SetUpdateMode(opts.UpdateMode)
}

// Localizer returns the TUI's localizer for translating user-facing strings.
func (m *Model) Localizer() *localization.Localizer { return m.localizer.Load() }

// Init initializes the TUI
func (m *Model) Init() tea.Cmd {
	cmds := []tea.Cmd{tickCmd()}
	if m.taskTracker.eventSub != nil {
		cmds = append(cmds, waitForSortEvent(m.taskTracker.eventSub))
	}
	return tea.Batch(cmds...)
}

// SetSize sets the window size
func (m *Model) SetSize(width, height int) {
	m.width = width
	m.height = height
	m.ready = true

	rightPanelHeight := (height - 6) / 2

	if m.header != nil {
		m.header.SetWidth(width)
	}
	if m.browser != nil {
		m.browser.SetSize(width/2, height-6)
	}
	if m.taskList != nil {
		m.taskList.SetSize(width/2, rightPanelHeight)
	}
	if m.console != nil {
		m.console.SetSize(width/2, rightPanelHeight)
	}
	if m.dashboard != nil {
		m.dashboard.SetSize(width, height-4)
	}
	if m.logViewer != nil {
		m.logViewer.SetSize(width, height-4)
	}
	if m.settingsView != nil {
		m.settingsView.SetSize(width, height-4)
	}
	if m.helpView != nil {
		m.helpView.SetSize(width, height-4)
	}
}

// SetFiles sets the files to display in the browser
func (m *Model) SetFiles(files []fileItem) {
	m.browserCtl.SetFiles(files)
}

// SetSourcePath sets the source path being scanned
func (m *Model) SetSourcePath(path string) {
	m.browserCtl.SetSourcePath(path)
}

// SetDestPath sets the destination path for organized files
func (m *Model) SetDestPath(path string) {
	m.browserCtl.SetDestPath(path)
}

// AddConsoleOutput adds output to the console
func (m *Model) AddConsoleOutput(output string) {
	if m.console != nil {
		m.console.AddEntry(output)
	}
}

// AddLog adds a log entry
func (m *Model) AddLog(level, message string) {
	entry := logEntry{
		Level:     level,
		Message:   message,
		Timestamp: time.Now(),
	}

	m.logState.add(entry)

	switch level {
	case "debug":
		logging.Debug(message)
	case "info":
		logging.Info(message)
	case "warn":
		logging.Warn(message)
	case "error":
		logging.Error(message)
	default:
		logging.Info(message)
	}
}

// UpdateProgress updates task progress from a JobEvent
func (m *Model) UpdateProgress(event SortEvent) {
	m.eventSub.UpdateProgress(event)
}

// UpdateStats updates statistics
func (m *Model) UpdateStats(stats jobStats) {
	m.eventSub.UpdateStats(stats)
}

// ToggleFileSelection toggles selection of a file
func (m *Model) ToggleFileSelection(path string) {
	m.browserCtl.ToggleFileSelection(path)
}

// SetSortService sets the sort service and wires the settingsManager deps to push settings changes to the sort service.
func (m *Model) SetSortService(svc SortService) {
	m.eventSub.SetSortService(svc)
	m.processingCtl.setSortService(svc)
}

// SetEventSubscriber sets the JobEvent subscriber for progress updates
func (m *Model) SetEventSubscriber(sub SortEventSubscriber) {
	m.eventSub.SetEventSubscriber(sub)
}

// SetDryRun sets the dry-run mode and pushes the full snapshot to the processor.
func (m *Model) SetDryRun(dryRun bool) {
	m.settingsMgr.setDryRun(dryRun)
}

// SetMoveFiles sets the move-files mode and pushes the snapshot.
func (m *Model) SetMoveFiles(moveFiles bool) {
	m.settingsMgr.setMoveFiles(moveFiles)
}

// SetLinkMode records the link mode so the runtime move-files toggle can guard against the move+link combination rejected at startup (ValidateMoveLinkMode).
func (m *Model) SetLinkMode(mode organizer.LinkMode) {
	m.linkMode = mode
}

func (m *Model) canEnableMoveMode() bool {
	return m.linkMode == organizer.LinkModeNone
}

// ResolveMoveMode determines the effective move mode for the TUI: an explicit --move flag overrides config.yaml's move_files; otherwise the config value is used (issue #36).
func ResolveMoveMode(configMoveFiles, moveFlagSet, moveFlagValue bool) bool {
	if moveFlagSet {
		return moveFlagValue
	}
	return configMoveFiles
}

// ValidateMoveLinkMode returns an error if move mode and link mode are both enabled, since they are mutually exclusive.
func ValidateMoveLinkMode(effectiveMove bool, linkMode organizer.LinkMode) error {
	if effectiveMove && linkMode != organizer.LinkModeNone {
		return fmt.Errorf("--link-mode can only be used when move mode is disabled (move_files is false and --move is not set)")
	}
	return nil
}

// SetConfigPath records the config.yaml path so TUI settings can be persisted.
func (m *Model) SetConfigPath(path string) {
	m.configPath = path
}

func (m *Model) saveConfig() {
	if m.configPath == "" {
		return
	}
	err := config.Update(m.configPath, func(c *config.Config) {
		c.Output.Operation.MoveFiles = m.settingsMgr.snapshot.MoveFiles
	})
	if err != nil {
		m.AddLog("error", fmt.Sprintf("Failed to save Move Files setting to config: %v", err))
		return
	}
	m.AddLog("info", "Move Files setting saved to config")
}

// SetUpdateMode sets update mode and pushes the full snapshot to the processor.
func (m *Model) SetUpdateMode(updateMode bool) {
	m.settingsMgr.setUpdateMode(updateMode)
}

func (m *Model) applyLanguageChange(lang string) tea.Cmd {
	m.settingsMgr.setLanguage(lang)
	m.modelCfg.Language = lang

	if m.configPath != "" {
		if err := config.Update(m.configPath, func(c *config.Config) {
			c.UI.Language = lang
		}); err != nil {
			m.AddLog("error", fmt.Sprintf("Failed to save language setting to config: %v", err))
		}
	}

	prefs := resolveLanguagePreferences(lang)
	if loc, err := localization.New(prefs...); err == nil {
		m.localizer.Store(loc)
		m.refreshLocalizers()
	}
	return nil
}

func (m *Model) refreshLocalizers() {
	loc := m.localizer.Load()
	if loc == nil {
		return
	}
	if m.header != nil {
		m.header.SetLocalizer(loc)
	}
	if m.browser != nil {
		m.browser.SetLocalizer(loc)
	}
	if m.taskList != nil {
		m.taskList.SetLocalizer(loc)
	}
	if m.dashboard != nil {
		m.dashboard.SetLocalizer(loc)
	}
	if m.logViewer != nil {
		m.logViewer.SetLocalizer(loc)
	}
	if m.settingsView != nil {
		m.settingsView.SetLocalizer(loc)
	}
	if m.helpView != nil {
		m.helpView.SetLocalizer(loc)
	}
}

func (m *Model) applyLanguageCycle(delta int) tea.Cmd {
	next, changed, desc := m.settingsMgr.cycleLanguage(delta)
	if !changed {
		return nil
	}
	m.AddLog("info", desc)
	return m.applyLanguageChange(next)
}

func resolveLanguagePreferences(lang string) []string {
	if pref := strings.TrimSpace(lang); pref != "" && !strings.EqualFold(pref, autoSettingValue) {
		return []string{pref}
	}
	return localization.DetectOSLocale()
}

// SetMatchResults sets the match results for files
func (m *Model) SetMatchResults(matches map[string]models.FileMatchInfo) {
	m.browserCtl.SetMatchResults(matches)
}

func expandSelectedFiles(files []fileItem) []fileItem {
	selectedDirs := make(map[string]bool)
	for i := range files {
		if files[i].Selected && files[i].IsDir {
			selectedDirs[files[i].Path] = true
		}
	}

	expanded := make([]fileItem, 0, len(files))
	for i := range files {
		if files[i].Selected {
			expanded = append(expanded, files[i])
		} else if !files[i].IsDir {
			for dirPath := range selectedDirs {
				if strings.HasPrefix(files[i].Path, dirPath+string(filepath.Separator)) {
					expanded = append(expanded, files[i])
					break
				}
			}
		}
	}
	return expanded
}

// StartProcessing begins processing selected files.
func (m *Model) StartProcessing(ctx context.Context) error {
	return m.processingCtl.StartProcessing(ctx)
}

// Error returns any error that occurred
func (m *Model) Error() error {
	return m.err
}

func tickCmd() tea.Cmd {
	return tea.Tick(time.Millisecond*100, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func waitForSortEvent(sub SortEventSubscriber) tea.Cmd {
	return func() tea.Msg {
		ch := sub.Events()
		if cs, ok := sub.(*channelSortEventSubscriber); ok {
			select {
			case event, ok := <-ch:
				if !ok {
					return nil
				}
				return sortEventMsg{Event: event}
			case <-cs.Done():
				return nil
			}
		}
		event, ok := <-ch
		if !ok {
			return nil
		}
		return sortEventMsg{Event: event}
	}
}

// SetScanService sets the scan service for rescanning files
func (m *Model) SetScanService(svc ScanService, recursive bool) {
	m.scanSvc = svc
	m.recursive = recursive
}

// Rescan performs a rescan of the source path and updates the file list.
func (m *Model) Rescan(path string) {
	ctrl := newRescanController(m.scanSvc, m.recursive)

	if m.scanSvc == nil {
		m.AddLog("error", "Scan service not initialized")
		m.AddConsoleOutput("❌ Scan service not initialized")
		return
	}

	m.AddLog("info", fmt.Sprintf("Scanning %s...", path))
	m.AddConsoleOutput(fmt.Sprintf("🔄 Refreshing file list from %s...", path))

	result := ctrl.Run(path)

	if result.Err != nil {
		m.AddLog("error", result.Err.Error())
		m.AddConsoleOutput(fmt.Sprintf("❌ %s", result.Err.Error()))
		return
	}

	m.AddLog("info", fmt.Sprintf("Found %d video files", result.TotalFiles))
	m.AddConsoleOutput(fmt.Sprintf("📁 Found %d video files", result.TotalFiles))
	m.AddLog("info", fmt.Sprintf("Matched %d JAV IDs", result.MatchedCount))
	m.AddConsoleOutput(fmt.Sprintf("🎯 Matched %d JAV IDs", result.MatchedCount))

	m.SetFiles(result.FileItems)
	m.SetMatchResults(result.Files)

	m.browserState.selectedFiles = make(map[string]bool)
	m.state.Cursor = 0
	if m.browser != nil {
		m.browser.cursor = 0
		m.browser.DeselectAll()
	}

	if result.Skipped > 0 {
		m.AddLog("warn", fmt.Sprintf("Skipped %d files", result.Skipped))
		m.AddConsoleOutput(fmt.Sprintf("⚠️  Skipped %d files", result.Skipped))
	}

	m.AddLog("info", "Rescan complete")
	m.AddConsoleOutput("✅ Refresh complete!")
}
