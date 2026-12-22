package tui

import (
	"context"
	"sort"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Update handles messages and updates the model
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	switch msg := msg.(type) {
	case tea.KeyMsg:
		return m.handleKeyPress(msg)

	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil

	case sortEventMsg:
		m.UpdateProgress(msg.Event)
		if m.taskTracker.eventSub != nil {
			cmds = append(cmds, waitForSortEvent(m.taskTracker.eventSub))
		}
		return m, tea.Batch(cmds...)

	case tickMsg:
		m.UpdateStats(calculateStats(m.taskTracker.tasks))
		cmds = append(cmds, tickCmd())
		return m, tea.Batch(cmds...)

	case logMsg:
		m.AddLog(msg.Level, msg.Message)
		return m, nil

	case errorMsg:
		m.err = msg.Error
		m.AddLog("error", msg.Error.Error())
		return m, nil

	case quitMsg:
		m.quitting = true
		if m.eventSub.sortSvc != nil {
			m.eventSub.sortSvc.Stop()
		}
		return m, tea.Quit

	case rescanMsg:
		m.SetSourcePath(msg.Path)
		m.Rescan(msg.Path)
		return m, nil

	case actressPreviewResultMsg, actressMergeResultMsg:
		if m.actressMerge.showing {
			updated, cmd := m.actressMerge.Update(msg)
			if am, ok := updated.(*actressMergeModal); ok {
				m.actressMerge = *am
			}
			return m, cmd
		}
		return m, nil
	}

	return m, tea.Batch(cmds...)
}

func (m *Model) handleKeyPress(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd

	if m.actressMerge.showing {
		updated, cmd := m.actressMerge.Update(msg)
		if am, ok := updated.(*actressMergeModal); ok {
			m.actressMerge = *am
		}
		return m, cmd
	}

	if m.manualSearch.showing {
		updated, cmd := m.manualSearch.Update(msg)
		if ms, ok := updated.(*manualSearchModal); ok {
			m.manualSearch = *ms
		}
		return m, cmd
	}

	if m.folderPicker.showing {
		updated, cmd := m.folderPicker.Update(msg)
		if fp, ok := updated.(*folderPickerModal); ok {
			m.folderPicker = *fp
		}
		return m, cmd
	}

	switch msg.String() {
	case "ctrl+c", "q":
		m.quitting = true
		if m.eventSub.sortSvc != nil {
			m.eventSub.sortSvc.Stop()
		}
		return m, tea.Quit

	case "?":
		m.viewMgr.toggleHelp()
		return m, nil

	case "1", "b":
		m.viewMgr.switchTo(viewBrowser)
		return m, nil

	case "2":
		m.viewMgr.switchTo(viewDashboard)
		return m, nil

	case "3":
		m.viewMgr.switchTo(viewLogs)
		return m, nil

	case "4":
		m.viewMgr.switchTo(viewSettings)
		return m, nil

	case "d":
		if m.taskTracker.processingComplete.Load() {
			m.taskTracker.processingComplete.Store(false)
		}
		return m, nil

	case "tab":
		m.viewMgr.cycle()
		return m, nil
	}

	switch m.viewMgr.currentView() {
	case viewBrowser:
		return m.handleBrowserKeys(msg)

	case viewDashboard:
		return m.handleDashboardKeys(msg)

	case viewLogs:
		return m.handleLogsKeys(msg)

	case viewSettings:
		return m.handleSettingsKeys(msg)
	}

	return m, tea.Batch(cmds...)
}

func (m *Model) handleBrowserKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	if m.state.EditingPath {
		return m.handlePathEditing(msg)
	}

	switch msg.String() {
	case "m":
		return m.handleManualSearchOpen()
	case "M", "shift+m":
		return m.handleActressMergeOpen()
	case "f":
		return m.handleSourceFolderPicker()
	case "o":
		return m.handleDestFolderPicker()
	case "up", "k":
		return m.handleBrowserCursorUp()
	case "down", "j":
		return m.handleBrowserCursorDown()
	case " ", "space":
		return m.handleToggleCurrentFile()
	case "a":
		return m.handleSelectAll()
	case "A":
		return m.handleDeselectAll()
	case "enter":
		return m.handleStartProcessing()
	case "p":
		return m.handlePauseResume()
	case "r":
		return m.handleBrowserRefresh()
	}

	return m, nil
}

func (m *Model) handlePathEditing(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch msg.String() {
	case "enter":
		m.state.EditingPath = false
		newPath := m.browserState.pathInput.Value()
		if newPath != "" && newPath != m.browserState.sourcePath {
			m.AddLog("info", m.loc("TUILogPathChanged", map[string]any{"Path": newPath}))
			return m, func() tea.Msg {
				return rescanMsg{Path: newPath}
			}
		}
		return m, nil

	case "esc":
		m.state.EditingPath = false
		m.browserState.pathInput.SetValue(m.browserState.sourcePath)
		return m, nil

	default:
		m.browserState.pathInput, cmd = m.browserState.pathInput.Update(msg)
		return m, cmd
	}
}

func (m *Model) handleManualSearchOpen() (tea.Model, tea.Cmd) {
	m.manualSearch.showing = true
	m.manualSearch.focusOnInput = true
	m.manualSearch.input.Focus()
	m.manualSearch.input.SetValue("")

	m.manualSearch.scraperList = make([]string, 0)
	m.manualSearch.scraperCheckboxes = make(map[string]bool)
	if m.eventSub.sortSvc != nil && m.eventSub.sortSvc.Registry() != nil {
		for _, name := range m.eventSub.sortSvc.Registry().Names() {
			m.manualSearch.scraperList = append(m.manualSearch.scraperList, name)
			m.manualSearch.scraperCheckboxes[name] = false
		}
		sort.Strings(m.manualSearch.scraperList)
	}
	m.manualSearch.cursor = 0
	return m, nil
}

func (m *Model) handleActressMergeOpen() (tea.Model, tea.Cmd) {
	m.actressMerge.open()
	return m, nil
}

func (m *Model) handleSourceFolderPicker() (tea.Model, tea.Cmd) {
	m.folderPicker.open(m.browserState.sourcePath, "source")
	return m, nil
}

func (m *Model) handleDestFolderPicker() (tea.Model, tea.Cmd) {
	destPath := m.browserState.destPath
	if destPath == "" {
		destPath = m.browserState.sourcePath
	}
	m.folderPicker.open(destPath, "dest")
	return m, nil
}

func (m *Model) handleBrowserCursorUp() (tea.Model, tea.Cmd) {
	if m.state.Cursor > 0 {
		m.state.Cursor--
	}
	if m.browser != nil {
		m.browser.CursorUp()
	}
	return m, nil
}

func (m *Model) handleBrowserCursorDown() (tea.Model, tea.Cmd) {
	if m.state.Cursor < len(m.browserState.files)-1 {
		m.state.Cursor++
	}
	if m.browser != nil {
		m.browser.CursorDown()
	}
	return m, nil
}

func (m *Model) handleToggleCurrentFile() (tea.Model, tea.Cmd) {
	if m.state.Cursor < len(m.browserState.files) {
		m.ToggleFileSelection(m.browserState.files[m.state.Cursor].Path)
	}
	return m, nil
}

func (m *Model) handleSelectAll() (tea.Model, tea.Cmd) {
	m.browserState.selectAll()
	if m.browser != nil {
		m.browser.SelectAll()
	}
	return m, nil
}

func (m *Model) handleDeselectAll() (tea.Model, tea.Cmd) {
	m.browserState.deselectAll()
	if m.browser != nil {
		m.browser.DeselectAll()
	}
	return m, nil
}

func (m *Model) handleStartProcessing() (tea.Model, tea.Cmd) {
	if m.browserState.selectedCount() == 0 {
		m.AddLog("warn", m.loc("TUILogNoFilesSelected"))
	} else if m.taskTracker.isProcessing.Load() {
		m.AddLog("warn", m.loc("TUILogAlreadyProcessing"))
	} else {
		m.AddLog("info", m.loc("TUILogStartingProcessing"))
		ctx := context.Background()
		if err := m.StartProcessing(ctx); err != nil {
			m.AddLog("error", m.loc("TUILogStartProcessingFailed", map[string]any{"Error": err.Error()}))
		}
	}
	return m, nil
}

func (m *Model) handlePauseResume() (tea.Model, tea.Cmd) {
	if m.taskTracker.isProcessing.Load() {
		m.state.IsPaused = !m.state.IsPaused
		if m.state.IsPaused {
			m.AddLog("info", m.loc("TUILogPaused"))
		} else {
			m.AddLog("info", m.loc("TUILogResumed"))
		}
	}
	return m, nil
}

func (m *Model) handleBrowserRefresh() (tea.Model, tea.Cmd) {
	if m.browserState.sourcePath != "" {
		m.AddLog("info", m.loc("TUILogRefreshing"))
		return m, func() tea.Msg {
			return rescanMsg{Path: m.browserState.sourcePath}
		}
	}
	return m, nil
}

func (m *Model) handleDashboardKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "r":
		m.startTime = time.Now()
	}

	return m, nil
}

func (m *Model) handleLogsKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		m.logState.scrollUp()

	case "down", "j":
		m.logState.scrollDown()

	case "g":
		m.logState.scrollToTop()

	case "G":
		m.logState.scrollToBottom()

	case "a":
		m.logState.toggleAutoScroll()
	}

	return m, nil
}

func (m *Model) handleSettingsKeys(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	switch msg.String() {
	case "up", "k":
		m.settingsMgr.moveCursor(-1)

	case "down", "j":
		m.settingsMgr.moveCursor(1)

	case "left":
		if m.settingsMgr.cursor == settingLanguageRow {
			return m, m.applyLanguageCycle(-1)
		}

	case "right":
		if m.settingsMgr.cursor == settingLanguageRow {
			return m, m.applyLanguageCycle(1)
		}

	case " ", "space", "enter":
		if m.settingsMgr.cursor == settingLanguageRow {
			return m, m.applyLanguageCycle(1)
		}
		if m.settingsMgr.cursor == 3 && !m.settingsMgr.snapshot.MoveFiles && !m.canEnableMoveMode() {
			m.AddLog("warn", m.loc("TUILogMoveModeBlocked"))
			return m, nil
		}
		desc := m.settingsMgr.toggle()
		m.AddLog("info", desc)
		if m.settingsMgr.cursor == 3 {
			m.saveConfig()
		}
	}

	return m, nil
}

func reorderWithPriority(scrapers []string, priority string) []string {
	result := []string{priority}
	for _, s := range scrapers {
		if s != priority {
			result = append(result, s)
		}
	}
	return result
}
