//nolint:errcheck
package commandutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

const noAuditIDLine = "Preview (not persisted; no audit ID)"

// ErrJobPersistenceFailed indicates the initial jobs-row persist failed during one-shot CLI batch startup (match with errors.Is).
var ErrJobPersistenceFailed = errors.New("batch job audit persistence failed")

// BatchCommandPresenter abstracts CLI output for batch commands.
type BatchCommandPresenter interface {
	OnHeader(w io.Writer, opts BatchCommandOptions)
	OnAuditID(w io.Writer, opts BatchCommandOptions, persisted bool)
	OnScanStart(w io.Writer)
	OnNoFiles(w io.Writer)
	OnProcessingStart(w io.Writer, actionVerb string)
	OnSummary(w io.Writer, opts BatchCommandOptions, result BatchCommandResult)
}

type defaultBatchCommandPresenter struct{}

func (p *defaultBatchCommandPresenter) OnHeader(w io.Writer, opts BatchCommandOptions) {
	fmt.Fprintf(w, "=== %s ===\n", opts.CommandLabel)
	profileText := opts.ProfileLabel
	if profileText == "" {
		profileText = opts.Profile
	}
	if profileText != "" {
		fmt.Fprintf(w, "Profile: %s\n", profileText)
	}
	orgProfileText := opts.OrganizeProfileLabel
	if orgProfileText == "" {
		orgProfileText = opts.OrganizeProfile
	}
	if orgProfileText != "" && orgProfileText != profileText {
		fmt.Fprintf(w, "Organize Profile: %s\n", orgProfileText)
	}
	fmt.Fprintf(w, "Source: %s\n", opts.SourcePath)
	fmt.Fprintf(w, "Destination: %s\n", opts.Destination)
	fmt.Fprintf(w, "Mode: %s\n", map[bool]string{true: "DRY RUN", false: "LIVE"}[opts.DryRun])
	if opts.BatchJobID != "" && opts.DryRun {
		fmt.Fprintln(w, noAuditIDLine)
	}
	if opts.OperationLabel != "" {
		fmt.Fprintf(w, "Operation: %s\n", opts.OperationLabel)
	}
	if opts.GenerateNFO {
		fmt.Fprintf(w, "Generate NFO: %v\n", opts.GenerateNFO)
	}
	fmt.Fprintf(w, "Download Media: %v\n\n", opts.DownloadMedia)
}

func (p *defaultBatchCommandPresenter) OnAuditID(w io.Writer, opts BatchCommandOptions, persisted bool) {
	if persisted && opts.BatchJobID != "" {
		fmt.Fprintf(w, "Batch Job: %s\n", opts.BatchJobID)
		return
	}
	fmt.Fprintln(w, noAuditIDLine)
}

func (p *defaultBatchCommandPresenter) OnScanStart(w io.Writer) {
	fmt.Fprintln(w, "📂 Scanning for video files...")
}

func (p *defaultBatchCommandPresenter) OnNoFiles(w io.Writer) {
	fmt.Fprintln(w, "\n✅ No files to process")
}

func (p *defaultBatchCommandPresenter) OnProcessingStart(w io.Writer, actionVerb string) {
	fmt.Fprintf(w, "\n🌐 %s...\n", actionVerb)
}

func (p *defaultBatchCommandPresenter) OnSummary(w io.Writer, opts BatchCommandOptions, result BatchCommandResult) {
	defaultSummaryPrinter(w, opts, result)
}

// SilentBatchCommandPresenter is a no-op presenter for tests that don't want CLI output.
type SilentBatchCommandPresenter struct{}

// OnHeader implements BatchCommandPresenter.OnHeader as a no-op.
func (p *SilentBatchCommandPresenter) OnHeader(_ io.Writer, _ BatchCommandOptions) {}

// OnAuditID implements BatchCommandPresenter.OnAuditID as a no-op.
func (p *SilentBatchCommandPresenter) OnAuditID(_ io.Writer, _ BatchCommandOptions, _ bool) {}

// OnScanStart implements BatchCommandPresenter.OnScanStart as a no-op.
func (p *SilentBatchCommandPresenter) OnScanStart(_ io.Writer) {}

// OnNoFiles implements BatchCommandPresenter.OnNoFiles as a no-op.
func (p *SilentBatchCommandPresenter) OnNoFiles(_ io.Writer) {}

// OnProcessingStart implements BatchCommandPresenter.OnProcessingStart as a no-op.
func (p *SilentBatchCommandPresenter) OnProcessingStart(_ io.Writer, _ string) {}

// OnSummary implements BatchCommandPresenter.OnSummary as a no-op.
func (p *SilentBatchCommandPresenter) OnSummary(_ io.Writer, _ BatchCommandOptions, _ BatchCommandResult) {
}

// BatchCommandOptions holds all options for the shared batch command scaffold.
type BatchCommandOptions struct {
	ConfigFile string

	Profile              string
	OrganizeProfile      string
	ProfileID            string
	ProfileLabel         string
	OrganizeProfileLabel string

	SourcePath  string
	Destination string
	Recursive   bool

	DryRun                      bool
	DownloadMedia               bool
	DownloadExtrafanart         bool
	MoveFilesOverride           *bool
	GenerateNFOOverride         *bool
	DownloadMediaOverride       *bool
	DownloadExtrafanartOverride *bool

	MoveFiles   bool
	GenerateNFO bool
	ForceUpdate bool

	ScraperPriority []string
	ForceRefresh    bool

	SkipOrganize           bool
	ForceOverwrite         bool
	PreserveNFO            bool
	OverwriteExistingMedia bool

	Resolved *workflow.ResolvedSeamStrings

	BatchJobID string

	CommandLabel      string
	OperationLabel    string
	ActionVerb        string
	CompletionMessage string
	ModeLine          string

	EventHandler   func(w io.Writer, event worker.JobEvent)
	SummaryPrinter func(w io.Writer, opts BatchCommandOptions, result BatchCommandResult)
	Presenter      BatchCommandPresenter
}

// BatchCommandResult holds the results from a batch command run.
type BatchCommandResult struct {
	ScanResult        *workflow.ScanAndMatchResult
	FilePaths         []string
	MatchedCount      int
	UniqueIDs         map[string]bool
	Movies            map[string]*models.Movie
	SuccessCount      int
	FailedCount       int
	ApplyFailedCount  int
	SkippedDuplicates int
}

func formatProfileLabel(p *profile.Profile) string {
	if p.Name != "" && p.Slug != "" && p.Name != p.Slug {
		return fmt.Sprintf("%s (%s)", p.Name, p.Slug)
	}
	if p.Slug != "" {
		return p.Slug
	}
	return p.Name
}

func hasAnyDownloadEnabled(cfg *config.Config) bool {
	d := cfg.Output.Download
	return d.DownloadCover || d.DownloadPoster || d.DownloadExtrafanart || d.DownloadTrailer || d.DownloadActress
}

func resolveOperationLabel(moveFiles bool, resolved *workflow.ResolvedSeamStrings) string {
	if moveFiles {
		return "MOVE"
	}
	if resolved != nil {
		if resolved.LinkMode == organizer.LinkModeHard {
			return "HARDLINK"
		}
		if resolved.LinkMode == organizer.LinkModeSoft {
			return "SOFTLINK"
		}
	}
	return "COPY"
}

func resolveBatchProfiles(ctx context.Context, baseCfg *config.Config, profileKey, organizeProfileKey string) (*profile.Profile, *profile.Profile, error) {
	scrapeKey := strings.TrimSpace(profileKey)
	orgKey := strings.TrimSpace(organizeProfileKey)
	if scrapeKey == "" && orgKey == "" {
		return nil, nil, nil
	}

	db, err := OpenProfileDB(ctx, baseCfg)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = db.Close() }()

	var scrapeProfile *profile.Profile
	if scrapeKey != "" {
		scrapeProfile, err = LoadProfileByKeyWithDB(ctx, db, scrapeKey)
		if err != nil {
			return nil, nil, err
		}
	}

	var organizeProfile *profile.Profile
	if orgKey != "" {
		organizeProfile, err = LoadProfileByKeyWithDB(ctx, db, orgKey)
		if err != nil {
			return nil, nil, err
		}
		if scrapeProfile != nil && organizeProfile.ID == scrapeProfile.ID {
			organizeProfile = nil
		}
	}

	return scrapeProfile, organizeProfile, nil
}

// RunBatchCommand executes the batch scrape/sort command with the given options.
func RunBatchCommand(ctx context.Context, w io.Writer, opts BatchCommandOptions) error {
	presenter := opts.Presenter
	if presenter == nil {
		presenter = &defaultBatchCommandPresenter{}
	}

	baseCfg, err := config.LoadOrCreate(opts.ConfigFile)
	if err != nil {
		return fmt.Errorf("failed to load config: %w", err)
	}
	config.ApplyEnvironmentOverrides(baseCfg)

	scrapeProfile, organizeProfile, err := resolveBatchProfiles(ctx, baseCfg, opts.Profile, opts.OrganizeProfile)
	if err != nil {
		return err
	}

	applyFlagOverrides := func(target *config.Config) {
		if opts.DownloadExtrafanartOverride != nil {
			target.Output.Download.DownloadExtrafanart = *opts.DownloadExtrafanartOverride
		} else if opts.DownloadExtrafanart {
			target.Output.Download.DownloadExtrafanart = true
		}
		if opts.GenerateNFOOverride != nil {
			target.Metadata.NFO.Feature.Enabled = *opts.GenerateNFOOverride
		}
	}

	cfg, _, err := ResolveEffectiveConfig(baseCfg, scrapeProfile, applyFlagOverrides, "invalid configuration")
	if err != nil {
		return err
	}

	applyAppCfg := cfg
	if organizeProfile != nil {
		applyAppCfg, _, err = ResolveEffectiveConfig(baseCfg, organizeProfile, applyFlagOverrides, "invalid configuration")
		if err != nil {
			return err
		}
	}

	hasProfile := scrapeProfile != nil || organizeProfile != nil
	if opts.MoveFilesOverride != nil {
		opts.MoveFiles = *opts.MoveFilesOverride
	} else if hasProfile {
		opts.MoveFiles = applyAppCfg.Output.Operation.MoveFiles
	}

	if !opts.SkipOrganize && opts.MoveFiles && opts.Resolved != nil && opts.Resolved.LinkMode != "" && opts.Resolved.LinkMode != organizer.LinkModeNone {
		return fmt.Errorf("--link-mode can only be used when --move is disabled")
	}

	if !opts.SkipOrganize && hasProfile {
		opts.OperationLabel = resolveOperationLabel(opts.MoveFiles, opts.Resolved)
	}

	if opts.GenerateNFOOverride != nil {
		opts.GenerateNFO = *opts.GenerateNFOOverride
	} else if hasProfile {
		opts.GenerateNFO = applyAppCfg.Metadata.NFO.Feature.Enabled
	}

	if opts.DownloadMediaOverride != nil {
		opts.DownloadMedia = *opts.DownloadMediaOverride
	} else if hasProfile {
		opts.DownloadMedia = hasAnyDownloadEnabled(applyAppCfg)
	}

	if opts.OverwriteExistingMedia && !opts.DownloadMedia {
		return fmt.Errorf("--overwrite-existing-media requires --download=true")
	}

	opts.ScraperPriority = scrapeProfile.ResolveSelectedScrapers(opts.ScraperPriority)

	if strings.TrimSpace(opts.SourcePath) == "" {
		if scrapeProfile != nil && strings.TrimSpace(scrapeProfile.SourceDir) != "" {
			opts.SourcePath = strings.TrimSpace(scrapeProfile.SourceDir)
		} else {
			return fmt.Errorf("source path is required: provide a path argument or set source_dir on the profile")
		}
	}

	if !opts.SkipOrganize && strings.TrimSpace(opts.Destination) == "" {
		if organizeProfile != nil && strings.TrimSpace(organizeProfile.DestinationDir) != "" {
			opts.Destination = strings.TrimSpace(organizeProfile.DestinationDir)
		} else if scrapeProfile != nil && strings.TrimSpace(scrapeProfile.DestinationDir) != "" {
			opts.Destination = strings.TrimSpace(scrapeProfile.DestinationDir)
		} else if fileInfo, statErr := os.Stat(opts.SourcePath); statErr == nil && !fileInfo.IsDir() {
			opts.Destination = filepath.Dir(opts.SourcePath)
		} else {
			opts.Destination = opts.SourcePath
		}
	}

	if scrapeProfile != nil {
		opts.ProfileID = scrapeProfile.ID
		opts.ProfileLabel = formatProfileLabel(scrapeProfile)
		if organizeProfile == nil {
			opts.OrganizeProfile = ""
			opts.OrganizeProfileLabel = ""
		}
	}
	if organizeProfile != nil {
		opts.OrganizeProfileLabel = formatProfileLabel(organizeProfile)
	}

	opts.BatchJobID = models.NewJobID().String()

	bs, err := Bootstrap(cfg)
	if err != nil {
		return fmt.Errorf("failed to bootstrap: %w", err)
	}
	defer func() { _ = bs.Close() }()

	presenter.OnHeader(w, opts)

	presenter.OnScanStart(w)
	scanResult, err := bs.Workflow.ScanAndMatch(ctx, workflow.ScanAndMatchCmd{
		Directory: opts.SourcePath,
		Recursive: opts.Recursive,
	})
	if err != nil {
		return err
	}

	if len(scanResult.Files) == 0 {
		presenter.OnNoFiles(w)
		if !opts.DryRun {
			presenter.OnAuditID(w, opts, false)
		}
		return nil
	}

	filePaths := make([]string, 0)
	uniqueIDs := make(map[string]bool)
	matchInfo := make(map[string]models.FileMatchInfo, len(scanResult.Files))
	for _, fmi := range scanResult.Files {
		if fmi.MovieID != "" {
			filePaths = append(filePaths, fmi.Path)
			uniqueIDs[fmi.MovieID] = true
			matchInfo[fmi.Path] = fmi
		}
	}
	if len(filePaths) == 0 {
		if !opts.DryRun {
			presenter.OnAuditID(w, opts, false)
		}
		return nil
	}

	matchedCount := len(filePaths)

	presenter.OnProcessingStart(w, opts.ActionVerb)

	batchCfg := BatchJobConfigFromAppConfig(cfg)
	job, err := newCLIBatchJobFn(bs, cfg, opts, batchCfg, filePaths)
	if err != nil {
		if errors.Is(err, ErrJobPersistenceFailed) {
			if !opts.DryRun {
				presenter.OnAuditID(w, opts, false)
			}
			fmt.Fprintf(w, "\n❌ Batch setup failed: %v\n", err)
		}
		return fmt.Errorf("failed to create batch job runtime: %w", err)
	}

	if organizeProfile != nil {
		ApplyE2EScraperConfigIfEnabled(applyAppCfg)
		applyWF, applyWFErr := newApplyPhaseWorkflow(applyAppCfg, bs, opts.BatchJobID)
		if applyWFErr != nil {
			return fmt.Errorf("failed to create organize profile workflow: %w", applyWFErr)
		}
		job.SetApplyPhaseRuntime(applyWF, BatchJobConfigFromAppConfig(applyAppCfg))
	}

	if !opts.DryRun {
		presenter.OnAuditID(w, opts, true)
	}

	if opts.Resolved == nil {
		return fmt.Errorf("batch command requires resolved seam strings: opts.Resolved is nil")
	}

	applyOpts := CLIApplyOptions{
		DryRun:                      opts.DryRun,
		MoveFiles:                   opts.MoveFiles,
		LinkMode:                    opts.Resolved.LinkMode,
		ForceUpdate:                 opts.ForceUpdate,
		SkipOrganize:                opts.SkipOrganize,
		GenerateNFO:                 opts.GenerateNFO,
		Download:                    opts.DownloadMedia,
		DownloadExtrafanart:         opts.DownloadExtrafanart,
		DownloadExtrafanartOverride: opts.DownloadExtrafanartOverride,
		OverwriteExistingMedia:      opts.OverwriteExistingMedia,
		Destination:                 opts.Destination,
		MergeOptions: workflow.MergeOptions{
			ForceOverwrite: opts.ForceOverwrite,
			PreserveNFO:    opts.PreserveNFO,
			ScalarStrategy: opts.Resolved.ScalarStrategy,
			ArrayStrategy:  opts.Resolved.ArrayStrategy,
		},
	}
	scrapeCfg := worker.ScrapePhaseConfig{
		SelectedScrapers: opts.ScraperPriority,
		Force:            opts.ForceRefresh,
	}
	scrapeCfg.FileMatchInfo = matchInfo
	applyCfg := applyOpts.ToApplyPhaseConfig()
	applyFailureCount := &atomic.Int64{}
	applyCfg.OnPhaseComplete = func(_, failed int) {
		applyFailureCount.Store(int64(failed))
	}
	skipCount := &atomic.Int64{}
	printMu := &sync.Mutex{}
	applyCfg.PostApplyFunc = cliBatchPostApply(w, skipCount, printMu)
	job.SetRunOptions(scrapeCfg, applyCfg)

	subscriber := job.Subscribe()
	defer subscriber.Close()

	doneReading := make(chan struct{})
	eventHandler := opts.EventHandler
	if eventHandler == nil {
		eventHandler = defaultEventHandler
	}
	go func() {
		defer close(doneReading)
		for event := range subscriber.Events() {
			if event.Message != "" {
				printMu.Lock()
				eventHandler(w, event)
				printMu.Unlock()
			}
		}
	}()

	runErr := job.Run(ctx)

	<-doneReading

	if runErr != nil {
		return runErr
	}

	movies := make(map[string]*models.Movie, len(uniqueIDs))
	successCount, failedCount := 0, 0
	for _, r := range job.GetResults() {
		if r.Status != models.JobStatusCompleted || r.Movie == nil {
			failedCount++
			continue
		}
		movies[r.FileMatchInfo.MovieID] = r.Movie
		successCount++
	}

	terminalApplyFailures := int(applyFailureCount.Load())
	if opts.DryRun {
		terminalApplyFailures = 0
	}
	batchResult := BatchCommandResult{
		ScanResult:        scanResult,
		FilePaths:         filePaths,
		MatchedCount:      matchedCount,
		UniqueIDs:         uniqueIDs,
		Movies:            movies,
		SuccessCount:      successCount,
		FailedCount:       failedCount,
		ApplyFailedCount:  terminalApplyFailures,
		SkippedDuplicates: int(skipCount.Load()),
	}

	if opts.SummaryPrinter != nil {
		opts.SummaryPrinter(w, opts, batchResult)
	} else {
		presenter.OnSummary(w, opts, batchResult)
	}

	if batchResult.ApplyFailedCount > 0 {
		return fmt.Errorf("apply failed for %d file(s)", batchResult.ApplyFailedCount)
	}
	return nil
}

func newApplyPhaseWorkflow(cfg *config.Config, bs *bootstrapResult, jobID string) (workflow.WorkflowInterface, error) {
	factory, err := workflow.NewStrictWorkflowFactoryFromRepos(cfg, bs.ScraperRegistry, bs.DB.Repositories())
	if err != nil {
		return nil, err
	}
	return factory.NewWorkflow(jobID)
}

var newCLIBatchJobFn = newCLIBatchJob

func newCLIBatchJob(bs *bootstrapResult, cfg *config.Config, opts BatchCommandOptions, batchCfg worker.BatchJobConfig, filePaths []string) (worker.StandaloneJob, error) {
	return bs.NewPersistentBatchJob(cfg, batchCfg, filePaths, BatchJobSpec{
		ID:           opts.BatchJobID,
		ProfileID:    opts.ProfileID,
		Destination:  opts.Destination,
		SkipOrganize: opts.SkipOrganize,
		DryRun:       opts.DryRun,
	})
}

func cliBatchPostApply(w io.Writer, skipCount *atomic.Int64, printMu *sync.Mutex) func(context.Context, *worker.ApplyFileContext, *worker.ApplyFileResult) {
	return func(_ context.Context, afc *worker.ApplyFileContext, afr *worker.ApplyFileResult) {
		if afr.Err == nil && afr.Result != nil && afr.Result.OrganizeResult != nil && afr.Result.OrganizeResult.DuplicateSkipped {
			skipCount.Add(1)
		}
		warnings := afr.Warnings()
		if len(warnings) > 0 {
			printMu.Lock()
			for _, warning := range warnings {
				fmt.Fprintf(w, "   ⚠️  %s: %s\n", filepath.Base(afc.FilePath), warning)
			}
			printMu.Unlock()
		}
	}
}

func defaultEventHandler(w io.Writer, event worker.JobEvent) {
	if event.Step == worker.StepFailed {
		fmt.Fprintf(w, "   ❌ %s\n", event.Message)
	} else if event.Step == worker.StepComplete {
		fmt.Fprintf(w, "   ✅ %s\n", event.Message)
	} else if event.Message != "" {
		logging.Debugf("[%s] %s: %s", event.MovieID, event.Step, event.Message)
	}
}

func defaultSummaryPrinter(w io.Writer, opts BatchCommandOptions, result BatchCommandResult) {
	successCount := result.SuccessCount
	organizedCount := successCount - result.SkippedDuplicates
	if organizedCount < 0 {
		organizedCount = 0
	}

	if opts.SkipOrganize {
		fmt.Fprintf(w, "   Updated: %d, Failed: %d\n", len(result.Movies), result.FailedCount)
	} else {
		if opts.DryRun {
			fmt.Fprintf(w, "\n   Would organize %d file(s)\n", organizedCount)
		} else {
			fmt.Fprintf(w, "\n   Organized %d file(s)\n", organizedCount)
		}
	}

	fmt.Fprintln(w, "\n=== Summary ===")
	fmt.Fprintf(w, "Files scanned: %d\n", len(result.ScanResult.Files))
	fmt.Fprintf(w, "IDs matched: %d\n", result.MatchedCount)
	fmt.Fprintf(w, "Metadata found: %d\n", successCount)
	if opts.GenerateNFO {
		fmt.Fprintf(w, "NFOs generated: %s\n", map[bool]string{true: fmt.Sprintf("%d (dry-run)", organizedCount), false: fmt.Sprintf("%d", organizedCount)}[opts.DryRun])
	}
	if !opts.SkipOrganize {
		fmt.Fprintf(w, "Files organized: %s\n", map[bool]string{true: fmt.Sprintf("%d (dry-run)", organizedCount), false: fmt.Sprintf("%d", organizedCount)}[opts.DryRun])
	}
	if result.SkippedDuplicates > 0 {
		fmt.Fprintf(w, "Skipped (authorized duplicates): %d\n", result.SkippedDuplicates)
	}
	if opts.ModeLine != "" {
		fmt.Fprintf(w, "Mode: %s\n", opts.ModeLine)
	}

	if result.ApplyFailedCount > 0 {
		fmt.Fprintf(w, "\n❌ Apply failed for %d file(s)\n", result.ApplyFailedCount)
	} else if opts.DryRun {
		fmt.Fprintln(w, "\n💡 Run without --dry-run to apply changes")
	} else {
		completion := opts.CompletionMessage
		if completion == "" {
			completion = "Complete!"
		}
		fmt.Fprintf(w, "\n✅ %s\n", completion)
	}
}

// UpdateEventHandler prints events with update-specific formatting (shows "(scraped)" for scrape-phase completions).
func UpdateEventHandler(w io.Writer, event worker.JobEvent) {
	if event.Step == worker.StepFailed {
		fmt.Fprintf(w, "   ❌ %s\n", event.Message)
	} else if event.Step == worker.StepComplete && event.Phase == worker.JobEventPhaseScrape {
		fmt.Fprintf(w, "   %s... ✅ (scraped)\n", event.MovieID)
	}
}
