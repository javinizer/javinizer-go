package history

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
)

type failMkdirAllFS struct {
	afero.Fs
	failPath string
}

func (f *failMkdirAllFS) MkdirAll(path string, perm os.FileMode) error {
	if filepath.Clean(path) == filepath.Clean(f.failPath) {
		return errors.New("mkdir failed")
	}
	return f.Fs.MkdirAll(path, perm)
}

type failRollbackRenameFS struct {
	afero.Fs
	failFirst  string
	failSecond string
}

func (f *failRollbackRenameFS) Rename(oldname, newname string) error {
	cleanOld := filepath.Clean(oldname)
	if cleanOld == filepath.Clean(f.failFirst) || cleanOld == filepath.Clean(f.failSecond) {
		return errors.New("rename failed")
	}
	return f.Fs.Rename(oldname, newname)
}

type failReadDirFS struct {
	afero.Fs
}

func (f *failReadDirFS) Open(name string) (afero.File, error) {
	return nil, errors.New("readdir failed")
}

type sameFileAliasFS struct {
	afero.Fs
	info os.FileInfo
}

func (f *sameFileAliasFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	return f.info, true, nil
}

func TestIsCaseOnlySelfAlias_Edges(t *testing.T) {
	fs := afero.NewMemMapFs()
	assert.False(t, isCaseOnlySelfAlias(fs, "/a/B.mp4", "/a/b.mp4", nil))

	dir := t.TempDir()
	dst := filepath.Join(dir, "b.mp4")
	require.NoError(t, os.WriteFile(dst, []byte("x"), 0o644))
	dstInfo, err := os.Lstat(dst)
	require.NoError(t, err)
	assert.False(t, isCaseOnlySelfAlias(afero.NewMemMapFs(), filepath.Join(dir, "B.mp4"), dst, dstInfo))

	other := filepath.Join(dir, "other.mp4")
	require.NoError(t, os.WriteFile(other, []byte("y"), 0o644))
	otherInfo, err := os.Lstat(other)
	require.NoError(t, err)
	assert.False(t, isCaseOnlySelfAlias(&sameFileAliasFS{Fs: fs, info: otherInfo}, "/a/B.mp4", "/a/b.mp4", dstInfo))

	require.NoError(t, fs.MkdirAll("/hl", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/hl/ABC-123.mp4", []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/hl/abc-123.mp4", []byte("x"), 0o644))
	assert.False(t, isCaseOnlySelfAlias(&sameFileAliasFS{Fs: fs, info: dstInfo}, "/hl/ABC-123.mp4", "/hl/abc-123.mp4", dstInfo))

	require.NoError(t, fs.MkdirAll("/single/Sub", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/single/Sub/ABC-123.mp4", []byte("x"), 0o644))
	assert.True(t, isCaseOnlySelfAlias(&sameFileAliasFS{Fs: fs, info: dstInfo}, "/single/Sub/ABC-123.mp4", "/single/sub/abc-123.mp4", dstInfo))

	assert.False(t, isCaseOnlySelfAlias(&sameFileAliasFS{Fs: &failReadDirFS{Fs: fs}, info: dstInfo}, "/single/Sub/ABC-123.mp4", "/single/sub/abc-123.mp4", dstInfo))
}

func TestRevertPrimaryFileFS_CaseOnlyRenameAndDanglingSymlink(t *testing.T) {
	ctx := context.Background()

	t.Run("dangling symlink at original path fails with destination conflict", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("POSIX symlink test")
		}
		dir := t.TempDir()
		srcDir := filepath.Join(dir, "src")
		dstDir := filepath.Join(dir, "dst")
		require.NoError(t, os.MkdirAll(srcDir, 0o755))
		require.NoError(t, os.MkdirAll(dstDir, 0o755))

		origPath := filepath.Join(srcDir, "ABC-123.mp4")
		newPath := filepath.Join(dstDir, "ABC-123.mp4")
		require.NoError(t, os.WriteFile(newPath, []byte("video"), 0o644))
		require.NoError(t, os.Symlink(filepath.Join(dir, "missing-target"), origPath))

		repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo.EXPECT().UpdateRevertStatus(mock.Anything, uint(1), models.RevertStatusFailed).Return(nil)
		op := &models.BatchFileOperation{
			ID:            1,
			MovieID:       "ABC-123",
			OriginalPath:  origPath,
			NewPath:       newPath,
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusApplied,
		}

		res, err := revertPrimaryFileFS(ctx, afero.NewOsFs(), repo, op, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonDestinationConflict, res.Reason)
		linkInfo, lerr := os.Lstat(origPath)
		require.NoError(t, lerr)
		assert.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
	})

	t.Run("case-only file and in-place directory renames succeed on case-insensitive OsFs", func(t *testing.T) {
		dir := t.TempDir()
		probeLower := filepath.Join(dir, "caseprobe")
		probeUpper := filepath.Join(dir, "CASEPROBE")
		require.NoError(t, os.WriteFile(probeLower, []byte("probe"), 0o644))
		_, err := os.Lstat(probeUpper)
		if err != nil {
			t.Skip("filesystem is case-sensitive")
		}

		workDir := filepath.Join(dir, "filecase")
		require.NoError(t, os.MkdirAll(workDir, 0o755))
		newFile := filepath.Join(workDir, "ABC-123.mp4")
		origFile := filepath.Join(workDir, "abc-123.mp4")
		require.NoError(t, os.WriteFile(newFile, []byte("video"), 0o644))

		repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		op := &models.BatchFileOperation{
			ID:            2,
			MovieID:       "ABC-123",
			OriginalPath:  origFile,
			NewPath:       newFile,
			OperationType: models.OperationTypeMove,
			RevertStatus:  models.RevertStatusApplied,
		}
		res, err := revertPrimaryFileFS(ctx, afero.NewOsFs(), repo, op, func(string, string) {})
		require.NoError(t, err)
		assert.Nil(t, res)

		dirParent := filepath.Join(dir, "dircase")
		curDir := filepath.Join(dirParent, "ABC-123")
		origDir := filepath.Join(dirParent, "abc-123")
		require.NoError(t, os.MkdirAll(curDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(curDir, "ABC-123.mp4"), []byte("video"), 0o644))
		opDir := &models.BatchFileOperation{
			ID:              3,
			MovieID:         "ABC-123",
			OriginalPath:    filepath.Join(origDir, "abc-123.mp4"),
			NewPath:         filepath.Join(curDir, "ABC-123.mp4"),
			OperationType:   models.OperationTypeMove,
			InPlaceRenamed:  true,
			OriginalDirPath: origDir,
			RevertStatus:    models.RevertStatusApplied,
		}
		res, err = revertPrimaryFileFS(ctx, afero.NewOsFs(), repo, opDir, func(string, string) {})
		require.NoError(t, err)
		assert.Nil(t, res)
	})

	t.Run("InPlaceRenamed file conflict and mkdir failure roll back directory rename", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		curDir := "/lib/organized"
		origDir := "/lib/original"
		require.NoError(t, fs.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(fs, filepath.Join(curDir, "organized.mkv"), []byte("new"), 0o644))
		require.NoError(t, afero.WriteFile(fs, filepath.Join(curDir, "original.mkv"), []byte("existing"), 0o644))

		repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo.EXPECT().UpdateRevertStatus(mock.Anything, uint(4), models.RevertStatusFailed).Return(nil)
		op := &models.BatchFileOperation{
			ID:              4,
			MovieID:         "INP-1",
			OriginalPath:    filepath.Join(origDir, "original.mkv"),
			NewPath:         filepath.Join(curDir, "organized.mkv"),
			OperationType:   models.OperationTypeMove,
			InPlaceRenamed:  true,
			OriginalDirPath: origDir,
			RevertStatus:    models.RevertStatusApplied,
		}

		res, err := revertPrimaryFileFS(ctx, fs, repo, op, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonDestinationConflict, res.Reason)
		_, statErr := fs.Stat(filepath.Join(curDir, "organized.mkv"))
		assert.NoError(t, statErr)

		fs2 := &failMkdirAllFS{Fs: afero.NewMemMapFs(), failPath: origDir}
		require.NoError(t, fs2.Fs.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(fs2.Fs, filepath.Join(curDir, "organized.mkv"), []byte("new"), 0o644))
		repo2 := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo2.EXPECT().UpdateRevertStatus(mock.Anything, uint(5), models.RevertStatusFailed).Return(nil)
		op2 := *op
		op2.ID = 5
		res, err = revertPrimaryFileFS(ctx, fs2, repo2, &op2, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonUnexpectedPathState, res.Reason)
		_, statErr = fs2.Fs.Stat(filepath.Join(curDir, "organized.mkv"))
		assert.NoError(t, statErr)

		base3 := afero.NewMemMapFs()
		require.NoError(t, base3.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(base3, filepath.Join(curDir, "organized.mkv"), []byte("new"), 0o644))
		fs3 := &failRollbackRenameFS{
			Fs:         base3,
			failFirst:  filepath.Join(origDir, "organized.mkv"),
			failSecond: origDir,
		}
		repo3 := mocks.NewMockBatchFileOperationRepositoryInterface(t)
		repo3.EXPECT().UpdateRevertStatus(mock.Anything, uint(6), models.RevertStatusFailed).Return(nil)
		op3 := *op
		op3.ID = 6
		res, err = revertPrimaryFileFS(ctx, fs3, repo3, &op3, func(string, string) {})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertReasonUnexpectedPathState, res.Reason)
	})
}

type failWritePathFS struct {
	afero.Fs
	failPath string
}

func (f *failWritePathFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if filepath.Clean(name) == filepath.Clean(f.failPath) && flag&(os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_RDWR) != 0 {
		return nil, errors.New("write denied")
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func TestRevertFile_MissingPrimaryReplacementCleansArtifactsMovesSubtitlesAndRestoresNFO(t *testing.T) {
	ctx := context.Background()

	t.Run("standard move cleans generated files, moves subtitle back, restores NFO", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		origVideo := "/src/ABC-123.mp4"
		origSub := "/src/ABC-123.srt"
		origNFO := "/src/ABC-123.nfo"
		newDir := "/dst/ABC-123"
		newVideo := filepath.Join(newDir, "ABC-123.mp4")
		newSub := filepath.Join(newDir, "ABC-123.srt")
		generatedPoster := filepath.Join(newDir, "poster.jpg")
		replacedFanart := filepath.Join(newDir, "fanart.jpg")
		primaryBackup := newVideo + ".dlbak.a1b2c3d4"
		fanartBackup := replacedFanart + ".dlbak.e5f6a7b8"

		require.NoError(t, fs.MkdirAll("/src", 0o755))
		require.NoError(t, fs.MkdirAll(newDir, 0o755))
		require.NoError(t, afero.WriteFile(fs, primaryBackup, []byte("prior-destination-video"), 0o644))
		require.NoError(t, afero.WriteFile(fs, fanartBackup, []byte("prior-fanart"), 0o644))
		require.NoError(t, afero.WriteFile(fs, replacedFanart, []byte("new-fanart"), 0o644))
		require.NoError(t, afero.WriteFile(fs, generatedPoster, []byte("generated-poster"), 0o644))
		require.NoError(t, afero.WriteFile(fs, newSub, []byte("subtitle-data"), 0o644))

		ledger := models.GeneratedFilesJSON{
			Delete: []string{generatedPoster},
			MoveBack: []models.FileMove{
				{OriginalPath: origSub, NewPath: newSub},
			},
			Replacements: []models.ReplacementEntry{
				{Destination: newVideo, Backup: primaryBackup},
				{Destination: replacedFanart, Backup: fanartBackup, Installed: true},
			},
		}
		op := &models.BatchFileOperation{
			ID:             10,
			BatchJobID:     "job-partial-1",
			MovieID:        "ABC-123",
			OriginalPath:   origVideo,
			NewPath:        newVideo,
			OperationType:  models.OperationTypeMove,
			NFOPath:        origNFO,
			NFOSnapshot:    "<movie><title>Restored</title></movie>",
			GeneratedFiles: models.MarshalLedgerJSON(ledger),
			RevertStatus:   models.RevertStatusApplied,
		}

		store := newPermissionContractStore(t)
		require.NoError(t, store.repo.Create(ctx, op))

		reverter := NewReverter(fs, store.repo)
		res, err := reverter.revertFile(ctx, op)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertOutcomeReverted, res.Outcome)
		assert.Contains(t, res.Error, "installed primary was missing")

		restoredPrior, rerr := afero.ReadFile(fs, newVideo)
		require.NoError(t, rerr)
		assert.Equal(t, "prior-destination-video", string(restoredPrior))

		restoredFanart, rerr := afero.ReadFile(fs, replacedFanart)
		require.NoError(t, rerr)
		assert.Equal(t, "prior-fanart", string(restoredFanart))

		_, posterErr := fs.Stat(generatedPoster)
		assert.True(t, os.IsNotExist(posterErr))

		restoredSub, rerr := afero.ReadFile(fs, origSub)
		require.NoError(t, rerr)
		assert.Equal(t, "subtitle-data", string(restoredSub))

		restoredNFO, rerr := afero.ReadFile(fs, origNFO)
		require.NoError(t, rerr)
		assert.Equal(t, "<movie><title>Restored</title></movie>", string(restoredNFO))
	})

	t.Run("in-place renamed missing primary combines NFO warning and does not remap cleanup dir", func(t *testing.T) {
		baseFS := afero.NewMemMapFs()
		curDir := "/lib/renamed"
		origDir := "/lib/original"
		newVideo := filepath.Join(curDir, "ABC-200.mp4")
		origVideo := filepath.Join(origDir, "orig.mp4")
		generatedPoster := filepath.Join(curDir, "poster.jpg")
		primaryBackup := newVideo + ".dlbak.f1e2d3c4"
		blockedNFO := filepath.Join(origDir, "ABC-200.nfo")

		require.NoError(t, baseFS.MkdirAll(curDir, 0o755))
		require.NoError(t, afero.WriteFile(baseFS, primaryBackup, []byte("prior-video"), 0o644))
		require.NoError(t, afero.WriteFile(baseFS, generatedPoster, []byte("generated-poster"), 0o644))
		fs := &failWritePathFS{Fs: baseFS, failPath: blockedNFO}

		ledger := models.GeneratedFilesJSON{
			Delete: []string{generatedPoster},
			Replacements: []models.ReplacementEntry{
				{Destination: newVideo, Backup: primaryBackup},
			},
		}
		op := &models.BatchFileOperation{
			ID:              11,
			BatchJobID:      "job-partial-2",
			MovieID:         "ABC-200",
			OriginalPath:    origVideo,
			NewPath:         newVideo,
			OperationType:   models.OperationTypeMove,
			InPlaceRenamed:  true,
			OriginalDirPath: origDir,
			NFOPath:         blockedNFO,
			NFOSnapshot:     "<movie/>",
			GeneratedFiles:  models.MarshalLedgerJSON(ledger),
			RevertStatus:    models.RevertStatusApplied,
		}

		store := newPermissionContractStore(t)
		require.NoError(t, store.repo.Create(ctx, op))

		res, err := NewReverter(fs, store.repo).revertFile(ctx, op)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, models.RevertOutcomeReverted, res.Outcome)
		assert.Contains(t, res.Error, "installed primary was missing")
		assert.Contains(t, res.Error, "NFO restore failed")

		_, posterErr := fs.Stat(generatedPoster)
		assert.True(t, os.IsNotExist(posterErr))
	})
}
