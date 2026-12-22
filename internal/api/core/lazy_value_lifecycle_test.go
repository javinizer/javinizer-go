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
	}
	var zero T
	return zero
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

func TestLazyValueInvalidatedBuildRetries(t *testing.T) {
	for _, publishCurrent := range []bool{false, true} {
		name := "rebuild"
		if publishCurrent {
			name = "reuse_current"
		}
		t.Run(name, func(t *testing.T) {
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
			require.Equal(t, int32(2), lv.Get())
			require.Equal(t, int32(2), calls.Load())
		})
	}
}

func TestLazyValueConcurrentInvalidationAndBuilders(t *testing.T) {
	lv := newLazyValue(func() any { runtime.Gosched(); return new(int) }, func(v any) bool { return v == nil })
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 1000 {
				if lv.Get() == nil {
					t.Error("published value unexpectedly nil")
				}
				runtime.Gosched()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 1000 {
			lv.Invalidate()
			runtime.Gosched()
		}
	}()
	wg.Wait()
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
	cfg.API.Security.MaxFilesPerScan = 100
	cfg.Performance.MaxWorkers = 1
	rt.ReplaceReloadable(cfg, scraperutil.NewScraperRegistry())
	return rt
}

func TestPublicWorkflowBuildSerializesReload(t *testing.T) {
	rt := newLifecycleRuntime(t)
	before := rt.Snapshot()
	original := rt.workflowFactory.build
	built := make(chan any, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	var workers sync.WaitGroup
	defer joinLifecycleWorkers(t, unblock, &workers)
	rt.workflowFactory.build = func() any {
		f := original()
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
	snap := rt.Snapshot()
	current, err := snap.WorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, 200, snap.APIConfig().MaxFilesPerScan)
	require.Equal(t, 200, current.MaxFilesPerScan())
	old, err := before.WorkflowFactory()
	require.NoError(t, err)
	require.Equal(t, 100, old.MaxFilesPerScan())
	again, err := rt.getWorkflowFactory()
	require.NoError(t, err)
	require.Same(t, current, again)
	require.NotNil(t, rt.GetWorkflow())
	require.Same(t, current.PosterGen(), rt.GetPosterGen())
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

func TestBatchFactoryBuildWithWaitingReload(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		name := "direct"
		if snapshot {
			name = "snapshot"
		}
		t.Run(name, func(t *testing.T) {
			rt := newLifecycleRuntime(t)
			store := &lifecycleJobStore{JobStoreInterface: rt.deps.JobStore}
			rt.deps.JobStore = store
			before := rt.Snapshot()
			original := rt.batchJobFactory.build
			started, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			unblock := func() { once.Do(func() { close(release) }) }
			var workers sync.WaitGroup
			defer joinLifecycleWorkers(t, unblock, &workers)
			var calls atomic.Int32
			rt.batchJobFactory.build = func() any {
				if calls.Add(1) == 1 {
					close(started)
					<-release
				}
				return original()
			}
			done := make(chan worker.BatchJobFactoryInterface, 1)
			workers.Add(1)
			go func() {
				defer workers.Done()
				if snapshot {
					done <- before.BatchJobFactory()
				} else {
					done <- rt.Snapshot().BatchJobFactory()
				}
			}()
			awaitLifecycle(t, started)
			cfgB := before.Config().Clone()
			cfgB.Performance.MaxWorkers = 7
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
			current := rt.Snapshot().BatchJobFactory()
			require.NotNil(t, current)
			require.Same(t, current, rt.Snapshot().BatchJobFactory())
			require.NotNil(t, before.BatchJobFactory())
			require.Same(t, current, rt.Snapshot().BatchJobFactory())
			store.mu.Lock()
			defer store.mu.Unlock()
			require.Equal(t, []int{1, 7}, store.workers)
		})
	}
}

func TestSetInitialConfigs_NilDiskCfgSetsSnapshotNil(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	rt.SetInitialConfigs(nil, nil)
	assert.Nil(t, rt.DiskConfigSnapshot())
}

func TestPublishPersistedConfigAndSparseSaveContext(t *testing.T) {
	reg := scraperutil.NewScraperRegistry()
	reg.Register(scraperutil.ScraperRegistration{
		Name:     "r18dev",
		Defaults: models.ScraperSettings{Enabled: true},
	})
	rt := NewAPIRuntime(&APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: reg},
	})
	diskCfg := config.DefaultConfig(nil, nil)
	diskCfg.Logging.Level = "info"
	r18Override := &models.ScraperSettings{RateLimit: 500}
	r18Override.SetEnabledPresence(false)
	diskCfg.Scrapers.Overrides = map[string]*models.ScraperSettings{
		"r18dev": r18Override,
	}
	runtimeCfg := diskCfg.Clone()
	runtimeCfg.Logging.Level = "debug"

	rt.PublishPersistedConfig(runtimeCfg, diskCfg)

	published := rt.Deps().CoreDeps.GetConfig()
	assert.Equal(t, "debug", published.Logging.Level)
	assert.True(t, published.Scrapers.ResolvedSettings("r18dev").Enabled)
	assert.Equal(t, 500, published.Scrapers.ResolvedSettings("r18dev").RateLimit)
	assert.Equal(t, "info", rt.DiskConfigSnapshot().Logging.Level)

	sparseCtx, err := rt.SparseSaveContext()
	require.NoError(t, err)
	assert.True(t, sparseCtx.KnownScraperNames["r18dev"])

	reg.Register(scraperutil.ScraperRegistration{Name: "proxy"})
	_, err = rt.SparseSaveContext()
	require.Error(t, err)
}

func TestLazyValueConcurrentBuildersReturnPublishedWinner(t *testing.T) {
	type value struct{ id int }
	values := [2]*value{{id: 1}, {id: 2}}
	started := make(chan int, 2)
	results := make(chan any, 2)
	release := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	var released [2]sync.Once
	releaseBuild := func(index int) {
		released[index].Do(func() { close(release[index]) })
	}
	t.Cleanup(func() {
		releaseBuild(0)
		releaseBuild(1)
	})
	var builds atomic.Int32
	lazy := newLazyValue(func() any {
		index := int(builds.Add(1)) - 1
		if index >= len(values) {
			return &value{id: index + 1}
		}
		started <- index
		<-release[index]
		return values[index]
	}, func(v any) bool { return v == nil })

	for index := range values {
		go func() { results <- lazy.Get() }()
		select {
		case actual := <-started:
			require.Equal(t, index, actual)
		case <-time.After(5 * time.Second):
			t.Fatal("both callers must observe an empty cache and enter their builders")
		}
	}

	for index := range values {
		releaseBuild(index)
		select {
		case actual := <-results:
			require.Same(t, values[0], actual, "the later builder must not replace the published winner")
		case <-time.After(5 * time.Second):
			t.Fatal("released builder did not return")
		}
	}
	require.EqualValues(t, 2, builds.Load())
	require.Same(t, values[0], lazy.Get())
	require.EqualValues(t, 2, builds.Load(), "cached access must not construct another value")
}

func TestParsePagination(t *testing.T) {
	testCases := []struct {
		name         string
		queryParams  string
		defaultLimit int
		maxLimit     int
		wantLimit    int
		wantOffset   int
	}{
		{
			name:         "default values when no query params",
			queryParams:  "",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    50,
			wantOffset:   0,
		},
		{
			name:         "valid limit and offset",
			queryParams:  "?limit=100&offset=25",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    100,
			wantOffset:   25,
		},
		{
			name:         "limit exceeds maxLimit clamped",
			queryParams:  "?limit=1000",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    500,
			wantOffset:   0,
		},
		{
			name:         "negative limit falls back to default",
			queryParams:  "?limit=-10",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    50,
			wantOffset:   0,
		},
		{
			name:         "zero limit falls back to default",
			queryParams:  "?limit=0",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    50,
			wantOffset:   0,
		},
		{
			name:         "negative offset falls back to 0",
			queryParams:  "?offset=-5",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    50,
			wantOffset:   0,
		},
		{
			name:         "non-numeric values fall back to defaults",
			queryParams:  "?limit=abc&offset=xyz",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    50,
			wantOffset:   0,
		},
		{
			name:         "events-style max 200",
			queryParams:  "?limit=300",
			defaultLimit: 50,
			maxLimit:     200,
			wantLimit:    200,
			wantOffset:   0,
		},
		{
			name:         "limit exactly at maxLimit",
			queryParams:  "?limit=500",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    500,
			wantOffset:   0,
		},
		{
			name:         "offset zero is valid",
			queryParams:  "?offset=0",
			defaultLimit: 50,
			maxLimit:     500,
			wantLimit:    50,
			wantOffset:   0,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest(http.MethodGet, "/test"+tc.queryParams, nil)
			c.Request = req

			limit, offset := ParsePagination(c, tc.defaultLimit, tc.maxLimit)
			assert.Equal(t, tc.wantLimit, limit)
			assert.Equal(t, tc.wantOffset, offset)
		})
	}
}

func TestPaginationBounds(t *testing.T) {
	tests := []struct {
		name      string
		length    int
		limit     int
		offset    int
		wantStart int
		wantEnd   int
	}{
		{name: "first page", length: 5, limit: 2, wantEnd: 2},
		{name: "middle page", length: 5, limit: 2, offset: 2, wantStart: 2, wantEnd: 4},
		{name: "partial last page", length: 5, limit: 2, offset: 4, wantStart: 4, wantEnd: 5},
		{name: "exact last page", length: 5, limit: 2, offset: 3, wantStart: 3, wantEnd: 5},
		{name: "offset at length", length: 5, limit: 2, offset: 5, wantStart: 5, wantEnd: 5},
		{name: "offset beyond length", length: 5, limit: 2, offset: 6, wantStart: 5, wantEnd: 5},
		{name: "empty data", limit: 2},
		{name: "empty data beyond length", limit: math.MaxInt, offset: math.MaxInt},
		{name: "zero limit", length: 5, offset: 2, wantStart: 2, wantEnd: 2},
		{name: "MaxInt offset", length: 5, limit: 2, offset: math.MaxInt, wantStart: 5, wantEnd: 5},
		{name: "MaxInt limit", length: 5, limit: math.MaxInt, offset: 2, wantStart: 2, wantEnd: 5},
		{name: "MaxInt limit and offset", length: 5, limit: math.MaxInt, offset: math.MaxInt, wantStart: 5, wantEnd: 5},
		{name: "MaxInt length", length: math.MaxInt, limit: math.MaxInt, wantEnd: math.MaxInt},
		{name: "MaxInt length partial page", length: math.MaxInt, limit: math.MaxInt, offset: math.MaxInt - 1, wantStart: math.MaxInt - 1, wantEnd: math.MaxInt},
		{name: "MaxInt length and offset", length: math.MaxInt, limit: math.MaxInt, offset: math.MaxInt, wantStart: math.MaxInt, wantEnd: math.MaxInt},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			start, end := PaginationBounds(tt.length, tt.limit, tt.offset)
			assert.Equal(t, tt.wantStart, start)
			assert.Equal(t, tt.wantEnd, end)
		})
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

func (c *countingDumpLookup) Close() error {
	c.closes.Add(1)
	return nil
}

func setupProfileRuntime(t *testing.T, cfg *config.Config) (*APIRuntime, database.ProfileRepositoryInterface, *countingDumpLookup) {
	t.Helper()
	root := t.TempDir()
	db, err := database.New(&database.Config{
		Type:     "sqlite",
		DSN:      filepath.Join(root, "profiles.db"),
		LogLevel: "silent",
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

	repos := db.Repositories()
	dump := &countingDumpLookup{}
	coreDeps := &commandutil.CoreDeps{
		DB:              db,
		ScraperRegistry: scraperutil.NewScraperRegistry(),
	}
	coreDeps.RetireR18DevDump(dump, dump)

	if cfg.System.TempDir == "" {
		cfg.System.TempDir = filepath.Join(root, "tmp")
	}
	fs := afero.NewOsFs()
	jobStore := worker.NewJobStore(
		repos.JobRepo,
		repos.BatchFileOpRepo,
		repos.MovieRepo,
		cfg.System.TempDir,
		template.NewEngine(),
		fs,
		worker.WithEditTransactor(db),
	)
	rt := NewAPIRuntime(&APIDeps{
		CoreDeps: coreDeps,
		Repos:    repos,
		JobStore: jobStore,
		Fs:       fs,
	})
	rt.EnsureRuntime()
	rt.SetConfig(cfg)
	t.Cleanup(func() {
		if rs := rt.GetRuntime(); rs != nil {
			rs.Shutdown()
		}
		rt.Shutdown()
		_ = coreDeps.Close()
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

func TestSnapshotForProfile_EmptyAndNotFound(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	rt, _, _ := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	defSnap, err := rt.SnapshotForProfile(ctx, "   ")
	require.NoError(t, err)
	require.NotNil(t, defSnap)
	assert.Equal(t, "", defSnap.ProfileID())

	_, err = rt.SnapshotForProfile(ctx, "missing-id")
	require.ErrorIs(t, err, ErrProfileNotFound)

	rtNoRepo := NewAPIRuntime(&APIDeps{CoreDeps: &commandutil.CoreDeps{}})
	_, err = rtNoRepo.SnapshotForProfile(ctx, "prof-1")
	require.ErrorIs(t, err, ErrProfileNotFound)
}

func TestSnapshotForProfile_CachingAndInvalidation(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Matching.RegexEnabled = true
	cfg.Matching.RegexPattern = `([A-Z]+-\d+)`
	rt, repo, dump := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	overrideRegex := `(CUSTOM-\d+)`
	overrideDisplay := "<ID> [PROFILE]"
	p := &profile.Profile{
		ID:               "prof-1",
		Slug:             "custom-profile",
		Name:             "Custom Profile",
		SelectedScrapers: []string{"dmm"},
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{
				RegexPattern: &overrideRegex,
			},
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					DisplayTitle: &overrideDisplay,
				},
			},
		},
	}
	model := createTestProfile(t, repo, p)

	snap1, err := rt.SnapshotForProfile(ctx, "custom-profile")
	require.NoError(t, err)
	assert.Equal(t, "prof-1", snap1.ProfileID())
	assert.Equal(t, overrideRegex, snap1.APIConfig().RegexPattern)
	assert.Equal(t, overrideDisplay, snap1.APIConfig().NFODisplayTitle)
	assert.Equal(t, overrideRegex, snap1.Config().Matching.RegexPattern)
	assert.NotNil(t, snap1.Registry())
	assert.NotNil(t, snap1.PosterGen())
	assert.NotNil(t, snap1.PosterManager())

	m := snap1.Matcher()
	require.NotNil(t, m)
	assert.Equal(t, "CUSTOM-42", m.MatchString("CUSTOM-42.mp4"))

	scanWf, err := snap1.ScanOnlyWorkflow()
	require.NoError(t, err)
	require.NotNil(t, scanWf)

	batchWf, err := snap1.BatchWorkflow("job-profile-1")
	require.NoError(t, err)
	require.NotNil(t, batchWf)

	wf1, err := snap1.WorkflowFactory()
	require.NoError(t, err)
	bjf1 := snap1.BatchJobFactory()
	require.NotNil(t, bjf1)

	snap2, err := rt.SnapshotForProfile(ctx, "Custom Profile")
	require.NoError(t, err)
	assert.Same(t, snap1.Registry(), snap2.Registry())
	wf2, err := snap2.WorkflowFactory()
	require.NoError(t, err)
	assert.Same(t, wf1, wf2)
	assert.Same(t, bjf1, snap2.BatchJobFactory())
	assert.Nil(t, rt.workflowFactory.value)
	assert.Nil(t, rt.batchJobFactory.value)
	assert.Zero(t, dump.closes.Load())

	updatedRegex := `(UPDATED-\d+)`
	p.Overrides.Matching.RegexPattern = &updatedRegex
	p.SelectedScrapers = []string{"r18dev"}
	updatedModel, err := profile.EncodeModel(p)
	require.NoError(t, err)
	updatedModel.ID = model.ID
	require.NoError(t, repo.Update(ctx, updatedModel))
	assert.Equal(t, uint64(2), updatedModel.Version)

	snap3, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.Equal(t, updatedRegex, snap3.APIConfig().RegexPattern)
	assert.Equal(t, []string{"dmm"}, snap1.ResolveSelectedScrapers(nil))
	assert.Equal(t, []string{"dmm"}, snap2.ResolveSelectedScrapers(nil))
	assert.Equal(t, []string{"r18dev"}, snap3.ResolveSelectedScrapers(nil))
	assert.NotSame(t, snap1.Registry(), snap3.Registry())
	assert.Zero(t, dump.closes.Load())

	rt.InvalidateProfileCache("prof-1")
	snap4, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.NotSame(t, snap3.Registry(), snap4.Registry())

	reloadedCfg := cfg.Clone()
	reloadedCfg.Metadata.NFO.Format.FilenameTemplate = "<ID>-reloaded"
	require.NoError(t, rt.ReloadConfig(reloadedCfg))

	snap5, err := rt.SnapshotForProfile(ctx, "prof-1")
	require.NoError(t, err)
	assert.NotSame(t, snap4.Registry(), snap5.Registry())
	assert.Equal(t, "<ID>-reloaded", snap5.APIConfig().NFOFilenameTemplate)
	assert.Equal(t, updatedRegex, snap5.APIConfig().RegexPattern)
}

func TestSnapshotForProfile_ConcurrentAccessAndReloadRace(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	rt, repo, _ := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	regex := `([A-Z]+-\d+)`
	createTestProfile(t, repo, &profile.Profile{
		ID:   "prof-race",
		Slug: "race-profile",
		Name: "Race Profile",
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{RegexPattern: &regex},
		},
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 5; j++ {
				snap, err := rt.SnapshotForProfile(ctx, "prof-race")
				assert.NoError(t, err)
				if snap != nil {
					assert.Equal(t, "prof-race", snap.ProfileID())
					_ = snap.APIConfig()
					_, _ = snap.WorkflowFactory()
					_ = snap.BatchJobFactory()
					_ = snap.PosterManager()
				}
			}
		}()
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 3; j++ {
			next := cfg.Clone()
			next.Performance.MaxWorkers = j + 2
			assert.NoError(t, rt.ReloadConfig(next))
			rt.InvalidateWorkflowCaches()
		}
	}()

	wg.Wait()
}

func TestSnapshotForProfile_ValidationAndReloadStaleDiscard(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	rt, repo, _ := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	badRateLimit := -5
	badProfile := &profile.Profile{
		ID:   "prof-bad",
		Slug: "bad-profile",
		Name: "Bad Profile",
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Overrides: map[string]*profile.ScraperSettingsOverride{
					"r18dev": {Extra: map[string]any{"rate_limit": badRateLimit}},
				},
			},
		},
	}
	_, err := rt.EffectiveProfileConfig(badProfile)
	require.Error(t, err)

	createTestProfile(t, repo, badProfile)
	_, err = rt.SnapshotForProfile(ctx, "prof-bad")
	require.Error(t, err)

	goodDisplay := "<ID> [E2E]"
	goodProfile := &profile.Profile{
		ID:   "prof-good-2",
		Slug: "good-profile-2",
		Name: "Good Profile 2",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{DisplayTitle: &goodDisplay},
			},
		},
	}
	merged, err := rt.EffectiveProfileConfig(goodProfile)
	require.NoError(t, err)
	assert.Equal(t, goodDisplay, merged.Metadata.NFO.Format.DisplayTitle)

	createTestProfile(t, repo, goodProfile)
	snap, err := rt.SnapshotForProfile(ctx, "prof-good-2")
	require.NoError(t, err)
	assert.Equal(t, goodDisplay, snap.APIConfig().NFODisplayTitle)

	rt.InvalidateProfileCache("")
	assert.Empty(t, rt.profileSnapshots)

	var nilRT *APIRuntime
	_, err = nilRT.EffectiveProfileConfig(goodProfile)
	require.Error(t, err)
	nilRT.InvalidateProfileCache("")
	var nilSnap *RuntimeSnapshot
	assert.Equal(t, "", nilSnap.ProfileID())
	assert.Equal(t, "", nilSnap.ProfileName())
	assert.Equal(t, "", nilSnap.ProfileDestinationDir())
}

func TestSnapshotForProfile_WorkerBatchConfigAndErrorPaths(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.NFO.Feature.Enabled = false
	cfg.Output.Download.DownloadPoster = false
	cfg.Performance.MaxWorkers = 3
	cfg.Performance.WorkerTimeout = 20
	rt, repo, _ := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	var nilSnap *RuntimeSnapshot
	assert.Equal(t, worker.BatchJobConfig{}, nilSnap.WorkerBatchConfig())

	nfoTrue := true
	posterTrue := true
	prio := []string{"dmm"}
	createTestProfile(t, repo, &profile.Profile{
		ID:   "prof-batch-cfg",
		Slug: "batch-cfg-profile",
		Name: "Batch Cfg Profile",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{Enabled: &nfoTrue},
			},
			Output: &profile.OutputOverride{
				DownloadPoster: &posterTrue,
			},
			Scrapers: &profile.ScrapersOverride{
				Priority: &prio,
			},
		},
	})

	snap, err := rt.SnapshotForProfile(ctx, "prof-batch-cfg")
	require.NoError(t, err)
	batchCfg := snap.WorkerBatchConfig()
	assert.True(t, batchCfg.NFOEnabled)
	assert.False(t, batchCfg.PosterDisabled)
	assert.Equal(t, 3, batchCfg.MaxWorkers)
	assert.Equal(t, 20*time.Second, batchCfg.WorkerTimeout)
	assert.Equal(t, []string{"dmm"}, batchCfg.ScraperPriority)

	rt.InvalidateWorkflowCaches()

	corruptModel := &models.Profile{
		ID:        "prof-corrupt",
		Slug:      "corrupt-profile",
		Name:      "Corrupt Profile",
		Overrides: "{bad-json",
	}
	require.NoError(t, repo.Create(ctx, corruptModel))
	_, err = rt.SnapshotForProfile(ctx, "prof-corrupt")
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrProfileNotFound))

	uninitDeps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{},
		Repos:    rt.Deps().Repos,
	}
	rtUninit := NewAPIRuntime(uninitDeps)
	_, err = rtUninit.SnapshotForProfile(ctx, "prof-batch-cfg")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "base config is not initialized")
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

func TestSnapshotForProfile_AdditionalBranchesAndDoubleCheckRace(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	rt, repo, _ := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	_, err := rt.EffectiveProfileConfig(&profile.Profile{
		ID:   "prof-apply-err",
		Slug: "apply-err",
		Name: "Apply Err",
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Overrides: map[string]*profile.ScraperSettingsOverride{
					"dmm": {Extra: map[string]any{"api_key": "forbidden"}},
				},
			},
		},
	})
	require.Error(t, err)

	cancelledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = rt.SnapshotForProfile(cancelledCtx, "any-key")
	require.Error(t, err)
	assert.False(t, errors.Is(err, ErrProfileNotFound))

	fallbackPosterSnap := &RuntimeSnapshot{
		rt:         rt,
		cfg:        cfg,
		runProfile: &profile.Profile{ID: "prof-no-cached-pm"},
	}
	assert.NotNil(t, fallbackPosterSnap.PosterManager())

	badRegexEnabled := true
	badRegex := `(unclosed[`
	createTestProfile(t, repo, &profile.Profile{
		ID:             "prof-bad-regex",
		Slug:           "bad-regex",
		Name:           "Bad Regex",
		DestinationDir: "/dest/bad",
		Overrides: profile.ProfileOverrides{
			Matching: &profile.MatchingOverride{
				RegexEnabled: &badRegexEnabled,
				RegexPattern: &badRegex,
			},
		},
	})
	_, err = rt.SnapshotForProfile(ctx, "prof-bad-regex")
	require.ErrorContains(t, err, "file_matching.regex_pattern is invalid")

	badCfg := cfg.Clone()
	badCfg.Matching.RegexEnabled = true
	badCfg.Matching.RegexPattern = badRegex
	badRegexSnap := &RuntimeSnapshot{
		rt:         rt,
		cfg:        badCfg,
		runProfile: &profile.Profile{ID: "prof-bad-regex", Name: "Bad Regex", DestinationDir: "/dest/bad"},
	}
	assert.Equal(t, "Bad Regex", badRegexSnap.ProfileName())
	assert.Equal(t, "/dest/bad", badRegexSnap.ProfileDestinationDir())
	_, err = badRegexSnap.WorkflowFactory()
	require.Error(t, err)

	createTestProfile(t, repo, &profile.Profile{
		ID:             "prof-barrier",
		Slug:           "barrier-prof",
		Name:           "Barrier Profile",
		DestinationDir: "/dest/barrier",
	})
	const contenders = 12
	rt.Deps().Repos.ProfileRepo = &barrierProfileRepo{
		ProfileRepositoryInterface: repo,
		barrier:                    make(chan struct{}),
		total:                      contenders,
	}
	defer func() { rt.Deps().Repos.ProfileRepo = repo }()

	var wg sync.WaitGroup
	errs := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			snap, snapErr := rt.SnapshotForProfile(ctx, "prof-barrier")
			if snapErr != nil {
				errs <- snapErr
				return
			}
			assert.Equal(t, "Barrier Profile", snap.ProfileName())
			assert.Equal(t, "/dest/barrier", snap.ProfileDestinationDir())
		}()
	}
	wg.Wait()
	close(errs)
	for snapErr := range errs {
		require.NoError(t, snapErr)
	}

	rGen := rt.reloadGen
	dupEntry := &profileSnapshotEntry{
		reloadGen:  rGen,
		version:    1,
		runProfile: &profile.Profile{ID: "prof-barrier", Name: "Duplicate Entry"},
		cfg:        cfg.Clone(),
		registry:   scraperutil.NewScraperRegistry(),
	}
	existingSnap := rt.publishProfileSnapshotEntry(&profile.Profile{ID: "prof-barrier", Version: 1}, rGen, dupEntry)
	assert.Equal(t, "Barrier Profile", existingSnap.ProfileName())

	staleEntry := &profileSnapshotEntry{
		reloadGen:  rGen + 99,
		version:    1,
		runProfile: &profile.Profile{ID: "prof-stale", Name: "Stale Epoch Profile"},
		cfg:        cfg.Clone(),
		registry:   scraperutil.NewScraperRegistry(),
	}
	staleSnap := rt.publishProfileSnapshotEntry(&profile.Profile{ID: "prof-stale", Version: 1}, rGen+99, staleEntry)
	assert.Equal(t, "Stale Epoch Profile", staleSnap.ProfileName())
}

// newSnapshotTestRuntime builds an APIRuntime wired with enough repos for the
// workflow factory to construct (matcher/scanner/organizer paths), so the
// snapshot factory accessors exercise a real factory rather than the nil path.
func newSnapshotTestRuntime(t *testing.T, cfg *config.Config) *APIRuntime {
	t.Helper()
	deps := &APIDeps{
		CoreDeps: &commandutil.CoreDeps{ScraperRegistry: scraperutil.NewScraperRegistry()},
		Repos: database.Repositories{
			ContentRepos: database.ContentRepos{
				ContentIDMappingRepo: &database.ContentIDMappingRepository{},
			},
		},
	}
	rt := NewAPIRuntime(deps)
	rt.SetConfig(cfg)
	rt.InitAPIConfig()
	return rt
}

func snapshotTestConfig(port, maxFiles int, regex string) *config.Config {
	return &config.Config{
		Server:  config.ServerConfig{Host: "snaphost", Port: port},
		Logging: config.LoggingConfig{Level: "info"},
		API: config.APIConfig{
			Security: config.SecurityConfig{MaxFilesPerScan: maxFiles},
		},
		Matching: config.MatchingConfig{RegexEnabled: true, RegexPattern: regex},
	}
}

// TestNewSnapshotForTesting covers the test-only constructor.
func TestNewSnapshotForTesting(t *testing.T) {
	rt := NewAPIRuntime(&APIDeps{})
	apiCfg := APIConfig{Host: "t", Port: 9}
	snap := NewSnapshotForTesting(rt, apiCfg)
	assert.Same(t, rt, snap.RT())
	assert.Equal(t, "t", snap.APIConfig().Host)
	assert.Equal(t, 9, snap.APIConfig().Port)
	assert.Nil(t, snap.Config())
	assert.Nil(t, snap.Registry())
}

// badRegexSnapshotConfig returns a config whose matching regex is invalid, so
// the workflow factory cannot be built (buildMatcher fails with a non-Scraper
// construction error → buildWorkflowFactoryFrom returns nil). This drives the
// factory-unavailable error/nil branches in the snapshot accessors.
func badRegexSnapshotConfig() *config.Config {
	cfg := snapshotTestConfig(1111, 100, `(unclosed[`)
	return cfg
}

// TestSnapshot_WorkflowFactory_SameEpoch_FactoryUnavailable covers the
// same-epoch path where the shared cache build returns nil (bad regex) →
// WorkflowFactory returns an error rather than a factory.
func TestSnapshot_WorkflowFactory_SameEpoch_FactoryUnavailable(t *testing.T) {
	rt := newSnapshotTestRuntime(t, badRegexSnapshotConfig())
	snap := rt.Snapshot()

	f, err := snap.WorkflowFactory()
	assert.Nil(t, f)
	assert.Error(t, err)

	// PosterGen delegates to WorkflowFactory → nil on the error path.
	assert.Nil(t, snap.PosterGen())

	// BatchWorkflow / ScanOnlyWorkflow propagate the WorkflowFactory error.
	_, err = snap.BatchWorkflow("job-1")
	assert.Error(t, err)
	_, err = snap.ScanOnlyWorkflow()
	assert.Error(t, err)
}

// TestSnapshot_BatchJobFactory_StaleEpoch_PosterGenNil covers the stale-epoch
// BatchJobFactory path where PosterGen is nil (workflow factory unavailable for
// the snapshot's captured cfg) → returns nil without panicking and without
// touching the shared cache.
func TestSnapshot_BatchJobFactory_StaleEpoch_PosterGenNil(t *testing.T) {
	cfgBad := badRegexSnapshotConfig()
	cfgGood := snapshotTestConfig(2222, 200, `([A-Z]+-\d+)`)
	rt := newSnapshotTestRuntime(t, cfgBad)

	snap := rt.Snapshot()
	rt.ReplaceReloadable(cfgGood, scraperutil.NewScraperRegistry())

	// Stale snapshot's captured cfg has a bad regex → PosterGen nil →
	// BatchJobFactory returns nil on the stale-epoch fresh-build path.
	assert.Nil(t, snap.BatchJobFactory())
	// Shared cache for the new (good) epoch is untouched by the stale build.
	assert.Nil(t, rt.batchJobFactory.value, "stale-epoch build must not write the shared cache")
}

// TestSnapshot_BatchJobFactory_SameEpoch_FactoryUnavailable covers the
// same-epoch path where the shared cache build returns nil (bad regex →
// PosterGen nil → buildBatchJobFactory returns nil before touching the
// JobStore) → BatchJobFactory returns nil without panicking.
func TestSnapshot_BatchJobFactory_SameEpoch_FactoryUnavailable(t *testing.T) {
	rt := newSnapshotTestRuntime(t, badRegexSnapshotConfig())
	snap := rt.Snapshot()
	// sameEpoch=true; cache build returns nil (PosterGen nil) → returns nil.
	assert.Nil(t, snap.BatchJobFactory())
}

// TestSnapshot_PosterManager_NoRuntimeState covers the rs == nil branch: when
// the runtime has no RuntimeState, PosterManager builds directly from snap.cfg
// without routing through the shared cache.
func TestSnapshot_PosterManager_NoRuntimeState(t *testing.T) {
	cfg := snapshotTestConfig(1111, 100, `([A-Z]+-\d+)`)
	cfg.System.TempDir = "/tmp/snapNoRT"
	rt := newSnapshotTestRuntime(t, cfg)
	// Intentionally do NOT call EnsureRuntime → rs is nil.
	snap := rt.Snapshot()
	pm := snap.PosterManager()
	require.NotNil(t, pm)
}

func TestTokenStoreCleanupAndClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		t.Cleanup(func() { CloseTokenStore(store) })
		token, _, err := store.Create("global", "hash")
		require.NoError(t, err)
		synctest.Wait() // worker is waiting on its first ticker
		time.Sleep(6 * time.Minute)
		require.False(t, store.Validate(token, "global", "hash"))
		store.mu.RLock()
		_, exists := store.tokens[token]
		store.mu.RUnlock()
		require.True(t, exists, "expiration must reject before periodic reclamation")
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		store.mu.RLock()
		_, exists = store.tokens[token]
		store.mu.RUnlock()
		require.False(t, exists, "10-minute cleanup must reclaim expired tokens")
		CloseTokenStore(store)
		select {
		case <-store.done:
		default:
			t.Fatal("close returned before worker exited")
		}
		token, _, err = store.Create("global", "hash")
		require.NoError(t, err)
		require.True(t, store.Validate(token, "global", "hash"))
		require.False(t, store.Validate(token, "other", "hash"))
		require.False(t, store.Validate(token, "global", "changed"))
		time.Sleep(11 * time.Minute)
		require.False(t, store.Validate(token, "global", "hash"))
		store.mu.RLock()
		_, exists = store.tokens[token]
		store.mu.RUnlock()
		require.True(t, exists, "closed worker must not perform later cleanup")
		store.CleanupExpired()
		store.mu.RLock()
		_, exists = store.tokens[token]
		store.mu.RUnlock()
		require.False(t, exists, "manual cleanup remains usable")
	})
}

func TestTokenStoreConcurrentCloseAndOperations(t *testing.T) {
	store := NewTokenStore().(*tokenStore)
	t.Cleanup(func() { CloseTokenStore(store) })
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 32 {
		wg.Go(func() {
			<-start
			for range 20 {
				token, _, err := store.Create("global", "hash")
				if err != nil {
					t.Error(err)
					return
				}
				if !store.Validate(token, "global", "hash") {
					t.Error("valid token rejected")
				}
				store.CleanupExpired()
				CloseTokenStore(store)
				select {
				case <-store.done:
				default:
					t.Error("close returned before worker exited")
				}
			}
		})
	}
	close(start)
	wg.Wait()
}

func TestAPIRuntimeShutdownJoinsTokenStore(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		t.Cleanup(func() { CloseTokenStore(store) })
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		state := rt.EnsureRuntime()
		state.ResetWebSocketHub()
		state.ResetWebSocketHub()
		state.Shutdown()
		select {
		case <-store.done:
			t.Fatal("WebSocket hub reset/shutdown must not stop token cleanup")
		default:
		}
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(rt.Shutdown)
		}
		wg.Wait()
		select {
		case <-store.done:
		default:
			t.Fatal("runtime shutdown did not join token cleanup")
		}
		require.Error(t, rt.ServerCtx().Err())
	})
}

func TestTokenStore_CreateAndValidate(t *testing.T) {
	store := NewTokenStore()
	t.Cleanup(func() { CloseTokenStore(store) })

	token, expiresAt, err := store.Create("global", "hash123")
	assert.NoError(t, err)
	assert.NotEmpty(t, token)
	assert.True(t, expiresAt.After(time.Now()))

	// Valid token should pass
	assert.True(t, store.Validate(token, "global", "hash123"))

	// Wrong scope should fail
	assert.False(t, store.Validate(token, "flaresolverr", "hash123"))

	// Wrong hash should fail
	assert.False(t, store.Validate(token, "global", "different_hash"))

	// Non-existent token should fail
	assert.False(t, store.Validate("invalid_token", "global", "hash123"))
}

func TestHashProxyConfig(t *testing.T) {
	// Same config should produce same hash
	hash1, err := HashProxyConfig("test-config")
	assert.NoError(t, err)
	hash2, err := HashProxyConfig("test-config")
	assert.NoError(t, err)
	assert.Equal(t, hash1, hash2)

	// Different config should produce different hash
	hash3, err := HashProxyConfig("different-config")
	assert.NoError(t, err)
	assert.NotEqual(t, hash1, hash3)
}
