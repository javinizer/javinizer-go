package workflow

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	httpclient "github.com/javinizer/javinizer-go/internal/httpclient"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scanner"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
)

// ScraperResolver combines scraper instance resolution with download proxy lookup.
type ScraperResolver interface {
	scrape.ScraperInstanceResolver
	CollectDownloadProxyResolvers(priority []string) []models.DownloadProxyResolver
}

// workflowFactoryConfig holds pre-constructed domain objects for WorkflowFactory.
// Callers starting from *config.Config should use NewFactoryConfigFromRepos.
type workflowFactoryConfig struct {
	MaxFilesPerScan int
	DownloadHTTPCfg downloader.HTTPClientConfig

	PreviewCfg PreviewConfig
	ApplyCfg   ApplyConfig

	Fs             afero.Fs
	TemplateEngine *template.Engine

	Matcher      matcher.MatcherInterface
	Scanner      scanner.ScannerInterface
	ScannerCfg   scanner.Config
	Organizer    organizer.OrganizerInterface
	NFOGenerator nfo.GeneratorInterface
	Downloader   downloader.DownloaderInterface
	HTTPClient   httpclient.HTTPClient
	PosterGen    poster.PosterGenerator
	Scraper      scrape.ScraperInterface
	Aggregator   aggregator.AggregatorInterface

	database.Repositories

	AllowRevert bool
	NFOCfg      *nfo.Config

	OperationMode *operationmode.OperationMode

	// Logger defaults to logging.GlobalLogger() when nil.
	Logger logging.Logger
}

// resolveLogger returns l or logging.GlobalLogger() when nil.
func resolveLogger(l logging.Logger) logging.Logger {
	if l == nil {
		return logging.GlobalLogger()
	}
	return l
}

// WorkflowComponents holds a Workflow and its supporting components returned
// by NewWorkflowFactory + .NewWorkflow().
type WorkflowComponents struct {
	Workflow  WorkflowInterface
	Matcher   matcher.MatcherInterface
	Scanner   scanner.ScannerInterface
	PosterGen poster.PosterGenerator
}

// domainConfigs holds the narrow configs extracted from *config.Config by each
// domain package's ConfigFromAppConfig bridge. Created by extractDomainConfigs.
type domainConfigs struct {
	nfoNameCfg  nfo.NFONameConfig // Pre-constructed, shared across nfo/organizer/downloader bridges
	snCfg       *scanner.Config
	matchCfg    *matcher.Config
	orgCfg      *organizer.Config
	nfoCfg      *nfo.Config
	downloadCfg *downloader.Config
	scrapeCfg   *scrape.Config
	aggCfg      *aggregator.Config
	translation scrape.Translator
}

// extractDomainConfigs reads narrow domain configs from cfg via each package's
// ConfigFromAppConfig bridge, constructing NFONameConfig once for shared use.
func extractDomainConfigs(cfg *config.Config) domainConfigs {
	nfoNameCfg := nfo.NFONameConfigFromAppConfig(cfg)
	return domainConfigs{
		nfoNameCfg:  nfoNameCfg,
		snCfg:       scanner.ConfigFromAppConfig(cfg),
		matchCfg:    matcher.ConfigFromAppConfig(cfg),
		orgCfg:      organizer.ConfigFromAppConfig(cfg, nfoNameCfg),
		nfoCfg:      nfo.ConfigFromAppConfig(cfg, nfoNameCfg),
		downloadCfg: downloader.ConfigFromAppConfig(cfg, nfoNameCfg),
		scrapeCfg:   scrape.ConfigFromAppConfig(cfg),
		aggCfg:      aggregator.ConfigFromAppConfig(cfg),
		translation: scrape.NewTranslatorFromApp(&cfg.Metadata.Translation),
	}
}

// buildDownloadHTTPCfg constructs the HTTP client configuration for the downloader,
// including proxy resolution and timeout defaults.
func buildDownloadHTTPCfg(cfg *config.Config, downloadCfg *downloader.Config, scrapeCfg *scrape.Config, registry ScraperResolver) downloader.HTTPClientConfig {
	var downloadProxyProfile *models.ProxyProfile
	scrapersProxyCfg := &cfg.Scrapers.Proxy
	if cfg.Output.Download.DownloadProxy.Enabled {
		resolved := models.ResolveScraperProxy(*scrapersProxyCfg, &cfg.Output.Download.DownloadProxy)
		if resolved != nil && resolved.URL != "" {
			downloadProxyProfile = resolved
		}
	}
	globalProxyProfile := models.ResolveGlobalProxy(*scrapersProxyCfg)

	proxyResolvers := registry.CollectDownloadProxyResolvers(scrapeCfg.ScrapersPriority)

	downloadTimeout := downloadCfg.DownloadTimeout
	return downloader.HTTPClientConfig{
		Timeout:           time.Duration(downloadTimeout) * time.Second,
		DownloadProxy:     downloadProxyProfile,
		ProxyResolvers:    proxyResolvers,
		GlobalProxy:       globalProxyProfile,
		GlobalProxyConfig: scrapersProxyCfg,
	}
}

// buildScanner constructs a scanner from its narrow config.
func buildScanner(fs afero.Fs, snCfg *scanner.Config) scanner.ScannerInterface {
	return scanner.NewScanner(fs, snCfg)
}

// buildScraper constructs the scraper and aggregator with narrow repo interfaces.
func buildScraper(scrapeCfg *scrape.Config, aggCfg *aggregator.Config, translator scrape.Translator, registry ScraperResolver, content database.ContentRepos, replacement database.ReplacementRepos) (scrape.ScraperInterface, aggregator.AggregatorInterface, error) {
	if content.MovieRepo == nil {
		return nil, nil, fmt.Errorf("buildScraper: movieRepo must not be nil")
	}
	agg := aggregator.New(aggCfg,
		aggregator.NewGenreProcessor(aggCfg.Metadata, replacement.GenreReplacementRepo),
		aggregator.NewWordProcessor(aggCfg.Metadata, replacement.WordReplacementRepo),
		aggregator.NewAliasResolver(aggCfg.Metadata, content.ActressAliasRepo),
	)
	return scrape.New(registry, agg, content.ActressRepo, content.MovieRepo, scrapeCfg, translator), agg, nil
}

// buildMatcher constructs a matcher from its narrow config.
func buildMatcher(matchCfg *matcher.Config) (matcher.MatcherInterface, error) {
	m, err := matcher.NewMatcher(matchCfg)
	if err != nil {
		return nil, fmt.Errorf("buildMatcher: %w", err)
	}
	return m, nil
}

func newForcedRenameStrategyResolver(fs afero.Fs, orgCfg *organizer.Config, m matcher.MatcherInterface, engine *template.Engine) StrategyResolverFunc {
	return func(operationMode operationmode.OperationMode) organizer.OperationStrategy {
		strategyCfg := organizer.Config{OperationMode: operationMode, RenameFile: true}
		if orgCfg != nil {
			strategyCfg = *orgCfg
			strategyCfg.OperationMode = operationMode
			strategyCfg.RenameFile = true
		}
		return organizer.ResolveStrategy(fs, &strategyCfg, m, engine)
	}
}

func buildOrganizer(fs afero.Fs, orgCfg *organizer.Config, engine *template.Engine, m matcher.MatcherInterface) organizer.OrganizerInterface {
	return organizer.NewOrganizer(fs, orgCfg, engine, m)
}

// newStrategyResolver returns a closure that clones orgCfg with the requested OperationMode.
func newStrategyResolver(fs afero.Fs, orgCfg *organizer.Config, m matcher.MatcherInterface, engine *template.Engine) StrategyResolverFunc {
	return func(operationMode operationmode.OperationMode) organizer.OperationStrategy {
		if orgCfg != nil {
			strategyCfg := *orgCfg
			strategyCfg.OperationMode = operationMode
			return organizer.ResolveStrategy(fs, &strategyCfg, m, engine)
		}
		strategyCfg := &organizer.Config{OperationMode: operationMode}
		return organizer.ResolveStrategy(fs, strategyCfg, m, engine)
	}
}

func buildNFO(fs afero.Fs, nfoCfg *nfo.Config, engine *template.Engine) nfo.GeneratorInterface {
	nfoConfig := *nfoCfg
	nfoConfig.TemplateEngine = engine
	return nfo.NewGenerator(fs, &nfoConfig)
}

// buildDownloader constructs the media downloader and its HTTP client.
func buildDownloader(httpCfg downloader.HTTPClientConfig, fs afero.Fs, downloadCfg *downloader.Config, engine *template.Engine) (downloader.DownloaderInterface, httpclient.HTTPClient) {
	httpClient := downloader.NewHTTPClient(httpCfg)
	return downloader.NewDownloader(httpClient, fs, downloadCfg, engine), httpClient
}

// buildPosterGenerator constructs the poster generator from its dependencies.
func buildPosterGenerator(fs afero.Fs, scrapeCfg *scrape.Config, httpClient httpclient.HTTPClient, idleTimeout time.Duration, globalProxy, downloadProxy models.ProxyConfig, resolvers []models.DownloadProxyResolver, trustedMediaCIDRs ...string) poster.PosterGenerator {
	posterManager := poster.NewPosterManager(fs, scrapeCfg.TempDir, httpClient, idleTimeout).WithSSRFCheck(func(rawURL string) error {
		return httpclient.CheckMediaURL(rawURL, globalProxy, downloadProxy, resolvers, trustedMediaCIDRs...)
	})
	return poster.NewScrapePosterGenerator(posterManager, scrapeCfg.UserAgent, scrapeCfg.Referer)
}

// ScraperConstructionError marks a scraper-only construction failure so callers
// such as scan-only workflows can proceed with a nil Scraper.
type ScraperConstructionError struct {
	err error
}

func (e *ScraperConstructionError) Error() string { return e.err.Error() }
func (e *ScraperConstructionError) Unwrap() error { return e.err }

// NewScraperConstructionError wraps a scraper construction error.
func NewScraperConstructionError(err error) *ScraperConstructionError {
	return &ScraperConstructionError{err: err}
}

// buildOrchestratorConfigs constructs PreviewConfig and ApplyConfig from domain configs.
func buildOrchestratorConfigs(cfg *config.Config, dcs domainConfigs, fs afero.Fs, fileMatcher matcher.MatcherInterface, sharedEngine *template.Engine) (PreviewConfig, ApplyConfig) {
	previewCfg := PreviewConfig{
		PathCfg: PreviewPathConfig{
			MediaFormatConfig: dcs.orgCfg.MediaFormatConfig,
		},
		ResolveStrategy:             newStrategyResolver(fs, dcs.orgCfg, fileMatcher, sharedEngine),
		ResolveForcedRenameStrategy: newForcedRenameStrategyResolver(fs, dcs.orgCfg, fileMatcher, sharedEngine),
		NFOEnabled:                  cfg.Metadata.NFO.Feature.Enabled,
		NFOPerFile:                  dcs.nfoCfg.PerFile,
		DisplayTitle:                cfg.Metadata.NFO.Format.DisplayTitle,
		OpMode:                      cfg.Output.GetOperationMode(),
		MaxPathLength:               cfg.Output.Template.MaxPathLength,
		UseCreditedName:             cfg.Metadata.NFO.Feature.UseCreditedName,
		Downloads: downloadToggles{
			Poster:      cfg.Output.Download.DownloadPoster,
			Cover:       cfg.Output.Download.DownloadCover,
			Extrafanart: cfg.Output.Download.DownloadExtrafanart,
			Trailer:     cfg.Output.Download.DownloadTrailer,
		},
	}
	applyCfg := ApplyConfig{
		NFONameCfg:   dcs.nfoNameCfg,
		DisplayTitle: cfg.Metadata.NFO.Format.DisplayTitle,
	}
	return previewCfg, applyCfg
}

// NewFactoryConfigFromRepos builds all domain objects from cfg, registry, and repos.
func NewFactoryConfigFromRepos(cfg *config.Config, registry ScraperResolver, repos database.Repositories) (workflowFactoryConfig, error) {
	if cfg == nil || isNilScraperResolver(registry) {
		return workflowFactoryConfig{Repositories: repos}, fmt.Errorf("NewFactoryConfigFromRepos: cfg and registry must not be nil")
	}

	// Step 1: Extract narrow configs from monolith.
	dcs := extractDomainConfigs(cfg)

	// Step 2: Build download HTTP client config.
	downloadHTTPCfg := buildDownloadHTTPCfg(cfg, dcs.downloadCfg, dcs.scrapeCfg, registry)

	// Step 3: Construct shared infrastructure.
	fs := afero.NewOsFs()
	sharedEngine := template.NewEngine()

	// Step 4: Construct domain objects via named steps.
	fileMatcher, err := buildMatcher(dcs.matchCfg)
	if err != nil {
		return workflowFactoryConfig{}, err
	}
	fileScanner := buildScanner(fs, dcs.snCfg)
	fileOrganizer := buildOrganizer(fs, dcs.orgCfg, sharedEngine, fileMatcher)
	nfoGenerator := buildNFO(fs, dcs.nfoCfg, sharedEngine)
	mediaDownloader, httpClient := buildDownloader(downloadHTTPCfg, fs, dcs.downloadCfg, sharedEngine)
	posterIdleTimeout := time.Duration(dcs.downloadCfg.DownloadTimeout) * time.Second
	posterHTTPClient := httpclient.NewAdaptiveMediaProxyHTTPClient(cfg.Scrapers.Proxy, cfg.Output.Download.DownloadProxy, downloadHTTPCfg.ProxyResolvers, 0, posterIdleTimeout, cfg.Scrapers.TrustedMediaCIDRs...)
	posterGen := buildPosterGenerator(fs, dcs.scrapeCfg, posterHTTPClient, posterIdleTimeout, cfg.Scrapers.Proxy, cfg.Output.Download.DownloadProxy, downloadHTTPCfg.ProxyResolvers, cfg.Scrapers.TrustedMediaCIDRs...)

	scraperObj, agg, scraperErr := buildScraper(dcs.scrapeCfg, dcs.aggCfg, dcs.translation, registry, repos.ContentRepos, repos.ReplacementRepos)
	previewCfg, applyCfg := buildOrchestratorConfigs(cfg, dcs, fs, fileMatcher, sharedEngine)

	baseFC := workflowFactoryConfig{
		MaxFilesPerScan: cfg.API.Security.MaxFilesPerScan,
		DownloadHTTPCfg: downloadHTTPCfg,
		PreviewCfg:      previewCfg,
		ApplyCfg:        applyCfg,
		Fs:              fs,
		TemplateEngine:  sharedEngine,

		Matcher:      fileMatcher,
		Scanner:      fileScanner,
		ScannerCfg:   *dcs.snCfg,
		Organizer:    fileOrganizer,
		NFOGenerator: nfoGenerator,
		Downloader:   mediaDownloader,
		HTTPClient:   httpClient,
		PosterGen:    posterGen,
		Repositories: repos,
		AllowRevert:  dcs.orgCfg.AllowRevert,
		NFOCfg:       dcs.nfoCfg,
	}

	if scraperErr != nil {
		// Return assembled non-scraper deps so scan-only workflows remain usable.
		baseFC.Scraper = nil
		baseFC.Aggregator = nil
		return baseFC, NewScraperConstructionError(fmt.Errorf("scraper construction failed: %w", scraperErr))
	}

	baseFC.Scraper = scraperObj
	baseFC.Aggregator = agg
	return baseFC, nil
}

func isNilScraperResolver(r ScraperResolver) bool {
	if r == nil {
		return true
	}
	v := reflect.ValueOf(r)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// NewWorkflowFactoryFromRepos builds the shared factory from application
// settings. A scraper-only construction failure is returned alongside a
// usable factory so callers can diagnose it and still offer scan-only work.
// Other failures leave no factory.
func NewWorkflowFactoryFromRepos(cfg *config.Config, registry ScraperResolver, repos database.Repositories) (*WorkflowFactory, error) {
	fc, configErr := NewFactoryConfigFromRepos(cfg, registry, repos)
	var scraperErr *ScraperConstructionError
	if configErr != nil && !errors.As(configErr, &scraperErr) {
		return nil, configErr
	}
	factory, factoryErr := NewWorkflowFactory(fc)
	return factory, errors.Join(configErr, factoryErr)
}

// NewStrictWorkflowFactoryFromRepos builds a factory only if configuration
// and factory construction both succeed. Unlike NewWorkflowFactoryFromRepos,
// it rejects partial configuration and returns the first error unchanged.
func NewStrictWorkflowFactoryFromRepos(cfg *config.Config, registry ScraperResolver, repos database.Repositories) (*WorkflowFactory, error) {
	fc, err := NewFactoryConfigFromRepos(cfg, registry, repos)
	if err != nil {
		return nil, err
	}
	return NewWorkflowFactory(fc)
}

// NewScrapeOnlyWorkflowFromRepos builds a strict repo-backed factory and its
// scrape-only workflow. The successful config producer supplies both the
// matcher and scraper; generic factories still validate their inputs.
func NewScrapeOnlyWorkflowFromRepos(cfg *config.Config, registry ScraperResolver, repos database.Repositories) (*WorkflowFactory, WorkflowInterface, error) {
	fc, err := NewFactoryConfigFromRepos(cfg, registry, repos)
	if err != nil {
		return nil, nil, err
	}
	factory := buildWorkflowFactory(fc)
	return factory, factory.buildScrapeOnlyWorkflow(), nil
}

// WorkflowFactory caches the shared read-only dependency graph and creates
// per-call Workflow instances (only RevertLog varies per jobID).
// Replacement caches can be refreshed in-place via ReloadReplacementCaches.
type WorkflowFactory struct {
	fc workflowFactoryConfig

	cachedScrape    scrapeOrchestrator
	cachedCompare   compareOrchestrator
	cachedPreview   previewOrchestrator
	cachedScanMatch scanAndMatchOrchestrator
}

// NewWorkflowFactory builds a WorkflowFactory supporting all workflow modes.
// Only Matcher is required; missing optional deps use no-op placeholders validated per mode.
func NewWorkflowFactory(fc workflowFactoryConfig) (*WorkflowFactory, error) {
	if fc.Matcher == nil {
		return nil, fmt.Errorf("dependencies: matcher must not be nil")
	}
	return buildWorkflowFactory(fc), nil
}

func buildWorkflowFactory(fc workflowFactoryConfig) *WorkflowFactory {
	if fc.Logger == nil {
		fc.Logger = logging.GlobalLogger()
	}

	var cachedScrape scrapeOrchestrator
	if fc.Scraper != nil {
		cachedScrape = newScrapeOrchestrator(fc.Scraper, fc.MovieRepo, fc.PreviewCfg.DisplayTitle, fc.TemplateEngine, fc.ApplyCfg.NFONameCfg, fc.Logger)
	} else {
		cachedScrape = noOpScrapeOrchestrator{}
	}

	var cachedCompare compareOrchestrator
	if fc.Scraper != nil {
		cachedCompare = newCompareOrchestrator(fc.Fs, fc.Scraper, fc.Logger)
	} else {
		cachedCompare = noOpCompareOrchestrator{}
	}

	cachedPreview := newPreviewOrchestrator(fc.Fs, fc.Matcher, fc.PreviewCfg, fc.ApplyCfg.NFONameCfg, fc.TemplateEngine, fc.Logger)

	cachedScanMatch := newScanAndMatchOrchestrator(fc.Scanner, fc.ScannerCfg, fc.Fs, fc.Matcher, fc.MaxFilesPerScan, fc.Logger)

	return &WorkflowFactory{
		fc:              fc,
		cachedScrape:    cachedScrape,
		cachedCompare:   cachedCompare,
		cachedPreview:   cachedPreview,
		cachedScanMatch: cachedScanMatch,
	}
}

// NewWorkflow returns a full Workflow with a fresh RevertLog for jobID.
func (f *WorkflowFactory) NewWorkflow(jobID string) (WorkflowInterface, error) {
	if _, ok := f.cachedScrape.(noOpScrapeOrchestrator); ok {
		return nil, fmt.Errorf("workflow: scraper must not be nil for full workflow")
	}
	if f.fc.Organizer == nil {
		return nil, fmt.Errorf("workflow: organizer must not be nil for full workflow")
	}
	if f.fc.Downloader == nil {
		return nil, fmt.Errorf("workflow: downloader must not be nil for full workflow")
	}
	if f.fc.MovieRepo == nil {
		return nil, fmt.Errorf("workflow: movieRepo must not be nil for full workflow")
	}
	if f.fc.BatchFileOpRepo == nil {
		return nil, fmt.Errorf("workflow: batchFileOpRepo must not be nil for full workflow")
	}

	revertLogCfg := RevertLogConfig{
		AllowRevert: f.fc.AllowRevert,
		NFOCfg:      f.fc.NFOCfg,
	}
	revertLog := NewRevertLogFromConfig(f.fc.BatchFileOpRepo, &revertLogCfg, jobID, f.fc.Fs, f.fc.TemplateEngine, f.fc.Logger)

	apply := newApplyOrchestrator(f.fc.Fs, f.fc.Organizer, f.fc.Downloader, f.fc.NFOGenerator, f.fc.ApplyCfg, f.fc.TemplateEngine, revertLog, f.fc.MovieTagRepo, f.fc.Logger)

	wf := &Workflow{
		scrape:    f.cachedScrape,
		apply:     apply,
		compare:   f.cachedCompare,
		preview:   f.cachedPreview,
		scanMatch: f.cachedScanMatch,
	}

	return wf, nil
}

// NewScrapeOnlyWorkflow returns a scrape-only Workflow using the cached sub-graph.
func (f *WorkflowFactory) NewScrapeOnlyWorkflow() (WorkflowInterface, error) {
	if _, ok := f.cachedScrape.(noOpScrapeOrchestrator); ok {
		return nil, fmt.Errorf("scrape-only workflow: scraper must not be nil")
	}
	return f.buildScrapeOnlyWorkflow(), nil
}

func (f *WorkflowFactory) buildScrapeOnlyWorkflow() *Workflow {
	return &Workflow{
		scrape:    f.cachedScrape,
		apply:     noOpApplyOrchestrator{},
		compare:   f.cachedCompare,
		preview:   noOpPreviewOrchestrator{},
		scanMatch: f.cachedScanMatch,
	}
}

// NewScanOnlyWorkflow returns a scan-only Workflow using the cached scanner and matcher.
func (f *WorkflowFactory) NewScanOnlyWorkflow() WorkflowInterface {

	return &Workflow{
		scrape:    noOpScrapeOrchestrator{},
		apply:     noOpApplyOrchestrator{},
		compare:   noOpCompareOrchestrator{},
		preview:   noOpPreviewOrchestrator{},
		scanMatch: f.cachedScanMatch,
	}
}

// PosterGen returns the cached PosterGenerator.
func (f *WorkflowFactory) PosterGen() poster.PosterGenerator {
	return f.fc.PosterGen
}

// Matcher returns the cached MatcherInterface.
func (f *WorkflowFactory) Matcher() matcher.MatcherInterface {
	return f.fc.Matcher
}

// Scanner returns the cached ScannerInterface.
func (f *WorkflowFactory) Scanner() scanner.ScannerInterface {
	return f.fc.Scanner
}

// MaxFilesPerScan returns the per-scan file limit this factory was built with.
func (f *WorkflowFactory) MaxFilesPerScan() int {
	return f.fc.MaxFilesPerScan
}

// ReloadReplacementCaches refreshes the aggregator's genre, word, and alias
// caches atomically without rebuilding the factory.
func (f *WorkflowFactory) ReloadReplacementCaches(ctx context.Context) {
	if f == nil || f.fc.Aggregator == nil {
		return
	}
	f.fc.Aggregator.ReloadReplacementCaches(ctx)
}

// RenderDisplayTitle renders the configured display_title template for movie
// without mutating it.
func (f *WorkflowFactory) RenderDisplayTitle(ctx context.Context, movie *models.Movie) string {
	if f == nil || movie == nil {
		return ""
	}
	rendered := *movie
	ApplyDisplayTitleFromSource(ctx, &rendered, movie, f.fc.ApplyCfg.DisplayTitle, f.fc.TemplateEngine, f.fc.ApplyCfg.NFONameCfg)
	return rendered.DisplayTitle
}
