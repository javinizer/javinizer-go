package core

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func awaitLifecycle[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("lifecycle operation did not finish")
		var zero T
		return zero
	}
}

func awaitReloadWriter(t *testing.T, rt *APIRuntime) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for rt.reloadMu.TryRLock() {
		rt.reloadMu.RUnlock()
		if time.Now().After(deadline) {
			t.Fatal("reload writer did not queue")
		}
		runtime.Gosched()
	}
}

func joinLifecycleWorkers(t *testing.T, release func(), wg *sync.WaitGroup) {
	t.Helper()
	release()
	joined := make(chan struct{})
	go func() { wg.Wait(); close(joined) }()
	awaitLifecycle(t, joined)
}

func newLifecycleRuntime(t *testing.T) *APIRuntime {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "lifecycle.db"), LogLevel: "silent"})
	require.NoError(t, err)
	deps := &APIDeps{CoreDeps: &commandutil.CoreDeps{DB: db}, Repos: db.Repositories(), JobStore: worker.NewInMemoryJobStore()}
	rt := NewAPIRuntime(deps)
	t.Cleanup(func() { require.NoError(t, deps.CoreDeps.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.MaxFilesPerScan, cfg.Performance.MaxWorkers = 100, 1
	rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	return rt
}

type lifecycleJobStore struct {
	worker.JobStoreInterface
	mu      sync.Mutex
	workers []int
}

func (s *lifecycleJobStore) SetReconstructionDeps(m matcher.MatcherInterface, p poster.PosterGenerator, c worker.BatchJobConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.JobStoreInterface.SetReconstructionDeps(m, p, c)
	s.workers = append(s.workers, c.MaxWorkers)
}

func TestLazyValue_LifecycleAndConcurrency(t *testing.T) {
	for _, publishCurrent := range []bool{false, true} {
		started, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		defer once.Do(func() { close(release) })
		var calls atomic.Int32
		lv := newLazyValue(func() any {
			n := calls.Add(1)
			if n == 1 {
				close(started)
				<-release
			}
			return n
		}, func(v any) bool { return v == nil })
		done := make(chan any, 1)
		go func() { done <- lv.Get() }()
		awaitLifecycle(t, started)
		lv.Invalidate()
		if publishCurrent {
			require.Equal(t, int32(2), lv.Get())
		}
		once.Do(func() { close(release) })
		require.Equal(t, int32(2), awaitLifecycle(t, done))
		require.Equal(t, int32(2), calls.Load())
	}

	lv := newLazyValue(func() any { runtime.Gosched(); return new(int) }, func(v any) bool { return v == nil })
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 200 {
				if lv.Get() == nil {
					t.Error("unexpected nil")
				}
				runtime.Gosched()
			}
		})
	}
	wg.Go(func() {
		for range 200 {
			lv.Invalidate()
			runtime.Gosched()
		}
	})
	wg.Wait()

	type val struct{ id int }
	vals := [2]*val{{id: 1}, {id: 2}}
	started, res := make(chan int, 2), make(chan any, 2)
	rel := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var relOnce [2]sync.Once
	var builds atomic.Int32
	raceLV := newLazyValue(func() any {
		idx := int(builds.Add(1)) - 1
		if idx >= 2 {
			return &val{id: idx + 1}
		}
		started <- idx
		<-rel[idx]
		return vals[idx]
	}, func(v any) bool { return v == nil })
	for i := range vals {
		go func() { res <- raceLV.Get() }()
		require.Equal(t, i, <-started)
	}
	for i := range vals {
		relOnce[i].Do(func() { close(rel[i]) })
		require.Same(t, vals[0], <-res)
	}
	require.Same(t, vals[0], raceLV.Get())
}

func TestWorkflowAndBatchFactory_SerializeReload(t *testing.T) {
	rt := newLifecycleRuntime(t)
	before := rt.Snapshot()
	orig := rt.workflowFactory.build
	built, release := make(chan any, 1), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var workers sync.WaitGroup
	defer joinLifecycleWorkers(t, unblock, &workers)
	rt.workflowFactory.build = func() any {
		f := orig()
		select {
		case built <- f:
		default:
		}
		<-release
		return f
	}
	done := make(chan workflow.WorkflowInterface, 1)
	workers.Add(1)
	go func() { defer workers.Done(); done <- rt.GetWorkflow() }()
	require.Equal(t, 100, awaitLifecycle(t, built).(*workflow.WorkflowFactory).MaxFilesPerScan())
	cfgB := before.Config().Clone()
	cfgB.API.Security.MaxFilesPerScan = 200
	reloaded := make(chan struct{})
	workers.Add(1)
	go func() {
		defer workers.Done()
		rt.ReplaceReloadable(cfgB, scraperutil.NewScraperRegistry())
		close(reloaded)
	}()
	awaitReloadWriter(t, rt)
	unblock()
	require.NotNil(t, awaitLifecycle(t, done))
	awaitLifecycle(t, reloaded)
	cur, err := rt.Snapshot().WorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, 200, cur.MaxFilesPerScan())
	old, err := before.WorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, 100, old.MaxFilesPerScan())
	require.Same(t, cur.PosterGen(), rt.GetPosterGen())

	for _, snapMode := range []bool{false, true} {
		rtB := newLifecycleRuntime(t)
		st := &lifecycleJobStore{JobStoreInterface: rtB.deps.JobStore}
		rtB.deps.JobStore = st
		bef := rtB.Snapshot()
		origB := rtB.batchJobFactory.build
		sCh, rCh := make(chan struct{}), make(chan struct{})
		var o2 sync.Once
		ub2 := func() { o2.Do(func() { close(rCh) }) }
		var w2 sync.WaitGroup
		defer joinLifecycleWorkers(t, ub2, &w2)
		var calls atomic.Int32
		rtB.batchJobFactory.build = func() any {
			if calls.Add(1) == 1 {
				close(sCh)
				<-rCh
			}
			return origB()
		}
		dCh := make(chan worker.BatchJobFactoryInterface, 1)
		w2.Add(1)
		go func() {
			defer w2.Done()
			if snapMode {
				dCh <- bef.BatchJobFactory()
			} else {
				dCh <- rtB.Snapshot().BatchJobFactory()
			}
		}()
		awaitLifecycle(t, sCh)
		cb := bef.Config().Clone()
		cb.Performance.MaxWorkers = 7
		relDone := make(chan struct{})
		w2.Add(1)
		go func() { defer w2.Done(); rtB.ReplaceReloadable(cb, scraperutil.NewScraperRegistry()); close(relDone) }()
		awaitReloadWriter(t, rtB)
		ub2()
		require.NotNil(t, awaitLifecycle(t, dCh))
		awaitLifecycle(t, relDone)
		require.NotNil(t, rtB.Snapshot().BatchJobFactory())
		require.NotNil(t, bef.BatchJobFactory())
		st.mu.Lock()
		require.Equal(t, []int{1, 7}, st.workers)
		st.mu.Unlock()
	}

	rtNil := NewAPIRuntime(&APIDeps{})
	rtNil.SetInitialConfigs(nil, nil)
	assert.Nil(t, rtNil.DiskConfigSnapshot())

	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{Name: "r18dev", Defaults: models.ScraperSettings{Enabled: true}})
	rtP := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg}})
	diskCfg := config.DefaultConfig(nil, nil)
	diskCfg.Logging.Level = "info"
	ov := &models.ScraperSettings{RateLimit: 500}
	ov.SetEnabledPresence(false)
	diskCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{"r18dev": ov}
	runCfg := diskCfg.Clone()
	runCfg.Logging.Level = "debug"
	rtP.PublishPersistedConfig(runCfg, diskCfg)
	assert.Equal(t, "debug", rtP.Deps().CoreDeps.GetConfig().Logging.Level)
	assert.Equal(t, "info", rtP.DiskConfigSnapshot().Logging.Level)
	assert.True(t, rtP.Deps().CoreDeps.GetConfig().Scrapers.ResolvedSettings("r18dev").Enabled)
	sc, err := rtP.SparseSaveContext()
	require.NoError(t, err)
	assert.True(t, sc.KnownScraperNames["r18dev"])
	reg.Register(scraperutil.ScraperRegistration{Name: "proxy"})
	_, err = rtP.SparseSaveContext()
	require.Error(t, err)
}

func TestPagination_ParseAndBounds(t *testing.T) {
	for _, tc := range []struct {
		q                        string
		defL, maxL, wantL, wantO int
	}{
		{"", 50, 500, 50, 0},
		{"?limit=100&offset=25", 50, 500, 100, 25},
		{"?limit=1000", 50, 500, 500, 0},
		{"?limit=-10", 50, 500, 50, 0},
		{"?limit=0", 50, 500, 50, 0},
		{"?offset=-5", 50, 500, 50, 0},
		{"?limit=abc&offset=xyz", 50, 500, 50, 0},
		{"?limit=300", 50, 200, 200, 0},
		{"?limit=500", 50, 500, 500, 0},
		{"?offset=0", 50, 500, 50, 0},
	} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodGet, "/test"+tc.q, nil)
		l, o := ParsePagination(c, tc.defL, tc.maxL)
		assert.Equal(t, tc.wantL, l, tc.q)
		assert.Equal(t, tc.wantO, o, tc.q)
	}

	for _, tc := range []struct {
		length, limit, offset, wantS, wantE int
	}{
		{5, 2, 0, 0, 2},
		{5, 2, 2, 2, 4},
		{5, 2, 4, 4, 5},
		{5, 2, 3, 3, 5},
		{5, 2, 5, 5, 5},
		{5, 2, 6, 5, 5},
		{0, 2, 0, 0, 0},
		{0, math.MaxInt, math.MaxInt, 0, 0},
		{5, 0, 2, 2, 2},
		{5, 2, math.MaxInt, 5, 5},
		{5, math.MaxInt, 2, 2, 5},
		{5, math.MaxInt, math.MaxInt, 5, 5},
		{math.MaxInt, math.MaxInt, 0, 0, math.MaxInt},
		{math.MaxInt, math.MaxInt, math.MaxInt - 1, math.MaxInt - 1, math.MaxInt},
		{math.MaxInt, math.MaxInt, math.MaxInt, math.MaxInt, math.MaxInt},
	} {
		s, e := PaginationBounds(tc.length, tc.limit, tc.offset)
		assert.Equal(t, tc.wantS, s)
		assert.Equal(t, tc.wantE, e)
	}
}

type countingDumpLookup struct {
	models.R18DevDumpLookup
	closes atomic.Int32
}

func (c *countingDumpLookup) LookupByDVDID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (c *countingDumpLookup) LookupByContentID(context.Context, string) (string, error) {
	return "", models.ErrDumpMiss
}
func (c *countingDumpLookup) MatchByDisplayID(context.Context, string) ([]models.DumpMatch, error) {
	return nil, models.ErrDumpMiss
}
func (c *countingDumpLookup) LookupMovie(context.Context, string) (*models.DumpMovie, error) {
	return nil, models.ErrDumpMiss
}
func (c *countingDumpLookup) Stats(context.Context) (models.DumpStats, error) {
	return models.DumpStats{}, nil
}
func (c *countingDumpLookup) Close() error { c.closes.Add(1); return nil }

func setupProfileRuntime(t *testing.T, cfg *config.Config) (*APIRuntime, database.ProfileRepositoryInterface, *countingDumpLookup) {
	t.Helper()
	root := t.TempDir()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "profiles.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repos := db.Repositories()
	dump := &countingDumpLookup{}
	cd := &commandutil.CoreDeps{DB: db, ScraperRegistry: scraperutil.NewScraperRegistry()}
	cd.RetireR18DevDump(dump, dump)
	if cfg.System.TempDir == "" {
		cfg.System.TempDir = filepath.Join(root, "tmp")
	}
	fs := afero.NewOsFs()
	js := worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, cfg.System.TempDir, template.NewEngine(), fs, worker.WithEditTransactor(db))
	rt := NewAPIRuntime(&APIDeps{CoreDeps: cd, Repos: repos, JobStore: js, Fs: fs})
	rt.EnsureRuntime()
	rt.SetConfig(cfg)
	t.Cleanup(func() {
		if rs := rt.GetRuntime(); rs != nil {
			rs.Shutdown()
		}
		rt.Shutdown()
		_ = cd.Close()
	})
	return rt, repos.ProfileRepo, dump
}

func createTestProfile(t *testing.T, repo database.ProfileRepositoryInterface, p *profile.Profile) *models.Profile {
	t.Helper()
	m, err := profile.EncodeModel(p)
	require.NoError(t, err)
	require.NoError(t, repo.Create(context.Background(), m))
	return m
}

type barrierProfileRepo struct {
	database.ProfileRepositoryInterface
	barrier chan struct{}
	calls   atomic.Int32
	total   int32
}

func (b *barrierProfileRepo) FindByIDOrSlugOrName(ctx context.Context, key string) (*models.Profile, error) {
	m, err := b.ProfileRepositoryInterface.FindByIDOrSlugOrName(ctx, key)
	if err != nil {
		return nil, err
	}
	if b.calls.Add(1) == b.total {
		close(b.barrier)
	} else {
		<-b.barrier
	}
	return m, nil
}

func TestSnapshotForProfile_AllCases(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, `([A-Z]+-\d+)`
	cfg.Metadata.NFO.Feature.Enabled, cfg.Output.Download.DownloadPoster = false, false
	cfg.Performance.MaxWorkers, cfg.Performance.WorkerTimeout = 3, 20
	rt, repo, dump := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	defSnap, err := rt.SnapshotForProfile(ctx, "   ")
	require.NoError(t, err)
	assert.Equal(t, "", defSnap.ProfileID())
	_, err = rt.SnapshotForProfile(ctx, "missing-id")
	require.ErrorIs(t, err, ErrProfileNotFound)
	_, err = NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}}).SnapshotForProfile(ctx, "prof-1")
	require.ErrorIs(t, err, ErrProfileNotFound)

	overrideRegex, overrideDisplay := `(CUSTOM-\d+)`, "<ID> [PROFILE]"
	nfoTrue, posterTrue, prio := true, true, []string{"dmm"}
	p := &profile.Profile{
		ID: "prof-1", Slug: "custom-profile", Name: "Custom Profile", SelectedScrapers: []string{"dmm"},
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{RegexPattern: &overrideRegex},
			Metadata: &profile.MetadataOverride{NFO: &profile.NFOOverride{DisplayTitle: &overrideDisplay, Enabled: &nfoTrue}},
			Output:   &profile.OutputOverride{DownloadPoster: &posterTrue},
			Scrapers: &profile.ScrapersOverride{Priority: &prio},
		},
	}
	m := createTestProfile(t, repo, p)
	snap1, err := rt.SnapshotForProfile(ctx, "custom-profile")
	require.NoError(t, err)
	assert.Equal(t, "CUSTOM-42", snap1.Matcher().MatchString("CUSTOM-42.mp4"))
	assert.True(t, snap1.WorkerBatchConfig().NFOEnabled)
	assert.False(t, snap1.WorkerBatchConfig().PosterDisabled)
	assert.Equal(t, 20*time.Second, snap1.WorkerBatchConfig().WorkerTimeout)
	assert.NotNil(t, snap1.PosterManager())
	_, err = snap1.ScanOnlyWorkflow()
	require.NoError(t, err)
	_, err = snap1.BatchWorkflow("job-1")
	require.NoError(t, err)
	wf1, err := snap1.WorkflowFactory()
	require.NoError(t, err)
	rt.InvalidateWorkflowCaches()
	snap2, err := rt.SnapshotForProfile(ctx, "Custom Profile")
	require.NoError(t, err)
	assert.Same(t, snap1.Registry(), snap2.Registry())
	wf2, _ := snap2.WorkflowFactory()
	assert.Same(t, wf1, wf2)
	assert.Same(t, snap1.BatchJobFactory(), snap2.BatchJobFactory())
	assert.Zero(t, dump.closes.Load())

	updRegex := `(UPDATED-\d+)`
	p.Overrides.Matching.RegexPattern, p.SelectedScrapers = &updRegex, []string{"r18dev"}
	um, err := profile.EncodeModel(p)
	require.NoError(t, err)
	um.ID = m.ID
	require.NoError(t, repo.Update(ctx, um))
	snap3, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, []string{"dmm"}, snap1.ResolveSelectedScrapers(nil))
	assert.Equal(t, []string{"r18dev"}, snap3.ResolveSelectedScrapers(nil))
	assert.NotSame(t, snap1.Registry(), snap3.Registry())
	rt.InvalidateProfileCache("prof-1")
	snap4, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.NotSame(t, snap3.Registry(), snap4.Registry())
	rc := cfg.Clone()
	rc.Metadata.NFO.Format.FilenameTemplate = "<ID>-reloaded"
	require.NoError(t, rt.ReloadConfig(rc))
	snap5, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, "<ID>-reloaded", snap5.APIConfig().NFOFilenameTemplate)

	badRate := -5
	badProf := &profile.Profile{ID: "prof-bad", Slug: "bad-profile", Name: "Bad", Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Overrides: map[string]*profile.ScraperSettingsOverride{"r18dev": {Extra: map[string]any{"rate_limit": badRate}}}}}}
	rtFresh, _, _ := setupProfileRuntime(t, config.DefaultConfig(nil, nil))
	_, err = rtFresh.EffectiveProfileConfig(badProf)
	require.Error(t, err)
	_, err = rt.EffectiveProfileConfig(badProf)
	require.Error(t, err)
	createTestProfile(t, repo, badProf)
	_, err = rt.SnapshotForProfile(ctx, "prof-bad")
	require.Error(t, err)

	_, err = rt.EffectiveProfileConfig(&profile.Profile{ID: "a", Slug: "a", Name: "a", Overrides: profile.ProfileOverrides{Scrapers: &profile.ScrapersOverride{Overrides: map[string]*profile.ScraperSettingsOverride{"dmm": {Extra: map[string]any{"api_key": "forbidden"}}}}}})
	require.Error(t, err)

	badReEn, badRe := true, `(unclosed[`
	createTestProfile(t, repo, &profile.Profile{ID: "prof-bad-re", Slug: "bad-re", Name: "Bad Re", Overrides: profile.ProfileOverrides{Matching: &profile.MatchingOverride{RegexEnabled: &badReEn, RegexPattern: &badRe}}})
	_, err = rt.SnapshotForProfile(ctx, "bad-re")
	require.ErrorContains(t, err, "file_matching.regex_pattern is invalid")

	require.NoError(t, repo.Create(ctx, &models.Profile{ID: "prof-corrupt", Slug: "corrupt", Name: "Corrupt", Overrides: "{bad-json"}))
	_, err = rt.SnapshotForProfile(ctx, "corrupt")
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrProfileNotFound))

	cCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = rt.SnapshotForProfile(cCtx, "any")
	require.Error(t, err)
	_, err = NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}, Repos: rt.Deps().Repos}).SnapshotForProfile(ctx, "prof-1")
	require.ErrorContains(t, err, "base config is not initialized")

	rt.InvalidateProfileCache("")
	assert.Empty(t, rt.profileSnapshots)
	var nilRT *APIRuntime
	_, err = nilRT.EffectiveProfileConfig(p)
	require.Error(t, err)
	nilRT.InvalidateProfileCache("")
	var nilSnap *RuntimeSnapshot
	assert.Equal(t, "", nilSnap.ProfileID())
	assert.Equal(t, "", nilSnap.ProfileName())
	assert.Equal(t, "", nilSnap.ProfileDestinationDir())
	assert.Equal(t, worker.BatchJobConfig{}, nilSnap.WorkerBatchConfig())

	fallbackPM := &RuntimeSnapshot{rt: rt, cfg: cfg, runProfile: &profile.Profile{ID: "p-no-pm"}}
	assert.NotNil(t, fallbackPM.PosterManager())
	badCfg := cfg.Clone()
	badCfg.Matching.RegexEnabled, badCfg.Matching.RegexPattern = true, badRe
	badSnap := &RuntimeSnapshot{rt: rt, cfg: badCfg, runProfile: &profile.Profile{ID: "b", Name: "Bad", DestinationDir: "/dest/bad"}}
	assert.Equal(t, "Bad", badSnap.ProfileName())
	assert.Equal(t, "/dest/bad", badSnap.ProfileDestinationDir())
	_, err = badSnap.WorkflowFactory()
	require.Error(t, err)

	createTestProfile(t, repo, &profile.Profile{ID: "prof-barrier", Slug: "barrier", Name: "Barrier Profile", DestinationDir: "/dest/barrier"})
	const contenders = 8
	rt.Deps().Repos.ProfileRepo = &barrierProfileRepo{ProfileRepositoryInterface: repo, barrier: make(chan struct{}), total: contenders}
	defer func() { rt.Deps().Repos.ProfileRepo = repo }()
	var wg sync.WaitGroup
	for range contenders {
		wg.Go(func() {
			s, err := rt.SnapshotForProfile(ctx, "prof-barrier")
			assert.NoError(t, err)
			if s != nil {
				assert.Equal(t, "Barrier Profile", s.ProfileName())
			}
		})
	}
	wg.Wait()
	rGen := rt.reloadGen
	assert.Equal(t, "Barrier Profile", rt.publishProfileSnapshotEntry(&profile.Profile{ID: "prof-barrier", Version: 1}, rGen, &profileSnapshotEntry{reloadGen: rGen, version: 1, runProfile: &profile.Profile{ID: "prof-barrier", Name: "Dup"}, cfg: cfg.Clone(), registry: scraperutil.NewScraperRegistry()}).ProfileName())
	assert.Equal(t, "Stale", rt.publishProfileSnapshotEntry(&profile.Profile{ID: "prof-stale", Version: 1}, rGen+99, &profileSnapshotEntry{reloadGen: rGen + 99, version: 1, runProfile: &profile.Profile{ID: "prof-stale", Name: "Stale"}, cfg: cfg.Clone(), registry: scraperutil.NewScraperRegistry()}).ProfileName())
}

func TestSnapshotAndTokenStore(t *testing.T) {
	newRT := func(regex string) *APIRuntime {
		rt := NewAPIRuntime(&APIDeps{
			CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()},
			Repos:    database.Repositories{ContentRepos: database.ContentRepos{ContentIDMappingRepo: &database.ContentIDMappingRepository{}}},
		})
		rt.SetConfig(&config.Config{Server: config.ServerConfig{Host: "h", Port: 1}, System: config.SystemConfig{TempDir: "/tmp/snapNoRT"}, Matching: config.MatchingConfig{RegexEnabled: true, RegexPattern: regex}})
		rt.InitAPIConfig()
		return rt
	}
	snapT := NewSnapshotForTesting(NewAPIRuntime(&APIDeps{}), APIConfig{Host: "t", Port: 9})
	assert.Equal(t, "t", snapT.APIConfig().Host)
	assert.Nil(t, snapT.Config())

	rtBad := newRT(`(unclosed[`)
	snapBad := rtBad.Snapshot()
	_, err := snapBad.WorkflowFactory()
	assert.Error(t, err)
	assert.Nil(t, snapBad.PosterGen())
	_, err = snapBad.BatchWorkflow("j")
	assert.Error(t, err)
	_, err = snapBad.ScanOnlyWorkflow()
	assert.Error(t, err)
	assert.Nil(t, snapBad.BatchJobFactory())
	rtBad.ReplaceReloadable(&config.Config{Matching: config.MatchingConfig{RegexEnabled: true, RegexPattern: `([A-Z]+-\d+)`}}, scraperutil.NewScraperRegistry())
	assert.Nil(t, snapBad.BatchJobFactory())
	assert.NotNil(t, newRT(`([A-Z]+-\d+)`).Snapshot().PosterManager())
	assert.NotNil(t, newRT(`([A-Z]+-\d+)`).GetPosterManager())

	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		t.Cleanup(func() { CloseTokenStore(store) })
		tok, exp, err := store.Create("global", "hash")
		require.NoError(t, err)
		require.True(t, exp.After(time.Now()))
		require.True(t, store.Validate(tok, "global", "hash"))
		require.False(t, store.Validate(tok, "other", "hash"))
		require.False(t, store.Validate(tok, "global", "bad"))
		require.False(t, store.Validate("missing", "global", "hash"))
		synctest.Wait()
		time.Sleep(6 * time.Minute)
		require.False(t, store.Validate(tok, "global", "hash"))
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		store.mu.RLock()
		_, exists := store.tokens[tok]
		store.mu.RUnlock()
		require.False(t, exists)
		CloseTokenStore(store)
		<-store.done
		tok2, _, err := store.Create("global", "hash")
		require.NoError(t, err)
		time.Sleep(11 * time.Minute)
		store.CleanupExpired()
		store.mu.RLock()
		_, exists = store.tokens[tok2]
		store.mu.RUnlock()
		require.False(t, exists)
	})

	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		t.Cleanup(func() { CloseTokenStore(store) })
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		st := rt.EnsureRuntime()
		st.ResetWebSocketHub()
		st.Shutdown()
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(rt.Shutdown)
		}
		wg.Wait()
		<-store.done
	})

	h1, err := HashProxyConfig("a")
	require.NoError(t, err)
	h2, err := HashProxyConfig("a")
	require.NoError(t, err)
	h3, err := HashProxyConfig("b")
	require.NoError(t, err)
	assert.Equal(t, h1, h2)
	assert.NotEqual(t, h1, h3)
}
