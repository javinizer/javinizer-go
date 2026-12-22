package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actressnamesync"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
)

func installRuntimeEvidence(t *testing.T, directory, name string) string {
	t.Helper()
	// This installs portable synthetic fixture bytes, not a production publishing
	// fallback. The real reader runs unchanged on Linux and native Windows.
	snapshot, err := actresscache.Build(t.Context(), []actresscache.Evidence{{Source: "r18dev", SourceID: "007", Metadata: actresscache.Metadata{JapaneseName: name}, Provenance: actresscache.Provenance{ObservedAt: time.Now().UTC(), SourceURL: "https://example.invalid/local", DatasetSHA256: strings.Repeat("a", 64), ParserRevision: "test"}}}, offline.DefaultLimits().Store.Artifact)
	require.NoError(t, err)
	manifest, err := json.Marshal(artifactstore.Manifest{Version: 1, Scope: "supplied-file-only", ArtifactSHA256: snapshot.Digest(), ArtifactBytes: int64(len(snapshot.Bytes())), Source: r18dump.Receipt{SHA256: strings.Repeat("a", 64), Bytes: 1, Rows: 1, ActressRows: 1}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(directory, snapshot.Digest()+".ndjson"), snapshot.Bytes(), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(directory, "current.json"), append(manifest, '\n'), 0600))
	store, err := artifactstore.Open(directory, offline.DefaultLimits().Store)
	require.NoError(t, err)
	view, err := store.Load(t.Context())
	require.NoError(t, err)
	require.Equal(t, snapshot.Digest(), view.Snapshot.Digest())
	require.NoError(t, store.Close())
	return snapshot.Digest()
}

func TestOfflineEvidenceRuntimeShutdownJoinsAndRejectsClosedAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rt := NewAPIRuntime(nil)
		ctx, release, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
		require.NoError(t, err)
		done := make(chan struct{})
		go func() { rt.Shutdown(); close(done) }()
		synctest.Wait()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		select {
		case <-done:
			t.Fatal("shutdown escaped admitted operation")
		default:
		}
		release()
		release()
		synctest.Wait()
		<-done
		_, release, err = rt.BeginOfflineScrapeEvidence(t.Context(), true)
		require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
		require.Nil(t, release)
		admitted, err := rt.AdmitOfflineEvidenceOperation(true)
		require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
		require.Nil(t, admitted)
		// Default-off retains the original no-admission behavior after shutdown.
		off, release, err := rt.BeginOfflineScrapeEvidence(t.Context(), false)
		require.NoError(t, err)
		defer release()
		require.Nil(t, scrapeevidence.Resolve(off, nil, false))
	})
}

func TestOfflineEvidenceRuntimeReadGenerationSeparateFromNameSyncReload(t *testing.T) {
	directory := t.TempDir()
	digestA := installRuntimeEvidence(t, directory, "A")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "isolation.db"), LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Metadata.OfflineScrapeEvidence.Enabled = true
	cfg.Metadata.OfflineScrapeEvidence.ArtifactDirectory = directory
	cfg.Metadata.ActressDatabase.OfflineNameSync.Enabled = true
	cfg.Metadata.ActressDatabase.OfflineNameSync.ArtifactDirectory = directory
	rt := newOfflineRuntime(t, cfg, database.NewActressRepository(db))
	defer rt.Shutdown()
	rt.StartOfflineNameSync()
	select {
	case <-rt.OfflineNameSync().Ready():
	case <-time.After(5 * time.Second):
		t.Fatal("name sync startup did not finish")
	}
	ctx, release, err := rt.BeginOfflineScrapeEvidenceForFiles(t.Context(), true, 32)
	require.NoError(t, err)
	defer release()
	digestB := installRuntimeEvidence(t, directory, "B")
	require.NotEqual(t, digestA, digestB)
	_, err = rt.OfflineNameSync().Reload(t.Context())
	require.NoError(t, err)
	raw := &models.ScraperResult{Source: "r18dev"}
	raw.SetR18DumpActorReferences([]string{"007"})
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			report := scrapeevidence.Resolve(ctx, []*models.ScraperResult{raw}, false)
			if report.SnapshotDigest != digestA || len(report.Observations) != 1 || report.Observations[0].JapaneseName != "A" {
				t.Errorf("pinned report changed: %+v", report)
			}
		})
	}
	wg.Wait()
	fresh, releaseFresh, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
	require.NoError(t, err)
	defer releaseFresh()
	require.Equal(t, digestB, scrapeevidence.Resolve(fresh, []*models.ScraperResult{raw}, false).SnapshotDigest)
	encoded, err := json.Marshal(raw)
	require.NoError(t, err)
	var forged models.ScraperResult
	require.NoError(t, json.Unmarshal(encoded, &forged))
	untrusted, releaseUntrusted, err := rt.BeginOfflineScrapeEvidence(t.Context(), true)
	require.NoError(t, err)
	defer releaseUntrusted()
	require.Equal(t, scrapeevidence.UnsupportedIdentity, scrapeevidence.Resolve(untrusted, []*models.ScraperResult{&forged}, false).Outcome)
	// Reload's public status/digest alone is not a private reader context.
	require.Nil(t, scrapeevidence.Resolve(t.Context(), []*models.ScraperResult{raw}, false))
}

func TestOfflineEvidenceBoundaryAbsentRuntime(t *testing.T) {
	// These exported methods explicitly support an absent runtime. Opting out
	// must remain inert, while opting in must fail before dependency access.
	var rt *APIRuntime
	require.Nil(t, rt.OfflineScrapeEvidence())
	release, err := rt.AdmitOfflineEvidenceOperation(false)
	require.NoError(t, err)
	require.NotNil(t, release)
	release()
	release()
	release, err = rt.AdmitOfflineEvidenceOperation(true)
	require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
	require.Nil(t, release)

	parent := t.Context()
	ctx, release, err := rt.BeginOfflineScrapeEvidence(parent, true)
	require.Same(t, parent, ctx)
	require.ErrorIs(t, err, ErrOfflineEvidenceShuttingDown)
	require.Nil(t, release)
	require.NoError(t, parent.Err())

	off, release, err := rt.BeginOfflineScrapeEvidence(parent, false)
	require.NoError(t, err)
	require.NotNil(t, off)
	require.Nil(t, scrapeevidence.Resolve(off, nil, false))
	release()
	release()
	require.NoError(t, parent.Err())
}

func TestOfflineEvidenceBoundaryNilContext(t *testing.T) {
	rt := NewAPIRuntime(nil)
	defer rt.Shutdown()

	// The public linker deliberately normalizes a missing context; neither
	// this nor the default-off path should admit work or initialize a reader.
	off, release := rt.LinkOfflineEvidenceOperationContext(nil, false)
	require.NotNil(t, off)
	require.NoError(t, off.Err())
	require.Nil(t, off.Done())
	release()
	release()
	require.NoError(t, off.Err())

	linked, release := rt.LinkOfflineEvidenceOperationContext(nil, true)
	require.NotNil(t, linked)
	require.NoError(t, linked.Err())
	require.NotNil(t, linked.Done())
	release()
	release()
	require.ErrorIs(t, linked.Err(), context.Canceled)
	require.NoError(t, rt.ServerCtx().Err(), "releasing a child must not cancel the server")

	// A subsequent link remains usable: cancellation is owned by each call.
	fresh, releaseFresh := rt.LinkOfflineEvidenceOperationContext(t.Context(), true)
	require.NoError(t, fresh.Err())
	releaseFresh()
	require.ErrorIs(t, fresh.Err(), context.Canceled)
	require.NoError(t, t.Context().Err())
}

func TestOfflineEvidenceBoundaryLinkAfterShutdown(t *testing.T) {
	rt := NewAPIRuntime(nil)
	rt.Shutdown()
	require.ErrorIs(t, rt.ServerCtx().Err(), context.Canceled)

	parent, cancelParent := context.WithCancel(t.Context())
	defer cancelParent()
	linked, release := rt.LinkOfflineEvidenceOperationContext(parent, true)
	// Cancellation must be visible on return, not eventually via AfterFunc.
	require.ErrorIs(t, linked.Err(), context.Canceled)
	release()
	release()
	require.NoError(t, parent.Err())

	off, releaseOff := rt.LinkOfflineEvidenceOperationContext(parent, false)
	require.Same(t, parent, off, "opt-out must not inherit server shutdown")
	releaseOff()
	require.NoError(t, off.Err())
	cancelParent()
	require.ErrorIs(t, off.Err(), context.Canceled)
}

func TestOfflineEvidencePinPanicUnblocksShutdownAfterResourceCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := NewTokenStore().(*tokenStore)
		rt := NewAPIRuntime(&APIDeps{TokenStore: store})
		entered := make(chan context.Context, 1)
		failPin := make(chan struct{})
		recovered := make(chan any, 1)
		resourceClosed := make(chan struct{})
		panicValue := &struct{ reason string }{"load interrupted"}
		go func() {
			defer func() { recovered <- recover() }()
			_, _, _ = rt.beginOfflineScrapeEvidenceForFiles(t.Context(), true, 1, func(linked context.Context, _ int) (context.Context, func()) {
				defer close(resourceClosed)
				entered <- linked
				<-failPin
				panic(panicValue)
			})
		}()
		linked := <-entered
		stopped := make(chan struct{})
		go func() { rt.Shutdown(); close(stopped) }()
		synctest.Wait()
		require.ErrorIs(t, linked.Err(), context.Canceled)
		require.Nil(t, rt.TrackServerTask(), "shutdown must close further admission")
		select {
		case <-stopped:
			t.Fatal("shutdown escaped an in-flight pin")
		case <-store.done:
			t.Fatal("dependencies closed before pinning cleanup")
		default:
		}
		close(failPin)
		require.Same(t, panicValue, <-recovered, "cleanup must preserve the original panic")
		synctest.Wait()
		select {
		case <-resourceClosed:
		default:
			t.Fatal("pinning resource was not closed")
		}
		select {
		case <-stopped:
		default:
			t.Fatal("shutdown did not join the failed operation")
		}
		select {
		case <-store.done:
		default:
			t.Fatal("dependencies were not closed after cleanup")
		}
		require.True(t, rt.WaitBackgroundTasks(time.Second))
		require.NoError(t, t.Context().Err())
		rt.Shutdown()
	})
}

type offlineRuntimeRepository struct {
	database.ActressRepositoryInterface
	actressnamesync.Repository
	due func(context.Context) ([]database.ActressSyncJob, error)
}

func (r *offlineRuntimeRepository) DueOfflineNameSyncJobs(ctx context.Context, _ time.Time, _ string, _ int) ([]database.ActressSyncJob, error) {
	return r.due(ctx)
}

func newOfflineRuntime(t *testing.T, cfg *config.Config, repo database.ActressRepositoryInterface) *APIRuntime {
	t.Helper()
	rt := NewAPIRuntime(&APIDeps{Repos: database.Repositories{ContentRepos: database.ContentRepos{ActressRepo: repo}}})
	rt.SetConfig(cfg)
	t.Cleanup(rt.Shutdown)
	return rt
}

func TestOfflineNameSyncRuntimeShutdownJoinsWorkerCleanup(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "not-provisioned")
	synctest.Test(t, func(t *testing.T) {
		started := make(chan context.Context, 1)
		canceled := make(chan struct{})
		release := make(chan struct{})
		var releaseOnce sync.Once
		releaseWorker := func() { releaseOnce.Do(func() { close(release) }) }
		calls := 0
		repo := &offlineRuntimeRepository{due: func(ctx context.Context) ([]database.ActressSyncJob, error) {
			calls++
			started <- ctx
			<-ctx.Done()
			close(canceled)
			<-release
			return nil, ctx.Err()
		}}
		cfg := config.DefaultConfig(nil, nil)
		cfg.Metadata.ActressDatabase.OfflineNameSync.Enabled = true
		cfg.Metadata.ActressDatabase.OfflineNameSync.ArtifactDirectory = missingDir
		rt := newOfflineRuntime(t, cfg, repo)
		store := NewTokenStore().(*tokenStore)
		rt.deps.TokenStore = store
		defer func() { releaseWorker(); rt.Shutdown() }()
		rt.StartOfflineNameSync()
		rt.StartOfflineNameSync()
		synctest.Wait()
		select {
		case ctx := <-started:
			require.Same(t, rt.ServerCtx(), ctx)
		default:
			t.Fatal("server-owned worker did not start asynchronously")
		}
		require.Equal(t, 1, calls, "repeated starts must not duplicate workers")
		stopped := make(chan struct{})
		go func() { rt.Shutdown(); close(stopped) }()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, canceled, "shutdown must cancel the worker")
		select {
		case <-stopped:
			t.Fatal("shutdown returned before worker cleanup")
		default:
		}
		select {
		case <-store.done:
			t.Fatal("dependency closed before worker cleanup")
		default:
		}
		releaseWorker()
		synctest.Wait()
		requireClosedStartupSweepSignal(t, stopped, "shutdown must join worker cleanup")
		requireClosedStartupSweepSignal(t, store.done, "dependency should close after worker cleanup")
	})
}

func TestOfflineNameSyncRuntimeUnavailableAndStopped(t *testing.T) {
	var absent *APIRuntime
	require.Nil(t, absent.OfflineNameSync())
	absent.StartOfflineNameSync()
	for _, deps := range []*APIDeps{nil, {}, {Repos: database.Repositories{ContentRepos: database.ContentRepos{ActressRepo: &offlineRuntimeRepository{}}}}} {
		rt := NewAPIRuntime(deps)
		require.Nil(t, rt.OfflineNameSync())
		rt.StartOfflineNameSync()
		rt.Shutdown()
	}
	cfg := config.DefaultConfig(nil, nil)
	rt := newOfflineRuntime(t, cfg, nil)
	require.Nil(t, rt.OfflineNameSync(), "unrelated repository mocks need not gain sync methods")
	invalid := cfg.Clone()
	invalid.Metadata.ActressDatabase.OfflineNameSync.MaxQueuedJobs = 33
	rt = newOfflineRuntime(t, invalid, &offlineRuntimeRepository{})
	require.Nil(t, rt.OfflineNameSync(), "invalid settings must fail closed")
	rt.StartOfflineNameSync()
	rt = newOfflineRuntime(t, cfg, &offlineRuntimeRepository{})
	rt.Shutdown()
	rt.StartOfflineNameSync()
	require.Nil(t, rt.Runtime, "post-shutdown start must reject admission before constructing runtime state")
	require.Nil(t, rt.OfflineNameSync(), "post-shutdown getter must not construct a fresh service")
}

func TestOfflineNameSyncRuntimeServiceInitFailure(t *testing.T) {
	origNew := newOfflineNameSyncService
	t.Cleanup(func() { newOfflineNameSyncService = origNew })
	newOfflineNameSyncService = func(context.Context, actressnamesync.Repository, actressnamesync.Options) (*actressnamesync.Service, error) {
		return nil, errors.New("synthetic service init failure")
	}

	cfg := config.DefaultConfig(nil, nil)
	rt := newOfflineRuntime(t, cfg, &offlineRuntimeRepository{})
	require.Nil(t, rt.OfflineNameSync())
}
