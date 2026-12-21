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

// noAuditIDLine is printed whenever a run has no persisted jobs row (dry runs
// and live scan early-exits).
const noAuditIDLine = "Preview (not persisted; no audit ID)"

// ErrJobPersistenceFailed indicates the initial jobs-row persist failed during
// one-shot CLI batch startup (match with errors.Is).
var ErrJobPersistenceFailed = errors.New("batch job audit persistence failed")

// BatchCommandPresenter abstracts CLI output for batch commands.
type BatchCommandPresenter interface {
	// OnHeader prints the command header without an audit ID (persistence is not yet known).
	OnHeader(w io.Writer, opts BatchCommandOptions)
	// OnAuditID prints the batch ID once persisted, or noAuditIDLine when unpersisted.
	OnAuditID(w io.Writer, opts BatchCommandOptions, persisted bool)
	OnScanStart(w io.Writer)
	OnNoFiles(w io.Writer)
	OnProcessingStart(w io.Writer, actionVerb string)
	OnSummary(w io.Writer, opts BatchCommandOptions, result BatchCommandResult)
}

// defaultBatchCommandPresenter prints CLI output to the given writer.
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
		// Dry runs never persist a jobs row; live runs defer identity to OnAuditID post-persist.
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

// SilentBatchCommandPresenter is a no-op presenter for tests that don't
// want CLI output.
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
// Both sort and update commands construct this from their flags and pass it to
// RunBatchCommand, eliminating the duplicated config → bootstrap → scan →
// BatchJob → events → summary pipeline.
type BatchCommandOptions struct {
	// Config file path (empty string triggers default config creation)
	ConfigFile string

	Profile              string
	OrganizeProfile      string
	ProfileID            string
	ProfileLabel         string
	OrganizeProfileLabel string

	// Source and destination
	SourcePath  string
	Destination string // Empty = same as source (sort resolves; update ignores)
	Recursive   bool

	// Operation modes
	DryRun                      bool
	DownloadMedia               bool
	DownloadExtrafanart         bool
	MoveFilesOverride           *bool
	GenerateNFOOverride         *bool
	DownloadMediaOverride       *bool
	DownloadExtrafanartOverride *bool

	// Sort-specific
	MoveFiles   bool
	GenerateNFO bool
	ForceUpdate bool

	// Scrape options
	ScraperPriority []string
	ForceRefresh    bool

	// Update-specific merge options
	SkipOrganize           bool
	ForceOverwrite         bool
	PreserveNFO            bool
	OverwriteExistingMedia bool

	// Resolved seam strings (caller must resolve before calling)
	Resolved *workflow.ResolvedSeamStrings

	// BatchJobID is populated by RunBatchCommand; callers must leave it empty.
	BatchJobID string

	// Header label printed at the start (e.g., "Javinizer Sort" or "Javinizer Update")
	CommandLabel string
	// Operation label for the header (e.g., "COPY", "MOVE", "HARDLINK")
	OperationLabel string
	// Action verb for progress message (e.g., "Processing files" or "Updating metadata")
	ActionVerb string
	// Completion message suffix (e.g., "Sort complete!" or "Update complete!")
	CompletionMessage string
	// Mode line printed in summary (e.g., "Update (metadata & artwork, files remain in place)")
	ModeLine string

	// Optional: custom event handler. If nil, the default handler that prints
	// ❌ for failures and ✅ for completions is used.
	EventHandler func(w io.Writer, event worker.JobEvent)
	// Optional: custom summary printer. If nil, the default summary is printed.
	// Deprecated: use Presenter instead. Kept for backward compatibility; if both
	// are set, SummaryPrinter takes precedence for OnSummary.
	SummaryPrinter func(w io.Writer, opts BatchCommandOptions, result BatchCommandResult)
	// Presenter handles CLI output; defaults to stdout presenter when nil.
	Presenter BatchCommandPresenter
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
	// Resolve presenter: use injected or default.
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
		if opts.MoveFiles {
			opts.OperationLabel = "MOVE"
		} else if opts.Resolved != nil && opts.Resolved.LinkMode == organizer.LinkModeHard {
			opts.OperationLabel = "HARDLINK"
		} else if opts.Resolved != nil && opts.Resolved.LinkMode == organizer.LinkModeSoft {
			opts.OperationLabel = "SOFTLINK"
		} else {
			opts.OperationLabel = "COPY"
		}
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

	// One job ID binds the revert ledger, jobs row, and audit entries.
	opts.BatchJobID = models.NewJobID().String()

	bs, err := Bootstrap(cfg)
	if err != nil {
		return fmt.Errorf("failed to bootstrap: %w", err)
	}
	defer func() { _ = bs.Close() }()

	// Print header via presenter
	presenter.OnHeader(w, opts)

	// Step 1 & 2: Scan and match via Workflow seam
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
		// Dry runs already printed noAuditIDLine in the header.
		if !opts.DryRun {
			presenter.OnAuditID(w, opts, false)
		}
		return nil
	}

	// Preserve FileMatchInfo so multipart targets keep their part suffixes.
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

	// Print the queryable batch ID only after the jobs row has been persisted.
	if !opts.DryRun {
		presenter.OnAuditID(w, opts, true)
	}

	// Validate the resolved seam strings before dereferencing them below; a
	// missing resolution step would otherwise panic when building applyOpts.
	if opts.Resolved == nil {
		return fmt.Errorf("batch command requires resolved seam strings: opts.Resolved is nil")
	}

	// Set run options using the shared CLIApplyOptions helper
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

	// Subscribe to events for progress printing
	subscriber := job.Subscribe()
	defer subscriber.Close()

	// Start event reader goroutine
	doneReading := make(chan struct{})
	eventHandler := opts.EventHandler
	if eventHandler == nil {
		eventHandler = defaultEventHandler
	}
	go func() {
		defer close(doneReading)
		for event := range subscriber.Events() {
			if event.Message != "" {
				// Serialize with PostApplyFunc warning prints (worker goroutines)
				// so console lines never interleave mid-line.
				printMu.Lock()
				eventHandler(w, event)
				printMu.Unlock()
			}
		}
	}()

	// Run the batch job
	runErr := job.Run(ctx)

	// Wait for event reader to drain
	<-doneReading

	if runErr != nil {
		return runErr
	}

	// Tally each file result once: movies are keyed by ID, but several files
	// can share one movie ID.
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

	// Print summary — backward-compatible: if SummaryPrinter is set, use it;
	// otherwise delegate to the presenter.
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

// cliBatchPostApply returns the apply-phase per-file hook for CLI batches.
func cliBatchPostApply(w io.Writer, skipCount *atomic.Int64, printMu *sync.Mutex) func(context.Context, *worker.ApplyFileContext, *worker.ApplyFileResult) {
	return func(_ context.Context, afc *worker.ApplyFileContext, afr *worker.ApplyFileResult) {
		if afr.Err == nil && afr.Result != nil && afr.Result.OrganizeResult != nil && afr.Result.OrganizeResult.DuplicateSkipped {
			skipCount.Add(1)
		}
		warnings := afr.Warnings()
		if len(warnings) > 0 {
			// Serialize with the event-handler prints (worker goroutines) so
			// console lines never interleave mid-line.
			printMu.Lock()
			for _, warning := range warnings {
				fmt.Fprintf(w, "   ⚠️  %s: %s\n", filepath.Base(afc.FilePath), warning)
			}
			printMu.Unlock()
		}
	}
}

// defaultEventHandler prints ❌ for failures and ✅ for completions.
func defaultEventHandler(w io.Writer, event worker.JobEvent) {
	if event.Step == worker.StepFailed {
		fmt.Fprintf(w, "   ❌ %s\n", event.Message)
	} else if event.Step == worker.StepComplete {
		fmt.Fprintf(w, "   ✅ %s\n", event.Message)
	} else if event.Message != "" {
		logging.Debugf("[%s] %s: %s", event.MovieID, event.Step, event.Message)
	}
}

// defaultSummaryPrinter prints the standard summary for a batch command.
func defaultSummaryPrinter(w io.Writer, opts BatchCommandOptions, result BatchCommandResult) {
	successCount := result.SuccessCount
	// Exclude authorized duplicate skips from organized/NFO totals while keeping
	// them in "Metadata found".
	organizedCount := successCount - result.SkippedDuplicates
	if organizedCount < 0 {
		organizedCount = 0
	}

	if opts.SkipOrganize {
		// Update-style summary
		fmt.Fprintf(w, "   Updated: %d, Failed: %d\n", len(result.Movies), result.FailedCount)
	} else {
		// Sort-style summary
		if opts.DryRun {
			fmt.Fprintf(w, "\n   Would organize %d file(s)\n", organizedCount)
		} else {
			fmt.Fprintf(w, "\n   Organized %d file(s)\n", organizedCount)
		}
	}

	// Summary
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

// UpdateEventHandler prints events with update-specific formatting
// (shows "(scraped)" for scrape-phase completions).
func UpdateEventHandler(w io.Writer, event worker.JobEvent) {
	if event.Step == worker.StepFailed {
		fmt.Fprintf(w, "   ❌ %s\n", event.Message)
	} else if event.Step == worker.StepComplete && event.Phase == worker.JobEventPhaseScrape {
		fmt.Fprintf(w, "   %s... ✅ (scraped)\n", event.MovieID)
	}
}
