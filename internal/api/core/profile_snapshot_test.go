package core

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

func TestSnapshotForProfile_E2EScraperBranch(t *testing.T) {
	t.Setenv("JAVINIZER_E2E_SCRAPERS", "true")
	cfg := config.DefaultConfig(nil, nil)
	rt, repo, _ := setupProfileRuntime(t, cfg)
	ctx := context.Background()

	createTestProfile(t, repo, &profile.Profile{
		ID:   "prof-e2e",
		Slug: "e2e-profile",
		Name: "E2E Profile",
	})
	snap, err := rt.SnapshotForProfile(ctx, "prof-e2e")
	require.NoError(t, err)
	_, exists := snap.Registry().GetInstance("e2emock")
	assert.True(t, exists)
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
