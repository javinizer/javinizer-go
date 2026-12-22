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

func pathEq(a, b string) bool { return filepath.Clean(a) == filepath.Clean(b) }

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

func busyFaultFS(base afero.Fs, marker string) (*hookLstaterFS, *int) {
	var fails int
	return &hookLstaterFS{hookFS: hookFS{Fs: base, open: func(p string) (afero.File, error) {
		if filepath.Clean(p) == marker && fails > 0 {
			fails--
			return nil, os.ErrPermission
		}
		return base.Open(p)
	}}}, &fails
}

func TestReplacementBatchValidationAndCreatedRollback(t *testing.T) {
	_, err := NewReplacementBatch(nil, "op", &mockLedger{})
	require.Error(t, err)
	fs := afero.NewMemMapFs()
	b := newBatch(t, fs, "op", &mockLedger{})
	require.NoError(t, b.Preflight([]string{"/missing"}))
	require.Error(t, b.Preflight([]string{"/same", "/same"}))
	require.NoError(t, fs.MkdirAll("/dir", 0o755))
	require.Error(t, b.Preflight([]string{"/dir"}))
	mustWrite(t, fs, "/regular", "x")
	require.NoError(t, b.Preflight([]string{"/regular"}))
	replaced, err := b.BeforePublish(context.Background(), "/created", false)
	require.NoError(t, err)
	require.False(t, replaced || b.IsReplacement("/created"))
	require.Error(t, b.ConfirmPublish(context.Background(), "/unknown"))
	require.Error(t, b.ConfirmPublish(context.Background(), "/created"))
	mustWrite(t, fs, "/created", "new")
	require.NoError(t, b.ConfirmPublish(context.Background(), "/created"))
	require.NoError(t, b.Rollback(context.Background()))
	requireMissing(t, fs, "/created")
}

func TestReplacementBatchReplacementLifecycleAndFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name      string
		rec       ReplacementRecorder
		op        string
		overwrite bool
	}{
		{"overwrite-disabled", &mockLedger{}, "op", false},
		{"missing-recorder", nil, "op", true},
		{"missing-operation", &mockLedger{}, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			mustWrite(t, fs, "/dest", "old")
			_, err := newBatch(t, fs, tc.op, tc.rec).BeforePublish(ctx, "/dest", tc.overwrite)
			require.Error(t, err)
			requireBody(t, fs, "/dest", "old")
		})
	}
	fs, rec := afero.NewMemMapFs(), &mockLedger{}
	mustWrite(t, fs, "/dest", "old")
	b := newBatch(t, fs, "op", rec)
	replaced, err := b.BeforePublish(ctx, "/dest", true)
	require.NoError(t, err)
	require.True(t, replaced && b.IsReplacement(filepath.Clean("/dest")))
	mustWrite(t, fs, "/dest", "new")
	require.NoError(t, b.ConfirmPublish(ctx, "/dest"))
	require.NoError(t, b.Rollback(ctx))
	_, c, rel, _, _ := rec.counts()
	require.Equal(t, []int{1, 1}, []int{c, rel})
	requireBody(t, fs, "/dest", "old")

	fs2 := afero.NewMemMapFs()
	mustWrite(t, fs2, "/dest", "old")
	_, err = newBatch(t, fs2, "op", &mockLedger{recordErr: errors.New("db down")}).BeforePublish(ctx, "/dest", true)
	require.ErrorContains(t, err, "journal staged replacement")
	requireBody(t, fs2, "/dest", "old")
}

func TestReplacementBatchConfirmAndReleaseErrorsRemainActionable(t *testing.T) {
	ctx, fs, rec := context.Background(), afero.NewMemMapFs(), &mockLedger{confirmErr: errors.New("confirm failed")}
	mustWrite(t, fs, "/dest", "old")
	b := newBatch(t, fs, "op", rec)
	_, err := b.BeforePublish(ctx, "/dest", true)
	require.NoError(t, err)
	require.NoError(t, fs.Mkdir("/dest", 0o755))
	require.Error(t, b.ConfirmPublish(ctx, "/dest"))
	require.NoError(t, fs.Remove("/dest"))
	mustWrite(t, fs, "/dest", "new")
	require.ErrorContains(t, b.ConfirmPublish(ctx, "/dest"), "confirm staged replacement")
	rec.confirmErr, rec.releaseErr = nil, errors.New("release failed")
	require.ErrorContains(t, b.Rollback(ctx), "release rolled-back replacement")
	r, _, _, _, _ := rec.counts()
	require.GreaterOrEqual(t, r, 1)
}

func TestReplacementBatchDirectRecoveryStates(t *testing.T) {
	ctx := context.Background()
	t.Run("rollback unjournaled and stale installed identity", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/created", "first")
		oldInfo, _ := fs.Stat("/created")
		require.NoError(t, fs.Remove("/created"))
		mustWrite(t, fs, "/created", "foreign")
		b := &ReplacementBatch{fs: fs, legs: []*replacementBatchLeg{{destination: "/created", installed: true, installedID: fsutil.NewWeakBoundInstallIdentity(oldInfo)}}}
		require.ErrorContains(t, b.Rollback(ctx), "reverse staged publication")
	})
	t.Run("missing replacement backup", func(t *testing.T) {
		b := &ReplacementBatch{fs: afero.NewMemMapFs(), opID: "op", recorder: &mockLedger{}, legs: []*replacementBatchLeg{{destination: "/dest", backup: "/missing-backup", replaced: true}}}
		require.ErrorContains(t, b.Rollback(ctx), "restore staged replacement")
	})
}

func TestReplacementBatchRollbackOriginMovesInstalledOutputWithoutClobber(t *testing.T) {
	ctx := context.Background()
	t.Run("restores source and prior destination", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/dest", "old")
		mustWrite(t, fs, "/source", "new")
		b := newBatch(t, fs, "op", &mockLedger{})
		_, err := b.BeforePublish(ctx, "/dest", true)
		require.NoError(t, err)
		require.NoError(t, fs.Rename("/source", "/dest"))
		require.NoError(t, b.ConfirmPublish(ctx, "/dest"))
		require.NoError(t, b.SetRollbackOrigin("/dest", "/source"))
		require.NoError(t, b.Rollback(ctx))
		requireBody(t, fs, "/source", "new")
		requireBody(t, fs, "/dest", "old")
	})
	t.Run("foreign source claimant preserves every recovery object", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		mustWrite(t, fs, "/dest", "old")
		b := newBatch(t, fs, "op", &mockLedger{})
		_, err := b.BeforePublish(ctx, "/dest", true)
		require.NoError(t, err)
		mustWrite(t, fs, "/dest", "new")
		require.NoError(t, b.ConfirmPublish(ctx, "/dest"))
		require.NoError(t, b.SetRollbackOrigin("/dest", "/source"))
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
		require.NoError(t, b.SetRollbackOrigin("/dest", "/source"))
		require.NoError(t, b.Rollback(ctx))
		requireBody(t, fs, "/source", "new")
		requireMissing(t, fs, "/dest")
	})
}

func TestReplacementBatchReleaseUninstalled(t *testing.T) {
	fs, dest := afero.NewMemMapFs(), filepath.Join("/lib", "movie", "sidecar.srt")
	b := newBatch(t, fs, "op-release", nil)
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o755))
	require.NoError(t, b.Preflight([]string{dest}))
	_, err := b.BeforePublish(context.Background(), dest, false)
	require.NoError(t, err)
	require.NoError(t, b.ReleaseUninstalled(dest))
	_, err = b.BeforePublish(context.Background(), dest, false)
	require.NoError(t, err)
	mustWrite(t, fs, dest, "installed")
	b.ObservePublishResult(dest)
	require.Error(t, b.ReleaseUninstalled(dest))
	require.NoError(t, b.Rollback(context.Background()))
}

func TestReplacementBatchReleaseUninstalledTargets(t *testing.T) {
	fs := afero.NewMemMapFs()
	b := newBatch(t, fs, "op-release-targets", nil)
	require.NoError(t, fs.MkdirAll("/lib/movie", 0o755))
	first, second := filepath.Join("/lib", "movie", "first.srt"), filepath.Join("/lib", "movie", "second.srt")
	require.NoError(t, b.Preflight([]string{first, second}))
	_, err := b.BeforePublish(context.Background(), first, false)
	require.NoError(t, err)
	_, err = b.BeforePublish(context.Background(), second, false)
	require.NoError(t, err)
	require.NoError(t, b.ReleaseUninstalled(first))
	require.NoError(t, b.ReleaseUninstalled("/lib/movie/never-armed.srt"))
	require.NoError(t, b.Rollback(context.Background()))
}

func TestReplacementBatchAbsentParentPublishRollback(t *testing.T) {
	fs, parent := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "not-created-yet")
	dest, foreign, rec := filepath.Join(parent, "poster.jpg"), filepath.Join(parent, "foreign.tmp"), &mockLedger{}
	b := newBatch(t, fs, "absent-parent", rec)
	require.NoError(t, b.Preflight([]string{dest}))
	replaced, err := b.BeforePublish(t.Context(), dest, false)
	require.NoError(t, err)
	require.False(t, replaced || b.IsReplacement(dest))
	requireMissing(t, fs, parent)
	t.Cleanup(func() { _ = b.ReleaseUninstalled(dest) })
	require.NoError(t, fs.MkdirAll(parent, 0o755))
	mustWrite(t, fs, foreign, "unowned neighboring staging")
	mustWrite(t, fs, dest, "newly published bytes")
	require.NoError(t, b.ConfirmPublish(t.Context(), dest))
	requireUnlocked(t, dest)
	require.NoError(t, b.Rollback(t.Context()))
	requireMissing(t, fs, dest)
	requireBody(t, fs, foreign, "unowned neighboring staging")
	entries, _ := afero.ReadDir(fs, parent)
	require.Len(t, entries, 1)
	r, c, rel, _, _ := rec.counts()
	require.Zero(t, r+c+rel)
	requireUnlocked(t, dest)
}

func TestReplacementBatchAbsentParentUnpublishedRelease(t *testing.T) {
	fs, parent, rec := afero.NewMemMapFs(), filepath.Join(t.TempDir(), "never-created"), &mockLedger{}
	dest := filepath.Join(parent, "poster.jpg")
	b := newBatch(t, fs, "unpublished-absent-parent", rec)
	replaced, err := b.BeforePublish(t.Context(), dest, false)
	require.NoError(t, err)
	require.False(t, replaced)
	t.Cleanup(func() { _ = b.ReleaseUninstalled(dest) })
	require.NoError(t, b.ReleaseUninstalled(dest))
	requireUnlocked(t, dest)
	require.ErrorContains(t, b.ConfirmPublish(t.Context(), dest), "was not armed")
	require.NoError(t, b.Rollback(t.Context()))
	requireMissing(t, fs, parent)
	r, c, rel, _, _ := rec.counts()
	require.Zero(t, r+c+rel)
}

func TestReplacementBatchRollbackPreservesForeignBusyMarker(t *testing.T) {
	ctx, base, root := context.Background(), afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	mustWrite(t, base, src, "owned artifact")
	marker := fsutil.ReplacementBusyPath(dst)
	fs, fails := busyFaultFS(base, marker)
	b := newBatch(t, fs, "foreign-busy", nil)
	defer func() { _ = b.Rollback(ctx) }()
	installObs(t, base, b, src, dst, false)
	*fails = 1
	require.NoError(t, b.ConfirmPublish(ctx, dst))
	require.NoError(t, base.Rename(marker, marker+".held"))
	rel, tok, err := fsutil.AcquireReplacementBusyEx(base, dst)
	require.NoError(t, err)
	defer rel()
	require.ErrorIs(t, b.Rollback(ctx), fsutil.ErrReplacementBusy)
	requireBody(t, base, marker, tok)
	requireBody(t, base, dst, "owned artifact")
}

func TestReplacementBatchRollbackPreservesOutputWhileBusyMarkerUnreadable(t *testing.T) {
	ctx, base, root := context.Background(), afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	mustWrite(t, base, src, "owned artifact")
	marker := fsutil.ReplacementBusyPath(dst)
	fs, fails := busyFaultFS(base, marker)
	b := newBatch(t, fs, "unreadable-busy", nil)
	defer func() { *fails = 0; _ = b.Rollback(ctx) }()
	installObs(t, base, b, src, dst, false)
	*fails = 3
	require.NoError(t, b.ConfirmPublish(ctx, dst))
	require.ErrorIs(t, b.Rollback(ctx), os.ErrPermission)
	requireBody(t, base, dst, "owned artifact")
	_, err := base.Stat(marker)
	require.NoError(t, err)
	*fails = 0
	require.NoError(t, b.Rollback(ctx))
}

func TestReplacementBatchRollbackRetriesOwnedBusyRelease(t *testing.T) {
	ctx, base, root := context.Background(), afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	mustWrite(t, base, src, "owned artifact")
	marker := fsutil.ReplacementBusyPath(dst)
	fs, fails := busyFaultFS(base, marker)
	b := newBatch(t, fs, "busy-retry", nil)
	defer func() { _ = b.Rollback(ctx) }()
	installObs(t, base, b, src, dst, false)
	*fails = 1
	require.NoError(t, b.ConfirmPublish(ctx, dst))
	_, err := base.Stat(marker)
	require.NoError(t, err)
	require.NoError(t, b.Rollback(ctx))
	requireMissing(t, base, dst)
	requireMissing(t, base, marker)
}

func TestReplacementBatchCheckedDestinationRejectionReleasesCoordination(t *testing.T) {
	fs, root, rec := afero.NewOsFs(), t.TempDir(), &mockLedger{}
	target := filepath.Join(root, "video.mp4")
	mustWriteOS(t, target, "reviewed original")
	b := newBatch(t, fs, "contract-destination-rejection", rec)
	stale, calls := errors.New("reviewed destination changed"), 0
	replaced, err := b.BeforePublishChecked(t.Context(), target, true, func(p string) error {
		calls++
		tok, terr := fsutil.ReadReplacementBusyToken(fs, target)
		require.NoError(t, terr)
		require.NotEmpty(t, tok)
		requireBodyOS(t, p, "reviewed original")
		return stale
	})
	require.ErrorIs(t, err, stale)
	require.False(t, replaced || b.IsReplacement(target))
	require.Equal(t, 1, calls)
	r, c, _, _, _ := rec.counts()
	require.Zero(t, r+c)
	require.ErrorContains(t, b.ConfirmPublish(t.Context(), target), "was not armed")
	requireBodyOS(t, target, "reviewed original")
	requireUnlocked(t, target)

	replaced, err = b.BeforePublishChecked(t.Context(), target, true, func(p string) error { requireBodyOS(t, p, "reviewed original"); return nil })
	require.NoError(t, err)
	require.True(t, replaced)
	mustWriteOS(t, target, "retry publication")
	require.NoError(t, b.ConfirmPublish(t.Context(), target))
	require.NoError(t, b.Rollback(t.Context()))
	r, c, rel, _, _ := rec.counts()
	require.Equal(t, []int{1, 1, 1}, []int{r, c, rel})
	requireBodyOS(t, target, "reviewed original")
}

func TestIssue277CheckedReplacementReprovesTakenObject(t *testing.T) {
	fs, target := afero.NewOsFs(), filepath.Join(t.TempDir(), "video.mp4")
	mustWriteOS(t, target, "reviewed")
	info, _ := os.Stat(target)
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, target, info)
	require.True(t, strong)
	stale, calls, rec := errors.New("stale reviewed target"), 0, &mockLedger{}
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
	require.ErrorIs(t, err, stale)
	require.Equal(t, 2, calls)
	r, _, _, _, _ := rec.counts()
	require.Equal(t, 1, r)
	require.NoError(t, b.Rollback(t.Context()))
	requireBodyOS(t, target, "late writer")
	requireBodyOS(t, target+".reviewed", "reviewed")
}

func TestIssue277CheckedReplacementMissingParentStillVerifies(t *testing.T) {
	stale, calls := errors.New("reviewed destination vanished"), 0
	_, err := newBatch(t, afero.NewOsFs(), "issue277", &mockLedger{}).BeforePublishChecked(t.Context(), filepath.Join(t.TempDir(), "missing", "video.mp4"), true, func(string) error { calls++; return stale })
	require.ErrorIs(t, err, stale)
	require.Equal(t, 1, calls)
}

func TestReplacementBatchConfirmFacts(t *testing.T) {
	for _, kind := range []string{"regular", "symlink", "open-error", "open-successor"} {
		t.Run(kind, func(t *testing.T) {
			base, dir := afero.NewOsFs(), t.TempDir()
			src, dst, own := filepath.Join(dir, "input"), filepath.Join(dir, "output"), []byte("own result")
			mustWrite(t, base, src, string(own))
			mustWrite(t, base, dst, "old backup")
			if kind == "symlink" {
				if err := os.Symlink(src, filepath.Join(dir, "probe")); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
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
				info, _ := os.Lstat(dst)
				installed, own = fsutil.NewBoundInstallLinkIdentity(info, src), []byte(src)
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
				require.NoError(t, err)
				require.Len(t, rec.installed, 1)
				require.Equal(t, sha256Hex(own), rec.installed[0].SHA256)
				require.Equal(t, int64(len(own)), rec.installed[0].Size)
			} else {
				require.Error(t, err)
				require.Empty(t, rec.installed)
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
	require.Error(t, b.ConfirmPublish(context.Background(), dst))
	require.Empty(t, rec.installed)
	require.Error(t, b.Rollback(context.Background()))
	requireBody(t, fs, dst, "foreign data")
}

func TestReplacementBatchDirectBoundOriginTracking(t *testing.T) {
	fs, dir, src, dst, b := batchOSFix(t, "direct-bound-origin", nil)
	origin := filepath.Join(dir, "origin")
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	defer func() { _ = b.Rollback(context.Background()) }()
	require.NoError(t, b.SetRollbackOriginBound(dst, origin, id))
	require.NoError(t, b.Rollback(context.Background()))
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
		setup                func(*testing.T, afero.Fs, chan<- struct{}) *hookLstaterFS
	}{
		{"busy marker", dirty, "", sentinel, false, func(_ *testing.T, base afero.Fs, obs chan<- struct{}) *hookLstaterFS {
			return &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if pathEq(n, fsutil.ReplacementBusyPath(dirty)) {
					obs <- struct{}{}
					return nil, sentinel
				}
				return base.OpenFile(n, f, p)
			}}}
		}},
		{"reclassification inspection", dirty, "", sentinel, false, func(_ *testing.T, base afero.Fs, obs chan<- struct{}) *hookLstaterFS {
			c := 0
			return newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
				if pathEq(n, dirty) {
					c++
					if c == 2 {
						obs <- struct{}{}
						return nil, false, sentinel
					}
				}
				return baseLstat(base, n)
			})
		}},
		{"destination changes to directory", "/dest", "not a regular file", nil, true, func(t *testing.T, base afero.Fs, _ chan<- struct{}) *hookLstaterFS {
			c := 0
			return newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
				if pathEq(n, "/dest") {
					c++
					if c == 2 {
						require.NoError(t, base.Remove(n))
						require.NoError(t, base.Mkdir(n, 0o755))
					}
				}
				return baseLstat(base, n)
			})
		}},
		{"backup reservation create", "/dest", "", sentinel, false, func(_ *testing.T, base afero.Fs, _ chan<- struct{}) *hookLstaterFS {
			return &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
				if strings.Contains(n, ".dlbak.") {
					return nil, sentinel
				}
				return base.OpenFile(n, f, p)
			}}}
		}},
		{"backup reservation identity", "/dest", "claim staged replacement backup", nil, false, func(_ *testing.T, base afero.Fs, _ chan<- struct{}) *hookLstaterFS {
			return newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
				info, used, err := baseLstat(base, n)
				if strings.Contains(n, ".dlbak.") && err == nil {
					return nil, used, sentinel
				}
				return info, used, err
			})
		}},
		{"reserved handoff", "/dest", "", sentinel, false, func(_ *testing.T, base afero.Fs, _ chan<- struct{}) *hookLstaterFS {
			return &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(string, string) error { return sentinel }}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base, obs := afero.NewMemMapFs(), make(chan struct{}, 1)
			mustWrite(t, base, filepath.Clean(tc.dest), "old")
			b := newBatch(t, tc.setup(t, base, obs), "op", &mockLedger{})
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
				info, _ := base.Stat(tc.dest)
				require.True(t, info.IsDir())
			} else {
				requireBody(t, base, filepath.Clean(tc.dest), "old")
			}
		})
	}
}

func TestReplacementBatchRetainsRecoveryObjectsWhenJournalOrRestoreFails(t *testing.T) {
	base, failRestore := afero.NewMemMapFs(), false
	mustWrite(t, base, "/dest", "old")
	fs := &hookLstaterFS{hookFS: hookFS{Fs: base, rename: func(o, n string) error {
		if failRestore && strings.Contains(o, ".dlbak.") && pathEq(n, "/dest") {
			return errors.New("restore refused")
		}
		return base.Rename(o, n)
	}}}
	rec := &mockLedger{recordErr: errors.New("journal unavailable")}
	b := newBatch(t, fs, "op", rec)
	failRestore = true
	_, err := b.BeforePublish(t.Context(), "/dest", true)
	require.ErrorContains(t, err, "backup retained")
	require.ErrorIs(t, err, rec.recordErr)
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
	fs := newLstatFS(base, func(n string) (os.FileInfo, bool, error) {
		if failInspect && pathEq(n, "/dest") {
			calls++
			if calls == 2 {
				return nil, false, sentinel
			}
		}
		return baseLstat(base, n)
	})
	rec := &installedFactsLedger{mockLedger: &mockLedger{}}
	b := newBatch(t, fs, "op", rec)
	_, err := b.BeforePublish(t.Context(), "/dest", true)
	require.NoError(t, err)
	mustWrite(t, base, "/dest", "new")
	failInspect = true
	require.ErrorIs(t, b.ConfirmPublish(t.Context(), "/dest"), sentinel)
	_, c, _, _, _ := rec.counts()
	require.Zero(t, c)
	failInspect = false
	require.NoError(t, b.Rollback(t.Context()))
	requireBody(t, base, "/dest", "old")
}

func TestReplacementBatchDirectOriginTrackingFailsClosed(t *testing.T) {
	t.Run("marker unavailable", func(t *testing.T) {
		base := afero.NewMemMapFs()
		mustWrite(t, base, "/dest", "new")
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if pathEq(n, fsutil.ReplacementBusyPath("/dest")) {
				return nil, errors.New("marker unavailable")
			}
			return base.OpenFile(n, f, p)
		}}}
		require.ErrorContains(t, newBatch(t, fs, "op", &mockLedger{}).SetRollbackOrigin("/dest", "/source"), "marker unavailable")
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
		require.NoError(t, err)
		require.ErrorContains(t, b.SetRollbackOrigin("/dest", "/source"), "no installed output")
		require.NoError(t, b.Rollback(t.Context()))
	})
}

func TestReplacementBatchRollbackReportsMarkerAndRestoreFailures(t *testing.T) {
	t.Run("marker reacquire", func(t *testing.T) {
		base := afero.NewMemMapFs()
		fs := &hookLstaterFS{hookFS: hookFS{Fs: base, openFile: func(n string, f int, p os.FileMode) (afero.File, error) {
			if pathEq(n, fsutil.ReplacementBusyPath("/dest")) {
				return nil, errors.New("marker reacquire")
			}
			return base.OpenFile(n, f, p)
		}}}
		require.ErrorContains(t, (&ReplacementBatch{fs: fs, legs: []*replacementBatchLeg{{destination: "/dest"}}}).Rollback(t.Context()), "marker reacquire")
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
	fs := afero.NewMemMapFs()
	mustWrite(t, fs, "/dest", "old")
	rec := &mockLedger{releaseHook: func(bk string) error {
		if err := afero.WriteFile(fs, bk, []byte("foreign"), 0o644); err != nil {
			return err
		}
		return errors.New("journal release unavailable")
	}}
	b := newBatch(t, fs, "op", rec)
	_, err := b.BeforePublish(t.Context(), "/dest", true)
	require.NoError(t, err)
	mustWrite(t, fs, "/dest", "new")
	require.NoError(t, b.ConfirmPublish(t.Context(), "/dest"))
	require.ErrorContains(t, b.Rollback(t.Context()), "journal release unavailable")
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
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	mustWriteOS(t, target, "target")
	require.NoError(t, os.Symlink(target, link))
	base := afero.NewOsFs()
	_, err := captureInstalledReplacementFacts(&hookLstaterFS{hookFS: hookFS{Fs: base}}, link)
	require.ErrorContains(t, err, "cannot read installed symlink")
	readErr := errors.New("readlink failed")
	_, err = captureInstalledReplacementFacts(&readlinkFaultFS{hookLstaterFS: &hookLstaterFS{hookFS: hookFS{Fs: base}}, err: readErr}, link)
	require.ErrorIs(t, err, readErr)
}

func TestReplacementBatchNilRecoveryIdentityRemainsUnproven(t *testing.T) {
	fs, dir := afero.NewOsFs(), t.TempDir()
	src, dst := filepath.Join(dir, "source.srt"), filepath.Join(dir, "published.srt")
	mustWrite(t, fs, src, "admitted subtitle")
	require.NoError(t, fs.Rename(src, dst))
	b := newBatch(t, fs, "missing-install-proof", nil)
	require.ErrorContains(t, b.SetRollbackOriginBound(dst, src, nil), "requires a bound installed identity")
	require.NoError(t, b.Rollback(t.Context()))
	var snap *models.PublicationRecovery
	require.NotPanics(t, func() { snap = b.RecoverySnapshot() })
	require.True(t, snap.Unresolved)
	require.Contains(t, snap.Managed, dst)
	require.Empty(t, snap.Deletes)
	require.Len(t, snap.Moves, 1)
	m := snap.Moves[0]
	require.True(t, m.OriginalPath == src && m.NewPath == dst && m.Proof != nil && m.Proof.RecoveryUnproven && m.Proof.RecoveryPublication && !m.Proof.IdentityPinned && !m.Proof.IdentityStrong && m.Proof.IdentityMode == nil)
	requireMissing(t, fs, src)
	requireBody(t, fs, dst, "admitted subtitle")
}

func TestReplacementBatchBoundObserveAdoptsPublishIdentity(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	installObs(t, fs, b, src, dst, false)
	require.NoError(t, b.ConfirmPublish(context.Background(), dst))
	require.NoError(t, b.Rollback(context.Background()))
	requireMissing(t, fs, dst)
}

func TestReplacementBatchBoundObserveSuccessorNeverInstalledNorDeleted(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	_, err := b.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	id, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, fs.Remove(dst))
	mustWrite(t, fs, dst, "foreign successor")
	oerr := b.ObservePublishResultBound(dst, id)
	require.ErrorIs(t, oerr, fsutil.ErrPublishSuccessorUnproven)
	require.ErrorIs(t, oerr, fsutil.ErrPublishCompleted)
	require.NoError(t, b.Rollback(context.Background()))
	requireBody(t, fs, dst, "foreign successor")
}

func TestReplacementBatchConfirmKeepsBoundIdentityAcrossObservationGap(t *testing.T) {
	fs, _, src, dst, b := batchOSFix(t, "op", nil)
	installObs(t, fs, b, src, dst, false)
	require.NoError(t, fs.Remove(dst))
	mustWrite(t, fs, dst, "gap window successor")
	require.NoError(t, b.ConfirmPublish(context.Background(), dst))
	require.ErrorIs(t, b.Rollback(context.Background()), fsutil.ErrTakeAsideForeign)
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
	require.ErrorIs(t, oerr, fsutil.ErrPublishCompleted)
	require.NotErrorIs(t, oerr, fsutil.ErrPublishSuccessorUnproven)
	require.Error(t, b.ConfirmPublish(context.Background(), dst))
}

func TestReplacementBatchRollbackMoveBackRefusesForeignSuccessor(t *testing.T) {
	fs, dir, src, dst, b := batchOSFix(t, "op", nil)
	origin := filepath.Join(dir, "origin.mp4")
	installObs(t, fs, b, src, dst, false)
	require.NoError(t, b.SetRollbackOrigin(dst, origin))
	require.NoError(t, fs.Remove(dst))
	mustWrite(t, fs, dst, "foreign successor")
	rerr := b.Rollback(context.Background())
	require.Error(t, rerr)
	assert.True(t, errors.Is(rerr, fsutil.ErrTakeAsideForeign) || errors.Is(rerr, fsutil.ErrPublishSuccessorUnproven) || errors.Is(rerr, fsutil.ErrPublishCompleted))
	requireBody(t, fs, dst, "foreign successor")
	requireMissing(t, fs, origin)
}

func TestReplacementBatchRollbackMoveBackBindsProofToMove(t *testing.T) {
	base, dir := afero.NewOsFs(), t.TempDir()
	src, dst, origin := filepath.Join(dir, "in.mp4"), filepath.Join(dir, "out.mp4"), filepath.Join(dir, "origin.mp4")
	mustWrite(t, base, src, "ours")
	done := false
	fs := newRenameFS(base, func(o, n string) error {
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
	})
	b := newBatch(t, fs, "op", nil)
	id := installObs(t, base, b, src, dst, false)
	require.NoError(t, b.SetRollbackOriginBound(dst, origin, id))
	require.ErrorIs(t, b.Rollback(context.Background()), fsutil.ErrTakeAsideForeign)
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
			info, _ := fs.Stat(path)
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
				info, _ = base.Stat(path)
				leg.installedID = fsutil.NewWeakBoundInstallIdentity(info)
			case "symlink":
				require.NoError(t, fs.Remove(path))
				if err := os.Symlink("source", path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				info, _ = os.Lstat(path)
				leg.installedID = fsutil.NewBoundInstallLinkIdentity(info, "source")
			}
			rec := (&ReplacementBatch{fs: base, legs: []*replacementBatchLeg{leg}, released: []string{filepath.Join(root, "released")}}).RecoverySnapshot()
			require.Len(t, rec.Managed, 2)
			if kind == "foreign same bytes" || kind == "uninstalled" {
				require.False(t, rec.Unresolved)
				require.Empty(t, rec.Deletes)
				require.Empty(t, rec.Moves)
				return
			}
			require.True(t, rec.Unresolved)
			switch kind {
			case "owned move":
				require.True(t, len(rec.Moves) == 1 && rec.Moves[0].Proof.IdentityStrong && rec.Moves[0].Proof.IdentityMode != nil && *rec.Moves[0].Proof.IdentityMode == uint32(info.Mode().Perm()))
			case "replaced":
				require.Empty(t, rec.Deletes)
			default:
				require.Len(t, rec.Deletes, 1)
				if kind == "symlink" || kind == "weak virtual" {
					require.True(t, rec.Deletes[0].RecoveryUnproven)
				}
			}
		})
	}
}

func TestReplacementBatchRecoveryReleasedUninstalled(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out", 0o755))
	b := newBatch(t, fs, "", nil)
	_, err := b.BeforePublish(context.Background(), "/out/pending", false)
	require.NoError(t, err)
	require.NoError(t, b.ReleaseUninstalled("/out/pending"))
	snap := b.RecoverySnapshot()
	require.Equal(t, []string{filepath.Clean("/out/pending")}, snap.Managed)
	require.False(t, snap.Unresolved)
	require.Empty(t, snap.Deletes)
}

func TestReplacementBatchRecoveryFailedArm(t *testing.T) {
	for _, kind := range []string{"move", "delete", "foreign"} {
		t.Run(kind, func(t *testing.T) {
			native, path := afero.NewOsFs(), filepath.Join(t.TempDir(), "output")
			mustWrite(t, native, path, "owned")
			info, _ := native.Stat(path)
			id := fsutil.NewObservedBoundInstallIdentity(native, path, info)
			var fs afero.Fs = &hookLstaterFS{hookFS: hookFS{Fs: native, openFile: func(p string, f int, m os.FileMode) (afero.File, error) {
				if f&os.O_CREATE != 0 {
					return nil, os.ErrPermission
				}
				return native.OpenFile(p, f, m)
			}}}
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
	dst, origin := filepath.Join(dir, "out.mkv"), filepath.Join(dir, "origin.mkv")
	mustWrite(t, fs, dst, "orig ")
	b := newBatch(t, fs, "op", nil)
	require.NoError(t, b.SetRollbackOrigin(dst, origin))
	fSrc, fDst := filepath.Join(dir, "foreign-src.mkv"), filepath.Join(dir, "foreign-dst.mkv")
	mustWrite(t, fs, fSrc, "foreign")
	foreignID, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, fSrc, fDst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.ErrorContains(t, b.SetRollbackOriginBound(dst, origin, foreignID), "no longer names its bound installed output")
	requireBody(t, fs, dst, "orig ")
}

func TestObservedInstallIdentityNilInfo(t *testing.T) {
	assert.Nil(t, observedInstallIdentity(afero.NewMemMapFs(), "/anywhere.mkv", nil))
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

func TestReplacementBatchRollbackSoftLinkLeg(t *testing.T) {
	fs, _, src, dst, b := softLinkBatch(t)
	require.NoError(t, b.Rollback(context.Background()))
	requireMissing(t, fs, dst)
	_, err := fs.Stat(src)
	require.NoError(t, err)
}

func TestReplacementBatchRollbackSoftLinkLegRetainsForeignLink(t *testing.T) {
	_, dir, _, dst, b := softLinkBatch(t)
	foreign := filepath.Join(dir, "foreign.mp4")
	mustWriteOS(t, foreign, "f")
	require.NoError(t, os.Remove(dst))
	require.NoError(t, os.Symlink(foreign, dst))
	require.Error(t, b.Rollback(context.Background()))
	link, lerr := os.Readlink(dst)
	require.NoError(t, lerr)
	assert.Equal(t, foreign, link)
}
