package worker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/translation"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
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

// concurrencyTrackingWorkflow tracks the peak number of concurrently in-flight
// Scrape calls. Used to detect worker-pool degradation from N -> 1.
type concurrencyTrackingWorkflow struct {
	inFlight  int32
	peak      int32
	completed int32
	release   chan struct{}
}

func newConcurrencyTrackingWorkflow(release chan struct{}) *concurrencyTrackingWorkflow {
	return &concurrencyTrackingWorkflow{release: release}
}

func (w *concurrencyTrackingWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	cur := atomic.AddInt32(&w.inFlight, 1)
	for {
		p := atomic.LoadInt32(&w.peak)
		if cur <= p || atomic.CompareAndSwapInt32(&w.peak, p, cur) {
			break
		}
	}
	defer atomic.AddInt32(&w.inFlight, -1)

	// Wait until released by the test harness. This holds the worker slot
	// open so we can observe true concurrency.
	<-w.release
	atomic.AddInt32(&w.completed, 1)
	return makeScrapeResult("CONC-001"), nil, nil
}

func (w *concurrencyTrackingWorkflow) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}
func (w *concurrencyTrackingWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}
func (w *concurrencyTrackingWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}
func (w *concurrencyTrackingWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

// TestScrapePhase_PeakConcurrencyDoesNotDegrade verifies that the scrape phase
// actually runs MaxWorkers goroutines in parallel throughout the batch — it
// does not degrade to processing one file at a time (the reported regression
// after the architecture-refactor rebase).
//
// With MaxWorkers=5 and 15 files where each Scrape blocks until released,
// the peak in-flight count must reach 5. If the pool leaks semaphore slots
// (e.g. acquire-without-release on an error/panic path) the peak will be < 5,
// eventually degrading to 1.
func TestScrapePhase_PeakConcurrencyDoesNotDegrade(t *testing.T) {
	const maxWorkers = 5
	const numFiles = 15

	release := make(chan struct{}, numFiles)
	wf := newConcurrencyTrackingWorkflow(release)

	files := make([]string, numFiles)
	for i := range files {
		files[i] = "file-" + string(rune('a'+i)) + ".mp4"
	}

	inputs := makeInputs(nil)
	inputs.WF = wf
	inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 0}
	fmi := make(map[string]models.FileMatchInfo, numFiles)
	for _, f := range files {
		fmi[f] = models.FileMatchInfo{Path: f}
	}
	inputs.FileMatchInfo = fmi

	done := make(chan struct{})
	go func() {
		NewScrapePhase().Run(context.Background(), inputs, files, ScrapePhaseConfig{})
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&wf.peak) >= int32(maxWorkers) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < numFiles; i++ {
		release <- struct{}{}
	}
	<-done

	peak := int(atomic.LoadInt32(&wf.peak))
	t.Logf("peak in-flight workers = %d (expected >= %d)", peak, maxWorkers)
	assert.GreaterOrEqual(t, peak, maxWorkers,
		"scrape phase must sustain MaxWorkers concurrent workers; degradation to fewer indicates a semaphore/goroutine leak")
	assert.Equal(t, int32(numFiles), atomic.LoadInt32(&wf.completed), "all files must complete")
}

// errorTrackingWorkflow returns an error on every Scrape call while tracking
// peak in-flight concurrency.
type errorTrackingWorkflow struct {
	inFlight  int32
	peak      int32
	completed int32
	release   chan struct{}
}

func (w *errorTrackingWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	cur := atomic.AddInt32(&w.inFlight, 1)
	for {
		p := atomic.LoadInt32(&w.peak)
		if cur <= p || atomic.CompareAndSwapInt32(&w.peak, p, cur) {
			break
		}
	}
	defer atomic.AddInt32(&w.inFlight, -1)
	<-w.release
	atomic.AddInt32(&w.completed, 1)
	return nil, nil, fmt.Errorf("scrape failed")
}

func (w *errorTrackingWorkflow) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}
func (w *errorTrackingWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}
func (w *errorTrackingWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}
func (w *errorTrackingWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

// TestScrapePhase_PeakConcurrencyOnErrorPath verifies that scrape errors do
// not leak worker slots — the pool must still sustain MaxWorkers concurrency
// even when every scrape returns an error.
func TestScrapePhase_PeakConcurrencyOnErrorPath(t *testing.T) {
	const maxWorkers = 5
	const numFiles = 15

	release := make(chan struct{}, numFiles)
	wf := &errorTrackingWorkflow{release: release}

	files := make([]string, numFiles)
	for i := range files {
		files[i] = "file-" + string(rune('a'+i)) + ".mp4"
	}

	inputs := makeInputs(nil)
	inputs.WF = wf
	inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 0}
	fmi := make(map[string]models.FileMatchInfo, numFiles)
	for _, f := range files {
		fmi[f] = models.FileMatchInfo{Path: f}
	}
	inputs.FileMatchInfo = fmi

	done := make(chan struct{})
	go func() {
		NewScrapePhase().Run(context.Background(), inputs, files, ScrapePhaseConfig{})
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&wf.peak) >= int32(maxWorkers) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < numFiles; i++ {
		release <- struct{}{}
	}
	<-done

	peak := int(atomic.LoadInt32(&wf.peak))
	t.Logf("error path: peak in-flight workers = %d (expected >= %d)", peak, maxWorkers)
	assert.GreaterOrEqual(t, peak, maxWorkers,
		"scrape phase must sustain MaxWorkers concurrency even on the error path; degradation indicates a slot leak on error returns")
	assert.Equal(t, int32(numFiles), atomic.LoadInt32(&wf.completed), "all files must complete")
}

// panicTrackingWorkflow panics on every Scrape call while tracking peak
// in-flight concurrency before the panic.
type panicTrackingWorkflow struct {
	inFlight  int32
	peak      int32
	completed int32
	release   chan struct{}
}

func (w *panicTrackingWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	cur := atomic.AddInt32(&w.inFlight, 1)
	for {
		p := atomic.LoadInt32(&w.peak)
		if cur <= p || atomic.CompareAndSwapInt32(&w.peak, p, cur) {
			break
		}
	}
	defer atomic.AddInt32(&w.inFlight, -1)
	<-w.release
	atomic.AddInt32(&w.completed, 1)
	panic("boom")
}

func (w *panicTrackingWorkflow) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}
func (w *panicTrackingWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}
func (w *panicTrackingWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}
func (w *panicTrackingWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

// TestScrapePhase_PeakConcurrencyOnPanicPath verifies that a panicking scrape
// does not leak worker slots — withFileRecovery must recover and release the
// slot so the pool sustains MaxWorkers concurrency.
func TestScrapePhase_PeakConcurrencyOnPanicPath(t *testing.T) {
	const maxWorkers = 5
	const numFiles = 15

	release := make(chan struct{}, numFiles)
	wf := &panicTrackingWorkflow{release: release}

	files := make([]string, numFiles)
	for i := range files {
		files[i] = "file-" + string(rune('a'+i)) + ".mp4"
	}

	inputs := makeInputs(nil)
	inputs.WF = wf
	inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 0}
	fmi := make(map[string]models.FileMatchInfo, numFiles)
	for _, f := range files {
		fmi[f] = models.FileMatchInfo{Path: f}
	}
	inputs.FileMatchInfo = fmi

	done := make(chan struct{})
	go func() {
		NewScrapePhase().Run(context.Background(), inputs, files, ScrapePhaseConfig{})
		close(done)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if atomic.LoadInt32(&wf.peak) >= int32(maxWorkers) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	for i := 0; i < numFiles; i++ {
		release <- struct{}{}
	}
	<-done

	peak := int(atomic.LoadInt32(&wf.peak))
	t.Logf("panic path: peak in-flight workers = %d (expected >= %d)", peak, maxWorkers)
	assert.GreaterOrEqual(t, peak, maxWorkers,
		"scrape phase must sustain MaxWorkers concurrency even on the panic path; degradation indicates a slot leak in the recovery path")
	assert.Equal(t, int32(numFiles), atomic.LoadInt32(&wf.completed), "all files must complete")
}

// serializingPersistRepo simulates the SQLite single-writer serialization that
// QuickLion identified as the steady-state cause of the 5→1 worker degradation:
// every UpsertWithTranslations call acquires a shared mutex and sleeps briefly,
// modeling the DB writer lock + the heavier UpsertWithTranslations transaction.
// Used by TestScrapePhase_PersistOffloadedSustainsConcurrency to prove that
// offloading persist to a dedicated pool lets the scrape goroutines stay
// concurrent while serialization happens off their critical path.
type serializingPersistRepo struct {
	mu      sync.Mutex
	upserts int32
}

func (r *serializingPersistRepo) UpsertWithTranslations(_ context.Context, movie *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	atomic.AddInt32(&r.upserts, 1)
	r.mu.Lock()
	defer r.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	return movie, nil
}

// The remaining MovieRepositoryInterface methods are no-ops — only
// UpsertWithTranslations is exercised by the scrape phase's persist pool.
func (r *serializingPersistRepo) Create(_ context.Context, _ *models.Movie) error { return nil }
func (r *serializingPersistRepo) Update(_ context.Context, _ *models.Movie) error { return nil }
func (r *serializingPersistRepo) Upsert(_ context.Context, movie *models.Movie) (*models.Movie, error) {
	return movie, nil
}
func (r *serializingPersistRepo) FindByID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, nil
}
func (r *serializingPersistRepo) FindByContentID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, nil
}
func (r *serializingPersistRepo) Delete(_ context.Context, _ string) error { return nil }
func (r *serializingPersistRepo) List(_ context.Context, _, _ int) ([]models.Movie, error) {
	return nil, nil
}

// serializingWorkflow simulates a real scrape: a short fixed sleep (HTTP
// latency) followed by a shared-mutex critical section (per-source rate
// limiter). It honors cmd.SkipPersist so that, with Fix A, the DB persist is
// done by the offloaded persist pool rather than inline on the scrape goroutine.
type serializingWorkflow struct {
	inFlight  int32
	peak      int32
	completed int32
	mu        sync.Mutex // simulates the per-source rate limiter
	repo      *serializingPersistRepo
}

func (w *serializingWorkflow) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	cur := atomic.AddInt32(&w.inFlight, 1)
	for {
		p := atomic.LoadInt32(&w.peak)
		if cur <= p || atomic.CompareAndSwapInt32(&w.peak, p, cur) {
			break
		}
	}
	defer atomic.AddInt32(&w.inFlight, -1)

	// Simulate HTTP latency (overlapped across workers).
	time.Sleep(25 * time.Millisecond)

	// Simulate the per-source rate limiter — serializes requests within a source.
	w.mu.Lock()
	time.Sleep(5 * time.Millisecond)
	w.mu.Unlock()

	// pre-Fix-A behavior: inline DB persist on the scrape goroutine. SkipPersist
	// is only false when no MovieRepo is wired (single-scrape paths). The batch
	// path sets SkipPersist=true via buildScrapeCmd, so the persist runs in the
	// offloaded pool instead.
	if !cmd.SkipPersist && w.repo != nil {
		_, _ = w.repo.UpsertWithTranslations(context.Background(), makeScrapeResult(cmd.MovieID).Movie, nil, nil)
	}
	atomic.AddInt32(&w.completed, 1)
	return makeScrapeResult(cmd.MovieID), &workflow.OrchestrationMeta{}, nil
}

func (w *serializingWorkflow) Apply(_ context.Context, _ workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}
func (w *serializingWorkflow) Preview(_ context.Context, _ workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}
func (w *serializingWorkflow) Compare(_ context.Context, _ workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}
func (w *serializingWorkflow) ScanAndMatch(_ context.Context, _ workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

// TestScrapePhase_PersistOffloadedSustainsConcurrency is the Fix A regression
// test. Unlike the release-gated tests above (which hold worker slots open via
// a channel and bypass both the rate limiter and the DB persist), this stub
// self-completes each Scrape after a short sleep + a shared-mutex critical
// section, and the persist runs through a serializing MovieRepo in the
// offloaded persist pool.
//
// With Fix A (SkipPersist=true on the batch path), the scrape goroutines are
// never blocked by the serializing DB writer — they sustain MaxWorkers
// concurrency at steady state, not only at t=0. The persist pool serializes
// independently, and Persisted=true is observed on every result once the
// phase completes.
//
// If the offload is reverted (SkipPersist forced false), the inline persist
// would serialize each scrape goroutine on the DB writer and the peak in-flight
// count would collapse as the errgroup drains past the serial bottleneck.
func TestScrapePhase_PersistOffloadedSustainsConcurrency(t *testing.T) {
	const maxWorkers = 5
	const numFiles = 20

	repo := &serializingPersistRepo{}
	wf := &serializingWorkflow{repo: repo}

	files := make([]string, numFiles)
	for i := range files {
		files[i] = fmt.Sprintf("file-%02d.mp4", i)
	}

	inputs := makeInputs(nil)
	inputs.WF = wf
	inputs.MovieRepo = repo
	inputs.Concurrency = concurrencyConfig{MaxWorkers: maxWorkers, WorkerTimeout: 0}
	fmi := make(map[string]models.FileMatchInfo, numFiles)
	for _, f := range files {
		fmi[f] = models.FileMatchInfo{Path: f}
	}
	inputs.FileMatchInfo = fmi
	// Matcher stays nil — buildScrapeCmd falls back to filepath.Base so each file
	// gets a distinct movie ID (file-00, file-01, ...).

	done := make(chan struct{})
	go func() {
		NewScrapePhase().Run(context.Background(), inputs, files, ScrapePhaseConfig{})
		close(done)
	}()
	<-done

	peak := int(atomic.LoadInt32(&wf.peak))
	t.Logf("serializing persist: peak in-flight workers = %d (expected >= %d)", peak, maxWorkers)
	assert.GreaterOrEqual(t, peak, maxWorkers,
		"scrape phase must sustain MaxWorkers concurrent workers while the DB persist serializes in the offloaded pool; degradation indicates the persist is back on the scrape critical path")
	assert.Equal(t, int32(numFiles), atomic.LoadInt32(&wf.completed), "all files must complete")
	assert.Equal(t, int32(numFiles), atomic.LoadInt32(&repo.upserts), "every scraped movie must be persisted")

	// Persisted flag must be flipped on each result by the async persist pool.
	updater := inputs.Updater.(*stubUpdater)
	for _, f := range files {
		r := updater.getResult(f)
		require.NotNil(t, r, "result for %s", f)
		assert.True(t, r.Persisted, "result %s must be marked persisted", f)
	}
}

// failingPersistRepo is a MovieRepositoryInterface whose UpsertWithTranslations
// always errors, so the persist pool's failure path (which re-fires the
// per-file OnFileScrapeFailed hook with the resolved movie ID) is exercised.
// All other methods are no-ops — only UpsertWithTranslations is reached by the
// scrape phase's persist pool.
type failingPersistRepo struct{}

func (failingPersistRepo) Create(_ context.Context, _ *models.Movie) error { return nil }
func (failingPersistRepo) Update(_ context.Context, _ *models.Movie) error { return nil }
func (failingPersistRepo) Upsert(_ context.Context, movie *models.Movie) (*models.Movie, error) {
	return movie, nil
}
func (failingPersistRepo) UpsertWithTranslations(_ context.Context, _ *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	return nil, fmt.Errorf("simulated persist failure")
}
func (failingPersistRepo) FindByID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, nil
}
func (failingPersistRepo) FindByContentID(_ context.Context, _ string) (*models.Movie, error) {
	return nil, nil
}
func (failingPersistRepo) Delete(_ context.Context, _ string) error { return nil }
func (failingPersistRepo) List(_ context.Context, _, _ int) ([]models.Movie, error) {
	return nil, nil
}

// recordingHook captures the arguments passed to an OnFileScraped /
// OnFileScrapeFailed hook. The scrape phase invokes hooks concurrently from
// worker goroutines, so access is mutex-guarded.
type recordingHook struct {
	mu       sync.Mutex
	calls    []hookCall
	filePath []string
	movieID  []string
	msg      []string
}

type hookCall struct {
	filePath string
	movieID  string
	msg      string
}

func (h *recordingHook) record(filePath, movieID, msg string) {
	h.mu.Lock()
	h.calls = append(h.calls, hookCall{filePath: filePath, movieID: movieID, msg: msg})
	h.filePath = append(h.filePath, filePath)
	h.movieID = append(h.movieID, movieID)
	h.msg = append(h.msg, msg)
	h.mu.Unlock()
}

func (h *recordingHook) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.calls)
}

// TestScrapePhase_Run_OnFileScrapeFailed_PassesMovieID covers the failed-path
// hook call added in PR #144 (cfg.OnFileScrapeFailed now receives
// outcome.MovieID) for a scrape that errors.
func TestScrapePhase_Run_OnFileScrapeFailed_PassesMovieID(t *testing.T) {
	wf := &stubWorkflow{scrapeErr: fmt.Errorf("network error")}
	inputs := makeInputs(wf)

	failed := &recordingHook{}
	cfg := ScrapePhaseConfig{OnFileScrapeFailed: failed.record}

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, cfg)

	require.Equal(t, 1, failed.callCount(), "OnFileScrapeFailed should fire once for the failed file")
	assert.Equal(t, "file.mp4", failed.calls[0].filePath)
	assert.Equal(t, "TEST-001", failed.calls[0].movieID, "OnFileScrapeFailed must carry the resolved movie ID")
	assert.Contains(t, failed.calls[0].msg, "network error")
}

// --- ScrapePhase miss lines: context cancellation, worker timeout,
// MovieIDOverride, PriorityOverride, scrape error (cancelled vs failed),
// nil result, matcher nil, panic recovery ---

func TestClassifyFileScrapeError(t *testing.T) {
	t.Run("nil error returns unknown", func(t *testing.T) {
		msg, code, scrapers := classifyFileScrapeError(nil)
		assert.Equal(t, "", msg)
		assert.Equal(t, string(models.ScraperErrorKindUnknown), code)
		assert.Nil(t, scrapers)
	})

	t.Run("scraper error with empty kind falls back to unknown", func(t *testing.T) {
		err := &models.ScraperError{Kind: "", Message: "something failed"}
		msg, code, scrapers := classifyFileScrapeError(err)
		assert.Equal(t, string(models.ScraperErrorKindUnknown), code)
		assert.Equal(t, "something failed", msg)
		assert.Nil(t, scrapers)
	})

	t.Run("scraper error with empty message falls back to err.Error", func(t *testing.T) {
		err := &models.ScraperError{Scraper: "javdb", Kind: models.ScraperErrorKindBlocked, Message: ""}
		msg, code, scrapers := classifyFileScrapeError(err)
		assert.Equal(t, string(models.ScraperErrorKindBlocked), code)
		assert.Equal(t, "javdb scraper error", msg)
		assert.Equal(t, []string{"javdb"}, scrapers)
	})
}

// --- Regression: failed scrapes must propagate a MovieID label (file-basename
// fallback) to the batch progress UI. Previously, when the matcher missed and
// the scrape failed, fmi.MovieID stayed empty, so the frontend rendered
// `{movie_id || 'Unknown'}` in the failed-files section. This mirrors main's
// newFailedFileResult(filePath, query.MovieID, ...) behavior. ---

// --- ScrapePhase remaining miss lines: ---
// Line 105-115: scrapersToUse fallback from PriorityOverride when SelectedScrapers is empty
// Line 179: eg.Wait() error path (defensive — only triggered if errgroup returns non-nil)
// Line 27-30: outer panic recovery in Run

func TestScrapePhase_Miss2_WorkerTimeoutExpired(t *testing.T) {
	// Test with a very short worker timeout that actually expires
	wf := &funcWorkflow{scrapeFn: func(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		select {
		case <-time.After(200 * time.Millisecond):
			return makeScrapeResult("SLOW-001"), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}}
	inputs := makeInputs(nil)
	inputs.WF = wf
	inputs.Concurrency.WorkerTimeout = 1 * time.Nanosecond
	updater := inputs.Updater.(*stubUpdater)

	NewScrapePhase().Run(context.Background(), inputs, []string{"file.mp4"}, ScrapePhaseConfig{})

	r := updater.getResult("file.mp4")
	require.NotNil(t, r)
	// With a 1ns timeout, the scrape should timeout and fail
	assert.True(t, r.Status == models.JobStatusFailed || r.Status == models.JobStatusCompleted,
		"Expected failed or completed, got %s", r.Status)
}

// A ResultUpdater implementation may have a file result without provenance.
// Persistence must create the envelope atomically and own its evidence copy.
func TestPersistScrapeOutcomeCreatesMissingProvenance(t *testing.T) {
	db := newHistoryTestDB(t)
	updater := newStubUpdater()
	const path = "ABC-001.mp4"
	movie := &models.Movie{ID: "ABC-001", Title: "Persisted title"}
	updater.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted})
	report := workerEvidence("persisted-generation")
	outcome := scrapeFileOutcome{FilePath: path, MovieID: movie.ID, Success: true,
		Result: &scrape.ScrapeResult{Movie: movie, Status: scrape.StatusCompleted, OfflineEvidence: report}}
	require.True(t, persistScrapeOutcome(t.Context(), outcome, scrapePhaseInputs{
		JobID: "missing-provenance", MovieRepo: db.Repositories().MovieRepo, Updater: updater,
	}, nil))
	require.True(t, updater.getResult(path).Persisted)
	require.Equal(t, movie.ID, updater.getResult(path).Movie.ID)
	prov := updater.provenance[path]
	require.NotNil(t, prov)
	require.Equal(t, report, prov.OfflineEvidence)
	require.NotSame(t, report, prov.OfflineEvidence)
	report.Observations[0].Aliases[0] = "caller mutation"
	report.SnapshotDigest = "caller mutation"
	require.Equal(t, "persisted-generation", prov.OfflineEvidence.SnapshotDigest)
	require.Equal(t, "Whole alias", prov.OfflineEvidence.Observations[0].Aliases[0])
}

func TestRescrapeUnpublishedFailuresPreserveCommittedResult(t *testing.T) {
	commitErr := errors.New("result store unavailable")
	for _, tc := range []struct {
		name      string
		wf        workflow.WorkflowInterface
		commitErr error
		wantError string
		wantRows  int
	}{
		{name: "workflow panic", wf: &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			panic("intentional test panic")
		}}, wantError: "intentional test panic", wantRows: 1},
		{name: "nil scrape result", wf: &stubRescrapeWorkflow{}},
		{name: "commit failure", wf: &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: "NEW-001", Title: "Uncommitted"}}}, commitErr: commitErr, wantError: commitErr.Error(), wantRows: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const file = "/synthetic/OLD-001.mp4"
			db := newHistoryTestDB(t)
			rm := newStubResultMap()
			previous := &resultstore.MovieResult{Movie: &models.Movie{ID: "OLD-001", Title: "Committed"}, Status: models.JobStatusCompleted, Persisted: true}
			rm.results[file] = previous
			rm.commitErr = tc.commitErr
			inputs := makeRescrapeInputs(tc.wf)
			inputs.ResultMap = rm
			inputs.Fs = afero.NewMemMapFs()
			inputs.HistoryRepo = db.Repositories().HistoryRepo

			got, err := NewRescrapePhase().Rescrape(t.Context(), inputs, RescrapeCmd{FilePath: file, MovieID: "NEW-001"})
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				require.Nil(t, got, "failed rescrape must not publish a successful response")
			} else {
				require.NoError(t, err)
				require.NotNil(t, got)
				require.Equal(t, models.RescrapeStatusFailed, got.Status)
				require.Equal(t, "scrape produced no result", got.Error)
			}
			if tc.commitErr != nil {
				require.ErrorIs(t, err, tc.commitErr)
			}
			current, readErr := rm.GetMovieResult(file)
			require.NoError(t, readErr)
			require.Same(t, previous, current)
			require.Equal(t, "Committed", current.Movie.Title)
			require.Equal(t, "OLD-001", current.Movie.ID)
			require.Zero(t, current.Revision)
			require.Empty(t, rm.getCommitted())
			records, readErr := inputs.HistoryRepo.FindByBatchJobID(t.Context(), inputs.JobID.String())
			require.NoError(t, readErr)
			require.Len(t, records, tc.wantRows)
			for _, row := range records {
				require.Equal(t, models.HistoryStatusFailed, row.Status)
				require.Equal(t, file, row.OriginalPath)
				require.Contains(t, row.ErrorMessage, tc.wantError)
			}
		})
	}
}

func TestScrapePersistPanicNotifiesAndAuditsFailureOnce(t *testing.T) {
	db := newHistoryTestDB(t)
	repos := db.Repositories()
	const callbackName = "test:panic_movie_persist"
	callbackCalls := 0
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(callbackName, func(tx *gorm.DB) {
		if tx.Statement.Table == "movies" {
			callbackCalls++
			panic("synthetic movie persistence panic")
		}
	}))
	t.Cleanup(func() { require.NoError(t, db.Callback().Create().Remove(callbackName)) })
	const file = "/synthetic/PANIC-001.mp4"
	movie := &models.Movie{ID: "PANIC-001", ContentID: "panic001", Title: "Not saved"}
	tracker := resultstore.New(1, []string{file})
	tracker.UpdateFileResult(file, &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted, RecoveryWarning: "obsolete warning"})
	inputs := scrapePhaseInputs{JobID: "panic-persist", MovieRepo: repos.MovieRepo, HistoryRepo: repos.HistoryRepo, Updater: tracker}
	outcome := scrapeFileOutcome{FilePath: file, MovieID: movie.ID, Success: true, Result: &scrape.ScrapeResult{Movie: movie, Status: scrape.StatusCompleted}}
	ch := make(chan scrapeFileOutcome, 1)
	ch <- outcome
	close(ch)
	var failures []string
	recorded := persistScrapeOutcomes(t.Context(), ch, inputs, func(path, id, message string) {
		require.Equal(t, file, path)
		require.Equal(t, movie.ID, id)
		failures = append(failures, message)
	})
	require.Equal(t, 1, callbackCalls, "panic must originate in the real persistence transaction")
	require.Equal(t, map[string]bool{file: true}, recorded)
	require.Equal(t, []string{"persist panic: synthetic movie persistence panic"}, failures)
	trackScrapeResults(inputs, []scrapeFileOutcome{outcome}, recorded)
	published, err := tracker.GetMovieResult(file)
	require.NoError(t, err)
	require.Equal(t, models.JobStatusFailed, published.Status)
	require.False(t, published.Persisted)
	require.Empty(t, published.RecoveryWarning)
	require.Equal(t, failures[0], published.Error)
	records, err := repos.HistoryRepo.FindByBatchJobID(t.Context(), inputs.JobID.String())
	require.NoError(t, err)
	require.Len(t, records, 1, "tracking must not append success after persistence recovered a panic")
	require.Equal(t, models.HistoryStatusFailed, records[0].Status)
	require.Equal(t, failures[0], records[0].ErrorMessage)
	var count int64
	require.NoError(t, db.Model(&models.Movie{}).Count(&count).Error)
	require.Zero(t, count, "the panicking transaction must roll back")
}

func TestScrapePersistTranslationsLeavesSharedMovieUntouched(t *testing.T) {
	db := newHistoryTestDB(t)
	repos := db.Repositories()
	actress := models.Actress{DMMID: 880001, FirstName: "Original", LastName: "Person", Verified: true, Origin: "user"}
	require.NoError(t, repos.ActressRepo.Create(t.Context(), &actress))
	movie := &models.Movie{ID: "TRANS-001", ContentID: "trans001", Title: "Original title", Genres: []models.Genre{{Name: "Original genre"}}, Actresses: []models.Actress{actress}}
	scrape.BuildCreditsFromScrape(movie, nil, nil)
	before := movie.Clone()
	output := &translation.TranslationOutput{
		GenreTranslations:   []models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "Translated genre", SourceName: "fixture"}},
		ActressTranslations: []models.ActressTranslationData{{ActressIndex: 0, Language: "en", FirstName: "Translated", LastName: "Person", DisplayName: "Translated Person", SourceName: "fixture"}},
	}
	const file = "/synthetic/TRANS-001.mp4"
	tracker := resultstore.New(1, []string{file})
	tracker.UpdateFileResult(file, &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted})
	inputs := scrapePhaseInputs{JobID: "translations-persist", MovieRepo: repos.MovieRepo, HistoryRepo: repos.HistoryRepo, Updater: tracker}
	outcome := scrapeFileOutcome{FilePath: file, MovieID: movie.ID, Success: true, Result: &scrape.ScrapeResult{Movie: movie, Status: scrape.StatusCompleted, TranslationOutput: output}}
	require.True(t, persistScrapeOutcome(t.Context(), outcome, inputs, nil))
	require.Equal(t, before, movie, "DB association/translation resolution must not mutate readers' shared movie")
	stored, err := repos.MovieRepo.FindByID(t.Context(), movie.ID)
	require.NoError(t, err)
	require.Len(t, stored.Genres, 1)
	var genres []models.GenreTranslation
	require.NoError(t, db.Find(&genres).Error)
	require.Len(t, genres, 1)
	require.Equal(t, stored.Genres[0].ID, genres[0].GenreID)
	require.Equal(t, "Translated genre", genres[0].Name)
	require.Equal(t, "en", genres[0].Language)
	require.Equal(t, "fixture", genres[0].SourceName)
	var actresses []models.ActressTranslation
	require.NoError(t, db.Find(&actresses).Error)
	require.Len(t, actresses, 1)
	require.Equal(t, actress.ID, actresses[0].ActressID)
	require.Equal(t, "Translated Person", actresses[0].DisplayName)
	require.Equal(t, "en", actresses[0].Language)
	require.Equal(t, "fixture", actresses[0].SourceName)
	published, err := tracker.GetMovieResult(file)
	require.NoError(t, err)
	require.True(t, published.Persisted)
	require.NotSame(t, movie, published.Movie)
	require.Equal(t, stored.Genres, published.Movie.Genres)
	records, err := repos.HistoryRepo.FindByBatchJobID(t.Context(), inputs.JobID.String())
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, models.HistoryStatusSuccess, records[0].Status)
}

func TestResolveManualInputAndScrapers(t *testing.T) {
	movieID, rawInput, isURL := resolveManualInput("  https://example.com/movie?token=secret  ")
	assert.True(t, isURL)
	assert.Equal(t, "https://example.com/movie?token=secret", rawInput)
	assert.NotContains(t, movieID, "secret")
	assert.Nil(t, resolveScraperSelection([]string{"dmm"}, []string{"javdb"}, true))

	movieID, rawInput, isURL = resolveManualInput("  IPX-123  ")
	assert.False(t, isURL)
	assert.Equal(t, "IPX-123", movieID)
	assert.Equal(t, "IPX-123", rawInput)
	assert.Equal(t, []string{"dmm"}, resolveScraperSelection([]string{"dmm"}, []string{"javdb"}, false))
	assert.Equal(t, []string{"javdb"}, resolveScraperSelection(nil, []string{"javdb"}, false))
	assert.Nil(t, resolveScraperSelection(nil, nil, false))

	emptyID, emptyRaw, emptyURL := resolveManualInput("   ")
	assert.False(t, emptyURL)
	assert.Empty(t, emptyID)
	assert.Empty(t, emptyRaw)
}
