package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/eventlog"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type hookFS struct {
	afero.Fs
	open     func(base afero.Fs, name string) (afero.File, error)
	openFile func(base afero.Fs, name string, flag int, perm os.FileMode) (afero.File, error)
	create   func(base afero.Fs, name string) (afero.File, error)
	stat     func(base afero.Fs, name string) (os.FileInfo, error)
	mkdirAll func(base afero.Fs, path string, perm os.FileMode) error
	rename   func(base afero.Fs, oldname, newname string) error
	remove   func(base afero.Fs, name string) error
}

func (h *hookFS) Open(name string) (afero.File, error) {
	if h.open != nil {
		return h.open(h.Fs, name)
	}
	return h.Fs.Open(name)
}

func (h *hookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if h.openFile != nil {
		return h.openFile(h.Fs, name, flag, perm)
	}
	return h.Fs.OpenFile(name, flag, perm)
}

func (h *hookFS) Create(name string) (afero.File, error) {
	if h.create != nil {
		return h.create(h.Fs, name)
	}
	return h.Fs.Create(name)
}

func (h *hookFS) Stat(name string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(h.Fs, name)
	}
	return h.Fs.Stat(name)
}

func (h *hookFS) MkdirAll(path string, perm os.FileMode) error {
	if h.mkdirAll != nil {
		return h.mkdirAll(h.Fs, path, perm)
	}
	return h.Fs.MkdirAll(path, perm)
}

func (h *hookFS) Rename(oldname, newname string) error {
	if h.rename != nil {
		return h.rename(h.Fs, oldname, newname)
	}
	return h.Fs.Rename(oldname, newname)
}

func (h *hookFS) Remove(name string) error {
	if h.remove != nil {
		return h.remove(h.Fs, name)
	}
	return h.Fs.Remove(name)
}

func newOpenFailSuffixFS(base afero.Fs, suffix, msg string) *hookFS {
	err, want := errors.New(msg), filepath.ToSlash(suffix)
	return &hookFS{Fs: base, open: func(b afero.Fs, n string) (afero.File, error) {
		if strings.HasSuffix(filepath.ToSlash(n), want) {
			return nil, err
		}
		return b.Open(n)
	}}
}

func newOpenFailAfterNFS(base afero.Fs, suffix string, allow int) *hookFS {
	count, want := 0, filepath.ToSlash(suffix)
	return &hookFS{Fs: base, open: func(b afero.Fs, n string) (afero.File, error) {
		if strings.HasSuffix(filepath.ToSlash(n), want) {
			if count++; count > allow {
				return nil, errors.New("open wedged")
			}
		}
		return b.Open(n)
	}}
}

func newOpenFailExactFS(base afero.Fs, target string, err error) *hookFS {
	want := filepath.ToSlash(target)
	return &hookFS{Fs: base, open: func(b afero.Fs, n string) (afero.File, error) {
		if filepath.ToSlash(n) == want {
			return nil, err
		}
		return b.Open(n)
	}}
}

func newStatFailSuffixFS(base afero.Fs, suffix string, err error) *hookFS {
	return &hookFS{Fs: base, stat: func(b afero.Fs, n string) (os.FileInfo, error) {
		if strings.HasSuffix(n, suffix) {
			return nil, err
		}
		return b.Stat(n)
	}}
}

func newRemoveFailAllFS(base afero.Fs, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{Fs: base, remove: func(afero.Fs, string) error { return err }}
}

func newRemoveFailSuffixFS(base afero.Fs, suffix, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{Fs: base, remove: func(b afero.Fs, n string) error {
		if strings.HasSuffix(n, suffix) {
			return err
		}
		return b.Remove(n)
	}}
}

func newRemoveFailExactOrSuffixFS(base afero.Fs, target, msg string) *hookFS {
	err, want := errors.New(msg), filepath.ToSlash(target)
	return &hookFS{Fs: base, remove: func(b afero.Fs, n string) error {
		if got := filepath.ToSlash(n); got == want || strings.HasSuffix(got, target) {
			return err
		}
		return b.Remove(n)
	}}
}

func newRenameFailAllFS(base afero.Fs, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{Fs: base, rename: func(afero.Fs, string, string) error { return err }}
}

func newSeqRenameFailFS(base afero.Fs, failOn map[int]bool) *hookFS {
	fs, _ := newCountedSeqRenameFailFS(base, failOn)
	return fs
}

func newCountedSeqRenameFailFS(base afero.Fs, failOn map[int]bool) (*hookFS, *int) {
	call := 0
	return &hookFS{Fs: base, rename: func(b afero.Fs, o, n string) error {
		if call++; failOn[call] {
			return errors.New("simulated rename failure")
		}
		return b.Rename(o, n)
	}}, &call
}

func newWriteOpenFailSuffixFS(base afero.Fs, suffix, msg string) *hookFS {
	err := errors.New(msg)
	return &hookFS{Fs: base, openFile: func(b afero.Fs, n string, fl int, perm os.FileMode) (afero.File, error) {
		if strings.HasSuffix(n, suffix) && fl&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
			return nil, err
		}
		return b.OpenFile(n, fl, perm)
	}}
}

func newCreateWedgeFS(base afero.Fs, contains string) *hookFS {
	return &hookFS{Fs: base, openFile: func(b afero.Fs, n string, fl int, perm os.FileMode) (afero.File, error) {
		if fl&os.O_CREATE != 0 && strings.Contains(n, contains) {
			return nil, errors.New("create wedged")
		}
		return b.OpenFile(n, fl, perm)
	}}
}

func newActressEditTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	sqlDB, err := db.DB.DB()
	require.NoError(t, err)
	keepAlive, err := sqlDB.Conn(context.Background())
	require.NoError(t, err)
	t.Cleanup(func() { _ = keepAlive.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}

func newHistoryTestDB(t *testing.T) *database.DB { return newActressEditTestDB(t) }

func (job *BatchJob) snap() resultstore.ResultSnapshot {
	return job.results.SnapshotData()
}

func (job *BatchJob) prog() resultstore.ProgressSnapshot {
	_, p := job.results.SnapshotForStatus()
	return p
}

func excludeFile(job *BatchJob, filePath string) {
	job.ExcludeFile(filePath)
}

func mustWriteFile(t *testing.T, fs afero.Fs, path, data string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, afero.WriteFile(fs, path, []byte(data), 0o644))
}

func mkMemFS(t *testing.T, files map[string]string) afero.Fs {
	t.Helper()
	fs := afero.NewMemMapFs()
	for p, data := range files {
		mustWriteFile(t, fs, p, data)
	}
	return fs
}

func mkPosterDir(t *testing.T, fs afero.Fs, tempDir, jobID string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(tempDir, "posters", jobID)
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	for name, data := range files {
		require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, name), []byte(data), 0o644))
	}
	return dir
}

func mustStatOK(t *testing.T, fs afero.Fs, path string) {
	t.Helper()
	_, err := fs.Stat(path)
	require.NoError(t, err)
}

func mustNotExist(t *testing.T, fs afero.Fs, path string) {
	t.Helper()
	_, err := fs.Stat(path)
	require.True(t, os.IsNotExist(err))
}

type hookJobRepo struct {
	createFn                   func(context.Context, *models.Job) error
	updateFn                   func(context.Context, *models.Job) error
	upsertFn                   func(context.Context, *models.Job) error
	findByIDFn                 func(context.Context, string) (*models.Job, error)
	listFn                     func(context.Context) ([]models.Job, error)
	deleteFn                   func(context.Context, string) error
	deleteOrganizedOlderThanFn func(context.Context, time.Time) error
	commitEnvelopeFn           func(context.Context, *models.Job, uint64) (uint64, error)
}

func (r *hookJobRepo) Create(ctx context.Context, j *models.Job) error {
	if r.createFn != nil {
		return r.createFn(ctx, j)
	}
	return nil
}
func (r *hookJobRepo) Update(ctx context.Context, j *models.Job) error {
	if r.updateFn != nil {
		return r.updateFn(ctx, j)
	}
	return nil
}
func (r *hookJobRepo) Upsert(ctx context.Context, j *models.Job) error {
	if r.upsertFn != nil {
		return r.upsertFn(ctx, j)
	}
	return nil
}
func (r *hookJobRepo) FindByID(ctx context.Context, id string) (*models.Job, error) {
	if r.findByIDFn != nil {
		return r.findByIDFn(ctx, id)
	}
	return nil, database.ErrNotFound
}
func (r *hookJobRepo) List(ctx context.Context) ([]models.Job, error) {
	if r.listFn != nil {
		return r.listFn(ctx)
	}
	return nil, nil
}
func (r *hookJobRepo) Delete(ctx context.Context, id string) error {
	if r.deleteFn != nil {
		return r.deleteFn(ctx, id)
	}
	return nil
}
func (r *hookJobRepo) DeleteOrganizedOlderThan(ctx context.Context, d time.Time) error {
	if r.deleteOrganizedOlderThanFn != nil {
		return r.deleteOrganizedOlderThanFn(ctx, d)
	}
	return nil
}

type hookEnvelopeJobRepo struct {
	hookJobRepo
}

func (r *hookEnvelopeJobRepo) CommitEnvelope(ctx context.Context, j *models.Job, gen uint64) (uint64, error) {
	if r.commitEnvelopeFn != nil {
		return r.commitEnvelopeFn(ctx, j, gen)
	}
	return gen + 1, nil
}

type noopWorkflow struct{}

func (noopWorkflow) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	return nil, nil, nil
}
func (noopWorkflow) Apply(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	return nil, nil
}
func (noopWorkflow) Preview(context.Context, workflow.PreviewCmd) (*workflow.PreviewResult, error) {
	return nil, nil
}
func (noopWorkflow) Compare(context.Context, workflow.CompareCmd) (*workflow.CompareResult, error) {
	return nil, nil
}
func (noopWorkflow) ScanAndMatch(context.Context, workflow.ScanAndMatchCmd) (*workflow.ScanAndMatchResult, error) {
	return nil, nil
}

type funcWorkflow struct {
	noopWorkflow
	scrapeFn func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error)
	applyFn  func(context.Context, workflow.ApplyCmd) (*workflow.ApplyResult, error)
}

func (f *funcWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if f.scrapeFn != nil {
		return f.scrapeFn(ctx, cmd)
	}
	return nil, nil, nil
}

func (f *funcWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	if f.applyFn != nil {
		return f.applyFn(ctx, cmd)
	}
	return nil, nil
}

type funcPosterGen struct {
	fn func(context.Context, string, *models.Movie) error
}

func (f funcPosterGen) GeneratePoster(ctx context.Context, jobID string, movie *models.Movie) error {
	if f.fn != nil {
		return f.fn(ctx, jobID, movie)
	}
	return nil
}

type stubMovieRepo struct {
	database.MovieRepositoryInterface
	findByIDFn               func(context.Context, string) (*models.Movie, error)
	findByContentIDFn        func(context.Context, string) (*models.Movie, error)
	upsertFn                 func(context.Context, *models.Movie) (*models.Movie, error)
	upsertWithTranslationsFn func(context.Context, *models.Movie, []models.GenreTranslationData, []models.ActressTranslationData) (*models.Movie, error)
}

func (r *stubMovieRepo) FindByID(ctx context.Context, id string) (*models.Movie, error) {
	return r.findByIDFn(ctx, id)
}
func (r *stubMovieRepo) FindByContentID(ctx context.Context, id string) (*models.Movie, error) {
	return r.findByContentIDFn(ctx, id)
}
func (r *stubMovieRepo) Upsert(ctx context.Context, m *models.Movie) (*models.Movie, error) {
	return r.upsertFn(ctx, m)
}
func (r *stubMovieRepo) UpsertWithTranslations(ctx context.Context, m *models.Movie, gt []models.GenreTranslationData, at []models.ActressTranslationData) (*models.Movie, error) {
	return r.upsertWithTranslationsFn(ctx, m, gt, at)
}

type stubActressRepo struct {
	database.ActressRepositoryInterface
	findByIDFn             func(context.Context, uint) (*models.Actress, error)
	renameNameFieldsFn     func(context.Context, uint, string, string, string) error
	renameIdentityFieldsFn func(context.Context, uint, string, string, string, string) error
}

func (r *stubActressRepo) FindByID(ctx context.Context, id uint) (*models.Actress, error) {
	return r.findByIDFn(ctx, id)
}
func (r *stubActressRepo) RenameNameFields(ctx context.Context, id uint, f, l, j string) error {
	return r.renameNameFieldsFn(ctx, id, f, l, j)
}
func (r *stubActressRepo) RenameIdentityFields(ctx context.Context, id uint, f, l, j, th string) error {
	return r.renameIdentityFieldsFn(ctx, id, f, l, j, th)
}

type stubHistoryRepo struct {
	database.HistoryRepositoryInterface
	createFn    func(context.Context, *models.History) error
	createCalls int
}

func (r *stubHistoryRepo) Create(ctx context.Context, h *models.History) error {
	r.createCalls++
	if r.createFn != nil {
		return r.createFn(ctx, h)
	}
	return nil
}

type stubCollisionRepo struct {
	database.CreditCollisionRepositoryInterface
	countOpenByMovieBatchFn func(context.Context, []string) (map[string]int64, error)
}

func (r *stubCollisionRepo) CountOpenByMovieBatch(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countOpenByMovieBatchFn(ctx, ids)
}

type stubEventEmitter struct{ eventlog.EventEmitter }

func mustReadStr(t *testing.T, fs afero.Fs, path string) string {
	t.Helper()
	b, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return string(b)
}

func newSingleStore(path, resID, movieID string) resultstore.Store {
	st := resultstore.New(1, []string{path})
	seedFamilyResult(st, path, resID, movieID, "")
	return st
}

func newMemEditor(st resultstore.Store, fs afero.Fs, jobID string) *PosterEditor {
	pe := NewPosterEditor(st, nil)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: jobID})
	return pe
}

func newFailTxEnv(fs afero.Fs, jobID string, err error) *posterEditEnv {
	return &posterEditEnv{
		fs: fs, tempDir: "/tmp", jobID: jobID,
		committer: NewEditCommitter(failTransactor{err: err}, newKeyedMutexRegistry(), jobID, newKeyedMutexRegistry()),
		envelope:  g2EmptyEnvelope,
	}
}

func newExactFailFS(base afero.Fs, target string, statErr, removeErr error) *hookFS {
	return &hookFS{
		Fs: base,
		stat: func(b afero.Fs, n string) (os.FileInfo, error) {
			if statErr != nil && n == target {
				return nil, statErr
			}
			return b.Stat(n)
		},
		remove: func(b afero.Fs, n string) error {
			if removeErr != nil && n == target {
				return removeErr
			}
			return b.Remove(n)
		},
	}
}

func waitPendingPhase(t *testing.T, job *BatchJob) {
	t.Helper()
	require.Eventually(t, func() bool {
		job.admission.mu.Lock()
		defer job.admission.mu.Unlock()
		return job.admission.pendingPhase > 0
	}, 2*time.Second, 5*time.Millisecond)
}

func seedFiles(t *testing.T, fs afero.Fs, dir string, files map[string]string) {
	t.Helper()
	for k, v := range files {
		mustWriteFile(t, fs, filepath.Join(dir, k), v)
	}
}

func g2JSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func mkPromoteJSON(id, url, resID string, prevRev uint64, oldSHA map[string]string) string {
	return g2JSON(poster.PromoteWitness{PosterID: id, URL: url, ResultID: resID, PrevRevision: prevRev, OldSHA: oldSHA})
}

func mkRekeyJSON(oldID, newID, resID string) string {
	return g2JSON(poster.RekeyWitness{OldID: oldID, NewID: newID, ResultID: resID})
}

func mkCropJSON(posterID, resID, stageID, url string) string {
	return g2JSON(poster.CropWitness{PosterID: posterID, ResultID: resID, StageID: stageID, CroppedURL: url})
}

func mkEvictJSON(oldID, url, fp string) string {
	return g2JSON(poster.EvictWitness{OldID: oldID, NewSourceURL: url, FilePath: fp})
}

func newWFJob(wf workflow.WorkflowInterface, status models.JobStatus, files ...string) *BatchJob {
	j := newBatchJob(files)
	j.Controller().SetWorkflow(wf)
	j.lifecycle.Status = status
	return j
}

func newWitnessCleaner(fs afero.Fs, repo database.JobRepositoryInterface) *TempDirCleaner {
	return &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
}

func newStoreWithRes(path, rid, mid string, movie *models.Movie, prov *resultstore.ProvenanceData) resultstore.Store {
	st := resultstore.New(1, []string{path})
	st.UpdateFileResult(path, &resultstore.MovieResult{
		ResultID: rid, Status: models.JobStatusCompleted, Movie: movie,
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: mid},
	})
	if prov != nil {
		st.SetProvenance(path, prov)
	}
	return st
}

func wrapFSOrBase(fs afero.Fs, wrap func(afero.Fs) afero.Fs) afero.Fs {
	if wrap != nil {
		return wrap(fs)
	}
	return fs
}

func seedAndRunRescrape(t *testing.T, movieID string, files map[string]string, wf workflow.WorkflowInterface, gen poster.PosterGenerator) (*RescrapeResult, resultstore.Store, afero.Fs, string, error) {
	t.Helper()
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	dir := mkPosterDir(t, fs, "/tmp", jobID.String(), files)
	st := newSingleStore("f1.mp4", "res-"+movieID, movieID)
	res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{WF: wf, ResultMap: st, JobID: jobID, Fs: fs, TempDir: "/tmp", PosterGen: gen}, RescrapeCmd{MovieID: movieID, FilePath: "f1.mp4"})
	return res, st, fs, dir, err
}

func mustCheckExists(t *testing.T, fs afero.Fs, path string, want bool) {
	t.Helper()
	_, err := fs.Stat(path)
	require.Equal(t, want, err == nil, path)
}

func mustEqualBody(t *testing.T, fs afero.Fs, path, want string) {
	t.Helper()
	require.Equal(t, want, mustReadStr(t, fs, path), path)
}
