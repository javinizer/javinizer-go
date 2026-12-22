package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actressnamesync"
	"github.com/javinizer/javinizer-go/internal/api/auth"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/api/token"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/worker"
)

const offlineSyncAPI = "/api/v1/actress-name-sync"

type probeRes struct {
	receipt *database.ActressSyncTask
	code    string
	err     error
}

type offlineSyncRepositoryProbe struct {
	*database.ActressRepository
	beforeDue   func(context.Context)
	afterDue    func()
	beforeApply func(context.Context)
	applied     chan probeRes
	problem     chan probeRes
}

func (p *offlineSyncRepositoryProbe) DueOfflineNameSyncJobs(ctx context.Context, now time.Time, cursor string, limit int) ([]database.ActressSyncJob, error) {
	if p.beforeDue != nil {
		p.beforeDue(ctx)
	}
	jobs, err := p.ActressRepository.DueOfflineNameSyncJobs(ctx, now, cursor, limit)
	if p.afterDue != nil {
		p.afterDue()
	}
	return jobs, err
}

func (p *offlineSyncRepositoryProbe) ApplyOfflineNameSync(ctx context.Context, lease database.ActressSyncLease, snapshot *actresscache.Snapshot, now time.Time) (*database.ActressSyncTask, error) {
	if p.beforeApply != nil {
		p.beforeApply(ctx)
	}
	receipt, err := p.ActressRepository.ApplyOfflineNameSync(ctx, lease, snapshot, now)
	select {
	case p.applied <- probeRes{receipt: receipt, err: err}:
	default:
	}
	return receipt, err
}

func (p *offlineSyncRepositoryProbe) RecordOfflineNameSyncJobProblem(ctx context.Context, id, code string, now time.Time) error {
	err := p.ActressRepository.RecordOfflineNameSyncJobProblem(ctx, id, code, now)
	select {
	case p.problem <- probeRes{code: code, err: err}:
	default:
	}
	return err
}

type offlineSyncFixture struct {
	root, artifactDir, digest, ownerToken, otherToken string
	sourceKeys                                        []string
}

func newOfflineSyncFixture(t *testing.T) *offlineSyncFixture {
	t.Helper()
	f := &offlineSyncFixture{root: t.TempDir()}
	f.artifactDir = filepath.Join(f.root, "artifacts")
	require.NoError(t, os.Mkdir(f.artifactDir, 0o700))
	limits := offline.DefaultLimits()
	dump := "COPY public.derived_actress (id, name_kanji, name_romaji) FROM stdin;\nr18-only-900\t新しい名前\tUntrusted source alias\nr18-only-901\t別の新しい名前\tOther source alias\n\\.\n"
	snap, receipt, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/fixture-dump.sql", ParserRevision: "api-integration-fixture-v1", ObservedAt: time.Now().UTC().Add(-time.Minute)}, limits.Source)
	require.NoError(t, err)
	f.digest = snap.Digest()
	for _, sid := range []string{"r18-only-900", "r18-only-901"} {
		k, err := actresscache.SourceKey("r18dev", sid)
		require.NoError(t, err)
		f.sourceKeys = append(f.sourceKeys, k)
	}
	store, err := artifactstore.Open(f.artifactDir, limits.Store)
	require.NoError(t, err)
	defer func() { require.NoError(t, store.Close()) }()
	result, err := store.Publish(t.Context(), bytes.NewReader(snap.Bytes()), receipt)
	if runtime.GOOS == "windows" {
		require.Error(t, err)
		data, err := json.Marshal(artifactstore.Manifest{Version: 1, Scope: "supplied-file-only", ArtifactSHA256: f.digest, ArtifactBytes: int64(len(snap.Bytes())), Source: receipt})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(f.artifactDir, f.digest+".ndjson"), snap.Bytes(), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(f.artifactDir, "current.json"), append(data, '\n'), 0o600))
	} else {
		require.NoError(t, err)
		require.True(t, result.Published && result.FilesSynced && result.DirectorySynced)
	}
	view, err := store.Load(t.Context())
	require.NoError(t, err)
	require.Equal(t, f.digest, view.Snapshot.Digest())
	return f
}

type offlineSyncServer struct {
	db        *database.DB
	rt        *core.APIRuntime
	router    http.Handler
	auth      *auth.AuthManager
	probe     *offlineSyncRepositoryProbe
	closeOnce sync.Once
}

func (f *offlineSyncFixture) open(t *testing.T, configure func(*offlineSyncRepositoryProbe)) *offlineSyncServer {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(f.root, "names.db") + "?_journal_mode=WAL&_busy_timeout=10000", LogLevel: "silent"})
	require.NoError(t, err)
	s := &offlineSyncServer{db: db}
	t.Cleanup(func() { s.close(t) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	repos := db.Repositories()
	cf := filepath.Join(f.root, "config.yaml")
	mgr, err := auth.NewAuthManager(cf, time.Hour, func(string) (string, bool) { return "", false })
	require.NoError(t, err)
	if !mgr.IsInitialized() {
		require.NoError(t, mgr.Setup("offline-sync-owner", "disposable-test-password"))
	}
	mgr.SetApiTokenRepo(repos.ApiTokenRepo)
	s.auth = mgr
	if f.ownerToken == "" {
		for _, p := range []struct {
			id  string
			dst *string
		}{{"offline-sync-owner", &f.ownerToken}, {"offline-sync-other", &f.otherToken}} {
			full, prefix, err := token.GenerateToken()
			require.NoError(t, err)
			require.NoError(t, repos.ApiTokenRepo.Create(t.Context(), &models.ApiToken{ID: p.id, Name: p.id, TokenHash: token.HashToken(full), TokenPrefix: prefix}))
			*p.dst = full
		}
	}
	s.probe = &offlineSyncRepositoryProbe{ActressRepository: database.NewActressRepository(db), applied: make(chan probeRes, 16), problem: make(chan probeRes, 16)}
	if configure != nil {
		configure(s.probe)
	}
	repos.ActressRepo = s.probe
	cfg := config.DefaultConfig(nil, nil)
	cfg.Logging.Level, cfg.Metadata.ActressDatabase.Enabled = "error", true
	cfg.Metadata.ActressDatabase.OfflineNameSync = config.OfflineNameSyncConfig{Enabled: true, ArtifactDirectory: f.artifactDir, MaxAgeHours: 24, MaxQueuedJobs: 4, MaxQueuedTasks: 16}
	s.rt = core.NewAPIRuntime(&core.APIDeps{
		CoreDeps:   &commandutil.CoreDeps{DB: db, ScraperRegistry: scraperutil.NewScraperRegistry()},
		ConfigFile: cf, Repos: repos, Auth: mgr,
		JobStore: worker.NewJobStore(repos.JobRepo, repos.BatchFileOpRepo, repos.MovieRepo, t.TempDir(), nil, nil),
	})
	s.rt.SetConfig(cfg)
	s.router = NewServer(s.rt)
	require.NotNil(t, s.rt.OfflineNameSync())
	awaitOfflineSync(t, s.rt.OfflineNameSync().Ready(), "initial read")
	return s
}

func (s *offlineSyncServer) close(t *testing.T) {
	t.Helper()
	s.closeOnce.Do(func() {
		if s.rt != nil {
			testkit.CleanupServerHub(t, s.rt)
		}
		require.NoError(t, s.db.Close())
	})
}

func awaitOfflineSync[T any](t *testing.T, ch <-chan T, desc string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", desc)
		var z T
		return z
	}
}

func (s *offlineSyncServer) request(t *testing.T, method, path, bearer, body string, change ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "http://sync.test"+offlineSyncAPI+path, strings.NewReader(body))
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://sync.test")
		req.Header.Set("X-Requested-With", "javinizer-offline-name-sync")
	}
	for _, fn := range change {
		fn(req)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, req)
	return w
}

func decodeOfflineSync[T any](t *testing.T, w *httptest.ResponseRecorder, status int) T {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	var out T
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out), w.Body.String())
	return out
}

func (s *offlineSyncServer) actor(t *testing.T, id int, name string) models.Actress {
	t.Helper()
	a := models.Actress{DMMID: id, FirstName: fmt.Sprintf("Managed%d", id), LastName: "Actor", JapaneseName: name, Aliases: "Keep local metadata", ThumbURL: "https://example.invalid/keep.jpg"}
	require.NoError(t, s.probe.ImportUpsert(t.Context(), &a))
	st, err := s.probe.FindByID(t.Context(), a.ID)
	require.NoError(t, err)
	return *st
}

func (s *offlineSyncServer) review(t *testing.T, bearer string, actorID uint, sourceKey string) actressnamesync.Review {
	t.Helper()
	return decodeOfflineSync[actressnamesync.Review](t, s.request(t, "POST", "/reviews", bearer, fmt.Sprintf(`{"choices":[{"actress_id":%d,"source_key":%q}]}`, actorID, sourceKey)), 201)
}

func confirmBody(id string) string { return fmt.Sprintf(`{"review_id":%q,"confirmed":true}`, id) }

func assertOfflineSyncRows(t *testing.T, db *database.DB, jobs, tasks, bindings int64) {
	t.Helper()
	for tbl, want := range map[string]int64{"actress_sync_jobs": jobs, "actress_sync_tasks": tasks, "actress_sync_bindings": bindings} {
		var n int64
		require.NoError(t, db.Table(tbl).Count(&n).Error)
		require.Equal(t, want, n, tbl)
	}
}

func TestOfflineNameSyncAPIAuthenticatedConfirmAndRestart(t *testing.T) {
	f := newOfflineSyncFixture(t)
	s := f.open(t, nil)
	actor, other := s.actor(t, 7, "旧名"), s.actor(t, 8, "別の旧名")
	require.NoError(t, s.db.Create(&models.Movie{ContentID: "sync-api-film", ID: "sync-api-film", Title: "Fixture", RenderGeneration: 9}).Error)
	credit := models.MovieCredit{MovieContentID: "sync-api-film", ActressID: actor.ID, CreditedName: "Original reported name", CreditedJapaneseName: "Original reported Japanese", Source: "dmm", Origin: string(models.CreditOriginScrape), UserOverride: true, OverrideName: "Manual display", Suppressed: true}
	require.NoError(t, s.db.Create(&credit).Error)
	require.NoError(t, s.db.Create(&models.ActressTranslation{ActressID: actor.ID, Language: "en", DisplayName: "Stale translation"}).Error)

	status := decodeOfflineSync[actressnamesync.SourceInfo](t, s.request(t, "GET", "/status", f.ownerToken, ""), 200)
	require.True(t, status.Enabled && status.Available && status.RestartRequiredForConfigChanges)
	require.Equal(t, f.digest, status.ArtifactDigest)
	sid, err := s.auth.Login("offline-sync-owner", "disposable-test-password", false)
	require.NoError(t, err)
	decodeOfflineSync[actressnamesync.SourceInfo](t, s.request(t, "GET", "/status", "", "", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "javinizer_session", Value: sid}) }), 200)
	require.Equal(t, 401, s.request(t, "GET", "/status?session="+sid, "", "").Code)
	sources := decodeOfflineSync[actressnamesync.SourcePage](t, s.request(t, "GET", "/sources?q=r18-only-900&limit=1", f.ownerToken, ""), 200)
	require.Len(t, sources.Items, 1)
	require.Equal(t, f.sourceKeys[0], sources.Items[0].SourceKey)
	require.Equal(t, "新しい名前", sources.Items[0].JapaneseName)

	review := s.review(t, f.ownerToken, actor.ID, sources.Items[0].SourceKey)
	abandoned := s.review(t, f.ownerToken, other.ID, f.sourceKeys[1])
	require.Equal(t, "新しい名前", review.Proposals[0].AfterName)
	assertOfflineSyncRows(t, s.db, 0, 0, 0)

	for _, p := range []string{"/status", "/sources", "/jobs"} {
		require.Equal(t, 401, s.request(t, "GET", p, "", "").Code)
	}
	cb := confirmBody(review.ReviewID)
	require.Equal(t, 401, s.request(t, "POST", "/jobs", "", cb).Code)
	require.Equal(t, 403, s.request(t, "POST", "/jobs", f.ownerToken, cb, func(r *http.Request) { r.Header.Set("Origin", "https://attacker.invalid") }).Code)
	require.Equal(t, 403, s.request(t, "POST", "/jobs", f.ownerToken, cb, func(r *http.Request) { r.Header.Del("X-Requested-With") }).Code)
	require.Equal(t, 403, s.request(t, "POST", "/jobs", f.otherToken, cb).Code)
	for _, b := range []string{
		fmt.Sprintf(`{"review_id":%q,"confirmed":false}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":true,"after_name":"Injected"}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":true,"artifact_directory":"/tmp/client-selected"}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":true,"principal":"token:offline-sync-owner"}`, review.ReviewID),
		fmt.Sprintf(`{"review_id":%q,"confirmed":false,"confirmed":true}`, review.ReviewID),
	} {
		require.Equal(t, 400, s.request(t, "POST", "/jobs", f.ownerToken, b).Code)
	}

	job := decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, cb), 202)
	applied := awaitOfflineSync(t, s.probe.applied, "committed worker result")
	require.NoError(t, applied.err)
	require.Equal(t, "applied", applied.receipt.Status)
	assertOfflineSyncRows(t, s.db, 1, 1, 1)
	after, err := s.probe.FindByID(t.Context(), actor.ID)
	require.NoError(t, err)
	require.Equal(t, "新しい名前", after.JapaneseName)
	require.Equal(t, actor.ThumbURL, after.ThumbURL)
	var afterCredit models.MovieCredit
	require.NoError(t, s.db.First(&afterCredit, credit.ID).Error)
	require.Equal(t, credit, afterCredit)
	var trCnt, alCnt int64
	require.NoError(t, s.db.Model(&models.ActressTranslation{}).Where("actress_id = ?", actor.ID).Count(&trCnt).Error)
	require.NoError(t, s.db.Model(&models.ActressAlias{}).Where("alias_name = ?", "Untrusted source alias").Count(&alCnt).Error)
	require.Zero(t, trCnt+alCnt)

	jp := "/jobs/" + job.ID
	require.Equal(t, "completed", decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "GET", jp, f.ownerToken, ""), 200).Status)
	taskResp := s.request(t, "GET", jp+"/tasks?limit=1", f.ownerToken, "")
	tasks := decodeOfflineSync[actressnamesync.TaskPage](t, taskResp, 200)
	require.Len(t, tasks.Items, 1)
	require.Equal(t, "applied", tasks.Items[0].Status)
	for _, priv := range []string{"actor_token", "lease_owner", "lease_generation", "request_key", f.artifactDir} {
		require.NotContains(t, taskResp.Body.String(), priv)
	}
	require.Len(t, decodeOfflineSync[actressnamesync.JobPage](t, s.request(t, "GET", "/jobs?limit=2", f.ownerToken, ""), 200).Items, 1)
	storedTok, err := s.db.Repositories().ApiTokenRepo.FindByID(t.Context(), "offline-sync-owner")
	require.NoError(t, err)
	require.NotNil(t, storedTok.LastUsedAt)

	s.close(t)
	reopened := f.open(t, nil)
	require.Equal(t, job.ID, decodeOfflineSync[actressnamesync.JobView](t, reopened.request(t, "POST", "/jobs", f.ownerToken, cb), 202).ID)
	require.Equal(t, tasks.Items, decodeOfflineSync[actressnamesync.TaskPage](t, reopened.request(t, "GET", jp+"/tasks", f.ownerToken, ""), 200).Items)
	require.Equal(t, 410, reopened.request(t, "POST", "/jobs", f.ownerToken, confirmBody(abandoned.ReviewID)).Code)
	require.Equal(t, 410, reopened.request(t, "POST", "/jobs", f.otherToken, cb).Code)
	assertOfflineSyncRows(t, reopened.db, 1, 1, 1)
}

func TestOfflineNameSyncAPICancelShutdownAndMissingSnapshot(t *testing.T) {
	t.Run("cancel fences real worker", func(t *testing.T) {
		f := newOfflineSyncFixture(t)
		entered, release := make(chan struct{}), make(chan struct{})
		var once, relOnce sync.Once
		s := f.open(t, func(p *offlineSyncRepositoryProbe) {
			p.beforeApply = func(ctx context.Context) {
				once.Do(func() { close(entered) })
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
		})
		t.Cleanup(func() { relOnce.Do(func() { close(release) }) })
		review := s.review(t, f.ownerToken, s.actor(t, 21, "取消前の名前").ID, f.sourceKeys[0])
		job := decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, confirmBody(review.ReviewID)), 202)
		awaitOfflineSync(t, entered, "lease")
		jp := "/jobs/" + job.ID
		require.Equal(t, "running", decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "GET", jp, f.ownerToken, ""), 200).Status)
		require.Equal(t, 400, s.request(t, "POST", jp+"/cancel", f.ownerToken, `{"confirmed":false}`).Code)
		require.True(t, decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "POST", jp+"/cancel", f.ownerToken, `{"confirmed":true}`), 200).Cancelled)
		relOnce.Do(func() { close(release) })
		require.ErrorIs(t, awaitOfflineSync(t, s.probe.applied, "fenced apply").err, database.ErrActressSyncLease)
		tasks := decodeOfflineSync[actressnamesync.TaskPage](t, s.request(t, "GET", jp+"/tasks", f.ownerToken, ""), 200)
		require.Equal(t, "cancelled", tasks.Items[0].Status)
		require.Equal(t, "job_cancelled", tasks.Items[0].Reason)
	})

	t.Run("shutdown joins and missing snapshot stays cancelable", func(t *testing.T) {
		f := newOfflineSyncFixture(t)
		entered, cancelled, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once, relOnce sync.Once
		s := f.open(t, func(p *offlineSyncRepositoryProbe) {
			p.beforeDue = func(ctx context.Context) {
				once.Do(func() { close(entered); <-ctx.Done(); close(cancelled); <-release })
			}
			p.afterDue = func() { close(returned) }
		})
		t.Cleanup(func() { relOnce.Do(func() { close(release) }) })
		awaitOfflineSync(t, entered, "initial due")
		review := s.review(t, f.ownerToken, s.actor(t, 31, "失われた証拠の旧名").ID, f.sourceKeys[0])
		job := decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, confirmBody(review.ReviewID)), 202)
		done := make(chan struct{})
		go func() { s.rt.Shutdown(); close(done) }()
		awaitOfflineSync(t, cancelled, "cancellation")
		relOnce.Do(func() { close(release) })
		awaitOfflineSync(t, done, "shutdown join")
		<-returned
		s.close(t)
		require.NoError(t, os.Remove(filepath.Join(f.artifactDir, f.digest+".ndjson")))
		reopened := f.open(t, nil)
		prob := awaitOfflineSync(t, reopened.probe.problem, "missing snapshot problem")
		require.NoError(t, prob.err)
		require.Equal(t, database.ActressSyncProblemSnapshotMissing, prob.code)
		stResp := reopened.request(t, "GET", "/status", f.ownerToken, "")
		st := decodeOfflineSync[actressnamesync.SourceInfo](t, stResp, 200)
		require.True(t, st.Enabled && !st.Available)
		require.Equal(t, "snapshot_unavailable", st.Code)
		require.NotContains(t, stResp.Body.String(), f.artifactDir)
		require.Equal(t, 503, reopened.request(t, "GET", "/sources", f.ownerToken, "").Code)
		jp := "/jobs/" + job.ID
		require.Equal(t, "blocked", decodeOfflineSync[actressnamesync.JobView](t, reopened.request(t, "GET", jp, f.ownerToken, ""), 200).Status)
		require.Equal(t, database.ActressSyncProblemSnapshotMissing, decodeOfflineSync[actressnamesync.TaskPage](t, reopened.request(t, "GET", jp+"/tasks", f.ownerToken, ""), 200).Items[0].ProblemCode)
		require.True(t, decodeOfflineSync[actressnamesync.JobView](t, reopened.request(t, "POST", jp+"/cancel", f.ownerToken, `{"confirmed":true}`), 200).Cancelled)
		assertOfflineSyncRows(t, reopened.db, 1, 1, 1)
	})
}

func TestOfflineNameSyncExplicitReloadKeepsUnconfirmedConsentForSameDigest(t *testing.T) {
	f := newOfflineSyncFixture(t)
	s := f.open(t, nil)
	review := s.review(t, f.ownerToken, s.actor(t, 8123, "旧名").ID, f.sourceKeys[0])
	cfg := s.rt.Snapshot().Config().Clone()
	cfg.Metadata.ActressDatabase.OfflineNameSync = config.OfflineNameSyncConfig{Enabled: false, ArtifactDirectory: filepath.Join(t.TempDir(), "different"), MaxAgeHours: 240, MaxQueuedJobs: 1, MaxQueuedTasks: 1}
	s.rt.ReplaceReloadable(cfg, s.rt.Snapshot().Registry())
	info := decodeOfflineSync[actressnamesync.SourceInfo](t, s.request(t, "POST", "/sources/reload", f.ownerToken, `{}`), 200)
	require.Equal(t, f.digest, info.ArtifactDigest)
	require.True(t, info.Enabled && info.Available && info.RestartRequiredForConfigChanges)
	require.Equal(t, int64(24*60*60), info.MaxAgeSeconds)
	assertOfflineSyncRows(t, s.db, 0, 0, 0)
	require.Equal(t, f.digest, decodeOfflineSync[actressnamesync.SourcePage](t, s.request(t, "GET", "/sources?artifact_digest="+f.digest, f.ownerToken, ""), 200).ArtifactDigest)
	require.Equal(t, f.digest, decodeOfflineSync[actressnamesync.JobView](t, s.request(t, "POST", "/jobs", f.ownerToken, confirmBody(review.ReviewID)), 202).SnapshotDigest)
}
