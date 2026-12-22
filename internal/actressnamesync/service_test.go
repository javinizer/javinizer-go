package actressnamesync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/offline"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

const fixturePrincipal = "api-token:verified-fixture-owner"

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T { t.Helper(); require.NoError(t, err); return v }
}
func errOf[T any](_ T, err error) error { return err }

type serviceFixture struct {
	db                     *database.DB
	repo                   *database.ActressRepository
	dbPath, directory, key string
	now                    time.Time
	snapshot               *actresscache.Snapshot
	actor                  models.Actress
}

func newServiceFixture(t *testing.T) *serviceFixture {
	f := &serviceFixture{dbPath: filepath.Join(t.TempDir(), "offline-names.db"), directory: t.TempDir(), now: time.Date(2026, 10, 25, 2, 0, 0, 0, time.UTC)}
	f.openDB(t)
	f.actor = models.Actress{DMMID: 7, FirstName: "Managed", LastName: "Actor", JapaneseName: "旧名", Aliases: "Keep metadata", ThumbURL: "https://example.invalid/keep.jpg"}
	require.NoError(t, f.repo.ImportUpsert(t.Context(), &f.actor))
	f.key = must(actresscache.SourceKey("r18dev", "r18-only-900"))(t)
	f.snapshot = f.publish(t, "新名")
	return f
}
func (f *serviceFixture) openDB(t *testing.T) {
	db := must(database.New(&database.Config{Type: "sqlite", DSN: f.dbPath, LogLevel: "silent"}))(t)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	f.db, f.repo = db, database.NewActressRepository(db)
}
func (f *serviceFixture) reopen(t *testing.T) { require.NoError(t, f.db.Close()); f.openDB(t) }
func (f *serviceFixture) publish(t *testing.T, jp string) *actresscache.Snapshot {
	dump := "COPY public.derived_actress (id, name_kanji, name_romaji) FROM stdin;\nr18-only-900\t" + jp + "\tUntrusted\nr18-only-901\t別新名\tOther\n\\.\n"
	lim := offline.DefaultLimits()
	snap, rec, err := r18dump.Convert(t.Context(), strings.NewReader(dump), actresscache.Provenance{SourceURL: "https://example.invalid/offline-dump", ParserRevision: "v1", ObservedAt: f.now}, lim.Source)
	require.NoError(t, err)
	store := must(artifactstore.Open(f.directory, lim.Store))(t)
	defer func() { require.NoError(t, store.Close()) }()
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		require.True(t, must(store.Publish(t.Context(), bytes.NewReader(snap.Bytes()), rec))(t).Published)
	} else {
		if prev, err := os.ReadFile(filepath.Join(f.directory, "current.json")); err == nil {
			require.NoError(t, os.WriteFile(filepath.Join(f.directory, "previous.json"), prev, 0600))
		}
		data := must(json.Marshal(artifactstore.Manifest{Version: 1, Scope: "supplied-file-only", ArtifactSHA256: snap.Digest(), ArtifactBytes: int64(len(snap.Bytes())), Source: rec}))(t)
		require.NoError(t, os.WriteFile(filepath.Join(f.directory, snap.Digest()+".ndjson"), snap.Bytes(), 0600))
		require.NoError(t, os.WriteFile(filepath.Join(f.directory, "current.json"), append(data, '\n'), 0600))
	}
	return must(store.Load(t.Context()))(t).Snapshot
}
func (f *serviceFixture) service(t *testing.T, repo Repository, options ...Options) (*Service, context.CancelFunc) {
	opts := Options{Enabled: true, ArtifactDirectory: f.directory, MaxAge: time.Hour}
	if len(options) != 0 {
		opts = options[0]
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	s := must(New(ctx, repo, opts))(t)
	fixed := f.now
	s.now = func() time.Time { return fixed }
	return s, cancel
}
func (f *serviceFixture) init(t *testing.T, repo Repository, opts ...Options) (*Service, context.CancelFunc) {
	s, c := f.service(t, repo, opts...)
	s.initialize()
	return s, c
}
func (f *serviceFixture) review(t *testing.T, s *Service) *Review {
	return must(s.Review(t.Context(), fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}}))(t)
}
func (f *serviceFixture) confirm(t *testing.T, s *Service) (*Review, *JobView) {
	r := f.review(t, s)
	return r, must(s.Confirm(t.Context(), fixturePrincipal, r.ReviewID, true))(t)
}
func awaitServiceSignal[T any](t *testing.T, signal <-chan T) T {
	select {
	case v := <-signal:
		return v
	case <-time.After(15 * time.Second):
		t.Fatal("timeout")
		var z T
		return z
	}
}
func startService(t *testing.T, s *Service, cancel context.CancelFunc) func() {
	done := make(chan struct{})
	go func() { s.Run(); close(done) }()
	var once sync.Once
	stop := func() { once.Do(func() { cancel(); awaitServiceSignal(t, done) }) }
	t.Cleanup(stop)
	awaitServiceSignal(t, s.Ready())
	return stop
}
func requireServiceCounts(t *testing.T, db *database.DB, wantJobs, wantTasks int64) {
	var jobs, tasks int64
	require.NoError(t, db.Model(&database.ActressSyncJob{}).Count(&jobs).Error)
	require.NoError(t, db.Model(&database.ActressSyncTask{}).Count(&tasks).Error)
	require.Equal(t, wantJobs, jobs)
	require.Equal(t, wantTasks, tasks)
}

type applyResult struct {
	task *database.ActressSyncTask
	err  error
}
type observedApplyRepository struct {
	Repository
	applied chan applyResult
}

func (r *observedApplyRepository) ApplyOfflineNameSync(ctx context.Context, l database.ActressSyncLease, s *actresscache.Snapshot, now time.Time) (*database.ActressSyncTask, error) {
	task, err := r.Repository.ApplyOfflineNameSync(ctx, l, s, now)
	r.applied <- applyResult{task, err}
	return task, err
}

type blockedReviewRepository struct {
	Repository
	entered, release chan struct{}
}

func (r *blockedReviewRepository) ReviewOfflineNameSync(ctx context.Context, c []database.ActressSyncChoice, s *actresscache.Snapshot, o actresssync.Options) (*database.ActressSyncReview, error) {
	r.entered <- struct{}{}
	select {
	case <-r.release:
		return r.Repository.ReviewOfflineNameSync(ctx, c, s, o)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type hookRepo struct {
	Repository
	onByKey  func(context.Context, string) (*database.ActressSyncJob, error)
	onJob    func(context.Context, string) (*database.ActressSyncJob, error)
	onReview func(context.Context, []database.ActressSyncChoice, *actresscache.Snapshot, actresssync.Options) (*database.ActressSyncReview, error)
	onDue    func(context.Context, time.Time, string, int) ([]database.ActressSyncJob, error)
	onClaim  func(context.Context, string, string, time.Time, time.Duration) (*database.ActressSyncLease, error)
	onApply  func(context.Context, database.ActressSyncLease, *actresscache.Snapshot, time.Time) (*database.ActressSyncTask, error)
}

func (h *hookRepo) OfflineNameSyncJobByRequestKey(ctx context.Context, k string) (*database.ActressSyncJob, error) {
	if h.onByKey != nil {
		return h.onByKey(ctx, k)
	}
	return h.Repository.OfflineNameSyncJobByRequestKey(ctx, k)
}
func (h *hookRepo) OfflineNameSyncJob(ctx context.Context, id string) (*database.ActressSyncJob, error) {
	if h.onJob != nil {
		return h.onJob(ctx, id)
	}
	return h.Repository.OfflineNameSyncJob(ctx, id)
}
func (h *hookRepo) ReviewOfflineNameSync(ctx context.Context, c []database.ActressSyncChoice, s *actresscache.Snapshot, o actresssync.Options) (*database.ActressSyncReview, error) {
	if h.onReview != nil {
		return h.onReview(ctx, c, s, o)
	}
	return h.Repository.ReviewOfflineNameSync(ctx, c, s, o)
}
func (h *hookRepo) DueOfflineNameSyncJobs(ctx context.Context, now time.Time, cursor string, limit int) ([]database.ActressSyncJob, error) {
	if h.onDue != nil {
		return h.onDue(ctx, now, cursor, limit)
	}
	return h.Repository.DueOfflineNameSyncJobs(ctx, now, cursor, limit)
}
func (h *hookRepo) ClaimOfflineNameSync(ctx context.Context, id, owner string, now time.Time, d time.Duration) (*database.ActressSyncLease, error) {
	if h.onClaim != nil {
		return h.onClaim(ctx, id, owner, now, d)
	}
	return h.Repository.ClaimOfflineNameSync(ctx, id, owner, now, d)
}
func (h *hookRepo) ApplyOfflineNameSync(ctx context.Context, l database.ActressSyncLease, s *actresscache.Snapshot, now time.Time) (*database.ActressSyncTask, error) {
	if h.onApply != nil {
		return h.onApply(ctx, l, s, now)
	}
	return h.Repository.ApplyOfflineNameSync(ctx, l, s, now)
}

type readPauseCtx struct {
	context.Context
	errCalls, doneCalls     atomic.Int32
	pauseErrAt, pauseDoneAt int32
	reached, release        chan struct{}
}

func (c *readPauseCtx) pause(n *atomic.Int32, at int32) {
	if n.Add(1) == at {
		close(c.reached)
		<-c.release
	}
}
func (c *readPauseCtx) Err() error { c.pause(&c.errCalls, c.pauseErrAt); return c.Context.Err() }
func (c *readPauseCtx) Done() <-chan struct{} {
	c.pause(&c.doneCalls, c.pauseDoneAt)
	return c.Context.Done()
}

func TestServiceEndToEndAndBoundaries(t *testing.T) {
	ctx, sentinel := t.Context(), errors.New("boom")
	isErr := func(err, want error) { t.Helper(); require.ErrorIs(t, err, want) }
	f := newServiceFixture(t)
	s, _ := f.init(t, f.repo)
	require.True(t, must(s.Info(ctx))(t).Available)
	require.Len(t, must(s.Sources(ctx, "r18-only-900", 0, 1))(t).Items, 1)
	require.NoError(t, f.db.Create(&models.Movie{ContentID: "film", ID: "film", Title: "Fixture"}).Error)
	require.NoError(t, f.db.Create(&models.MovieCredit{MovieContentID: "film", ActressID: f.actor.ID, CreditedName: "Old", Source: "dmm", Origin: string(models.CreditOriginScrape)}).Error)
	require.NoError(t, f.db.Create(&models.ActressTranslation{ActressID: f.actor.ID, Language: "en", DisplayName: "Old"}).Error)
	review, unconfirmed := f.review(t, s), f.review(t, s)
	isErr(errOf(s.Confirm(ctx, fixturePrincipal, review.ReviewID, false)), ErrInvalid)
	isErr(errOf(s.Confirm(ctx, "api-token:other", review.ReviewID, true)), ErrPrincipal)
	isErr(errOf(s.Confirm(ctx, fixturePrincipal, strings.Repeat("0", 64), true)), ErrReviewExpired)
	job := must(s.Confirm(ctx, fixturePrincipal, review.ReviewID, true))(t)
	f.reopen(t)
	obs := &observedApplyRepository{Repository: f.repo, applied: make(chan applyResult, 1)}
	restarted, cancel := f.service(t, obs)
	stop := startService(t, restarted, cancel)
	require.NoError(t, awaitServiceSignal(t, obs.applied).err)
	stop()
	f.reopen(t)
	reader, _ := f.init(t, f.repo, Options{Enabled: false})
	require.Equal(t, job.ID, must(reader.Confirm(ctx, fixturePrincipal, review.ReviewID, true))(t).ID)
	isErr(errOf(reader.Confirm(ctx, "api-token:other", review.ReviewID, true)), ErrReviewExpired)
	isErr(errOf(reader.Confirm(ctx, fixturePrincipal, unconfirmed.ReviewID, true)), ErrReviewExpired)
	require.Equal(t, "新名", must(reader.Tasks(ctx, job.ID, 0, 1))(t).Items[0].AfterName)

	missingJob, choices := "name-"+strings.Repeat("0", 64), []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: f.key}}
	for _, e := range []error{
		errOf(New(nil, f.repo, Options{})), errOf(New(ctx, nil, Options{})), errOf(New(ctx, f.repo, Options{MaxAge: -time.Hour})),
		errOf(New(ctx, f.repo, Options{MaxAge: time.Hour - time.Nanosecond})), errOf(New(ctx, f.repo, Options{MaxAge: 8760*time.Hour + time.Nanosecond})),
		errOf(New(ctx, f.repo, Options{QueueLimits: database.ActressSyncQueueLimits{MaxQueuedJobs: -1}})), errOf(New(ctx, f.repo, Options{QueueLimits: database.ActressSyncQueueLimits{MaxQueuedJobs: database.MaxActressSyncQueuedJobs + 1}})),
		errOf(New(ctx, f.repo, Options{QueueLimits: database.ActressSyncQueueLimits{MaxQueuedTasks: -1}})), errOf(New(ctx, f.repo, Options{QueueLimits: database.ActressSyncQueueLimits{MaxQueuedTasks: database.MaxActressSyncQueuedTasks + 1}})),
		errOf(New(ctx, f.repo, Options{Enabled: true})), errOf(New(ctx, f.repo, Options{Enabled: true, ArtifactDirectory: "relative"})), errOf(New(ctx, f.repo, Options{Enabled: true, ArtifactDirectory: f.directory + string(filepath.Separator) + ".." + string(filepath.Separator) + "x"})),
	} {
		isErr(e, ErrInvalid)
	}
	require.Equal(t, "starting", must(must(New(ctx, f.repo, Options{Enabled: true, ArtifactDirectory: filepath.Join(f.directory, "absent")}))(t).Info(ctx))(t).Code)
	sd, _ := f.service(t, f.repo, Options{})
	sd.Run()
	awaitServiceSignal(t, sd.Ready())
	require.Equal(t, "disabled", must(sd.Info(ctx))(t).Code)
	isErr(errOf(sd.Sources(ctx, "", 0, 1)), ErrDisabled)
	isErr(errOf(sd.Review(ctx, fixturePrincipal, choices)), ErrDisabled)
	for _, dir := range []string{filepath.Join(f.directory, "missing"), t.TempDir()} {
		su, _ := f.init(t, f.repo, Options{Enabled: true, ArtifactDirectory: dir})
		require.Equal(t, "snapshot_unavailable", must(su.Info(ctx))(t).Code)
		isErr(errOf(su.Sources(ctx, "", 0, 1)), ErrUnavailable)
		isErr(errOf(su.Review(ctx, fixturePrincipal, choices)), ErrUnavailable)
	}
	sc, stopC := f.init(t, f.repo)
	calls := []func(context.Context) error{
		func(c context.Context) error { return errOf(sc.Info(c)) }, func(c context.Context) error { return errOf(sc.Sources(c, "", 0, 1)) },
		func(c context.Context) error { return errOf(sc.Review(c, fixturePrincipal, choices)) }, func(c context.Context) error {
			return errOf(sc.Confirm(c, fixturePrincipal, strings.Repeat("0", 64), true))
		},
		func(c context.Context) error { return errOf(sc.Job(c, missingJob)) }, func(c context.Context) error { return errOf(sc.Tasks(c, missingJob, 0, 1)) },
		func(c context.Context) error { return errOf(sc.ListJobs(c, "", 1)) }, func(c context.Context) error { return errOf(sc.Cancel(c, missingJob)) },
	}
	cctx, cc := context.WithCancel(ctx)
	cc()
	for _, fn := range calls {
		isErr(fn(cctx), context.Canceled)
	}
	stopC()
	for _, fn := range calls {
		isErr(fn(context.Background()), ErrStopping)
	}
	s2, _ := f.init(t, f.repo)
	for _, id := range []string{"", "../current.json", "name-" + strings.Repeat("a", 63), "name-" + strings.Repeat("A", 64), "other" + strings.Repeat("a", 64)} {
		isErr(errOf(s2.Job(ctx, id)), ErrInvalid)
		isErr(errOf(s2.Tasks(ctx, id, 0, 1)), ErrInvalid)
		isErr(errOf(s2.Cancel(ctx, id)), ErrInvalid)
		if id != "" {
			isErr(errOf(s2.ListJobs(ctx, id, 1)), ErrInvalid)
		}
	}
	for _, b := range [][2]int{{-1, 1}, {0, 0}, {0, 101}} {
		isErr(errOf(s2.Tasks(ctx, missingJob, b[0], b[1])), ErrInvalid)
		isErr(errOf(s2.Sources(ctx, "", b[0], b[1])), ErrInvalid)
	}
	for _, lim := range []int{-1, 0, database.MaxActressSyncHistoryJobs + 1} {
		isErr(errOf(s2.ListJobs(ctx, "", lim)), ErrInvalid)
	}
	for _, e := range []error{errOf(s2.Job(ctx, missingJob)), errOf(s2.Tasks(ctx, missingJob, 0, 1)), errOf(s2.Cancel(ctx, missingJob)), errOf(s2.ListJobs(ctx, missingJob, 1))} {
		isErr(e, gorm.ErrRecordNotFound)
	}
	require.Nil(t, must(s2.Sources(ctx, "", *must(s2.Sources(ctx, "", 0, 1))(t).NextOffset, 1))(t).NextOffset)
	for _, e := range []error{
		errOf(s2.Sources(ctx, "", 3, 1)), errOf(s2.Sources(ctx, strings.Repeat("x", 129), 0, 1)), errOf(s2.Sources(ctx, string([]byte{0xff}), 0, 1)),
		errOf(s2.Review(ctx, "", choices)), errOf(s2.Review(ctx, "not\na", choices)), errOf(s2.Review(ctx, strings.Repeat("x", 257), choices)),
		errOf(s2.Review(ctx, fixturePrincipal, nil)), errOf(s2.Review(ctx, fixturePrincipal, []database.ActressSyncChoice{{ActressID: 0, SourceKey: f.key}})),
		errOf(s2.Review(ctx, fixturePrincipal, []database.ActressSyncChoice{{ActressID: f.actor.ID, SourceKey: ""}})),
		errOf(s2.Review(ctx, fixturePrincipal, []database.ActressSyncChoice{choices[0], choices[0]})), errOf(s2.Review(ctx, fixturePrincipal, make([]database.ActressSyncChoice, actresssync.MaxSelection+1))),
		errOf(s2.Confirm(ctx, fixturePrincipal, "", true)), errOf(s2.Confirm(ctx, fixturePrincipal, "../../current.json", true)), errOf(s2.Confirm(ctx, fixturePrincipal, strings.Repeat("A", 64), true)), errOf(s2.Confirm(ctx, fixturePrincipal, strings.Repeat("a", 65), true)),
	} {
		isErr(e, ErrInvalid)
	}
	other := models.Actress{DMMID: 8, FirstName: "Other", LastName: "Actor", JapaneseName: "別旧名"}
	require.NoError(t, f.repo.ImportUpsert(ctx, &other))
	rev := must(s2.Review(ctx, fixturePrincipal, []database.ActressSyncChoice{choices[0], {ActressID: other.ID, SourceKey: must(actresscache.SourceKey("r18dev", "r18-only-901"))(t)}}))(t)
	j2 := must(s2.Confirm(ctx, fixturePrincipal, rev.ReviewID, true))(t)
	s2.workPass(ctx, "", nil)
	first := must(s2.Tasks(ctx, j2.ID, 0, 1))(t)
	require.Equal(t, "cancelled", must(s2.Cancel(ctx, j2.ID))(t).Status)
	require.Equal(t, "cancelled", must(s2.Tasks(ctx, j2.ID, *first.NextOffset, 1))(t).Items[0].Status)
	require.Empty(t, must(s2.Tasks(ctx, j2.ID, 2, 1))(t).Items)
	isErr(errOf(s2.Tasks(ctx, j2.ID, 3, 1)), ErrInvalid)
	require.Empty(t, must(s2.ListJobs(ctx, must(s2.ListJobs(ctx, "", 1))(t).NextCursor, 10))(t).NextCursor)

	fq := newServiceFixture(t)
	opts := Options{Enabled: true, ArtifactDirectory: fq.directory, MaxAge: time.Hour, QueueLimits: database.ActressSyncQueueLimits{MaxQueuedJobs: 1, MaxQueuedTasks: 1}}
	sq, _ := fq.init(t, fq.repo, opts)
	_, firstQ := fq.confirm(t, sq)
	fq.reopen(t)
	sq, _ = fq.init(t, fq.repo, opts)
	o2 := models.Actress{DMMID: 8, FirstName: "Other", LastName: "Actor", JapaneseName: "別旧名"}
	require.NoError(t, fq.repo.ImportUpsert(ctx, &o2))
	revQ := must(sq.Review(ctx, fixturePrincipal, []database.ActressSyncChoice{{ActressID: o2.ID, SourceKey: must(actresscache.SourceKey("r18dev", "r18-only-901"))(t)}}))(t)
	isErr(errOf(sq.Confirm(ctx, fixturePrincipal, revQ.ReviewID, true)), database.ErrActressSyncQueueFull)
	_ = must(sq.Cancel(ctx, firstQ.ID))(t)
	secondQ := must(sq.Confirm(ctx, fixturePrincipal, revQ.ReviewID, true))(t)
	sq.workPass(ctx, "", nil)
	require.Equal(t, 1, must(sq.Job(ctx, secondQ.ID))(t).Counts["applied"])

	f2 := newServiceFixture(t)
	sa, _ := f2.init(t, f2.repo)
	_, ja := f2.confirm(t, sa)
	sa.repo = &hookRepo{Repository: f2.repo, onApply: func(context.Context, database.ActressSyncLease, *actresscache.Snapshot, time.Time) (*database.ActressSyncTask, error) {
		return nil, sentinel
	}}
	sa.workPass(ctx, "", nil)
	sa.repo = f2.repo
	require.Equal(t, "blocked", must(sa.Job(ctx, ja.ID))(t).Status)
	tk := must(sa.Tasks(ctx, ja.ID, 0, 1))(t)
	require.Equal(t, database.ActressSyncProblemApplyFailed, tk.Items[0].ProblemCode)
	sa.now = func() time.Time { return time.UnixMilli(tk.Items[0].RetryAfterMS) }
	sa.workPass(ctx, "", nil)
	require.Equal(t, "completed", must(sa.Job(ctx, ja.ID))(t).Status)

	f3 := newServiceFixture(t)
	s3, _ := f3.init(t, f3.repo)
	_, j3 := f3.confirm(t, s3)
	lease := must(f3.repo.ClaimOfflineNameSync(ctx, j3.ID, "crashed", f3.now, time.Second))(t)
	at := f3.now.Add(999 * time.Millisecond)
	s3.now = func() time.Time { return at }
	s3.workPass(ctx, "", nil)
	require.Equal(t, "running", must(s3.Job(ctx, j3.ID))(t).Status)
	at = f3.now.Add(time.Second)
	s3.workPass(ctx, "", nil)
	isErr(errOf(f3.repo.ApplyOfflineNameSync(ctx, *lease, f3.snapshot, at)), database.ErrActressSyncLease)

	_, j4 := f3.confirm(t, s3)
	_ = must(f3.repo.ClaimOfflineNameSync(ctx, j4.ID, "crashed", at, time.Second))(t)
	f3.publish(t, "次世代名")
	f3.publish(t, "最新世代名")
	_ = must(s3.Reload(ctx))(t)
	obj := filepath.Join(f3.directory, f3.snapshot.Digest()+".ndjson")
	require.NoError(t, os.WriteFile(obj, []byte("corrupt"), 0600))
	at = at.Add(time.Second)
	s3.workPass(ctx, "", nil)
	require.NoError(t, os.Remove(obj))
	at = time.UnixMilli(must(s3.Tasks(ctx, j4.ID, 0, 1))(t).Items[0].RetryAfterMS)
	s3.workPass(ctx, "", nil)
	require.Equal(t, database.ActressSyncProblemSnapshotMissing, must(s3.Tasks(ctx, j4.ID, 0, 1))(t).Items[0].ProblemCode)

	f5 := newServiceFixture(t)
	f5.now = time.Now().UTC()
	f5.snapshot = f5.publish(t, "新名")
	disc, rel, app, firstDisc := make(chan struct{}), make(chan struct{}), make(chan applyResult, 1), true
	lt, cancel5 := context.WithCancel(ctx)
	stop5 := startService(t, must(New(lt, &hookRepo{
		Repository: f5.repo,
		onDue: func(c context.Context, now time.Time, cur string, l int) ([]database.ActressSyncJob, error) {
			jobs, err := f5.repo.DueOfflineNameSyncJobs(c, now, cur, l)
			if firstDisc {
				firstDisc = false
				close(disc)
				<-rel
			}
			return jobs, err
		},
		onApply: func(c context.Context, l database.ActressSyncLease, sn *actresscache.Snapshot, now time.Time) (*database.ActressSyncTask, error) {
			tk, err := f5.repo.ApplyOfflineNameSync(c, l, sn, now)
			app <- applyResult{tk, err}
			return tk, err
		},
	}, Options{Enabled: true, ArtifactDirectory: f5.directory, MaxAge: time.Hour}))(t), cancel5)
	awaitServiceSignal(t, disc)
	rv5 := must(f5.repo.ReviewOfflineNameSync(ctx, []database.ActressSyncChoice{{ActressID: f5.actor.ID, SourceKey: f5.key}}, f5.snapshot, actresssync.Options{Now: time.Now().UTC(), MaxAge: time.Hour, MaxActors: 1}))(t)
	_ = must(f5.repo.SubmitConfirmedOfflineNameSyncWithLimits(ctx, "periodic", *rv5, f5.snapshot, time.Now().UTC(), database.ActressSyncQueueLimits{}))(t)
	close(rel)
	require.NoError(t, awaitServiceSignal(t, app).err)
	stop5()

	fb := newServiceFixture(t)
	sb, _ := fb.init(t, fb.repo)
	firstRv := fb.review(t, sb)
	for range maxReviews - 1 {
		fb.review(t, sb)
	}
	chB := []database.ActressSyncChoice{{ActressID: fb.actor.ID, SourceKey: fb.key}}
	isErr(errOf(sb.Review(ctx, fixturePrincipal, chB)), ErrReviewCapacity)
	sb.now = func() time.Time { return firstRv.ExpiresAt }
	isErr(errOf(sb.Confirm(ctx, fixturePrincipal, firstRv.ReviewID, true)), ErrReviewExpired)
	fb.review(t, sb)
	brepo := &blockedReviewRepository{Repository: fb.repo, entered: make(chan struct{}, 4), release: make(chan struct{})}
	sbr, cancelB := fb.init(t, brepo)
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _, _ = sbr.Review(ctx, fixturePrincipal, chB) })
	}
	t.Cleanup(func() { cancelB(); wg.Wait() })
	for range 4 {
		awaitServiceSignal(t, brepo.entered)
	}
	isErr(errOf(sbr.Review(ctx, fixturePrincipal, chB)), ErrReviewCapacity)
	close(brepo.release)
	wg.Wait()
	for _, at := range []int32{1, 2} {
		var n atomic.Int32
		sb.repo = &hookRepo{Repository: fb.repo, onByKey: func(c context.Context, k string) (*database.ActressSyncJob, error) {
			if n.Add(1) == at {
				return nil, sentinel
			}
			return fb.repo.OfflineNameSyncJobByRequestKey(c, k)
		}}
		isErr(errOf(sb.Confirm(ctx, fixturePrincipal, fb.review(t, sb).ReviewID, true)), sentinel)
	}
	sb.repo = fb.repo
	rvDup, jDup := fb.confirm(t, sb)
	var missOnce atomic.Bool
	sb.repo = &hookRepo{Repository: fb.repo, onByKey: func(c context.Context, k string) (*database.ActressSyncJob, error) {
		if missOnce.CompareAndSwap(false, true) {
			return nil, gorm.ErrRecordNotFound
		}
		return fb.repo.OfflineNameSyncJobByRequestKey(c, k)
	}}
	require.Equal(t, jDup.ID, must(sb.Confirm(ctx, fixturePrincipal, rvDup.ReviewID, true))(t).ID)
	ent, relC := make(chan struct{}, 1), make(chan struct{})
	sb.repo = &hookRepo{Repository: fb.repo, onByKey: func(c context.Context, k string) (*database.ActressSyncJob, error) {
		j, e := fb.repo.OfflineNameSyncJobByRequestKey(c, k)
		ent <- struct{}{}
		<-relC
		return j, e
	}}
	rvc := fb.review(t, sb)
	sb.confirm <- struct{}{}
	cctx, ccancel := context.WithCancel(ctx)
	resC := make(chan error, 1)
	go func() { resC <- errOf(sb.Confirm(cctx, fixturePrincipal, rvc.ReviewID, true)) }()
	awaitServiceSignal(t, ent)
	ccancel()
	close(relC)
	isErr(awaitServiceSignal(t, resC), context.Canceled)
	<-sb.confirm
	sb.repo = fb.repo
	fb.confirm(t, sb)
	rvu, savedGen := fb.review(t, sb), sb.generation
	sb.generation = nil
	isErr(errOf(sb.Confirm(ctx, fixturePrincipal, rvu.ReviewID, true)), ErrUnavailable)
	sb.generation = savedGen
	sb.repo = &hookRepo{Repository: fb.repo, onReview: func(context.Context, []database.ActressSyncChoice, *actresscache.Snapshot, actresssync.Options) (*database.ActressSyncReview, error) {
		return nil, sentinel
	}}
	isErr(errOf(sb.Review(ctx, fixturePrincipal, chB)), sentinel)
	for _, mutate := range []func(*database.ActressSyncReview, context.CancelFunc){
		func(r *database.ActressSyncReview, _ context.CancelFunc) { r.Proposals[0].SourceKey = "missing" },
		func(r *database.ActressSyncReview, _ context.CancelFunc) {
			r.Proposals[0].BeforeName = strings.Repeat("x", 4097)
		},
		func(r *database.ActressSyncReview, _ context.CancelFunc) {
			r.Proposals[0].AfterName = strings.Repeat("x", 4097)
		},
		func(_ *database.ActressSyncReview, cancel context.CancelFunc) { cancel() },
	} {
		ctxR, cancelR := context.WithCancel(ctx)
		sb.repo = &hookRepo{Repository: fb.repo, onReview: func(c context.Context, ch []database.ActressSyncChoice, sn *actresscache.Snapshot, o actresssync.Options) (*database.ActressSyncReview, error) {
			rv, e := fb.repo.ReviewOfflineNameSync(c, ch, sn, o)
			if e == nil {
				mutate(rv, cancelR)
			}
			return rv, e
		}}
		require.Error(t, errOf(sb.Review(ctxR, fixturePrincipal, chB)))
		cancelR()
	}
	sb.repo = &hookRepo{Repository: fb.repo, onClaim: func(context.Context, string, string, time.Time, time.Duration) (*database.ActressSyncLease, error) {
		return nil, sentinel
	}}
	cur, _ := sb.workPass(ctx, "", nil)
	require.NotEmpty(t, cur)
	ctxDisc, cancelDisc := context.WithCancel(ctx)
	sb.repo = &hookRepo{Repository: fb.repo, onDue: func(c context.Context, now time.Time, cur string, l int) ([]database.ActressSyncJob, error) {
		jobs, e := fb.repo.DueOfflineNameSyncJobs(c, now, cur, l)
		cancelDisc()
		return jobs, e
	}}
	cur, _ = sb.workPass(ctxDisc, "", nil)
	require.Empty(t, cur)
	sb.repo = &hookRepo{Repository: fb.repo, onJob: func(context.Context, string) (*database.ActressSyncJob, error) { return nil, sentinel }}
	isErr(errOf(sb.ListJobs(ctx, "", 10)), sentinel)
	isErr(errOf(sb.Cancel(ctx, jDup.ID)), sentinel)
	sb.repo = fb.repo
	hist := fb.publish(t, "別世代")
	require.Same(t, hist, must(sb.snapshotForJob(ctx, hist.Digest(), hist))(t))
	sb.opts.ArtifactDirectory = "relative/path"
	require.Error(t, errOf(sb.snapshotForJob(ctx, strings.Repeat("a", 64), nil)))
	sb.opts.ArtifactDirectory = fb.directory
	sExit, cancelExit := fb.service(t, fb.repo)
	cancelExit()
	startService(t, sExit, cancelExit)()
	var discErr error = sentinel
	sOps := must(New(ctx, &hookRepo{onDue: func(context.Context, time.Time, string, int) ([]database.ActressSyncJob, error) { return nil, discErr }}, Options{}))(t)
	sOps.workPass(ctx, "name-"+strings.Repeat("a", 64), nil)
	require.Equal(t, "queue_unavailable", must(sOps.Info(ctx))(t).WorkerProblemCode)
	discErr = nil
	sOps.workPass(ctx, "name-"+strings.Repeat("a", 64), nil)
	require.Empty(t, must(sOps.Info(ctx))(t).WorkerProblemCode)
	probe := &readPauseCtx{Context: ctx}
	_ = must(sb.loadGeneration(probe))(t)
	for _, tc := range []struct {
		errAt, doneAt int32
		fn            func(context.Context) error
	}{{0, 1, func(c context.Context) error { return errOf(sb.Info(c)) }}, {probe.errCalls.Load(), 0, func(c context.Context) error { return errOf(sb.loadGeneration(c)) }}} {
		parent, cancelP := context.WithCancel(ctx)
		pctx := &readPauseCtx{Context: parent, pauseErrAt: tc.errAt, pauseDoneAt: tc.doneAt, reached: make(chan struct{}), release: make(chan struct{})}
		res := make(chan error, 1)
		go func() { res <- tc.fn(pctx) }()
		awaitServiceSignal(t, pctx.reached)
		cancelP()
		close(pctx.release)
		isErr(awaitServiceSignal(t, res), context.Canceled)
	}
	ctxSrc, cancelSrc := context.WithCancel(ctx)
	srcDone := make(chan error, 1)
	func() {
		sb.mu.Lock()
		defer sb.mu.Unlock()
		go func() { srcDone <- errOf(sb.SourcesAt(ctxSrc, "", 0, 1, sb.generation.snapshot.Digest())) }()
		awaitServiceSignal(t, sb.readSlots)
		sb.readSlots <- struct{}{}
		cancelSrc()
	}()
	isErr(awaitServiceSignal(t, srcDone), context.Canceled)
}
