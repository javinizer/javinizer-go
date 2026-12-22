package workflow

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

func wfWrite(t *testing.T, fs afero.Fs, path, body string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, afero.WriteFile(fs, path, []byte(body), 0o644))
}

func wfRead(t *testing.T, fs afero.Fs, path string) string {
	t.Helper()
	b, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return string(b)
}

func wfExist(t *testing.T, fs afero.Fs, path string) {
	t.Helper()
	_, err := fs.Stat(path)
	require.NoError(t, err)
}

func wfNoExist(t *testing.T, fs afero.Fs, path string) {
	t.Helper()
	_, err := fs.Stat(path)
	require.True(t, os.IsNotExist(err))
}

func wfOSWrite(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func wfOSRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func wfMemFS(t *testing.T, files map[string]string) afero.Fs {
	t.Helper()
	fs := afero.NewMemMapFs()
	for p, body := range files {
		wfWrite(t, fs, p, body)
	}
	return fs
}

func newTestPosterServer(t *testing.T, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func seedFailedHistoryStatus(t *testing.T, repo *database.BatchFileOperationRepository, id OperationID) {
	t.Helper()
	recordID, err := strconv.ParseUint(id, 10, 64)
	require.NoError(t, err)
	before, err := repo.FindByID(t.Context(), uint(recordID))
	require.NoError(t, err)
	require.NotNil(t, before)
	require.Equal(t, models.RevertStatusApplied, before.RevertStatus)
	ledger, err := models.ParseGeneratedFiles(before.GeneratedFiles)
	require.NoError(t, err)
	require.NotNil(t, ledger.ApplyTerminal)
	require.Equal(t, "success", ledger.ApplyTerminal.Outcome)
	require.False(t, ledger.PublicationPending)
	require.False(t, ledger.UndoStarted)

	require.NoError(t, repo.UpdateRevertStatus(t.Context(), uint(recordID), models.RevertStatusFailed))
	after, err := repo.FindByID(t.Context(), uint(recordID))
	require.NoError(t, err)
	require.NotNil(t, after)
	require.Equal(t, models.RevertStatusFailed, after.RevertStatus)
	require.Equal(t, before.GeneratedFiles, after.GeneratedFiles, "synthetic status must preserve the exact successful terminal journal")
	want := *before
	want.RevertStatus = models.RevertStatusFailed
	want.UpdatedAt = after.UpdatedAt
	require.Equal(t, want, *after, "only status and its repository-managed update timestamp may change")
}

type hookFS struct {
	afero.Fs
	onCreate    func(name string) (afero.File, error)
	onOpen      func(name string) (afero.File, error)
	onOpenFile  func(name string, flag int, perm os.FileMode) (afero.File, error)
	onStat      func(name string) (os.FileInfo, error)
	onRename    func(oldname, newname string) error
	onRemove    func(name string) error
	onRemoveAll func(path string) error
	onMkdir     func(name string, perm os.FileMode) error
	onMkdirAll  func(path string, perm os.FileMode) error
	onChmod     func(name string, mode os.FileMode) error
}

func (f *hookFS) Create(name string) (afero.File, error) {
	if f.onCreate != nil {
		return f.onCreate(name)
	}
	return f.Fs.Create(name)
}

func (f *hookFS) Open(name string) (afero.File, error) {
	if f.onOpen != nil {
		return f.onOpen(name)
	}
	return f.Fs.Open(name)
}

func (f *hookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.onOpenFile != nil {
		return f.onOpenFile(name, flag, perm)
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func (f *hookFS) Stat(name string) (os.FileInfo, error) {
	if f.onStat != nil {
		return f.onStat(name)
	}
	return f.Fs.Stat(name)
}

func (f *hookFS) Rename(oldname, newname string) error {
	if f.onRename != nil {
		return f.onRename(oldname, newname)
	}
	return f.Fs.Rename(oldname, newname)
}

func (f *hookFS) Remove(name string) error {
	if f.onRemove != nil {
		return f.onRemove(name)
	}
	return f.Fs.Remove(name)
}

func (f *hookFS) RemoveAll(path string) error {
	if f.onRemoveAll != nil {
		return f.onRemoveAll(path)
	}
	return f.Fs.RemoveAll(path)
}

func (f *hookFS) Mkdir(name string, perm os.FileMode) error {
	if f.onMkdir != nil {
		return f.onMkdir(name, perm)
	}
	return f.Fs.Mkdir(name, perm)
}

func (f *hookFS) MkdirAll(path string, perm os.FileMode) error {
	if f.onMkdirAll != nil {
		return f.onMkdirAll(path, perm)
	}
	return f.Fs.MkdirAll(path, perm)
}

func (f *hookFS) Chmod(name string, mode os.FileMode) error {
	if f.onChmod != nil {
		return f.onChmod(name, mode)
	}
	return f.Fs.Chmod(name, mode)
}

type hookLstaterFS struct {
	hookFS
	onLstat func(name string) (os.FileInfo, bool, error)
}

func (f *hookLstaterFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.onLstat != nil {
		return f.onLstat(name)
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

type hookFile struct {
	afero.File
	onRead  func(p []byte) (int, error)
	onWrite func(p []byte) (int, error)
	onStat  func() (os.FileInfo, error)
	onClose func() error
}

func (f *hookFile) Read(p []byte) (int, error) {
	if f.onRead != nil {
		return f.onRead(p)
	}
	return f.File.Read(p)
}

func (f *hookFile) Write(p []byte) (int, error) {
	if f.onWrite != nil {
		return f.onWrite(p)
	}
	return f.File.Write(p)
}

func (f *hookFile) Stat() (os.FileInfo, error) {
	if f.onStat != nil {
		return f.onStat()
	}
	return f.File.Stat()
}

func (f *hookFile) Close() error {
	if f.onClose != nil {
		return f.onClose()
	}
	return f.File.Close()
}

type hookJournalRepo struct {
	database.BatchFileOperationRepositoryInterface
	onCreate                      func(ctx context.Context, op *models.BatchFileOperation) error
	onFindByID                    func(ctx context.Context, id uint) (*models.BatchFileOperation, error)
	onUpdate                      func(ctx context.Context, op *models.BatchFileOperation) error
	onUpdateNonJournalFields      func(ctx context.Context, op *models.BatchFileOperation) error
	onUpdateJournalInTx           func(ctx context.Context, id uint, fn database.JournalUpdateFn) error
	onUpdateRevertStatus          func(ctx context.Context, id uint, status models.RevertStatusEnum) error
	onFindOperationsByDestination func(ctx context.Context, destination string) ([]models.BatchFileOperation, error)
}

func (r *hookJournalRepo) Create(ctx context.Context, op *models.BatchFileOperation) error {
	if r.onCreate != nil {
		return r.onCreate(ctx, op)
	}
	return r.BatchFileOperationRepositoryInterface.Create(ctx, op)
}

func (r *hookJournalRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	if r.onFindByID != nil {
		return r.onFindByID(ctx, id)
	}
	return r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
}

func (r *hookJournalRepo) Update(ctx context.Context, op *models.BatchFileOperation) error {
	if r.onUpdate != nil {
		return r.onUpdate(ctx, op)
	}
	return r.BatchFileOperationRepositoryInterface.Update(ctx, op)
}

func (r *hookJournalRepo) UpdateNonJournalFields(ctx context.Context, op *models.BatchFileOperation) error {
	if r.onUpdateNonJournalFields != nil {
		return r.onUpdateNonJournalFields(ctx, op)
	}
	return r.BatchFileOperationRepositoryInterface.UpdateNonJournalFields(ctx, op)
}

func (r *hookJournalRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if r.onUpdateJournalInTx != nil {
		return r.onUpdateJournalInTx(ctx, id, fn)
	}
	return r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
}

func (r *hookJournalRepo) UpdateRevertStatus(ctx context.Context, id uint, status models.RevertStatusEnum) error {
	if r.onUpdateRevertStatus != nil {
		return r.onUpdateRevertStatus(ctx, id, status)
	}
	return r.BatchFileOperationRepositoryInterface.UpdateRevertStatus(ctx, id, status)
}

func (r *hookJournalRepo) FindOperationsByDestination(ctx context.Context, destination string) ([]models.BatchFileOperation, error) {
	if r.onFindOperationsByDestination != nil {
		return r.onFindOperationsByDestination(ctx, destination)
	}
	return r.BatchFileOperationRepositoryInterface.FindOperationsByDestination(ctx, destination)
}
