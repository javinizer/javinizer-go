package scrape

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/javinizer/javinizer-go/internal/catalogname"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/formatter"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/panicutil"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/timeout"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

const jsonOutput = "json"

var (
	initJSONStderrLogger   = logging.InitLogger
	bootstrapQueryOnlyDeps = commandutil.NewQueryOnlyDependencies
	marshalScraperResult   = json.Marshal
)

// NewCommand creates the scrape CLI subcommand that fetches metadata for one or more movie IDs.
func NewCommand() *cobra.Command {
	scrapeCmd := &cobra.Command{
		Use:   "scrape [id|file]...",
		Short: "Scrape metadata for one or more movie IDs",
		Long: `Scrape metadata for one or more movie IDs from arguments, a comma-separated list, or an input file.

Examples:
  javinizer scrape IPX-535
  javinizer scrape "IPZZ-123, SSIS-123, ABW-123"
  javinizer scrape IPZZ-123 SSIS-123 ABW-123
  javinizer scrape ids.txt`,
		Args: func(cmd *cobra.Command, args []string) error {
			if requestedJSONOutput(cmd) {
				if len(args) != 1 {
					cmd.SilenceUsage = true
					cmd.SilenceErrors = true
					message := "exactly 1 argument (movie ID) is required"
					if malformed := malformedValueFlag(os.Args[1:]); malformed != "" {
						message = fmt.Sprintf("flag needs an argument: %s", malformed)
					}
					writeJSONError(cmd, unknownErrorEnvelope(message))
					return ErrJSONExit
				}
				return nil
			}
			if len(args) < 1 {
				return fmt.Errorf("requires at least 1 arg(s), only received 0")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			configFile, _ := cmd.Flags().GetString("config")
			return runScrape(cmd, args, configFile)
		},
	}
	scrapeCmd.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		if requestedJSONOutput(cmd) {
			cmd.SilenceUsage = true
			cmd.SilenceErrors = true
			writeJSONError(cmd, unknownErrorEnvelope(err.Error()))
			return ErrJSONExit
		}
		return err
	})
	scrapeCmd.Flags().StringSliceP("scrapers", "s", nil, "Comma-separated subset of enabled scrapers to use (e.g., 'r18dev,dmm'); scraper must be enabled in config.yaml")
	scrapeCmd.Flags().BoolP("force", "f", false, "Force refresh metadata from scrapers (clear cache)")
	scrapeCmd.Flags().String("output", "text", "Output format: 'text' (default) or 'json'. JSON mode requires --scrapers with exactly one scraper and is incompatible with --force. In JSON mode, stdout contains the raw ScraperResult (or the explicit --catalog-names enriched envelope) or an error envelope; all logs go to stderr.")
	scrapeCmd.Flags().String("catalog-names", "", "Opt-in JavLibrary JSON name enrichment from an existing SQLite catalog file; emits raw, enriched and decisions without changing the catalog")
	scrapeCmd.Flags().Bool("scrape-actress", false, "Enable actress scraping (overrides config)")
	scrapeCmd.Flags().Bool("no-scrape-actress", false, "Disable actress scraping (overrides config)")
	scrapeCmd.Flags().Bool("browser", false, "Enable browser mode for DMM video pages (overrides config)")
	scrapeCmd.Flags().Bool("no-browser", false, "Disable browser mode for DMM video pages (overrides config)")
	scrapeCmd.Flags().Int("browser-timeout", 0, "Browser timeout in seconds (overrides config, 0=use config)")
	scrapeCmd.Flags().Bool("actress-db", false, "Enable actress database lookup (overrides config)")
	scrapeCmd.Flags().Bool("no-actress-db", false, "Disable actress database lookup (overrides config)")
	scrapeCmd.Flags().Bool("genre-replacement", false, "Enable genre replacement (overrides config)")
	scrapeCmd.Flags().Bool("no-genre-replacement", false, "Disable genre replacement (overrides config)")
	scrapeCmd.Flags().String("profile", "", "Profile name, slug, or ID to apply")
	return scrapeCmd
}

func requestedJSONOutput(cmd *cobra.Command) bool {
	output, _ := cmd.Flags().GetString("output")
	if output == jsonOutput {
		return true
	}
	return argsRequestJSONOutput(cmd.Flags().Args()) || argsRequestJSONOutput(os.Args[1:])
}

func malformedValueFlag(args []string) string {
	requiresValue := map[string]struct{}{
		"--scrapers":        {},
		"-s":                {},
		"--output":          {},
		"--browser-timeout": {},
		"--config":          {},
		"--catalog-names":   {},
		"--profile":         {},
	}
	for i, arg := range args {
		if _, ok := requiresValue[arg]; !ok {
			continue
		}
		if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
			return arg
		}
	}
	return ""
}

func argsRequestJSONOutput(args []string) bool {
	for i, arg := range args {
		if arg == "--output="+jsonOutput {
			return true
		}
		if arg == "--output" && i+1 < len(args) && args[i+1] == jsonOutput {
			return true
		}
	}
	return false
}

// ApplyFlagOverrides applies CLI flag overrides to the config. Exported for testability.
func ApplyFlagOverrides(cmd *cobra.Command, cfg *config.Config) {
	cfg.Scrapers.Normalize()
	var dmmOpts []models.ScraperOverride
	if cmd.Flags().Changed("scrape-actress") {
		if val, _ := cmd.Flags().GetBool("scrape-actress"); val {
			dmmOpts = append(dmmOpts, models.WithScrapeActress(true))
		}
	}
	if cmd.Flags().Changed("no-scrape-actress") {
		if val, _ := cmd.Flags().GetBool("no-scrape-actress"); val {
			dmmOpts = append(dmmOpts, models.WithScrapeActress(false))
		}
	}
	if cmd.Flags().Changed("browser") {
		if val, _ := cmd.Flags().GetBool("browser"); val {
			dmmOpts = append(dmmOpts, models.WithBrowser(true))
		}
	}
	if cmd.Flags().Changed("no-browser") {
		if val, _ := cmd.Flags().GetBool("no-browser"); val {
			dmmOpts = append(dmmOpts, models.WithBrowser(false))
		}
	}
	if len(dmmOpts) > 0 {
		cfg.Scrapers.ApplyOverride("dmm", dmmOpts...)
	}
	if cmd.Flags().Changed("browser-timeout") {
		if val, _ := cmd.Flags().GetInt("browser-timeout"); val > 0 {
			cfg.Scrapers.Browser.Timeout = val
		}
	}
	if cmd.Flags().Changed("actress-db") {
		if val, _ := cmd.Flags().GetBool("actress-db"); val {
			cfg.Metadata.ActressDatabase.Enabled = true
		}
	}
	if cmd.Flags().Changed("no-actress-db") {
		if val, _ := cmd.Flags().GetBool("no-actress-db"); val {
			cfg.Metadata.ActressDatabase.Enabled = false
		}
	}
	if cmd.Flags().Changed("genre-replacement") {
		if val, _ := cmd.Flags().GetBool("genre-replacement"); val {
			cfg.Metadata.GenreReplacement.Enabled = true
		}
	}
	if cmd.Flags().Changed("no-genre-replacement") {
		if val, _ := cmd.Flags().GetBool("no-genre-replacement"); val {
			cfg.Metadata.GenreReplacement.Enabled = false
		}
	}
}

// BatchItemResult holds the scrape outcome for a single movie ID in a multi-ID scrape.
type BatchItemResult struct {
	ID             string
	Movie          *models.Movie
	ScraperResults []*models.ScraperResult
	Err            error
}

// Run executes the scrape command business logic and returns the scraped movie and results.
// Exported for testing — allows testing business logic without console output.
func Run(ctx context.Context, cmd *cobra.Command, args []string, configFile string, deps *commandutil.CoreDeps) (movie *models.Movie, results []*models.ScraperResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicutil.HandleRecoverWithStack(r)
		}
	}()

	id := args[0]
	cfg, prof, wf, cleanup, err := openScrapeWorkflow(ctx, cmd, configFile, deps)
	if err != nil {
		return nil, nil, err
	}
	defer cleanup()

	forceRefresh, _ := cmd.Flags().GetBool("force")
	scrapersFlag := effectiveScrapeScrapers(cmd, prof)
	return scrapeSingleID(ctx, wf, cfg, id, forceRefresh, scrapersFlag)
}

// RunBatch executes the scrape command for multiple movie IDs sharing a single
// configuration load and dependency lifecycle. Exported for testing.
func RunBatch(ctx context.Context, cmd *cobra.Command, ids []string, configFile string, deps *commandutil.CoreDeps) ([]BatchItemResult, error) {
	return runScrapeBatch(ctx, cmd, ids, configFile, deps, nil)
}

func effectiveScrapeScrapers(cmd *cobra.Command, prof *profile.Profile) []string {
	scrapersFlag, _ := cmd.Flags().GetStringSlice("scrapers")
	if !cmd.Flags().Changed("scrapers") && len(scrapersFlag) == 0 && prof != nil && len(prof.SelectedScrapers) > 0 {
		return append([]string(nil), prof.SelectedScrapers...)
	}
	return scrapersFlag
}

func openScrapeWorkflow(ctx context.Context, cmd *cobra.Command, configFile string, deps *commandutil.CoreDeps) (*config.Config, *profile.Profile, workflow.WorkflowInterface, func(), error) {
	if envConfig := os.Getenv("JAVINIZER_CONFIG"); envConfig != "" && !cmd.Flags().Changed("config") && (configFile == "" || configFile == "configs/config.yaml") {
		configFile = envConfig
	}
	profileKey, _ := cmd.Flags().GetString("profile")
	applyFlags := func(cfg *config.Config) {
		ApplyFlagOverrides(cmd, cfg)
	}

	var cfg *config.Config
	var prof *profile.Profile
	var err error
	if deps != nil && deps.DB != nil && strings.TrimSpace(profileKey) != "" {
		baseCfg, loadErr := config.LoadOrCreate(configFile)
		if loadErr != nil {
			return nil, nil, nil, nil, fmt.Errorf("failed to load config: %w", loadErr)
		}
		config.ApplyEnvironmentOverrides(baseCfg)
		prof, err = commandutil.LoadProfileByKeyWithDB(ctx, deps.DB, profileKey)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		cfg, err = commandutil.ApplyProfileToConfig(baseCfg, prof, applyFlags, "invalid configuration after CLI overrides")
	} else {
		cfg, prof, err = commandutil.ResolveCLIConfigWithProfile(ctx, configFile, "invalid configuration after CLI overrides", profileKey, applyFlags)
	}
	if err != nil {
		return nil, nil, nil, nil, err
	}

	if deps == nil {
		bs, bootstrapErr := commandutil.BootstrapScrapeOnly(cfg)
		if bootstrapErr != nil {
			return nil, nil, nil, nil, fmt.Errorf("failed to bootstrap: %w", bootstrapErr)
		}
		return cfg, prof, bs.Workflow, func() { _ = bs.Close() }, nil
	}

	_, wf, err := workflow.NewScrapeOnlyWorkflowFromRepos(cfg, deps.ScraperRegistry, deps.DB.Repositories())
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("failed to create factory config: %w", err)
	}
	return cfg, prof, wf, func() {}, nil
}

func scrapeSingleID(ctx context.Context, wf workflow.WorkflowInterface, cfg *config.Config, id string, forceRefresh bool, scrapersFlag []string) (*models.Movie, []*models.ScraperResult, error) {
	scrapeCtx := ctx
	if cfg.Scrapers.RequestTimeoutSeconds > 0 {
		resolved := timeout.FromConfig("scrapers.request_timeout_seconds", cfg.Scrapers.RequestTimeoutSeconds, 0)
		var cancel context.CancelFunc
		scrapeCtx, cancel = context.WithTimeout(ctx, resolved.Duration)
		defer cancel()
	}
	result, _, err := wf.Scrape(scrapeCtx, scrape.ScrapeCmd{
		MovieID:          id,
		ForceRefresh:     forceRefresh,
		SelectedScrapers: scrapersFlag,
	})
	if scrapeCtx.Err() != nil {
		return nil, nil, fmt.Errorf("scrape timed out")
	}
	if err != nil {
		if result != nil && result.Movie != nil {
			return result.Movie, result.ScraperResults, err
		}
		return nil, nil, err
	}
	if result.Status == scrape.StatusFailed {
		errMsg := "scrape failed"
		if result.Message != "" {
			errMsg = result.Message
		}
		return nil, nil, fmt.Errorf("%s", errMsg)
	}
	return result.Movie, result.ScraperResults, nil
}

func runScrapeBatch(ctx context.Context, cmd *cobra.Command, ids []string, configFile string, deps *commandutil.CoreDeps, onItem func(BatchItemResult)) (items []BatchItemResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = panicutil.HandleRecoverWithStack(r)
		}
	}()

	cfg, prof, wf, cleanup, err := openScrapeWorkflow(ctx, cmd, configFile, deps)
	if err != nil {
		return nil, err
	}
	defer cleanup()

	forceRefresh, _ := cmd.Flags().GetBool("force")
	scrapersFlag := effectiveScrapeScrapers(cmd, prof)
	items = make([]BatchItemResult, 0, len(ids))
	for _, id := range ids {
		if ctx.Err() != nil {
			return items, fmt.Errorf("scrape canceled: %w", ctx.Err())
		}
		movie, results, scrapeErr := scrapeSingleID(ctx, wf, cfg, id, forceRefresh, scrapersFlag)
		if ctx.Err() != nil {
			return items, fmt.Errorf("scrape canceled: %w", ctx.Err())
		}
		item := BatchItemResult{
			ID:             id,
			Movie:          movie,
			ScraperResults: results,
			Err:            scrapeErr,
		}
		items = append(items, item)
		if onItem != nil {
			onItem(item)
		}
	}
	return items, nil
}

func runScrape(cmd *cobra.Command, args []string, configFile string) error {
	outputFlag, _ := cmd.Flags().GetString("output")
	if outputFlag == jsonOutput {
		return runScrapeJSON(cmd, args, configFile)
	}
	if outputFlag != "text" {
		return fmt.Errorf("invalid output value: must be 'text' or 'json'")
	}
	if cmd.Flags().Changed("catalog-names") {
		return fmt.Errorf("--catalog-names requires --output json and --scrapers javlibrary")
	}

	ids, err := resolveScrapeIDs(args)
	if err != nil {
		return err
	}
	if len(ids) == 1 {
		movie, results, runErr := Run(cmd.Context(), cmd, ids, configFile, nil)
		if runErr != nil {
			return runErr
		}
		formatter.WriteMovie(cmd.OutOrStdout(), movie, results)
		return nil
	}

	var succeeded, failed int
	_, err = runScrapeBatch(cmd.Context(), cmd, ids, configFile, nil, func(item BatchItemResult) {
		if item.Err != nil {
			failed++
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Error scraping %s: %v\n", item.ID, item.Err)
			return
		}
		succeeded++
		formatter.WriteMovie(cmd.OutOrStdout(), item.Movie, item.ScraperResults)
	})
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(cmd.OutOrStdout(), "\nScraped %d/%d movies (%d failed)\n", succeeded, len(ids), failed)
	if failed > 0 {
		return fmt.Errorf("failed to scrape %d of %d movie(s)", failed, len(ids))
	}
	return nil
}

func runScrapeJSON(cmd *cobra.Command, args []string, configFile string) error {
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	scrapersFlag, _ := cmd.Flags().GetStringSlice("scrapers")
	forceRefresh, _ := cmd.Flags().GetBool("force")
	if err := validateJSONMode(scrapersFlag, forceRefresh); err != nil {
		writeJSONError(cmd, unknownErrorEnvelope(err.Error()))
		return ErrJSONExit
	}

	catalogPath, _ := cmd.Flags().GetString("catalog-names")
	if cmd.Flags().Changed("catalog-names") && (strings.TrimSpace(catalogPath) == "" || scrapersFlag[0] != "javlibrary") {
		writeJSONError(cmd, unknownErrorEnvelope("--catalog-names requires a non-empty SQLite file path and --scrapers javlibrary"))
		return ErrJSONExit
	}
	var catalog *catalogname.Snapshot
	if catalogPath != "" {
		var err error
		catalog, err = catalogname.Load(cmd.Context(), catalogPath)
		if err != nil {
			writeJSONError(cmd, unknownErrorEnvelope(fmt.Sprintf("failed to read name catalog: %v", err)))
			return ErrJSONExit
		}
	}
	ids, err := resolveScrapeIDs(args)
	if err != nil {
		writeJSONError(cmd, unknownErrorEnvelope(err.Error()))
		return ErrJSONExit
	}
	if len(ids) != 1 {
		writeJSONError(cmd, unknownErrorEnvelope("json output supports only a single movie ID"))
		return ErrJSONExit
	}
	id := ids[0]

	// B3: Respect JAVINIZER_CONFIG env var like initConfig() does.
	if envConfig := os.Getenv("JAVINIZER_CONFIG"); envConfig != "" {
		configFile = envConfig
	}

	// B1: Initialize logger to stderr-only before any code that might log,
	// preventing stdout contamination of the JSON output.
	// Honor the --verbose flag like initConfig() does.
	logLevel := "warn"
	if verbose, _ := cmd.Flags().GetBool("verbose"); verbose {
		logLevel = "debug"
	}
	loggingCfg := &logging.Config{Output: "stderr", Level: logLevel}
	if err := initJSONStderrLogger(loggingCfg); err != nil {
		_ = logging.SetOutput(os.Stderr)
	}

	profileKey, _ := cmd.Flags().GetString("profile")
	cfg, _, err := commandutil.ResolveCLIConfigWithProfile(cmd.Context(), configFile, "invalid configuration", profileKey, func(cfg *config.Config) {
		ApplyFlagOverrides(cmd, cfg)
	})
	if err != nil {
		writeJSONError(cmd, unknownErrorEnvelope(err.Error()))
		return ErrJSONExit
	}

	// Apply configured umask (normally done by initConfig, which JSON mode skips)
	if cfg.System.Umask != "" {
		if mask, err := strconv.ParseUint(cfg.System.Umask, 8, 32); err == nil {
			applyUmask(int(mask))
		}
	}

	// Re-init logger with the user's config, but remove any stdout target
	// to keep stdout clean for JSON output. Append stderr so diagnostics are
	// still visible. Preserve format and rotation settings.
	logOutput := removeStdoutFromLogOutput(cfg.Logging.Output)
	if logOutput == "" {
		logOutput = "stderr"
	} else if !hasOutputToken(logOutput, "stderr") {
		logOutput = logOutput + ",stderr"
	}
	logLevel = cfg.Logging.Level
	if verbose, _ := cmd.Flags().GetBool("verbose"); verbose {
		logLevel = "debug"
	}
	loggingCfg = &logging.Config{
		Output:     logOutput,
		Level:      logLevel,
		Format:     cfg.Logging.Format,
		MaxSizeMB:  cfg.Logging.MaxSizeMB,
		MaxBackups: cfg.Logging.MaxBackups,
		MaxAgeDays: cfg.Logging.MaxAgeDays,
		Compress:   cfg.Logging.Compress,
	}
	if err := logging.InitLogger(loggingCfg); err != nil {
		writeJSONError(cmd, unknownErrorEnvelope(fmt.Sprintf("failed to initialize logger: %v", err)))
		return ErrJSONExit
	}

	deps, err := bootstrapQueryOnlyDeps(cfg)
	if err != nil {
		writeJSONError(cmd, unknownErrorEnvelope(fmt.Sprintf("failed to bootstrap: %v", err)))
		return ErrJSONExit
	}
	defer func() { _ = deps.Close() }()

	engine := scrape.NewQueryOnly(deps.ScraperRegistry)

	scrapeCtx := cmd.Context()
	if cfg.Scrapers.RequestTimeoutSeconds > 0 {
		resolved := timeout.FromConfig("scrapers.request_timeout_seconds", cfg.Scrapers.RequestTimeoutSeconds, 0)
		var cancel context.CancelFunc
		scrapeCtx, cancel = context.WithTimeout(scrapeCtx, resolved.Duration)
		defer cancel()
	}

	result, scraperErr := engine.QueryRaw(scrapeCtx, id, scrapersFlag[0])

	if ctxErr := scrapeCtx.Err(); ctxErr != nil {
		scraperErr = contextErrorForJSON(ctxErr)
	}

	if scraperErr != nil {
		writeJSONError(cmd, jsonErrorWrapper{Error: scraperErrorToEnvelope(scraperErr)})
		return ErrJSONExit
	}

	// F1: Handle nil result (scraper returned nil, nil)
	if result == nil {
		writeJSONError(cmd, unknownErrorEnvelope("scraper returned no result"))
		return ErrJSONExit
	}

	var output any = result
	if catalog != nil {
		output = enrichCatalogNames(result, catalog)
	}
	data, err := marshalScraperResult(output)
	if err != nil {
		writeJSONError(cmd, unknownErrorEnvelope(fmt.Sprintf("failed to marshal result: %v", err)))
		return ErrJSONExit
	}
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(data))
	return nil
}

func contextErrorForJSON(err error) *models.ScraperError {
	message := err.Error()
	return &models.ScraperError{
		Kind:      models.ScraperErrorKindUnavailable,
		Message:   message,
		Cause:     err,
		Retryable: true,
		Temporary: true,
	}
}

// hasOutputToken checks if a comma-separated output string contains an exact
// token match (e.g. "stderr"), avoiding false positives on substrings like
// "/var/log/javinizer-stderr.log".
func hasOutputToken(output, token string) bool {
	for _, part := range strings.Split(output, ",") {
		if strings.TrimSpace(part) == token {
			return true
		}
	}
	return false
}

// removeStdoutFromLogOutput parses a comma-separated log output string and
// removes any "stdout" entries, returning the remaining outputs joined.
func removeStdoutFromLogOutput(output string) string {
	if output == "" {
		return ""
	}
	parts := strings.Split(output, ",")
	var filtered []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" && p != "stdout" {
			filtered = append(filtered, p)
		}
	}
	return strings.Join(filtered, ",")
}

func validateJSONMode(scrapersFlag []string, forceRefresh bool) error {
	if len(scrapersFlag) != 1 {
		return fmt.Errorf("json output requires --scrapers with exactly one scraper")
	}
	if strings.TrimSpace(scrapersFlag[0]) == "" {
		return fmt.Errorf("json output requires --scrapers with a non-empty scraper name")
	}
	if forceRefresh {
		return fmt.Errorf("json output is incompatible with --force")
	}
	return nil
}

// ErrJSONExit is a sentinel error that signals the JSON path already wrote
// its error envelope to stdout; the caller should exit 1 without printing
// anything else.
// ErrJSONExit is a sentinel error that signals the JSON path already wrote
// its error envelope to stdout; the caller should exit 1 without printing
// anything else.
var ErrJSONExit = fmt.Errorf("json error already emitted")

// writeJSONError marshals and writes a JSON error envelope to the command's stdout.
func writeJSONError(cmd *cobra.Command, wrap jsonErrorWrapper) {
	data, _ := json.Marshal(wrap)
	_, _ = fmt.Fprintln(cmd.OutOrStdout(), string(data))
}
