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
	"github.com/javinizer/javinizer-go/internal/httpclient"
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
	dest, staged := dir+"/poster.jpg", dir+"/.staged-download"
	mustWriteAll(t, fs, dest, seed)
	mustWrite(t, fs, staged, "new bytes from cdn")
	return staged, dest
}
func replaceDir(t *testing.T, fs afero.Fs, dir string) (string, string) {
	t.Helper()
	dest, staged := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.tmp")
	mustWriteAll(t, fs, dest, "original bytes")
	mustWrite(t, fs, staged, "new bytes")
	return dest, staged
}
func quarNames(t *testing.T, fs afero.Fs, dir string) (names []string) {
	t.Helper()
	for _, name := range dirNames(t, fs, dir) {
		if strings.Contains(name, rollbackQuarantineSuffix) {
			names = append(names, name)
		}
	}
	return names
}
func backupClaimMatch(n string, f int) bool {
	return f&os.O_EXCL != 0 && strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".")
}
func quarClaimMatch(n string, f int) bool {
	return f&os.O_EXCL != 0 && strings.Contains(n, rollbackQuarantineSuffix)
}
func stubPublishErr(t *testing.T, class error) {
	t.Helper()
	stub(t, &publishStagedBoundFn, func(p fsutil.StagedPublish) (os.FileInfo, error) {
		if p.Handle != nil {
			_ = p.Handle.Close()
		}
		return nil, class
	})
}
func wedgePublishSwap(t *testing.T, plant string) *bool {
	t.Helper()
	attacked, prev := false, publishStagedBoundFn
	stub(t, &publishStagedBoundFn, func(p fsutil.StagedPublish) (os.FileInfo, error) {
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
	})
	return &attacked
}

func TestInstallOverwritingW48_BoundHandlesAndWindows(t *testing.T) {
	fs := afero.NewOsFs()
	staged, dest, prov := stageWithHandle(t, fs, filepath.Join(t.TempDir(), "rebind"), "w48-genuine-rebind")
	require.NoError(t, prov.handle.Close())
	prov.handle = nil
	mustWriteOS(t, dest, "old")
	skipped, replaced, err := installOver(fs, staged, dest, "w48-rebind", &mockLedger{}, prov)
	require.True(t, err == nil && !skipped && replaced)
	requireBodyOS(t, dest, "w48-genuine-rebind")

	staged, dest, prov = stageWithHandle(t, fs, t.TempDir(), "VALIDATED")
	if runtime.GOOS != "windows" {
		require.NoError(t, os.Rename(staged, staged+".hidden"))
	}
	mustWriteOS(t, staged, "VALIDATED-plant")
	skipped, replaced, err = installOver(fs, staged, dest, "", nil, prov)
	require.True(t, errors.Is(err, errStagedInputSubstituted) && !skipped && !replaced && closedHandle(prov.handle))
	requireBodyOS(t, staged, "VALIDATED-plant")
	if runtime.GOOS != "windows" {
		requireBodyOS(t, staged+".hidden", "VALIDATED")
	}
	requireMissingOS(t, dest)

	staged, dest, prov = stageWithHandle(t, fs, t.TempDir(), "w48 validation-genuine")
	attacked, rec := wedgePublishSwap(t, "w48 window plant"), &mockLedger{}
	_, _, err = installOver(fs, staged, dest, "w48-window", rec, prov)
	require.True(t, err != nil && *attacked && closedHandle(prov.handle))
	requireBodyOS(t, dest, "w48 window plant")
	requireBodyOS(t, staged+".w48-away", "w48 validation-genuine")
	if runtime.GOOS == "windows" {
		require.True(t, errors.Is(err, errStagedInputSubstituted) && len(rec.getReleased()) == 0)
	} else {
		require.True(t, !errors.Is(err, errStagedInputSubstituted) && strings.Contains(err.Error(), "vanished before the publish bind") && len(rec.getReleased()) == 1)
		requireMissingOS(t, rec.getReleased()[0].backupPath)
	}

	dir := t.TempDir()
	staged, dest, prov = stageWithHandle(t, fs, dir, "w48 replace genuine bytes")
	mustWriteOS(t, dest, "old poster bytes")
	attacked, rec = wedgePublishSwap(t, "w48 replace window plant"), &mockLedger{}
	skipped, replaced, err = installOver(fs, staged, dest, "w48-replace-window", rec, prov)
	require.True(t, *attacked && !skipped && replaced && closedHandle(prov.handle))
	if runtime.GOOS == "windows" {
		r, c, _, _, _ := rec.counts()
		require.True(t, errors.Is(err, errStagedInputSubstituted) && r == 1 && c == 0 && len(rec.getReleased()) == 0)
		requireBodyOS(t, dest, "w48 replace window plant")
		requireBodyOS(t, staged+".w48-away", "w48 replace genuine bytes")
		return
	}
	_, c, _, _, _ := rec.counts()
	require.True(t, err == nil && c == 1)
	requireBodyOS(t, dest, "w48 replace genuine bytes")
	for _, name := range dirNames(t, fs, dir) {
		require.NotContains(t, string(mustReadOS(t, filepath.Join(dir, name))), "w48 replace window plant")
	}
}

func TestInstallOverwritingW48_RefusalClassRouting(t *testing.T) {
	verify := fmt.Errorf("w48: %w: planted", fsutil.ErrPublishStagedVerify)
	idBreak := fmt.Errorf("w48: %w", fsutil.ErrPublishStagedIdentityBreak)
	exhausted := fmt.Errorf("w48: %w: %w", fsutil.ErrPublishStagedExhausted, fsutil.ErrPublishStagedIdentityBreak)
	completed := fmt.Errorf("w48: %w: linked but unproven", fsutil.ErrPublishCompleted)
	for _, tc := range []struct {
		name         string
		err          error
		replace, sub bool
	}{
		{"c-verify", verify, false, true}, {"c-id", idBreak, false, true}, {"c-exh", exhausted, false, true}, {"c-comp", completed, false, false},
		{"r-verify", verify, true, true}, {"r-id", idBreak, true, true},
	} {
		fs, rec := afero.NewMemMapFs(), &mockLedger{}
		staged, dest, prov := stageWithHandle(t, fs, "/w48/"+tc.name, "AAA")
		if tc.replace {
			mustWrite(t, fs, dest, "old poster bytes")
		}
		stubPublishErr(t, tc.err)
		skipped, replaced, err := installOver(fs, staged, dest, "w48-"+tc.name, rec, prov)
		require.True(t, err != nil && !skipped && replaced == tc.replace && errors.Is(err, errStagedInputSubstituted) == tc.sub)
		if tc.sub {
			requireBody(t, fs, staged, "AAA")
		} else {
			require.ErrorIs(t, err, fsutil.ErrPublishCompleted)
		}
		if tc.replace {
			require.Len(t, rec.getReleased(), 1)
			requireBody(t, fs, dest, "old poster bytes")
		} else {
			requireMissing(t, fs, dest)
		}
	}
}

func TestBindStagedAndCandidateProvenanceW48(t *testing.T) {
	fs := afero.NewOsFs()
	for _, kind := range []string{"vanished", "dir", "mismatch", "symlink"} {
		if kind == "symlink" && runtime.GOOS == "windows" {
			continue
		}
		dir := t.TempDir()
		staged, _, prov := stageWithHandle(t, fs, dir, "VALID")
		require.NoError(t, prov.handle.Close())
		switch kind {
		case "vanished":
			require.NoError(t, os.Remove(staged))
		case "dir":
			require.NoError(t, os.Remove(staged))
			require.NoError(t, os.Mkdir(staged, 0o755))
		case "mismatch":
			require.NoError(t, os.Rename(staged, staged+".hidden"))
			mustWriteOS(t, staged, "VALID-but-longer-substitute")
		case "symlink":
			require.NoError(t, os.Remove(staged))
			tgt := filepath.Join(dir, "foreign-target")
			mustWriteOS(t, tgt, "foreign bytes")
			mustSymlink(t, tgt, staged)
		}
		bound, err := bindStagedProvenanceHandle(fs, staged, prov.identity)
		wantSub := kind != "vanished"
		require.True(t, bound == nil && errors.Is(err, errStagedInputSubstituted) == wantSub && (wantSub || errors.Is(err, os.ErrNotExist)), kind)
		if kind == "mismatch" {
			requireBodyOS(t, staged, "VALID-but-longer-substitute")
		} else if kind == "symlink" {
			require.NotZero(t, mustLstat(t, staged).Mode()&os.ModeSymlink)
		}
	}
	mfs := newStatFailOpenFileFS(afero.NewMemMapFs(), errors.New("w48 fd stat wedge"))
	mustWrite(t, mfs, "/staged", "AAA")
	bound, err := bindStagedProvenanceHandle(mfs, "/staged", captureInstalledDestIdentity(mfs, "/staged"))
	require.True(t, bound == nil && errors.Is(err, errStagedInputSubstituted) && strings.Contains(err.Error(), "failed the publish bind fstat"))

	for _, tc := range []struct {
		fs      afero.Fs
		wantErr error
		known   bool
	}{
		{newStatFailOpenFileFS(afero.NewMemMapFs(), errors.New("wedge")), nil, true},
		{newLstatFailFS(newStatFailOpenFileFS(afero.NewMemMapFs(), errors.New("wedge")), errors.New("lstat")), errCandidateProvenanceUnprobeable, false},
		{newSubstFS(afero.NewMemMapFs()), errStagedInputSubstituted, false},
	} {
		mustWrite(t, tc.fs, "/c", "cropped")
		p, berr := bindCandidateProvenance(tc.fs, "/c", installedDestIdentity{})
		require.True(t, errors.Is(berr, tc.wantErr) && p.identity.known == tc.known && p.handle == nil)
	}
	srv, _ := serveBytes(t, "image/jpeg", twoToneSourceBytes(t))
	dir, m := t.TempDir(), cropMovie("W48-OSFS", srv.URL+"/cover.jpg", nil, true)
	d := NewDownloader(srv.Client(), fs, posterCfg(), nil)
	dest := posterDest(d, m, dir)
	res, err := d.downloadPoster(context.Background(), m, dir, nil, true, nil, downloadLedger{})
	_, w, h := decodeResultPoster(t, fs, dest)
	require.True(t, err == nil && res.Downloaded && res.LocalPath == dest && len(dirNames(t, fs, dir)) == 1 && w >= 469 && w <= 475 && h == 600)
}

func TestInstallOverwriting_W14_W15_W16_W22_W25_W26(t *testing.T) {
	base := afero.NewMemMapFs()
	dest, staged := replaceDir(t, base, "/out/W14A")
	_, _, err := installOver(afero.NewReadOnlyFs(base), staged, dest, "w14a-err", &mockLedger{})
	require.Error(t, err)
	rel, err := fsutil.AcquireReplacementBusy(base, dest)
	require.NoError(t, err)
	skipped, replaced, err := installOver(base, staged, dest, "w14a-busy", &mockLedger{})
	rel()
	require.True(t, err == nil && skipped && replaced)
	requireBody(t, base, dest, "original bytes")

	bk, sentinel := "/out/W14B/poster.jpg.dlbak.0123", errors.New("stat wedged")
	require.ErrorIs(t, rearmReplacementBackup(newStatErrorFS(afero.NewMemMapFs(), bk, sentinel), "/out/W14B/poster.jpg", bk), sentinel)

	dest, staged = "/out/W16/poster.jpg", "/out/W16/poster.tmp"
	rec := &mockLedger{}
	mustWriteAll(t, base, staged, "new")
	churn := &hookLstaterFS{
		hookFS: hookFS{Fs: base, rename: func(o, n string) error {
			if pathEq(n, dest) {
				return &os.PathError{Op: "rename", Path: n, Err: os.ErrExist}
			}
			return base.Rename(o, n)
		}},
		lstat: func(n string) (os.FileInfo, bool, error) {
			if pathEq(n, dest) {
				return nil, false, os.ErrNotExist
			}
			return baseLstat(base, n)
		},
	}
	skipped, replaced, err = installOver(churn, staged, dest, "w16-churn", rec)
	require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && strings.Contains(err.Error(), "foreign writers claimed the destination") && !skipped && replaced && len(rec.get()) == 0)
	requireMissing(t, base, fsutil.ReplacementBusyPath(dest))

	resetBackupOrdinal(t)
	dest, staged = replaceDir(t, base, "/out/W22")
	for ord := uint64(1); ord <= backupNameClaimTries; ord++ {
		mustWrite(t, base, backupCandidate(dest, "w22-exhaust", ord), "occupied")
	}
	skipped, replaced, err = installOver(base, staged, dest, "w22-exhaust", rec)
	require.True(t, err != nil && strings.Contains(err.Error(), "backup names exhausted") && !skipped && replaced && len(rec.get()) == 0)
	requireBody(t, base, dest, "original bytes")
	_, _, err = installOver(failLstatWhen(base, func(n string) bool { return strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".") }, sentinel), staged, dest, "w22-err", &mockLedger{})
	require.ErrorIs(t, err, sentinel)

	dest, staged = replaceDir(t, base, "/out/W25")
	renamed := false
	sp := &hookFS{
		Fs: base,
		stat: func(n string) (os.FileInfo, error) {
			info, serr := base.Stat(n)
			if serr == nil && pathEq(n, dest) {
				return modeInfo{FileInfo: info, mode: os.ModeNamedPipe | info.Mode().Perm()}, nil
			}
			return info, serr
		},
		rename: func(o, n string) error {
			if pathEq(o, dest) {
				renamed = true
			}
			return base.Rename(o, n)
		},
	}
	skipped, replaced, err = installOver(sp, staged, dest, "w25-special", rec)
	require.True(t, err == nil && skipped && replaced && !renamed && len(rec.get()) == 0)

	fired, rec2 := false, &mockLedger{}
	staged, dest = memFix(t, base, "old bytes on disk")
	skipped, replaced, err = installOver(newRenameFS(base, func(o, n string) error {
		rerr := base.Rename(o, n)
		if rerr == nil && n == dest && strings.HasPrefix(filepath.Base(o), ".staged") {
			fired = true
			swapFile(t, base, dest, "foreign writer longer payload")
		}
		return rerr
	}), staged, dest, "w26-swap", rec2)
	require.True(t, errors.Is(err, fsutil.ErrPublishStagedIdentityBreak) && strings.Contains(err.Error(), "rollback restore refused") && fired && !skipped && replaced && len(rec2.getReleased()) == 0)
	requireBody(t, base, dest, "foreign writer longer payload")
	requireBody(t, base, rec2.firstRecord().backupPath, "old bytes on disk")
}

func TestInstallOverwriting_CoverageW1B_AndPosterW1B(t *testing.T) {
	swapErr, recErr, restoreErr, statErr := errors.New("swap fail"), errors.New("record fail"), errors.New("restore fail"), errors.New("stat fail")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	skipped, replaced, err := newLockedDownloader(afero.NewMemMapFs()).installOverwriting(ctx, "/out/s", "/out/d", downloadLedger{})
	require.True(t, errors.Is(err, context.Canceled) && !skipped && replaced)
	_, _, err = installOver(newStatErrorFS(afero.NewMemMapFs(), "/out/stat.dest", statErr), "/out/s", "/out/stat.dest", "", nil)
	require.ErrorIs(t, err, statErr)

	for _, tc := range []struct {
		name     string
		recErr   error
		failSwap bool
		wantErr  error
	}{{"rec", recErr, false, recErr}, {"rep", nil, true, swapErr}} {
		base := afero.NewMemMapFs()
		dest, staged := replaceDir(t, base, "/out/"+tc.name)
		fs := newRenameFS(base, func(o, n string) error {
			if pathEq(n, dest) && tc.failSwap && pathEq(o, staged) {
				return swapErr
			}
			if pathEq(n, dest) && strings.Contains(o, backupSuffixForDest) {
				return restoreErr
			}
			return base.Rename(o, n)
		})
		skipped, replaced, err = installOver(fs, staged, dest, "cov", &mockLedger{recordErr: tc.recErr})
		require.True(t, err != nil && strings.Contains(err.Error(), tc.wantErr.Error()) && strings.Contains(err.Error(), restoreErr.Error()) && !skipped && replaced)
	}
	srv := serveJPEG(t, 600, 400, color.RGBA{A: 255})
	base, dest := afero.NewMemMapFs(), "/out/COV-W1B-poster.jpg"
	mustWrite(t, base, dest, "old")
	fs := failRenameWhen(base, func(o, n string) bool { return pathEq(n, dest) && strings.HasSuffix(o, ".crop.tmp") }, swapErr)
	m := &models.Movie{ID: "COV-W1B", Poster: models.PosterState{CoverURL: srv.URL + "/poster.jpg", ShouldCropPoster: true}}
	res, err := NewDownloader(srv.Client(), fs, posterCfg(), nil).WithDestLocks(fsutil.NewKeyedLockRegistry()).downloadPoster(context.Background(), m, "/out", nil, true, nil, downloadLedger{opID: "cov-poster-error", recorder: &mockLedger{}})
	require.True(t, err != nil && strings.Contains(err.Error(), swapErr.Error()) && !res.Downloaded && !res.Replaced)
	requireBody(t, base, dest, "old")
	res2, err := NewDownloader(srv.Client(), base, posterCfg(), nil).WithDestLocks(fsutil.NewKeyedLockRegistry()).downloadPoster(context.Background(), m, "/out", nil, true, nil)
	require.True(t, err == nil && res2.Skipped && !res2.Downloaded)
}

func TestInstallOverwriting_ConfirmRollbackAndFactsW25_W31_W63(t *testing.T) {
	runConfirm := func(op string, hook func(afero.Fs, string, *mockLedger)) (afero.Fs, *mockLedger, error) {
		fs := afero.NewMemMapFs()
		staged, dest := memFix(t, fs, "old bytes on disk")
		rec := &mockLedger{fs: fs, confirmErr: errors.New("wedged")}
		if hook != nil {
			rec.confirmHook = func() { hook(fs, dest, rec) }
		}
		_, _, err := installOver(fs, staged, dest, op, rec)
		return fs, rec, err
	}
	fs, rec, err := runConfirm("w25-swap", func(f afero.Fs, dest string, _ *mockLedger) { swapFile(t, f, dest, "foreign") })
	require.True(t, err != nil && strings.Contains(err.Error(), "rollback restore refused") && len(rec.getReleased()) == 0)
	requireBody(t, fs, rec.firstRecord().backupPath, "old bytes on disk")
	fs, rec, err = runConfirm("w25-f2", func(f afero.Fs, _ string, r *mockLedger) {
		swapFile(t, f, r.firstRecord().backupPath, "foreign backup")
	})
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
	requireBody(t, fs, rec.firstRecord().backupPath, "foreign backup")

	if runtime.GOOS != "windows" {
		tmp := t.TempDir()
		d3, s3, f3 := filepath.Join(tmp, "poster.jpg"), filepath.Join(tmp, ".staged"), filepath.Join(tmp, "foreign.jpg")
		mustWriteOS(t, s3, "new bytes, same length!")
		mustWriteOS(t, d3, "old poster bytes here.")
		mustWriteOS(t, f3, "new bytes, same length!")
		rec3 := &mockLedger{confirmErr: errors.New("wedged")}
		rec3.confirmHook = func() {
			info := mustLstat(t, d3)
			_ = os.Rename(f3, d3)
			_ = os.Chtimes(d3, info.ModTime(), info.ModTime())
		}
		_, _, err = installOver(afero.NewOsFs(), s3, d3, "w25-devino", rec3)
		require.ErrorContains(t, err, "rollback restore refused")
		requireBodyOS(t, rec3.firstRecord().backupPath, "old poster bytes here.")
	}
	base, sentinel, recCap := afero.NewMemMapFs(), errors.New("capture unavailable"), &mockLedger{}
	cfs := newStatFS(base, func(n string) (os.FileInfo, error) {
		info, serr := base.Stat(n)
		if serr == nil && strings.Contains(n, ".dlbak.") && info != nil && info.Size() > 0 {
			return nil, sentinel
		}
		return info, serr
	})
	staged, dest := memFix(t, cfs, "old bytes on disk")
	_, _, err = installOver(cfs, staged, dest, "w25-cap", recCap)
	require.True(t, errors.Is(err, sentinel) && len(recCap.get()) == 0)
	requireBody(t, cfs, dest, "old bytes on disk")

	mustWrite(t, base, "/bk", "payload")
	facts, err := captureReplacementBackupFacts(base, "/bk")
	require.True(t, err == nil && facts.Size == int64(len("payload")))
	for _, badFS := range []afero.Fs{
		newStatErrorFS(base, "/bk", errors.New("stat")),
		newStatFS(base, func(string) (os.FileInfo, error) { return nil, nil }),
		failOpenFileWhen(base, func(string, int) bool { return true }, errors.New("open")),
		wrapOpenFile(base, nil, func(_ string, fh afero.File) afero.File {
			return &hookFile{File: fh, read: func([]byte) (int, error) { return 0, errors.New("read") }}
		}),
	} {
		_, err = captureReplacementBackupFacts(badFS, "/bk")
		require.Error(t, err)
	}
	for _, tc := range []struct {
		sha              string
		replace, wantErr bool
	}{{sha256Hex([]byte("AAAAAAAAAAAAAAAA")), true, true}, {sha256Hex([]byte("AAAAAAAAAAAAAAAA")), false, false}, {"", true, false}} {
		mfs := afero.NewMemMapFs()
		mustWrite(t, mfs, "/dest", "installed")
		mustWrite(t, mfs, "/backup", "AAAAAAAAAAAAAAAA")
		info := mustStat(t, mfs, "/backup")
		mt := info.ModTime()
		f := models.ReplacementBackupFacts{Size: info.Size(), ModUnix: mt.Unix(), SHA256: tc.sha}
		if tc.replace {
			mustWrite(t, mfs, "/backup", "BBBBBBBBBBBBBBBB")
			require.NoError(t, mfs.Chtimes("/backup", mt, mt))
		}
		_, err = copyBackupToDestBoundFacts(mfs, "/backup", "/dest", &f)
		if tc.wantErr {
			require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
			requireBody(t, mfs, "/dest", "installed")
		} else {
			require.True(t, err == nil && copyBackupToDest(mfs, "/backup", "/dest") == nil)
		}
	}
	prevRecheck := rollbackRestoredDestStillOurs
	rollbackRestoredDestStillOurs = func(fsys afero.Fs, target string, _ installedDestIdentity) bool {
		swapFile(t, fsys, target, "foreign")
		return false
	}
	fs, rec, err = runConfirm("w31-dest", nil)
	require.True(t, err != nil && strings.Contains(err.Error(), "no longer names the restored object") && len(rec.get()) == 1)
	requireBody(t, fs, "/w25/"+t.Name()+"/poster.jpg", "foreign")

	var bkRec *mockLedger
	rollbackRestoredDestStillOurs = func(fsys afero.Fs, _ string, _ installedDestIdentity) bool {
		swapFile(t, fsys, bkRec.firstRecord().backupPath, "foreign backup longer")
		return true
	}
	fs2 := afero.NewMemMapFs()
	s2, d2 := memFix(t, fs2, "old bytes on disk")
	bkRec = &mockLedger{fs: fs2, confirmErr: errors.New("w31 confirm fail")}
	_, _, err = installOver(fs2, s2, d2, "w31-bk", bkRec)
	rollbackRestoredDestStillOurs = prevRecheck
	require.ErrorContains(t, err, "backup cleanup failed")
	requireBody(t, fs2, bkRec.firstRecord().backupPath, "foreign backup longer")

	bk := "/w31rm/poster.jpg.dlbak.0123"
	mustWrite(t, base, bk, "copied bytes")
	copied, _ := lstatBackupCandidate(base, bk)
	hold, err := quarantineRollbackBackupForRemoval(newStatErrorFS(base, bk, sentinel), bk, copied, "w31")
	require.True(t, hold == nil && errors.Is(err, sentinel))

	if runtime.GOOS != "windows" {
		osfs, dir := afero.NewOsFs(), t.TempDir()
		bkOS, foreign := filepath.Join(dir, "bk"), filepath.Join(dir, "foreign")
		mustWriteOS(t, bkOS, "copied bytes, exact length")
		ci, _ := lstatBackupCandidate(osfs, bkOS)
		mustWriteOS(t, foreign, "foreign plant, exact length")
		fi := mustLstat(t, foreign)
		require.NoError(t, os.Rename(foreign, bkOS))
		require.NoError(t, os.Chtimes(bkOS, ci.ModTime(), ci.ModTime()))
		h, qerr := quarantineRollbackBackupForRemoval(osfs, bkOS, ci, "w31")
		require.True(t, h == nil && qerr != nil && os.SameFile(mustLstat(t, bkOS), fi))
		_ = os.Remove(bkOS)
		require.NoError(t, os.Symlink(filepath.Join(dir, "nowhere"), bkOS))
		h, qerr = quarantineRollbackBackupForRemoval(osfs, bkOS, ci, "w31")
		require.True(t, h == nil && qerr != nil)

		d2, b2, f2 := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.jpg.dlbak.4321"), filepath.Join(dir, "foreign.jpg")
		mustWriteOS(t, d2, "installed bytes")
		mustWriteOS(t, b2, "pre-existing bytes")
		bf, berr := copyBackupToDestBound(osfs, b2, d2)
		require.True(t, berr == nil && os.SameFile(mustLstat(t, b2), bf.copied) && rollbackRestoredDestStillOurs(osfs, d2, bf.restored))
		mustWriteOS(t, f2, "pre-existing bytes")
		_ = os.Rename(f2, d2)
		_ = os.Chtimes(d2, bf.restored.modTime, bf.restored.modTime)
		require.False(t, rollbackRestoredDestStillOurs(osfs, d2, bf.restored))
		_ = os.Remove(d2)
		require.True(t, !rollbackRestoredDestStillOurs(osfs, d2, bf.restored) && rollbackRestoredDestStillOurs(osfs, d2, installedDestIdentity{}))
	}
}

func TestInstallOverwriting_W17_W21_W15_W36_W37_W7R_W7S(t *testing.T) {
	logs, base, recErr := captureLogs(t), afero.NewMemMapFs(), errors.New("w17 record wedged")
	resetBackupOrdinal(t)
	dest, staged := replaceDir(t, base, "/out/W17")
	rec := &mockLedger{recordErr: recErr, recordHook: func() { mustWrite(t, base, dest, "foreign bytes") }}
	_, _, err := installOver(base, staged, dest, "w17", rec)
	require.True(t, errors.Is(err, recErr) && strings.Contains(err.Error(), "rollback restore refused") && strings.Contains(logs.String(), "refused"))
	requireBody(t, base, dest, "foreign bytes")

	installErr, fired := errors.New("install wedged"), false
	dest, staged = replaceDir(t, base, "/out/W21-CLEAN")
	fs := newRenameFS(base, func(o, n string) error {
		if pathEq(n, dest) && strings.HasSuffix(o, ".tmp") {
			return installErr
		}
		if !fired && strings.Contains(filepath.Base(o), ".dlrstr.") && strings.Contains(filepath.Base(n), backupSuffixForDest) {
			fired = true
			if rerr := base.Rename(o, n); rerr != nil {
				return rerr
			}
			return fmt.Errorf("publish: %w", fsutil.ErrPublishCompleted)
		}
		return base.Rename(o, n)
	})
	rec = &mockLedger{releaseErr: errors.New("release wedged")}
	_, _, err = installOver(fs, staged, dest, "w21-clean", rec)
	require.True(t, errors.Is(err, installErr) && rec.getPendings()[0].kind == models.RestorePendingKindClean && strings.Contains(logs.String(), "marked restore-pending (clean)"))

	opens := 0
	dest, staged = replaceDir(t, base, "/out/W21-CNPLAIN")
	rec = &mockLedger{confirmErr: errors.New("confirm outage"), releaseErr: errors.New("confirm outage")}
	_, _, err = installOver(newOpenFileFS(base, func(n string, f int, p os.FileMode) (afero.File, error) {
		if strings.Contains(filepath.Base(n), ".dlrstr.") && f&os.O_CREATE != 0 {
			if opens++; opens > 1 {
				return nil, errors.New("rearm open wedged")
			}
		}
		return base.OpenFile(n, f, p)
	}), staged, dest, "w21-cnplain", rec)
	require.True(t, err != nil && strings.Contains(err.Error(), "install-confirm") && rec.getPendings()[0].kind == models.RestorePendingKindRearmRefused && strings.Contains(logs.String(), "marked restore-pending (rearm-refused)"))

	markErr := errors.New("mark wedged")
	dest, staged = replaceDir(t, base, "/out/W21-TRIPLE")
	rec = &mockLedger{releaseErr: errors.New("release wedged"), markErr: markErr}
	_, _, err = installOver(&hookFS{
		Fs: base,
		openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if strings.Contains(n, ".dlrstr.") {
				return nil, errors.New("rearm")
			}
			return base.OpenFile(n, f, p)
		},
		rename: func(o, n string) error {
			if pathEq(n, dest) && strings.HasSuffix(o, ".tmp") {
				return installErr
			}
			return base.Rename(o, n)
		},
	}, staged, dest, "w21-triple", rec)
	require.True(t, errors.Is(err, installErr) && len(rec.get()) == 1 && len(rec.getPendings()) == 0 && strings.Contains(logs.String(), markErr.Error()))

	for _, tc := range []struct {
		op       string
		wantSkip bool
	}{{"w15-race", false}, {"   ", true}} {
		resetBackupOrdinal(t)
		dir, landed, r := "/out/W15-"+strings.TrimSpace(tc.op), false, &mockLedger{}
		d, s := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.tmp")
		mustWriteAll(t, base, s, "new")
		sk, rp, ierr := installOver(newRenameFS(base, func(o, n string) error {
			if !landed && pathEq(n, d) {
				landed = true
				mustWrite(t, base, d, "racer-bytes")
				return &os.PathError{Op: "rename", Path: n, Err: os.ErrExist}
			}
			return base.Rename(o, n)
		}), s, d, tc.op, r)
		require.True(t, ierr == nil && sk == tc.wantSkip && rp)
		if tc.wantSkip {
			requireBody(t, base, d, "racer-bytes")
			require.Empty(t, r.get())
		} else {
			requireBody(t, base, d, "new")
			requireBody(t, base, r.firstRecord().backupPath, "racer-bytes")
		}
	}
	w36 := func(name, op string, wrap func(afero.Fs, string) afero.Fs) (*mockLedger, error) {
		resetBackupOrdinal(t)
		m := afero.NewMemMapFs()
		d, s := replaceDir(t, m, "/out/"+name)
		r := &mockLedger{}
		_, _, e := installOver(wrap(m, d), s, d, op, r)
		return r, e
	}
	var swapped *[]string
	_, err = w36("W36", "w36-swap", func(m afero.Fs, _ string) afero.Fs {
		var f *hookFS
		f, swapped = newCloseSwapFS(m, backupClaimMatch, "foreign occupant", 1)
		return f
	})
	require.True(t, err == nil && len(*swapped) == 1)

	_, err = w36("W36-ALL", "w36-all", func(m afero.Fs, _ string) afero.Fs {
		var f *hookFS
		f, swapped = newCloseSwapFS(m, backupClaimMatch, "foreign occupant", -1)
		return f
	})
	require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && len(*swapped) == backupNameClaimTries)

	if runtime.GOOS != "windows" {
		tmp := t.TempDir()
		cl, fg := filepath.Join(tmp, "claimed"), filepath.Join(tmp, "foreign")
		mustWriteOS(t, cl, "")
		mustWriteOS(t, fg, "")
		ci := mustLstat(t, cl)
		_ = os.Chtimes(fg, ci.ModTime(), ci.ModTime())
		_ = os.Remove(cl)
		_ = os.Rename(fg, cl)
		require.ErrorIs(t, overwriteBackupReservationStillOurs(afero.NewOsFs(), cl, ci), fsutil.ErrPublishCollision)
	}
	sentinel, closeErr := errors.New("stat wedged"), errors.New("close wedged")
	_, err = w36("W36-STAT", "w36-stat", func(m afero.Fs, _ string) afero.Fs {
		return wrapOpenFile(m, backupClaimMatch, func(_ string, fh afero.File) afero.File {
			return &hookFile{File: fh, stat: func() (os.FileInfo, error) { return nil, sentinel }}
		})
	})
	require.ErrorIs(t, err, sentinel)

	calls, victim := 0, ""
	var w37FS afero.Fs
	_, err = w36("W37-PLANT", "w37-plant", func(m afero.Fs, _ string) afero.Fs {
		w37FS = m
		return newLstatFS(m, func(n string) (os.FileInfo, bool, error) {
			if strings.Contains(filepath.ToSlash(n), backupSuffixForDest+".") {
				if calls++; calls == 3 {
					victim = n
					swapFile(t, m, n, "foreign occupant")
				}
			}
			return baseLstat(m, n)
		})
	})
	require.True(t, errors.Is(err, fsutil.ErrPublishCollision) && calls == 3)
	requireBody(t, w37FS, victim, "foreign occupant")

	var w7d string
	rec, err = w36("W7R-WIN", "w7r", func(m afero.Fs, d string) afero.Fs {
		w7d = d
		occ := map[string]string{filepath.Clean(backupCandidate(d, "w7r", 1)): "f1", filepath.Clean(backupCandidate(d, "w7r", 2)): "f2"}
		return newOpenFileFS(m, func(n string, f int, p os.FileMode) (afero.File, error) {
			if f&os.O_CREATE != 0 && f&os.O_EXCL != 0 {
				if v, ok := occ[filepath.Clean(n)]; ok {
					delete(occ, filepath.Clean(n))
					mustWrite(t, m, n, v)
					return nil, os.ErrExist
				}
			}
			return m.OpenFile(n, f, p)
		})
	})
	require.True(t, err == nil && rec.firstRecord().backupPath == backupCandidate(w7d, "w7r", 3))

	_, err = w36("W7R-CLOSE", "w7r-close", func(m afero.Fs, _ string) afero.Fs {
		return wrapOpenFile(m, backupClaimMatch, func(_ string, fh afero.File) afero.File {
			return &hookFile{File: fh, close: func() error { _ = fh.Close(); return closeErr }}
		})
	})
	require.ErrorIs(t, err, closeErr)

	if runtime.GOOS != "windows" {
		for _, live := range []bool{false, true} {
			root := t.TempDir()
			d, s, tgt, r := filepath.Join(root, "poster.jpg"), filepath.Join(root, "poster.tmp"), filepath.Join(root, "target.jpg"), &mockLedger{}
			mustWriteOS(t, s, "new")
			if live {
				mustWriteOS(t, tgt, "real")
			}
			mustSymlink(t, tgt, d)
			sk, rp, lerr := installOver(afero.NewOsFs(), s, d, "w7s", r)
			require.True(t, lerr == nil && sk && rp && len(r.get()) == 0)
		}
	}
	_, err = w36("W7S-NIL", "w7s-nil", func(m afero.Fs, _ string) afero.Fs {
		return newLstatFS(m, func(string) (os.FileInfo, bool, error) { return nil, true, nil })
	})
	require.ErrorContains(t, err, "no file information")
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
	fs := afero.NewMemMapFs()
	mustWrite(t, fs, "/output/TEST-001-fanart.jpg", "old bytes")
	dl := func(c httpclient.HTTPClient, cfg *Config, cmd DownloadCmd) (*DownloadResult, *DownloadOutcome, error) {
		out, e := NewDownloader(c, fs, cfg, nil).Download(context.Background(), cmd)
		return &out.Results[0], out, e
	}
	emptySrv, _ := serveBytes(t, "", nil)
	r0, _, err := dl(emptySrv.Client(), &Config{DownloadCover: true}, DownloadCmd{Movie: &models.Movie{ID: "TEST-001", Poster: models.PosterState{CoverURL: emptySrv.URL + "/cover.jpg"}}, DestDir: "/output", OverwriteExistingMedia: true})
	require.True(t, err != nil && strings.Contains(r0.Error.Error(), "0 bytes"))
	requireBody(t, fs, "/output/TEST-001-fanart.jpg", "old bytes")
	_, _, err = dl(&http.Client{Transport: truncTransport{}}, &Config{DownloadCover: true}, DownloadCmd{Movie: &models.Movie{ID: "TEST-001", Poster: models.PosterState{CoverURL: "http://unit.test/cover.jpg"}}, DestDir: "/output", OverwriteExistingMedia: true})
	require.Error(t, err)
	requireBody(t, fs, "/output/TEST-001-fanart.jpg", "old bytes")

	srv, hits := serveBytes(t, "application/octet-stream", []byte("new bytes"))
	mustWrite(t, fs, "/output/TEST-002-fanart.jpg", "old bytes")
	r0, _, err = dl(srv.Client(), &Config{DownloadCover: true}, DownloadCmd{Movie: &models.Movie{ID: "TEST-002", Poster: models.PosterState{CoverURL: srv.URL + "/cover.jpg"}}, DestDir: "/output"})
	require.True(t, err == nil && hits.Load() == 0 && !r0.Downloaded && !r0.Replaced)

	jsrv := serveJPEG(t, 600, 400, color.RGBA{A: 255})
	_, out, err := dl(jsrv.Client(), posterCfg(), DownloadCmd{Movie: &models.Movie{ID: "TEST-008", Poster: models.PosterState{CoverURL: jsrv.URL + "/cover.jpg", ShouldCropPoster: true}}, DestDir: "/output", OverwriteExistingMedia: true})
	path := nativePath("/output/TEST-008-poster.jpg")
	require.True(t, err == nil && len(out.CreatedPaths) > 0 && out.CreatedPaths[0] == path && out.DownloadedPaths[0] == path)
	assertNoUniqueTemps(t, fs, "/output")

	results, err := newMemDL(srv.Client(), &Config{DownloadActress: true}).downloadAllWithExtrafanart(context.Background(), &models.Movie{ID: "TEST-013", Actresses: []models.Actress{{FirstName: "Test", LastName: "Actress", ThumbURL: srv.URL + "/actress.jpg"}}}, "/output", &MultipartInfo{IsMultiPart: true, PartNumber: 2}, false, true, &sync.Map{})
	require.NoError(t, err)
	found := false
	for _, r := range results {
		if r.Type == MediaTypeActress {
			found = r.Downloaded
		}
	}
	assert.True(t, found && hits.Load() == 1)

	srv2, hits2 := serveBytes(t, "application/octet-stream", []byte("shared"))
	statErr := errors.New("permission denied")
	res, err := NewDownloader(srv2.Client(), newStatErrorFS(afero.NewMemMapFs(), "/output/TEST-005.jpg", statErr), &Config{DownloadCover: true}, nil).download(context.Background(), srv2.URL+"/cover.jpg", nativePath("/output/TEST-005.jpg"), MediaTypeCover, true, nil)
	require.True(t, errors.Is(err, statErr) && hits2.Load() == 0 && !res.Downloaded)

	dedup, d := &sync.Map{}, NewDownloader(srv2.Client(), fs, &Config{DownloadCover: true}, nil)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = d.download(context.Background(), srv2.URL+"/shared.jpg", "/output/shared.jpg", MediaTypeTrailer, true, dedup)
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), hits2.Load())
	res, err = d.download(context.Background(), srv2.URL+"/shared.jpg", "/output/shared.jpg", MediaTypeTrailer, true, &sync.Map{}, downloadLedger{opID: "solo", recorder: &mockLedger{}})
	require.True(t, err == nil && res.Downloaded && res.Replaced && hits2.Load() == 2)

	rec := &mockLedger{}
	for _, k := range []string{"a", "b"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			_, _ = d.download(context.Background(), srv2.URL+"/"+key, "/output/shared.jpg", MediaTypeCover, true, nil, downloadLedger{opID: "op-" + key, recorder: rec})
		}(k)
	}
	wg.Wait()
	assert.Len(t, rec.get(), 2)
	failRec := &mockLedger{confirmErr: errors.New("db wedged")}
	res, err = d.download(context.Background(), srv2.URL+"/c.jpg", "/output/shared.jpg", MediaTypeCover, true, nil, downloadLedger{opID: "cnf", recorder: failRec})
	require.True(t, err != nil && !res.Downloaded && len(failRec.get()) == 0)

	mustWrite(t, fs, "/output/ASF.jpg", "old")
	_, err = NewDownloader(srv2.Client(), failRenameWhen(fs, func(s, dst string) bool {
		return strings.Contains(s, "/output/ASF.jpg") || strings.Contains(dst, "/output/ASF.jpg")
	}, errors.New("rename wedged")), &Config{DownloadCover: true}, nil).download(context.Background(), srv2.URL+"/c.jpg", "/output/ASF.jpg", MediaTypeCover, true, nil, downloadLedger{opID: "asf", recorder: &mockLedger{}})
	require.ErrorContains(t, err, "set aside")
	mustWriteAll(t, fs, "/output/DIR/keep.txt", "keep")
	res, err = d.download(context.Background(), srv2.URL+"/c.jpg", "/output/DIR", MediaTypeCover, true, nil, downloadLedger{opID: "dir", recorder: &mockLedger{}})
	require.True(t, err == nil && res.Skipped && !res.Downloaded)
	if runtime.GOOS != "windows" {
		tmp := t.TempDir()
		realP, linkP := filepath.Join(tmp, "real.jpg"), filepath.Join(tmp, "link.jpg")
		mustWriteOS(t, realP, "real")
		require.NoError(t, os.Symlink(realP, linkP))
		res, err = NewDownloader(srv2.Client(), afero.NewOsFs(), &Config{DownloadCover: true}, nil).download(context.Background(), srv2.URL+"/c.jpg", linkP, MediaTypeCover, true, nil, downloadLedger{opID: "sym", recorder: &mockLedger{}})
		require.True(t, err == nil && res.Skipped && !res.Downloaded)
		requireBodyOS(t, realP, "real")
	}

	ready, release, errs := make(chan struct{}, 2), make(chan struct{}), make([]error, 2)
	var once sync.Once
	relAll := func() { once.Do(func() { close(release) }) }
	defer relAll()
	client := stubHTTPClient{fn: func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: &shortBody{ready: ready, release: release}, Header: make(http.Header), ContentLength: 2, Request: req}, nil
	}}
	dc := NewDownloader(client, fs, &Config{}, nil)
	for i := range errs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, errs[idx] = dc.download(context.Background(), "https://example.test/c.jpg", "/output/collision.jpg", MediaTypeTrailer, true, nil)
		}(i)
	}
	<-ready
	<-ready
	relAll()
	wg.Wait()
	require.True(t, errs[0] == nil && errs[1] == nil)
	assertNoUniqueTemps(t, fs, "/output")
}

func TestRollbackBackupQuarantine_W30_W32_W34_W42_W44(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		openErr    error
		statFn     func() (os.FileInfo, error)
	}{
		{"reopen", "reopen wedged", errors.New("reopen wedged"), nil},
		{"stat", "stat wedged", nil, func() (os.FileInfo, error) { return nil, errors.New("stat wedged") }},
		{"nil", "not the regular file", nil, func() (os.FileInfo, error) { return nil, nil }},
	} {
		base, bk := afero.NewMemMapFs(), "/w34/"+tc.name+"/bk.dlbak.0123"
		mustWriteAll(t, base, bk, "old bytes")
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if pathEq(n, bk) {
				if tc.openErr != nil {
					return nil, tc.openErr
				}
				real, err := base.OpenFile(n, os.O_RDONLY, 0)
				if err != nil {
					return nil, err
				}
				return &hookFile{File: real, stat: tc.statFn}, nil
			}
			return base.OpenFile(n, f, p)
		}}}
		hold, err := quarantineRollbackBackupForRemoval(fs, bk, nil, "w34")
		require.True(t, hold == nil && strings.Contains(err.Error(), tc.want))
		requireBody(t, base, bk, "old bytes")
	}
	if runtime.GOOS != "windows" {
		osfs, dir := afero.NewOsFs(), t.TempDir()
		bk, other := filepath.Join(dir, "bk.dlbak.0123"), filepath.Join(dir, "foreign.bin")
		mustWriteOS(t, bk, "old bytes")
		mustWriteOS(t, other, "foreign bytes")
		hold, err := quarantineRollbackBackupForRemoval(&hookLstaterFS{hookFS: hookFS{Fs: osfs, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if pathEq(n, bk) {
				return os.Open(other)
			}
			return osfs.OpenFile(n, f, p)
		}}}, bk, nil, "w34")
		require.True(t, hold == nil && strings.Contains(err.Error(), "opened object differs"))
	}

	base, bk := afero.NewMemMapFs(), "/w30s/bk.dlbak.abcd"
	mustWriteAll(t, base, bk, "old")
	swFS, swapped := newCloseSwapFS(base, quarClaimMatch, "foreign occupant", 1)
	hold, err := quarantineRollbackBackupForRemoval(swFS, bk, nil, "w30")
	require.True(t, hold == nil && errors.Is(err, fsutil.ErrPublishCollision) && len(*swapped) == 1)
	requireBody(t, base, bk, "old")

	logs, markErr, calls := captureLogs(t), errors.New("w30 marker store wedged"), 0
	staged, dest := memFix(t, base, "old bytes on disk")
	rec := &mockLedger{fs: base, confirmErr: errors.New("confirm fail"), markErr: markErr}
	prevRecheck := rollbackRestoredDestStillOurs
	rollbackRestoredDestStillOurs = func(fsys afero.Fs, _ string, _ installedDestIdentity) bool {
		if calls++; calls == 2 {
			mustWrite(t, fsys, rec.firstRecord().backupPath, "foreign claimant")
		}
		return calls == 1
	}
	_, _, err = installOver(base, staged, dest, "w30-mm", rec)
	rollbackRestoredDestStillOurs = prevRecheck
	require.True(t, err != nil && strings.Contains(err.Error(), "verified move-back failed") && strings.Contains(logs.String(), markErr.Error()) && len(quarNames(t, base, filepath.Dir(dest))) == 1)

	ub := afero.NewMemMapFs()
	ufs := &hookFS{Fs: ub, remove: func(n string) error {
		if strings.Contains(n, rollbackQuarantineSuffix) {
			if info, serr := ub.Stat(n); serr == nil && info.Size() > 0 {
				mustWrite(t, ub, strings.SplitN(n, rollbackQuarantineSuffix, 2)[0], "foreign claimant")
				return errors.New("unlink wedged")
			}
		}
		return ub.Remove(n)
	}}
	sU, dU := memFix(t, ufs, "old bytes on disk")
	rU := &mockLedger{fs: ufs, confirmErr: errors.New("confirm fail")}
	_, _, err = installOver(ufs, sU, dU, "w30-um", rU)
	require.True(t, errors.Is(err, errRollbackQuarantineRestoreFailed) && rU.getPendings()[0].kind == models.RestorePendingKindRearmRefused)

	bk32 := "/w32/bk.dlbak.abcd"
	h, err := quarantineRollbackBackupForRemoval(base, "/w32/never", nil, "w32")
	require.True(t, err == nil && h.RemoveVerified() == nil)
	h.Restore()
	mustWriteAll(t, base, bk32, "old")
	h, err = quarantineRollbackBackupForRemoval(failOpenFileWhen(base, func(n string, _ int) bool { return n == bk32 }, os.ErrNotExist), bk32, nil, "w32")
	require.True(t, err == nil && h.RemoveVerified() == nil)
	h.Restore()

	fs2, c2 := afero.NewMemMapFs(), 0
	s2, d2 := memFix(t, fs2, "old bytes on disk")
	rollbackRestoredDestStillOurs = func(afero.Fs, string, installedDestIdentity) bool { c2++; return c2 == 1 }
	r2 := &mockLedger{fs: fs2, confirmErr: errors.New("confirm fail")}
	_, _, err = installOver(fs2, s2, d2, "w32-div", r2)
	rollbackRestoredDestStillOurs = prevRecheck
	require.True(t, err != nil && strings.Contains(err.Error(), "diverged after the backup was quarantined") && len(quarNames(t, fs2, filepath.Dir(d2))) == 0)
	requireBody(t, fs2, r2.firstRecord().backupPath, "old bytes on disk")

	for _, reocc := range []bool{false, true} {
		mb, qbk, quar, takenName, claims, taken := afero.NewMemMapFs(), fmt.Sprintf("/w42-%v/poster.jpg.dlbak.abcd", reocc), "", "", 0, false
		mustWriteAll(t, mb, qbk, "old")
		qfs := &hookLstaterFS{hookFS: hookFS{
			Fs: mb,
			openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if quarClaimMatch(n, f) && !strings.Contains(n, ".vac.") {
					if claims++; claims == 1 {
						quar = n
					} else if claims == 2 {
						takenName = n
					}
				}
				return mb.OpenFile(n, f, p)
			},
			rename: func(o, n string) error {
				if o == quar && n == takenName && !taken {
					if !reocc {
						swapFile(t, mb, o, "plant")
					}
					rerr := mb.Rename(o, n)
					if rerr == nil {
						taken = true
						if reocc {
							mustWrite(t, mb, o, "plant")
						}
					}
					return rerr
				}
				return mb.Rename(o, n)
			},
		}}
		qh, qerr := quarantineRollbackBackupForRemoval(qfs, qbk, nil, "w42")
		require.True(t, qh == nil && errors.Is(qerr, fsutil.ErrPublishCollision) && errors.Is(qerr, fsutil.ErrTakeAsideRestoreFailed) == reocc && (!reocc || mustStat(t, mb, takenName).Size() == 0))
		requireBody(t, mb, qbk, "old")
		requireBody(t, mb, quar, "plant")
	}
	base3, seen, bk3 := afero.NewMemMapFs(), 0, "/w42ds/poster.jpg.dlbak.abcd"
	mustWriteAll(t, base3, bk3, "old")
	fs3, sw3 := newCloseSwapFS(base3, func(n string, f int) bool {
		if quarClaimMatch(n, f) {
			seen++
			return seen == 2
		}
		return false
	}, "foreign", 1)
	h, err = quarantineRollbackBackupForRemoval(fs3, bk3, nil, "w42")
	require.True(t, h == nil && errors.Is(err, fsutil.ErrTakeAsideForeign))
	requireBody(t, base3, (*sw3)[0], "foreign")

	base4, bk4, quar4, claims4 := afero.NewMemMapFs(), "/w44ds/poster.jpg.dlbak.abcd", "", 0
	mustWriteAll(t, base4, bk4, "old")
	h, err = quarantineRollbackBackupForRemoval(&hookFS{
		Fs: base4,
		openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if quarClaimMatch(n, f) && !strings.Contains(n, ".vac.") {
				if claims4++; claims4 == 1 {
					quar4 = n
				}
			}
			return base4.OpenFile(n, f, p)
		},
		rename: func(o, n string) error {
			if n == quar4 && !strings.Contains(o, rollbackQuarantineSuffix) {
				if rerr := base4.Rename(o, n); rerr != nil {
					return rerr
				}
				swapFile(t, base4, quar4, "foreign substitution")
				return fmt.Errorf("publish: %w: %w", fsutil.ErrPublishNoReplaceStagedUnverified, fsutil.ErrPublishCompleted)
			}
			return base4.Rename(o, n)
		},
	}, bk4, nil, "w44")
	require.True(t, h == nil && strings.Contains(err.Error(), "refused") && !errors.Is(err, errRollbackQuarantineRestoreFailed) && len(quarNames(t, base4, "/w44ds")) == 0)
	requireBody(t, base4, bk4, "foreign substitution")
}
