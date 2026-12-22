package downloader

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func w48Stage(t *testing.T, fs afero.Fs, dir, stagedBody string) (staged, dest string, prov stagedInstallProvenance) {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	staged = filepath.Join(dir, ".staged-download")
	dest = filepath.Join(dir, "poster.jpg")
	require.NoError(t, os.WriteFile(staged, []byte(stagedBody), 0o644))
	fh, err := fs.Open(staged)
	require.NoError(t, err)
	info, err := fh.Stat()
	require.NoError(t, err)
	return staged, dest, stagedInstallProvenance{identity: installedIdentityFromFileInfo(info), handle: fh}
}

func w48Closed(fh afero.File) bool {
	_, err := fh.Stat()
	return err != nil
}

func TestInstallOverwritingW48_BoundHandleInstallsEndToEnd(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()

	t.Run("replace leg with a consumed handle re-binds no-follow", func(t *testing.T) {
		staged, dest, prov := w48Stage(t, fs, filepath.Join(dir, "rebind"), "w48-genuine-rebind")
		require.NoError(t, prov.handle.Close())
		prov.handle = nil
		require.NoError(t, os.WriteFile(dest, []byte("old"), 0o644))

		ledger := &w45Ledger{}
		d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
		skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
			downloadLedger{opID: "w48-rebind", recorder: ledger}, prov)
		require.NoError(t, err)
		require.False(t, skipped)
		require.True(t, replaced)
		got, rerr := os.ReadFile(dest)
		require.NoError(t, rerr)
		require.Equal(t, "w48-genuine-rebind", string(got))
	})
}

func mustReadW48(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

func TestInstallOverwritingW48_PrePublishSubstitutionRefusedClosesHandle(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	staged, dest, prov := w48Stage(t, fs, dir, "VALIDATED")
	if runtime.GOOS == "windows" {
		require.NoError(t, os.WriteFile(staged, []byte("VALIDATED-plant"), 0o600))
	} else {
		require.NoError(t, os.Rename(staged, staged+".hidden"))
		require.NoError(t, os.WriteFile(staged, []byte("VALIDATED-plant"), 0o600))
	}

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{}, prov)
	require.Error(t, err)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	require.False(t, skipped)
	require.False(t, replaced)
	require.True(t, w48Closed(prov.handle))
	require.Equal(t, "VALIDATED-plant", string(mustReadW48(t, staged)), "the substitute is preserved, never unlinked")
	if runtime.GOOS != "windows" {
		require.Equal(t, "VALIDATED", string(mustReadW48(t, staged+".hidden")),
			"POSIX rename-away: the validated object survived under the attacker's name")
	}
	_, derr := os.Lstat(dest)
	require.True(t, os.IsNotExist(derr), "no byte ever flowed into the destination")
}

func TestInstallOverwritingW48_MidPublishSubstitutionOnCreateWindow(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	staged, dest, prov := w48Stage(t, fs, dir, "w48 validation-genuine")

	attacked := false
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		wedged := p.Publish
		p.Publish = func(fsys afero.Fs, src, dst string) error {
			if !attacked {
				attacked = true
				require.NoError(t, os.Rename(src, src+".w48-away"))
				require.NoError(t, os.WriteFile(src, []byte("w48 window plant"), 0o600))
			}
			return wedged(fsys, src, dst)
		}
		return prev(p)
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })

	ledger := &w45Ledger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w48-window", recorder: ledger}, prov)
	require.Error(t, err, "a window substitution never reports an installed success")
	require.True(t, attacked, "the verify→publish window wedge fired")

	if runtime.GOOS == "windows" {
		require.ErrorIs(t, err, errStagedInputSubstituted,
			"the closed-handle window substitution is the typed substitution refusal")
		require.Equal(t, "w48 window plant", string(mustReadW48(t, dest)),
			"the kernel-moved window plant is preserved at the destination name, byte-intact and never claimed as ours")
		require.Equal(t, "w48 validation-genuine", string(mustReadW48(t, staged+".w48-away")),
			"the validated object rode out the attack under the attacker's chosen name")
		require.Empty(t, ledger.released, "the create leg journalized nothing — no entry to retract")
		require.True(t, w48Closed(prov.handle))
		return
	}

	require.NotErrorIs(t, err, errStagedInputSubstituted,
		"the reclassified plant left the staged name VANISHED when the replace leg re-bound — the documented indeterminate error, not a proven-substitution reading of the plant")
	require.Contains(t, err.Error(), "vanished before the publish bind")

	require.Equal(t, "w48 window plant", string(mustReadW48(t, dest)),
		"the kernel-moved window plant is preserved at the destination name, byte-intact and never claimed as ours")
	require.Equal(t, "w48 validation-genuine", string(mustReadW48(t, staged+".w48-away")),
		"the validated object rode out the attack under the attacker's chosen name")
	require.Len(t, ledger.released, 1, "the armed journal entry was retracted with the rollback restore")
	_, berr := os.Lstat(ledger.released[0])
	require.True(t, os.IsNotExist(berr), "the set-aside was consumed by the restore-aside")
	require.True(t, w48Closed(prov.handle))
}

func TestInstallOverwritingW48_MidPublishSubstitutionOnReplaceRepublishesGenuine(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	staged, dest, prov := w48Stage(t, fs, dir, "w48 replace genuine bytes")
	require.NoError(t, os.WriteFile(dest, []byte("old poster bytes"), 0o644))

	attacked := false
	prev := publishStagedBoundFn
	publishStagedBoundFn = func(p fsutil.StagedPublish) (os.FileInfo, error) {
		wedged := p.Publish
		p.Publish = func(fsys afero.Fs, src, dst string) error {
			if !attacked {
				attacked = true
				require.NoError(t, os.Rename(src, src+".w48-away"))
				require.NoError(t, os.WriteFile(src, []byte("w48 replace window plant"), 0o600))
			}
			return wedged(fsys, src, dst)
		}
		return prev(p)
	}
	t.Cleanup(func() { publishStagedBoundFn = prev })

	ledger := &w45Ledger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w48-replace-window", recorder: ledger}, prov)
	require.True(t, attacked)
	require.False(t, skipped)

	if runtime.GOOS == "windows" {
		require.Error(t, err)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.True(t, replaced)
		require.Equal(t, "w48 replace window plant", string(mustReadW48(t, dest)),
			"the window plant is preserved at the destination byte-intact — the refused rollback never clobbers it")
		require.Equal(t, 1, ledger.records)
		require.Equal(t, 0, ledger.confirmed, "no success was ever confirmed")
		require.Empty(t, ledger.released, "the armed entry stays armed against the retained backup")
		require.True(t, w48Closed(prov.handle))
		var backupBodies []string
		entries, derr := os.ReadDir(dir)
		require.NoError(t, derr)
		awayFound := false
		for _, e := range entries {
			body, _ := os.ReadFile(filepath.Join(dir, e.Name()))
			if strings.Contains(e.Name(), ".dlbak.") {
				backupBodies = append(backupBodies, string(body))
			}
			if e.Name() == filepath.Base(staged)+".w48-away" {
				awayFound = true
				require.Equal(t, "w48 replace genuine bytes", string(body),
					"the validated object survived under the attacker's chosen name")
			}
		}
		require.Equal(t, []string{"old poster bytes"}, backupBodies,
			"the retained backup keeps the pre-existing bytes recoverable")
		require.True(t, awayFound)
		return
	}

	require.NoError(t, err, "the restage loop republished the validated object through the window attack")
	require.True(t, replaced)
	require.Equal(t, "w48 replace genuine bytes", string(mustReadW48(t, dest)),
		"the destination provably holds the validated object — the reverify caught the plant and the restage republished ours")
	require.Equal(t, 1, ledger.confirmed)
	require.True(t, w48Closed(prov.handle))
	entries, derr := os.ReadDir(dir)
	require.NoError(t, derr)
	for _, e := range entries {
		body, _ := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NotContains(t, string(body), "w48 replace window plant", "no surviving directory entry carries attacker bytes")
	}
}

func wedgeBoundPublishClassW48(t *testing.T, class error) {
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

func TestInstallOverwritingW48_BoundPublishRefusalClassRouting(t *testing.T) {
	verify := fmt.Errorf("w48: %w: planted", fsutil.ErrPublishStagedVerify)
	identityBreak := fmt.Errorf("w48: %w", fsutil.ErrPublishStagedIdentityBreak)
	exhausted := fmt.Errorf("w48: %w: %w", fsutil.ErrPublishStagedExhausted, fsutil.ErrPublishStagedIdentityBreak)
	completed := fmt.Errorf("w48: %w: linked but unproven", fsutil.ErrPublishCompleted)

	t.Run("create leg classes", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			class       error
			substituted bool
		}{
			{"staged verify failure", verify, true},
			{"post-publish identity break", identityBreak, true},
			{"republish budget exhausted", exhausted, true},
			{"completed-carrying publish error", completed, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				staged, dest, prov := w48StageMem(t, fs, "/w48c/"+tc.name, "AAA")
				wedgeBoundPublishClassW48(t, tc.class)

				d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
				skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{}, prov)
				require.Error(t, err)
				require.False(t, skipped)
				require.False(t, replaced)
				if tc.substituted {
					require.ErrorIs(t, err, errStagedInputSubstituted)
					require.Equal(t, "AAA", string(mustReadDownloaderW7(t, fs, staged)),
						"the unproven staged name is preserved byte-intact, never unlinked")
				} else {
					require.NotErrorIs(t, err, errStagedInputSubstituted, "non-refusal classes ride through verbatim")
					require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
				}
				exists, derr := afero.Exists(fs, dest)
				require.NoError(t, derr)
				require.False(t, exists)
			})
		}
	})

	t.Run("replace leg classes ride the publish-failure compensation", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			class error
		}{
			{"staged verify failure", verify},
			{"post-publish identity break", identityBreak},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				staged, dest, prov := w48StageMem(t, fs, "/w48r/"+tc.name, "NEW")
				require.NoError(t, afero.WriteFile(fs, dest, []byte("old poster bytes"), 0o644))
				wedgeBoundPublishClassW48(t, tc.class)

				ledger := &w45Ledger{}
				d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
				skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
					downloadLedger{opID: "w48-" + tc.name, recorder: ledger}, prov)
				require.Error(t, err)
				require.ErrorIs(t, err, errStagedInputSubstituted)
				require.False(t, skipped)
				require.True(t, replaced)
				require.Equal(t, "old poster bytes", string(mustReadDownloaderW7(t, fs, dest)),
					"the set-aside restore returned the pre-existing destination bytes")
				require.Len(t, ledger.released, 1, "the armed journal entry was retracted with the rollback")
				require.Equal(t, "NEW", string(mustReadDownloaderW7(t, fs, staged)),
					"the unproven staged name is preserved byte-intact")
			})
		}
	})
}

func w48StageMem(t *testing.T, fs afero.Fs, dir, stagedBody string) (staged, dest string, prov stagedInstallProvenance) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	dest = dir + "/poster.jpg"
	staged = dir + "/.staged-download"
	require.NoError(t, afero.WriteFile(fs, staged, []byte(stagedBody), 0o644))
	fh, err := fs.Open(staged)
	require.NoError(t, err)
	info, err := fh.Stat()
	require.NoError(t, err)
	return staged, dest, stagedInstallProvenance{identity: installedIdentityFromFileInfo(info), handle: fh}
}

func TestBindStagedProvenanceHandleW48(t *testing.T) {

	t.Run("vanished name is indeterminate, never the substitution sentinel", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, _, prov := w48Stage(t, fs, t.TempDir(), "w48-bind")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Remove(staged))

		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.Nil(t, bound)
		require.Error(t, err)
		require.Contains(t, err.Error(), "vanished before the publish bind")
		require.ErrorIs(t, err, os.ErrNotExist)
		require.NotErrorIs(t, err, errStagedInputSubstituted)
	})

	t.Run("no-follow open refusal is the proven-substitution posture", func(t *testing.T) {
		fs := afero.NewOsFs()
		staged, _, prov := w48Stage(t, fs, t.TempDir(), "w48-bind")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Remove(staged))
		require.NoError(t, os.Mkdir(staged, 0o755))
		defer func() { _ = os.Remove(staged) }()

		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.Nil(t, bound)
		require.ErrorIs(t, err, errStagedInputSubstituted, "an openable-but-wrong-shaped occupant can never serve as the byte source")
	})

	t.Run("fd fstat≠record refuses and preserves the substitute", func(t *testing.T) {
		fs := afero.NewOsFs()
		dir := t.TempDir()
		staged, _, prov := w48Stage(t, fs, dir, "VALID")
		require.NoError(t, prov.handle.Close())
		require.NoError(t, os.Rename(staged, staged+".hidden"))
		require.NoError(t, os.WriteFile(staged, []byte("VALID-but-longer-substitute"), 0o600))

		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		require.Nil(t, bound)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.Equal(t, "VALID-but-longer-substitute", string(mustReadW48(t, staged)))
	})

	t.Run("fd fstat failure is refuse-closed", func(t *testing.T) {
		fs := newW48StatFailOpenFileFs(afero.NewMemMapFs())
		require.NoError(t, afero.WriteFile(fs, "/staged", []byte("AAA"), 0o644))
		rec := stagedInstallProvenance{identity: captureInstalledDestIdentity(fs, "/staged")}

		bound, err := bindStagedProvenanceHandle(fs, "/staged", rec.identity)
		require.Nil(t, bound)
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.Contains(t, err.Error(), "failed the publish bind fstat")
	})
}

func newW48OpenFileFailFs(base afero.Fs, err error) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flags int, perm os.FileMode) (afero.File, error) {
			if flags&os.O_WRONLY == 0 && flags&os.O_RDWR == 0 && flags&os.O_CREATE == 0 {
				return nil, err
			}
			return base.OpenFile(name, flags, perm)
		},
	}
}

func newW48StatFailOpenFileFs(base afero.Fs) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flags int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flags, perm)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: file,
				stat: func() (os.FileInfo, error) { return nil, errors.New("w48 fd stat wedge") },
			}, nil
		},
	}
}

func newW57LstatFailFs(base afero.Fs) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(string) (os.FileInfo, bool, error) {
			return nil, false, errors.New("w57 lstat wedge")
		},
	}
}

type w54SubstInfo struct{ os.FileInfo }

func (w54SubstInfo) Size() int64 { return 9999 }

func newW54SubstFs(base afero.Fs) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flags int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flags, perm)
			if err != nil {
				return nil, err
			}
			return &hookFile{
				File: file,
				stat: func() (os.FileInfo, error) {
					info, serr := file.Stat()
					if serr != nil {
						return nil, serr
					}
					return w54SubstInfo{FileInfo: info}, nil
				},
			}, nil
		},
	}
}

func TestBindCandidateProvenanceW48(t *testing.T) {

	t.Run("fd stat failure degrades to the recorded-only posture", func(t *testing.T) {
		fs := newW48StatFailOpenFileFs(afero.NewMemMapFs())
		require.NoError(t, afero.WriteFile(fs, "/candidate", []byte("cropped"), 0o644))

		prov, err := bindCandidateProvenance(fs, "/candidate", installedDestIdentity{})
		require.NoError(t, err, "a Lstat-known candidate with a failed fstat degrades, never fails closed")
		require.Nil(t, prov.handle)
		require.True(t, prov.identity.known)
	})

	t.Run("unprobeable fstat on an openable candidate refuses closed", func(t *testing.T) {
		fs := newW57LstatFailFs(newW48StatFailOpenFileFs(afero.NewMemMapFs()))
		require.NoError(t, afero.WriteFile(fs, "/candidate-w57", []byte("cropped"), 0o644))

		prov, err := bindCandidateProvenance(fs, "/candidate-w57", installedDestIdentity{})
		require.ErrorIs(t, err, errCandidateProvenanceUnprobeable)
		require.False(t, prov.identity.known, "Lstat wedged → no path identity handed down")
		require.Nil(t, prov.handle, "the wedged fd is closed on the refusal")
	})

	t.Run("fstat diverges from the Lstat snapshot refuses typed", func(t *testing.T) {
		fs := newW54SubstFs(afero.NewMemMapFs())
		require.NoError(t, afero.WriteFile(fs, "/candidate", []byte("cropped"), 0o644))
		prov, err := bindCandidateProvenance(fs, "/candidate", installedDestIdentity{})
		require.ErrorIs(t, err, errStagedInputSubstituted)
		require.False(t, prov.identity.known, "nothing verifiable is handed down on the substitution refusal")
		require.Nil(t, prov.handle)
	})
}

func TestDownloadPosterW48_OsFsCroppedCandidateBoundInstall(t *testing.T) {
	server := serveTwoToneSource(t)

	fs := afero.NewOsFs()
	destDir := t.TempDir()
	movie := w42CropMovie("W48-OSFS", server.URL+"/cover.jpg")
	d := NewDownloader(server.Client(), fs, w42CropPosterConfig(), nil)
	dest := d.pathResolver.ResolvePosterPath(movie, nil, true, d.buildTemplateContext(movie, nil), destDir)

	result, err := d.downloadPoster(context.Background(), movie, destDir, nil, true, nil, downloadLedger{})
	require.NoError(t, err)
	require.True(t, result.Downloaded)
	require.Equal(t, dest, result.LocalPath)

	_, w, h := decodeResultPoster(t, fs, dest)
	require.InDelta(t, 472, w, 3, "the bound install published the cropped candidate")
	require.Equal(t, 600, h)

	entries, rerr := os.ReadDir(destDir)
	require.NoError(t, rerr)
	require.Len(t, entries, 1, "both scratch names reaped — no held handle wedged a cleanup")
	require.Equal(t, filepath.Base(dest), entries[0].Name())
}

func TestBindStagedProvenanceHandleW48_SymlinkOccupantRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs privileges on windows")
	}
	fs := afero.NewOsFs()
	dir := t.TempDir()
	staged, _, prov := w48Stage(t, fs, dir, "VALID")
	require.NoError(t, prov.handle.Close())
	require.NoError(t, os.Remove(staged))
	target := filepath.Join(dir, "foreign-target")
	require.NoError(t, os.WriteFile(target, []byte("foreign bytes"), 0o644))
	if err := os.Symlink(target, staged); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
	require.Nil(t, bound)
	require.ErrorIs(t, err, errStagedInputSubstituted)
	linkInfo, lerr := os.Lstat(staged)
	require.NoError(t, lerr)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink, "the planted link stays byte-intact — never followed, never unlinked")
}

func TestInstallOverwritingW14A_BusyMarkerWriteFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W14A-DL-ERR/poster.jpg"
	staged := "/out/W14A-DL-ERR/poster.tmp"
	require.NoError(t, base.MkdirAll("/out/W14A-DL-ERR", 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
	d := NewDownloader(nil, afero.NewReadOnlyFs(base), &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w14a-marker-error", recorder: &armedTestLedger{}})
	require.Error(t, err)
}

func TestInstallOverwritingW14A_LiveBusyRefusesSecondProcess(t *testing.T) {
	fs := afero.NewMemMapFs()
	dest := "/out/W14A-DL-BUSY/poster.jpg"
	staged := "/out/W14A-DL-BUSY/poster.tmp"
	require.NoError(t, fs.MkdirAll("/out/W14A-DL-BUSY", 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("new"), 0o644))
	busyRelease, err := fsutil.AcquireReplacementBusy(fs, dest)
	require.NoError(t, err)

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w14a-second", recorder: &armedTestLedger{}})
	require.NoError(t, err)
	require.True(t, skipped)
	require.True(t, replaced)
	got, readErr := afero.ReadFile(fs, dest)
	require.NoError(t, readErr)
	require.Equal(t, "old", string(got))
	busyRelease()
}

var (
	covW14BReleaseErr = errors.New("w14b release wedged")
	covW14BInstallErr = errors.New("w14b staged install wedged")
	covW14BRearmErr   = errors.New("w14b re-arm staging wedged")
	covW14BStatErr    = errors.New("w14b backup stat wedged")
)

type covW14BReleaseFailingLedger struct {
	*armedTestLedger
	releaseErr error
	releases   int
}

func (l *covW14BReleaseFailingLedger) ReleaseReplacement(context.Context, string, string, string) error {
	l.releases++
	return l.releaseErr
}

func TestRearmReplacementBackup_BackupStatFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	backup := "/out/W14B-STAT/poster.jpg.dlbak.0123456789abcdef"
	fs := &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if filepath.Clean(name) == filepath.Clean(backup) {
				return nil, covW14BStatErr
			}
			return base.Stat(name)
		},
	}

	err := rearmReplacementBackup(fs, "/out/W14B-STAT/poster.jpg", backup)
	require.ErrorIs(t, err, covW14BStatErr)
}

func newCovW14BRearmFailureFS(base afero.Fs, dest string) *hookFS {
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, ".dlrstr.") {
				return nil, covW14BRearmErr
			}
			return base.OpenFile(name, flag, perm)
		},
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) && strings.HasSuffix(oldname, ".tmp") {
				return covW14BInstallErr
			}
			return base.Rename(oldname, newname)
		},
	}
}

func TestInstallOverwritingW16_CreatePublishChurnBoundsOut(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/out/W16-CHURN"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	fs := &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if filepath.Clean(newname) == filepath.Clean(dest) {
					return &os.PathError{Op: "rename", Path: newname, Err: os.ErrExist}
				}
				return base.Rename(oldname, newname)
			},
		},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if filepath.Clean(name) == filepath.Clean(dest) {
				return nil, false, os.ErrNotExist
			}
			return base.(afero.Lstater).LstatIfPossible(name)
		},
	}
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w16-churn", recorder: recorder})
	require.ErrorIs(t, err, fsutil.ErrPublishCollision, "the bound carries the collision class")
	require.ErrorContains(t, err, "foreign writers claimed the destination")
	require.False(t, skipped)
	require.True(t, replaced)

	require.Equal(t, "new", string(mustReadDownloaderW7(t, base, staged)),
		"the install failed before the staged bytes installed")
	require.Empty(t, recorder.get(), "no backup was ever journaled")
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist, "the busy marker is released even on the churn bound")
}

var (
	covW1BSwapErr    = errors.New("coverage swap failure")
	covW1BRecordErr  = errors.New("coverage record failure")
	covW1BRestoreErr = errors.New("coverage restore failure")
	covW1BStatErr    = errors.New("coverage stat failure")
)

func newCovW1BCloseErrorFile(base afero.File, err error) *hookFile {
	return &hookFile{
		File: base,
		close: func() error {
			_ = base.Close()
			return err
		},
	}
}

func newCovW1BInstallFS(base afero.Fs, dest, staged string, failReplace, failRestore bool) *hookFS {
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) {
				if failReplace && filepath.Clean(oldname) == filepath.Clean(staged) {
					return covW1BSwapErr
				}
				if failRestore && strings.Contains(oldname, backupSuffixForDest) {
					return covW1BRestoreErr
				}
			}
			return base.Rename(oldname, newname)
		},
	}
}

type covW1BRecorder struct {
	recordErr  error
	releaseErr error
	releases   int
}

func (r *covW1BRecorder) RecordReplacement(context.Context, string, string, string, ...models.ReplacementBackupFacts) error {
	return r.recordErr
}

func (r *covW1BRecorder) ConfirmReplacement(context.Context, string, string, string) error {
	return nil
}

func (r *covW1BRecorder) ReleaseReplacement(context.Context, string, string, string) error {
	r.releases++
	return r.releaseErr
}

func (r *covW1BRecorder) MarkReplacementRestorePendingKind(context.Context, string, string, string, string) error {
	return nil
}

func covW1BDownloader(fs afero.Fs) *Downloader {
	return NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
}

func TestInstallOverwriting_CoverageW1B(t *testing.T) {
	t.Run("canceled after lock", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		d := covW1BDownloader(fs)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		skipped, replaced, err := d.installOverwriting(ctx, "/out/staged", "/out/dest", downloadLedger{})
		require.ErrorIs(t, err, context.Canceled)
		require.False(t, skipped)
		require.True(t, replaced)
	})

	t.Run("stat failure", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/stat-error.dest"
		fs := &hookFS{
			Fs: base,
			stat: func(name string) (os.FileInfo, error) {
				if filepath.Clean(name) == filepath.Clean(dest) {
					return nil, covW1BStatErr
				}
				return base.Stat(name)
			},
		}
		d := covW1BDownloader(fs)

		_, _, err := d.installOverwriting(context.Background(), "/out/staged", dest, downloadLedger{})
		require.ErrorIs(t, err, covW1BStatErr)
		require.Contains(t, err.Error(), "failed to stat destination")
	})

	t.Run("record failure and restore failure", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/record-restore.dest"
		staged := "/out/record-restore.staged"
		require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
		require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
		fs := newCovW1BInstallFS(base, dest, "", false, true)
		d := covW1BDownloader(fs)
		recorder := &covW1BRecorder{recordErr: covW1BRecordErr}

		skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
			downloadLedger{opID: "cov-record-restore", recorder: recorder})
		require.ErrorIs(t, err, covW1BRecordErr)
		require.Contains(t, err.Error(), covW1BRestoreErr.Error())
		require.False(t, skipped)
		require.True(t, replaced)
		_, statErr := base.Stat(dest)
		require.ErrorIs(t, statErr, os.ErrNotExist)
	})

	t.Run("replace failure and restore failure", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dest := "/out/swap-restore.dest"
		staged := "/out/swap-restore.staged"
		require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
		require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
		fs := newCovW1BInstallFS(base, dest, staged, true, true)
		d := covW1BDownloader(fs)
		recorder := &covW1BRecorder{}

		skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
			downloadLedger{opID: "cov-swap-restore", recorder: recorder})
		require.Error(t, err)
		require.Contains(t, err.Error(), covW1BSwapErr.Error())
		require.Contains(t, err.Error(), covW1BRestoreErr.Error())
		require.False(t, skipped)
		require.True(t, replaced)
	})

}

func covW1BPosterServer() *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		img := image.NewRGBA(image.Rect(0, 0, 600, 400))
		_ = jpeg.Encode(w, img, &jpeg.Options{Quality: 90})
	}))
}

func covW1BPosterDownloader(fs afero.Fs, client *http.Client) *Downloader {
	return NewDownloader(client, fs, &Config{
		DownloadPoster: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			PosterFormat: "<ID>-poster.jpg",
		},
	}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
}

func TestDownloadPoster_CoverageW1B(t *testing.T) {
	t.Run("install error result", func(t *testing.T) {
		server := covW1BPosterServer()
		defer server.Close()

		base := afero.NewMemMapFs()
		destDir := "/out"
		dest := "/out/COV-W1B-poster.jpg"
		require.NoError(t, base.MkdirAll(destDir, 0o755))
		require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
		fs := &hookFS{
			Fs: base,
			rename: func(oldname, newname string) error {
				if filepath.Clean(newname) == filepath.Clean(dest) && strings.HasSuffix(oldname, ".crop.tmp") {
					return covW1BSwapErr
				}
				return base.Rename(oldname, newname)
			},
		}
		d := covW1BPosterDownloader(fs, server.Client())
		recorder := &covW1BRecorder{}
		movie := &models.Movie{ID: "COV-W1B", Poster: models.PosterState{
			CoverURL:         server.URL + "/poster.jpg",
			ShouldCropPoster: true,
		}}

		result, err := d.downloadPoster(context.Background(), movie, destDir, nil, true, nil,
			downloadLedger{opID: "cov-poster-error", recorder: recorder})
		require.ErrorContains(t, err, covW1BSwapErr.Error())
		require.ErrorContains(t, result.Error, covW1BSwapErr.Error())
		require.False(t, result.Downloaded)
		require.False(t, result.Replaced)
		require.Empty(t, result.LocalPath)
		got, readErr := afero.ReadFile(base, dest)
		require.NoError(t, readErr)
		require.Equal(t, []byte("old"), got)
	})

	t.Run("skipped result", func(t *testing.T) {
		server := covW1BPosterServer()
		defer server.Close()

		fs := afero.NewMemMapFs()
		destDir := "/out"
		dest := "/out/COV-W1B-poster.jpg"
		require.NoError(t, fs.MkdirAll(destDir, 0o755))
		require.NoError(t, afero.WriteFile(fs, dest, []byte("old"), 0o644))
		d := covW1BPosterDownloader(fs, server.Client())
		movie := &models.Movie{ID: "COV-W1B", Poster: models.PosterState{
			CoverURL:         server.URL + "/poster.jpg",
			ShouldCropPoster: true,
		}}

		result, err := d.downloadPoster(context.Background(), movie, destDir, nil, true, nil)
		require.NoError(t, err)
		require.True(t, result.Skipped)
		require.False(t, result.Downloaded)
		require.Equal(t, dest, filepath.ToSlash(result.LocalPath))
		got, readErr := afero.ReadFile(fs, dest)
		require.NoError(t, readErr)
		require.Equal(t, []byte("old"), got)
	})
}

func resetBackupOrdinalW22(t *testing.T) {
	t.Helper()
	previous := backupOrdinal.Load()
	backupOrdinal.Store(0)
	t.Cleanup(func() { backupOrdinal.Store(previous) })
}

func backupCandidateW22(dest, opID string, ordinal uint64) string {
	return fsutil.HiddenSiblingPath(dest, backupSuffixForDest+"."+sha1hex8(opID)+"."+strconv.FormatUint(ordinal, 16))
}

func TestInstallOverwritingW22_BackupNameExhaustionFailsClosed(t *testing.T) {
	resetBackupOrdinalW22(t)
	fs := afero.NewMemMapFs()
	dir := "/out/W22-EXHAUST"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	opID := "w22-exhaust"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("new"), 0o644))
	for ordinal := uint64(1); ordinal <= backupNameClaimTries; ordinal++ {
		require.NoError(t, afero.WriteFile(fs, backupCandidateW22(dest, opID, ordinal), []byte("occupied"), 0o600))
	}

	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: opID, recorder: recorder,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "backup names exhausted")
	require.False(t, skipped)
	require.True(t, replaced)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
	require.Empty(t, recorder.get(), "failed claim must not arm the ledger")
	_, markerErr := fs.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist)
}

func TestInstallOverwritingW22_BackupCandidateInspectionErrorFailsClosed(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/out/W22-CANDIDATE-ERROR"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("new"), 0o644))
	sentinel := errors.New("candidate lstat wedged")
	wrapped := &hookLstaterFS{
		hookFS: hookFS{Fs: fs},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if strings.Contains(filepath.ToSlash(name), backupSuffixForDest+".") {
				return nil, true, sentinel
			}
			if ls, ok := fs.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := fs.Stat(name)
			return info, false, err
		},
	}

	d := NewDownloader(nil, wrapped, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w22-candidate-error", recorder: &armedTestLedger{},
	})
	require.ErrorIs(t, err, sentinel)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
}

type w25ModeInfo struct {
	os.FileInfo
	mode os.FileMode
}

func (i w25ModeInfo) Mode() os.FileMode { return i.mode }

func TestInstallOverwritingW25_SpecialDestinationRefusedBeforeRename(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W25-SPECIAL/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	var renamed bool
	fs := &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			info, err := base.Stat(name)
			if err == nil && filepath.Clean(name) == filepath.Clean(dest) {
				return w25ModeInfo{FileInfo: info, mode: os.ModeNamedPipe | info.Mode().Perm()}, nil
			}
			return info, err
		},
		rename: func(oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(dest) {
				renamed = true
			}
			return base.Rename(oldname, newname)
		},
	}
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w25-special", recorder: recorder,
	})
	require.NoError(t, err)
	require.True(t, skipped)
	require.True(t, replaced)
	require.False(t, renamed, "special destination must not be moved into a backup")
	require.Empty(t, recorder.get(), "special destination must not be journaled")
	require.Equal(t, "old", string(mustReadDownloaderW7(t, base, dest)))
}

type w25ConfirmRollbackLedger struct {
	*armedTestLedger
	fs                 afero.Fs
	confirmErr         error
	releaseErr         error
	releaseCalls       int
	releaseSawNoBackup bool
}

func (l *w25ConfirmRollbackLedger) ConfirmReplacement(context.Context, string, string, string) error {
	return l.confirmErr
}

func (l *w25ConfirmRollbackLedger) ReleaseReplacement(ctx context.Context, opID, dest, backup string) error {
	l.releaseCalls++
	_, statErr := l.fs.Stat(backup)
	l.releaseSawNoBackup = os.IsNotExist(statErr)
	if l.releaseErr != nil {
		return l.releaseErr
	}
	return l.armedTestLedger.ReleaseReplacement(ctx, opID, dest, backup)
}

func newW25NilLstatFs(base afero.Fs) *hookLstaterFS {
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat:  func(string) (os.FileInfo, bool, error) { return nil, true, nil },
	}
}

func TestCopyBackupToDestW25_SymlinkSwapRefusedAndDestinationUntouched(t *testing.T) {
	if runtime.GOOS == "windows" || restoreSourceNoFollow == 0 {
		t.Skip("symlink swap requires POSIX no-follow support")
	}

	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	oldBackup := backup + ".old"
	victim := filepath.Join(root, "victim.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(victim, []byte("protected"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))

	base := afero.NewOsFs()
	var swapped bool
	fs := &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
				if filepath.Clean(name) == filepath.Clean(backup) && !swapped {
					swapped = true
					if err := base.Rename(backup, oldBackup); err != nil {
						return nil, err
					}
					if err := os.Symlink(victim, backup); err != nil {
						return nil, err
					}
				}
				return base.OpenFile(name, flag, perm)
			},
		},
	}
	err := copyBackupToDest(fs, backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
	require.Equal(t, "protected", string(mustReadDownloaderW7(t, fs, victim)))
	info, statErr := os.Lstat(backup)
	require.NoError(t, statErr)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
}

func TestCopyBackupToDestW25_IdentitySwapRefused(t *testing.T) {
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	replacement := filepath.Join(root, "replacement.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(replacement, []byte("other"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	info, err := os.Stat(backup)
	require.NoError(t, err)
	if _, _, ok := restoreSourceIdentity(info); !ok {
		t.Skip("platform does not expose source identity")
	}

	base := afero.NewOsFs()
	var swapped bool
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(backup) && !swapped {
				swapped = true
				if err := base.Rename(backup, backup+".old"); err != nil {
					return nil, err
				}
				if err := base.Rename(replacement, backup); err != nil {
					return nil, err
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}
	err = copyBackupToDest(fs, backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, fs, dest)))
	require.Equal(t, "other", string(mustReadDownloaderW7(t, fs, backup)))
}

func TestCopyBackupToDestW25_NoFollowFlagIsPassed(t *testing.T) {
	if runtime.GOOS == "windows" || restoreSourceNoFollow == 0 {
		t.Skip("target has no portable O_NOFOLLOW flag")
	}
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(backup, []byte("old"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	base := afero.NewOsFs()
	var flags int
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if filepath.Clean(name) == filepath.Clean(backup) {
				flags = flag
			}
			return base.OpenFile(name, flag, perm)
		},
	}

	require.NoError(t, copyBackupToDest(fs, backup, dest))
	require.NotZero(t, flags&restoreSourceNoFollow)
	require.Equal(t, "old", string(mustReadDownloaderW7(t, fs, dest)))
}

func TestCopyBackupToDestW25_SymlinkBackupRefusedBeforeOpen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	backup := filepath.Join(root, "backup.bin")
	victim := filepath.Join(root, "victim.bin")
	dest := filepath.Join(root, "dest.bin")
	require.NoError(t, os.WriteFile(victim, []byte("protected"), 0o640))
	require.NoError(t, os.WriteFile(dest, []byte("current"), 0o644))
	if err := os.Symlink(victim, backup); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	err := copyBackupToDest(afero.NewOsFs(), backup, dest)
	require.ErrorIs(t, err, ErrRestoreSourceRefused)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, afero.NewOsFs(), dest)))
	require.Equal(t, "protected", string(mustReadDownloaderW7(t, afero.NewOsFs(), victim)))
}

func newCovW7DownloaderRenameFS(base afero.Fs, dest string) (*hookFS, *string) {
	var renamedFrom string
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) {
				renamedFrom = oldname
			}
			return base.Rename(oldname, newname)
		},
	}, &renamedFrom
}

func resetDownloaderRestoreCounterForW7(t *testing.T) {
	t.Helper()
	previous := restoreCopyOrdinal.Load()
	restoreCopyOrdinal.Store(0)
	t.Cleanup(func() { restoreCopyOrdinal.Store(previous) })
}

func TestDownloaderCoverageW7_RestoreStageSymlinkRetry(t *testing.T) {
	baseDir := t.TempDir()
	dest := filepath.Join(baseDir, "poster.jpg")
	backup := dest + ".dlbak.0123456789abcdef"
	victim := filepath.Join(baseDir, "victim.bin")
	link := dest + ".dlrstr.1"
	if err := os.WriteFile(victim, []byte("victim-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(backup, []byte("restored"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
	resetDownloaderRestoreCounterForW7(t)

	fs, renamedFrom := newCovW7DownloaderRenameFS(afero.NewOsFs(), dest)
	require.NoError(t, copyBackupToDest(fs, backup, dest))
	require.Equal(t, dest+".dlrstr.2", *renamedFrom, "symlink slot must be skipped")
	require.Equal(t, "victim-bytes", string(mustReadDownloaderW7(t, fs, victim)))
	require.Equal(t, "restored", string(mustReadDownloaderW7(t, fs, dest)))
	info, err := os.Lstat(link)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the colliding symlink must remain a symlink")
}

func mustReadDownloaderW7(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return data
}

type w25JournalEntry struct {
	dest   string
	backup string
	facts  []models.ReplacementBackupFacts
}

type w25Ledger struct {
	mu          sync.Mutex
	records     []w25JournalEntry
	released    []string
	confirmed   int
	pendings    int
	confirmErr  error
	confirmHook func()
}

func (l *w25Ledger) RecordReplacement(_ context.Context, _, dest, backup string, facts ...models.ReplacementBackupFacts) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, w25JournalEntry{dest: dest, backup: backup, facts: append([]models.ReplacementBackupFacts(nil), facts...)})
	return nil
}

func (l *w25Ledger) ConfirmReplacement(context.Context, string, string, string) error {
	if l.confirmHook != nil {
		l.confirmHook()
	}
	l.mu.Lock()
	l.confirmed++
	l.mu.Unlock()
	return l.confirmErr
}

func (l *w25Ledger) ReleaseReplacement(_ context.Context, _, _, backup string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.released = append(l.released, backup)
	return nil
}

func (l *w25Ledger) MarkReplacementRestorePendingKind(context.Context, string, string, string, string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pendings++
	return nil
}

func (l *w25Ledger) recordCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.records)
}

func (l *w25Ledger) firstRecord() w25JournalEntry {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.records[0]
}

func w25InstallFixture(t *testing.T, fs afero.Fs, destSeed []byte) (staged, dest string) {
	t.Helper()
	dir := t.Name()
	require.NoError(t, fs.MkdirAll("/w25/"+dir, 0o755))
	dest = "/w25/" + dir + "/poster.jpg"
	require.NoError(t, afero.WriteFile(fs, dest, destSeed, 0o644))
	staged = "/w25/" + dir + "/.staged-download"
	require.NoError(t, afero.WriteFile(fs, staged, []byte("new bytes from cdn"), 0o644))
	return staged, dest
}

func TestInstallOverwritingW25_ConfirmRollbackForeignSwapRefused(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	foreign := []byte("a foreign writer planted these bytes mid-window")
	staged, dest := w25InstallFixture(t, fs, old)
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	ledger := &w25Ledger{
		confirmErr: errors.New("journal store wedged"),
		confirmHook: func() {
			_ = fs.Remove(dest)
			_ = afero.WriteFile(fs, dest, foreign, 0o644)
		},
	}

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w25-swap", recorder: ledger})
	require.Error(t, err)
	require.Contains(t, err.Error(), "install-confirm failed")
	require.Contains(t, err.Error(), "rollback restore refused — destination no longer holds the installed object")
	require.False(t, skipped)
	require.True(t, replaced)

	got, rerr := afero.ReadFile(fs, dest)
	require.NoError(t, rerr)
	require.Equal(t, foreign, got, "foreign destination bytes must survive the refused rollback")

	rec := ledger.firstRecord()
	backup, berr := afero.ReadFile(fs, rec.backup)
	require.NoError(t, berr, "the backup is retained in place for sweep/revert arbitration")
	require.Equal(t, old, backup, "the retained backup still carries the pre-existing bytes")
	require.Empty(t, ledger.released, "the armed entry is never released after a refused rollback")
	require.Zero(t, ledger.pendings)
}

func TestInstallOverwritingW25_ConfirmRollbackBackupSubstitutedRefuses(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	foreign := []byte("a foreign file swapped onto the backup name mid-window")
	staged, dest := w25InstallFixture(t, fs, old)
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	ledger := &w25Ledger{confirmErr: errors.New("journal store wedged")}
	ledger.confirmHook = func() {
		rec := ledger.firstRecord()
		_ = fs.Remove(rec.backup)
		_ = afero.WriteFile(fs, rec.backup, foreign, 0o644)
	}

	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w25-f2-sub", recorder: ledger})
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign,
		"the substituted backup refuses the rollback copy typed")
	require.Contains(t, err.Error(), "install-confirm failed")
	require.Contains(t, err.Error(), "no longer names the armed set-aside")

	got, rerr := afero.ReadFile(fs, dest)
	require.NoError(t, rerr)
	require.Equal(t, []byte("new bytes from cdn"), got,
		"dest keeps the installed bytes — the substituted backup never landed")

	rec := ledger.firstRecord()
	backup, berr := afero.ReadFile(fs, rec.backup)
	require.NoError(t, berr)
	require.Equal(t, foreign, backup,
		"the foreign occupant at the backup name is preserved byte-intact")
	require.Empty(t, ledger.released, "the armed entry is never released after a refused rollback")
	require.Zero(t, ledger.pendings)
}

func TestInstallOverwritingW25_ConfirmRollbackForeignSwapDevIno(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("inode identity assertions are POSIX-shaped; Windows coverage runs through the size/mtime legs")
	}
	base := afero.NewOsFs()
	tmp := t.TempDir()
	dest := filepath.Join(tmp, "poster.jpg")
	staged := filepath.Join(tmp, ".staged")
	payload := []byte("new bytes, same length!")
	require.NoError(t, os.WriteFile(staged, payload, 0o644))
	require.NoError(t, os.WriteFile(dest, []byte("old poster bytes here."), 0o644))

	foreign := filepath.Join(tmp, "foreign-plant.jpg")
	require.NoError(t, os.WriteFile(foreign, payload, 0o644))

	d := NewDownloader(nil, base, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	ledger := &w25Ledger{confirmErr: errors.New("journal store wedged")}
	ledger.confirmHook = func() {
		info, err := os.Lstat(dest)
		require.NoError(t, err)
		require.NoError(t, os.Rename(foreign, dest))
		require.NoError(t, os.Chtimes(dest, info.ModTime(), info.ModTime()))
	}

	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w25-devino", recorder: ledger})
	require.Error(t, err)
	require.Contains(t, err.Error(), "rollback restore refused",
		"a same-bytes same-mtime foreign inode must still mismatch via dev/inode")

	rec := ledger.firstRecord()
	backup, berr := os.ReadFile(rec.backup)
	require.NoError(t, berr, "the backup is retained for arbitration")
	require.Equal(t, []byte("old poster bytes here."), backup)
	require.Empty(t, ledger.released)
}

func TestInstallOverwritingW25_FactsCaptureFailureRollsBackSetAside(t *testing.T) {
	base := afero.NewMemMapFs()
	sentinel := errors.New("w25 identity capture unavailable")
	fs := &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			info, err := base.Stat(name)
			if err == nil && strings.Contains(name, ".dlbak.") && info != nil && info.Size() > 0 {
				return nil, sentinel
			}
			return info, err
		},
	}
	staged, dest := w25InstallFixture(t, fs, []byte("old bytes on disk"))
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	ledger := &w25Ledger{}

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w25-capture-fail", recorder: ledger})
	require.Error(t, err)
	require.True(t, replaced)
	require.False(t, skipped)
	require.Contains(t, err.Error(), "revert-ledger record failed")
	require.Contains(t, err.Error(), "capture backup identity facts")
	require.ErrorIs(t, err, sentinel)

	got, rerr := afero.ReadFile(fs, dest)
	require.NoError(t, rerr)
	require.Equal(t, []byte("old bytes on disk"), got, "the set-aside rolled the destination back")
	require.Zero(t, ledger.recordCount(), "nothing was journaled without verifiable ownership facts")
	entries, _ := afero.ReadDir(fs, filepath.Dir(dest))
	for _, e := range entries {
		require.NotContains(t, e.Name(), ".dlbak.", "no backup residue after the compensated arm")
	}
}

func newW25StatErrFs(base afero.Fs, victim string, err error) *hookFS {
	return &hookFS{
		Fs: base,
		stat: func(name string) (os.FileInfo, error) {
			if name == victim {
				return nil, err
			}
			return base.Stat(name)
		},
	}
}

func newW25NilStatFs(base afero.Fs) *hookFS {
	return &hookFS{
		Fs:   base,
		stat: func(string) (os.FileInfo, error) { return nil, nil },
	}
}

func TestW25_CaptureReplacementBackupFacts_Legs(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/w25f/backup", []byte("payload"), 0o644))

	facts, err := captureReplacementBackupFacts(base, "/w25f/backup")
	require.NoError(t, err)
	require.Equal(t, int64(len("payload")), facts.Size)
	require.NotZero(t, facts.ModUnix)

	errFs := newW25StatErrFs(base, "/w25f/backup", errors.New("stat wedged"))
	_, err = captureReplacementBackupFacts(errFs, "/w25f/backup")
	require.Error(t, err, "a stat failure fails the capture")

	nilFs := newW25NilStatFs(base)
	_, err = captureReplacementBackupFacts(nilFs, "/w25f/backup")
	require.Error(t, err, "a nil stat answer fails the capture")
}

type w19MarkFailLedger struct {
	*covW14BReleaseFailingLedger
	markErr error
	marks   int
}

func (l *w19MarkFailLedger) MarkReplacementRestorePendingKind(context.Context, string, string, string, string) error {
	l.marks++
	return l.markErr
}

func w19SetupReplace(t *testing.T, fs afero.Fs, dir string) (dest, staged string) {
	t.Helper()
	dest = filepath.Join(dir, "poster.jpg")
	staged = filepath.Join(dir, "poster.tmp")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, dest, []byte("original bytes"), 0o640))
	require.NoError(t, afero.WriteFile(fs, staged, []byte("new bytes"), 0o644))
	return dest, staged
}

func w16CaptureLogging(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	restore := logging.SetOutput(&buf)
	t.Cleanup(restore)
	return &buf
}

func TestInstallOverwritingW21_ReplaceLegPublishCompletedMarksCleanPending(t *testing.T) {
	logs := w16CaptureLogging(t)
	base := afero.NewMemMapFs()
	dir := "/out/W21-PUBDONE"
	dest, staged := w19SetupReplace(t, base, dir)

	recorder := &covW14BReleaseFailingLedger{armedTestLedger: &armedTestLedger{}, releaseErr: covW14BReleaseErr}
	var fired bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dest) && strings.HasSuffix(oldname, ".tmp") {
				return covW14BInstallErr
			}
			if !fired && strings.Contains(filepath.Base(oldname), ".dlrstr.") && strings.Contains(filepath.Base(newname), backupSuffixForDest) {
				fired = true
				if err := base.Rename(oldname, newname); err != nil {
					return err
				}
				return fmt.Errorf("no-replace publish %s -> %s: staged cleanup failed AND publish rollback failed: %w", oldname, newname, fsutil.ErrPublishCompleted)
			}
			return base.Rename(oldname, newname)
		},
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w21-pubdone", recorder: recorder})
	require.ErrorIs(t, err, covW14BInstallErr, "the rollback error stays the surfaced failure")
	require.True(t, fired, "the publish-completed wedge fired on the re-arm's publish")

	records := recorder.get()
	require.Len(t, records, 1, "the entry stays journaled — it converts instead of staying armed")
	backup := records[0].backupPath

	pendings := recorder.getPendings()
	require.Len(t, pendings, 1, "the publish-completed re-arm failure disarms the entry")
	require.Equal(t, dest, pendings[0].replacedPath)
	require.Equal(t, backup, pendings[0].backupPath)
	require.Equal(t, models.RestorePendingKindClean, pendings[0].kind,
		"fsutil.PublishCompleted proves the name carries this operation's own bytes")

	require.Equal(t, "original bytes", string(mustReadDownloaderW7(t, base, dest)), "the rolled-back destination is intact")
	require.Equal(t, "original bytes", string(mustReadDownloaderW7(t, base, backup)),
		"the publish DID complete — the owned backup sits at the name for the clean retry to reap")
	require.Contains(t, logs.String(), "marked restore-pending (clean)")
}

func TestInstallOverwritingW21_ConfirmLegStagingOpenFailureMarksRearmRefusedPending(t *testing.T) {
	logs := w16CaptureLogging(t)
	base := afero.NewMemMapFs()
	dir := "/out/W21-CNPLAIN"
	dest, staged := w19SetupReplace(t, base, dir)

	var opens int
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(filepath.Base(name), ".dlrstr.") && flag&os.O_CREATE != 0 {
				opens++
				if opens > 1 {
					return nil, errors.New("w21 re-arm staging open wedged")
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}
	recorder := &confirmAndReleaseFailingLedger{armedTestLedger: &armedTestLedger{}, err: errors.New("w21 confirm outage")}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w21-cnplain", recorder: recorder})
	require.Error(t, err)
	require.Contains(t, err.Error(), "install-confirm")
	require.Equal(t, 2, opens, "rollback restore staged once, re-arm staging wedged second")

	records := recorder.get()
	require.Len(t, records, 1, "the entry converts instead of staying armed against an absent name")
	backup := records[0].backupPath

	pendings := recorder.getPendings()
	require.Len(t, pendings, 1)
	require.Equal(t, dest, pendings[0].replacedPath)
	require.Equal(t, backup, pendings[0].backupPath)
	require.Equal(t, models.RestorePendingKindRearmRefused, pendings[0].kind,
		"a pre-publish staging failure leaves the name absent — journal-only retries")

	require.Equal(t, "original bytes", string(mustReadDownloaderW7(t, base, dest)), "the rollback restored the destination")
	_, statErr := base.Stat(backup)
	require.Error(t, statErr, "the wedged re-arm published nothing")
	entries, readErr := afero.ReadDir(base, dir)
	require.NoError(t, readErr)
	for _, e := range entries {
		require.NotContains(t, e.Name(), ".dlrstr.", "no staged residue")
	}
	require.Contains(t, logs.String(), "marked restore-pending (rearm-refused)")
}

func TestInstallOverwritingW21_PlainFailureMarkFailureOnTopKeepsArmedResidue(t *testing.T) {
	logs := w16CaptureLogging(t)
	base := afero.NewMemMapFs()
	dir := "/out/W21-PLAIN-TRIPLE"
	dest, staged := w19SetupReplace(t, base, dir)

	fs := newCovW14BRearmFailureFS(base, dest)
	markErr := errors.New("w21 marker persistence wedged")
	recorder := &w19MarkFailLedger{
		covW14BReleaseFailingLedger: &covW14BReleaseFailingLedger{armedTestLedger: &armedTestLedger{}, releaseErr: covW14BReleaseErr},
		markErr:                     markErr,
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	_, _, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w21-plain-triple", recorder: recorder})
	require.ErrorIs(t, err, covW14BInstallErr)
	require.Equal(t, 1, recorder.marks, "the mark was attempted with the classified kind")

	records := recorder.get()
	require.Len(t, records, 1, "the entry stays armed when the mark cannot persist")
	require.Empty(t, recorder.getPendings(), "the failed mark recorded nothing")
	require.Equal(t, "original bytes", string(mustReadDownloaderW7(t, base, dest)))

	out := logs.String()
	require.Contains(t, out, markErr.Error(), "the marker failure reaches the log")
	require.Contains(t, out, "journal entry stays armed")
	require.Contains(t, out, "restore-pending marking failed")
	require.Contains(t, out, "(pending kind rearm-refused)",
		"the intended kind is logged on the last-resort armed posture")
}

func w31StubRestoredDestRecheck(t *testing.T, hook func(fsys afero.Fs, dest string, id installedDestIdentity) bool) {
	t.Helper()
	prev := rollbackRestoredDestStillOurs
	rollbackRestoredDestStillOurs = hook
	t.Cleanup(func() { rollbackRestoredDestStillOurs = prev })
}

func TestInstallOverwritingW31_ConfirmRollbackDestSwapRefused(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	foreign := []byte("a foreign writer claimed the destination right after the rollback publish")
	staged, dest := w25InstallFixture(t, fs, old)

	w31StubRestoredDestRecheck(t, func(fsys afero.Fs, target string, _ installedDestIdentity) bool {
		_ = fsys.Remove(target)
		_ = afero.WriteFile(fsys, target, foreign, 0o644)
		return false
	})

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: errors.New("w31 confirmation failed"),
	}

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w31-dest-swap", recorder: recorder,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "install-confirm failed")
	require.Contains(t, err.Error(), "no longer names the restored object")
	require.Contains(t, err.Error(), "journal entry stays armed")
	require.False(t, skipped)
	require.True(t, replaced)

	require.Equal(t, foreign, readW31(t, fs, dest), "the foreign destination is never overwritten or removed")

	records := recorder.get()
	require.Len(t, records, 1, "the journal entry is still armed")
	require.Equal(t, old, readW31(t, fs, records[0].backupPath), "the backup is retained in place")
	require.Zero(t, recorder.releaseCalls, "the armed entry is never released after the refused cleanup")
	require.Empty(t, recorder.getPendings(), "no restore-pending mark — the armed entry arbitates recovery")
}

func TestInstallOverwritingW31_ConfirmRollbackBackupSwapRefusesRemoval(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	foreign := []byte("a foreign writer re-occupied the backup name — much longer payload")
	staged, dest := w25InstallFixture(t, fs, old)

	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	recorder := &w25ConfirmRollbackLedger{
		armedTestLedger: &armedTestLedger{}, fs: fs, confirmErr: errors.New("w31 confirmation failed"),
	}

	w31StubRestoredDestRecheck(t, func(fsys afero.Fs, target string, id installedDestIdentity) bool {
		records := recorder.get()
		require.Len(t, records, 1)
		_ = fsys.Remove(records[0].backupPath)
		_ = afero.WriteFile(fsys, records[0].backupPath, foreign, 0o644)
		return true
	})

	_, _, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w31-backup-swap", recorder: recorder,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "backup cleanup failed")
	require.Contains(t, err.Error(), "refused")

	require.Equal(t, old, readW31(t, fs, dest), "the rollback restore of the pre-existing bytes stands")

	records := recorder.get()
	require.Len(t, records, 1, "the journal entry was NOT released — it still names the backup")
	require.Equal(t, foreign, readW31(t, fs, records[0].backupPath),
		"the foreign occupant at the backup name was NEVER deleted")
	require.Zero(t, recorder.releaseCalls)
	require.Empty(t, recorder.getPendings(), "a refused backup removal keeps the plain armed posture")
}

func readW31(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return data
}

func TestRemoveRollbackBackupW31_OwnershipLegs(t *testing.T) {
	setup := func(t *testing.T) (afero.Fs, string, os.FileInfo) {
		fs := afero.NewMemMapFs()
		backup := "/w31rm/poster.jpg.dlbak.0123"
		require.NoError(t, afero.WriteFile(fs, backup, []byte("copied bytes"), 0o644))
		info, err := lstatBackupCandidate(fs, backup)
		require.NoError(t, err)
		return fs, backup, info
	}

	t.Run("indeterminate inspect keeps ownership", func(t *testing.T) {
		fs, backup, copied := setup(t)
		sentinel := errors.New("w31 stat wedged")
		err := quarantineAndRemoveVerifiedRollbackBackup(newW25StatErrFs(fs, backup, sentinel), backup, copied, "w31")
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, []byte("copied bytes"), readW31(t, fs, backup), "nothing was removed")
	})
}

func TestRemoveRollbackBackupW31_DevInoAndSymlinkLegs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("inode/symlink assertions are POSIX-shaped; Windows coverage runs through the size/mtime legs")
	}
	fs := afero.NewOsFs()
	dir := t.TempDir()
	backup := filepath.Join(dir, "poster.jpg.dlbak.abcd")
	require.NoError(t, os.WriteFile(backup, []byte("copied bytes, exact length"), 0o644))
	copied, err := lstatBackupCandidate(fs, backup)
	require.NoError(t, err)

	backupForeign := filepath.Join(dir, "foreign-backup-plant")
	require.NoError(t, os.WriteFile(backupForeign, []byte("foreign plant, exact length"), 0o644))
	foreignInfo, ferr := os.Lstat(backupForeign)
	require.NoError(t, ferr)
	require.NoError(t, os.Rename(backupForeign, backup))
	require.NoError(t, os.Chtimes(backup, copied.ModTime(), copied.ModTime()))

	err = quarantineAndRemoveVerifiedRollbackBackup(fs, backup, copied, "w31")
	require.Error(t, err)
	require.Contains(t, err.Error(), "refused")
	current, lerr := os.Lstat(backup)
	require.NoError(t, lerr)
	require.True(t, os.SameFile(current, foreignInfo), "the foreign occupant was never unlinked")

	require.NoError(t, os.Remove(backup))
	require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), backup))
	err = quarantineAndRemoveVerifiedRollbackBackup(fs, backup, copied, "w31")
	require.Error(t, err)
	require.Contains(t, err.Error(), "refused")
	linkInfo, lerr2 := os.Lstat(backup)
	require.NoError(t, lerr2)
	require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
}

func TestCopyBackupToDestBoundW31_OSFactsAndRecheck(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("inode identity assertions are POSIX-shaped; Windows coverage runs through the size/mtime legs")
	}
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "poster.jpg")
	backup := dest + ".dlbak.4321"
	require.NoError(t, os.WriteFile(dest, []byte("installed bytes"), 0o644))
	require.NoError(t, os.WriteFile(backup, []byte("pre-existing bytes"), 0o640))

	facts, err := copyBackupToDestBound(fs, backup, dest)
	require.NoError(t, err)
	require.NotNil(t, facts.copied)
	require.True(t, facts.restored.known)

	backupInfo, berr := os.Lstat(backup)
	require.NoError(t, berr)
	require.True(t, os.SameFile(backupInfo, facts.copied), "copied binds the object the rollback streamed")

	destInfo, derr := os.Lstat(dest)
	require.NoError(t, derr)
	cDev, cIno, cOK := restoreSourceIdentity(facts.copied)
	dDev, dIno, dOK := restoreSourceIdentity(destInfo)
	require.True(t, cOK && dOK)
	require.False(t, cDev == dDev && cIno == dIno, "the restored object is the staged copy, not the backup")

	require.True(t, rollbackRestoredDestStillOurs(fs, dest, facts.restored), "untouched dest verifies")

	foreign := filepath.Join(dir, "foreign-plant.jpg")
	require.NoError(t, os.WriteFile(foreign, []byte("pre-existing bytes"), 0o644))
	require.NoError(t, os.Rename(foreign, dest))
	require.NoError(t, os.Chtimes(dest, destInfo.ModTime(), facts.restored.modTime))
	require.False(t, rollbackRestoredDestStillOurs(fs, dest, facts.restored),
		"a same-size re-mtimed foreign inode mismatches via dev/inode")

	facts2, err := copyBackupToDestBound(fs, backup, dest)
	require.NoError(t, err)
	require.NoError(t, os.Remove(dest))
	require.False(t, rollbackRestoredDestStillOurs(fs, dest, facts2.restored), "a vanished dest never verifies")

	require.True(t, rollbackRestoredDestStillOurs(fs, dest, installedDestIdentity{}))
}

var (
	errW17Record = errors.New("w17 revert-ledger record wedged")
)

type w17PlantAtRecordLedger struct {
	*armedTestLedger
	fs      afero.Fs
	dest    string
	foreign []byte
	err     error
}

func (l *w17PlantAtRecordLedger) RecordReplacement(context.Context, string, string, string, ...models.ReplacementBackupFacts) error {
	_ = afero.WriteFile(l.fs, l.dest, l.foreign, 0o644)
	return l.err
}

func TestInstallOverwritingW17_RecordFailureRollbackCollisionKeepsForeignDest(t *testing.T) {
	logs := w16CaptureLogging(t)
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W17-RECORD-RACE"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("original bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new bytes"), 0o644))

	recorder := &w17PlantAtRecordLedger{
		armedTestLedger: &armedTestLedger{},
		fs:              base,
		dest:            dest,
		foreign:         []byte("foreign bytes"),
		err:             errW17Record,
	}
	d := NewDownloader(nil, base, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w17-record-race", recorder: recorder})
	require.ErrorIs(t, err, errW17Record, "the caller's primary error still surfaces")
	require.ErrorContains(t, err, "revert-ledger record failed")
	require.ErrorContains(t, err, "rollback restore refused")
	require.ErrorContains(t, err, "no journal entry")
	require.False(t, skipped)
	require.True(t, replaced)

	require.Equal(t, "foreign bytes", string(mustReadDownloaderW7(t, base, dest)),
		"the foreign destination is never REPLACED or removed by the rollback")
	entries, readErr := afero.ReadDir(base, dir)
	require.NoError(t, readErr)
	var retained []string
	for _, e := range entries {
		if strings.Contains(e.Name(), backupSuffixForDest) {
			retained = append(retained, filepath.Join(dir, e.Name()))
		}
	}
	require.Len(t, retained, 1, "the set-aside backup is RETAINED in place")
	require.Equal(t, "original bytes", string(mustReadDownloaderW7(t, base, retained[0])),
		"the retained backup keeps the original bytes recoverable")
	require.Empty(t, recorder.get(), "the failed record journals nothing — the sweep's orphan retention owns the kept backup")
	require.Contains(t, logs.String(), "rollback restore of")
	require.Contains(t, logs.String(), "refused")
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist, "the busy marker is still released on the refused rollback")
}

func TestCopyBackupToDestBoundFacts_W63_SHA256MismatchRefuses(t *testing.T) {
	fs := afero.NewMemMapFs()
	original := []byte("AAAAAAAAAAAAAAAA")
	forged := []byte("BBBBBBBBBBBBBBBB")
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("installed"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/backup", original, 0o644))
	info, err := fs.Stat("/backup")
	require.NoError(t, err)
	mtime := info.ModTime()
	facts := models.ReplacementBackupFacts{Size: info.Size(), ModUnix: mtime.Unix(), SHA256: w63ShaHex(original)}

	require.NoError(t, afero.WriteFile(fs, "/backup", forged, 0o644))
	require.NoError(t, fs.Chtimes("/backup", mtime, mtime))

	_, err = copyBackupToDestBoundFacts(fs, "/backup", "/dest", &facts)
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign, "the sha256 mismatch refuses the forged backup before publish")
	require.Contains(t, err.Error(), "sha256 mismatch")
	require.Equal(t, "installed", string(mustReadDownloaderW7(t, fs, "/dest")), "dest stays untouched")
	require.Equal(t, "BBBBBBBBBBBBBBBB", string(mustReadDownloaderW7(t, fs, "/backup")), "the foreign occupant is preserved byte-intact")
}

func TestCopyBackupToDestBoundFacts_W63_CorrectSHA256Restores(t *testing.T) {
	fs := afero.NewMemMapFs()
	backup := []byte("the original set-aside")
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("installed"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/backup", backup, 0o644))
	info, err := fs.Stat("/backup")
	require.NoError(t, err)
	facts := models.ReplacementBackupFacts{Size: info.Size(), ModUnix: info.ModTime().Unix(), SHA256: w63ShaHex(backup)}

	_, err = copyBackupToDestBoundFacts(fs, "/backup", "/dest", &facts)
	require.NoError(t, err)
	require.Equal(t, "the original set-aside", string(mustReadDownloaderW7(t, fs, "/dest")), "the backup restored over the destination")
}

func TestCopyBackupToDestBoundFacts_W63_AbsentSHARidesWave62(t *testing.T) {
	fs := afero.NewMemMapFs()
	original := []byte("AAAAAAAAAAAAAAAA")
	forged := []byte("BBBBBBBBBBBBBBBB")
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("installed"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/backup", original, 0o644))
	info, err := fs.Stat("/backup")
	require.NoError(t, err)
	mtime := info.ModTime()
	facts := models.ReplacementBackupFacts{Size: info.Size(), ModUnix: mtime.Unix()}

	require.NoError(t, afero.WriteFile(fs, "/backup", forged, 0o644))
	require.NoError(t, fs.Chtimes("/backup", mtime, mtime))

	_, err = copyBackupToDestBoundFacts(fs, "/backup", "/dest", &facts)
	require.NoError(t, err, "absent sha keeps the wave-62 size+mtime posture — a forged same-size+mtime file rides through")
	require.Equal(t, "BBBBBBBBBBBBBBBB", string(mustReadDownloaderW7(t, fs, "/dest")), "the copy proceeded with no sha gate")
}

type w63ReadFailFile struct{ afero.File }

func (w63ReadFailFile) Read([]byte) (int, error) { return 0, errors.New("w63 read wedge") }

type w63ReadFailFs struct{ afero.Fs }

func (f w63ReadFailFs) OpenFile(name string, flags int, perm os.FileMode) (afero.File, error) {
	base, err := f.Fs.OpenFile(name, flags, perm)
	if err != nil {
		return nil, err
	}
	return w63ReadFailFile{File: base}, nil
}

func w63ShaHex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func TestW63_CaptureReplacementBackupFacts_OpenFail(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/w63/backup", []byte("payload"), 0o644))
	fs := newW48OpenFileFailFs(base, errors.New("w63 open wedge"))

	_, err := captureReplacementBackupFacts(fs, "/w63/backup")
	require.Error(t, err, "an open failure fails the capture closed")
}

func TestW63_CaptureReplacementBackupFacts_ReadFail(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/w63/backup", []byte("payload"), 0o644))
	fs := w63ReadFailFs{Fs: base}

	_, err := captureReplacementBackupFacts(fs, "/w63/backup")
	require.Error(t, err, "a read failure fails the capture closed")
}

func TestInstallOverwritingW26_PostPublishOccupantSwapRefusedRollback(t *testing.T) {
	base := afero.NewMemMapFs()
	old := []byte("old bytes on disk")
	staged, dest := w25InstallFixture(t, base, old)
	foreign := []byte("a foreign writer's bytes — created right after the publish, longer than the install payload")
	var fired bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			err := base.Rename(oldname, newname)
			if err == nil && newname == dest && strings.HasPrefix(filepath.Base(oldname), ".staged") {
				fired = true
				_ = base.Remove(dest)
				_ = afero.WriteFile(base, dest, foreign, 0o644)
			}
			return err
		},
	}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	ledger := &w25Ledger{}

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w26-postpublish-swap", recorder: ledger})
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishStagedIdentityBreak,
		"the post-publish identity break sentinel stays unwrap-reachable")
	require.Contains(t, err.Error(), "post-publish identity break")
	require.Contains(t, err.Error(), "failed to replace",
		"the break routes through the publish-failure rollback leg")
	require.Contains(t, err.Error(), "rollback restore refused",
		"the no-replace rollback restore never clobbers the foreign occupant")
	require.False(t, skipped)
	require.True(t, replaced)
	require.True(t, fired, "the injected post-publish swap ran")

	got, rerr := afero.ReadFile(base, dest)
	require.NoError(t, rerr)
	require.Equal(t, foreign, got, "the post-publish foreign occupant is never overwritten or removed")

	rec := ledger.firstRecord()
	backup, berr := afero.ReadFile(base, rec.backup)
	require.NoError(t, berr, "the backup is retained in place for sweep/revert arbitration")
	require.Equal(t, old, backup)
	require.Empty(t, ledger.released, "the armed entry is never released after the refused install")
	require.Zero(t, ledger.confirmed, "the refusal wedges before the journal confirm")
	require.Zero(t, ledger.pendings, "no restore-pending mark — the armed entry plus retained backup already arbitrate")
}

func newW15DestRaceFs(base afero.Fs, dest string, racer []byte) (*hookFS, *bool) {
	var landed bool
	return &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !landed && filepath.Clean(newname) == filepath.Clean(dest) {
				landed = true
				if err := afero.WriteFile(base, dest, racer, 0o644); err != nil {
					return err
				}
				return &os.PathError{Op: "rename", Path: newname, Err: os.ErrExist}
			}
			return base.Rename(oldname, newname)
		},
	}, &landed
}

func TestInstallOverwritingW15_CreateRaceReclassifiesIntoArmedOverwrite(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W15-RACE"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	fs, landed := newW15DestRaceFs(base, dest, []byte("racer-bytes"))
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w15-race", recorder: recorder})
	require.NoError(t, err)
	require.False(t, skipped)
	require.True(t, replaced, "the racer reclassified the install as an overwrite")
	require.True(t, *landed, "the injected race fired")

	require.Equal(t, "new", string(mustReadDownloaderW7(t, base, dest)), "staged bytes installed")
	require.Len(t, recorder.get(), 1, "the racer's set-aside journaled exactly once")
	firstBackup := backupCandidateW22(dest, "w15-race", 1)
	require.Equal(t, firstBackup, recorder.get()[0].backupPath)
	require.Equal(t, "racer-bytes", string(mustReadDownloaderW7(t, base, firstBackup)),
		"the racer's bytes are preserved as the armed backup")
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist, "the busy marker is released")
	_, stagedErr := base.Stat(staged)
	require.ErrorIs(t, stagedErr, os.ErrNotExist, "the staged file consumed")
}

func TestInstallOverwritingW15_CreateRaceUnarmedLedgerRefuses(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W15-RACE-UNARMED"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	fs, _ := newW15DestRaceFs(base, dest, []byte("racer-bytes"))
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "   ", recorder: recorder})
	require.NoError(t, err)
	require.True(t, skipped, "the unarmed reclassification is the refusal class")
	require.True(t, replaced)
	require.Equal(t, "racer-bytes", string(mustReadDownloaderW7(t, base, dest)),
		"the racer's bytes are refused AND preserved, never clobbered")
	require.Equal(t, "new", string(mustReadDownloaderW7(t, base, staged)),
		"a refused install leaves the staged file for the caller's cleanup")
	require.Empty(t, recorder.get(), "nothing journaled on the refusal")
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist)
}

func newW36ReservationSwapFs(base afero.Fs, swaps int, plant []byte) (*hookFS, *[]string) {
	var swapped []string
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err == nil && swaps != 0 && flag&os.O_EXCL != 0 && strings.Contains(filepath.ToSlash(name), backupSuffixForDest+".") {
				swapped = append(swapped, name)
				if swaps > 0 {
					swaps--
				}
				return &hookFile{
					File: file,
					close: func() error {
						if cerr := file.Close(); cerr != nil {
							return cerr
						}
						_ = base.Remove(name)
						return afero.WriteFile(base, name, plant, 0o600)
					},
				}, nil
			}
			return file, err
		},
	}, &swapped
}

func TestInstallOverwritingW36_ReservationSwapClimbsForeignSurvives(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W36-SWAP"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	fs, swapped := newW36ReservationSwapFs(base, 1, []byte("foreign reservation occupant"))
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w36-swap", recorder: recorder,
	})
	require.NoError(t, err, "the displaced claim climbs to a fresh name — the install itself proceeds")
	require.False(t, skipped)
	require.True(t, replaced)
	require.Len(t, *swapped, 1, "exactly one claim was displaced")
	require.Equal(t, "foreign reservation occupant", string(mustReadDownloaderW7(t, base, (*swapped)[0])),
		"the foreign occupant at the displaced name is byte-intact — never displaced by OUR move")
	records := recorder.get()
	require.Len(t, records, 1)
	require.NotEqual(t, (*swapped)[0], records[0].backupPath, "the journal points at the FRESH name")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, records[0].backupPath)),
		"the previous destination bytes were set aside on the fresh name")
	require.Equal(t, "new", string(mustReadDownloaderW7(t, base, dest)))
}

func TestInstallOverwritingW36_ReservationSwapExhaustionRefusesCollision(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W36-SWAPALL"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	fs, swapped := newW36ReservationSwapFs(base, -1, []byte("f"))
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w36-swapall", recorder: recorder,
	})
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"a reservation proven foreign is the collision class, climbed to exhaustion")
	require.True(t, replaced)
	require.Len(t, *swapped, backupNameClaimTries, "the bound is the claim bound")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	require.Empty(t, recorder.get(), "a refused set-aside never arms the ledger")
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist, "the busy marker released on the way out")
}

func TestOverwriteBackupReservationW36_DevInodeMismatchRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("dev/inode identity is POSIX-shaped")
	}
	base := afero.NewOsFs()
	tmp := t.TempDir()
	claimed := filepath.Join(tmp, "claimed")
	foreign := filepath.Join(tmp, "foreign")
	require.NoError(t, os.WriteFile(claimed, nil, 0o600))
	require.NoError(t, os.WriteFile(foreign, nil, 0o600))
	claimInfo, err := os.Lstat(claimed)
	require.NoError(t, err)
	require.NoError(t, os.Chtimes(foreign, claimInfo.ModTime(), claimInfo.ModTime()))

	require.NoError(t, os.Remove(claimed))
	require.NoError(t, os.Rename(foreign, claimed))

	err = overwriteBackupReservationStillOurs(base, claimed, claimInfo)
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision)
	require.Contains(t, err.Error(), "dev/inode mismatch")
}

func TestInstallOverwritingW36_ClaimStatFailureDropsPlaceholder(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W36-STATFAIL"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	sentinel := errors.New("w36 reservation stat wedged")
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err == nil && flag&os.O_EXCL != 0 && strings.Contains(filepath.ToSlash(name), backupSuffixForDest+".") {
				return &hookFile{
					File: file,
					stat: func() (os.FileInfo, error) { return nil, sentinel },
				}, nil
			}
			return file, err
		},
	}
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w36-statfail", recorder: recorder,
	})
	require.Error(t, err)
	require.ErrorIs(t, err, sentinel)
	require.Contains(t, err.Error(), "stat backup reservation")
	require.True(t, replaced)
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	require.Empty(t, recorder.get(), "a failed claim never arms the ledger")
	entries, rerr := afero.ReadDir(base, dir)
	require.NoError(t, rerr)
	kept := 0
	for _, e := range entries {
		if strings.Contains(e.Name(), backupSuffixForDest+".") {
			kept++
		}
	}
	require.Equal(t, 1, kept, "the unproven reservation is retained for manual cleanup, never unlinked blind")
}

func TestInstallOverwritingW37_PlantBetweenVerifiesRefusedCollision(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W37-PLANT"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	var calls int
	var victim string
	fs := &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if strings.Contains(filepath.ToSlash(name), backupSuffixForDest+".") {
				calls++
				if calls == 3 {
					victim = name
					require.NoError(t, base.Remove(name))
					require.NoError(t, afero.WriteFile(base, name, []byte("foreign occupant"), 0o600))
				}
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
	recorder := &armedTestLedger{}
	d := NewDownloader(nil, fs, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	_, replaced, err := d.installOverwriting(context.Background(), staged, dest, downloadLedger{
		opID: "w37-plant", recorder: recorder,
	})
	require.Error(t, err)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision,
		"a reservation proven foreign at syscall adjacency is the typed collision class")
	require.Contains(t, err.Error(), "failed to set aside existing bytes")
	require.True(t, replaced)
	require.Equal(t, 3, calls, "free-check + claim-loop verify + handoff re-verify")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)), "destination untouched")
	require.Equal(t, "foreign occupant", string(mustReadDownloaderW7(t, base, victim)),
		"the plant was neither renamed over nor unlinked")
	require.Equal(t, "new", string(mustReadDownloaderW7(t, base, staged)), "staged file retained")
	require.Empty(t, recorder.get(), "a refused handoff never arms the ledger")
}

func w7rSetupFixture(t *testing.T, dir string) (afero.Fs, string, string, *armedTestLedger) {
	t.Helper()
	base := afero.NewMemMapFs()
	dest := filepath.Join(filepath.FromSlash(dir), "poster.jpg")
	staged := filepath.Join(filepath.FromSlash(dir), "poster.tmp")
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
	return base, dest, staged, &armedTestLedger{}
}

func TestInstallOverwritingW7R_WindowCollisionClimbsPastForeignReserve(t *testing.T) {
	resetBackupOrdinalW22(t)
	base := afero.NewMemMapFs()
	dir := "/out/W7R-WINDOW"
	dest := filepath.Join(dir, "poster.jpg")
	staged := filepath.Join(dir, "poster.tmp")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))
	first := backupCandidateW22(dest, "w7r-window", 1)
	second := backupCandidateW22(dest, "w7r-window", 2)
	third := backupCandidateW22(dest, "w7r-window", 3)
	occupied := map[string]string{
		filepath.Clean(first):  "foreign-1",
		filepath.Clean(second): "foreign-2",
	}
	wrapped := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0 {
				clean := filepath.Clean(name)
				if foreign, ok := occupied[clean]; ok {
					delete(occupied, clean)
					if err := afero.WriteFile(base, name, []byte(foreign), 0o600); err != nil {
						return nil, err
					}
					return nil, os.ErrExist
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}

	recorder := &armedTestLedger{}
	d := NewDownloader(nil, wrapped, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w7r-window", recorder: recorder})
	require.NoError(t, err)
	require.False(t, skipped)
	require.True(t, replaced)

	require.Empty(t, occupied, "both window collisions were injected")
	require.Equal(t, "new", string(mustReadDownloaderW7(t, base, dest)))
	require.Len(t, recorder.get(), 1)
	require.Equal(t, third, recorder.get()[0].backupPath, "the claim climbs past window collisions")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, third)))
	require.Equal(t, "foreign-1", string(mustReadDownloaderW7(t, base, first)), "the racer's reservation is never overwritten")
	require.Equal(t, "foreign-2", string(mustReadDownloaderW7(t, base, second)))
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist)
}

func TestInstallOverwritingW7R_ReservationCloseFailureDropsPlaceholder(t *testing.T) {
	resetBackupOrdinalW22(t)
	base, dest, staged, recorder := w7rSetupFixture(t, "/out/W7R-CLOSE-ERR")
	sentinel := errors.New("w7r reservation close wedged")
	wrapped := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(name, flag, perm)
			if err != nil {
				return nil, err
			}
			if flag&os.O_EXCL != 0 && strings.Contains(name, backupSuffixForDest+".") {
				return newCovW1BCloseErrorFile(file, sentinel), nil
			}
			return file, nil
		},
	}
	d := NewDownloader(nil, wrapped, &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())

	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w7r-close-err", recorder: recorder})
	require.ErrorIs(t, err, sentinel)
	require.Contains(t, err.Error(), "close backup reservation")
	require.False(t, skipped)
	require.True(t, replaced)
	_, statErr := base.Stat(backupCandidateW22(dest, "w7r-close-err", 1))
	require.ErrorIs(t, statErr, os.ErrNotExist, "the failed reservation placeholder is dropped")
	require.Equal(t, "current", string(mustReadDownloaderW7(t, base, dest)))
	require.Empty(t, recorder.get())
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.ErrorIs(t, markerErr, os.ErrNotExist)
}

func TestInstallOverwritingW7S_DanglingSymlinkRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	dest := filepath.Join(root, "poster.jpg")
	staged := filepath.Join(root, "poster.tmp")
	danglingTarget := filepath.Join(root, "gone.bin")
	require.NoError(t, os.WriteFile(staged, []byte("new"), 0o644))
	if err := os.Symlink(danglingTarget, dest); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	recorder := &armedTestLedger{}
	d := NewDownloader(nil, afero.NewOsFs(), &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w7s-dangling", recorder: recorder})
	require.NoError(t, err, "symlink refusal keeps the established skip+warn style")
	require.True(t, skipped, "a dangling symlink must refuse, not fall into the create path")
	require.True(t, replaced)

	info, lerr := os.Lstat(dest)
	require.NoError(t, lerr)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "destination must remain the symlink object")
	target, rerr := os.Readlink(dest)
	require.NoError(t, rerr)
	require.Equal(t, danglingTarget, target, "the link itself is untouched")
	stagedBytes, serr := os.ReadFile(staged)
	require.NoError(t, serr)
	require.Equal(t, "new", string(stagedBytes), "staged bytes were not swapped over the link")
	require.Empty(t, recorder.get(), "a refused install journals nothing")
	_, markerErr := os.Lstat(dest + fsutil.ReplacementBusySuffix)
	require.ErrorIs(t, markerErr, os.ErrNotExist, "the held marker is released on refusal")
}

func TestInstallOverwritingW7S_LiveSymlinkRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation needs elevated privilege on Windows")
	}
	root := t.TempDir()
	realPath := filepath.Join(root, "real.jpg")
	dest := filepath.Join(root, "poster.jpg")
	staged := filepath.Join(root, "poster.tmp")
	require.NoError(t, os.WriteFile(realPath, []byte("real"), 0o644))
	require.NoError(t, os.WriteFile(staged, []byte("new"), 0o644))
	if err := os.Symlink(realPath, dest); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	recorder := &armedTestLedger{}
	d := NewDownloader(nil, afero.NewOsFs(), &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w7s-live", recorder: recorder})
	require.NoError(t, err)
	require.True(t, skipped)
	require.True(t, replaced)

	info, lerr := os.Lstat(dest)
	require.NoError(t, lerr)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "the link object is preserved")
	body, rerr := os.ReadFile(realPath)
	require.NoError(t, rerr)
	require.Equal(t, "real", string(body), "target bytes are untouched")
	require.Empty(t, recorder.get())
	_, markerErr := os.Lstat(dest + fsutil.ReplacementBusySuffix)
	require.ErrorIs(t, markerErr, os.ErrNotExist)
}

func TestInstallOverwritingW7S_NilLstatInfoFailsClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	dest := "/out/W7S-NIL-LSTAT/poster.jpg"
	staged := dest + ".tmp"
	require.NoError(t, base.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, afero.WriteFile(base, dest, []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, staged, []byte("new"), 0o644))

	recorder := &armedTestLedger{}
	d := NewDownloader(nil, newW25NilLstatFs(base), &Config{}, nil).WithDestLocks(fsutil.NewKeyedLockRegistry())
	skipped, replaced, err := d.installOverwriting(context.Background(), staged, dest,
		downloadLedger{opID: "w7s-nil-lstat", recorder: recorder})
	require.Error(t, err)
	require.Contains(t, err.Error(), "no file information")
	require.False(t, skipped)
	require.False(t, replaced)
	require.Equal(t, "old", string(mustReadDownloaderW7(t, base, dest)), "destination bytes are intact")
	require.Empty(t, recorder.get())
	_, markerErr := base.Stat(fsutil.ReplacementBusyPath(dest))
	require.NoError(t, markerErr, "release refuses on an unprovable filesystem rather than deleting by pathname")
}
