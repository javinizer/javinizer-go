package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClaimBackupQuarantineNameDefaultReaderAndOpenNoFollow(t *testing.T) {
	fs := afero.NewMemMapFs()
	backup := "/bk/poster.jpg.dlbak"
	require.NoError(t, fs.MkdirAll("/bk", 0o755))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("orig"), 0o600))

	name, claim, err := ClaimBackupQuarantineName(fs, backup, nil, "")
	require.NoError(t, err)
	require.True(t, IsBackupQuarantineName(name))
	require.Equal(t, backup, OriginalBackupFromQuarantine(name))
	require.NotNil(t, claim)

	ReleaseBackupQuarantineReservation(fs, name, claim, "")
	_, err = fs.Stat(name)
	require.True(t, os.IsNotExist(err))

	f, err := OpenReadOnlyNoFollow(fs, backup)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	dir := t.TempDir()
	realFile := filepath.Join(dir, "file.bin")
	require.NoError(t, os.WriteFile(realFile, []byte("data"), 0o600))
	info, err := os.Stat(realFile)
	require.NoError(t, err)
	_, _, _ = StatIdentity(info)
}

func TestDurableStagingBindsHandleAndFlushesMetadata(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	source := filepath.Join(root, "source")
	stage := filepath.Join(root, "stage")
	require.NoError(t, os.WriteFile(source, []byte("synthetic"), 0600))
	stamp := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(source, stamp, stamp))
	sourceInfo, err := os.Stat(source)
	require.NoError(t, err)
	file, err := fs.OpenFile(stage, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	require.NoError(t, err)
	defer file.Close()
	_, err = file.Write([]byte("synthetic"))
	require.NoError(t, err)
	info, err := file.Stat()
	require.NoError(t, err)
	dev, ino, strong := BoundObjectIdentity(fs, stage, info)
	require.True(t, strong)
	require.NoError(t, SyncStagedMetadata(fs, file, sourceInfo))
	info, err = file.Stat()
	require.NoError(t, err)
	d2, i2, strong := BoundObjectIdentity(fs, stage, info)
	require.True(t, strong)
	require.Equal(t, dev, d2)
	require.Equal(t, ino, i2)
	require.Equal(t, sourceInfo.ModTime(), info.ModTime())
	require.Equal(t, sourceInfo.Mode().Perm(), info.Mode().Perm())
	mem := afero.NewMemMapFs()
	mf, err := mem.Create("stage")
	require.NoError(t, err)
	defer mf.Close()
	require.Error(t, SyncStagedMetadata(mem, mf, sourceInfo))
	old := stagedHandleChtimes
	t.Cleanup(func() { stagedHandleChtimes = old })
	stagedHandleChtimes = func(uintptr, time.Time, time.Time) error { return errors.New("timestamp refusal") }
	require.ErrorContains(t, SyncStagedMetadata(fs, file, sourceInfo), "timestamp refusal")
	stagedHandleChtimes = old
	require.NoError(t, file.Close())
	require.Error(t, SyncStagedMetadata(fs, file, sourceInfo))
}

func TestPublishNativeDirectoryNoReplace(t *testing.T) {
	for _, occupant := range []string{"absent", "file", "directory"} {
		t.Run(occupant, func(t *testing.T) {
			fs := afero.NewOsFs()
			parent := t.TempDir()
			source, target := filepath.Join(parent, "source"), filepath.Join(parent, "target")
			require.NoError(t, fs.MkdirAll(filepath.Join(source, "nested"), 0o755))
			require.NoError(t, afero.WriteFile(fs, filepath.Join(source, "nested", "keep.txt"), []byte("source content"), 0o644))
			before, err := fs.Stat(source)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, before))
			if occupant == "file" {
				require.NoError(t, afero.WriteFile(fs, target, []byte("foreign content"), 0o644))
			} else if occupant == "directory" {
				require.NoError(t, fs.MkdirAll(target, 0o755))
				require.NoError(t, afero.WriteFile(fs, filepath.Join(target, "keep.txt"), []byte("foreign content"), 0o644))
			}
			err = PublishNoReplace(fs, source, target)
			if occupant == "absent" {
				require.NoError(t, err)
				require.NoDirExists(t, source)
				after, err := fs.Stat(target)
				require.NoError(t, err)
				require.True(t, os.SameFile(before, after))
				require.FileExists(t, filepath.Join(target, "nested", "keep.txt"))
			} else {
				require.Error(t, err)
				require.FileExists(t, filepath.Join(source, "nested", "keep.txt"))
				foreign := target
				if occupant == "directory" {
					foreign = filepath.Join(target, "keep.txt")
				}
				body, readErr := afero.ReadFile(fs, foreign)
				require.NoError(t, readErr)
				require.Equal(t, "foreign content", string(body))
			}
		})
	}
}

func TestPublishNoReplaceW15_VirtualRacerAtRenameCollides(t *testing.T) {
	base := afero.NewMemMapFs()
	dst := "/out/W15-VR/poster.jpg"
	require.NoError(t, base.MkdirAll("/out/W15-VR", 0o755))
	require.NoError(t, afero.WriteFile(base, "/out/W15-VR/staged.tmp", []byte("staged"), 0o644))
	var landed bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !landed && filepath.Clean(newname) == filepath.Clean(dst) {
				landed = true
				if err := afero.WriteFile(base, dst, []byte("racer-bytes"), 0o644); err != nil {
					return err
				}
				return &os.PathError{Op: "rename", Path: newname, Err: os.ErrExist}
			}
			return base.Rename(oldname, newname)
		},
	}

	err := PublishNoReplace(fs, "/out/W15-VR/staged.tmp", dst)
	require.ErrorIs(t, err, ErrPublishCollision, "the exists-class rename refusal maps into the collision class")
	require.True(t, landed, "the injected race fired")

	got, readErr := afero.ReadFile(base, dst)
	require.NoError(t, readErr)
	require.Equal(t, "racer-bytes", string(got), "the racer's bytes are preserved")
	staged, readErr := afero.ReadFile(base, "/out/W15-VR/staged.tmp")
	require.NoError(t, readErr)
	require.Equal(t, "staged", string(staged))
}

func TestPublishNoReplaceW15_VirtualClassifyWedgeFailsClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/out/W15-VW/staged.tmp", []byte("staged"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/out/W15-VW/poster.jpg", []byte("old"), 0o644))
	wedge := errors.New("w15 classify wedged")
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat:  func(string) (os.FileInfo, bool, error) { return nil, false, wedge },
	}

	err := PublishNoReplace(fs, "/out/W15-VW/staged.tmp", "/out/W15-VW/poster.jpg")
	require.ErrorIs(t, err, wedge)
	require.NotErrorIs(t, err, ErrPublishCollision)
	require.Contains(t, err.Error(), "classify no-replace publish destination")
	got, readErr := afero.ReadFile(base, "/out/W15-VW/poster.jpg")
	require.NoError(t, readErr)
	require.Equal(t, "old", string(got), "an indeterminate destination is never clobbered")
}

func w30Stage(t *testing.T, fs afero.Fs, dest, suffix string, mode os.FileMode) (string, afero.File) {
	t.Helper()
	staged, fh, err := CreateExclusiveStagingFile(fs, dest, suffix, 3, mode)
	require.NoError(t, err)
	_, err = fh.Write([]byte("genuine staged bytes"))
	require.NoError(t, err)
	return staged, fh
}

func w30Ordinal(at uint64) func() uint64 {
	current := at
	return func() uint64 {
		current++
		return current
	}
}

func TestPublishStagedBoundW30_HappyPathNoReplace(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)

	err := PublishStagedBound(StagedPublish{
		FS: fs, Publish: PublishNoReplace, NoReplace: true,
		Staged: staged, Handle: fh, Dest: dest,
		ApplyTimes: false,
		Suffix:     ".rstr", NextOrdinal: w30Ordinal(4),
	})
	require.NoError(t, err)
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "genuine staged bytes", string(got))
	_, lerr := os.Lstat(staged)
	require.ErrorIs(t, lerr, os.ErrNotExist, "the staged name was consumed by the publish")
}

func TestPublishStagedBoundW30_HappyPathReplaceOverOccupied(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	require.NoError(t, os.WriteFile(dest, []byte("current bytes"), 0o644))
	staged, fh := w30Stage(t, fs, dest, ".dlrstr", 0o600)

	err := PublishStagedBound(StagedPublish{
		FS: fs, Publish: ReplaceFile, NoReplace: false,
		Staged: staged, Handle: fh, Dest: dest,
		ApplyTimes: false,
		Suffix:     ".dlrstr", NextOrdinal: w30Ordinal(4),
	})
	require.NoError(t, err)
	got, rerr := os.ReadFile(dest)
	require.NoError(t, rerr)
	require.Equal(t, "genuine staged bytes", string(got))
}

func TestPublishStagedBoundW30_HappyPathTimesLand(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	at := time.Date(2001, 2, 3, 4, 5, 6, 0, time.UTC)
	mt := time.Date(2002, 3, 4, 5, 6, 7, 0, time.UTC)

	err := PublishStagedBound(StagedPublish{
		FS: fs, Publish: PublishNoReplace, NoReplace: true,
		Staged: staged, Handle: fh, Dest: dest,
		Atime: at, Mtime: mt, ApplyTimes: true,
		Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	})
	require.NoError(t, err)
	info, serr := os.Stat(dest)
	require.NoError(t, serr)
	require.WithinDuration(t, mt, info.ModTime(), 2*time.Second,
		"the staged mtime survives the bound publish")
}

func TestPublishStagedBoundW30_VirtualFsPassthrough(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out/W30", 0o755))
	dest := "/out/W30/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)
	at := time.Date(2003, 4, 5, 6, 7, 8, 0, time.UTC)

	err := PublishStagedBound(StagedPublish{
		FS: fs, Publish: PublishNoReplace, NoReplace: true,
		Staged: staged, Handle: fh, Dest: dest,
		Atime: at, Mtime: at, ApplyTimes: true,
		Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
	})
	require.NoError(t, err)
	got, rerr := afero.ReadFile(fs, dest)
	require.NoError(t, rerr)
	require.Equal(t, "genuine staged bytes", string(got))
	info, serr := fs.Stat(dest)
	require.NoError(t, serr)
	require.WithinDuration(t, at, info.ModTime(), 2*time.Second,
		"the virtual leg still lands the staged times on the published name")
	_, lerr := fs.Stat(staged)
	require.ErrorIs(t, lerr, os.ErrNotExist)
}

func TestPublishStagedBoundW30_PublishErrorPassthrough(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out/W30P", 0o755))
	dest := "/out/W30P/poster.jpg"
	staged, fh := w30Stage(t, fs, dest, ".rstr", 0o640)

	sentinel := os.ErrPermission
	err := PublishStagedBound(StagedPublish{
		FS: fs, NoReplace: true,
		Publish: func(afero.Fs, string, string) error { return sentinel },
		Staged:  staged, Handle: fh, Dest: dest,
		Suffix: ".rstr", NextOrdinal: w30Ordinal(4),
		ApplyTimes: false,
	})
	require.ErrorIs(t, err, os.ErrPermission)
	require.NotErrorIs(t, err, ErrPublishStagedIdentityBreak,
		"a publish error is never reclassified as an identity break")
	_, lerr := fs.Stat(staged)
	require.NoError(t, lerr, "nothing was consumed — the caller's cleanup still sees the staged name")
}

func TestReplaceFileW13_VirtualFallbackKeepsBothErrorsUnwrappable(t *testing.T) {
	wedge := errors.New("restore rename wedged")
	fs := &hookFS{
		Fs:     afero.NewMemMapFs(),
		rename: func(_, _ string) error { return wedge },
	}

	err := replaceFileVirtualFallback(fs, "/out/staged.rstr.3", "/out/poster.jpg.dlbusy")
	require.Error(t, err)
	require.ErrorIs(t, err, wedge, "the filesystem wedge stays an unwrap target (wave-12 %v dropped it)")
	require.ErrorIs(t, err, ErrReplaceUnsupported, "the refusal classification joins the same chain")
	require.Equal(t,
		"replace existing destination unsupported: restore rename wedged",
		err.Error(), "both layers' text survives, matching the observed Windows CI chain wording")
}

func TestReplaceFileW13_VirtualFallbackSuccessReplacesDestination(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/out/staged.rstr.3", []byte("staged"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/out/poster.jpg", []byte("old"), 0o644))

	require.NoError(t, replaceFileVirtualFallback(fs, "/out/staged.rstr.3", "/out/poster.jpg"))
	got, err := afero.ReadFile(fs, "/out/poster.jpg")
	require.NoError(t, err)
	require.Equal(t, []byte("staged"), got)
	_, err = fs.Stat("/out/staged.rstr.3")
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestStagingIdentity_DefensiveLegs(t *testing.T) {
	assert.Nil(t, stagingIdentity(nil))

	fh := newStatFailFile(nil)
	assert.Nil(t, stagingIdentity(fh))
}

func newStatFailFile(base afero.File) *hookFile {
	return &hookFile{
		File: base,
		stat: func() (os.FileInfo, error) { return nil, errors.New("simulated stat failure") },
	}
}

func TestDiscardBound_NilIdentityKeepsBoth(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", nil, fsutil_cropErr("boom"))
	content, err := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
	require.NoError(t, err)
	assert.Equal(t, "staged", string(content))
}

func TestDiscardBound_VacateSwapPreservesSubstitution(t *testing.T) {
	base := afero.NewMemMapFs()
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean("/out/a.mp4.nrstg.9") {
				_ = base.Remove(oldname)
				_ = afero.WriteFile(base, oldname, []byte("substitute"), 0o644)
			}
			return base.Rename(oldname, newname)
		},
	}
	require.NoError(t, base.MkdirAll("/out", 0777))
	require.NoError(t, afero.WriteFile(base, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
	info, err := fs.Stat("/out/a.mp4.nrstg.9")
	require.NoError(t, err)

	discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("publish failed"))

	content, rerr := afero.ReadFile(base, "/out/a.mp4.nrstg.9")
	require.NoError(t, rerr)
	assert.Equal(t, "substitute", string(content))
	entries, derr := afero.ReadDir(base, "/out")
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".vac.", "no vac residue left")
	}
}

func TestDiscardBound_AbortLegsKeepStaged(t *testing.T) {
	t.Run("claim-fail", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)

		prev := takeAsideVacRandReader
		takeAsideVacRandReader = failingReaderR4{}
		t.Cleanup(func() { takeAsideVacRandReader = prev })

		discardStagedAfterFailedPublish(fs, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("pub failed"))
		content, _ := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
		assert.Equal(t, "staged", string(content))
	})

	t.Run("release-refuses-remove-vac-fails", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/out/a.mp4.nrstg.9", []byte("staged"), 0644))
		info, err := fs.Stat("/out/a.mp4.nrstg.9")
		require.NoError(t, err)

		wrapped := &hookFS{
			Fs: fs,
			remove: func(name string) error {
				if strings.Contains(name, ".vac.") {
					return errors.New("simulated release refusal")
				}
				return fs.Remove(name)
			},
		}
		discardStagedAfterFailedPublish(wrapped, "/out/a.mp4.nrstg.9", info, fsutil_cropErr("pub failed"))
		content, _ := afero.ReadFile(fs, "/out/a.mp4.nrstg.9")
		assert.Equal(t, "staged", string(content))
	})

}

type failingReaderR4 struct{}

func (f failingReaderR4) Read(p []byte) (int, error) { return 0, errors.New("rand reader disabled") }
