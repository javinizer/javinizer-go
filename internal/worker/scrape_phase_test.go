package worker

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/progress"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Stub implementations for testing ScrapePhase without *BatchJob.

type stubBroadcaster struct {
	events []JobEvent
	closed bool
	mu     sync.Mutex
}

func (s *stubBroadcaster) Send(event JobEvent) {
	s.mu.Lock()
	s.events = append(s.events, event)
	s.mu.Unlock()
}

func (s *stubBroadcaster) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *stubBroadcaster) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

type stubUpdater struct {
	resultstore.Store
	results    map[string]*resultstore.MovieResult
	provenance map[string]*resultstore.ProvenanceData
	mu         sync.Mutex
}

var _ resultstore.Store = (*stubUpdater)(nil)

func newStubUpdater() *stubUpdater {
	return &stubUpdater{
		Store:      resultstore.New(0, nil),
		results:    make(map[string]*resultstore.MovieResult),
		provenance: make(map[string]*resultstore.ProvenanceData),
	}
}

func (s *stubUpdater) UpdateFileResult(fp string, r *resultstore.MovieResult) {
	s.mu.Lock()
	s.results[fp] = r
	s.mu.Unlock()
}

func (s *stubUpdater) UpsertFileResultWithProvenance(fp string, r *resultstore.MovieResult, prov *resultstore.ProvenanceData) {
	s.mu.Lock()
	s.results[fp] = r
	if prov != nil {
		s.provenance[fp] = prov
	}
	s.mu.Unlock()
}

func (s *stubUpdater) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.results[fp]
	if r == nil {
		return nil, fmt.Errorf("not found: %s", fp)
	}
	return r, nil
}

func (s *stubUpdater) SetProvenance(fp string, prov *resultstore.ProvenanceData) {
	s.mu.Lock()
	s.provenance[fp] = prov
	s.mu.Unlock()
}

func (s *stubUpdater) AtomicUpdateFileResult(fp string, fn func(*resultstore.MovieResult) (*resultstore.MovieResult, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.results[fp]
	if current == nil {
		return fmt.Errorf("not found: %s", fp)
	}
	updated, err := fn(current)
	if err != nil {
		return err
	}
	s.results[fp] = updated
	return nil
}

func (s *stubUpdater) AtomicUpdateFileResultWithProvenance(fp string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	current := s.results[fp]
	if current == nil {
		return fmt.Errorf("not found: %s", fp)
	}
	updated, prov, err := fn(current, s.provenance[fp])
	if err != nil {
		return err
	}
	s.results[fp] = updated
	if prov != nil {
		s.provenance[fp] = prov
	}
	return nil
}

func (s *stubUpdater) AtomicUpdateFileResultWithProvenanceAfter(fp string, transaction func(prepare func() error) error, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	var updated *resultstore.MovieResult
	var newProv *resultstore.ProvenanceData
	called := false
	err := transaction(func() error {
		called = true
		s.mu.Lock()
		defer s.mu.Unlock()
		current := s.results[fp]
		if current == nil {
			return fmt.Errorf("not found: %s", fp)
		}
		var fnErr error
		updated, newProv, fnErr = fn(current, s.provenance[fp])
		return fnErr
	})
	if err != nil || !called {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results[fp] = updated
	if newProv != nil {
		s.provenance[fp] = newProv
	}
	return nil
}

func (s *stubUpdater) UpdateMovie(fp string, movie *models.Movie) error {
	return s.AtomicUpdateFileResult(fp, func(current *resultstore.MovieResult) (*resultstore.MovieResult, error) {
		current.Movie = movie
		return current, nil
	})
}

func (s *stubUpdater) MarkExcluded(fp string) {}

func (s *stubUpdater) getResult(fp string) *resultstore.MovieResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.results[fp]
}

type stubLifecycle struct {
	completed bool
	failed    bool
	cancelled bool
	organized bool
}

func (s *stubLifecycle) MarkCompleted() { s.completed = true }
func (s *stubLifecycle) MarkFailed()    { s.failed = true }
func (s *stubLifecycle) MarkCancelled() { s.cancelled = true }
func (s *stubLifecycle) MarkOrganized() { s.organized = true }

type stubMatcher struct{ result string }

func (s *stubMatcher) MatchString(_ string) string                           { return s.result }
func (s *stubMatcher) Match(_ []models.FileMatchInfo) []matcher.MatchResult  { return nil }
func (s *stubMatcher) MatchFile(_ models.FileMatchInfo) *matcher.MatchResult { return nil }

// stubWorkflow implements workflow.WorkflowInterface for testing.
// Only Scrape is functional; other methods return nil/zero.
type stubWorkflow struct {
	scrapeResult *scrape.ScrapeResult
	scrapeErr    error
}

func (s *stubWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if s.scrapeResult == nil {
		return nil, nil, s.scrapeErr
	}
	// Return a fresh copy per call so concurrent scrape workers (MaxWorkers>1)
	// don't share a Movie pointer — establishScrapedBaseline writes to
	// fileResult.Movie's Original* fields and would race under -race if two
	// goroutines received the same pointer.
	clone := *s.scrapeResult
	if s.scrapeResult.Movie != nil {
		movieClone := *s.scrapeResult.Movie
		clone.Movie = &movieClone
	}
	return &clone, nil, s.scrapeErr
}

func (s *stubWorkflow) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}

func (s *stubWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}

func (s *stubWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}

func (s *stubWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

func makeScrapeResult(movieID string) *scrape.ScrapeResult {
	return &scrape.ScrapeResult{
		Movie: &models.Movie{
			ID: movieID,
		},
	}
}

func makeInputs(wf *stubWorkflow) scrapePhaseInputs {
	return scrapePhaseInputs{
		JobID:               "test-job-001",
		Concurrency:         concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 0},
		WF:                  wf,
		Matcher:             &stubMatcher{result: "TEST-001"},
		KeepBroadcasterOpen: false,
		Broadcaster:         &stubBroadcaster{},
		Updater:             newStubUpdater(),
		Lifecycle:           &stubLifecycle{},
		persister:           nil,
	}
}

func TestBuildScrapeCmd_ManualInputTrimmedForMovieIDAndRawInput(t *testing.T) {
	const file = "/videos/ABC-001.mp4"
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "ABC-001"}}

	cmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, ScrapePhaseConfig{RawInputOverride: map[string]string{file: "  IPX-123  "}})

	assert.Equal(t, "IPX-123", cmd.MovieID, "MovieID is trimmed so failure JobEvents + row-identity identify the row, not '  IPX-123  '")
	assert.Equal(t, "IPX-123", cmd.RawInput, "RawInput is trimmed (mirrors rescrape_phase.go:203 queryOverride = TrimSpace(ManualSearchInput))")
}

func TestBuildScrapeCmd_EmptyOrWhitespaceManualInputIsNoOverride(t *testing.T) {
	const file = "/videos/ABC-001.mp4"
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "ABC-001"}}

	for _, raw := range []string{"", "   ", "\t\n"} {
		cmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, ScrapePhaseConfig{RawInputOverride: map[string]string{file: raw}})
		assert.Equal(t, "ABC-001", cmd.MovieID, "empty/whitespace input %q should be no override (auto-ID from matcher)", raw)
		assert.Equal(t, "", cmd.RawInput, "empty/whitespace input %q should not set RawInput", raw)
	}
}

func TestBuildScrapeCmd_URLInputBypassesBatchGlobalScrapers_IDInputKeepsThem(t *testing.T) {
	const file = "/videos/ABC-001.mp4"
	batchGlobal := []string{"r18dev", "dmm"}
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "ABC-001"}}

	urlCmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, ScrapePhaseConfig{
		SelectedScrapers: batchGlobal,
		RawInputOverride: map[string]string{file: "https://www.javbus.com/ABC-001"},
	})
	assert.Equal(t, "https://www.javbus.com/ABC-001", urlCmd.RawInput)
	assert.Empty(t, urlCmd.SelectedScrapers, "URL rows bypass the batch-global scraper picker so resolveScrapeInput sets PriorityOverride")

	idCmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, ScrapePhaseConfig{
		SelectedScrapers: batchGlobal,
		RawInputOverride: map[string]string{file: "ABC-001"},
	})
	assert.Equal(t, "ABC-001", idCmd.RawInput)
	assert.Equal(t, batchGlobal, idCmd.SelectedScrapers, "ID rows keep the batch-global scrapers so resolveScrapeInput reorders them")
}

// A manual URL input carrying a query token must be redacted from cmd.MovieID
// (which surfaces in persisted job state, WebSocket events, and progress
// messages) while cmd.RawInput keeps the raw URL so resolveScrapeInput/ScrapeURL
// still see it. Regression guard for the buildScrapeCmd redaction seam.
func TestBuildScrapeCmd_ManualURLInput_RedactsQueryFromMovieID(t *testing.T) {
	const file = "/videos/ABC-001.mp4"
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "ABC-001"}}

	cmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, ScrapePhaseConfig{
		RawInputOverride: map[string]string{file: "https://www.javbus.com/ABC-001?token=secret&sig=abc"},
	})

	assert.Equal(t, "https://www.javbus.com/ABC-001", cmd.MovieID, "MovieID must strip the query/fragment so tokens don't leak to persisted state/events")
	assert.Equal(t, "https://www.javbus.com/ABC-001?token=secret&sig=abc", cmd.RawInput, "RawInput must stay unredacted so the scraper receives the real URL")
	assert.Empty(t, cmd.SelectedScrapers, "URL rows bypass the batch-global scraper picker")
}

// A manual ID input is unaffected by redaction — RedactURLQuery passes plain
// IDs (no scheme/host) through unchanged.
func TestBuildScrapeCmd_ManualIDInput_RedactionIsNoOp(t *testing.T) {
	const file = "/videos/ABC-001.mp4"
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "ABC-001"}}

	cmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, ScrapePhaseConfig{
		RawInputOverride: map[string]string{file: "IPX-123"},
	})
	assert.Equal(t, "IPX-123", cmd.MovieID)
	assert.Equal(t, "IPX-123", cmd.RawInput)
}

func TestBuildScrapeCmd_PrefersValidatedFileMatchInfoMovieID(t *testing.T) {
	const file = "/videos/IPX-535E-4k.mp4"
	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	inputs := scrapePhaseInputs{Matcher: m}
	// Validated FileMatchInfo carries the restored catalog ID (E not stripped, lone file)
	fmi := models.FileMatchInfo{MovieID: "IPX-535E", Path: file, Name: "IPX-535E-4k.mp4", Extension: ".mp4"}

	cmd, _ := buildScrapeCmd(file, fmi, inputs, ScrapePhaseConfig{})

	assert.Equal(t, "IPX-535E", cmd.MovieID, "validated FileMatchInfo.MovieID must take precedence over MatchString's unvalidated heuristic")
}

func TestBuildScrapeCmd_MovieIDOverrideBeatsFileMatchInfoMovieID(t *testing.T) {
	const file = "/videos/IPX-535E-4k.mp4"
	m, err := matcher.NewMatcher(&matcher.Config{RegexEnabled: false})
	require.NoError(t, err)
	inputs := scrapePhaseInputs{Matcher: m}
	fmi := models.FileMatchInfo{MovieID: "IPX-535E", Path: file, Name: "IPX-535E-4k.mp4", Extension: ".mp4"}

	cmd, _ := buildScrapeCmd(file, fmi, inputs, ScrapePhaseConfig{
		MovieIDOverride: map[string]string{file: "OVERRIDE-001"},
	})

	assert.Equal(t, "OVERRIDE-001", cmd.MovieID, "MovieIDOverride must take precedence over the validated FileMatchInfo.MovieID")
}

func TestBuildScrapeCmd_NoManualInputAutoIDsFromMatcher(t *testing.T) {
	const file = "/videos/ABC-001.mp4"
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "ABC-001"}}
	cfg := ScrapePhaseConfig{}

	cmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, cfg)

	assert.Equal(t, "ABC-001", cmd.MovieID, "no manual input: the matcher result is used as the MovieID")
	assert.Equal(t, "", cmd.RawInput, "no manual input: RawInput stays empty so resolveScrapeInput is a no-op")
}

func TestBuildScrapeCmd_ManualInputUsedAsIDBypassingMatcher(t *testing.T) {
	const file = "/videos/MANUAL-123.mp4"
	inputs := scrapePhaseInputs{Matcher: &stubMatcher{result: "MATCHED-001"}}
	cfg := ScrapePhaseConfig{RawInputOverride: map[string]string{file: "MANUAL-123"}}

	cmd, _ := buildScrapeCmd(file, models.FileMatchInfo{}, inputs, cfg)

	assert.Equal(t, "MANUAL-123", cmd.MovieID, "manual input is used as the MovieID, not the matcher result")
	assert.Equal(t, "MANUAL-123", cmd.RawInput, "RawInput carries the manual input so resolveScrapeInput parses it downstream")
	assert.NotEqual(t, "MATCHED-001", cmd.MovieID, "the filename matcher is bypassed when a manual input is present")
}

func TestUnmatchedNoisyFilenameRequiresManualID(t *testing.T) {
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	const path = "/2/-UNKNOWN4K-224.1080p (1).mkv"
	for _, manual := range []bool{false, true} {
		inputs := makeInputs(&stubWorkflow{scrapeResult: makeScrapeResult("ABC-224")})
		inputs.Matcher = m
		cfg := ScrapePhaseConfig{}
		if manual {
			cfg.RawInputOverride = map[string]string{path: "ABC-224"}
		}
		NewScrapePhase().Run(t.Context(), inputs, []string{path}, cfg)
		got := inputs.Updater.(*stubUpdater).getResult(path)
		require.NotNil(t, got)
		if manual {
			require.Equal(t, models.JobStatusCompleted, got.Status)
			require.Equal(t, "ABC-224", got.Movie.ID)
			continue
		}
		require.Equal(t, models.JobStatusFailed, got.Status)
		require.Nil(t, got.Movie)
		require.Contains(t, got.Error, "manual")
		require.Equal(t, "-UNKNOWN4K-224.1080p (1).mkv", got.FileMatchInfo.Name)
	}
}

func TestScrapePhase_Run_Success(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	inputs := makeInputs(wf)
	lc := inputs.Lifecycle.(*stubLifecycle)
	updater := inputs.Updater.(*stubUpdater)

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, ScrapePhaseConfig{})

	assert.True(t, lc.completed, "Lifecycle.MarkCompleted should be called")
	r := updater.getResult("file.mp4")
	require.NotNil(t, r, "Updater should have a result for file.mp4")
	assert.Equal(t, models.JobStatusCompleted, r.Status)
	assert.Equal(t, "TEST-001", r.FileMatchInfo.MovieID)
}

func TestScrapePhase_Run_BroadcasterClosed(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	inputs := makeInputs(wf)
	inputs.KeepBroadcasterOpen = false
	broadcaster := inputs.Broadcaster.(*stubBroadcaster)

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, ScrapePhaseConfig{})

	assert.True(t, broadcaster.isClosed(), "Broadcaster.Close() should be called when KeepBroadcasterOpen=false")
}

func TestScrapePhase_Run_BroadcasterKeptOpen(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	inputs := makeInputs(wf)
	inputs.KeepBroadcasterOpen = true
	broadcaster := inputs.Broadcaster.(*stubBroadcaster)

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, ScrapePhaseConfig{})

	assert.False(t, broadcaster.isClosed(), "Broadcaster.Close() should NOT be called when KeepBroadcasterOpen=true")
}

func TestScrapePhase_Run_PersistFnCalled(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("TEST-001")}
	inputs := makeInputs(wf)
	persisted := false
	inputs.persister = persistFunc(func() error { persisted = true; return nil })

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, ScrapePhaseConfig{})

	assert.True(t, persisted, "PersistFn should be called after Run completes")
}

func TestPersistFunc_NilNoPanic(t *testing.T) {
	var p persistFunc = nil
	assert.NotPanics(t, func() { p.Persist() }, "Nil persistFunc should not panic")
}

func TestPersistFunc_CallsFunction(t *testing.T) {
	called := false
	p := persistFunc(func() error { called = true; return nil })
	p.Persist()
	assert.True(t, called, "persistFunc should call the wrapped function")
}

func TestPersistFunc_SatisfiesPersister(t *testing.T) {
	var _ persister = persistFunc(nil)
	var _ persister = persistFunc(func() error { return nil })
}

// TestScrapePhase_Run_EstablishesScrapedBaseline verifies the initial scrape
// eagerly sets the poster-original revert group (Original*) to the scraper's
// value, so the review UI's Reset has a baseline immediately — symmetric with
// the rescrape path. Without this, Original* stays empty until the first
// manual edit snapshots it lazily via backupPosterOriginals.
func TestScrapePhase_Run_EstablishesScrapedBaseline(t *testing.T) {
	movie := &models.Movie{
		ID:    "TEST-001",
		Title: "Scraped Title",
	}
	movie.Poster.PosterURL = "https://scraper.invalid/poster.jpg"
	movie.Poster.CoverURL = "https://scraper.invalid/cover.jpg"
	movie.Poster.ShouldCropPoster = true
	wf := &stubWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: movie}}
	inputs := makeInputs(wf)
	updater := inputs.Updater.(*stubUpdater)

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, ScrapePhaseConfig{})

	r := updater.getResult("file.mp4")
	require.NotNil(t, r)
	require.NotNil(t, r.Movie)
	assert.Equal(t, "https://scraper.invalid/poster.jpg", r.Movie.Poster.OriginalPosterURL)
	assert.Equal(t, "https://scraper.invalid/cover.jpg", r.Movie.Poster.OriginalCoverURL)
	if r.Movie.Poster.OriginalShouldCropPoster == nil || !*r.Movie.Poster.OriginalShouldCropPoster {
		t.Fatal("OriginalShouldCropPoster should mirror the scraped ShouldCropPoster (true)")
	}
	// No PosterGen in this test, so CroppedPosterURL is empty and its baseline
	// mirrors that (the rescrape path captures the generated crop separately).
	assert.Equal(t, "", r.Movie.Poster.OriginalCroppedPosterURL)
}

// TestScrapePhase_Run_PreservesMatcherMovieIDWhenScrapedIDDiffers is an
// integration test for the bug where two files with different matcher-derived
// IDs that resolve to the same scraped content ID were incorrectly grouped as
// multi-part siblings. The scrape phase must preserve the matcher-derived
// MovieID as the grouping key, not overwrite it with the scraped ID.
func TestScrapePhase_Run_PreservesMatcherMovieIDWhenScrapedIDDiffers(t *testing.T) {
	// Scraper returns the SAME content ID for both files (simulating a
	// scraper misresolution where two different IDs map to one content ID).
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("SAME-CONTENT-ID")}
	inputs := makeInputs(wf)
	// Matcher returns distinct IDs per file (simulating real matcher behavior).
	inputs.Matcher = &stubMatcher{result: "MIDA-660"}
	inputs.FileMatchInfo = map[string]models.FileMatchInfo{
		"/media/MIDA-660.mp4": {
			Path:    "/media/MIDA-660.mp4",
			Name:    "MIDA-660.mp4",
			MovieID: "MIDA-660",
		},
	}
	updater := inputs.Updater.(*stubUpdater)

	NewScrapePhase().Run(context.Background(), inputs, []string{"/media/MIDA-660.mp4"}, ScrapePhaseConfig{})

	r := updater.getResult("/media/MIDA-660.mp4")
	require.NotNil(t, r)
	assert.Equal(t, "MIDA-660", r.FileMatchInfo.MovieID,
		"matcher-derived MovieID should be preserved when scraped ID differs")
}

// TestScrapePhase_Run_TwoFilesDifferentMatcherIDsSameScrapedID verifies the
// full bug scenario: two files with different matcher IDs both resolve to
// the same scraped content ID. They must remain as separate movies with
// their original matcher-derived MovieIDs, not be collapsed into one group.
func TestScrapePhase_Run_TwoFilesDifferentMatcherIDsSameScrapedID(t *testing.T) {
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("SAME-CONTENT-ID")}
	inputs := makeInputs(wf)
	inputs.Matcher = &stubMatcher{result: "PLACEHOLDER"} // overridden per-file via FileMatchInfo
	inputs.FileMatchInfo = map[string]models.FileMatchInfo{
		"/media/MIDA-660.mp4": {
			Path:    "/media/MIDA-660.mp4",
			Name:    "MIDA-660.mp4",
			MovieID: "MIDA-660",
		},
		"/media/YUJ-055.mp4": {
			Path:    "/media/YUJ-055.mp4",
			Name:    "YUJ-055.mp4",
			MovieID: "YUJ-055",
		},
	}
	updater := inputs.Updater.(*stubUpdater)

	files := []string{"/media/MIDA-660.mp4", "/media/YUJ-055.mp4"}
	NewScrapePhase().Run(context.Background(), inputs, files, ScrapePhaseConfig{})

	r1 := updater.getResult("/media/MIDA-660.mp4")
	r2 := updater.getResult("/media/YUJ-055.mp4")
	require.NotNil(t, r1)
	require.NotNil(t, r2)

	assert.Equal(t, "MIDA-660", r1.FileMatchInfo.MovieID,
		"file 1 should keep its matcher-derived MovieID")
	assert.Equal(t, "YUJ-055", r2.FileMatchInfo.MovieID,
		"file 2 should keep its matcher-derived MovieID")
	assert.NotEqual(t, r1.FileMatchInfo.MovieID, r2.FileMatchInfo.MovieID,
		"two files with different matcher IDs must not be collapsed into the same movie group")
}

// TestScrapePhase_Run_PreservesMatcherMovieIDWhenFileMatchInfoAbsent is a
// regression for the Codex P2: when the batch caller does NOT preload
// cfg.FileMatchInfo (TUI/standalone path), fmi.MovieID is empty in
// scrapeFile even though cmd.MovieID came from the matcher. The matcher
// ID must still be preserved over a differing scraped content ID.
func TestScrapePhase_Run_PreservesMatcherMovieIDWhenFileMatchInfoAbsent(t *testing.T) {
	// Regression for the Codex P2: when the batch caller does NOT preload
	// cfg.FileMatchInfo (TUI/standalone path), fmi.MovieID is empty in
	// scrapeFile even though cmd.MovieID came from the matcher. The matcher
	// ID must still be preserved over a differing scraped content ID.
	wf := &stubWorkflow{scrapeResult: makeScrapeResult("SAME-CONTENT-ID")}
	inputs := makeInputs(wf)
	inputs.Matcher = &stubMatcher{result: "MIDA-660"}
	// Deliberately do NOT set inputs.FileMatchInfo.
	updater := inputs.Updater.(*stubUpdater)

	NewScrapePhase().Run(context.Background(), inputs, []string{"/media/MIDA-660.mp4"}, ScrapePhaseConfig{})

	r := updater.getResult("/media/MIDA-660.mp4")
	require.NotNil(t, r)
	assert.Equal(t, "MIDA-660", r.FileMatchInfo.MovieID,
		"matcher-derived MovieID must be preserved even when FileMatchInfo is not preloaded")
	assert.Equal(t, "SAME-CONTENT-ID", r.Movie.ID, "sanity: Movie.ID stays the scraped ID")
}

func TestMakeProgressReporter_BroadcastsJobEvent(t *testing.T) {
	broadcaster := &stubBroadcaster{}
	jobID := models.JobID("test-job-001")
	reporter := makeProgressReporter(broadcaster, jobID, "MOVIE-001", JobEventPhaseScrape)
	reporter.Report(progress.ProgressStepScrape, 0.5, "halfway")
	broadcaster.mu.Lock()
	defer broadcaster.mu.Unlock()
	require.Len(t, broadcaster.events, 1)
	ev := broadcaster.events[0]
	assert.Equal(t, jobID, ev.JobID)
	assert.Equal(t, "MOVIE-001", ev.MovieID)
	assert.Equal(t, JobEventPhaseScrape, ev.Phase)
	assert.Equal(t, JobEventStep("scrape"), ev.Step)
	assert.Equal(t, 0.5, ev.Progress)
	assert.Equal(t, "halfway", ev.Message)
}

func TestMakeProgressReporter_ContextRoundTrip(t *testing.T) {
	broadcaster := &stubBroadcaster{}
	jobID := models.JobID("test-job-002")
	reporter := makeProgressReporter(broadcaster, jobID, "MOVIE-002", jobEventPhaseApply)
	ctx := context.Background()
	taskCtx := progress.WithReporter(ctx, reporter)
	retrieved := progress.FromContext(taskCtx)
	retrieved.Report(progress.ProgressStepOrganize, 0.3, "organizing")
	broadcaster.mu.Lock()
	defer broadcaster.mu.Unlock()
	require.Len(t, broadcaster.events, 1)
	ev := broadcaster.events[0]
	assert.Equal(t, jobEventPhaseApply, ev.Phase)
	assert.Equal(t, JobEventStep("organize"), ev.Step)
	assert.Equal(t, 0.3, ev.Progress)
}

func TestMakeProgressReporter_NoopWhenNotInjected(t *testing.T) {
	ctx := context.Background()
	reporter := progress.FromContext(ctx)
	assert.Equal(t, progress.NoopProgress, reporter)
	assert.NotPanics(t, func() {
		reporter.Report(progress.ProgressStepScrape, 1.0, "done")
	})
}
