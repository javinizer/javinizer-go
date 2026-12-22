package downloader

import (
	"context"
	"errors"
	"fmt"
	"image/color"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func installOver(fs afero.Fs, staged, dest, op string, rec ReplacementRecorder, prov ...stagedInstallProvenance) (bool, bool, error) {
	return newLockedDownloader(fs).installOverwriting(context.Background(), staged, dest, downloadLedger{opID: op, recorder: rec}, prov...)
}

func closedHandle(fh afero.File) bool { _, err := fh.Stat(); return err != nil }

func memFix(t *testing.T, fs afero.Fs, seed string) (string, string) {
	t.Helper()
	dir := "/w25/" + t.Name()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	dest, staged := dir+"/poster.jpg", dir+"/.staged-download"
	mustWrite(t, fs, dest, seed)
	mustWrite(t, fs, staged, "new bytes from cdn")
	return staged, dest
}

func replaceDir(t *testing.T, fs afero.Fs, dir string) (string, string) {
	t.Helper()
	dest, staged := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.tmp")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	mustWrite(t, fs, dest, "original bytes")
	mustWrite(t, fs, staged, "new bytes")
	return dest, staged
}

func quarNames(t *testing.T, fs afero.Fs, dir string) []string {
	t.Helper()
	entries, err := afero.ReadDir(fs, dir)
	require.NoError(t, err)
	var names []string
	for _, e := range entries {
		if strings.Contains(e.Name(), rollbackQuarantineSuffix) {
			names = append(names, e.Name())
		}
	}
	return names
}

func writeBK(t *testing.T, fs afero.Fs, bk, body string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(filepath.Dir(bk), 0o755))
	mustWrite(t, fs, bk, body)
}

func stubPublishErr(t *testing.T, class error) {
	t.Helper()
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		return nil, class
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })
}

func wedgePublishSwap(t *testing.T, plant string) *bool {
	t.Helper()
	attacked := false
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		wedged := p.Publish
		p.Publish = func(fsys afero.Fs, src, dst string) error {
			if !attacked {
				attacked = true
				require.NoError(t, os.Rename(src, src+".w48-away"))
				mustWriteOS(t, src, plant)
			}
			return wedged(fsys, src, dst)
		}
		return prev(p)
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })
	return &attacked
}

func TestInstallOverwritingW48_BoundHandlesAndWindows(t *testing.T) {
	t.Run("replace leg re-binds consumed handle", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, dest, prov := stageWithHandle(t, fs, filepath.Join(t.TempDir(), "rebind"), "w48-genuine-rebind")
		require.NoError(t, prov.handle.Close())
		prov.handle = nil
		mustWriteOS(t, dest, "old")
		skipped, replaced, err := installOver(fs, staged, dest, "w48-rebind", &mockLedger{}, prov)
		require.NoError(t, err)
		require.True(t, !skipped && replaced)
		requireBodyOS(t, dest, "w48-genuine-rebind")
	})
	t.Run("pre-publish substitution closes handle", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, dest, prov := stageWithHandle(t, fs, t.TempDir(), "VALIDATED")
		if runtime.GOOS != "windows" {
			require.NoError(t, os.Rename(staged, staged+".hidden"))
		}
		mustWriteOS(t, staged, "VALIDATED-plant")
		skipped, replaced, err := installOver(fs, staged, dest, "", nil, prov)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.True(t, !skipped && !replaced && closedHandle(prov.handle))
		requireBodyOS(t, staged, "VALIDATED-plant")
		if runtime.GOOS != "windows" {
			requireBodyOS(t, staged+".hidden", "VALIDATED")
		}
		requireMissingOS(t, dest)
	})
	t.Run("mid-publish substitution create window", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, dest, prov := stageWithHandle(t, fs, t.TempDir(), "w48 validation-genuine")
		attacked, rec := wedgePublishSwap(t, "w48 window plant"), &mockLedger{}
		_, _, err := installOver(fs, staged, dest, "w48-window", rec, prov)
		require.Error(t, err)
		require.True(t, *attacked && closedHandle(prov.handle))
		requireBodyOS(t, dest, "w48 window plant")
		requireBodyOS(t, staged+".w48-away", "w48 validation-genuine")
		if runtime.GOOS == "windows" {
			require.ErrorIs(t, err, errStagedInputSubstituted)
			require.Empty(t, rec.getReleased())
		} else {
			require.NotErrorIs(t, err, errStagedInputSubstituted)
			require.Contains(t, err.Error(), "vanished before the publish bind")
			require.Len(t, rec.getReleased(), 1)
			requireMissingOS(t, rec.getReleased()[0].backupPath)
		}
	})
	t.Run("mid-publish substitution replace window", func(t *testing.T) {
		fs, dir := afero.NewOsFs(), t.TempDir()
		staged, dest, prov := stageWithHandle(t, fs, dir, "w48 replace genuine bytes")
		mustWriteOS(t, dest, "old poster bytes")
		attacked, rec := wedgePublishSwap(t, "w48 replace window plant"), &mockLedger{}
		skipped, replaced, err := installOver(fs, staged, dest, "w48-replace-window", rec, prov)
		require.True(t, *attacked && !skipped && replaced && closedHandle(prov.handle))
		if runtime.GOOS == "windows" {
			require.ErrorIs(t, err, errStagedInputSubstituted)
			requireBodyOS(t, dest, "w48 replace window plant")
			r, c, _, _, _ := rec.counts()
			require.True(t, r == 1 && c == 0 && len(rec.getReleased()) == 0)
			requireBodyOS(t, staged+".w48-away", "w48 replace genuine bytes")
			return
		}
		require.NoError(t, err)
		requireBodyOS(t, dest, "w48 replace genuine bytes")
		_, c, _, _, _ := rec.counts()
		require.Equal(t, 1, c)
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			require.NotContains(t, string(mustReadOS(t, filepath.Join(dir, e.Name()))), "w48 replace window plant")
		}
	})
}

func TestInstallOverwritingW48_RefusalClassRouting(t *testing.T) {
	verify := fmt.Errorf("w48: %w: planted", fsutil.ErrPublishStagedVerify)
	idBreak := fmt.Errorf("w48: %w", fsutil.ErrPublishStagedIdentityBreak)
	exhausted := fmt.Errorf("w48: %w: %w", fsutil.ErrPublishStagedExhausted, fsutil.ErrPublishStagedIdentityBreak)
	completed := fmt.Errorf("w48: %w: linked but unproven", fsutil.ErrPublishCompleted)
	for _, tc := range []struct {
		name string
		err  error
		sub  bool
	}{{"verify", verify, true}, {"identity break", idBreak, true}, {"exhausted", exhausted, true}, {"completed", completed, false}} {
		t.Run("create/"+tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			staged, dest, prov := stageWithHandle(t, fs, "/w48c/"+tc.name, "AAA")
			stubPublishErr(t, tc.err)
			skipped, replaced, err := installOver(fs, staged, dest, "", nil, prov)
			require.Error(t, err)
			require.False(t, skipped || replaced)
			if tc.sub {
				require.ErrorIs(t, err, errStagedInputSubstituted)
				requireBody(t, fs, staged, "AAA")
			} else {
				require.NotErrorIs(t, err, errStagedInputSubstituted)
				require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
			}
			requireMissing(t, fs, dest)
		})
	}
	for _, tc := range []struct {
		name string
		err  error
	}{{"verify", verify}, {"identity break", idBreak}} {
		t.Run("replace/"+tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			staged, dest, prov := stageWithHandle(t, fs, "/w48r/"+tc.name, "NEW")
			mustWrite(t, fs, dest, "old poster bytes")
			stubPublishErr(t, tc.err)
			rec := &mockLedger{}
			skipped, replaced, err := installOver(fs, staged, dest, "w48-"+tc.name, rec, prov)
			require.ErrorIs(t, err, errStagedInputSubstituted)
			require.True(t, !skipped && replaced && len(rec.getReleased()) == 1)
			requireBody(t, fs, dest, "old poster bytes")
			requireBody(t, fs, staged, "NEW")
		})
	}
}

func TestBindStagedAndCandidateProvenanceW48(t *testing.T) {
	t.Run("vanished", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, _, prov := stageWithHandle(t, fs, t.TempDir(), "w48-bind")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Remove(staged))
		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.True(t, bound == nil && errors.Is(err, os.ErrNotExist) && !errors.Is(err, errStagedInputSubstituted))
	})
	t.Run("directory occupant", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, _, prov := stageWithHandle(t, fs, t.TempDir(), "w48-bind")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Remove(staged))
		require.NoError(t, os.Mkdir(staged, 0o755))
		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.True(t, bound == nil && errors.Is(err, errStagedInputSubstituted))
	})
	t.Run("fd fstat mismatch", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, _, prov := stageWithHandle(t, fs, t.TempDir(), "VALID")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Rename(staged, staged+".hidden"))
		mustWriteOS(t, staged, "VALID-but-longer-substitute")
		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.True(t, bound == nil && errors.Is(err, errStagedInputSubstituted))
		requireBodyOS(t, staged, "VALID-but-longer-substitute")
	})
	t.Run("fd fstat failure", func(t *testing.T) {
		fs := newStatFailOpenFileFS(afero.NewMemMapFs(), errors.New("w48 fd stat wedge"))
		mustWrite(t, fs, "/staged", "AAA")
		bound, err := bindStagedProvenanceHandle(fs, "/staged", captureInstalledDestIdentity(fs, "/staged"))
		require.Nil(t, bound)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.Contains(t, err.Error(), "failed the publish bind fstat")
	})
	t.Run("symlink occupant refused", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink needs privilege on windows")
		}
		fs, dir := afero.NewOsFs(), t.TempDir()
		staged, _, prov := stageWithHandle(t, fs, dir, "VALID")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Remove(staged))
		target := filepath.Join(dir, "foreign-target")
		mustWriteOS(t, target, "foreign bytes")
		if err := os.Symlink(target, staged); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.True(t, bound == nil && errors.Is(err, errStagedInputSubstituted))
		li, _ := os.Lstat(staged)
		require.NotZero(t, li.Mode()&os.ModeSymlink)
	})
	t.Run("candidate legs", func(t *testing.T) {
		fs1 := newStatFailOpenFileFS(afero.NewMemMapFs(), errors.New("wedge"))
		mustWrite(t, fs1, "/c", "cropped")
		p1, err := bindCandidateProvenance(fs1, "/c", installedDestIdentity{})
		require.True(t, err == nil && p1.handle == nil && p1.identity.known)

		fs2 := newLstatFailFS(newStatFailOpenFileFS(afero.NewMemMapFs(), errors.New("wedge")), errors.New("lstat"))
		mustWrite(t, fs2, "/c", "cropped")
		p2, err := bindCandidateProvenance(fs2, "/c", installedDestIdentity{})
		require.True(t, errors.Is(err, errCandidateProvenanceUnprobeable) && !p2.identity.known && p2.handle == nil)

		fs3 := newSubstFS(afero.NewMemMapFs())
		mustWrite(t, fs3, "/c", "cropped")
		p3, err := bindCandidateProvenance(fs3, "/c", installedDestIdentity{})
		require.True(t, errors.Is(err, errStagedInputSubstituted) && !p3.identity.known && p3.handle == nil)
	})
	t.Run("OsFs cropped candidate bound install", func(t *testing.T) {
		srv, _ := serveBytes(t, "image/jpeg", twoToneSourceBytes(t))
		fs, dir := afero.NewOsFs(), t.TempDir()
		m := cropMovie("W48-OSFS", srv.URL+"/cover.jpg", nil, true)
		d := NewDownloader(srv.Client(), fs, posterCfg(), nil)
		dest := posterDest(d, m, dir)
		res, err := d.downloadPoster(context.Background(), m, dir, nil, true, nil, downloadLedger{})
		require.NoError(t, err)
		require.True(t, res.Downloaded && res.LocalPath == dest)
		_, w, h := decodeResultPoster(t, fs, dest)
		require.InDelta(t, 472, w, 3)
		require.Equal(t, 600, h)
		entries, _ := os.ReadDir(dir)
		require.Len(t, entries, 1)
	})
}

func TestInstallOverwriting_W14_W15_W16_W22_W25_W26(t *testing.T) {
	t.Run("w14a busy marker write failure and live busy skip", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest, staged := replaceDir(t, base, "/out/W14A")
		_, _, err := installOver(afero.NewReadOnlyFs(base), staged, dest, "w14a-err", &mockLedger{})
		require.Error(t, err)
		rel, err := fsutil.AcquireReplacementBusy(base, dest)
		require.NoError(t, err)
		defer rel()
		skipped, replaced, err := installOver(base, staged, dest, "w14a-busy", &mockLedger{})
		require.True(t, err == nil && skipped && replaced)
		requireBody(t, base, dest, "original bytes")
	})
	t.Run("w14b rearm backup stat failure", func(t *testing.T) {
		base, bk, sentinel := afero.NewMemMapFs(), "/out/W14B/poster.jpg.dlbak.0123", errors.New("stat wedged")
		require.ErrorIs(t, rearmReplacementBackup(newStatErrorFS(base, bk, sentinel), "/out/W14B/poster.jpg", bk), sentinel)
	})
	t.Run("w16 create publish churn bounds out", func(t *testing.T) {
		base, dest, staged := afero.NewMemMapFs(), "/out/W16/poster.jpg", "/out/W16/poster.tmp"
		require.NoError(t, base.MkdirAll("/out/W16", 0o755))
		mustWrite(t, base, staged, "new")
		fs := &hookLstaterFS{
			hookFS: hookFS{Fs: base, rename: func(o, n string) error {
				if filepath.Clean(n) == filepath.Clean(dest) {
					return &os.PathError{Op: "rename", Path: n, Err: os.ErrExist}
				}
				return base.Rename(o, n)
			}},
			lstat: func(n string) (os.FileInfo, bool, error) {
				if filepath.Clean(n) == filepath.Clean(dest) {
					return nil, false, os.ErrNotExist
				}
				return baseLstat(base, n)
			},
		}
		rec := &mockLedger{}
		skipped, replaced, err := installOver(fs, staged, dest, "w16-churn", rec)
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.ErrorContains(t, err, "foreign writers claimed the destination")
		require.True(t, !skipped && replaced && len(rec.get()) == 0)
		requireMissing(t, base, fsutil.ReplacementBusyPath(dest))
	})
	t.Run("w22 backup exhaustion and inspection error", func(t *testing.T) {
		resetBackupOrdinal(t)
		fs := afero.NewMemMapFs()
		dest, staged := replaceDir(t, fs, "/out/W22")
		for ord := uint64(1); ord <= backupNameClaimTries; ord++ {
			mustWrite(t, fs, backupCandidate(dest, "w22-exhaust", ord), "occupied")
		}
		rec := &mockLedger{}
		skipped, replaced, err := installOver(fs, staged, dest, "w22-exhaust", rec)
		require.ErrorContains(t, err, "backup names exhausted")
		require.True(t, !skipped && replaced && len(rec.get()) == 0)
		requireBody(t, fs, dest, "original bytes")

		sentinel := errors.New("candidate lstat wedged")
		wrapped := newLstatFS(fs, func(n string) (os.FileInfo, bool, error) {
			if strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".") {
				return nil, true, sentinel
			}
			return baseLstat(fs, n)
		})
		_, _, err = installOver(wrapped, staged, dest, "w22-err", &mockLedger{})
		require.ErrorIs(t, err, sentinel)
	})
	t.Run("w25 special destination refused", func(t *testing.T) {
		base, renamed := afero.NewMemMapFs(), false
		dest, staged := replaceDir(t, base, "/out/W25")
		fs := &hookFS{
			Fs: base,
			stat: func(n string) (os.FileInfo, error) {
				info, err := base.Stat(n)
				if err == nil && filepath.Clean(n) == filepath.Clean(dest) {
					return modeInfo{FileInfo: info, mode: os.ModeNamedPipe | info.Mode().Perm()}, nil
				}
				return info, err
			},
			rename: func(o, n string) error {
				if filepath.Clean(o) == filepath.Clean(dest) {
					renamed = true
				}
				return base.Rename(o, n)
			},
		}
		rec := &mockLedger{}
		skipped, replaced, err := installOver(fs, staged, dest, "w25-special", rec)
		require.True(t, err == nil && skipped && replaced && !renamed && len(rec.get()) == 0)
	})
	t.Run("w26 post-publish swap refuses rollback", func(t *testing.T) {
		base, fired := afero.NewMemMapFs(), false
		staged, dest := memFix(t, base, "old bytes on disk")
		fs := newRenameFS(base, func(o, n string) error {
			err := base.Rename(o, n)
			if err == nil && n == dest && strings.HasPrefix(filepath.Base(o), ".staged") {
				fired = true
				_ = base.Remove(dest)
				mustWrite(t, base, dest, "foreign writer longer payload")
			}
			return err
		})
		rec := &mockLedger{}
		skipped, replaced, err := installOver(fs, staged, dest, "w26-swap", rec)
		require.ErrorIs(t, err, fsutil.ErrPublishStagedIdentityBreak)
		require.ErrorContains(t, err, "rollback restore refused")
		require.True(t, fired && !skipped && replaced && len(rec.getReleased()) == 0)
		requireBody(t, base, dest, "foreign writer longer payload")
		requireBody(t, base, rec.firstRecord().backupPath, "old bytes on disk")
	})
}

func TestInstallOverwriting_CoverageW1B_AndPosterW1B(t *testing.T) {
	swapErr, recErr, restoreErr, statErr := errors.New("swap fail"), errors.New("record fail"), errors.New("restore fail"), errors.New("stat fail")
	t.Run("canceled and stat failure", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		skipped, replaced, err := newLockedDownloader(afero.NewMemMapFs()).installOverwriting(ctx, "/out/s", "/out/d", downloadLedger{})
		require.True(t, errors.Is(err, context.Canceled) && !skipped && replaced)
		_, _, err = installOver(newStatErrorFS(afero.NewMemMapFs(), "/out/stat.dest", statErr), "/out/s", "/out/stat.dest", "", nil)
		require.ErrorIs(t, err, statErr)
	})
	for _, tc := range []struct {
		name     string
		recErr   error
		failSwap bool
		wantErr  error
	}{{"record and restore failure", recErr, false, recErr}, {"replace and restore failure", nil, true, swapErr}} {
		t.Run(tc.name, func(t *testing.T) {
			base := afero.NewMemMapFs()
			dest, staged := replaceDir(t, base, "/out/"+tc.name)
			fs := newRenameFS(base, func(o, n string) error {
				if filepath.Clean(n) == filepath.Clean(dest) {
					if tc.failSwap && filepath.Clean(o) == filepath.Clean(staged) {
						return swapErr
					}
					if strings.Contains(o, backupSuffixForDest) {
						return restoreErr
					}
				}
				return base.Rename(o, n)
			})
			skipped, replaced, err := installOver(fs, staged, dest, "cov", &mockLedger{recordErr: tc.recErr})
			require.ErrorContains(t, err, tc.wantErr.Error())
			require.ErrorContains(t, err, restoreErr.Error())
			require.True(t, !skipped && replaced)
		})
	}
	t.Run("poster install error and skip", func(t *testing.T) {
		srv := serveJPEG(t, 600, 400, color.RGBA{A: 255})
		base, dest := afero.NewMemMapFs(), "/out/COV-W1B-poster.jpg"
		mustWrite(t, base, dest, "old")
		fs := newRenameFS(base, func(o, n string) error {
			if filepath.Clean(n) == filepath.Clean(dest) && strings.HasSuffix(o, ".crop.tmp") {
				return swapErr
			}
			return base.Rename(o, n)
		})
		m := &models.Movie{ID: "COV-W1B", Poster: models.PosterState{CoverURL: srv.URL + "/poster.jpg", ShouldCropPoster: true}}
		res, err := NewDownloader(srv.Client(), fs, posterCfg(), nil).WithDestLocks(fsutil.NewKeyedLockRegistry()).downloadPoster(context.Background(), m, "/out", nil, true, nil, downloadLedger{opID: "cov-poster-error", recorder: &mockLedger{}})
		require.ErrorContains(t, err, swapErr.Error())
		require.False(t, res.Downloaded || res.Replaced)
		requireBody(t, base, dest, "old")
		res2, err := NewDownloader(srv.Client(), base, posterCfg(), nil).WithDestLocks(fsutil.NewKeyedLockRegistry()).downloadPoster(context.Background(), m, "/out", nil, true, nil)
		require.True(t, err == nil && res2.Skipped && !res2.Downloaded)
	})
}

func TestCopyBackupToDestW25_AndRestoreStageW7(t *testing.T) {
	t.Run("symlink swap refused", func(t *testing.T) {
		if runtime.GOOS == "windows" || restoreSourceNoFollow == 0 {
			t.Skip("requires POSIX O_NOFOLLOW")
		}
		root, base, swapped := t.TempDir(), afero.NewOsFs(), false
		bk, victim, dest := filepath.Join(root, "backup.bin"), filepath.Join(root, "victim.bin"), filepath.Join(root, "dest.bin")
		mustWriteOS(t, bk, "old")
		mustWriteOS(t, victim, "protected")
		mustWriteOS(t, dest, "current")
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if filepath.Clean(n) == filepath.Clean(bk) && !swapped {
				swapped = true
				_ = base.Rename(bk, bk+".old")
				_ = os.Symlink(victim, bk)
			}
			return base.OpenFile(n, f, p)
		}}}
		require.ErrorIs(t, copyBackupToDest(fs, bk, dest), ErrRestoreSourceRefused)
		requireBodyOS(t, dest, "current")
		requireBodyOS(t, victim, "protected")
	})
	t.Run("identity swap refused", func(t *testing.T) {
		root, base, swapped := t.TempDir(), afero.NewOsFs(), false
		bk, repl, dest := filepath.Join(root, "backup.bin"), filepath.Join(root, "repl.bin"), filepath.Join(root, "dest.bin")
		mustWriteOS(t, bk, "old")
		mustWriteOS(t, repl, "other")
		mustWriteOS(t, dest, "current")
		info, _ := os.Stat(bk)
		if _, _, ok := restoreSourceIdentity(info); !ok {
			t.Skip("no source identity")
		}
		fs := newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
			if filepath.Clean(n) == filepath.Clean(bk) && !swapped {
				swapped = true
				_ = base.Rename(bk, bk+".old")
				_ = base.Rename(repl, bk)
			}
			return base.OpenFile(n, f, p)
		})
		require.ErrorIs(t, copyBackupToDest(fs, bk, dest), ErrRestoreSourceRefused)
		requireBodyOS(t, dest, "current")
		requireBodyOS(t, bk, "other")
	})
	t.Run("nofollow flag and symlink backup refused", func(t *testing.T) {
		if runtime.GOOS == "windows" || restoreSourceNoFollow == 0 {
			t.Skip("requires POSIX O_NOFOLLOW")
		}
		root, base, flags := t.TempDir(), afero.NewOsFs(), 0
		bk, victim, dest := filepath.Join(root, "backup.bin"), filepath.Join(root, "victim.bin"), filepath.Join(root, "dest.bin")
		mustWriteOS(t, bk, "old")
		mustWriteOS(t, dest, "current")
		fs := newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
			if filepath.Clean(n) == filepath.Clean(bk) {
				flags = f
			}
			return base.OpenFile(n, f, p)
		})
		require.NoError(t, copyBackupToDest(fs, bk, dest))
		require.NotZero(t, flags&restoreSourceNoFollow)
		requireBodyOS(t, dest, "old")
		_ = os.Remove(bk)
		mustWriteOS(t, victim, "protected")
		if err := os.Symlink(victim, bk); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		require.ErrorIs(t, copyBackupToDest(base, bk, dest), ErrRestoreSourceRefused)
	})
	t.Run("w7 restore stage symlink retry", func(t *testing.T) {
		root, base, from := t.TempDir(), afero.NewOsFs(), ""
		dest, victim := filepath.Join(root, "poster.jpg"), filepath.Join(root, "victim.bin")
		bk, link := dest+".dlbak.0123456789abcdef", dest+".dlrstr.1"
		mustWriteOS(t, victim, "victim-bytes")
		mustWriteOS(t, dest, "current")
		mustWriteOS(t, bk, "restored")
		if err := os.Symlink(victim, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		prev := restoreCopyOrdinal.Load()
		restoreCopyOrdinal.Store(0)
		t.Cleanup(func() { restoreCopyOrdinal.Store(prev) })
		require.NoError(t, copyBackupToDest(newRenameFS(base, func(o, n string) error {
			if filepath.Clean(n) == filepath.Clean(dest) {
				from = o
			}
			return base.Rename(o, n)
		}), bk, dest))
		require.Equal(t, dest+".dlrstr.2", from)
		requireBodyOS(t, victim, "victim-bytes")
		requireBodyOS(t, dest, "restored")
	})
}

func TestInstallOverwriting_ConfirmRollbackAndFactsW25_W31_W63(t *testing.T) {
	t.Run("w25 confirm rollback swaps", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		staged, dest := memFix(t, fs, "old bytes on disk")
		rec := &mockLedger{confirmErr: errors.New("wedged")}
		rec.confirmHook = func() { _ = fs.Remove(dest); mustWrite(t, fs, dest, "foreign") }
		_, _, err := installOver(fs, staged, dest, "w25-swap", rec)
		require.ErrorContains(t, err, "rollback restore refused")
		requireBody(t, fs, dest, "foreign")
		requireBody(t, fs, rec.firstRecord().backupPath, "old bytes on disk")
		require.Empty(t, rec.getReleased())

		fs2 := afero.NewMemMapFs()
		staged2, dest2 := memFix(t, fs2, "old bytes on disk")
		rec2 := &mockLedger{confirmErr: errors.New("wedged")}
		rec2.confirmHook = func() {
			bk := rec2.firstRecord().backupPath
			_ = fs2.Remove(bk)
			mustWrite(t, fs2, bk, "foreign backup")
		}
		_, _, err = installOver(fs2, staged2, dest2, "w25-f2", rec2)
		require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
		requireBody(t, fs2, dest2, "new bytes from cdn")
		requireBody(t, fs2, rec2.firstRecord().backupPath, "foreign backup")

		if runtime.GOOS != "windows" {
			tmp := t.TempDir()
			d3, s3, f3 := filepath.Join(tmp, "poster.jpg"), filepath.Join(tmp, ".staged"), filepath.Join(tmp, "foreign.jpg")
			mustWriteOS(t, s3, "new bytes, same length!")
			mustWriteOS(t, d3, "old poster bytes here.")
			mustWriteOS(t, f3, "new bytes, same length!")
			rec3 := &mockLedger{confirmErr: errors.New("wedged")}
			rec3.confirmHook = func() {
				info, _ := os.Lstat(d3)
				_ = os.Rename(f3, d3)
				_ = os.Chtimes(d3, info.ModTime(), info.ModTime())
			}
			_, _, err = installOver(afero.NewOsFs(), s3, d3, "w25-devino", rec3)
			require.ErrorContains(t, err, "rollback restore refused")
			requireBodyOS(t, rec3.firstRecord().backupPath, "old poster bytes here.")
		}
	})
	t.Run("w25 and w63 facts capture legs", func(t *testing.T) {
		base, sentinel := afero.NewMemMapFs(), errors.New("capture unavailable")
		fs := &hookFS{Fs: base, stat: func(n string) (os.FileInfo, error) {
			info, err := base.Stat(n)
			if err == nil && strings.Contains(n, ".dlbak.") && info != nil && info.Size() > 0 {
				return nil, sentinel
			}
			return info, err
		}}
		staged, dest := memFix(t, fs, "old bytes on disk")
		rec := &mockLedger{}
		_, _, err := installOver(fs, staged, dest, "w25-cap", rec)
		require.ErrorIs(t, err, sentinel)
		requireBody(t, fs, dest, "old bytes on disk")
		require.Empty(t, rec.get())

		mustWrite(t, base, "/bk", "payload")
		facts, err := captureReplacementBackupFacts(base, "/bk")
		require.True(t, err == nil && facts.Size == int64(len("payload")))
		for _, badFS := range []afero.Fs{
			newStatErrorFS(base, "/bk", errors.New("stat")),
			&hookFS{Fs: base, stat: func(string) (os.FileInfo, error) { return nil, nil }},
			newOpenFileFS(base, func(string, int, os.FileMode) (afero.File, error) { return nil, errors.New("open") }),
			newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
				fh, oerr := base.OpenFile(n, f, p)
				if oerr != nil {
					return nil, oerr
				}
				return &hookFile{File: fh, read: func([]byte) (int, error) { return 0, errors.New("read") }}, nil
			}),
		} {
			_, err = captureReplacementBackupFacts(badFS, "/bk")
			require.Error(t, err)
		}
	})
	t.Run("w63 sha256 verification legs", func(t *testing.T) {
		for _, tc := range []struct {
			name, sha        string
			replace, wantErr bool
		}{
			{"mismatch refuses", sha256Hex([]byte("AAAAAAAAAAAAAAAA")), true, true},
			{"match restores", sha256Hex([]byte("AAAAAAAAAAAAAAAA")), false, false},
			{"absent sha allows", "", true, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				mustWrite(t, fs, "/dest", "installed")
				mustWrite(t, fs, "/backup", "AAAAAAAAAAAAAAAA")
				info, _ := fs.Stat("/backup")
				mt := info.ModTime()
				facts := models.ReplacementBackupFacts{Size: info.Size(), ModUnix: mt.Unix(), SHA256: tc.sha}
				if tc.replace {
					mustWrite(t, fs, "/backup", "BBBBBBBBBBBBBBBB")
					require.NoError(t, fs.Chtimes("/backup", mt, mt))
				}
				_, err := copyBackupToDestBoundFacts(fs, "/backup", "/dest", &facts)
				if tc.wantErr {
					require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
					requireBody(t, fs, "/dest", "installed")
				} else {
					require.NoError(t, err)
				}
			})
		}
	})
	t.Run("w31 confirm rollback and quarantine legs", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		staged, dest := memFix(t, fs, "old bytes on disk")
		stubRestoredDestRecheck(t, func(fsys afero.Fs, target string, _ installedDestIdentity) bool {
			_ = fsys.Remove(target)
			mustWrite(t, fsys, target, "foreign")
			return false
		})
		rec := &mockLedger{fs: fs, confirmErr: errors.New("w31 confirm fail")}
		_, _, err := installOver(fs, staged, dest, "w31-dest", rec)
		require.ErrorContains(t, err, "no longer names the restored object")
		requireBody(t, fs, dest, "foreign")
		require.Len(t, rec.get(), 1)

		fs2 := afero.NewMemMapFs()
		staged2, dest2 := memFix(t, fs2, "old bytes on disk")
		rec2 := &mockLedger{fs: fs2, confirmErr: errors.New("w31 confirm fail")}
		stubRestoredDestRecheck(t, func(fsys afero.Fs, _ string, _ installedDestIdentity) bool {
			bk := rec2.firstRecord().backupPath
			_ = fsys.Remove(bk)
			mustWrite(t, fsys, bk, "foreign backup longer")
			return true
		})
		_, _, err = installOver(fs2, staged2, dest2, "w31-bk", rec2)
		require.ErrorContains(t, err, "backup cleanup failed")
		requireBody(t, fs2, rec2.firstRecord().backupPath, "foreign backup longer")
	})
	t.Run("w31 remove and recheck legs", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		bk, sentinel := "/w31rm/poster.jpg.dlbak.0123", errors.New("w31 stat wedged")
		mustWrite(t, fs, bk, "copied bytes")
		copied, _ := lstatBackupCandidate(fs, bk)
		hold, err := quarantineRollbackBackupForRemoval(newStatErrorFS(fs, bk, sentinel), bk, copied, "w31")
		require.True(t, hold == nil && errors.Is(err, sentinel))

		if runtime.GOOS != "windows" {
			osfs, dir := afero.NewOsFs(), t.TempDir()
			bkOS, foreign := filepath.Join(dir, "bk"), filepath.Join(dir, "foreign")
			mustWriteOS(t, bkOS, "copied bytes, exact length")
			ci, _ := lstatBackupCandidate(osfs, bkOS)
			mustWriteOS(t, foreign, "foreign plant, exact length")
			fi, _ := os.Lstat(foreign)
			require.NoError(t, os.Rename(foreign, bkOS))
			require.NoError(t, os.Chtimes(bkOS, ci.ModTime(), ci.ModTime()))
			h, qerr := quarantineRollbackBackupForRemoval(osfs, bkOS, ci, "w31")
			require.True(t, h == nil && qerr != nil)
			cur, _ := os.Lstat(bkOS)
			require.True(t, os.SameFile(cur, fi))
			_ = os.Remove(bkOS)
			require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), bkOS))
			h, qerr = quarantineRollbackBackupForRemoval(osfs, bkOS, ci, "w31")
			require.True(t, h == nil && qerr != nil)

			d2, b2 := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.4321")
			mustWriteOS(t, d2, "installed bytes")
			mustWriteOS(t, b2, "pre-existing bytes")
			facts, err := copyBackupToDestBound(osfs, b2, d2)
			require.NoError(t, err)
			bi, _ := os.Lstat(b2)
			require.True(t, os.SameFile(bi, facts.copied) && rollbackRestoredDestStillOurs(osfs, d2, facts.restored))
			f2 := filepath.Join(dir, "foreign.jpg")
			mustWriteOS(t, f2, "pre-existing bytes")
			_ = os.Rename(f2, d2)
			_ = os.Chtimes(d2, facts.restored.modTime, facts.restored.modTime)
			require.False(t, rollbackRestoredDestStillOurs(osfs, d2, facts.restored))
			_ = os.Remove(d2)
			require.False(t, rollbackRestoredDestStillOurs(osfs, d2, facts.restored))
			require.True(t, rollbackRestoredDestStillOurs(osfs, d2, installedDestIdentity{}))
		}
	})
}

func TestInstallOverwriting_W17_W21_W15_W36_W37_W7R_W7S(t *testing.T) {
	t.Run("w17 record failure collision", func(t *testing.T) {
		logs := captureLogs(t)
		resetBackupOrdinal(t)
		base := afero.NewMemMapFs()
		dest, staged := replaceDir(t, base, "/out/W17")
		recErr := errors.New("w17 record wedged")
		rec := &mockLedger{recordErr: recErr, recordHook: func() { mustWrite(t, base, dest, "foreign bytes") }}
		_, _, err := installOver(base, staged, dest, "w17", rec)
		require.ErrorIs(t, err, recErr)
		require.ErrorContains(t, err, "rollback restore refused")
		requireBody(t, base, dest, "foreign bytes")
		require.Contains(t, logs.String(), "refused")
	})
	t.Run("w21 publish completed marks clean", func(t *testing.T) {
		logs := captureLogs(t)
		base := afero.NewMemMapFs()
		dest, staged := replaceDir(t, base, "/out/W21-CLEAN")
		installErr, fired := errors.New("install wedged"), false
		fs := newRenameFS(base, func(o, n string) error {
			if filepath.Clean(n) == filepath.Clean(dest) && strings.HasSuffix(o, ".tmp") {
				return installErr
			}
			if !fired && strings.Contains(filepath.Base(o), ".dlrstr.") && strings.Contains(filepath.Base(n), backupSuffixForDest) {
				fired = true
				if err := base.Rename(o, n); err != nil {
					return err
				}
				return fmt.Errorf("publish: %w", fsutil.ErrPublishCompleted)
			}
			return base.Rename(o, n)
		})
		rec := &mockLedger{releaseErr: errors.New("release wedged")}
		_, _, err := installOver(fs, staged, dest, "w21-clean", rec)
		require.ErrorIs(t, err, installErr)
		require.Equal(t, models.RestorePendingKindClean, rec.getPendings()[0].kind)
		require.Contains(t, logs.String(), "marked restore-pending (clean)")
	})
	t.Run("w21 confirm staging open fail and mark fail", func(t *testing.T) {
		logs := captureLogs(t)
		base, opens := afero.NewMemMapFs(), 0
		dest, staged := replaceDir(t, base, "/out/W21-CNPLAIN")
		fs := newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
			if strings.Contains(filepath.Base(n), ".dlrstr.") && f&os.O_CREATE != 0 {
				opens++
				if opens > 1 {
					return nil, errors.New("rearm open wedged")
				}
			}
			return base.OpenFile(n, f, p)
		})
		rec := &mockLedger{confirmErr: errors.New("confirm outage"), releaseErr: errors.New("confirm outage")}
		_, _, err := installOver(fs, staged, dest, "w21-cnplain", rec)
		require.ErrorContains(t, err, "install-confirm")
		require.Equal(t, models.RestorePendingKindRearmRefused, rec.getPendings()[0].kind)
		require.Contains(t, logs.String(), "marked restore-pending (rearm-refused)")

		base2 := afero.NewMemMapFs()
		dest2, staged2 := replaceDir(t, base2, "/out/W21-TRIPLE")
		installErr, markErr := errors.New("install wedged"), errors.New("mark wedged")
		fs2 := &hookFS{
			Fs: base2,
			openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if strings.Contains(n, ".dlrstr.") {
					return nil, errors.New("rearm")
				}
				return base2.OpenFile(n, f, p)
			},
			rename: func(o, n string) error {
				if filepath.Clean(n) == filepath.Clean(dest2) && strings.HasSuffix(o, ".tmp") {
					return installErr
				}
				return base2.Rename(o, n)
			},
		}
		rec2 := &mockLedger{releaseErr: errors.New("release wedged"), markErr: markErr}
		_, _, err = installOver(fs2, staged2, dest2, "w21-triple", rec2)
		require.ErrorIs(t, err, installErr)
		require.True(t, len(rec2.get()) == 1 && len(rec2.getPendings()) == 0)
		require.Contains(t, logs.String(), markErr.Error())
	})
	t.Run("w15 create race", func(t *testing.T) {
		for _, tc := range []struct {
			name, op string
			wantSkip bool
		}{{"armed", "w15-race", false}, {"unarmed", "   ", true}} {
			t.Run(tc.name, func(t *testing.T) {
				resetBackupOrdinal(t)
				base, dir, landed := afero.NewMemMapFs(), "/out/W15-"+tc.name, false
				dest, staged := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.tmp")
				require.NoError(t, base.MkdirAll(dir, 0o755))
				mustWrite(t, base, staged, "new")
				fs := newRenameFS(base, func(o, n string) error {
					if !landed && filepath.Clean(n) == filepath.Clean(dest) {
						landed = true
						mustWrite(t, base, dest, "racer-bytes")
						return &os.PathError{Op: "rename", Path: n, Err: os.ErrExist}
					}
					return base.Rename(o, n)
				})
				rec := &mockLedger{}
				skipped, replaced, err := installOver(fs, staged, dest, tc.op, rec)
				require.True(t, err == nil && skipped == tc.wantSkip && replaced)
				if tc.wantSkip {
					requireBody(t, base, dest, "racer-bytes")
					require.Empty(t, rec.get())
				} else {
					requireBody(t, base, dest, "new")
					requireBody(t, base, rec.firstRecord().backupPath, "racer-bytes")
				}
			})
		}
	})
	t.Run("w36 swaps w37 plant w7r window and w7s symlinks", func(t *testing.T) {
		swapFs := func(base afero.Fs, swaps int) (*hookFS, *[]string) {
			var swapped []string
			return newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
				file, err := base.OpenFile(n, f, p)
				if err == nil && swaps != 0 && f&os.O_EXCL != 0 && strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".") {
					swapped = append(swapped, n)
					if swaps > 0 {
						swaps--
					}
					return &hookFile{File: file, close: func() error {
						if cerr := file.Close(); cerr != nil {
							return cerr
						}
						_ = base.Remove(n)
						return afero.WriteFile(base, n, []byte("foreign occupant"), 0o600)
					}}, nil
				}
				return file, err
			}), &swapped
		}
		resetBackupOrdinal(t)
		base := afero.NewMemMapFs()
		dest, staged := replaceDir(t, base, "/out/W36")
		fs, swapped := swapFs(base, 1)
		rec := &mockLedger{}
		_, _, err := installOver(fs, staged, dest, "w36-swap", rec)
		require.NoError(t, err)
		require.Len(t, *swapped, 1)
		requireBody(t, base, (*swapped)[0], "foreign occupant")

		resetBackupOrdinal(t)
		base2 := afero.NewMemMapFs()
		d2, s2 := replaceDir(t, base2, "/out/W36-ALL")
		fs2, sw2 := swapFs(base2, -1)
		_, _, err = installOver(fs2, s2, d2, "w36-all", &mockLedger{})
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Len(t, *sw2, backupNameClaimTries)

		if runtime.GOOS != "windows" {
			tmp := t.TempDir()
			cl, fg := filepath.Join(tmp, "claimed"), filepath.Join(tmp, "foreign")
			mustWriteOS(t, cl, "")
			mustWriteOS(t, fg, "")
			ci, _ := os.Lstat(cl)
			_ = os.Chtimes(fg, ci.ModTime(), ci.ModTime())
			_ = os.Remove(cl)
			_ = os.Rename(fg, cl)
			require.ErrorIs(t, overwriteBackupReservationStillOurs(afero.NewOsFs(), cl, ci), fsutil.ErrPublishCollision)
		}

		resetBackupOrdinal(t)
		base3, sentinel := afero.NewMemMapFs(), errors.New("stat wedged")
		d3, s3 := replaceDir(t, base3, "/out/W36-STAT")
		_, _, err = installOver(newOpenFileFS(base3, func(n string, f int, p os.FileMode) (afero.File, error) {
			fh, oerr := base3.OpenFile(n, f, p)
			if oerr == nil && f&os.O_EXCL != 0 && strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".") {
				return &hookFile{File: fh, stat: func() (os.FileInfo, error) { return nil, sentinel }}, nil
			}
			return fh, oerr
		}), s3, d3, "w36-stat", &mockLedger{})
		require.ErrorIs(t, err, sentinel)

		resetBackupOrdinal(t)
		base4, calls, victim := afero.NewMemMapFs(), 0, ""
		d4, s4 := replaceDir(t, base4, "/out/W37-PLANT")
		_, _, err = installOver(newLstatFS(base4, func(n string) (os.FileInfo, bool, error) {
			if strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".") {
				calls++
				if calls == 3 {
					victim = n
					_ = base4.Remove(n)
					mustWrite(t, base4, n, "foreign occupant")
				}
			}
			return baseLstat(base4, n)
		}), s4, d4, "w37-plant", &mockLedger{})
		require.ErrorIs(t, err, fsutil.ErrPublishCollision)
		require.Equal(t, 3, calls)
		requireBody(t, base4, victim, "foreign occupant")

		resetBackupOrdinal(t)
		base5 := afero.NewMemMapFs()
		d5, s5 := replaceDir(t, base5, "/out/W7R-WIN")
		occ := map[string]string{filepath.Clean(backupCandidate(d5, "w7r", 1)): "f1", filepath.Clean(backupCandidate(d5, "w7r", 2)): "f2"}
		rec5 := &mockLedger{}
		_, _, err = installOver(newOpenFileFS(base5, func(n string, f int, p os.FileMode) (afero.File, error) {
			if f&os.O_CREATE != 0 && f&os.O_EXCL != 0 {
				if v, ok := occ[filepath.Clean(n)]; ok {
					delete(occ, filepath.Clean(n))
					mustWrite(t, base5, n, v)
					return nil, os.ErrExist
				}
			}
			return base5.OpenFile(n, f, p)
		}), s5, d5, "w7r", rec5)
		require.NoError(t, err)
		require.Equal(t, backupCandidate(d5, "w7r", 3), rec5.firstRecord().backupPath)

		resetBackupOrdinal(t)
		base6, closeErr := afero.NewMemMapFs(), errors.New("close wedged")
		d6, s6 := replaceDir(t, base6, "/out/W7R-CLOSE")
		_, _, err = installOver(newOpenFileFS(base6, func(n string, f int, p os.FileMode) (afero.File, error) {
			fh, oerr := base6.OpenFile(n, f, p)
			if oerr == nil && f&os.O_EXCL != 0 && strings.Contains(n, backupSuffixForDest+".") {
				return &hookFile{File: fh, close: func() error { _ = fh.Close(); return closeErr }}, nil
			}
			return fh, oerr
		}), s6, d6, "w7r-close", &mockLedger{})
		require.ErrorIs(t, err, closeErr)

		if runtime.GOOS != "windows" {
			for _, live := range []bool{false, true} {
				root := t.TempDir()
				d, s, tgt := filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.tmp"), filepath.Join(root, "target.jpg")
				mustWriteOS(t, s, "new")
				if live {
					mustWriteOS(t, tgt, "real")
				}
				if err := os.Symlink(tgt, d); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				r := &mockLedger{}
				skipped, replaced, err := installOver(afero.NewOsFs(), s, d, "w7s", r)
				require.True(t, err == nil && skipped && replaced && len(r.get()) == 0)
			}
		}
		base7 := afero.NewMemMapFs()
		d7, s7 := replaceDir(t, base7, "/out/W7S-NIL")
		_, _, err = installOver(newLstatFS(base7, func(string) (os.FileInfo, bool, error) { return nil, true, nil }), s7, d7, "w7s-nil", &mockLedger{})
		require.ErrorContains(t, err, "no file information")
	})
}

type shortBody struct {
	ready     chan<- struct{}
	release   <-chan struct{}
	notified  bool
	remaining int
}

func (b *shortBody) Read(p []byte) (int, error) {
	if !b.notified {
		b.notified = true
		if b.ready != nil {
			b.remaining, p[0] = 1, 'x'
			b.ready <- struct{}{}
			<-b.release
			return 1, nil
		}
		return copy(p, "short"), nil
	}
	if b.remaining > 0 {
		p[0], b.remaining = 'y', 0
		return 1, io.EOF
	}
	return 0, io.EOF
}
func (b *shortBody) Close() error { return nil }

type truncTransport struct{}

func (truncTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{Status: "200 OK", StatusCode: http.StatusOK, Header: make(http.Header), ContentLength: 1000, Body: &shortBody{}}, nil
}

func TestOverwriteDownloadFlows(t *testing.T) {
	t.Run("empty body and length mismatch", func(t *testing.T) {
		srv, _ := serveBytes(t, "", nil)
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/output/TEST-001-fanart.jpg", "old bytes")
		out, err := NewDownloader(srv.Client(), fs, &Config{DownloadCover: true}, nil).Download(context.Background(), DownloadCmd{Movie: &models.Movie{ID: "TEST-001", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg"}}, DestDir: "/output", OverwriteExistingMedia: true})
		require.Error(t, err)
		requireBody(t, fs, "/output/TEST-001-fanart.jpg", "old bytes")
		assert.Contains(t, out.Results[0].Error.Error(), "0 bytes")
		_, err = NewDownloader(&http.Client{Transport: truncTransport{}}, fs, &Config{DownloadCover: true}, nil).Download(context.Background(), DownloadCmd{Movie: &models.Movie{ID: "TEST-001", Poster: models.PosterState{CoverURL: "http://unit.test/cover.jpg"}}, DestDir: "/output", OverwriteExistingMedia: true})
		require.Error(t, err)
		requireBody(t, fs, "/output/TEST-001-fanart.jpg", "old bytes")
	})
	t.Run("overwrite false cropped and part two", func(t *testing.T) {
		srv, hits := serveBytes(t, "application/octet-stream", []byte("new bytes"))
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/output/TEST-002-fanart.jpg", "old bytes")
		out, err := NewDownloader(srv.Client(), fs, &Config{DownloadCover: true}, nil).Download(context.Background(), DownloadCmd{Movie: &models.Movie{ID: "TEST-002", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg"}}, DestDir: "/output"})
		require.True(t, err == nil && hits.Load() == 0 && !out.Results[0].Downloaded && !out.Results[0].Replaced)

		jsrv := serveJPEG(t, 600, 400, color.RGBA{A: 255})
		out, err = NewDownloader(jsrv.Client(), fs, posterCfg(), nil).Download(context.Background(), DownloadCmd{Movie: &models.Movie{ID: "TEST-008", Poster: models.PosterState{CoverURL: jsrv.URL + "/cover.jpg", ShouldCropPoster: true}}, DestDir: "/output", OverwriteExistingMedia: true})
		require.NoError(t, err)
		path := nativePath("/output/TEST-008-poster.jpg")
		assert.Contains(t, out.CreatedPaths, path)
		assert.Contains(t, out.DownloadedPaths, path)
		assertNoUniqueTemps(t, fs, "/output")

		results, err := NewDownloader(srv.Client(), afero.NewMemMapFs(), &Config{DownloadActress: true}, nil).downloadAllWithExtrafanart(context.Background(), &models.Movie{ID: "TEST-013", Actresses: []models.Actress{{FirstName: "Test", LastName: "Actress", ThumbURL: srv.URL + "/actress.jpg"}}}, "/output", &MultipartInfo{IsMultiPart: true, PartNumber: 2}, false, true, &sync.Map{})
		require.NoError(t, err)
		found := false
		for _, r := range results {
			if r.Type == MediaTypeActress {
				found = r.Downloaded
			}
		}
		assert.True(t, found && hits.Load() == 1)
	})
	t.Run("stat error dedup race confirm rollback aside dir symlink", func(t *testing.T) {
		srv, hits := serveBytes(t, "application/octet-stream", []byte("shared"))
		statErr := errors.New("permission denied")
		res, err := NewDownloader(srv.Client(), newStatErrorFS(afero.NewMemMapFs(), "/output/TEST-005.jpg", statErr), &Config{DownloadCover: true}, nil).download(context.Background(), srv.URL+"/cover.jpg", nativePath("/output/TEST-005.jpg"), MediaTypeCover, true, nil)
		require.True(t, errors.Is(err, statErr) && hits.Load() == 0 && !res.Downloaded)

		fs, dedup := afero.NewMemMapFs(), &sync.Map{}
		d := NewDownloader(srv.Client(), fs, &Config{DownloadCover: true}, nil)
		var wg sync.WaitGroup
		for i := 0; i < 2; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = d.download(context.Background(), srv.URL+"/shared.jpg", "/output/shared.jpg", MediaTypeTrailer, true, dedup)
			}()
		}
		wg.Wait()
		assert.Equal(t, int32(1), hits.Load())
		res, err = d.download(context.Background(), srv.URL+"/shared.jpg", "/output/shared.jpg", MediaTypeTrailer, true, &sync.Map{}, downloadLedger{opID: "solo", recorder: &mockLedger{}})
		require.True(t, err == nil && res.Downloaded && res.Replaced && hits.Load() == 2)

		rec := &mockLedger{}
		for _, k := range []string{"a", "b"} {
			wg.Add(1)
			go func(key string) {
				defer wg.Done()
				_, _ = d.download(context.Background(), srv.URL+"/"+key, "/output/shared.jpg", MediaTypeCover, true, nil, downloadLedger{opID: "op-" + key, recorder: rec})
			}(k)
		}
		wg.Wait()
		assert.Len(t, rec.get(), 2)
		failRec := &mockLedger{confirmErr: errors.New("db wedged")}
		res, err = d.download(context.Background(), srv.URL+"/c.jpg", "/output/shared.jpg", MediaTypeCover, true, nil, downloadLedger{opID: "cnf", recorder: failRec})
		require.True(t, err != nil && !res.Downloaded && len(failRec.get()) == 0)

		mustWrite(t, fs, "/output/ASF.jpg", "old")
		_, err = NewDownloader(srv.Client(), newRenameFS(fs, func(s, dst string) error {
			if strings.Contains(s, "/output/ASF.jpg") || strings.Contains(dst, "/output/ASF.jpg") {
				return errors.New("rename wedged")
			}
			return fs.Rename(s, dst)
		}), &Config{DownloadCover: true}, nil).download(context.Background(), srv.URL+"/c.jpg", "/output/ASF.jpg", MediaTypeCover, true, nil, downloadLedger{opID: "asf", recorder: &mockLedger{}})
		require.ErrorContains(t, err, "set aside")
		require.NoError(t, fs.MkdirAll("/output/DIR", 0o755))
		mustWrite(t, fs, "/output/DIR/keep.txt", "keep")
		res, err = d.download(context.Background(), srv.URL+"/c.jpg", "/output/DIR", MediaTypeCover, true, nil, downloadLedger{opID: "dir", recorder: &mockLedger{}})
		require.True(t, err == nil && res.Skipped && !res.Downloaded)
		if runtime.GOOS != "windows" {
			tmp := t.TempDir()
			realP, linkP := filepath.Join(tmp, "real.jpg"), filepath.Join(tmp, "link.jpg")
			mustWriteOS(t, realP, "real")
			require.NoError(t, os.Symlink(realP, linkP))
			res, err = NewDownloader(srv.Client(), afero.NewOsFs(), &Config{DownloadCover: true}, nil).download(context.Background(), srv.URL+"/c.jpg", linkP, MediaTypeCover, true, nil, downloadLedger{opID: "sym", recorder: &mockLedger{}})
			require.True(t, err == nil && res.Skipped && !res.Downloaded)
			requireBodyOS(t, realP, "real")
		}
	})
	t.Run("unique temps without dedup", func(t *testing.T) {
		ready, release := make(chan struct{}, 2), make(chan struct{})
		var once sync.Once
		relAll := func() { once.Do(func() { close(release) }) }
		defer relAll()
		client := stubHTTPClient{fn: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: &shortBody{ready: ready, release: release}, Header: make(http.Header), ContentLength: 2, Request: req}, nil
		}}
		fs := afero.NewMemMapFs()
		d := NewDownloader(client, fs, &Config{}, nil)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				_, errs[idx] = d.download(context.Background(), "https://example.test/c.jpg", "/output/collision.jpg", MediaTypeTrailer, true, nil)
			}(i)
		}
		<-ready
		<-ready
		relAll()
		wg.Wait()
		require.True(t, errs[0] == nil && errs[1] == nil)
		assertNoUniqueTemps(t, fs, "/output")
	})
}

func TestRollbackBackupQuarantine_W30_W32_W34_W42_W44(t *testing.T) {
	t.Run("w34 open and stat faults", func(t *testing.T) {
		for _, tc := range []struct {
			name, want string
			openErr    error
			statFn     func() (os.FileInfo, error)
		}{
			{"reopen failure", "reopen wedged", errors.New("reopen wedged"), nil},
			{"stat failure", "stat wedged", nil, func() (os.FileInfo, error) { return nil, errors.New("stat wedged") }},
			{"shapeless", "not the regular file", nil, func() (os.FileInfo, error) { return nil, nil }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				base, bk := afero.NewMemMapFs(), "/w34/"+tc.name+"/bk.dlbak.0123"
				writeBK(t, base, bk, "old bytes")
				fs := &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
					if filepath.Clean(n) == filepath.Clean(bk) {
						if tc.openErr != nil {
							return nil, tc.openErr
						}
						real, oerr := base.OpenFile(n, os.O_RDONLY, 0)
						if oerr != nil {
							return nil, oerr
						}
						return &hookFile{File: real, stat: tc.statFn}, nil
					}
					return base.OpenFile(n, f, p)
				}}}
				hold, err := quarantineRollbackBackupForRemoval(fs, bk, nil, "w34")
				require.True(t, hold == nil && strings.Contains(err.Error(), tc.want))
				requireBody(t, base, bk, "old bytes")
			})
		}
		if runtime.GOOS != "windows" {
			osfs, dir := afero.NewOsFs(), t.TempDir()
			bk, other := filepath.Join(dir, "bk.dlbak.0123"), filepath.Join(dir, "foreign.bin")
			mustWriteOS(t, bk, "old bytes")
			mustWriteOS(t, other, "foreign bytes")
			fs := &hookLstaterFS{hookFS: hookFS{Fs: osfs, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if filepath.Clean(n) == filepath.Clean(bk) {
					return os.Open(other)
				}
				return osfs.OpenFile(n, f, p)
			}}}
			hold, err := quarantineRollbackBackupForRemoval(fs, bk, nil, "w34")
			require.True(t, hold == nil && strings.Contains(err.Error(), "opened object differs"))
		}
	})
	t.Run("w30 foreign reservation swap", func(t *testing.T) {
		base, bk, fired := afero.NewMemMapFs(), "/w30s/bk.dlbak.abcd", false
		writeBK(t, base, bk, "old")
		fs := newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
			fh, err := base.OpenFile(n, f, p)
			if err == nil && !fired && f&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) {
				fired = true
				return &hookFile{File: fh, close: func() error {
					cerr := fh.Close()
					if cerr == nil {
						_ = base.Remove(n)
						mustWrite(t, base, n, "foreign occupant")
					}
					return cerr
				}}, nil
			}
			return fh, err
		})
		hold, err := quarantineRollbackBackupForRemoval(fs, bk, nil, "w30")
		require.True(t, hold == nil && errors.Is(err, fsutil.ErrPublishCollision) && fired)
		requireBody(t, base, bk, "old")
	})
	t.Run("w30 moveback markfail", func(t *testing.T) {
		logs := captureLogs(t)
		fs := afero.NewMemMapFs()
		staged, dest := memFix(t, fs, "old bytes on disk")
		markErr, calls := errors.New("w30 marker store wedged"), 0
		rec := &mockLedger{fs: fs, confirmErr: errors.New("confirm fail"), markErr: markErr}
		stubRestoredDestRecheck(t, func(fsys afero.Fs, _ string, _ installedDestIdentity) bool {
			calls++
			if calls == 2 {
				mustWrite(t, fsys, rec.firstRecord().backupPath, "foreign claimant")
			}
			return calls == 1
		})
		_, _, err := installOver(fs, staged, dest, "w30-mm", rec)
		require.ErrorContains(t, err, "verified move-back failed")
		require.Contains(t, logs.String(), markErr.Error())
		require.Len(t, quarNames(t, fs, filepath.Dir(dest)), 1)
	})
	t.Run("w30 unlink moveback", func(t *testing.T) {
		base := afero.NewMemMapFs()
		fs := &hookFS{Fs: base, remove: func(n string) error {
			if strings.Contains(n, rollbackQuarantineSuffix) {
				if info, serr := base.Stat(n); serr == nil && info.Size() > 0 {
					mustWrite(t, base, strings.SplitN(n, rollbackQuarantineSuffix, 2)[0], "foreign claimant")
					return errors.New("unlink wedged")
				}
			}
			return base.Remove(n)
		}}
		staged, dest := memFix(t, fs, "old bytes on disk")
		rec := &mockLedger{fs: fs, confirmErr: errors.New("confirm fail")}
		_, _, err := installOver(fs, staged, dest, "w30-um", rec)
		require.ErrorIs(t, err, errRollbackQuarantineRestoreFailed)
		require.Equal(t, models.RestorePendingKindRearmRefused, rec.getPendings()[0].kind)
	})
	t.Run("w32 absent vanished and divergence", func(t *testing.T) {
		base, bk := afero.NewMemMapFs(), "/w32/bk.dlbak.abcd"
		h, err := quarantineRollbackBackupForRemoval(base, "/w32/never", nil, "w32")
		require.NoError(t, err)
		require.NoError(t, h.RemoveVerified())
		h.Restore()
		writeBK(t, base, bk, "old")
		h, err = quarantineRollbackBackupForRemoval(newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
			if n == bk {
				return nil, os.ErrNotExist
			}
			return base.OpenFile(n, f, p)
		}), bk, nil, "w32")
		require.NoError(t, err)
		require.NoError(t, h.RemoveVerified())
		h.Restore()

		fs2, calls := afero.NewMemMapFs(), 0
		staged, dest := memFix(t, fs2, "old bytes on disk")
		stubRestoredDestRecheck(t, func(afero.Fs, string, installedDestIdentity) bool { calls++; return calls == 1 })
		rec := &mockLedger{fs: fs2, confirmErr: errors.New("confirm fail")}
		_, _, err = installOver(fs2, staged, dest, "w32-div", rec)
		require.ErrorContains(t, err, "diverged after the backup was quarantined")
		requireBody(t, fs2, rec.firstRecord().backupPath, "old bytes on disk")
		require.Empty(t, quarNames(t, fs2, filepath.Dir(dest)))
	})
	t.Run("w42 handoff and w44 publish completed", func(t *testing.T) {
		runW42 := func(dir string, reoccupy bool) (string, string, string, afero.Fs, error) {
			base, bk, quar, takenName, claims, taken := afero.NewMemMapFs(), dir+"/poster.jpg.dlbak.abcd", "", "", 0, false
			writeBK(t, base, bk, "old")
			fs := &hookLstaterFS{hookFS: hookFS{
				Fs: base,
				openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
					if f&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) && !strings.Contains(n, ".vac.") {
						claims++
						if claims == 1 {
							quar = n
						} else if claims == 2 {
							takenName = n
						}
					}
					return base.OpenFile(n, f, p)
				},
				rename: func(o, n string) error {
					if o == quar && n == takenName && !taken {
						if !reoccupy {
							_ = base.Remove(o)
							mustWrite(t, base, o, "plant")
						}
						err := base.Rename(o, n)
						if err == nil {
							taken = true
							if reoccupy {
								mustWrite(t, base, o, "plant")
							}
						}
						return err
					}
					return base.Rename(o, n)
				},
			}}
			h, err := quarantineRollbackBackupForRemoval(fs, bk, nil, "w42")
			require.Nil(t, h)
			return bk, quar, takenName, base, err
		}
		b1, q1, _, fs1, err1 := runW42("/w42dh", false)
		require.ErrorIs(t, err1, fsutil.ErrPublishCollision)
		requireBody(t, fs1, b1, "old")
		requireBody(t, fs1, q1, "plant")

		b2, q2, t2, fs2, err2 := runW42("/w42dr", true)
		require.True(t, errors.Is(err2, fsutil.ErrPublishCollision) && errors.Is(err2, fsutil.ErrTakeAsideRestoreFailed))
		requireBody(t, fs2, b2, "old")
		requireBody(t, fs2, q2, "plant")
		info, _ := fs2.Stat(t2)
		require.Zero(t, info.Size())

		base3, seen, takenName, bk3 := afero.NewMemMapFs(), 0, "", "/w42ds/poster.jpg.dlbak.abcd"
		writeBK(t, base3, bk3, "old")
		h, err := quarantineRollbackBackupForRemoval(newOpenFileFS(base3, func(n string, f int, p os.FileMode) (afero.File, error) {
			if f&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) {
				seen++
				if seen == 2 {
					fh, oerr := base3.OpenFile(n, f, p)
					if oerr != nil {
						return nil, oerr
					}
					return &hookFile{File: fh, close: func() error {
						cerr := fh.Close()
						if cerr == nil {
							takenName = n
							_ = base3.Remove(n)
							mustWrite(t, base3, n, "foreign")
						}
						return cerr
					}}, nil
				}
			}
			return base3.OpenFile(n, f, p)
		}), bk3, nil, "w42")
		require.True(t, h == nil && errors.Is(err, fsutil.ErrTakeAsideForeign))
		requireBody(t, base3, takenName, "foreign")

		base4, bk4, quar4, claims4 := afero.NewMemMapFs(), "/w44ds/poster.jpg.dlbak.abcd", "", 0
		writeBK(t, base4, bk4, "old")
		fs4 := &hookFS{
			Fs: base4,
			openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if f&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix) && !strings.Contains(n, ".vac.") {
					claims4++
					if claims4 == 1 {
						quar4 = n
					}
				}
				return base4.OpenFile(n, f, p)
			},
			rename: func(o, n string) error {
				if n == quar4 && !strings.Contains(o, rollbackQuarantineSuffix) {
					if err := base4.Rename(o, n); err != nil {
						return err
					}
					_ = base4.Remove(quar4)
					mustWrite(t, base4, quar4, "foreign substitution")
					return fmt.Errorf("publish: %w: %w", fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
				}
				return base4.Rename(o, n)
			},
		}
		h, err = quarantineRollbackBackupForRemoval(fs4, bk4, nil, "w44")
		require.True(t, h == nil && strings.Contains(err.Error(), "refused") && !errors.Is(err, errRollbackQuarantineRestoreFailed))
		requireBody(t, base4, bk4, "foreign substitution")
		require.Empty(t, quarNames(t, base4, "/w44ds"))
	})
}
