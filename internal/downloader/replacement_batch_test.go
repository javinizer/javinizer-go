package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type installedFactsLedger struct {
	*mockLedger
	installed []models.ReplacementBackupFacts
}

func (r *installedFactsLedger) ConfirmReplacementInstalled(_ context.Context, _, _, _ string, facts models.ReplacementBackupFacts) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.confirmed++
	r.installed = append(r.installed, facts)
	return r.confirmErr
}

type readlinkFaultFS struct {
	*hookLstaterFS
	err error
}

func (f *readlinkFaultFS) ReadlinkIfPossible(string) (string, error) { return "", f.err }
func (f *readlinkFaultFS) SymlinkIfPossible(o, n string) error {
	if l, ok := f.Fs.(afero.Linker); ok {
		return l.SymlinkIfPossible(o, n)
	}
	return afero.ErrNoSymlink
}

type linkProxyFS struct{ *hookLstaterFS }

func (f *linkProxyFS) ReadlinkIfPossible(p string) (string, error) {
	return f.Fs.(afero.LinkReader).ReadlinkIfPossible(p)
}

func newBatch(t *testing.T, fs afero.Fs, op string, rec ReplacementRecorder) *ReplacementBatch {
	t.Helper()
	b, err := NewReplacementBatch(fs, op, rec)
	require.NoError(t, err)
	return b
}
func batchOSFix(t *testing.T, op string, rec ReplacementRecorder) (afero.Fs, string, string, string, *ReplacementBatch) {
	t.Helper()
	fs, dir := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(dir, "input"), filepath.Join(dir, "output")
	mustWrite(t, fs, src, "owned artifact")
	return fs, dir, src, dst, newBatch(t, fs, op, rec)
}
func installObs(t *testing.T, fs afero.Fs, b *ReplacementBatch, src, dst string, overwrite bool) *fsutil.BoundInstallIdentity {
	t.Helper()
	_, err := b.BeforePublish(context.Background(), dst, overwrite)
	require.NoError(t, err)
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, b.ObservePublishResultBound(dst, id))
	return id
}
func freeBatchLocks(t *testing.T, b *ReplacementBatch) {
	t.Helper()
	t.Cleanup(func() {
		for _, leg := range b.legs {
			leg.release()
		}
	})
}
func requireUnlocked(t *testing.T, dest string) {
	t.Helper()
	done := make(chan struct{})
	go func() { fsutil.SharedDestLocks().Acquire(dest)(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatalf("destination lock retained for %s", dest)
	}
}
func armedBatchDest(t *testing.T, op, seed, newBody string, rec ReplacementRecorder) (afero.Fs, *ReplacementBatch) {
	t.Helper()
	fs := afero.NewMemMapFs()
	mustWrite(t, fs, "/dest", seed)
	b := newBatch(t, fs, op, rec)
	_, err := b.BeforePublish(t.Context(), "/dest", true)
	require.NoError(t, err)
	if newBody != "" {
		mustWrite(t, fs, "/dest", newBody)
	}
	return fs, b
}
func openBusyBatchFix(t *testing.T, op string, fails int) (afero.Fs, *ReplacementBatch, string, string, *int) {
	t.Helper()
	base, root := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	mustWrite(t, base, src, "owned artifact")
	marker := fsutil.ReplacementBusyPath(dst)
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base, open: func(p string) (afero.File, error) {
		if filepath.Clean(p) == marker && fails > 0 {
			fails--
			return nil, os.ErrPermission
		}
		return base.Open(p)
	}}}
	b := newBatch(t, fs, op, nil)
	installObs(t, base, b, src, dst, false)
	require.NoError(t, b.ConfirmPublish(t.Context(), dst))
	return base, b, dst, marker, &fails
}
func markerFailFS(base afero.Fs, dest string, err error) *hookLstaterFS {
	return &hookLstaterFS{hookFS: *failOpenFileWhen(base, func(n string, _ int) bool { return pathEq(n, fsutil.ReplacementBusyPath(dest)) }, err)}
}
func softLinkBatch(t *testing.T) (afero.Fs, string, string, string, *ReplacementBatch) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("requires a symlink-capable test host without elevation")
	}
	dir, fs := t.TempDir(), afero.NewOsFs()
	src, dst := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4")
	mustWriteOS(t, src, "v")
	b := newBatch(t, fs, "op", nil)
	_, err := b.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(src, dst))
	b.ObservePublishResult(dst)
	require.NoError(t, b.ConfirmPublish(context.Background(), dst))
	return fs, dir, src, dst, b
}

func TestReplacementBatchValidationAndCreatedRollback(t *testing.T) {
	_, err := NewReplacementBatch(nil, "op", &mockLedger{})
	require.Error(t, err)
	fs := afero.NewMemMapFs()
	b := newBatch(t, fs, "op", &mockLedger{})
	mustWrite(t, fs, "/regular", "x")
	require.True(t, b.Preflight([]string{"/missing"}) == nil && b.Preflight([]string{"/same", "/same"}) != nil && fs.MkdirAll("/dir", 0o755) == nil && b.Preflight([]string{"/dir"}) != nil && b.Preflight([]string{"/regular"}) == nil)
	replaced, err := b.BeforePublish(context.Background(), "/created", false)
	require.True(t, err == nil && !replaced && !b.IsReplacement("/created") && b.ConfirmPublish(context.Background(), "/unknown") != nil && b.ConfirmPublish(context.Background(), "/created") != nil)
	mustWrite(t, fs, "/created", "new")
	require.True(t, b.ConfirmPublish(context.Background(), "/created") == nil && b.Rollback(context.Background()) == nil)
	requireMissing(t, fs, "/created")
}

func TestReplacementBatchReplacementLifecycleAndFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		rec       ReplacementRecorder
		op        string
		overwrite bool
	}{{"overwrite-disabled", &mockLedger{}, "op", false}, {"missing-recorder", nil, "op", true}, {"missing-operation", &mockLedger{}, "", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			mustWrite(t, fs, "/dest", "old")
			_, err := newBatch(t, fs, tc.op, tc.rec).BeforePublish(ctx, "/dest", tc.overwrite)
			require.Error(t, err)
			requireBody(t, fs, "/dest", "old")
		})
	}
	rec := &mockLedger{}
	fs, b := armedBatchDest(t, "op", "old", "new", rec)
	require.True(t, b.IsReplacement(filepath.Clean("/dest")) && b.ConfirmPublish(ctx, "/dest") == nil && b.Rollback(ctx) == nil)
	_, c, rel, _, _ := rec.counts()
	require.True(t, c == 1 && rel == 1)
	requireBody(t, fs, "/dest", "old")

	fs2 := afero.NewMemMapFs()
	mustWrite(t, fs2, "/dest", "old")
	_, err := newBatch(t, fs2, "op", &mockLedger{recordErr: errors.New("db down")}).BeforePublish(ctx, "/dest", true)
	require.ErrorContains(t, err, "journal staged replacement")
	requireBody(t, fs2, "/dest", "old")
}

func TestReplacementBatchConfirmAndReleaseErrorsRemainActionable(t *testing.T) {
	rec := &mockLedger{confirmErr: errors.New("confirm failed")}
	fs, b := armedBatchDest(t, "op", "old", "", rec)
	require.True(t, fs.Mkdir("/dest", 0o755) == nil && b.ConfirmPublish(t.Context(), "/dest") != nil)
	swapFile(t, fs, "/dest", "new")
	require.ErrorContains(t, b.ConfirmPublish(t.Context(), "/dest"), "confirm staged replacement")
	rec.confirmErr, rec.releaseErr = nil, errors.New("release failed")
	require.ErrorContains(t, b.Rollback(t.Context()), "release rolled-back replacement")
	r, _, _, _, _ := rec.counts()
	require.GreaterOrEqual(t, r, 1)
}

func TestReplacementBatchDirectRecoveryStates(t *testing.T) {
	ctx := context.Background()
	t.Run("rollback unjournaled and stale installed identity", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/created", "first")
		oldInfo := mustStat(t, fs, "/created")
		swapFile(t, fs, "/created", "foreign")
		require.ErrorContains(t, (&ReplacementBatch{fs: fs, legs: []*replacementBatchLeg{{destination: "/created", installed: true, installedID: fsutil.NewWeakBoundInstallIdentity(oldInfo)}}}).Rollback(ctx), "reverse staged publication")
	})
	t.Run("missing replacement backup", func(t *testing.T) {
		require.ErrorContains(t, (&ReplacementBatch{fs: afero.NewMemMapFs(), opID: "op", recorder: &mockLedger{}, legs: []*replacementBatchLeg{{destination: "/dest", backup: "/missing-backup", replaced: true}}}).Rollback(ctx), "restore staged replacement")
	})
}

func TestReplacementBatchRollbackOriginMovesInstalledOutputWithoutClobber(t *testing.T) {
	ctx := context.Background()
	t.Run("restores source and prior destination", func(t *testing.T) {
		fs, b := armedBatchDest(t, "op", "old", "", &mockLedger{})
		mustWrite(t, fs, "/source", "new")
		require.True(t, fs.Rename("/source", "/dest") == nil && b.ConfirmPublish(ctx, "/dest") == nil && b.SetRollbackOrigin("/dest", "/source") == nil && b.Rollback(ctx) == nil)
		requireBody(t, fs, "/source", "new")
		requireBody(t, fs, "/dest", "old")
	})
	t.Run("foreign source claimant preserves every recovery object", func(t *testing.T) {
		fs, b := armedBatchDest(t, "op", "old", "new", &mockLedger{})
		require.True(t, b.ConfirmPublish(ctx, "/dest") == nil && b.SetRollbackOrigin("/dest", "/source") == nil)
		mustWrite(t, fs, "/source", "foreign")
		require.Error(t, b.Rollback(ctx))
		requireBody(t, fs, "/source", "foreign")
		requireBody(t, fs, "/dest", "new")
		requireBody(t, fs, b.find("/dest").backup, "old")
	})
	t.Run("tracks existing output without armed leg", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		b := newBatch(t, fs, "op", nil)
		mustWrite(t, fs, "/dest", "new")
		require.True(t, b.SetRollbackOrigin("/dest", "/source") == nil && b.Rollback(ctx) == nil)
		requireBody(t, fs, "/source", "new")
		requireMissing(t, fs, "/dest")
	})
}

func TestReplacementBatchReleaseUninstalled(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), filepath.Join("/lib", "movie", "sidecar.srt")
	b := newBatch(t, fs, "op-release", nil)
	require.True(t, fs.MkdirAll(filepath.Dir(dest), 0o755) == nil && b.Preflight([]string{dest}) == nil)
	_, err := b.BeforePublish(context.Background(), dest, false)
	require.True(t, err == nil && b.ReleaseUninstalled(dest) == nil)
	_, err = b.BeforePublish(context.Background(), dest, false)
	require.NoError(t, err)
	mustWrite(t, fs, dest, "installed")
	b.ObservePublishResult(dest)
	require.True(t, b.ReleaseUninstalled(dest) != nil && b.Rollback(context.Background()) == nil)
}

func TestReplacementBatchReleaseUninstalledTargets(t *testing.T) {
	fs, first, second := afero.NewMemMapFs(), filepath.Join("/lib", "movie", "first.srt"), filepath.Join("/lib", "movie", "second.srt")
	b := newBatch(t, fs, "op-release-targets", nil)
	require.True(t, fs.MkdirAll("/lib/movie", 0o755) == nil && b.Preflight([]string{first, second}) == nil)
	_, err := b.BeforePublish(context.Background(), first, false)
	require.NoError(t, err)
	_, err = b.BeforePublish(context.Background(), second, false)
	require.True(t, err == nil && b.ReleaseUninstalled(first) == nil && b.ReleaseUninstalled("/lib/movie/never-armed.srt") == nil && b.Rollback(context.Background()) == nil)
}

func TestReplacementBatchAbsentParentPublishRollback(t *testing.T) {
	fs, parent, rec := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "not-created-yet"), &mockLedger{}
	dest, foreign := filepath.Join(parent, "poster.jpg"), filepath.Join(parent, "foreign.tmp")
	b := newBatch(t, fs, "absent-parent", rec)
	require.NoError(t, b.Preflight([]string{dest}))
	replaced, err := b.BeforePublish(t.Context(), dest, false)
	require.True(t, err == nil && !replaced && !b.IsReplacement(dest))
	requireMissing(t, fs, parent)
	t.Cleanup(func() { _ = b.ReleaseUninstalled(dest) })
	mustWriteAll(t, fs, foreign, "unowned neighboring staging")
	mustWrite(t, fs, dest, "newly published bytes")
	require.NoError(t, b.ConfirmPublish(t.Context(), dest))
	requireUnlocked(t, dest)
	require.NoError(t, b.Rollback(t.Context()))
	requireMissing(t, fs, dest)
	requireBody(t, fs, foreign, "unowned neighboring staging")
	r, c, rel, _, _ := rec.counts()
	require.True(t, len(dirNames(t, fs, parent)) == 1 && r+c+rel == 0)
	requireUnlocked(t, dest)
}

func TestReplacementBatchAbsentParentUnpublishedRelease(t *testing.T) {
	fs, parent, rec := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "never-created"), &mockLedger{}
	dest := filepath.Join(parent, "poster.jpg")
	b := newBatch(t, fs, "unpublished-absent-parent", rec)
	replaced, err := b.BeforePublish(t.Context(), dest, false)
	require.True(t, err == nil && !replaced)
	t.Cleanup(func() { _ = b.ReleaseUninstalled(dest) })
	require.NoError(t, b.ReleaseUninstalled(dest))
	requireUnlocked(t, dest)
	require.True(t, strings.Contains(b.ConfirmPublish(t.Context(), dest).Error(), "was not armed") && b.Rollback(t.Context()) == nil)
	requireMissing(t, fs, parent)
	r, c, rel, _, _ := rec.counts()
	require.Zero(t, r+c+rel)
}

func TestReplacementBatchRollbackPreservesForeignBusyMarker(t *testing.T) {
	base, b, dst, marker, _ := openBusyBatchFix(t, "foreign-busy", 1)
	defer func() { _ = b.Rollback(t.Context()) }()
	require.NoError(t, base.Rename(marker, marker+".held"))
	rel, tok, err := fsutil.AcquireReplacementBusyEx(base, dst)
	require.NoError(t, err)
	defer rel()
	require.ErrorIs(t, b.Rollback(t.Context()), fsutil.ErrReplacementBusy)
	requireBody(t, base, marker, tok)
	requireBody(t, base, dst, "owned artifact")
}

func TestReplacementBatchRollbackPreservesOutputWhileBusyMarkerUnreadable(t *testing.T) {
	base, b, dst, marker, fails := openBusyBatchFix(t, "unreadable-busy", 3)
	defer func() { *fails = 0; _ = b.Rollback(t.Context()) }()
	require.ErrorIs(t, b.Rollback(t.Context()), os.ErrPermission)
	requireBody(t, base, dst, "owned artifact")
	mustStat(t, base, marker)
	*fails = 0
	require.NoError(t, b.Rollback(t.Context()))
}

func TestReplacementBatchRollbackRetriesOwnedBusyRelease(t *testing.T) {
	base, b, dst, marker, _ := openBusyBatchFix(t, "busy-retry", 1)
	defer func() { _ = b.Rollback(t.Context()) }()
	mustStat(t, base, marker)
	require.NoError(t, b.Rollback(t.Context()))
	requireMissing(t, base, dst)
	requireMissing(t, base, marker)
}

func TestReplacementBatchCheckedDestinationRejectionReleasesCoordination(t *testing.T) {
	fs, target, stale, calls, rec := afero.NewOsFs(), filepath.Join(t.TempDir(), "video.mp4"), errors.New("reviewed destination changed"), 0, &mockLedger{}
	mustWriteOS(t, target, "reviewed original")
	b := newBatch(t, fs, "contract-destination-rejection", rec)
	replaced, err := b.BeforePublishChecked(t.Context(), target, true, func(p string) error {
		calls++
		tok, terr := fsutil.ReadReplacementBusyToken(fs, target)
		require.True(t, terr == nil && tok != "")
		requireBodyOS(t, p, "reviewed original")
		return stale
	})
	r, c, _, _, _ := rec.counts()
	require.True(t, errors.Is(err, stale) && !replaced && !b.IsReplacement(target) && calls == 1 && r+c == 0 && strings.Contains(b.ConfirmPublish(t.Context(), target).Error(), "was not armed"))
	requireBodyOS(t, target, "reviewed original")
	requireUnlocked(t, target)

	replaced, err = b.BeforePublishChecked(t.Context(), target, true, func(p string) error { requireBodyOS(t, p, "reviewed original"); return nil })
	require.True(t, err == nil && replaced)
	mustWriteOS(t, target, "retry publication")
	require.True(t, b.ConfirmPublish(t.Context(), target) == nil && b.Rollback(t.Context()) == nil)
	r, c, rel, _, _ := rec.counts()
	require.True(t, r == 1 && c == 1 && rel == 1)
	requireBodyOS(t, target, "reviewed original")
}

func TestIssue277CheckedReplacementReprovesTakenObject(t *testing.T) {
	fs, target, stale, calls, rec := afero.NewOsFs(), filepath.Join(t.TempDir(), "video.mp4"), errors.New("stale reviewed target"), 0, &mockLedger{}
	mustWriteOS(t, target, "reviewed")
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, target, mustLstat(t, target))
	require.True(t, strong)
	b := newBatch(t, fs, "issue277", rec)
	_, err := b.BeforePublishChecked(t.Context(), target, true, func(p string) error {
		calls++
		cur, lerr := os.Lstat(p)
		if lerr != nil {
			return stale
		}
		if d, i, ok := fsutil.BoundObjectIdentity(fs, p, cur); !ok || d != dev || i != ino {
			return stale
		}
		if calls == 1 {
			require.NoError(t, os.Rename(target, target+".reviewed"))
			mustWriteOS(t, target, "late writer")
		}
		return nil
	})
	r, _, _, _, _ := rec.counts()
	require.True(t, errors.Is(err, stale) && calls == 2 && r == 1 && b.Rollback(t.Context()) == nil)
	requireBodyOS(t, target, "late writer")
	requireBodyOS(t, target+".reviewed", "reviewed")
}

func TestIssue277CheckedReplacementMissingParentStillVerifies(t *testing.T) {
	stale, calls := errors.New("reviewed destination vanished"), 0
	_, err := newBatch(t, afero.NewOsFs(), "issue277", &mockLedger{}).BeforePublishChecked(t.Context(), filepath.Join(t.TempDir(), "missing", "video.mp4"), true, func(string) error { calls++; return stale })
	require.True(t, errors.Is(err, stale) && calls == 1)
}

func TestReplacementBatchConfirmFacts(t *testing.T) {
	for _, kind := range []string{"regular", "symlink", "open-error", "open-successor"} {
		t.Run(kind, func(t *testing.T) {
			base, dir := afero.NewOsFs(), t.TempDir()
			src, dst, own := filepath.Join(dir, "input"), filepath.Join(dir, "output"), []byte("own result")
			mustWrite(t, base, src, string(own))
			mustWrite(t, base, dst, "old backup")
			if kind == "symlink" {
				mustSymlink(t, src, filepath.Join(dir, "probe"))
				require.NoError(t, os.Remove(filepath.Join(dir, "probe")))
			}
			var beforeOpen func(string)
			var openErr error
			wrapped := &linkProxyFS{hookLstaterFS: &hookLstaterFS{hookFS: hookFS{Fs: base, open: func(p string) (afero.File, error) {
				if beforeOpen != nil {
					beforeOpen(p)
				}
				if openErr != nil {
					return nil, openErr
				}
				return base.Open(p)
			}}}}
			rec := &installedFactsLedger{mockLedger: &mockLedger{}}
			b := newBatch(t, wrapped, "bound-facts-"+kind, rec)
			defer func() { _ = b.Rollback(context.Background()) }()
			_, err := b.BeforePublish(context.Background(), dst, true)
			require.NoError(t, err)
			var installed *fsutil.BoundInstallIdentity
			if kind == "symlink" {
				require.NoError(t, os.Symlink(src, dst))
				installed, own = fsutil.NewBoundInstallLinkIdentity(mustLstat(t, dst), src), []byte(src)
			} else {
				installed, err = fsutil.CopyFileNoReplaceVerifiedInstall(base, src, dst, func(string, os.FileInfo) error { return nil })
				require.NoError(t, err)
			}
			require.NoError(t, b.ObservePublishResultBound(dst, installed))
			if kind == "open-error" {
				openErr = errors.New("injected installed open fault")
			}
			if kind == "open-successor" {
				beforeOpen = func(p string) {
					if pathEq(p, dst) {
						beforeOpen = nil
						require.NoError(t, base.Rename(dst, dst+".owned"))
						mustWrite(t, base, dst, "foreign output")
					}
				}
			}
			err = b.ConfirmPublish(context.Background(), dst)
			if kind == "regular" || kind == "symlink" {
				require.True(t, err == nil && len(rec.installed) == 1 && rec.installed[0].SHA256 == sha256Hex(own) && rec.installed[0].Size == int64(len(own)))
			} else {
				require.True(t, err != nil && len(rec.installed) == 0)
			}
			if kind == "open-successor" {
				requireBody(t, base, dst, "foreign output")
			}
		})
	}
}

func TestReplacementBatchConfirmFactsRejectForeignSuccessor(t *testing.T) {
	rec := &installedFactsLedger{mockLedger: &mockLedger{}}
	fs, _, src, dst, b := batchOSFix(t, "bound-facts", rec)
	mustWrite(t, fs, dst, "old backup")
	defer func() { _ = b.Rollback(context.Background()) }()
	installObs(t, fs, b, src, dst, true)
	require.NoError(t, fs.Rename(dst, dst+".owned"))
	mustWrite(t, fs, dst, "foreign data")
	require.True(t, b.ConfirmPublish(context.Background(), dst) != nil && len(rec.installed) == 0 && b.Rollback(context.Background()) != nil)
	requireBody(t, fs, dst, "foreign data")
}

func TestReplacementBatchDirectBoundOriginTracking(t *testing.T) {
	fs, dir, src, dst, b := batchOSFix(t, "direct-bound-origin", nil)
	origin := filepath.Join(dir, "origin")
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	defer func() { _ = b.Rollback(context.Background()) }()
	require.True(t, b.SetRollbackOriginBound(dst, origin, id) == nil && b.Rollback(context.Background()) == nil)
	requireMissing(t, fs, dst)
	requireBody(t, fs, origin, "owned artifact")
}

func TestReplacementBatchRejectsInspectionAndReservationFaultsWithoutLosingDestination(t *testing.T) {
	sentinel := errors.New("filesystem fault")
	dirty := string(os.PathSeparator) + "unused" + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "dest"
	t.Run("preflight inspection", func(t *testing.T) {
		require.ErrorIs(t, newBatch(t, newLstatFailFS(afero.NewMemMapFs(), sentinel), "op", &mockLedger{}).Preflight([]string{"/dest"}), sentinel)
	})
	for _, tc := range []struct {
		name, dest, wantText string
		wantErr              error
		checkDir             bool
	}{
		{"busy marker", dirty, "", sentinel, false},
		{"reclassification inspection", dirty, "", sentinel, false},
		{"destination changes to directory", "/dest", "not a regular file", nil, true},
		{"backup reservation create", "/dest", "", sentinel, false},
		{"backup reservation identity", "/dest", "claim staged replacement backup", nil, false},
		{"reserved handoff", "/dest", "", sentinel, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, obs, c := afero.NewMemMapFs(), make(chan struct{}, 1), 0
			mustWrite(t, base, filepath.Clean(tc.dest), "old")
			fs := &hookLstaterFS{
				hookFS: hookFS{
					Fs: base,
					openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
						if tc.name == "busy marker" && pathEq(n, fsutil.ReplacementBusyPath(dirty)) {
							obs <- struct{}{}
							return nil, sentinel
						}
						if tc.name == "backup reservation create" && strings.Contains(n, ".dlbak.") {
							return nil, sentinel
						}
						return base.OpenFile(n, f, p)
					},
					rename: func(o, n string) error {
						if tc.name == "reserved handoff" {
							return sentinel
						}
						return base.Rename(o, n)
					},
				},
				lstat: func(n string) (os.FileInfo, bool, error) {
					if tc.name == "reclassification inspection" && pathEq(n, dirty) {
						if c++; c == 2 {
							obs <- struct{}{}
							return nil, false, sentinel
						}
					}
					if tc.name == "destination changes to directory" && pathEq(n, "/dest") {
						if c++; c == 2 {
							require.NoError(t, base.Remove(n))
							require.NoError(t, base.Mkdir(n, 0o755))
						}
					}
					info, used, err := baseLstat(base, n)
					if tc.name == "backup reservation identity" && strings.Contains(n, ".dlbak.") && err == nil {
						return nil, used, sentinel
					}
					return info, used, err
				},
			}
			b := newBatch(t, fs, "op", &mockLedger{})
			freeBatchLocks(t, b)
			_, err := b.BeforePublish(t.Context(), tc.dest, true)
			if tc.dest == dirty {
				select {
				case <-obs:
				case <-time.After(2 * time.Second):
					t.Fatal("fault hook did not fire")
				}
			}
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.ErrorContains(t, err, tc.wantText)
			}
			if tc.checkDir {
				require.True(t, mustStat(t, base, tc.dest).IsDir())
			} else {
				requireBody(t, base, filepath.Clean(tc.dest), "old")
			}
		})
	}
}

func TestReplacementBatchRetainsRecoveryObjectsWhenJournalOrRestoreFails(t *testing.T) {
	base, failRestore, rec := afero.NewMemMapFs(), false, &mockLedger{recordErr: errors.New("journal unavailable")}
	mustWrite(t, base, "/dest", "old")
	b := newBatch(t, &hookLstaterFS{hookFS: *failRenameWhen(base, func(o, n string) bool {
		return failRestore && strings.Contains(o, ".dlbak.") && pathEq(n, "/dest")
	}, errors.New("restore refused"))}, "op", rec)
	failRestore = true
	_, err := b.BeforePublish(t.Context(), "/dest", true)
	require.True(t, errors.Is(err, rec.recordErr) && strings.Contains(err.Error(), "backup retained"))
	requireMissing(t, base, "/dest")
}

func TestReplacementBatchObservesPartialPublishOnlyOnce(t *testing.T) {
	fs := afero.NewMemMapFs()
	b := newBatch(t, fs, "op", &mockLedger{})
	b.ObservePublishResult("/unknown")
	_, err := b.BeforePublish(t.Context(), "/created", false)
	require.NoError(t, err)
	b.ObservePublishResult("/created")
	mustWrite(t, fs, "/created", "partial")
	b.ObservePublishResult("/created")
	b.ObservePublishResult("/created")
	require.NoError(t, b.Rollback(t.Context()))
	requireMissing(t, fs, "/created")
}

func TestReplacementBatchInstalledFactsFailureLeavesJournalActionable(t *testing.T) {
	base, failInspect, calls, sentinel := afero.NewMemMapFs(), false, 0, errors.New("installed output unreadable")
	mustWrite(t, base, "/dest", "old")
	rec := &installedFactsLedger{mockLedger: &mockLedger{}}
	b := newBatch(t, newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
		if failInspect && pathEq(n, "/dest") {
			if calls++; calls == 2 {
				return nil, false, sentinel
			}
		}
		return baseLstat(base, n)
	}), "op", rec)
	_, err := b.BeforePublish(t.Context(), "/dest", true)
	require.NoError(t, err)
	mustWrite(t, base, "/dest", "new")
	failInspect = true
	require.ErrorIs(t, b.ConfirmPublish(t.Context(), "/dest"), sentinel)
	_, c, _, _, _ := rec.counts()
	failInspect = false
	require.True(t, c == 0 && b.Rollback(t.Context()) == nil)
	requireBody(t, base, "/dest", "old")
}

func TestReplacementBatchDirectOriginTrackingFailsClosed(t *testing.T) {
	t.Run("marker unavailable", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWrite(t, base, "/dest", "new")
		require.ErrorContains(t, newBatch(t, markerFailFS(base, "/dest", errors.New("marker unavailable")), "op", &mockLedger{}).SetRollbackOrigin("/dest", "/source"), "marker unavailable")
		requireBody(t, base, "/dest", "new")
	})
	t.Run("nonregular installed output", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.Mkdir("/dest", 0o755))
		require.ErrorContains(t, newBatch(t, fs, "op", &mockLedger{}).SetRollbackOrigin("/dest", "/source"), "no regular installed output")
	})
	t.Run("armed but not installed", func(t *testing.T) {
		b := newBatch(t, afero.NewMemMapFs(), "op", &mockLedger{})
		freeBatchLocks(t, b)
		_, err := b.BeforePublish(t.Context(), "/dest", false)
		require.True(t, err == nil && strings.Contains(b.SetRollbackOrigin("/dest", "/source").Error(), "no installed output") && b.Rollback(t.Context()) == nil)
	})
}

func TestReplacementBatchRollbackReportsMarkerAndRestoreFailures(t *testing.T) {
	t.Run("marker reacquire", func(t *testing.T) {
		require.ErrorContains(t, (&ReplacementBatch{fs: markerFailFS(afero.NewMemMapFs(), "/dest", errors.New("marker reacquire")), legs: []*replacementBatchLeg{{destination: "/dest"}}}).Rollback(t.Context()), "marker reacquire")
	})
	t.Run("backup restore", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWrite(t, base, "/backup", "old")
		mustWrite(t, base, "/dest", "foreign")
		require.ErrorContains(t, (&ReplacementBatch{fs: base, opID: "op", recorder: &mockLedger{}, legs: []*replacementBatchLeg{{destination: "/dest", backup: "/backup", replaced: true}}}).Rollback(t.Context()), "restore staged replacement")
		requireBody(t, base, "/dest", "foreign")
		requireBody(t, base, "/backup", "old")
	})
}

func TestReplacementBatchMarksRestorePendingWhenJournalReleaseCannotRearm(t *testing.T) {
	var fs afero.Fs
	rec := &mockLedger{releaseHook: func(bk string) error {
		if err := afero.WriteFile(fs, bk, []byte("foreign"), 0o644); err != nil {
			return err
		}
		return errors.New("journal release unavailable")
	}}
	var b *ReplacementBatch
	fs, b = armedBatchDest(t, "op", "old", "new", rec)
	require.True(t, b.ConfirmPublish(t.Context(), "/dest") == nil && strings.Contains(b.Rollback(t.Context()).Error(), "journal release unavailable"))
	requireBody(t, fs, "/dest", "old")
	requireBody(t, fs, b.find("/dest").backup, "foreign")
}

func TestInstalledFactsPropagateInspectionFailure(t *testing.T) {
	sentinel := errors.New("identity inspection failed")
	_, err := captureInstalledReplacementFacts(newLstatFailFS(afero.NewMemMapFs(), sentinel), "/dest")
	require.ErrorIs(t, err, sentinel)
}

func TestInstalledSymlinkFactsRequireReadableLink(t *testing.T) {
	if _, ok := interface{}(afero.NewOsFs()).(afero.Linker); !ok {
		t.Skip("symlinks unsupported")
	}
	dir := t.TempDir()
	target, link, base, readErr := filepath.Join(dir, "target"), filepath.Join(dir, "link"), afero.NewOsFs(), errors.New("readlink failed")
	mustWriteOS(t, target, "target")
	require.NoError(t, os.Symlink(target, link))
	_, err := captureInstalledReplacementFacts(&hookLstaterFS{hookFS: hookFS{Fs: base}}, link)
	require.ErrorContains(t, err, "cannot read installed symlink")
	_, err = captureInstalledReplacementFacts(&readlinkFaultFS{hookLstaterFS: &hookLstaterFS{hookFS: hookFS{Fs: base}}, err: readErr}, link)
	require.ErrorIs(t, err, readErr)
}

func TestReplacementBatchNilRecoveryIdentityRemainsUnproven(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(dir, "source.srt"), filepath.Join(dir, "published.srt")
	mustWrite(t, fs, src, "admitted subtitle")
	require.NoError(t, fs.Rename(src, dst))
	b := newBatch(t, fs, "missing-install-proof", nil)
	require.True(t, strings.Contains(b.SetRollbackOriginBound(dst, src, nil).Error(), "requires a bound installed identity") && b.Rollback(t.Context()) == nil)
	var snap *models.PublicationRecovery
	require.NotPanics(t, func() { snap = b.RecoverySnapshot() })
	m := snap.Moves[0]
	require.True(t, snap.Unresolved && len(snap.Deletes) == 0 && len(snap.Moves) == 1 && m.OriginalPath == src && m.NewPath == dst && m.Proof != nil && m.Proof.RecoveryUnproven && m.Proof.RecoveryPublication && !m.Proof.IdentityPinned && !m.Proof.IdentityStrong && m.Proof.IdentityMode == nil)
	require.Contains(t, snap.Managed, dst)
	requireMissing(t, fs, src)
	requireBody(t, fs, dst, "admitted subtitle")
}

func TestReplacementBatchBoundObserveAdoptsPublishIdentity(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	installObs(t, fs, b, src, dst, false)
	require.True(t, b.ConfirmPublish(context.Background(), dst) == nil && b.Rollback(context.Background()) == nil)
	requireMissing(t, fs, dst)
}

func TestReplacementBatchBoundObserveSuccessorNeverInstalledNorDeleted(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	_, err := b.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	swapFile(t, fs, dst, "foreign successor")
	oerr := b.ObservePublishResultBound(dst, id)
	require.True(t, errors.Is(oerr, fsutil.ErrPublishSuccessorUnproven) && errors.Is(oerr, fsutil.ErrPublishCompleted) && b.Rollback(context.Background()) == nil)
	requireBody(t, fs, dst, "foreign successor")
}

func TestReplacementBatchConfirmKeepsBoundIdentityAcrossObservationGap(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	installObs(t, fs, b, src, dst, false)
	swapFile(t, fs, dst, "gap window successor")
	require.True(t, b.ConfirmPublish(context.Background(), dst) == nil && errors.Is(b.Rollback(context.Background()), fsutil.ErrTakeAsideForeign))
	requireBody(t, fs, dst, "gap window successor")
}

func TestReplacementBatchBoundObserveVacantRefusedStaysUninstalled(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	_, err := b.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, fs.Remove(dst))
	oerr := b.ObservePublishResultBound(dst, id)
	require.True(t, errors.Is(oerr, fsutil.ErrPublishCompleted) && !errors.Is(oerr, fsutil.ErrPublishSuccessorUnproven) && b.ConfirmPublish(context.Background(), dst) != nil)
}

func TestReplacementBatchRollbackMoveBackRefusesForeignSuccessor(t *testing.T) {
	fs, dir, src, dst, b := batchOSFix(t, "op", nil)
	origin := filepath.Join(dir, "origin.mp4")
	installObs(t, fs, b, src, dst, false)
	require.NoError(t, b.SetRollbackOrigin(dst, origin))
	swapFile(t, fs, dst, "foreign successor")
	rerr := b.Rollback(context.Background())
	assert.True(t, rerr != nil && (errors.Is(rerr, fsutil.ErrTakeAsideForeign) || errors.Is(rerr, fsutil.ErrPublishSuccessorUnproven) || errors.Is(rerr, fsutil.ErrPublishCompleted)))
	requireBody(t, fs, dst, "foreign successor")
	requireMissing(t, fs, origin)
}

func TestReplacementBatchRollbackMoveBackBindsProofToMove(t *testing.T) {
	base, dir, done := afero.NewOsFs(), t.TempDir(), false
	src, dst, origin := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4"), filepath.Join(dir, "origin.mp4")
	mustWrite(t, base, src, "ours")
	b := newBatch(t, newRenameFS(base, func(o, n string) error {
		if !done && pathEq(o, dst) {
			done = true
			if err := base.Remove(o); err != nil {
				return err
			}
			if err := afero.WriteFile(base, o, []byte("foreign in move window"), 0o644); err != nil {
				return err
			}
		}
		return base.Rename(o, n)
	}), "op", nil)
	id := installObs(t, base, b, src, dst, false)
	require.True(t, b.SetRollbackOriginBound(dst, origin, id) == nil && errors.Is(b.Rollback(context.Background()), fsutil.ErrTakeAsideForeign))
	requireBody(t, base, dst, "foreign in move window")
	requireMissing(t, base, origin)
}

func TestObservePublishResultBound_NoLeg(t *testing.T) {
	require.NoError(t, newBatch(t, afero.NewMemMapFs(), "op-1", nil).ObservePublishResultBound("/never-armed.mp4", nil))
}

func TestReplacementBatchRecoveryOwnership(t *testing.T) {
	for _, kind := range []string{"owned delete", "owned move", "foreign same bytes", "uninstalled", "replaced", "absent", "weak virtual", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			fs, root := afero.NewOsFs(), t.TempDir()
			path := filepath.Join(root, "output")
			mustWrite(t, fs, path, "bytes")
			info := mustStat(t, fs, path)
			leg := &replacementBatchLeg{destination: path, installed: true, installedID: fsutil.NewObservedBoundInstallIdentity(fs, path, info)}
			var base afero.Fs = fs
			switch kind {
			case "owned move":
				leg.rollbackOrigin = filepath.Join(root, "original")
			case "foreign same bytes":
				require.NoError(t, fs.Rename(path, path+".saved"))
				mustWrite(t, fs, path, "bytes")
				require.NoError(t, fs.Chtimes(path, info.ModTime(), info.ModTime()))
			case "uninstalled":
				leg.installed = false
			case "replaced":
				leg.installed, leg.replaced = false, true
			case "absent":
				require.NoError(t, fs.Remove(path))
			case "weak virtual":
				base = afero.NewMemMapFs()
				mustWrite(t, base, path, "bytes")
				info = mustStat(t, base, path)
				leg.installedID = fsutil.NewWeakBoundInstallIdentity(info)
			case "symlink":
				require.NoError(t, fs.Remove(path))
				mustSymlink(t, "source", path)
				info = mustLstat(t, path)
				leg.installedID = fsutil.NewBoundInstallLinkIdentity(info, "source")
			}
			rec := (&ReplacementBatch{fs: base, legs: []*replacementBatchLeg{leg}, released: []string{filepath.Join(root, "released")}}).RecoverySnapshot()
			require.Len(t, rec.Managed, 2)
			if kind == "foreign same bytes" || kind == "uninstalled" {
				require.True(t, !rec.Unresolved && len(rec.Deletes) == 0 && len(rec.Moves) == 0)
				return
			}
			require.True(t, rec.Unresolved)
			switch kind {
			case "owned move":
				require.True(t, len(rec.Moves) == 1 && rec.Moves[0].Proof.IdentityStrong && rec.Moves[0].Proof.IdentityMode != nil && *rec.Moves[0].Proof.IdentityMode == uint32(info.Mode().Perm()))
			case "replaced":
				require.Empty(t, rec.Deletes)
			default:
				require.True(t, len(rec.Deletes) == 1 && ((kind != "symlink" && kind != "weak virtual") || rec.Deletes[0].RecoveryUnproven))
			}
		})
	}
}

func TestReplacementBatchRecoveryReleasedUninstalled(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	b := newBatch(t, fs, "", nil)
	_, err := b.BeforePublish(context.Background(), "/out/pending", false)
	require.True(t, err == nil && b.ReleaseUninstalled("/out/pending") == nil)
	snap := b.RecoverySnapshot()
	require.True(t, len(snap.Managed) == 1 && snap.Managed[0] == filepath.Clean("/out/pending") && !snap.Unresolved && len(snap.Deletes) == 0)
}

func TestReplacementBatchRecoveryFailedArm(t *testing.T) {
	for _, kind := range []string{"move", "delete", "foreign"} {
		t.Run(kind, func(t *testing.T) {
			native, path := afero.NewOsFs(), filepath.Join(t.TempDir(), "output")
			mustWrite(t, native, path, "owned")
			id := fsutil.NewObservedBoundInstallIdentity(native, path, mustStat(t, native, path))
			var fs afero.Fs = &hookLstaterFS{hookFS: *failOpenFileWhen(native, func(_ string, f int) bool { return f&os.O_CREATE != 0 }, os.ErrPermission)}
			origin := path + ".original"
			if kind == "delete" {
				origin = ""
			}
			if kind == "foreign" {
				require.NoError(t, native.Rename(path, path+".saved"))
				mustWrite(t, native, path, "owned")
				fs = native
			}
			b := newBatch(t, fs, "", nil)
			require.Error(t, b.SetRollbackOriginBound(path, origin, id))
			snap := b.RecoverySnapshot()
			require.Contains(t, snap.Managed, path)
			switch kind {
			case "foreign":
				require.True(t, !snap.Unresolved && len(snap.Moves) == 0 && len(snap.Deletes) == 0)
			case "move":
				require.True(t, snap.Unresolved && len(snap.Moves) == 1 && snap.Moves[0].Proof.IdentityStrong)
			default:
				require.True(t, snap.Unresolved && len(snap.Deletes) == 1 && snap.Deletes[0].IdentityStrong)
			}
		})
	}
}

func TestSetRollbackOriginBoundRequiresBoundIdentity(t *testing.T) {
	require.ErrorContains(t, newBatch(t, afero.NewMemMapFs(), "op", nil).SetRollbackOriginBound("/dest.mkv", "/origin.mkv", nil), "requires a bound installed identity")
}

func TestSetRollbackOriginBoundRefusesWhenInstallUnobservable(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	other, otherOut := filepath.Join(dir, "elsewhere.mkv"), filepath.Join(dir, "installed.mkv")
	mustWrite(t, fs, other, "ours")
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, other, otherOut, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.ErrorContains(t, newBatch(t, fs, "op", nil).SetRollbackOriginBound(filepath.Join(dir, "never-published.mkv"), filepath.Join(dir, "origin.mkv"), id), "no longer names its bound installed output")
}

func TestSetRollbackOriginBoundBoundLegRefusesSuccessor(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	dst, origin, fSrc, fDst := filepath.Join(dir, "out.mkv"), filepath.Join(dir, "origin.mkv"), filepath.Join(dir, "foreign-src.mkv"), filepath.Join(dir, "foreign-dst.mkv")
	mustWrite(t, fs, dst, "orig ")
	b := newBatch(t, fs, "op", nil)
	require.NoError(t, b.SetRollbackOrigin(dst, origin))
	mustWrite(t, fs, fSrc, "foreign")
	foreignID, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, fSrc, fDst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.ErrorContains(t, b.SetRollbackOriginBound(dst, origin, foreignID), "no longer names its bound installed output")
	requireBody(t, fs, dst, "orig ")
}

func TestObservedInstallIdentityNilInfo(t *testing.T) {
	assert.Nil(t, observedInstallIdentity(afero.NewMemMapFs(), "/anywhere.mkv", nil))
}

func TestReplacementBatchRollbackSoftLinkLeg(t *testing.T) {
	fs, _, src, dst, b := softLinkBatch(t)
	require.NoError(t, b.Rollback(context.Background()))
	requireMissing(t, fs, dst)
	mustStat(t, fs, src)
}

func TestReplacementBatchRollbackSoftLinkLegRetainsForeignLink(t *testing.T) {
	_, dir, _, dst, b := softLinkBatch(t)
	foreign := filepath.Join(dir, "foreign.mp4")
	mustWriteOS(t, foreign, "f")
	require.NoError(t, os.Remove(dst))
	require.NoError(t, os.Symlink(foreign, dst))
	require.Error(t, b.Rollback(context.Background()))
	link, lerr := os.Readlink(dst)
	require.True(t, lerr == nil && link == foreign)
}
