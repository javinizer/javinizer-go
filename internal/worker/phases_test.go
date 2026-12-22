package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/translation"
	"github.com/javinizer/javinizer-go/internal/videocollision"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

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
func (s *stubBroadcaster) Close()         { s.mu.Lock(); s.closed = true; s.mu.Unlock() }
func (s *stubBroadcaster) isClosed() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.closed }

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
		results:    map[string]*resultstore.MovieResult{},
		provenance: map[string]*resultstore.ProvenanceData{},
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
	if r := s.results[fp]; r != nil {
		return r, nil
	}
	return nil, fmt.Errorf("not found: %s", fp)
}
func (s *stubUpdater) SetProvenance(fp string, prov *resultstore.ProvenanceData) {
	s.mu.Lock()
	s.provenance[fp] = prov
	s.mu.Unlock()
}
func (s *stubUpdater) AtomicUpdateFileResult(fp string, fn func(*resultstore.MovieResult) (*resultstore.MovieResult, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.results[fp]
	if cur == nil {
		return fmt.Errorf("not found: %s", fp)
	}
	u, err := fn(cur)
	if err == nil {
		s.results[fp] = u
	}
	return err
}
func (s *stubUpdater) AtomicUpdateFileResultWithProvenance(fp string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.results[fp]
	if cur == nil {
		return fmt.Errorf("not found: %s", fp)
	}
	u, p, err := fn(cur, s.provenance[fp])
	if err == nil {
		s.results[fp] = u
		if p != nil {
			s.provenance[fp] = p
		}
	}
	return err
}
func (s *stubUpdater) AtomicUpdateFileResultWithProvenanceAfter(fp string, tx func(func() error) error, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	var u *resultstore.MovieResult
	var p *resultstore.ProvenanceData
	called := false
	err := tx(func() error {
		called = true
		s.mu.Lock()
		defer s.mu.Unlock()
		cur := s.results[fp]
		if cur == nil {
			return fmt.Errorf("not found: %s", fp)
		}
		var e error
		u, p, e = fn(cur, s.provenance[fp])
		return e
	})
	if err != nil || !called {
		return err
	}
	s.mu.Lock()
	s.results[fp] = u
	if p != nil {
		s.provenance[fp] = p
	}
	s.mu.Unlock()
	return nil
}
func (s *stubUpdater) UpdateMovie(fp string, m *models.Movie) error {
	return s.AtomicUpdateFileResult(fp, func(c *resultstore.MovieResult) (*resultstore.MovieResult, error) { c.Movie = m; return c, nil })
}
func (s *stubUpdater) MarkExcluded(string) {}
func (s *stubUpdater) getResult(fp string) *resultstore.MovieResult {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.results[fp]
}

type stubLifecycle struct{ completed, failed, cancelled, organized bool }

func (s *stubLifecycle) MarkCompleted() { s.completed = true }
func (s *stubLifecycle) MarkFailed()    { s.failed = true }
func (s *stubLifecycle) MarkCancelled() { s.cancelled = true }
func (s *stubLifecycle) MarkOrganized() { s.organized = true }

type stubMatcher struct{ result string }

func (s *stubMatcher) MatchString(string) string                           { return s.result }
func (s *stubMatcher) Match([]models.FileMatchInfo) []matcher.MatchResult  { return nil }
func (s *stubMatcher) MatchFile(models.FileMatchInfo) *matcher.MatchResult { return nil }

type stubWorkflow struct {
	noopWorkflow
	scrapeResult *scrape.ScrapeResult
	scrapeErr    error
}

func (s *stubWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if s.scrapeResult == nil {
		return nil, nil, s.scrapeErr
	}
	c := *s.scrapeResult
	if s.scrapeResult.Movie != nil {
		mc := *s.scrapeResult.Movie
		c.Movie = &mc
	}
	return &c, nil, s.scrapeErr
}

func makeScrapeResult(id string) *scrape.ScrapeResult {
	return &scrape.ScrapeResult{Movie: &models.Movie{ID: id}}
}

func makeInputs(wf *stubWorkflow) scrapePhaseInputs {
	return scrapePhaseInputs{
		JobID: "test-job-001", Concurrency: concurrencyConfig{MaxWorkers: 1}, WF: wf,
		Matcher: &stubMatcher{result: "TEST-001"}, Broadcaster: &stubBroadcaster{}, Updater: newStubUpdater(), Lifecycle: &stubLifecycle{},
	}
}

type failingPersistRepo struct{}

func (failingPersistRepo) Create(context.Context, *models.Movie) error { return nil }
func (failingPersistRepo) Update(context.Context, *models.Movie) error { return nil }
func (failingPersistRepo) Upsert(_ context.Context, m *models.Movie) (*models.Movie, error) {
	return m, nil
}
func (failingPersistRepo) UpsertWithTranslations(context.Context, *models.Movie, []models.GenreTranslationData, []models.ActressTranslationData) (*models.Movie, error) {
	return nil, fmt.Errorf("simulated persist failure")
}
func (failingPersistRepo) FindByID(context.Context, string) (*models.Movie, error) { return nil, nil }
func (failingPersistRepo) FindByContentID(context.Context, string) (*models.Movie, error) {
	return nil, nil
}
func (failingPersistRepo) Delete(context.Context, string) error                   { return nil }
func (failingPersistRepo) List(context.Context, int, int) ([]models.Movie, error) { return nil, nil }

type g2SerializingPersistRepo struct {
	failingPersistRepo
	mu      sync.Mutex
	upserts atomic.Int32
}

func (r *g2SerializingPersistRepo) UpsertWithTranslations(_ context.Context, m *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	r.upserts.Add(1)
	r.mu.Lock()
	defer r.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	return m, nil
}

func g2RecordPeak(inFlight, peak *atomic.Int32) func() {
	cur := inFlight.Add(1)
	for p := peak.Load(); cur > p && !peak.CompareAndSwap(p, cur); p = peak.Load() {
	}
	return func() { inFlight.Add(-1) }
}

func TestScrapePhase_ConcurrencyAndOffloadedPersist(t *testing.T) {
	const maxWorkers = 5
	for _, mode := range []string{"success", "error", "panic"} {
		t.Run(mode, func(t *testing.T) {
			const numFiles = 15
			release := make(chan struct{}, numFiles)
			var inFlight, peak, completed atomic.Int32
			wf := &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				defer g2RecordPeak(&inFlight, &peak)()
				<-release
				completed.Add(1)
				if mode == "error" {
					return nil, nil, fmt.Errorf("scrape failed")
				}
				if mode == "panic" {
					panic("boom")
				}
				return makeScrapeResult("CONC-001"), nil, nil
			}}
			files, fmi := make([]string, numFiles), map[string]models.FileMatchInfo{}
			for i := range files {
				files[i] = fmt.Sprintf("file-%c.mp4", rune('a'+i))
				fmi[files[i]] = models.FileMatchInfo{Path: files[i]}
			}
			in := makeInputs(nil)
			in.WF, in.Concurrency, in.FileMatchInfo = wf, concurrencyConfig{MaxWorkers: maxWorkers}, fmi
			done := make(chan struct{})
			go func() { NewScrapePhase().Run(context.Background(), in, files, ScrapePhaseConfig{}); close(done) }()
			for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline) && peak.Load() < maxWorkers; time.Sleep(5 * time.Millisecond) {
			}
			for range numFiles {
				release <- struct{}{}
			}
			<-done
			assert.GreaterOrEqual(t, int(peak.Load()), maxWorkers)
			assert.Equal(t, int32(numFiles), completed.Load())
		})
	}

	t.Run("offloaded persist sustains concurrency", func(t *testing.T) {
		const numFiles = 20
		repo := &g2SerializingPersistRepo{}
		var inFlight, peak, completed atomic.Int32
		var rateMu sync.Mutex
		wf := &funcWorkflow{scrapeFn: func(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			defer g2RecordPeak(&inFlight, &peak)()
			time.Sleep(25 * time.Millisecond)
			rateMu.Lock()
			time.Sleep(5 * time.Millisecond)
			rateMu.Unlock()
			if !cmd.SkipPersist {
				_, _ = repo.UpsertWithTranslations(context.Background(), makeScrapeResult(cmd.MovieID).Movie, nil, nil)
			}
			completed.Add(1)
			return makeScrapeResult(cmd.MovieID), &workflow.OrchestrationMeta{}, nil
		}}
		files, fmi := make([]string, numFiles), map[string]models.FileMatchInfo{}
		for i := range files {
			files[i] = fmt.Sprintf("file-%02d.mp4", i)
			fmi[files[i]] = models.FileMatchInfo{Path: files[i]}
		}
		in := makeInputs(nil)
		in.WF, in.MovieRepo, in.Concurrency, in.FileMatchInfo = wf, repo, concurrencyConfig{MaxWorkers: maxWorkers}, fmi
		NewScrapePhase().Run(context.Background(), in, files, ScrapePhaseConfig{})
		assert.GreaterOrEqual(t, int(peak.Load()), maxWorkers)
		assert.Equal(t, int32(numFiles), completed.Load())
		assert.Equal(t, int32(numFiles), repo.upserts.Load())
		for _, f := range files {
			assert.True(t, in.Updater.(*stubUpdater).getResult(f).Persisted)
		}
	})
}

func TestScrapePhase_ManualInputHooksAndErrors(t *testing.T) {
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	const noisy = "/2/-UNKNOWN4K-224.1080p (1).mkv"
	for _, manual := range []bool{false, true} {
		in := makeInputs(&stubWorkflow{scrapeResult: makeScrapeResult("ABC-224")})
		in.Matcher = m
		cfg := ScrapePhaseConfig{}
		if manual {
			cfg.RawInputOverride = map[string]string{noisy: "ABC-224"}
		}
		NewScrapePhase().Run(t.Context(), in, []string{noisy}, cfg)
		got := in.Updater.(*stubUpdater).getResult(noisy)
		if manual {
			require.Equal(t, models.JobStatusCompleted, got.Status)
			require.Equal(t, "ABC-224", got.Movie.ID)
		} else {
			require.Equal(t, models.JobStatusFailed, got.Status)
			require.Contains(t, got.Error, "manual")
		}
	}

	var mu sync.Mutex
	var got [][3]string
	NewScrapePhase().Run(context.Background(), makeInputs(&stubWorkflow{scrapeErr: fmt.Errorf("network error")}), []string{"file.mp4"}, ScrapePhaseConfig{
		OnFileScrapeFailed: func(fp, mid, msg string) { mu.Lock(); got = append(got, [3]string{fp, mid, msg}); mu.Unlock() },
	})
	require.Len(t, got, 1)
	assert.Equal(t, "TEST-001", got[0][1])
	assert.Contains(t, got[0][2], "network error")

	for _, tc := range []struct {
		err      error
		msg      string
		code     string
		scrapers []string
	}{
		{nil, "", string(models.ScraperErrorKindUnknown), nil},
		{&models.ScraperError{Message: "fail"}, "fail", string(models.ScraperErrorKindUnknown), nil},
		{&models.ScraperError{Scraper: "javdb", Kind: models.ScraperErrorKindBlocked}, "javdb scraper error", string(models.ScraperErrorKindBlocked), []string{"javdb"}},
	} {
		msg, code, sc := classifyFileScrapeError(tc.err)
		assert.Equal(t, [2]string{tc.msg, tc.code}, [2]string{msg, code})
		assert.Equal(t, tc.scrapers, sc)
	}

	inTO := makeInputs(nil)
	inTO.WF = &funcWorkflow{scrapeFn: func(ctx context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
		select {
		case <-time.After(200 * time.Millisecond):
			return makeScrapeResult("SLOW-001"), nil, nil
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		}
	}}
	inTO.Concurrency.WorkerTimeout = time.Nanosecond
	NewScrapePhase().Run(context.Background(), inTO, []string{"file.mp4"}, ScrapePhaseConfig{})
	require.NotNil(t, inTO.Updater.(*stubUpdater).getResult("file.mp4"))

	id, raw, isURL := resolveManualInput("  https://example.com/movie?token=secret  ")
	assert.True(t, isURL && raw == "https://example.com/movie?token=secret")
	assert.NotContains(t, id, "secret")
	assert.Nil(t, resolveScraperSelection([]string{"dmm"}, []string{"javdb"}, true))
	id, raw, isURL = resolveManualInput("  IPX-123  ")
	assert.True(t, !isURL && id == "IPX-123" && raw == "IPX-123")
	assert.Equal(t, []string{"dmm"}, resolveScraperSelection([]string{"dmm"}, []string{"javdb"}, false))
	assert.Equal(t, []string{"javdb"}, resolveScraperSelection(nil, []string{"javdb"}, false))
	assert.Nil(t, resolveScraperSelection(nil, nil, false))
	id, raw, isURL = resolveManualInput("   ")
	assert.True(t, !isURL && id == "" && raw == "")
}

func TestScrapePersistProvenancePanicAndTranslations(t *testing.T) {
	t.Run("missing provenance created with deep copy", func(t *testing.T) {
		db := newHistoryTestDB(t)
		up := newStubUpdater()
		const path = "ABC-001.mp4"
		mv := &models.Movie{ID: "ABC-001", Title: "Persisted"}
		up.UpdateFileResult(path, &resultstore.MovieResult{Movie: mv, Status: models.JobStatusCompleted})
		report := workerEvidence("persisted-generation")
		require.True(t, persistScrapeOutcome(t.Context(), scrapeFileOutcome{
			FilePath: path, MovieID: mv.ID, Success: true,
			Result: &scrape.ScrapeResult{Movie: mv, Status: scrape.StatusCompleted, OfflineEvidence: report},
		}, scrapePhaseInputs{JobID: "mp", MovieRepo: db.Repositories().MovieRepo, Updater: up}, nil))
		prov := up.provenance[path]
		require.NotNil(t, prov)
		report.Observations[0].Aliases[0], report.SnapshotDigest = "mut", "mut"
		require.Equal(t, "persisted-generation", prov.OfflineEvidence.SnapshotDigest)
		require.Equal(t, "Whole alias", prov.OfflineEvidence.Observations[0].Aliases[0])
	})

	t.Run("unpublished rescrape failures preserve committed result", func(t *testing.T) {
		cErr := errors.New("result store unavailable")
		for _, tc := range []struct {
			name      string
			wf        workflow.WorkflowInterface
			commitErr error
			wantErr   string
			wantRows  int
		}{
			{"panic", &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				panic("boom-panic")
			}}, nil, "boom-panic", 1},
			{"nil result", &stubRescrapeWorkflow{}, nil, "", 0},
			{"commit fail", &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: "NEW-001"}}}, cErr, cErr.Error(), 1},
		} {
			const file = "/synthetic/OLD-001.mp4"
			db := newHistoryTestDB(t)
			rm := newStubResultMap()
			prev := &resultstore.MovieResult{Movie: &models.Movie{ID: "OLD-001", Title: "Committed"}, Status: models.JobStatusCompleted, Persisted: true}
			rm.results[file], rm.commitErr = prev, tc.commitErr
			in := makeRescrapeInputs(tc.wf)
			in.ResultMap, in.Fs, in.HistoryRepo = rm, afero.NewMemMapFs(), db.Repositories().HistoryRepo
			got, err := NewRescrapePhase().Rescrape(t.Context(), in, RescrapeCmd{FilePath: file, MovieID: "NEW-001"})
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				require.Nil(t, got)
			} else {
				require.NoError(t, err)
				require.Equal(t, models.RescrapeStatusFailed, got.Status)
			}
			cur, _ := rm.GetMovieResult(file)
			require.Same(t, prev, cur)
			rows, _ := in.HistoryRepo.FindByBatchJobID(t.Context(), in.JobID.String())
			require.Len(t, rows, tc.wantRows)
		}
	})

	t.Run("persist panic audits once and rolls back", func(t *testing.T) {
		db := newHistoryTestDB(t)
		repos := db.Repositories()
		const cb = "test:panic_movie_persist"
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register(cb, func(tx *gorm.DB) {
			if tx.Statement.Table == "movies" {
				panic("synthetic movie persistence panic")
			}
		}))
		t.Cleanup(func() { _ = db.Callback().Create().Remove(cb) })

		const file = "/synthetic/PANIC-001.mp4"
		mv := &models.Movie{ID: "PANIC-001", ContentID: "panic001", Title: "Not saved"}
		tr := resultstore.New(1, []string{file})
		tr.UpdateFileResult(file, &resultstore.MovieResult{Movie: mv, Status: models.JobStatusCompleted, RecoveryWarning: "obsolete"})
		in := scrapePhaseInputs{JobID: "panic-persist", MovieRepo: repos.MovieRepo, HistoryRepo: repos.HistoryRepo, Updater: tr}
		out := scrapeFileOutcome{FilePath: file, MovieID: mv.ID, Success: true, Result: &scrape.ScrapeResult{Movie: mv, Status: scrape.StatusCompleted}}
		ch := make(chan scrapeFileOutcome, 1)
		ch <- out
		close(ch)
		var fails []string
		rec := persistScrapeOutcomes(t.Context(), ch, in, func(_, _, m string) { fails = append(fails, m) })
		require.Equal(t, []string{"persist panic: synthetic movie persistence panic"}, fails)
		trackScrapeResults(in, []scrapeFileOutcome{out}, rec)
		pub, _ := tr.GetMovieResult(file)
		require.Equal(t, models.JobStatusFailed, pub.Status)
		require.Empty(t, pub.RecoveryWarning)
		rows, _ := repos.HistoryRepo.FindByBatchJobID(t.Context(), in.JobID.String())
		require.Len(t, rows, 1)
		var cnt int64
		require.NoError(t, db.Model(&models.Movie{}).Count(&cnt).Error)
		require.Zero(t, cnt)
	})

	t.Run("translations persist leaves shared movie untouched", func(t *testing.T) {
		db := newHistoryTestDB(t)
		repos := db.Repositories()
		act := models.Actress{DMMID: 880001, FirstName: "Original", LastName: "Person", Verified: true, Origin: "user"}
		require.NoError(t, repos.ActressRepo.Create(t.Context(), &act))
		mv := &models.Movie{ID: "TRANS-001", ContentID: "trans001", Title: "Orig", Genres: []models.Genre{{Name: "Orig genre"}}, Actresses: []models.Actress{act}}
		scrape.BuildCreditsFromScrape(mv, nil, nil)
		before := mv.Clone()
		out := &translation.TranslationOutput{
			GenreTranslations:   []models.GenreTranslationData{{GenreIndex: 0, Language: "en", Name: "Translated genre", SourceName: "fixture"}},
			ActressTranslations: []models.ActressTranslationData{{ActressIndex: 0, Language: "en", FirstName: "Translated", LastName: "Person", DisplayName: "Translated Person", SourceName: "fixture"}},
		}
		const file = "/synthetic/TRANS-001.mp4"
		tr := resultstore.New(1, []string{file})
		tr.UpdateFileResult(file, &resultstore.MovieResult{Movie: mv, Status: models.JobStatusCompleted})
		in := scrapePhaseInputs{JobID: "tp", MovieRepo: repos.MovieRepo, HistoryRepo: repos.HistoryRepo, Updater: tr}
		require.True(t, persistScrapeOutcome(t.Context(), scrapeFileOutcome{
			FilePath: file, MovieID: mv.ID, Success: true, Result: &scrape.ScrapeResult{Movie: mv, Status: scrape.StatusCompleted, TranslationOutput: out},
		}, in, nil))
		require.Equal(t, before, mv)
		var g []models.GenreTranslation
		require.NoError(t, db.Find(&g).Error)
		require.Len(t, g, 1)
		var a []models.ActressTranslation
		require.NoError(t, db.Find(&a).Error)
		require.Len(t, a, 1)
		pub, _ := tr.GetMovieResult(file)
		require.True(t, pub.Persisted && pub.Movie != mv)
	})
}

type stubApplyWorkflow struct {
	noopWorkflow
	applyResult *workflow.ApplyResult
	applyErr    error
	applyCalled int
	lastCmd     workflow.ApplyCmd
	mu          sync.Mutex
}

func (s *stubApplyWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCalled++
	s.lastCmd = cmd
	s.mu.Unlock()
	return s.applyResult, s.applyErr
}
func (s *stubApplyWorkflow) getLastCmd() workflow.ApplyCmd {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCmd
}
func (s *stubApplyWorkflow) getApplyCalled() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.applyCalled
}

func makeApplyInputs(wf workflow.WorkflowInterface) applyPhaseInputs {
	return applyPhaseInputs{
		JobID: "test-apply-001", Concurrency: concurrencyConfig{MaxWorkers: 1}, NFOEnabled: true,
		WF: wf, Results: map[string]*resultstore.MovieResult{}, Excluded: map[string]bool{},
		Destination: "/output", Broadcaster: &stubBroadcaster{}, Updater: newStubUpdater(), Lifecycle: &stubLifecycle{},
	}
}

func minimalApplyInputs(t *testing.T, store resultstore.Store, withLock bool) applyPhaseInputs {
	t.Helper()
	in := applyPhaseInputs{
		JobID: models.NewJobID(), WF: noopWorkflow{}, Results: map[string]*resultstore.MovieResult{},
		Updater: store, Broadcaster: &stubBroadcaster{}, Lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
	}
	if withLock {
		in.Family = newMovieFamily(store, lockerFunc(func([]string) func() { return func() {} }), nil, "", "")
	}
	return in
}

type g1AuditEvent struct {
	message  string
	severity models.EventSeverity
	eventCtx map[string]any
}

type recordingEmitter struct {
	mu     sync.Mutex
	events []g1AuditEvent
	err    error
}

func (e *recordingEmitter) EmitOrganizeEvent(ctx context.Context, _, msg string, sev models.EventSeverity, ectx map[string]any) error {
	if ctx.Err() != nil {
		return fmt.Errorf("event emitter: caller context cancelled: %w", ctx.Err())
	}
	e.mu.Lock()
	e.events = append(e.events, g1AuditEvent{message: msg, severity: sev, eventCtx: ectx})
	e.mu.Unlock()
	return e.err
}
func (e *recordingEmitter) EmitScraperEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *recordingEmitter) EmitSystemEvent(context.Context, string, string, models.EventSeverity, map[string]any) error {
	return nil
}
func (e *recordingEmitter) Stats() (int64, int64) { return 0, 0 }
func (e *recordingEmitter) recorded() []g1AuditEvent {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]g1AuditEvent(nil), e.events...)
}
func (e *recordingEmitter) messages() []string {
	var out []string
	for _, ev := range e.recorded() {
		out = append(out, ev.message)
	}
	return out
}

func g1MR(p, id string) *resultstore.MovieResult {
	return &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: filepath.Ext(p), MovieID: id},
		Status:        models.JobStatusCompleted, Movie: &models.Movie{ID: id, Title: "T"},
	}
}

func g1WaitCh(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
	}
}

func g1BlockCheck(t *testing.T, ch <-chan error, d time.Duration) {
	t.Helper()
	select {
	case err := <-ch:
		t.Fatalf("did not block: %v", err)
	case <-time.After(d):
	}
}

func TestApplyPhaseProgressSkipsAndCmdFallback(t *testing.T) {
	var mu sync.Mutex
	wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
	in := makeApplyInputs(wf)
	in.Concurrency.MaxWorkers = 4
	for i := range 5 {
		p := fmt.Sprintf("/s/%d.mp4", i)
		in.Results[p] = g1MR(p, "IPX-777")
	}
	seen, starts := map[int]bool{}, map[string]bool{}
	NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, MergeOptions: workflow.MergeOptions{ForceOverwrite: true}, Destination: "/out",
		OnFileOrganizeStart: func(p string) { mu.Lock(); starts[p] = true; mu.Unlock() },
		OnFileProgress:      func(proc, tot int) { assert.Equal(t, 5, tot); mu.Lock(); seen[proc] = true; mu.Unlock() },
	})
	assert.True(t, len(seen) == 5 && len(starts) == 5)

	inFail, inCan := makeApplyInputs(&stubApplyWorkflow{applyErr: errors.New("disk full")}), makeApplyInputs(wf)
	for i := range 3 {
		p := fmt.Sprintf("/s/%d.mp4", i)
		inFail.Results[p], inCan.Results[p] = g1MR(p, "IPX-777"), g1MR(p, "IPX-777")
	}
	fSeen, fCalls, pCalls := map[int]bool{}, 0, 0
	NewApplyPhase().Run(context.Background(), inFail, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out", OnFileProgress: func(proc, _ int) { mu.Lock(); fSeen[proc] = true; mu.Unlock() }})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewApplyPhase().Run(ctx, inCan, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out", OnFileProgress: func(int, int) { fCalls++ }, OnPhaseComplete: func(int, int) { pCalls++ }})
	assert.True(t, len(fSeen) == 3 && inCan.Lifecycle.(*stubLifecycle).cancelled && fCalls == 3 && pCalls == 0)

	for _, kind := range []string{"excluded", "nil-movie", "failed"} {
		wfS := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "IPX-777"}}}
		inS := makeApplyInputs(wfS)
		r := g1MR("/s/a.mp4", "IPX-777")
		switch kind {
		case "excluded":
			inS.Excluded["/s/a.mp4"] = true
		case "nil-movie":
			r.Movie = nil
		case "failed":
			r.Status = models.JobStatusFailed
		}
		inS.Results["/s/a.mp4"] = r
		NewApplyPhase().Run(context.Background(), inS, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out"})
		assert.Zero(t, wfS.getApplyCalled())
	}

	st := resultstore.New(2, []string{"/prior", "/skipped"})
	st.UpdateFileResult("/prior", &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "p"}})
	st.UpdateFileResult("/skipped", &resultstore.MovieResult{Status: models.JobStatusFailed, Movie: &models.Movie{ID: "s"}})
	assert.Equal(t, int64(3), countRemainingApplyFailures(applyPhaseInputs{
		Results: map[string]*resultstore.MovieResult{
			"/prior": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "p"}}, "/skipped": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "s"}},
			"/scrape": {Status: models.JobStatusFailed}, "/excl": {Status: models.JobStatusFailed, Movie: &models.Movie{ID: "e"}},
		},
		Excluded: map[string]bool{"/excl": true}, Updater: st,
	}, []applyFileOutcome{{FilePath: "/prior", Success: true}, {FilePath: "/skipped", Success: true}, {FilePath: "/fail", Failed: true}, {FilePath: "/panic", Panic: true}}))

	const fp = "/source/folder/IPX-777.mp4"
	fr := g1MR(fp, "IPX-777")
	inB := makeApplyInputs(&stubApplyWorkflow{})
	inB.Destination = ""
	c1, afc1, ok1 := buildApplyCmd(fp, fr.Movie, fr, inB, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, OperationModeOverride: operationmode.OperationModeInPlaceNoRenameFolder}, context.Background())
	c2, _, ok2 := buildApplyCmd(fp, fr.Movie, fr, inB, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{Skip: true}}, context.Background())
	assert.True(t, ok1 && ok2 && c1.DestPath == filepath.Dir(fp) && afc1.Destination == filepath.Dir(fp) && c2.DestPath == filepath.Dir(fp))
}

type g1PrimingStubWF struct {
	stubApplyWorkflow
	planErrOn, planBlock map[string]bool
	mu                   sync.Mutex
	primeCalls           []string
	applyCmds            []workflow.ApplyCmd
}

func (s *g1PrimingStubWF) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	src := cmd.Match.Path
	s.mu.Lock()
	s.primeCalls = append(s.primeCalls, src)
	block, errs := s.planBlock[src], s.planErrOn[src]
	s.mu.Unlock()
	if block {
		<-ctx.Done()
		return organizer.DuplicatePriming{}, ctx.Err()
	}
	if errs {
		return organizer.DuplicatePriming{}, fmt.Errorf("plan boom %s", src)
	}
	return organizer.DuplicatePriming{SourcePath: src, TargetPath: filepath.Join(cmd.DestPath, strings.ToLower(cmd.Match.MovieID)+".mkv"), WillMove: true}, nil
}
func (s *g1PrimingStubWF) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	s.mu.Lock()
	s.applyCmds = append(s.applyCmds, cmd)
	s.mu.Unlock()
	return s.stubApplyWorkflow.Apply(ctx, cmd)
}

type g1OrgBackedWF struct {
	noopWorkflow
	mu                                    sync.Mutex
	org                                   *organizer.Organizer
	dl                                    *downloader.Downloader
	fs                                    afero.Fs
	failPath                              string
	vanishBeforeApply, panicBeforeApply   map[string]bool
	applyReturnSignal, waitForApplyReturn map[string]chan struct{}
	entryErr                              error
}

func (w *g1OrgBackedWF) orgCmd(cmd workflow.ApplyCmd) organizer.OrganizeCmd {
	return organizer.OrganizeCmd{
		Match: cmd.Match, Movie: cmd.Movie, DestDir: cmd.DestPath, ForceUpdate: cmd.Organize.ForceUpdate,
		MoveFiles: cmd.Organize.MoveFiles, LinkMode: cmd.Organize.LinkMode, DryRun: cmd.DryRun,
		OperationMode: cmd.OperationMode, ForceRenameFile: cmd.Organize.ForceRenameFile, DuplicateTracker: cmd.Organize.DuplicateTracker,
	}
}
func (w *g1OrgBackedWF) PlanDuplicatePriming(ctx context.Context, cmd workflow.ApplyCmd) (organizer.DuplicatePriming, error) {
	if cmd.Organize.Skip || w.org == nil {
		return organizer.DuplicatePriming{}, nil
	}
	plan, err := w.org.PlanOrganize(ctx, w.orgCmd(cmd))
	if err != nil || (plan.TargetPath != "" && !w.org.PlanSourceExists(plan)) {
		return organizer.DuplicatePriming{}, err
	}
	return organizer.DuplicatePriming{SourcePath: plan.SourcePath, TargetPath: plan.TargetPath, WillMove: plan.WillMove}, nil
}
func (w *g1OrgBackedWF) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	w.mu.Lock()
	w.entryErr = ctx.Err()
	w.mu.Unlock()
	if ch := w.waitForApplyReturn[cmd.Match.Path]; ch != nil {
		<-ch
	}
	if ch := w.applyReturnSignal[cmd.Match.Path]; ch != nil {
		defer close(ch)
	}
	if w.panicBeforeApply[cmd.Match.Path] {
		panic("owner apply boom")
	}
	if w.failPath != "" && cmd.Match.Path == w.failPath {
		return nil, errors.New("organize failed before download")
	}
	if w.vanishBeforeApply[cmd.Match.Path] {
		_ = w.fs.Remove(cmd.Match.Path)
	}
	var orgRes *organizer.OrganizeResult
	destDir := cmd.DestPath
	if w.org != nil {
		var err error
		if orgRes, err = w.org.Organize(ctx, w.orgCmd(cmd)); err != nil {
			return nil, err
		}
		destDir = orgRes.FolderPath
	}
	if w.dl != nil {
		if _, err := w.dl.Download(ctx, downloader.DownloadCmd{
			Movie: cmd.Movie, DestDir: destDir, OverwriteExistingMedia: cmd.OverwriteExistingMedia,
			Dedup: cmd.Dedup, DedupOwnerKey: cmd.DedupOwnerKey, DedupLogicalKey: cmd.DedupLogicalKey,
		}); err != nil {
			return nil, err
		}
	}
	return &workflow.ApplyResult{Movie: cmd.Movie, OrganizeResult: orgRes}, nil
}

func g1Org(fs afero.Fs) *organizer.Organizer {
	return organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
}

func g1DupRun(t *testing.T, wf *g1OrgBackedWF, maxWorkers int, force, resident bool, tweak func(resPath string)) (afero.Fs, string, string, *sync.Map) {
	t.Helper()
	fs := afero.NewMemMapFs()
	wf.fs, wf.org = fs, g1Org(fs)
	dest := filepath.Join(t.TempDir(), "dest")
	var paths []string
	var resPath string
	if resident {
		mustWriteFile(t, fs, "/in/B.mkv", "b-bytes")
		resPath = filepath.Join(dest, "ABC-123", "ABC-123.mkv")
		mustWriteFile(t, fs, resPath, "resident-bytes")
		paths = []string{"/in/B.mkv", resPath}
	} else {
		mustWriteFile(t, fs, "/in/A.mkv", "a-bytes")
		mustWriteFile(t, fs, "/in/B.mkv", "b-bytes")
		paths = []string{"/in/A.mkv", "/in/B.mkv"}
	}
	if tweak != nil {
		tweak(resPath)
	}
	in := makeApplyInputs(wf)
	in.Concurrency.MaxWorkers, in.Destination = maxWorkers, dest
	for _, p := range paths {
		in.Results[p] = g1MR(p, "ABC-123")
	}
	failed := &sync.Map{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true, ForceUpdate: force}, Destination: dest, OnFileFailed: func(fp, m string) { failed.Store(fp, m) }})
	}()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("apply phase deadlocked")
	}
	return fs, dest, resPath, failed
}

func TestApplyPhasePrimingBudgetsAndDuplicateClaims(t *testing.T) {
	wf := &g1PrimingStubWF{planErrOn: map[string]bool{"/s/bad.mp4": true}}
	wf.applyResult = &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}
	in := makeApplyInputs(wf)
	in.Concurrency.MaxWorkers = 2
	for _, p := range []string{"/s/skip.mp4", "/s/bad.mp4", "/s/good.mp4"} {
		in.Results[p] = g1MR(p, "M-100")
	}
	NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/s/skip.mp4" {
				return errors.New("skip")
			}
			return nil
		},
	})
	assert.Equal(t, []string{"/s/bad.mp4", "/s/good.mp4"}, wf.primeCalls)
	assert.Len(t, wf.applyCmds, 2)

	var org, fail int
	var hasDL bool
	inH := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}})
	inH.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 120 * time.Millisecond}
	inH.Results["/s/a.mp4"], inH.Results["/s/b.mp4"] = g1MR("/s/a.mp4", "M-100"), g1MR("/s/b.mp4", "M-100")
	NewApplyPhase().Run(context.Background(), inH, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out",
		PreApplyFunc: func(ctx context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/s/a.mp4" {
				_, hasDL = ctx.Deadline()
				<-ctx.Done()
				return ctx.Err()
			}
			return nil
		},
		OnPhaseComplete: func(o, f int) { org, fail = o, f },
	})
	assert.True(t, hasDL && org == 1 && fail == 0)

	inP := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}})
	inP.Concurrency.MaxWorkers = 2
	inP.Results["/s/pan.mp4"], inP.Results["/s/ok.mp4"] = g1MR("/s/pan.mp4", "M-100"), g1MR("/s/ok.mp4", "M-100")
	NewApplyPhase().Run(context.Background(), inP, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			if afc.FilePath == "/s/pan.mp4" {
				panic("priming hook boom")
			}
			return nil
		},
		OnPhaseComplete: func(o, f int) { org, fail = o, f },
	})
	assert.True(t, org == 1 && fail == 1 && strings.Contains(inP.Updater.(*stubUpdater).getResult("/s/pan.mp4").Error, "priming hook boom"))

	fs := mkMemFS(t, map[string]string{"/in/A.mkv": "a-bytes"})
	wfF := &g1OrgBackedWF{fs: fs, org: g1Org(fs)}
	inF := makeApplyInputs(wfF)
	inF.Concurrency = concurrencyConfig{MaxWorkers: 1, WorkerTimeout: 100 * time.Millisecond}
	inF.Results["/in/A.mkv"] = g1MR("/in/A.mkv", "ABC-123")
	NewApplyPhase().Run(context.Background(), inF, ApplyPhaseConfig{
		OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/dest",
		PreApplyFunc: func(context.Context, *ApplyFileContext) error { time.Sleep(220 * time.Millisecond); return nil },
	})
	assert.ErrorIs(t, wfF.entryErr, context.DeadlineExceeded)
	assert.Contains(t, inF.Updater.(*stubUpdater).getResult("/in/A.mkv").Error, "timed out")
	mustStatOK(t, fs, "/in/A.mkv")
	mustNotExist(t, fs, "/dest/ABC-123/ABC-123.mkv")

	wfT := &g1PrimingStubWF{planBlock: map[string]bool{"/s/slow.mp4": true}}
	wfT.applyResult = &workflow.ApplyResult{Movie: &models.Movie{ID: "M-100"}}
	inT := makeApplyInputs(wfT)
	inT.Concurrency = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 120 * time.Millisecond}
	inT.Results["/s/slow.mp4"], inT.Results["/s/ok.mp4"] = g1MR("/s/slow.mp4", "M-100"), g1MR("/s/ok.mp4", "M-100")
	NewApplyPhase().Run(context.Background(), inT, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Destination: "/out", OnPhaseComplete: func(o, f int) { org, fail = o, f }})
	assert.True(t, org == 1 && fail == 1 && strings.Contains(inT.Updater.(*stubUpdater).getResult("/s/slow.mp4").Error, "duplicate preflight planning timed out"))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 'J', 'F', 'I', 'F', 0x00, 0x01, 0xFF, 0xD9})
	}))
	defer srv.Close()
	dlCfg := &downloader.Config{DownloadPoster: true, PosterFormat: "<ID>-poster.jpg"}
	for _, mw := range []int{1, 2} {
		dest, mover, res := "/zzz/dest", "/aaa/ABC-123.mkv", "/zzz/dest/ABC-123/ABC-123.mkv"
		fsD := mkMemFS(t, map[string]string{mover: "m", res: "r"})
		inD := makeApplyInputs(&g1OrgBackedWF{org: g1Org(fsD), dl: downloader.NewDownloader(srv.Client(), fsD, dlCfg, nil)})
		inD.Concurrency, inD.Destination = concurrencyConfig{MaxWorkers: mw, WorkerTimeout: 2 * time.Second}, dest
		for _, p := range []string{mover, res} {
			mr := g1MR(p, "ABC-123")
			mr.Movie.Poster.PosterURL = srv.URL + "/p.jpg"
			inD.Results[p] = mr
		}
		var fd sync.Map
		NewApplyPhase().Run(context.Background(), inD, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, Download: true, OverwriteExistingMedia: true, Destination: dest, OnFileFailed: func(p, e string) { fd.Store(p, e) }})
		_, rf := fd.Load(res)
		assert.False(t, rf)
	}

	fsR := afero.NewMemMapFs()
	require.NoError(t, fsR.MkdirAll("/dest", 0o755))
	owner, sib := "/src/a-p1.mkv", "/src/b-p2.mkv"
	inR := makeApplyInputs(&g1OrgBackedWF{failPath: owner, dl: downloader.NewDownloader(srv.Client(), fsR, dlCfg, nil)})
	inR.Concurrency, inR.Destination = concurrencyConfig{MaxWorkers: 2, WorkerTimeout: 2 * time.Second}, "/dest"
	for _, p := range []string{owner, sib} {
		mr := g1MR(p, "OLD-100")
		mr.Movie.Poster.PosterURL = srv.URL + "/p.jpg"
		inR.Results[p] = mr
	}
	var fR sync.Map
	NewApplyPhase().Run(context.Background(), inR, ApplyPhaseConfig{
		Download: true, OverwriteExistingMedia: true, Destination: "/dest",
		PreApplyFunc: func(_ context.Context, afc *ApplyFileContext) error {
			c := afc.Movie.Clone()
			c.ID = "NEW-200"
			afc.Movie = c
			afc.Match.MovieID = "NEW-200"
			return nil
		},
		OnFileFailed: func(p, e string) { fR.Store(p, e) },
	})
	_, of := fR.Load(owner)
	_, sf := fR.Load(sib)
	assert.True(t, of && !sf)
	mustStatOK(t, fsR, "/dest/NEW-200-poster.jpg")

	for _, force := range []bool{false, true} {
		fsV, destV, _, fV := g1DupRun(t, &g1OrgBackedWF{vanishBeforeApply: map[string]bool{"/in/A.mkv": true}}, 2, force, false, nil)
		b, _ := afero.ReadFile(fsV, filepath.Join(destV, "ABC-123", "ABC-123.mkv"))
		_, fA := fV.Load("/in/A.mkv")
		_, fB := fV.Load("/in/B.mkv")
		assert.True(t, string(b) == "b-bytes" && fA && !fB)

		fsS, destS, _, fS := g1DupRun(t, &g1OrgBackedWF{}, 1, force, false, nil)
		bS, _ := afero.ReadFile(fsS, filepath.Join(destS, "ABC-123", "ABC-123.mkv"))
		_, fsB := fS.Load("/in/B.mkv")
		assert.True(t, string(bS) == "a-bytes" && fsB == !force)
	}
	fsPan, destPan, _, _ := g1DupRun(t, &g1OrgBackedWF{panicBeforeApply: map[string]bool{"/in/A.mkv": true}}, 2, false, false, nil)
	bP, _ := afero.ReadFile(fsPan, filepath.Join(destPan, "ABC-123", "ABC-123.mkv"))
	assert.Equal(t, []byte("b-bytes"), bP)

	for _, mw := range []int{1, 2} {
		for _, force := range []bool{false, true} {
			for _, ghost := range []bool{false, true} {
				wfRes := &g1OrgBackedWF{}
				fsG, _, resP, fG := g1DupRun(t, wfRes, mw, force, true, func(rp string) {
					if ghost {
						wfRes.vanishBeforeApply = map[string]bool{rp: true}
					}
					ch := make(chan struct{})
					wfRes.applyReturnSignal, wfRes.waitForApplyReturn = map[string]chan struct{}{rp: ch}, map[string]chan struct{}{"/in/B.mkv": ch}
				})
				got, _ := afero.ReadFile(fsG, resP)
				_, fm := fG.Load("/in/B.mkv")
				if ghost {
					assert.True(t, string(got) == "b-bytes" && !fm)
				} else {
					assert.True(t, string(got) == "resident-bytes" && fm == !force)
				}
			}
		}
	}
	wfAb := &g1OrgBackedWF{}
	fsAb, _, resAb, _ := g1DupRun(t, wfAb, 2, false, true, func(rp string) { wfAb.panicBeforeApply = map[string]bool{rp: true} })
	bAb, _ := afero.ReadFile(fsAb, resAb)
	assert.Equal(t, []byte("resident-bytes"), bAb)
}

type g1FailPersister struct{ calls *int32 }

func (p *g1FailPersister) Persist() error { *p.calls++; return errors.New("disk read-only") }

type g1RetryLedgerRepo struct {
	hookJobRepo
	saved   *models.Job
	failure error
}

func (r *g1RetryLedgerRepo) FindByID(context.Context, string) (*models.Job, error) {
	return nil, nil
}
func (r *g1RetryLedgerRepo) CommitEnvelope(_ context.Context, row *models.Job, gen uint64) (uint64, error) {
	if r.failure != nil {
		return gen, r.failure
	}
	cp := *row
	r.saved = &cp
	return gen + 1, nil
}

type g1StallingEmitter struct{ recordingEmitter }

func (e *g1StallingEmitter) EmitOrganizeEvent(ctx context.Context, _, _ string, _ models.EventSeverity, _ map[string]any) error {
	<-ctx.Done()
	return ctx.Err()
}

type g1BlockingCollisionRepo struct {
	database.CreditCollisionRepositoryInterface
	entered, release chan struct{}
	retOK            bool
}

func (r *g1BlockingCollisionRepo) CountOpenByMovieBatch(ctx context.Context, ids []string) (map[string]int64, error) {
	close(r.entered)
	<-r.release
	if r.retOK {
		return map[string]int64{}, nil
	}
	return r.CreditCollisionRepositoryInterface.CountOpenByMovieBatch(ctx, ids)
}

func TestApplyPhaseRecoveryRetryAuditAndGates(t *testing.T) {
	var pCalls int32
	require.NotPanics(t, func() {
		(&applyPhase{}).Run(context.Background(), applyPhaseInputs{
			JobID: models.NewJobID(), WF: noopWorkflow{}, Results: map[string]*resultstore.MovieResult{},
			Updater: resultstore.New(0, nil), Lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
			persister: &g1FailPersister{calls: &pCalls},
		}, ApplyPhaseConfig{})
	})
	assert.Equal(t, int32(1), pCalls)

	mv := &models.Movie{ID: "TEST-002"}
	inW := makeApplyInputs(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: mv, PublicationFinalized: true, RecoveryWarning: "cleanup pending"}})
	row := g1MR("/s/t.mp4", mv.ID)
	inW.Results["/s/t.mp4"] = row
	inW.Updater.(*stubUpdater).UpdateFileResult("/s/t.mp4", row)
	org, fail, warn := 0, 0, 0
	NewApplyPhase().Run(t.Context(), inW, ApplyPhaseConfig{Destination: "/out", OnFileOrganized: func(string) { org++ }, OnFileRecoveryWarning: func(_, w string) { require.Equal(t, "cleanup pending", w); warn++ }, OnFileFailed: func(string, string) { fail++ }})
	assert.True(t, org == 0 && fail == 0 && warn == 1 && inW.Lifecycle.(*stubLifecycle).organized)

	require.False(t, retryWritebackClearedFailure(applyPhaseInputs{}, applyFileOutcome{FilePath: "/x.mp4"}))
	var ce *EditAdmissionConflictError
	require.ErrorAs(t, formatPosterWitnessConflict("IPX-100", poster.WitnessConflictKind(99)), &ce)
	mRepo := &stubMovieRepo{
		upsertWithTranslationsFn: func(context.Context, *models.Movie, []models.GenreTranslationData, []models.ActressTranslationData) (*models.Movie, error) {
			return nil, context.Canceled
		},
	}
	require.False(t, persistScrapeOutcome(context.Background(), scrapeFileOutcome{FilePath: "/x.mp4", MovieID: "IPX-100", Result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "IPX-100"}}}, scrapePhaseInputs{MovieRepo: mRepo}, nil))

	f := g1NewSkippedFenceFixture(t)
	comp := f.store.CloneResults()[g1SkippedFencePath]
	comp.Status, comp.Error, comp.ErrorCode, comp.VideoCollision = models.JobStatusCompleted, "", "", nil
	f.store.UpdateFileResult(g1SkippedFencePath, comp)
	adm, _ := f.store.GetMovieResult(g1SkippedFencePath)
	f.afc.MovieResult = adm
	job := newBatchJob([]string{g1SkippedFencePath})
	job.results = f.store
	f.inputs.RecordApplyRetryFailure = job.recordApplyRetryFailure
	fs, dir := witnessFixture(t)
	w, _ := json.Marshal(poster.PromoteWitness{PosterID: f.movie.ID, URL: f.movie.Poster.PosterURL, ResultID: adm.ResultID, PrevRevision: adm.Revision, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
	mustWriteFile(t, fs, filepath.Join(dir, ".promote-"+f.movie.ID+".json"), string(w))
	mustWriteFile(t, fs, filepath.Join(dir, f.movie.ID+".jpg"), "uncommitted")
	mustWriteFile(t, fs, filepath.Join(dir, f.movie.ID+".jpg.bak"), "old")
	ed := newEditorForStore(f.store)
	ed.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-W1"})
	f.inputs.Family = ed.family()
	before, prov := f.store.CloneResults(), f.store.GetProvenance(g1SkippedFencePath)
	f.assertFenced(t, f.run(t), before, prov)
	dRepo := &g1RetryLedgerRepo{}
	require.NoError(t, persistToDatabase(dRepo, job))
	restored := (&JobStore{fs: afero.NewMemMapFs()}).reconstructBatchJob(dRepo.saved)
	require.Equal(t, "APPLY_RECEIPT_PERSIST_FAILED", restored.GetStatus().Results[g1SkippedFencePath].ErrorCode)
	rIn := restored.controller.buildApplyInputs(nil, BatchJobConfig{}, ApplyPhaseConfig{}, nil)
	require.True(t, countRemainingApplyFailures(rIn, nil) == 1 && !retryWritebackClearedFailure(rIn, applyFileOutcome{FilePath: g1SkippedFencePath, Success: true}))
	mjRepo := &hookJobRepo{
		findByIDFn: func(_ context.Context, id string) (*models.Job, error) {
			assert.Equal(t, "JOB-W1", id)
			return dRepo.saved, nil
		},
	}
	n, err := (&TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: mjRepo}).ReconcileRekeyWitnesses(t.Context())
	require.True(t, err == nil && n == 1)
	f.inputs = rIn
	retry := f.run(t)
	require.True(t, retry.Success && !retry.Failed && countRemainingApplyFailures(rIn, []applyFileOutcome{{FilePath: g1SkippedFencePath, Success: true}}) == 0)

	j2 := newBatchJob([]string{"a"})
	j2.recordApplyRetryFailure("a", nil, "ign")
	j2.recordApplyRetryFailure("a", &resultstore.MovieResult{}, "ign")
	j2.results.UpdateFileResult("a", &resultstore.MovieResult{ResultID: "r1", Movie: &models.Movie{ID: "ABC-123"}, Status: models.JobStatusCompleted})
	adm2, _ := j2.results.GetMovieResult("a")
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				j2.recordApplyRetryFailure("a", adm2, "fenced")
				_ = j2.GetStatus()
				_ = j2.applyRetryFailurePending("a", adm2)
				_, _ = snapshotForPersist(j2)
			}
		}()
	}
	wg.Wait()
	require.ErrorContains(t, persistToDatabase(&g1RetryLedgerRepo{failure: errors.New("disk full")}, j2), "disk full")
	require.Contains(t, j2.GetStatus().PersistError, "disk full")

	const af, am, ad = "/source/IPX-777.mp4", "IPX-777", "/output/IPX-777/IPX-777.mp4"
	orgRes := func(ws ...string) *workflow.ApplyResult {
		return &workflow.ApplyResult{Movie: &models.Movie{ID: am}, OrganizeResult: &organizer.OrganizeResult{NewPath: ad, Warnings: ws}}
	}
	runA := func(wf workflow.WorkflowInterface, em eventlog.EventEmitter) (*recordingEmitter, []models.History) {
		db := newHistoryTestDB(t)
		rec := &recordingEmitter{}
		if em == nil {
			em = rec
		}
		in := makeApplyInputs(wf)
		in.JobID, in.OperationMode, in.ApplyGeneration, in.Emitter, in.HistoryRepo = "aj", "organize", 7, em, db.Repositories().HistoryRepo
		in.Results[af] = g1MR(af, am)
		in.Updater.(*stubUpdater).UpdateFileResult(af, in.Results[af])
		NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}, MergeOptions: workflow.MergeOptions{ForceOverwrite: true}, Destination: "/output"})
		rows, _ := db.Repositories().HistoryRepo.FindByBatchJobID(context.Background(), "aj")
		return rec, rows
	}
	canceled := fmt.Errorf("int: %w", context.Canceled)
	e1, r1 := runA(&stubApplyWorkflow{applyResult: &workflow.ApplyResult{}, applyErr: canceled}, nil)
	assert.True(t, len(e1.recorded()) == 0 && len(r1) == 0)
	e2, _ := runA(&stubApplyWorkflow{applyResult: orgRes("clobbered"), applyErr: canceled}, nil)
	assert.Equal(t, []string{"Organize warning for IPX-777: clobbered"}, e2.messages())
	resW := orgRes("dup skipped")
	resW.RecoveryWarning = "pending at https://alice:s3cret@example.com/x?token=abc"
	e3, _ := runA(&stubApplyWorkflow{applyResult: resW}, nil)
	assert.True(t, len(e3.messages()) == 3 && !strings.Contains(e3.messages()[2], "s3cret"))
	prev := applyAuditTimeout
	applyAuditTimeout = 40 * time.Millisecond
	t.Cleanup(func() { applyAuditTimeout = prev })
	_, r4 := runA(&stubApplyWorkflow{applyResult: orgRes("w1"), applyErr: errors.New("disk full")}, &g1StallingEmitter{})
	assert.True(t, len(r4) == 1 && r4[0].Status == models.HistoryStatusFailed)

	em := &recordingEmitter{}
	jA := newBatchJob([]string{af}, &JobConfig{BatchJobDeps: BatchJobDeps{WF: &stubApplyWorkflow{applyResult: orgRes()}, BatchCfg: BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 5 * time.Second}, Emitter: em}})
	jA.SetResultDirect(af, g1MR(af, am))
	jA.controller.markStarted(models.JobStatusPending, JobPhaseScrape, func() {})
	jA.lifecycle.MarkCompleted()
	jA.lifecycle.applyGeneration = 10
	require.NoError(t, jA.Controller().StartApply(context.Background(), ApplyPhaseConfig{Destination: "/output", OrganizeOptions: workflow.OrganizeOptions{MoveFiles: true}}))
	require.NoError(t, jA.Controller().Wait())
	assert.Equal(t, uint64(11), em.recorded()[0].eventCtx["apply_generation"])

	for _, retOK := range []bool{true, false} {
		var lookup *g1BlockingCollisionRepo
		if retOK {
			lookup = &g1BlockingCollisionRepo{entered: make(chan struct{}), release: make(chan struct{}), retOK: true}
		} else {
			db := newActressEditTestDB(t)
			mv, act := models.Movie{ContentID: "c1", ID: "C-1"}, models.Actress{FirstName: "Col", Verified: true, Origin: "user"}
			require.NoError(t, db.Create(&mv).Error)
			require.NoError(t, db.Create(&act).Error)
			cr := models.MovieCredit{MovieContentID: mv.ContentID, ActressID: act.ID, CreditedName: "Col"}
			require.NoError(t, db.Create(&cr).Error)
			require.NoError(t, db.Create(&models.CreditCollision{CreditID: cr.ID, MovieContentID: mv.ContentID, Field: models.CreditFieldCreditedName, Status: models.CollisionStatusOpen}).Error)
			lookup = &g1BlockingCollisionRepo{CreditCollisionRepositoryInterface: db.Repositories().CreditCollisionRepo, entered: make(chan struct{}), release: make(chan struct{})}
		}
		wfG := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: &models.Movie{ID: "x"}}}
		inG := makeApplyInputs(wfG)
		inG.CollisionRepo = lookup
		rG := &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "C-1", ContentID: "c1"}}
		inG.Results["/in/c.mp4"] = rG
		inG.Updater.UpdateFileResult("/in/c.mp4", rG)
		ctxG, canG := context.WithCancel(context.Background())
		doneG := make(chan struct{})
		go func() { NewApplyPhase().Run(ctxG, inG, ApplyPhaseConfig{Destination: t.TempDir()}); close(doneG) }()
		<-lookup.entered
		canG()
		close(lookup.release)
		<-doneG
		assert.True(t, inG.Lifecycle.(*stubLifecycle).cancelled && wfG.getApplyCalled() == 0)
	}

	for _, tc := range []struct {
		counts       map[string]int64
		err          error
		code, reason string
	}{
		{map[string]int64{"movie": 1}, nil, models.FileErrorCodeCreditConflict, "apply blocked by an open credit collision"},
		{nil, errors.New("db down"), models.FileErrorCodeCreditStatusUnavailable, "apply blocked because credit collision status is unavailable"},
	} {
		for _, pre := range []bool{false, true} {
			calls := 0
			repo := &stubCollisionRepo{
				countOpenByMovieBatchFn: func(_ context.Context, ids []string) (map[string]int64, error) {
					calls++
					assert.Equal(t, []string{"movie"}, ids)
					return tc.counts, tc.err
				},
			}
			t.Cleanup(func() { assert.Equal(t, 1, calls) })
			in, orig := makeApplyInputs(&stubApplyWorkflow{}), &resultstore.MovieResult{Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "movie", ContentID: "movie"}}
			in.CollisionRepo, in.Results["s.mp4"] = repo, orig
			if pre {
				in.Updater.UpdateFileResult("s.mp4", orig.Clone())
			}
			fCnt, pFail := 0, 0
			NewApplyPhase().Run(t.Context(), in, ApplyPhaseConfig{Destination: t.TempDir(), OnFileFailed: func(string, string) { fCnt++ }, OnPhaseComplete: func(_, f int) { pFail = f }})
			st := in.Updater.(*stubUpdater).getResult("s.mp4")
			assert.True(t, st.ErrorCode == tc.code && st.Error == tc.reason && fCnt == 1 && pFail == 1)
		}
	}
	for _, tc := range []struct {
		cur  string
		base *resultstore.MovieResult
	}{
		{models.FileErrorCodeCreditConflict, nil},
		{models.FileErrorCodeCreditStatusUnavailable, &resultstore.MovieResult{ErrorCode: models.FileErrorCodeCreditConflict}},
		{string(models.ScraperErrorKindBlocked), &resultstore.MovieResult{ErrorCode: string(models.ScraperErrorKindBlocked)}},
		{downloader.PosterRecropRequiredCode, &resultstore.MovieResult{ErrorCode: downloader.PosterRecropRequiredCode}},
	} {
		cur := &resultstore.MovieResult{ErrorCode: tc.cur}
		clearPriorCreditGateError(cur, tc.base)
		assert.Equal(t, tc.cur, cur.ErrorCode)
	}

	for _, wrapped := range []bool{false, true} {
		st, r := resultstore.New(1, []string{af}), g1MR(af, am)
		r.VideoOutcome = "skipped"
		st.UpdateFileResult(af, r)
		before, _ := st.GetMovieResult(af)
		conf := &videocollision.ConflictError{Code: "VIDEO_COLLISION_STALE", Collision: videocollision.Collision{Source: af, Destination: "/lib/a.mp4", Kind: "file", ReviewToken: "tok"}}
		var aErr error = conf
		if wrapped {
			aErr = fmt.Errorf("wrap: %w", conf)
		}
		in := makeApplyInputs(nil)
		in.Updater = st
		out := interpretApplyResult(af, r.Movie, time.Now().Add(-time.Second), time.Minute, in, ApplyPhaseConfig{}, t.Context(), &ApplyFileContext{FilePath: af, Movie: r.Movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: r.Movie.Clone()}, nil, aErr)
		cur, _ := st.GetMovieResult(af)
		assert.True(t, out.Failed && cur.VideoOutcome == "" && cur.ErrorCode == conf.Code)
		assert.Equal(t, conf, cur.VideoCollision)
	}
	for _, code := range []string{"VIDEO_COLLISION_STALE", "VIDEO_COLLISION_UNRESOLVED", "VIDEO_COLLISION_REFRESHED"} {
		st, r := resultstore.New(1, []string{af}), g1MR(af, am)
		r.Status, r.Error, r.ErrorCode, r.VideoCollision = models.JobStatusFailed, "prior", code, &videocollision.ConflictError{Code: code}
		st.UpdateFileResult(af, r)
		before, _ := st.GetMovieResult(af)
		in := makeApplyInputs(nil)
		in.Updater = st
		out := interpretApplyResult(af, r.Movie, time.Now(), time.Minute, in, ApplyPhaseConfig{}, t.Context(), &ApplyFileContext{FilePath: af, Movie: r.Movie, MovieResult: before, Match: before.FileMatchInfo, reviewBaseline: r.Movie.Clone()}, &workflow.ApplyResult{Movie: r.Movie.Clone(), VideoOutcome: "replaced"}, nil)
		cur, _ := st.GetMovieResult(af)
		assert.True(t, out.Success && !out.Failed && cur.VideoOutcome == "replaced" && cur.VideoCollision == nil && cur.ErrorCode == "")
	}
}

type stubRescrapeWorkflow struct {
	noopWorkflow
	scrapeResult *scrape.ScrapeResult
	scrapeErr    error
	mu           sync.Mutex
	scrapeCalled int
}

func (s *stubRescrapeWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	s.mu.Lock()
	s.scrapeCalled++
	s.mu.Unlock()
	return s.scrapeResult, nil, s.scrapeErr
}

type stubResultMap struct {
	resultstore.Store
	results   map[string]*resultstore.MovieResult
	matchInfo map[string]models.FileMatchInfo
	gone      bool
	commitErr error
	mu        sync.Mutex
	committed []string
}

var _ resultstore.Store = (*stubResultMap)(nil)

func newStubResultMap() *stubResultMap {
	return &stubResultMap{Store: resultstore.New(0, nil), results: map[string]*resultstore.MovieResult{}, matchInfo: map[string]models.FileMatchInfo{}}
}

func (s *stubResultMap) IsGone() bool { return s.gone }
func (s *stubResultMap) GetFileMatchInfo(fp string) (models.FileMatchInfo, bool) {
	i, ok := s.matchInfo[fp]
	return i, ok
}
func (s *stubResultMap) GetCurrentMovieID(fp string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[fp]; r != nil {
		if r.Movie != nil && r.Movie.ID != "" {
			return r.Movie.ID
		}
		return r.FileMatchInfo.MovieID
	}
	return ""
}
func (s *stubResultMap) GetRevision(fp string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[fp]; r != nil {
		return r.Revision
	}
	return 0
}
func (s *stubResultMap) CommitResult(fp string, r *resultstore.MovieResult, exp uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commitErr != nil {
		return s.commitErr
	}
	var cur uint64
	if c := s.results[fp]; c != nil {
		cur = c.Revision
	}
	if cur != exp {
		return fmt.Errorf("conflict: expected revision %d, got %d", exp, cur)
	}
	if info, ok := s.matchInfo[fp]; ok {
		r.FileMatchInfo = info
	}
	r.Revision = exp + 1
	s.results[fp] = r
	s.committed = append(s.committed, fp)
	return nil
}
func (s *stubResultMap) CommitResultAndProvenance(fp string, r *resultstore.MovieResult, rev uint64, _ *resultstore.ProvenanceData) error {
	return s.CommitResult(fp, r, rev)
}
func (s *stubResultMap) OtherResultUsesMovieID(ex, mid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for fp, r := range s.results {
		if fp != ex && r != nil && r.FileMatchInfo.MovieID == mid {
			return true
		}
	}
	return false
}
func (s *stubResultMap) getCommitted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.committed...)
}
func (s *stubResultMap) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[fp]; r != nil {
		return r, nil
	}
	return nil, fmt.Errorf("not found: %s", fp)
}
func (s *stubResultMap) CloneFileMatchInfo() map[string]models.FileMatchInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]models.FileMatchInfo, len(s.matchInfo))
	for k, v := range s.matchInfo {
		out[k] = v
	}
	return out
}
func (s *stubResultMap) SnapshotData() resultstore.ResultSnapshot {
	return resultstore.ResultSnapshot{}
}
func (s *stubResultMap) IsAllExcluded() bool { return false }

func makeRescrapeInputs(wf workflow.WorkflowInterface) rescrapePhaseInputs {
	return rescrapePhaseInputs{JobID: "test-rescrape-001", Concurrency: concurrencyConfig{MaxWorkers: 1}, WF: wf, ResultMap: newStubResultMap(), Lifecycle: &stubLifecycle{}}
}

func TestRescrapePhase_BasicsOrphansAndMerge(t *testing.T) {
	msg := "No results from any scraper: fc2: movie PPV-2856053 not found on FC2"
	res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF: &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: msg}}, ResultMap: resultstore.New(1, []string{"f1.mp4"}), JobID: models.NewJobID(),
	}, RescrapeCmd{MovieID: "PPV-2856053", FilePath: "f1.mp4"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusFailed, res.Status)
	assert.Equal(t, msg, res.Error)

	rmGone := newStubResultMap()
	rmGone.gone = true
	inGone := makeRescrapeInputs(nil)
	inGone.ResultMap = rmGone
	outGone, err := NewRescrapePhase().CompleteRescrape(inGone, "/source/IPX-777.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/source/IPX-777.mp4", MovieID: "IPX-778"}, Status: models.JobStatusCompleted}, 0, "IPX-778", "IPX-777", nil)
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusGone, outGone.Status)

	for _, tc := range []struct {
		name, current, callerOld, next, sibling string
		want                                    []string
	}{
		{"dup", "OLD-1", "OLD-1", "NEW-1", "", []string{"OLD-1"}},
		{"stale", "CUR-1", "STALE-1", "NEW-1", "", []string{"CUR-1"}},
		{"missing caller", "OLD-1", "", "NEW-1", "", []string{"OLD-1"}},
		{"missing pred", "", "STALE-1", "NEW-1", "", nil},
		{"unchanged", "SAME-1", "STALE-1", "SAME-1", "", nil},
		{"sibling", "OLD-1", "OLD-1", "NEW-1", "OLD-1", nil},
		{"empty next", "OLD-1", "OLD-1", "", "", []string{"OLD-1"}},
	} {
		const path = "/source/movie.mp4"
		rm := resultstore.New(2, []string{path, "/source/sibling.mp4"})
		require.NoError(t, rm.CommitResult(path, &resultstore.MovieResult{Movie: &models.Movie{ID: tc.current}, Status: models.JobStatusCompleted}, 0))
		if tc.sibling != "" {
			require.NoError(t, rm.CommitResult("/source/sibling.mp4", &resultstore.MovieResult{Movie: &models.Movie{ID: tc.sibling}, Status: models.JobStatusCompleted}, 0))
		}
		in := makeRescrapeInputs(nil)
		in.ResultMap = rm
		got, cerr := NewRescrapePhase().CompleteRescrape(in, path, &resultstore.MovieResult{Movie: &models.Movie{ID: tc.next}, Status: models.JobStatusCompleted}, 1, tc.next, tc.callerOld, nil)
		require.NoError(t, cerr)
		require.Equal(t, tc.want, got.OrphanedMovieIDs, tc.name)
	}

	establishScrapedBaseline(nil, &models.Movie{})
	establishScrapedBaseline(&models.Movie{}, nil)
	outNil, err := withRescrapeStatus(rescrapeLifecycle{}, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return nil, nil, nil })
	require.NoError(t, err)
	require.Nil(t, outNil)

	warn := "Translation (test): provider unavailable"
	mr := &resultstore.MovieResult{Movie: &models.Movie{ID: "MV-1"}, OrchestrationState: models.OrchestrationState{TranslationWarning: &warn, TranslationWarningCode: "degraded"}}
	oc := &RescrapeResult{Status: models.RescrapeStatusSuccess}
	replaceRescrapeResult(oc, "/f/mv1.mp4", mr, nil)
	assert.Equal(t, [3]string{warn, "degraded", "/f/mv1.mp4"}, [3]string{oc.TranslationWarning, oc.TranslationWarningCode, oc.FilePath})

	id := models.Actress{ID: 1, FirstName: "Hidden", Verified: true}
	sc := &models.Movie{ID: "NEW-001", ContentID: "same-content", Credits: []models.MovieCredit{{ID: 1, MovieContentID: "same-content", ActressID: 1, Actress: &id, Suppressed: true}}}
	merged := mergeRescrapeMovie(&models.Movie{ID: "OLD-001", Actresses: []models.Actress{id}}, sc, workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, "file.mp4")
	cr, ok := merged.RenderingCredits()
	require.True(t, ok && len(cr) == 0)

	for _, sel := range []string{"origin", "override"} {
		for _, images := range []bool{false, true} {
			parsed, perr := nfo.ParseNFO(mkMemFS(t, map[string]string{"/legacy.nfo": `<movie><title>Existing</title><id>TEST-001</id><actor><name>Unclassified Face</name></actor></movie>`}), "/legacy.nfo")
			require.NoError(t, perr)
			act := models.Actress{ID: 1, FirstName: "Canonical", Verified: true}
			cred := models.MovieCredit{ID: 1, MovieContentID: "test001", ActressID: 1, Actress: &act, CreditedName: "Reported"}
			if sel == "origin" {
				cred.Origin = "user"
			} else {
				cred.UserOverride, cred.OverrideName = true, "Selected"
			}
			staleCrop := false
			scraped := &models.Movie{
				ID: "TEST-001", ContentID: "test001", Title: "Scraped", Actresses: []models.Actress{act}, Credits: []models.MovieCredit{cred},
				Poster: models.PosterState{ShouldCropPoster: true, OriginalShouldCropPoster: &staleCrop, OriginalPosterURL: "stale", OriginalCroppedPosterURL: "stale", OriginalCoverURL: "stale"},
			}
			if images {
				scraped.Poster.PosterURL, scraped.Poster.CroppedPosterURL, scraped.Poster.CoverURL = " https://i.invalid/p.jpg ", " https://i.invalid/c.jpg ", " https://i.invalid/v.jpg "
			}
			want := scraped.Clone()
			want.Poster.OriginalPosterURL, want.Poster.OriginalCroppedPosterURL, want.Poster.OriginalCoverURL, want.Poster.OriginalShouldCropPoster =
				strings.TrimSpace(scraped.Poster.PosterURL), strings.TrimSpace(scraped.Poster.CroppedPosterURL), strings.TrimSpace(scraped.Poster.CoverURL), nil
			if want.Poster.OriginalPosterURL != "" || want.Poster.OriginalCroppedPosterURL != "" {
				c := scraped.Poster.ShouldCropPoster
				want.Poster.OriginalShouldCropPoster = &c
			}
			before := parsed.Movie.Clone()
			got := mergeRescrapeMovie(parsed.Movie, scraped, workflow.MergeOptions{ScalarStrategy: nfo.PreferScraper, ArrayStrategy: true}, "file.mp4")
			require.Same(t, scraped, got)
			require.Equal(t, want, got)
			require.Equal(t, before, parsed.Movie)
		}
	}
}

func TestRescrapeCancellationWinnerAndMultipart(t *testing.T) {
	t.Run("cancellation after gen and success poster error winner", func(t *testing.T) {
		const file, mid = "QUERY-001.mp4", "QUERY-001"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fs, jobID := afero.NewMemMapFs(), models.NewJobID()
		dir := mkPosterDir(t, fs, "temp", jobID.String(), map[string]string{mid + ".jpg": "committed.jpg", mid + "-full.jpg": "committed-full.jpg"})
		store := resultstore.New(1, []string{file})
		store.UpdateFileResult(file, &resultstore.MovieResult{Movie: &models.Movie{ID: mid, Title: "Committed"}, Status: models.JobStatusCompleted, Persisted: true})
		store.SetProvenance(file, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "committed"}})
		before := store.SnapshotData()
		in := makeRescrapeInputs(&stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: mid, Title: "Uncommitted"}, FieldSources: map[string]string{"title": "new"}}})
		in.JobID, in.Fs, in.TempDir, in.ResultMap = jobID, fs, "temp", store
		in.PosterGen = funcPosterGen{fn: func(_ context.Context, jid string, m *models.Movie) error {
			for _, s := range []string{".jpg", "-full.jpg"} {
				mustWriteFile(t, fs, filepath.Join("temp", "posters", jid, m.ID+s), "uncommitted"+s)
			}
			cancel()
			return nil
		}}
		res, err := NewRescrapePhase().Rescrape(ctx, in, RescrapeCmd{FilePath: file, MovieID: mid})
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, res)
		require.Equal(t, before, store.SnapshotData())
		entries, _ := afero.ReadDir(fs, dir)
		require.Len(t, entries, 2)

		fs2, jid2 := afero.NewMemMapFs(), models.NewJobID()
		dir2 := mkPosterDir(t, fs2, "/tmp", jid2.String(), map[string]string{"LS-1-full.jpg": "OLD-full", "LS-1.jpg": "OLD-crop"})
		st2 := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st2, "/f/a.mp4", "res-a", "LS-1", "")
		parked := parkCanonicalPosterPair(fs2, dir2, "LS-1", 0)
		mustWriteFile(t, fs2, filepath.Join(dir2, "LS-1-full.jpg"), "WINNER-full")
		mustWriteFile(t, fs2, filepath.Join(dir2, "LS-1.jpg"), "WINNER-crop")
		genErr := "download wedged"
		_, err = withRescrapeStatus(rescrapeLifecycleShim(jid2, fs2, st2), func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair = parked, true
			return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "LS-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true, PosterError: &genErr}}, nil
		})
		require.NoError(t, err)
		f, _ := afero.ReadFile(fs2, filepath.Join(dir2, "LS-1-full.jpg"))
		assert.Equal(t, "WINNER-full", string(f))
	})

	t.Run("multipart family updates and sibling revisions", func(t *testing.T) {
		const cd1, cd2, cd3, xyz = "/videos/ABC-001-cd1.mp4", "/videos/ABC-001-cd2.mp4", "/videos/ABC-001-cd3.mp4", "/videos/XYZ-002.mp4"
		for _, cmd := range []RescrapeCmd{
			{MovieID: "ABC-001", SelectedScrapers: []string{"x"}},
			{MovieID: "ABC-001", FilePath: cd2, SelectedScrapers: []string{"x"}},
			{MovieID: "ABC-001", FilePath: cd1, ManualSearchInput: "ABC-001R", SelectedScrapers: []string{"x"}},
		} {
			scraped := &models.Movie{ID: "ABC-001", Title: "NEW TITLE"}
			if cmd.ManualSearchInput != "" {
				scraped.ID = cmd.ManualSearchInput
			}
			fmi := map[string]models.FileMatchInfo{
				cd1: {Path: cd1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
				cd2: {Path: cd2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
				xyz: {Path: xyz, MovieID: "XYZ-002", Name: "XYZ-002.mp4", Extension: ".mp4"},
			}
			results := map[string]*resultstore.MovieResult{}
			for fp, info := range fmi {
				results[fp] = &resultstore.MovieResult{ResultID: "rid-" + info.Name, FileMatchInfo: info, Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: info.MovieID, Title: "OLD"}}
			}
			job := NewJobStore(nil, nil, nil, os.TempDir(), nil, nil).CreateJobBatch([]string{cd1, cd2, xyz})
			job.results.LoadResultsRaw(results, fmi)
			job.results.RebuildIndexes()
			job.SetWorkflow(&funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				return &scrape.ScrapeResult{Movie: scraped.Clone(), Status: scrape.StatusCompleted}, &workflow.OrchestrationMeta{}, nil
			}})
			out, err := job.Controller().Rescrape(context.Background(), cmd)
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, out.Status)
			for _, fp := range []string{cd1, cd2} {
				p, _ := job.results.GetMovieResult(fp)
				assert.Equal(t, "NEW TITLE", p.Movie.Title)
				assert.Equal(t, uint64(4), p.Revision)
				assert.Equal(t, out.Revisions[p.ResultID], p.Revision)
			}
			other, _ := job.results.GetMovieResult(xyz)
			assert.Equal(t, "OLD", other.Movie.Title)
		}

		assert.Nil(t, familySiblingRevisions(nil, cd1, "ABC-001"))
		st := resultstore.New(3, []string{cd1, cd2, cd3})
		fmi := map[string]models.FileMatchInfo{cd1: {Path: cd1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1}, cd2: {Path: cd2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2}, cd3: {Path: cd3, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 3}}
		st.LoadResultsRaw(map[string]*resultstore.MovieResult{
			cd1: {ResultID: "r1", FileMatchInfo: fmi[cd1], Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: "ABC-001"}},
			cd2: {ResultID: "r2", FileMatchInfo: fmi[cd2], Status: models.JobStatusCompleted, Revision: 5, Movie: &models.Movie{ID: "ABC-001"}},
			cd3: {ResultID: "r3", FileMatchInfo: fmi[cd3], Status: models.JobStatusFailed, Revision: 2},
		}, fmi)
		st.RebuildIndexes()
		assert.Equal(t, map[string]uint64{cd2: 5}, familySiblingRevisions(st, cd1, "ABC-001"))
	})
}

type g2StagingGen struct {
	stageErr  error
	stageNil  bool
	commitErr error
	discarded *int
}

func (g *g2StagingGen) GeneratePoster(context.Context, string, *models.Movie) error {
	return errors.New("legacy")
}
func (g *g2StagingGen) StagePoster(_ context.Context, _ string, m *models.Movie) (*poster.StagedPoster, error) {
	if g.stageErr != nil {
		return nil, g.stageErr
	}
	if g.stageNil {
		return nil, nil
	}
	return poster.NewStagedPosterHandleForTest("", m.ID+".stage-x", m.ID, ""), nil
}
func (g *g2StagingGen) CommitStagedPoster(*models.Movie, *poster.StagedPoster) error {
	return g.commitErr
}
func (g *g2StagingGen) DiscardStaged(*poster.StagedPoster) {
	if g.discarded != nil {
		*g.discarded++
	}
}

func TestRescrape_PosterStagingAndStatusMethods(t *testing.T) {
	for _, tc := range []struct {
		name      string
		id        string
		files     map[string]string
		legacyErr error
		stageErr  error
		stageNil  bool
		commitErr error
		wantFence bool
		wantGen   bool
		wantPErr  string
		wantDisc  int
	}{
		{"stage fail", "STG-1", nil, nil, errors.New("stage wedge"), false, nil, false, true, "stage wedge", 0},
		{"staged nil", "STG-2", nil, nil, nil, true, nil, false, false, "", 0},
		{"witness fence", "DSC-1", map[string]string{"DSC-1.jpg": "old", ".promote-DSC-1.json": "{}"}, nil, nil, false, nil, true, false, "", 1},
		{"legacy gen err", "LEG-1", nil, errors.New("legacy wedge"), nil, false, nil, false, true, "legacy wedge", 0},
		{"commit fail", "CF-9", nil, nil, nil, false, errors.New("promote wedge"), false, true, "promote wedge", 1},
	} {
		fs, jobID := afero.NewMemMapFs(), models.NewJobID()
		dir := mkPosterDir(t, fs, "/tmp", jobID.String(), tc.files)
		st := resultstore.New(1, []string{"f1.mp4"})
		seedFamilyResult(st, "f1.mp4", "res-"+tc.id, tc.id, "")
		disc := 0
		var gen poster.PosterGenerator = &g2StagingGen{stageErr: tc.stageErr, stageNil: tc.stageNil, commitErr: tc.commitErr, discarded: &disc}
		if tc.legacyErr != nil {
			gen = funcPosterGen{fn: func(context.Context, string, *models.Movie) error { return tc.legacyErr }}
		}
		res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
			WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: tc.id}, Status: scrape.StatusCompleted}},
			ResultMap: st, JobID: jobID, PosterGen: gen, Fs: fs, TempDir: "/tmp",
		}, RescrapeCmd{MovieID: tc.id, FilePath: "f1.mp4"})
		if tc.wantFence {
			var cfe *EditAdmissionConflictError
			require.ErrorAs(t, err, &cfe)
			assert.Equal(t, tc.wantDisc, disc)
			b, _ := afero.ReadFile(fs, filepath.Join(dir, tc.id+".jpg"))
			assert.Equal(t, "old", string(b))
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
		cur, _ := st.GetMovieResult("f1.mp4")
		assert.Equal(t, tc.wantGen, cur.PosterGenerated)
		if tc.wantPErr != "" {
			assert.Contains(t, *cur.PosterError, tc.wantPErr)
		}
		assert.Equal(t, tc.wantDisc, disc)
	}

	assert.Equal(t, "", models.RescrapeStatus("").String())
	for _, st := range []models.RescrapeStatus{models.RescrapeStatusSuccess, models.RescrapeStatusFailed, models.RescrapeStatusGone, models.RescrapeStatusConflict} {
		d, err := json.Marshal(st)
		require.NoError(t, err)
		var g models.RescrapeStatus
		require.NoError(t, json.Unmarshal(d, &g))
		require.Equal(t, st, g)
		v, err := st.Value()
		require.NoError(t, err)
		require.Equal(t, st.String(), v)
		require.NoError(t, g.Scan(st.String()))
		require.Equal(t, st, g)
	}
	var g models.RescrapeStatus
	require.NoError(t, json.Unmarshal([]byte(`"unknown"`), &g))
	require.Error(t, json.Unmarshal([]byte(`42`), &g))
	require.NoError(t, g.Scan(nil))
	require.NoError(t, g.Scan([]byte("success")))
	require.ErrorContains(t, g.Scan(42), "RescrapeStatus")
}

type g1CreditOfflineReg struct{}

func (g1CreditOfflineReg) GetInstance(string) (models.Scraper, bool) { return nil, false }
func (g1CreditOfflineReg) GetInstancesByPriorityForInput([]string, string) []models.Scraper {
	return nil
}
func (g1CreditOfflineReg) GetAllInstances() []models.Scraper { return nil }
func (g1CreditOfflineReg) Names() []string                   { return []string{"offline"} }
func (g1CreditOfflineReg) CollectDownloadProxyResolvers([]string) []models.DownloadProxyResolver {
	return nil
}

type g1CreditOfflineScraper struct{}

func (g1CreditOfflineScraper) Scrape(_ context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	mv := &models.Movie{ID: cmd.MovieID, ContentID: cmd.MovieID, Title: "Synthetic", CreditPolicy: "block"}
	if cmd.MovieID == "SYNTH-001" {
		mv.Credits = []models.MovieCredit{{CreditedName: "Reported Different", Source: "offline", Scraped: models.Actress{DMMID: 910000, FirstName: "Different", LastName: "Reported"}}}
	}
	return &scrape.ScrapeResult{Movie: mv, Status: scrape.StatusCompleted}, nil
}

func TestCreditGateOnlyAttemptsRemainRetryable(t *testing.T) {
	for _, mixed := range []bool{false, true} {
		root := t.TempDir()
		t.Setenv("JAVINIZER_HOME", filepath.Join(root, "appdata"))
		fs := afero.NewOsFs()
		db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "db.sqlite"), LogLevel: "silent"})
		require.NoError(t, err)
		require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
		repos := db.Repositories()
		require.NoError(t, repos.ActressRepo.Create(t.Context(), &models.Actress{DMMID: 910000, FirstName: "Canonical", LastName: "Person", Verified: true, Origin: database.ActressOriginUser}))
		fc, _ := workflow.NewFactoryConfigFromRepos(config.DefaultConfig(nil, nil), g1CreditOfflineReg{}, repos)
		fc.Fs, fc.TemplateEngine, fc.Scraper = fs, template.NewEngine(), g1CreditOfflineScraper{}
		fc.Organizer = organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, fc.TemplateEngine, nil)
		fc.NFOGenerator = nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo", TemplateEngine: fc.TemplateEngine})
		factory, err := workflow.NewWorkflowFactory(fc)
		require.NoError(t, err)
		wf, err := factory.NewWorkflow("credit-gate-retry")
		require.NoError(t, err)
		store := NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, filepath.Join(root, "temp"), template.NewEngine(), fs, WithCollisionRepo(repos.CreditCollisionRepo))
		files := []string{filepath.Join(root, "SYNTH-001.mkv")}
		if mixed {
			files = append(files, filepath.Join(root, "SYNTH-002.mkv"))
		}
		matches, ids := map[string]models.FileMatchInfo{}, map[string]string{}
		for i, p := range files {
			id := []string{"SYNTH-001", "SYNTH-002"}[i]
			ids[p] = id
			matches[p] = models.FileMatchInfo{Path: p, Name: filepath.Base(p), Extension: ".mkv", MovieID: id}
			require.NoError(t, afero.WriteFile(fs, p, []byte("synthetic"), 0o600))
		}
		deps := NewBatchJobDeps(wf, nil, nil, BatchJobConfig{MaxWorkers: 1, WorkerTimeout: 10 * time.Second, NFOEnabled: true, PosterDisabled: true})
		deps.CollisionRepo, deps.PublicationFence = repos.CreditCollisionRepo, database.NewMovieRepository(db)
		job := store.CreateJob(files, &JobConfig{ID: "credit-gate-retry", Destination: root, BatchJobDeps: deps})
		if err := job.StartScrape(t.Context(), files, ScrapePhaseConfig{MovieIDOverride: ids, FileMatchInfo: matches}); err != nil {
			t.Fatal(err)
		}
		require.NoError(t, job.Wait())
		apply := ApplyPhaseConfig{Destination: root, GenerateNFO: true}
		require.NoError(t, job.StartApply(t.Context(), apply))
		require.NoError(t, job.Wait())
		apply.RetryFilePaths = []string{files[0]}
		require.NoError(t, job.StartApply(t.Context(), apply))
		require.NoError(t, job.Wait())
		row := job.GetStatus().Results[files[0]]
		require.True(t, job.GetJobStatus() == models.JobStatusCompleted && row.Status == models.JobStatusFailed && row.ErrorCode == models.FileErrorCodeCreditConflict)
		svc := database.NewCollisionService(db)
		open, _ := svc.Collisions.ListOpenByMovie(t.Context(), "SYNTH-001")
		require.Len(t, open, 1)
		_, err = svc.Resolve(t.Context(), open[0].ID, models.CollisionResolutionKeepIdentity, 0)
		require.NoError(t, err)
		require.NoError(t, job.StartApply(t.Context(), apply))
		require.NoError(t, job.Wait())
		require.True(t, job.GetJobStatus() == models.JobStatusOrganized && job.GetStatus().Results[files[0]].Status == models.JobStatusCompleted)
		_ = db.Close()
	}
}

type g1BlockedCleanupUpdater struct {
	resultstore.Store
	entered, release chan struct{}
}

func (u *g1BlockedCleanupUpdater) AtomicUpdateFileResultWithProvenanceAfter(path string, tx func(func() error) error, update func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return u.Store.AtomicUpdateFileResultWithProvenanceAfter(path, func(prepare func() error) error {
		return tx(func() error { close(u.entered); <-u.release; return prepare() })
	}, update)
}

type g1CleanupFenceRepo struct {
	database.MovieRepositoryInterface
	fence func(context.Context, string, int64, func(*models.Movie) error) error
}

func (r *g1CleanupFenceRepo) WithApplyPublicationFence(ctx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
	return r.fence(ctx, id, gen, pub)
}

func g1FailureWritebackFixture(t *testing.T) (applyPhaseInputs, resultstore.Store, *database.DB, string) {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "wb.db") + "?_busy_timeout=25", LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	mv := &models.Movie{ContentID: "cleanup-movie", ID: "CLEANUP-001", Title: "Original", RenderGeneration: 3}
	require.NoError(t, db.Create(mv).Error)
	fp := filepath.Join(t.TempDir(), "CLEANUP-001.mp4")
	st := resultstore.New(1, []string{fp})
	st.UpdateFileResult(fp, &resultstore.MovieResult{ResultID: "r", Status: models.JobStatusCompleted, Movie: mv, PersistedMovie: true, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: mv.ID}})
	st.SetProvenance(fp, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "original"}})
	in := makeApplyInputs(&stubApplyWorkflow{})
	in.Updater, in.MovieRepo, in.Results = st, database.NewMovieRepository(db), st.CloneResults()
	in.Provenance = map[string]*resultstore.ProvenanceData{fp: st.GetProvenance(fp)}
	return in, st, db, fp
}

func g1InterpretCleanupFailure(ctx context.Context, in applyPhaseInputs, fp string) applyFileOutcome {
	s := in.Results[fp]
	return interpretApplyResult(fp, s.Movie, time.Now(), 20*time.Millisecond, in, ApplyPhaseConfig{}, ctx, &ApplyFileContext{FilePath: fp, Movie: s.Movie, MovieResult: s, Match: s.FileMatchInfo, reviewBaseline: s.Movie.Clone(), PersistedMovie: true, PublicationGeneration: s.Movie.RenderGeneration}, nil, ctx.Err())
}

func TestApplyFailureWritebackAndLockOrder(t *testing.T) {
	orig := applyFailureWritebackTimeout
	applyFailureWritebackTimeout = 200 * time.Millisecond
	t.Cleanup(func() { applyFailureWritebackTimeout = orig })

	for _, mode := range []string{"before-store-lock", "after-prepare", "real-store-mutex"} {
		in, st, db, path := g1FailureWritebackFixture(t)
		pool, _ := db.DB.DB()
		pool.SetMaxOpenConns(1)
		before, bCnt := st.SnapshotForStatus()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ent, rel := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(rel) }) }
		defer unblock()
		fenceCtx, holdDone := make(chan context.Context, 1), make(chan error, 1)
		repo := database.NewMovieRepository(db)
		in.MovieRepo = &g1CleanupFenceRepo{MovieRepositoryInterface: repo, fence: func(wCtx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
			return repo.WithApplyPublicationFence(wCtx, id, gen, func(mv *models.Movie) error {
				if mode == "real-store-mutex" {
					go func() {
						holdDone <- st.AtomicUpdateFileResultWithProvenance(path, func(c *resultstore.MovieResult, p *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
							close(ent)
							<-rel
							return c, p, nil
						})
					}()
					<-ent
					fenceCtx <- wCtx
					return pub(mv)
				}
				fenceCtx <- wCtx
				err := pub(mv)
				if mode == "after-prepare" {
					close(ent)
					<-rel
				}
				return err
			})
		}}
		if mode == "before-store-lock" {
			in.Updater = &g1BlockedCleanupUpdater{Store: st, entered: ent, release: rel}
		}
		done := make(chan applyFileOutcome, 1)
		go func() { done <- g1InterpretCleanupFailure(ctx, in, path) }()
		g1WaitCh(t, ent)
		cCtx := <-fenceCtx
		<-cCtx.Done()
		require.ErrorIs(t, cCtx.Err(), context.DeadlineExceeded)
		conn, err := pool.Conn(t.Context())
		require.NoError(t, err)
		require.NoError(t, conn.Close())
		wCtx, wCan := context.WithTimeout(t.Context(), time.Second)
		origMv := before.Results[path].Movie
		require.NoError(t, db.WithContext(wCtx).Model(&models.Movie{}).Where("content_id = ?", origMv.ContentID).UpdateColumn("render_generation", origMv.RenderGeneration+1).Error)
		wCan()
		unblock()
		if mode == "real-store-mutex" {
			require.NoError(t, <-holdDone)
		}
		assert.True(t, (<-done).Cancelled)
		after, aCnt := st.SnapshotForStatus()
		assert.Equal(t, before, after)
		assert.Equal(t, bCnt, aCnt)
	}

	in, st, db, path := g1FailureWritebackFixture(t)
	pool, _ := db.DB.DB()
	pool.SetMaxOpenConns(1)
	held, err := pool.Conn(context.Background())
	require.NoError(t, err)
	ent := make(chan struct{})
	repo := database.NewMovieRepository(db)
	in.MovieRepo = &g1CleanupFenceRepo{MovieRepositoryInterface: repo, fence: func(ctx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
		close(ent)
		return repo.WithApplyPublicationFence(ctx, id, gen, pub)
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	done := make(chan applyFileOutcome, 1)
	go func() { done <- g1InterpretCleanupFailure(ctx, in, path) }()
	<-ent
	readDone := make(chan struct{})
	go func() { _ = st.SnapshotData(); close(readDone) }()
	g1WaitCh(t, readDone)
	require.NoError(t, held.Close())
	assert.True(t, (<-done).Cancelled)

	inS, stS, _, fpS := g1FailureWritebackFixture(t)
	beforeS, _ := stS.GetMovieResult(fpS)
	outM := beforeS.Movie.Clone()
	outM.Title = "Must not publish"
	interpretApplyResult(fpS, beforeS.Movie, time.Now(), time.Second, inS, ApplyPhaseConfig{}, ctx, &ApplyFileContext{FilePath: fpS, Match: beforeS.FileMatchInfo, MovieResult: beforeS, PersistedMovie: true, PublicationGeneration: beforeS.Movie.RenderGeneration}, &workflow.ApplyResult{Movie: outM}, nil)
	finS, _ := stS.GetMovieResult(fpS)
	assert.Equal(t, beforeS, finS)

	now := time.Now()
	mkG := func() *resultstore.MovieResult {
		return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/s/S.mkv", MovieID: "S"}, Movie: &models.Movie{ID: "S", ContentID: "s"}, Status: models.JobStatusFailed, ErrorCode: "blocked", Error: "apply blocked by an open credit collision", EndedAt: &now}
	}
	for _, s := range []models.JobStatus{models.JobStatusCompleted, models.JobStatusCancelled, models.JobStatusRunning} {
		b := mkG()
		c := b.Clone()
		c.Status = s
		clearPriorCreditGateError(c, b)
		require.Equal(t, "blocked", c.ErrorCode)
	}
	b := mkG()
	c := b.Clone()
	clearPriorCreditGateError(c, b)
	require.True(t, c.ErrorCode == "" && b.ErrorCode == "blocked")
}

func TestStagedApplyFailureFenceFallbacksAndStaleOutcome(t *testing.T) {
	for _, mode := range []string{"nil-movie", "blank-content-id", "unpersisted-missing", "persisted-missing", "stale-after-prepare"} {
		in, st, db, path := g1FailureWritebackFixture(t)
		mv := in.Results[path].Movie.Clone()
		var afc *ApplyFileContext
		switch mode {
		case "nil-movie":
			mv = nil
		case "blank-content-id":
			mv.ContentID = " "
		case "unpersisted-missing", "persisted-missing":
			require.NoError(t, db.Where("content_id = ?", mv.ContentID).Delete(&models.Movie{}).Error)
			if mode == "persisted-missing" {
				afc = &ApplyFileContext{PersistedMovie: true, PublicationGeneration: mv.RenderGeneration}
			}
		case "stale-after-prepare":
			repo := database.NewMovieRepository(db)
			in.MovieRepo = &g1CleanupFenceRepo{MovieRepositoryInterface: repo, fence: func(ctx context.Context, id string, gen int64, pub func(*models.Movie) error) error {
				return repo.WithApplyPublicationFence(ctx, id, gen, func(live *models.Movie) error {
					if err := pub(live); err != nil {
						return err
					}
					return database.ErrApplyPublicationStale
				})
			}}
		}
		before, bCnt := st.SnapshotForStatus()
		err := updateApplyFailureWithPublicationFence(context.Background(), in, mv, afc, path, func(c *resultstore.MovieResult, p *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error) {
			c.Status = models.JobStatusFailed
			return c, p, nil
		})
		after, aCnt := st.SnapshotForStatus()
		assert.Equal(t, mode == "persisted-missing", errors.Is(err, errApplyPublicationFence))
		if mode == "persisted-missing" || mode == "stale-after-prepare" {
			assert.Equal(t, before, after)
			assert.Equal(t, bCnt, aCnt)
		} else {
			assert.True(t, err == nil && after.Results[path].Status == models.JobStatusFailed && after.Results[path].Revision == before.Results[path].Revision+1 && aCnt.Failed == 1)
		}
	}
}

func workerEvidence(digest string) *scrapeevidence.Report {
	return &scrapeevidence.Report{
		Outcome: scrapeevidence.Available, SnapshotDigest: digest, AdmittedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		Observations: []scrapeevidence.Observation{
			{Source: "r18dev:derived_actress", SourceID: "7", Outcome: scrapeevidence.Available, JapaneseName: "Source evidence", Aliases: []string{"Whole alias"}},
			{Source: "r18dev:derived_actress", SourceID: "007", Outcome: scrapeevidence.Unmatched},
		},
	}
}

type g1EvidenceSpy struct {
	resultstore.Store
	atomicCalls, updateCalls, provCalls int
	fail                                bool
}

func (s *g1EvidenceSpy) UpdateFileResult(p string, r *resultstore.MovieResult) {
	s.updateCalls++
	s.Store.UpdateFileResult(p, r)
}
func (s *g1EvidenceSpy) SetProvenance(p string, pr *resultstore.ProvenanceData) {
	s.provCalls++
	s.Store.SetProvenance(p, pr)
}
func (s *g1EvidenceSpy) AtomicUpdateFileResultWithProvenance(p string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	s.atomicCalls++
	if s.fail {
		return errors.New("atomic unavailable")
	}
	return s.Store.AtomicUpdateFileResultWithProvenance(p, fn)
}

type g1EvidencePersistRepo struct {
	failingPersistRepo
	write func(context.Context, *models.Movie) (*models.Movie, error)
}

func (r g1EvidencePersistRepo) UpsertWithTranslations(ctx context.Context, m *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	return r.write(ctx, m)
}

type g1EvidenceCancelPub struct {
	resultstore.Store
	cancel          context.CancelFunc
	accepted        *atomic.Bool
	calls           atomic.Int32
	afterAcceptance atomic.Bool
}

func (u *g1EvidenceCancelPub) AtomicUpdateFileResultWithProvenance(p string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	if u.calls.Add(1) == 1 {
		u.afterAcceptance.Store(u.accepted.Load())
		u.cancel()
	}
	return u.Store.AtomicUpdateFileResultWithProvenance(p, fn)
}

func TestEvidencePublicationAndRescrape(t *testing.T) {
	for _, mode := range []string{"on", "off", "atomic failure"} {
		st := resultstore.New(1, []string{"file"})
		st.UpdateFileResult("file", &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusRunning})
		before, _ := st.GetMovieResult("file")
		spy := &g1EvidenceSpy{Store: st, fail: mode == "atomic failure"}
		cand := &resultstore.MovieResult{ResultID: "cand", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ID", Title: "canonical"}}
		prov := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}}
		if mode != "off" {
			prov.OfflineEvidence = workerEvidence("A")
		}
		publishInitialScrapeResult(spy, "file", cand, prov)
		got, _ := st.GetMovieResult("file")
		require.True(t, got.ResultID == "stable" && got.Revision == before.Revision+1)
		if mode == "on" {
			cand.Movie.Title, prov.OfflineEvidence.SnapshotDigest = "m", "m"
			got, _ = st.GetMovieResult("file")
			require.True(t, spy.atomicCalls == 1 && spy.updateCalls+spy.provCalls == 0 && got.Movie.Title == "canonical" && st.GetProvenance("file").OfflineEvidence.SnapshotDigest == "A")
		} else {
			require.True(t, st.GetProvenance("file").OfflineEvidence == nil && spy.updateCalls == 1 && spy.provCalls == 1)
		}
	}

	for _, mode := range []string{"error", "cancel", "panic", "success off", "success on"} {
		st := resultstore.New(1, []string{"file.mp4"})
		st.UpdateFileResult("file.mp4", &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "file.mp4", MovieID: "ID"}, Movie: &models.Movie{ID: "ID", Title: "old"}})
		st.SetProvenance("file.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "old"}, OfflineEvidence: workerEvidence("A")})
		before := st.SnapshotData()
		ctx, cancel := context.WithCancel(context.Background())
		sr := &scrape.ScrapeResult{Movie: &models.Movie{ID: "ID", Title: "new"}}
		if mode == "success on" {
			sr.OfflineEvidence = workerEvidence("B")
		}
		wf := &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			switch mode {
			case "panic":
				panic("fixture panic")
			case "cancel":
				cancel()
			case "error":
				return sr, nil, errors.New("fixture error")
			}
			return sr, nil, nil
		}}
		out, err := NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{WF: wf, ResultMap: st, Family: newMovieFamily(st, newKeyedMutexRegistry(), nil, "", ""), JobID: models.NewJobID()}, RescrapeCmd{MovieID: "ID", FilePath: "file.mp4"})
		cancel()
		if mode == "success on" || mode == "success off" {
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, out.Status)
			if mode == "success off" {
				require.True(t, st.GetProvenance("file.mp4").OfflineEvidence == nil && st.GetProvenance("file.mp4").FieldSources["title"] == "old")
			} else {
				out.OfflineEvidence.SnapshotDigest = "mut"
				require.Equal(t, "B", st.GetProvenance("file.mp4").OfflineEvidence.SnapshotDigest)
			}
		} else {
			require.Error(t, err)
			require.Equal(t, before.Provenance, st.SnapshotData().Provenance)
		}
	}
}

func TestEvidenceDeferredPersistenceAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	res := makeScrapeResult("TEST-001")
	res.OfflineEvidence = workerEvidence("A")
	in := makeInputs(&stubWorkflow{scrapeResult: res})
	st := resultstore.New(1, []string{"file.mp4"})
	in.Updater = st
	in.PosterGen = funcPosterGen{fn: func(ctx context.Context, _ string, _ *models.Movie) error { cancel(); return ctx.Err() }}
	NewScrapePhase().Run(ctx, in, []string{"file.mp4"}, ScrapePhaseConfig{})
	got, _ := st.GetMovieResult("file.mp4")
	require.True(t, got.Status == models.JobStatusCancelled && st.GetProvenance("file.mp4") == nil)

	for _, mode := range []string{"success", "panic", "cancel error", "cancel success", "atomic unavailable"} {
		c2, can2 := context.WithCancel(context.Background())
		r2 := makeScrapeResult("TEST-001")
		r2.OfflineEvidence = workerEvidence("A")
		in2 := makeInputs(&stubWorkflow{scrapeResult: r2})
		st2 := resultstore.New(1, []string{"file.mp4"})
		in2.Updater = st2
		if mode == "atomic unavailable" {
			in2.Updater = &g1EvidenceSpy{Store: st2, fail: true}
		}
		writes, initID := 0, ""
		in2.MovieRepo = g1EvidencePersistRepo{write: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
			writes++
			initID = st2.SnapshotData().Results["file.mp4"].ResultID
			switch mode {
			case "panic":
				panic("DB panic")
			case "cancel error":
				can2()
				return nil, context.Canceled
			case "cancel success":
				can2()
			}
			return m, nil
		}}
		NewScrapePhase().Run(c2, in2, []string{"file.mp4"}, ScrapePhaseConfig{})
		can2()
		g2, _ := st2.GetMovieResult("file.mp4")
		require.True(t, writes == 1 && g2.ResultID == initID)
		if mode == "success" {
			require.True(t, g2.Persisted && st2.GetProvenance("file.mp4").OfflineEvidence.SnapshotDigest == "A")
		} else if p := st2.GetProvenance("file.mp4"); p != nil {
			require.Nil(t, p.OfflineEvidence)
		}
	}

	c3, can3 := context.WithCancel(t.Context())
	defer can3()
	files := []string{"first.mp4", "second.mp4", "queued.mp4"}
	r3 := makeScrapeResult("TEST-001")
	r3.OfflineEvidence = workerEvidence("queued")
	in3 := makeInputs(&stubWorkflow{scrapeResult: r3})
	st3 := resultstore.New(len(files), files)
	in3.Updater = st3
	ent, resume := make(chan struct{}, 2), make(chan struct{})
	var writes atomic.Int32
	in3.MovieRepo = g1EvidencePersistRepo{write: func(ctx context.Context, _ *models.Movie) (*models.Movie, error) {
		writes.Add(1)
		ent <- struct{}{}
		<-resume
		return nil, ctx.Err()
	}}
	done := make(chan struct{})
	go func() { NewScrapePhase().Run(c3, in3, files, ScrapePhaseConfig{Force: true}); close(done) }()
	<-ent
	<-ent
	can3()
	close(resume)
	<-done
	require.Equal(t, int32(2), writes.Load())
	for _, f := range files {
		g, _ := st3.GetMovieResult(f)
		require.True(t, g.Status == models.JobStatusCancelled && g.Movie == nil)
	}

	c4, can4 := context.WithCancel(t.Context())
	defer can4()
	r4 := makeScrapeResult("TEST-001")
	r4.OfflineEvidence = workerEvidence("accepted")
	in4 := makeInputs(&stubWorkflow{scrapeResult: r4})
	st4 := resultstore.New(1, []string{"file.mp4"})
	var acc atomic.Bool
	upd := &g1EvidenceCancelPub{Store: st4, cancel: can4, accepted: &acc}
	in4.Updater = upd
	in4.MovieRepo = g1EvidencePersistRepo{write: func(_ context.Context, mv *models.Movie) (*models.Movie, error) {
		acc.Store(true)
		return mv.Clone(), nil
	}}
	NewScrapePhase().Run(c4, in4, []string{"file.mp4"}, ScrapePhaseConfig{Force: true})
	g4, _ := st4.GetMovieResult("file.mp4")
	require.True(t, upd.calls.Load() == 2 && upd.afterAcceptance.Load() && g4.Status == models.JobStatusCancelled && g4.Movie == nil)

	st5 := resultstore.New(1, []string{"m.mp4"})
	st5.UpdateFileResult("m.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, Persisted: true, Movie: &models.Movie{ID: "TEST-001", Title: "Committed"}})
	st5.SetProvenance("m.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}, OfflineEvidence: workerEvidence("cg")})
	b5, _ := st5.GetMovieResult("m.mp4")
	p5 := st5.GetProvenance("m.mp4")
	markUnpersistedEvidenceCancelled(st5, "m.mp4", context.Canceled)
	a5, _ := st5.GetMovieResult("m.mp4")
	require.Equal(t, b5, a5)
	require.Equal(t, p5, st5.GetProvenance("m.mp4"))
}

func TestForcedRefreshCandidatePublishedOnlyAfterPersistence(t *testing.T) {
	for _, missing := range []bool{false, true} {
		for _, mode := range []string{"cancel_before_persist", "cancel_during_persist", "query_error", "persist_panic", "success", "ordinary_failure", "no_repository"} {
			ctx, cancel := context.WithCancel(context.Background())
			db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "job.db"), LogLevel: "silent"})
			require.NoError(t, err)
			require.NoError(t, db.RunMigrationsOnStartup(ctx))
			repo := database.NewMovieRepository(db)
			old, _ := repo.Upsert(ctx, &models.Movie{ContentID: "old001", ID: "TEST-001", Title: "Saved"})
			cand := makeScrapeResult("TEST-001")
			cand.Movie.ContentID, cand.Movie.Title, cand.Movie.RequireExactContentID = old.ContentID, "New", mode != "ordinary_failure" && !missing
			if missing {
				cand.Movie.ContentID = ""
			}
			in := makeInputs(&stubWorkflow{scrapeResult: cand})
			if mode != "no_repository" {
				in.MovieRepo = repo
			}
			cfg := ScrapePhaseConfig{Force: mode != "ordinary_failure", OnFileScraped: func(string, string, string) {
				cur := in.Updater.(*stubUpdater).getResult("fixture.mp4")
				if mode != "ordinary_failure" && mode != "no_repository" {
					enc, _ := jobpersist.Encode(jobpersist.Snapshot{ID: "r", Results: map[string]*resultstore.MovieResult{"fixture.mp4": cur}})
					dec, errs := jobpersist.Decode(enc)
					assert.True(t, cur.Movie == nil && len(errs) == 0 && dec.Results["fixture.mp4"].Movie == nil)
				}
				if mode == "cancel_before_persist" {
					cancel()
				}
			}}
			if mode == "query_error" || mode == "persist_panic" || mode == "cancel_during_persist" || mode == "ordinary_failure" {
				require.NoError(t, db.Callback().Query().Before("gorm:query").Register("fail_persist", func(tx *gorm.DB) {
					switch mode {
					case "persist_panic":
						panic("synthetic panic")
					case "cancel_during_persist":
						cancel()
						tx.AddError(context.Canceled)
					default:
						tx.AddError(errors.New("synthetic query failure"))
					}
				}))
			}
			NewScrapePhase().Run(ctx, in, []string{"fixture.mp4"}, cfg)
			_ = db.Callback().Query().Remove("fail_persist")
			res := in.Updater.(*stubUpdater).getResult("fixture.mp4")
			switch mode {
			case "success":
				assert.True(t, res.Movie != nil && res.Persisted && !res.Movie.RequireExactContentID && res.Movie.Title == "New")
			case "ordinary_failure", "no_repository":
				assert.NotNil(t, res.Movie)
			default:
				assert.True(t, res.Movie == nil && !res.Persisted)
			}
			if mode != "success" {
				after, _ := repo.FindByID(context.Background(), old.ID)
				assert.Equal(t, old, after)
			}
			cancel()
			_ = db.Close()
		}
	}
}
