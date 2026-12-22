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
