package downloader

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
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

type replacementBatchRecorder struct {
	recordErr, confirmErr, releaseErr error
	recorded, confirmed, released     int
}

func (r *replacementBatchRecorder) RecordReplacement(context.Context, string, string, string, ...models.ReplacementBackupFacts) error {
	r.recorded++
	return r.recordErr
}
func (r *replacementBatchRecorder) ConfirmReplacement(context.Context, string, string, string) error {
	r.confirmed++
	return r.confirmErr
}
func (r *replacementBatchRecorder) ReleaseReplacement(context.Context, string, string, string) error {
	r.released++
	return r.releaseErr
}
func (r *replacementBatchRecorder) MarkReplacementRestorePendingKind(context.Context, string, string, string, string) error {
	return nil
}

func TestReplacementBatchValidationAndCreatedRollback(t *testing.T) {
	_, err := NewReplacementBatch(nil, "op", &replacementBatchRecorder{})
	require.Error(t, err)
	fs := afero.NewMemMapFs()
	b, err := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
	require.NoError(t, err)
	require.NoError(t, b.Preflight([]string{"/missing"}))
	require.Error(t, b.Preflight([]string{"/same", "/same"}))
	require.NoError(t, fs.MkdirAll("/dir", 0o755))
	require.Error(t, b.Preflight([]string{"/dir"}))
	require.NoError(t, afero.WriteFile(fs, "/regular", []byte("x"), 0o644))
	require.NoError(t, b.Preflight([]string{"/regular"}))

	replaced, err := b.BeforePublish(context.Background(), "/created", false)
	require.NoError(t, err)
	require.False(t, replaced)
	require.False(t, b.IsReplacement("/created"))
	require.Error(t, b.ConfirmPublish(context.Background(), "/unknown"))
	require.Error(t, b.ConfirmPublish(context.Background(), "/created"))
	require.NoError(t, afero.WriteFile(fs, "/created", []byte("new"), 0o644))
	require.NoError(t, b.ConfirmPublish(context.Background(), "/created"))
	require.NoError(t, b.Rollback(context.Background()))
	_, err = fs.Stat("/created")
	require.True(t, os.IsNotExist(err))
}

func TestReplacementBatchReplacementLifecycleAndFailures(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name     string
		recorder ReplacementRecorder
		op       string
	}{
		{"overwrite-disabled", &replacementBatchRecorder{}, "op"},
		{"missing-recorder", nil, "op"},
		{"missing-operation", &replacementBatchRecorder{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(fs, "/dest", []byte("old"), 0o644))
			b, err := NewReplacementBatch(fs, tc.op, tc.recorder)
			require.NoError(t, err)
			_, err = b.BeforePublish(ctx, "/dest", tc.name != "overwrite-disabled")
			require.Error(t, err)
			got, readErr := afero.ReadFile(fs, "/dest")
			require.NoError(t, readErr)
			require.Equal(t, "old", string(got))
		})
	}

	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("old"), 0o644))
	rec := &replacementBatchRecorder{}
	b, err := NewReplacementBatch(fs, "op", rec)
	require.NoError(t, err)
	replaced, err := b.BeforePublish(ctx, "/dest", true)
	require.NoError(t, err)
	require.True(t, replaced)
	require.True(t, b.IsReplacement(filepath.Clean("/dest")))
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("new"), 0o644))
	require.NoError(t, b.ConfirmPublish(ctx, "/dest"))
	require.Equal(t, 1, rec.confirmed)
	require.NoError(t, b.Rollback(ctx))
	require.Equal(t, 1, rec.released)
	got, err := afero.ReadFile(fs, "/dest")
	require.NoError(t, err)
	require.Equal(t, "old", string(got))

	fs2 := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs2, "/dest", []byte("old"), 0o644))
	bad := &replacementBatchRecorder{recordErr: errors.New("db down")}
	b2, err := NewReplacementBatch(fs2, "op", bad)
	require.NoError(t, err)
	_, err = b2.BeforePublish(ctx, "/dest", true)
	require.ErrorContains(t, err, "journal staged replacement")
	got, err = afero.ReadFile(fs2, "/dest")
	require.NoError(t, err)
	require.Equal(t, "old", string(got))
}

func TestReplacementBatchConfirmAndReleaseErrorsRemainActionable(t *testing.T) {
	ctx := context.Background()
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("old"), 0o644))
	rec := &replacementBatchRecorder{confirmErr: errors.New("confirm failed")}
	b, err := NewReplacementBatch(fs, "op", rec)
	require.NoError(t, err)
	_, err = b.BeforePublish(ctx, "/dest", true)
	require.NoError(t, err)
	require.NoError(t, fs.Mkdir("/dest", 0o755))
	require.Error(t, b.ConfirmPublish(ctx, "/dest"))
	require.NoError(t, fs.Remove("/dest"))
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("new"), 0o644))
	require.ErrorContains(t, b.ConfirmPublish(ctx, "/dest"), "confirm staged replacement")
	rec.confirmErr = nil
	rec.releaseErr = errors.New("release failed")
	require.ErrorContains(t, b.Rollback(ctx), "release rolled-back replacement")
	require.GreaterOrEqual(t, rec.recorded, 1)
}

func TestReplacementBatchDirectRecoveryStates(t *testing.T) {
	ctx := context.Background()
	t.Run("rollback unjournaled and stale installed identity", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "/created", []byte("first"), 0o644))
		oldInfo, err := fs.Stat("/created")
		require.NoError(t, err)
		require.NoError(t, fs.Remove("/created"))
		require.NoError(t, afero.WriteFile(fs, "/created", []byte("foreign"), 0o644))
		b := &ReplacementBatch{fs: fs, legs: []*replacementBatchLeg{{destination: "/created", installed: true, installedID: fsutil.NewWeakBoundInstallIdentity(oldInfo)}}}
		require.ErrorContains(t, b.Rollback(ctx), "reverse staged publication")
	})
	t.Run("missing replacement backup", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		rec := &replacementBatchRecorder{}
		b := &ReplacementBatch{fs: fs, opID: "op", recorder: rec, legs: []*replacementBatchLeg{{destination: "/dest", backup: "/missing-backup", replaced: true}}}
		require.ErrorContains(t, b.Rollback(ctx), "restore staged replacement")
	})
}

func TestReplacementBatchRollbackOriginMovesInstalledOutputWithoutClobber(t *testing.T) {
	ctx := context.Background()
	t.Run("restores source and prior destination", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		rec := &replacementBatchRecorder{}
		require.NoError(t, afero.WriteFile(fs, "/dest", []byte("old"), 0o644))
		require.NoError(t, afero.WriteFile(fs, "/source", []byte("new"), 0o644))
		b, err := NewReplacementBatch(fs, "op", rec)
		require.NoError(t, err)
		_, err = b.BeforePublish(ctx, "/dest", true)
		require.NoError(t, err)
		require.NoError(t, fs.Rename("/source", "/dest"))
		require.NoError(t, b.ConfirmPublish(ctx, "/dest"))
		require.NoError(t, b.SetRollbackOrigin("/dest", "/source"))
		require.NoError(t, b.Rollback(ctx))
		require.Equal(t, "new", string(mustReadReplacementBatch(t, fs, "/source")))
		require.Equal(t, "old", string(mustReadReplacementBatch(t, fs, "/dest")))
	})

	t.Run("foreign source claimant preserves every recovery object", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		rec := &replacementBatchRecorder{}
		require.NoError(t, afero.WriteFile(fs, "/dest", []byte("old"), 0o644))
		b, err := NewReplacementBatch(fs, "op", rec)
		require.NoError(t, err)
		_, err = b.BeforePublish(ctx, "/dest", true)
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(fs, "/dest", []byte("new"), 0o644))
		require.NoError(t, b.ConfirmPublish(ctx, "/dest"))
		require.NoError(t, b.SetRollbackOrigin("/dest", "/source"))
		require.NoError(t, afero.WriteFile(fs, "/source", []byte("foreign"), 0o644))
		require.Error(t, b.Rollback(ctx))
		require.Equal(t, "foreign", string(mustReadReplacementBatch(t, fs, "/source")))
		require.Equal(t, "new", string(mustReadReplacementBatch(t, fs, "/dest")))
		leg := b.find("/dest")
		require.NotNil(t, leg)
		require.Equal(t, "old", string(mustReadReplacementBatch(t, fs, leg.backup)))
	})

	t.Run("tracks existing output without armed leg", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		b, err := NewReplacementBatch(fs, "op", nil)
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(fs, "/dest", []byte("new"), 0o644))
		require.NoError(t, b.SetRollbackOrigin("/dest", "/source"))
		require.NoError(t, b.Rollback(ctx))
		require.Equal(t, "new", string(mustReadReplacementBatch(t, fs, "/source")))
		exists, existsErr := afero.Exists(fs, "/dest")
		require.NoError(t, existsErr)
		assert.False(t, exists)
	})
}

func mustReadReplacementBatch(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	data, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return data
}

func TestReplacementBatchReleaseUninstalled(t *testing.T) {
	fs := afero.NewMemMapFs()
	batch, err := NewReplacementBatch(fs, "op-release", nil)
	require.NoError(t, err)
	dest := filepath.Join("/lib", "movie", "sidecar.srt")
	require.NoError(t, fs.MkdirAll(filepath.Dir(dest), 0o755))

	require.NoError(t, batch.Preflight([]string{dest}))
	_, err = batch.BeforePublish(context.Background(), dest, false)
	require.NoError(t, err)
	require.NoError(t, batch.ReleaseUninstalled(dest), "armed-but-never-installed free")

	_, err = batch.BeforePublish(context.Background(), dest, false)
	require.NoError(t, err)

	require.NoError(t, afero.WriteFile(fs, dest, []byte("installed"), 0o644))
	batch.ObservePublishResult(dest)
	require.Error(t, batch.ReleaseUninstalled(dest), "installed legs refuse release")

	require.NoError(t, batch.Rollback(context.Background()))
}

func TestReplacementBatchReleaseUninstalledTargets(t *testing.T) {
	fs := afero.NewMemMapFs()
	batch, err := NewReplacementBatch(fs, "op-release-targets", nil)
	require.NoError(t, err)
	require.NoError(t, fs.MkdirAll("/lib/movie", 0o755))
	first := filepath.Join("/lib", "movie", "first.srt")
	second := filepath.Join("/lib", "movie", "second.srt")
	require.NoError(t, batch.Preflight([]string{first, second}))
	if _, err := batch.BeforePublish(context.Background(), first, false); err != nil {
		t.Fatal(err)
	}
	if _, err := batch.BeforePublish(context.Background(), second, false); err != nil {
		t.Fatal(err)
	}
	require.NoError(t, batch.ReleaseUninstalled(first), "still finds the entry past non-matching legs")
	require.NoError(t, batch.ReleaseUninstalled("/lib/movie/never-armed.srt"), "unknown destination is a no-op")
	require.NoError(t, batch.Rollback(context.Background()))
}

func requireAbsentParentDestinationUnlocked(t *testing.T, destination string) {
	t.Helper()
	unlocked := make(chan struct{})
	go func() {
		release := fsutil.SharedDestLocks().Acquire(destination)
		release()
		close(unlocked)
	}()
	select {
	case <-unlocked:
	case <-time.After(5 * time.Second):
		t.Fatal("absent-parent publication retained its destination lock")
	}
}

func TestReplacementBatchAbsentParentPublishRollback(t *testing.T) {
	fs := afero.NewMemMapFs()
	root := t.TempDir()
	parent := filepath.Join(root, "not-created-yet")
	destination := filepath.Join(parent, "poster.jpg")
	foreign := filepath.Join(parent, "foreign.tmp")
	recorder := &replacementBatchRecorder{}
	batch, err := NewReplacementBatch(fs, "absent-parent", recorder)
	require.NoError(t, err)
	require.NoError(t, batch.Preflight([]string{destination}))
	replaced, err := batch.BeforePublish(t.Context(), destination, false)
	require.NoError(t, err)
	require.False(t, replaced)
	require.False(t, batch.IsReplacement(destination))
	_, err = fs.Stat(parent)
	require.ErrorIs(t, err, os.ErrNotExist)
	t.Cleanup(func() { _ = batch.ReleaseUninstalled(destination) })
	require.NoError(t, fs.MkdirAll(parent, 0o755))
	require.NoError(t, afero.WriteFile(fs, foreign, []byte("unowned neighboring staging"), 0o600))
	require.NoError(t, afero.WriteFile(fs, destination, []byte("newly published bytes"), 0o600))
	require.NoError(t, batch.ConfirmPublish(t.Context(), destination))
	requireAbsentParentDestinationUnlocked(t, destination)
	got, err := afero.ReadFile(fs, destination)
	require.NoError(t, err)
	require.Equal(t, "newly published bytes", string(got))
	require.NoError(t, batch.Rollback(t.Context()))
	_, err = fs.Stat(destination)
	require.ErrorIs(t, err, os.ErrNotExist)
	got, err = afero.ReadFile(fs, foreign)
	require.NoError(t, err)
	require.Equal(t, "unowned neighboring staging", string(got))
	entries, err := afero.ReadDir(fs, parent)
	require.NoError(t, err)
	require.Len(t, entries, 1, "rollback must leave only the unowned neighbor, without backup or busy-marker residue")
	require.Equal(t, "foreign.tmp", entries[0].Name())
	require.Zero(t, recorder.recorded)
	require.Zero(t, recorder.confirmed)
	require.Zero(t, recorder.released)
	requireAbsentParentDestinationUnlocked(t, destination)
}

func TestReplacementBatchAbsentParentUnpublishedRelease(t *testing.T) {
	fs := afero.NewMemMapFs()
	parent := filepath.Join(t.TempDir(), "never-created")
	destination := filepath.Join(parent, "poster.jpg")
	recorder := &replacementBatchRecorder{}
	batch, err := NewReplacementBatch(fs, "unpublished-absent-parent", recorder)
	require.NoError(t, err)
	replaced, err := batch.BeforePublish(t.Context(), destination, false)
	require.NoError(t, err)
	require.False(t, replaced)
	t.Cleanup(func() { _ = batch.ReleaseUninstalled(destination) })
	require.NoError(t, batch.ReleaseUninstalled(destination))
	requireAbsentParentDestinationUnlocked(t, destination)
	require.ErrorContains(t, batch.ConfirmPublish(t.Context(), destination), "was not armed")
	require.NoError(t, batch.Rollback(t.Context()))
	_, err = fs.Stat(parent)
	require.ErrorIs(t, err, os.ErrNotExist, "abandoning a never-published leg must not manufacture filesystem objects")
	require.Zero(t, recorder.recorded)
	require.Zero(t, recorder.confirmed)
	require.Zero(t, recorder.released)
}

func newBatchBusyReleaseFaultFS(base afero.Fs, marker string) (*hookLstaterFS, *int) {
	var failures int
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			open: func(path string) (afero.File, error) {
				if filepath.Clean(path) == marker && failures > 0 {
					failures--
					return nil, os.ErrPermission
				}
				return base.Open(path)
			},
		},
	}, &failures
}

func TestReplacementBatchRollbackPreservesForeignBusyMarker(t *testing.T) {
	ctx := context.Background()
	base := afero.NewOsFs()
	root := t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	require.NoError(t, afero.WriteFile(base, src, []byte("owned artifact"), 0o600))
	markerPath := fsutil.ReplacementBusyPath(dst)
	fs, failures := newBatchBusyReleaseFaultFS(base, markerPath)
	batch, err := NewReplacementBatch(fs, "foreign-busy", nil)
	require.NoError(t, err)
	defer func() { _ = batch.Rollback(ctx) }()
	_, err = batch.BeforePublish(ctx, dst, false)
	require.NoError(t, err)
	installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, installed))
	*failures = 1
	require.NoError(t, batch.ConfirmPublish(ctx, dst))
	require.NoError(t, base.Rename(markerPath, markerPath+".held"))
	foreignRelease, foreignToken, err := fsutil.AcquireReplacementBusyEx(base, dst)
	require.NoError(t, err)
	defer foreignRelease()
	require.ErrorIs(t, batch.Rollback(ctx), fsutil.ErrReplacementBusy)
	marker, err := afero.ReadFile(base, markerPath)
	require.NoError(t, err)
	require.Equal(t, foreignToken, string(marker))
	payload, err := afero.ReadFile(base, dst)
	require.NoError(t, err)
	require.Equal(t, "owned artifact", string(payload))
}

func TestReplacementBatchRollbackPreservesOutputWhileBusyMarkerUnreadable(t *testing.T) {
	ctx := context.Background()
	base := afero.NewOsFs()
	root := t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	require.NoError(t, afero.WriteFile(base, src, []byte("owned artifact"), 0o600))
	markerPath := fsutil.ReplacementBusyPath(dst)
	fs, failures := newBatchBusyReleaseFaultFS(base, markerPath)
	batch, err := NewReplacementBatch(fs, "unreadable-busy", nil)
	require.NoError(t, err)
	defer func() { *failures = 0; _ = batch.Rollback(ctx) }()
	_, err = batch.BeforePublish(ctx, dst, false)
	require.NoError(t, err)
	installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, installed))
	*failures = 3
	require.NoError(t, batch.ConfirmPublish(ctx, dst))
	require.ErrorIs(t, batch.Rollback(ctx), os.ErrPermission)
	payload, err := afero.ReadFile(base, dst)
	require.NoError(t, err)
	require.Equal(t, "owned artifact", string(payload))
	_, err = base.Stat(markerPath)
	require.NoError(t, err)
	*failures = 0
	require.NoError(t, batch.Rollback(ctx))
}

func TestReplacementBatchRollbackRetriesOwnedBusyRelease(t *testing.T) {
	ctx := context.Background()
	base := afero.NewOsFs()
	root := t.TempDir()
	src, dst := filepath.Join(root, "input"), filepath.Join(root, "fanart.jpg")
	require.NoError(t, afero.WriteFile(base, src, []byte("owned artifact"), 0o600))
	markerPath := fsutil.ReplacementBusyPath(dst)
	fs, failures := newBatchBusyReleaseFaultFS(base, markerPath)
	batch, err := NewReplacementBatch(fs, "busy-retry", nil)
	require.NoError(t, err)
	defer func() { _ = batch.Rollback(ctx) }()
	_, err = batch.BeforePublish(ctx, dst, false)
	require.NoError(t, err)
	installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, installed))
	*failures = 1
	require.NoError(t, batch.ConfirmPublish(ctx, dst))
	_, err = base.Stat(markerPath)
	require.NoError(t, err)
	require.NoError(t, batch.Rollback(ctx))
	_, err = base.Stat(dst)
	require.True(t, os.IsNotExist(err))
	_, err = base.Stat(markerPath)
	require.True(t, os.IsNotExist(err))
}

func TestReplacementBatchCheckedDestinationRejectionReleasesCoordination(t *testing.T) {
	fs := afero.NewOsFs()
	root := t.TempDir()
	target := filepath.Join(root, "video.mp4")
	require.NoError(t, os.WriteFile(target, []byte("reviewed original"), 0o644))
	recorder := &replacementBatchRecorder{}
	batch, err := NewReplacementBatch(fs, "contract-destination-rejection", recorder)
	require.NoError(t, err)
	stale := errors.New("reviewed destination changed")
	calls := 0
	replaced, err := batch.BeforePublishChecked(t.Context(), target, true, func(path string) error {
		calls++
		require.Equal(t, target, path)
		token, tokenErr := fsutil.ReadReplacementBusyToken(fs, target)
		require.NoError(t, tokenErr)
		require.NotEmpty(t, token)
		body, readErr := os.ReadFile(path)
		require.NoError(t, readErr)
		require.Equal(t, "reviewed original", string(body))
		return stale
	})
	require.ErrorIs(t, err, stale)
	require.False(t, replaced)
	require.Equal(t, 1, calls)
	require.Zero(t, recorder.recorded)
	require.Zero(t, recorder.confirmed)
	require.Empty(t, batch.legs)
	require.False(t, batch.IsReplacement(target))
	require.ErrorContains(t, batch.ConfirmPublish(t.Context(), target), "was not armed")
	body, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "reviewed original", string(body))
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "video.mp4", entries[0].Name())

	unlocked := make(chan struct{})
	go func() {
		release := fsutil.SharedDestLocks().Acquire(target)
		release()
		close(unlocked)
	}()
	select {
	case <-unlocked:
	case <-time.After(5 * time.Second):
		t.Fatal("destination verification failure retained its lock")
	}

	replaced, err = batch.BeforePublishChecked(t.Context(), target, true, func(path string) error {
		body, readErr := os.ReadFile(path)
		require.NoError(t, readErr)
		require.Equal(t, "reviewed original", string(body))
		return nil
	})
	require.NoError(t, err)
	require.True(t, replaced)
	require.Equal(t, 1, recorder.recorded)
	require.NoError(t, os.WriteFile(target, []byte("retry publication"), 0o644))
	require.NoError(t, batch.ConfirmPublish(t.Context(), target))
	require.Equal(t, 1, recorder.confirmed)
	body, err = os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "retry publication", string(body))
	require.NoError(t, batch.Rollback(t.Context()))
	require.Equal(t, 1, recorder.released)
	body, err = os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "reviewed original", string(body))
	entries, err = os.ReadDir(root)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	require.Equal(t, "video.mp4", entries[0].Name())
}

func TestIssue277CheckedReplacementReprovesTakenObject(t *testing.T) {
	fs := afero.NewOsFs()
	target := filepath.Join(t.TempDir(), "video.mp4")
	require.NoError(t, os.WriteFile(target, []byte("reviewed"), 0644))
	info, err := os.Stat(target)
	require.NoError(t, err)
	dev, ino, strong := fsutil.BoundObjectIdentity(fs, target, info)
	require.True(t, strong)
	stale := errors.New("stale reviewed target")
	recorder := &replacementBatchRecorder{}
	batch, err := NewReplacementBatch(fs, "issue277", recorder)
	require.NoError(t, err)
	calls := 0
	_, err = batch.BeforePublishChecked(t.Context(), target, true, func(path string) error {
		calls++
		current, err := os.Lstat(path)
		if err != nil {
			return stale
		}
		device, inode, ok := fsutil.BoundObjectIdentity(fs, path, current)
		if !ok || device != dev || inode != ino {
			return stale
		}
		if calls == 1 {
			require.NoError(t, os.Rename(target, target+".reviewed"))
			require.NoError(t, os.WriteFile(target, []byte("late writer"), 0644))
		}
		return nil
	})
	require.ErrorIs(t, err, stale)
	require.Equal(t, 2, calls)
	require.Equal(t, 1, recorder.recorded)
	require.NoError(t, batch.Rollback(t.Context()))
	body, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, "late writer", string(body))
	body, err = os.ReadFile(target + ".reviewed")
	require.NoError(t, err)
	require.Equal(t, "reviewed", string(body))
}

func TestIssue277CheckedReplacementMissingParentStillVerifies(t *testing.T) {
	batch, err := NewReplacementBatch(afero.NewOsFs(), "issue277", &replacementBatchRecorder{})
	require.NoError(t, err)
	stale := errors.New("reviewed destination vanished")
	calls := 0
	_, err = batch.BeforePublishChecked(t.Context(), filepath.Join(t.TempDir(), "missing", "video.mp4"), true, func(string) error { calls++; return stale })
	require.ErrorIs(t, err, stale)
	require.Equal(t, 1, calls)
}

type boundFactsOpenFS struct {
	afero.Fs
	beforeOpen func(string)
	openErr    error
}

func (f *boundFactsOpenFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}
func (f *boundFactsOpenFS) ReadlinkIfPossible(path string) (string, error) {
	return f.Fs.(afero.LinkReader).ReadlinkIfPossible(path)
}

func (f *boundFactsOpenFS) Open(path string) (afero.File, error) {
	if f.beforeOpen != nil {
		f.beforeOpen(path)
	}
	if f.openErr != nil {
		return nil, f.openErr
	}
	return f.Fs.Open(path)
}

func TestReplacementBatchConfirmFacts(t *testing.T) {
	for _, kind := range []string{"regular", "symlink", "open-error", "open-successor"} {
		t.Run(kind, func(t *testing.T) {
			base := afero.NewOsFs()
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "input"), filepath.Join(dir, "output")
			own := []byte("own result")
			require.NoError(t, afero.WriteFile(base, src, own, 0o600))
			require.NoError(t, afero.WriteFile(base, dst, []byte("old backup"), 0o600))
			if kind == "symlink" {
				probe := filepath.Join(dir, "probe")
				if err := os.Symlink(src, probe); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
				require.NoError(t, os.Remove(probe))
			}
			wrapped := &boundFactsOpenFS{Fs: base}
			recorder := &boundFactsRecorder{}
			batch, err := NewReplacementBatch(wrapped, "bound-facts-"+kind, recorder)
			require.NoError(t, err)
			defer func() { _ = batch.Rollback(context.Background()) }()
			_, err = batch.BeforePublish(context.Background(), dst, true)
			require.NoError(t, err)
			var installed *fsutil.BoundInstallIdentity
			if kind == "symlink" {
				require.NoError(t, os.Symlink(src, dst))
				info, err := os.Lstat(dst)
				require.NoError(t, err)
				installed = fsutil.NewBoundInstallLinkIdentity(info, src)
				own = []byte(src)
			} else {
				installed, err = fsutil.CopyFileNoReplaceVerifiedInstall(base, src, dst, func(string, os.FileInfo) error { return nil })
				require.NoError(t, err)
			}
			require.NoError(t, batch.ObservePublishResultBound(dst, installed))
			if kind == "open-error" {
				wrapped.openErr = errors.New("injected installed open fault")
			}
			if kind == "open-successor" {
				wrapped.beforeOpen = func(path string) {
					if filepath.Clean(path) != filepath.Clean(dst) {
						return
					}
					wrapped.beforeOpen = nil
					require.NoError(t, base.Rename(dst, dst+".owned"))
					require.NoError(t, afero.WriteFile(base, dst, []byte("foreign output"), 0o600))
				}
			}
			err = batch.ConfirmPublish(context.Background(), dst)
			if kind == "regular" || kind == "symlink" {
				require.NoError(t, err)
				require.Len(t, recorder.installed, 1)
				sum := sha256.Sum256(own)
				require.Equal(t, hex.EncodeToString(sum[:]), recorder.installed[0].SHA256)
				require.Equal(t, int64(len(own)), recorder.installed[0].Size)
			} else {
				require.Error(t, err)
				require.Empty(t, recorder.installed)
			}
			if kind == "open-successor" {
				payload, err := afero.ReadFile(base, dst)
				require.NoError(t, err)
				require.Equal(t, "foreign output", string(payload))
			}
		})
	}
}

type boundFactsRecorder struct {
	replacementBatchRecorder
	installed []models.ReplacementBackupFacts
}

func (r *boundFactsRecorder) ConfirmReplacementInstalled(_ context.Context, _, _, _ string, facts models.ReplacementBackupFacts) error {
	r.installed = append(r.installed, facts)
	return nil
}

func TestReplacementBatchConfirmFactsRejectForeignSuccessor(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "input"), filepath.Join(dir, "output")
	require.NoError(t, afero.WriteFile(fs, src, []byte("owned output"), 0o600))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("old backup"), 0o600))
	recorder := &boundFactsRecorder{}
	batch, err := NewReplacementBatch(fs, "bound-facts", recorder)
	require.NoError(t, err)
	defer func() { _ = batch.Rollback(context.Background()) }()
	replaced, err := batch.BeforePublish(context.Background(), dst, true)
	require.NoError(t, err)
	require.True(t, replaced)
	installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, installed))
	require.NoError(t, fs.Rename(dst, dst+".owned"))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign data"), 0o600))
	err = batch.ConfirmPublish(context.Background(), dst)
	require.Error(t, err)
	require.Empty(t, recorder.installed)
	require.Error(t, batch.Rollback(context.Background()))
	payload, err := afero.ReadFile(fs, dst)
	require.NoError(t, err)
	require.Equal(t, "foreign data", string(payload))
}

func TestReplacementBatchDirectBoundOriginTracking(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src, dst, origin := filepath.Join(dir, "input"), filepath.Join(dir, "output"), filepath.Join(dir, "origin")
	require.NoError(t, afero.WriteFile(fs, src, []byte("owned result"), 0o600))
	installed, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	batch, err := NewReplacementBatch(fs, "direct-bound-origin", nil)
	require.NoError(t, err)
	defer func() { _ = batch.Rollback(context.Background()) }()
	require.NoError(t, batch.SetRollbackOriginBound(dst, origin, installed))
	require.NoError(t, batch.Rollback(context.Background()))
	_, err = fs.Stat(dst)
	require.True(t, os.IsNotExist(err))
	payload, err := afero.ReadFile(fs, origin)
	require.NoError(t, err)
	require.Equal(t, "owned result", string(payload))
}

type replacementFaultFS struct {
	afero.Fs
	lstat    func(string) (os.FileInfo, bool, error)
	rename   func(string, string) error
	open     func(string) (afero.File, error)
	openFile func(string, int, os.FileMode) (afero.File, error)
}

func (f *replacementFaultFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.lstat != nil {
		return f.lstat(name)
	}
	if ls, ok := f.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}
func (f *replacementFaultFS) Rename(oldname, newname string) error {
	if f.rename != nil {
		return f.rename(oldname, newname)
	}
	return f.Fs.Rename(oldname, newname)
}
func (f *replacementFaultFS) Open(name string) (afero.File, error) {
	if f.open != nil {
		return f.open(name)
	}
	return f.Fs.Open(name)
}
func (f *replacementFaultFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.openFile != nil {
		return f.openFile(name, flag, perm)
	}
	return f.Fs.OpenFile(name, flag, perm)
}

type installedFactsRecorder struct{ replacementBatchRecorder }

func (r *installedFactsRecorder) ConfirmReplacementInstalled(context.Context, string, string, string, models.ReplacementBackupFacts) error {
	r.confirmed++
	return r.confirmErr
}

type readlinkFaultFS struct {
	*replacementFaultFS
	err error
}

func (f *readlinkFaultFS) ReadlinkIfPossible(string) (string, error) { return "", f.err }
func (f *readlinkFaultFS) SymlinkIfPossible(oldname, newname string) error {
	if linker, ok := f.Fs.(afero.Linker); ok {
		return linker.SymlinkIfPossible(oldname, newname)
	}
	return afero.ErrNoSymlink
}

func baseLstat(fs afero.Fs, name string) (os.FileInfo, bool, error) {
	if ls, ok := fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := fs.Stat(name)
	return info, false, err
}

func replacementBatchTestPathEqual(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

func cleanupReplacementBatchLocks(t *testing.T, batch *ReplacementBatch) {
	t.Helper()
	t.Cleanup(func() {
		for _, leg := range batch.legs {
			leg.release()
		}
	})
}

func requireReplacementBatchFaultObserved(t *testing.T, observed <-chan struct{}) {
	t.Helper()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-observed:
	case <-timer.C:
		t.Fatal("replacement batch fault hook did not match the cleaned destination path")
	}
}

func TestReplacementBatchRejectsInspectionAndReservationFaultsWithoutLosingDestination(t *testing.T) {
	sentinel := errors.New("filesystem fault")
	t.Run("preflight inspection", func(t *testing.T) {
		base := afero.NewMemMapFs()
		fs := &replacementFaultFS{Fs: base, lstat: func(string) (os.FileInfo, bool, error) { return nil, false, sentinel }}
		batch, err := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		require.NoError(t, err)
		require.ErrorIs(t, batch.Preflight([]string{"/dest"}), sentinel)
	})
	t.Run("busy marker", func(t *testing.T) {
		base := afero.NewMemMapFs()
		destination := string(os.PathSeparator) + "unused" + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "dest"
		require.NoError(t, afero.WriteFile(base, filepath.Clean(destination), []byte("old"), 0o644))
		observed := make(chan struct{}, 1)
		fs := &replacementFaultFS{Fs: base, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if replacementBatchTestPathEqual(name, fsutil.ReplacementBusyPath(destination)) {
				observed <- struct{}{}
				return nil, sentinel
			}
			return base.OpenFile(name, flag, perm)
		}}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), destination, true)
		requireReplacementBatchFaultObserved(t, observed)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "old", string(mustReadReplacementBatch(t, base, filepath.Clean(destination))))
	})
	t.Run("reclassification inspection", func(t *testing.T) {
		base := afero.NewMemMapFs()
		destination := string(os.PathSeparator) + "unused" + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "dest"
		require.NoError(t, afero.WriteFile(base, filepath.Clean(destination), []byte("old"), 0o644))
		calls := 0
		observed := make(chan struct{}, 1)
		fs := &replacementFaultFS{Fs: base}
		fs.lstat = func(name string) (os.FileInfo, bool, error) {
			if replacementBatchTestPathEqual(name, destination) {
				calls++
				if calls == 2 {
					observed <- struct{}{}
					return nil, false, sentinel
				}
			}
			return baseLstat(base, name)
		}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), destination, true)
		requireReplacementBatchFaultObserved(t, observed)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "old", string(mustReadReplacementBatch(t, base, filepath.Clean(destination))))
	})
	t.Run("destination changes to directory", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("old"), 0o644))
		calls := 0
		fs := &replacementFaultFS{Fs: base}
		fs.lstat = func(name string) (os.FileInfo, bool, error) {
			if replacementBatchTestPathEqual(name, "/dest") {
				calls++
				if calls == 2 {
					require.NoError(t, base.Remove(name))
					require.NoError(t, base.Mkdir(name, 0o755))
				}
			}
			return baseLstat(base, name)
		}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), "/dest", true)
		require.ErrorContains(t, err, "not a regular file")
		info, statErr := base.Stat("/dest")
		require.NoError(t, statErr)
		require.True(t, info.IsDir())
	})
	t.Run("backup reservation create", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("old"), 0o644))
		fs := &replacementFaultFS{Fs: base, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if strings.Contains(name, ".dlbak.") {
				return nil, sentinel
			}
			return base.OpenFile(name, flag, perm)
		}}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), "/dest", true)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "old", string(mustReadReplacementBatch(t, base, "/dest")))
	})
	t.Run("backup reservation identity", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("old"), 0o644))
		fs := &replacementFaultFS{Fs: base}
		fs.lstat = func(name string) (os.FileInfo, bool, error) {
			info, used, err := baseLstat(base, name)
			if strings.Contains(name, ".dlbak.") && err == nil {
				return nil, used, sentinel
			}
			return info, used, err
		}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), "/dest", true)
		require.ErrorContains(t, err, "claim staged replacement backup")
		require.Equal(t, "old", string(mustReadReplacementBatch(t, base, "/dest")))
	})
	t.Run("reserved handoff", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("old"), 0o644))
		fs := &replacementFaultFS{Fs: base, rename: func(string, string) error { return sentinel }}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), "/dest", true)
		require.ErrorIs(t, err, sentinel)
		require.Equal(t, "old", string(mustReadReplacementBatch(t, base, "/dest")))
	})
}

func TestReplacementBatchRetainsRecoveryObjectsWhenJournalOrRestoreFails(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/dest", []byte("old"), 0o644))
	sentinel := errors.New("restore refused")
	failRestore := false
	fs := &replacementFaultFS{Fs: base}
	fs.rename = func(oldname, newname string) error {
		if failRestore && strings.Contains(oldname, ".dlbak.") && replacementBatchTestPathEqual(newname, "/dest") {
			return sentinel
		}
		return base.Rename(oldname, newname)
	}
	rec := &replacementBatchRecorder{recordErr: errors.New("journal unavailable")}
	batch, _ := NewReplacementBatch(fs, "op", rec)
	failRestore = true
	_, err := batch.BeforePublish(t.Context(), "/dest", true)
	require.ErrorContains(t, err, "backup retained")
	require.ErrorIs(t, err, rec.recordErr)
	_, statErr := base.Stat("/dest")
	require.True(t, os.IsNotExist(statErr))
}

func TestReplacementBatchObservesPartialPublishOnlyOnce(t *testing.T) {
	fs := afero.NewMemMapFs()
	batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
	batch.ObservePublishResult("/unknown")
	_, err := batch.BeforePublish(t.Context(), "/created", false)
	require.NoError(t, err)
	batch.ObservePublishResult("/created")
	require.NoError(t, afero.WriteFile(fs, "/created", []byte("partial"), 0o644))
	batch.ObservePublishResult("/created")
	batch.ObservePublishResult("/created")
	require.NoError(t, batch.Rollback(t.Context()))
	_, err = fs.Stat("/created")
	require.True(t, os.IsNotExist(err))
}

func TestReplacementBatchInstalledFactsFailureLeavesJournalActionable(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/dest", []byte("old"), 0o644))
	failInspect := false
	inspectCalls := 0
	sentinel := errors.New("installed output unreadable")
	fs := &replacementFaultFS{Fs: base}
	fs.lstat = func(name string) (os.FileInfo, bool, error) {
		if failInspect && replacementBatchTestPathEqual(name, "/dest") {
			inspectCalls++
			if inspectCalls == 2 {
				return nil, false, sentinel
			}
		}
		return baseLstat(base, name)
	}
	rec := &installedFactsRecorder{}
	batch, _ := NewReplacementBatch(fs, "op", rec)
	_, err := batch.BeforePublish(t.Context(), "/dest", true)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(base, "/dest", []byte("new"), 0o644))
	failInspect = true
	err = batch.ConfirmPublish(t.Context(), "/dest")
	require.ErrorIs(t, err, sentinel)
	require.Zero(t, rec.confirmed)
	failInspect = false
	require.NoError(t, batch.Rollback(t.Context()))
	require.Equal(t, "old", string(mustReadReplacementBatch(t, base, "/dest")))
}

func TestReplacementBatchDirectOriginTrackingFailsClosed(t *testing.T) {
	t.Run("marker unavailable", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("new"), 0o644))
		fs := &replacementFaultFS{Fs: base, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if replacementBatchTestPathEqual(name, fsutil.ReplacementBusyPath("/dest")) {
				return nil, errors.New("marker unavailable")
			}
			return base.OpenFile(name, flag, perm)
		}}
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		require.ErrorContains(t, batch.SetRollbackOrigin("/dest", "/source"), "marker unavailable")
		require.Equal(t, "new", string(mustReadReplacementBatch(t, base, "/dest")))
	})
	t.Run("nonregular installed output", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		require.NoError(t, fs.Mkdir("/dest", 0o755))
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		require.ErrorContains(t, batch.SetRollbackOrigin("/dest", "/source"), "no regular installed output")
	})
	t.Run("armed but not installed", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		batch, _ := NewReplacementBatch(fs, "op", &replacementBatchRecorder{})
		cleanupReplacementBatchLocks(t, batch)
		_, err := batch.BeforePublish(t.Context(), "/dest", false)
		require.NoError(t, err)
		require.ErrorContains(t, batch.SetRollbackOrigin("/dest", "/source"), "no installed output")
		require.NoError(t, batch.Rollback(t.Context()))
	})
}

func TestReplacementBatchRollbackReportsMarkerAndRestoreFailures(t *testing.T) {
	t.Run("marker reacquire", func(t *testing.T) {
		base := afero.NewMemMapFs()
		fs := &replacementFaultFS{Fs: base, openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if replacementBatchTestPathEqual(name, fsutil.ReplacementBusyPath("/dest")) {
				return nil, errors.New("marker reacquire")
			}
			return base.OpenFile(name, flag, perm)
		}}
		batch := &ReplacementBatch{fs: fs, legs: []*replacementBatchLeg{{destination: "/dest"}}}
		require.ErrorContains(t, batch.Rollback(t.Context()), "marker reacquire")
	})
	t.Run("backup restore", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(base, "/backup", []byte("old"), 0o644))
		require.NoError(t, afero.WriteFile(base, "/dest", []byte("foreign"), 0o644))
		batch := &ReplacementBatch{fs: base, opID: "op", recorder: &replacementBatchRecorder{}, legs: []*replacementBatchLeg{{destination: "/dest", backup: "/backup", replaced: true}}}
		require.ErrorContains(t, batch.Rollback(t.Context()), "restore staged replacement")
		require.Equal(t, "foreign", string(mustReadReplacementBatch(t, base, "/dest")))
		require.Equal(t, "old", string(mustReadReplacementBatch(t, base, "/backup")))
	})
}

type releaseCollisionRecorder struct {
	replacementBatchRecorder
	fs afero.Fs
}

func (r *releaseCollisionRecorder) ReleaseReplacement(_ context.Context, _, _, backup string) error {
	r.released++
	if err := afero.WriteFile(r.fs, backup, []byte("foreign"), 0o644); err != nil {
		return err
	}
	return errors.New("journal release unavailable")
}

func TestReplacementBatchMarksRestorePendingWhenJournalReleaseCannotRearm(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("old"), 0o644))
	rec := &releaseCollisionRecorder{fs: fs}
	batch, err := NewReplacementBatch(fs, "op", rec)
	require.NoError(t, err)
	_, err = batch.BeforePublish(t.Context(), "/dest", true)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, "/dest", []byte("new"), 0o644))
	require.NoError(t, batch.ConfirmPublish(t.Context(), "/dest"))
	err = batch.Rollback(t.Context())
	require.ErrorContains(t, err, "journal release unavailable")
	require.Equal(t, "old", string(mustReadReplacementBatch(t, fs, "/dest")))
	leg := batch.find("/dest")
	require.Equal(t, "foreign", string(mustReadReplacementBatch(t, fs, leg.backup)))
}

func TestInstalledFactsPropagateInspectionFailure(t *testing.T) {
	sentinel := errors.New("identity inspection failed")
	fs := &replacementFaultFS{Fs: afero.NewMemMapFs(), lstat: func(string) (os.FileInfo, bool, error) {
		return nil, false, sentinel
	}}
	_, err := captureInstalledReplacementFacts(fs, "/dest")
	require.ErrorIs(t, err, sentinel)
}

func TestInstalledSymlinkFactsRequireReadableLink(t *testing.T) {
	if _, ok := interface{}(afero.NewOsFs()).(afero.Linker); !ok {
		t.Skip("symlinks unsupported")
	}
	dir := t.TempDir()
	target := dir + "/target"
	link := dir + "/link"
	require.NoError(t, os.WriteFile(target, []byte("target"), 0o644))
	require.NoError(t, os.Symlink(target, link))
	base := afero.NewOsFs()
	withoutReader := &replacementFaultFS{Fs: base}
	_, err := captureInstalledReplacementFacts(withoutReader, link)
	require.ErrorContains(t, err, "cannot read installed symlink")
	readErr := errors.New("readlink failed")
	_, err = captureInstalledReplacementFacts(&readlinkFaultFS{replacementFaultFS: &replacementFaultFS{Fs: base}, err: readErr}, link)
	require.ErrorIs(t, err, readErr)
}

func TestReplacementBatchNilRecoveryIdentityRemainsUnproven(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	source, destination := filepath.Join(dir, "source.srt"), filepath.Join(dir, "published.srt")
	require.NoError(t, afero.WriteFile(fs, source, []byte("admitted subtitle"), 0600))
	require.NoError(t, fs.Rename(source, destination))
	batch, err := NewReplacementBatch(fs, "missing-install-proof", nil)
	require.NoError(t, err)
	require.ErrorContains(t, batch.SetRollbackOriginBound(destination, source, nil), "requires a bound installed identity")
	require.NoError(t, batch.Rollback(t.Context()))
	var snapshot *models.PublicationRecovery
	require.NotPanics(t, func() { snapshot = batch.RecoverySnapshot() })
	require.True(t, snapshot.Unresolved)
	require.Contains(t, snapshot.Managed, destination)
	require.Empty(t, snapshot.Deletes)
	require.Len(t, snapshot.Moves, 1)
	move := snapshot.Moves[0]
	require.Equal(t, source, move.OriginalPath)
	require.Equal(t, destination, move.NewPath)
	require.NotNil(t, move.Proof)
	require.True(t, move.Proof.RecoveryUnproven)
	require.True(t, move.Proof.RecoveryPublication)
	require.False(t, move.Proof.IdentityPinned)
	require.False(t, move.Proof.IdentityStrong)
	require.Nil(t, move.Proof.IdentityMode)
	_, err = fs.Stat(source)
	require.True(t, os.IsNotExist(err))
	data, err := afero.ReadFile(fs, destination)
	require.NoError(t, err)
	require.Equal(t, "admitted subtitle", string(data))
}

func TestReplacementBatchBoundObserveAdoptsPublishIdentity(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "in.srt")
	dst := filepath.Join(dir, "out.srt")
	require.NoError(t, afero.WriteFile(fs, src, []byte("ours"), 0o644))
	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	replaced, err := batch.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	require.False(t, replaced, "absent destination arms as created")

	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NotNil(t, identity)
	require.NoError(t, batch.ObservePublishResultBound(dst, identity))
	require.NoError(t, batch.ConfirmPublish(context.Background(), dst))

	require.NoError(t, batch.Rollback(context.Background()))
	exists, _ := afero.Exists(fs, dst)
	assert.False(t, exists, "rollback removes the batch's own verified install")
}

func TestReplacementBatchBoundObserveSuccessorNeverInstalledNorDeleted(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "in.srt")
	dst := filepath.Join(dir, "out.srt")
	require.NoError(t, afero.WriteFile(fs, src, []byte("ours"), 0o644))
	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = batch.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)

	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, fs.Remove(dst))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign successor"), 0o644))

	oerr := batch.ObservePublishResultBound(dst, identity)
	require.Error(t, oerr)
	assert.ErrorIs(t, oerr, fsutil.ErrPublishSuccessorUnproven)
	assert.ErrorIs(t, oerr, fsutil.ErrPublishCompleted)

	require.NoError(t, batch.Rollback(context.Background()))
	got, rerr := afero.ReadFile(fs, dst)
	require.NoError(t, rerr)
	assert.Equal(t, "foreign successor", string(got))
}

func TestReplacementBatchConfirmKeepsBoundIdentityAcrossObservationGap(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "in.srt")
	dst := filepath.Join(dir, "out.srt")
	require.NoError(t, afero.WriteFile(fs, src, []byte("ours"), 0o644))
	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = batch.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)

	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, identity))
	require.NoError(t, fs.Remove(dst))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("gap window successor"), 0o644))
	require.NoError(t, batch.ConfirmPublish(context.Background(), dst))

	rerr := batch.Rollback(context.Background())
	require.Error(t, rerr, "rollback must refuse to unlink the successor the bound identity never described")
	assert.ErrorIs(t, rerr, fsutil.ErrTakeAsideForeign, "the bound unlink preserves the foreign occupant: %v", rerr)
	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr)
	assert.Equal(t, "gap window successor", string(got), "gap-window successor retained byte-intact")
}

func TestReplacementBatchBoundObserveVacantRefusedStaysUninstalled(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "in.srt")
	dst := filepath.Join(dir, "out.srt")
	require.NoError(t, afero.WriteFile(fs, src, []byte("ours"), 0o644))
	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = batch.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)

	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, fs.Remove(dst))

	obsErr := batch.ObservePublishResultBound(dst, identity)
	require.Error(t, obsErr, "a vacant name after a proven publish is refused")
	assert.True(t, errors.Is(obsErr, fsutil.ErrPublishCompleted), "the doubt class rides the refusal")
	assert.False(t, errors.Is(obsErr, fsutil.ErrPublishSuccessorUnproven), "absence is doubt, not divergence")
	require.Error(t, batch.ConfirmPublish(context.Background(), dst), "the leg stays uninstalled")
}

func TestReplacementBatchRollbackMoveBackRefusesForeignSuccessor(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "in.mp4")
	dst := filepath.Join(dir, "out.mp4")
	origin := filepath.Join(dir, "origin.mp4")
	require.NoError(t, afero.WriteFile(fs, src, []byte("ours"), 0o644))
	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = batch.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, identity))
	require.NoError(t, batch.SetRollbackOrigin(dst, origin))

	require.NoError(t, fs.Remove(dst))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("foreign successor"), 0o644))

	rerr := batch.Rollback(context.Background())
	require.Error(t, rerr, "the skipped compensation is reported, not silently ignored")
	assert.True(t, errors.Is(rerr, fsutil.ErrTakeAsideForeign) || errors.Is(rerr, fsutil.ErrPublishSuccessorUnproven) || errors.Is(rerr, fsutil.ErrPublishCompleted), "the bound move-back refusal rides the skipped compensation: %v", rerr)
	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr)
	assert.Equal(t, "foreign successor", string(got), "the successor is retained byte-intact at the destination")
	_, statErr := fs.Stat(origin)
	assert.True(t, os.IsNotExist(statErr), "no foreign bytes were relocated onto the source path")
}

func TestReplacementBatchRollbackMoveBackBindsProofToMove(t *testing.T) {
	base := afero.NewOsFs()
	dir := t.TempDir()
	src := filepath.Join(dir, "in.mp4")
	dst := filepath.Join(dir, "out.mp4")
	origin := filepath.Join(dir, "origin.mp4")
	require.NoError(t, afero.WriteFile(base, src, []byte("ours"), 0o644))
	var done bool
	fs := &hookFS{
		Fs: base,
		rename: func(oldname, newname string) error {
			if !done && filepath.Clean(oldname) == filepath.Clean(dst) {
				done = true
				if err := base.Remove(oldname); err != nil {
					return err
				}
				if err := afero.WriteFile(base, oldname, []byte("foreign in move window"), 0o644); err != nil {
					return err
				}
			}
			return base.Rename(oldname, newname)
		},
	}
	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = batch.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(base, src, dst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NoError(t, batch.ObservePublishResultBound(dst, identity))
	require.NoError(t, batch.SetRollbackOriginBound(dst, origin, identity))

	rerr := batch.Rollback(context.Background())
	require.Error(t, rerr)
	assert.ErrorIs(t, rerr, fsutil.ErrTakeAsideForeign)
	got, readErr := afero.ReadFile(base, dst)
	require.NoError(t, readErr)
	assert.Equal(t, "foreign in move window", string(got))
	_, statErr := base.Stat(origin)
	assert.True(t, os.IsNotExist(statErr), "foreign bytes were not moved onto origin")
}

func TestObservePublishResultBound_NoLeg(t *testing.T) {
	b, err := NewReplacementBatch(afero.NewMemMapFs(), "op-1", nil)
	require.NoError(t, err)
	require.NoError(t, b.ObservePublishResultBound("/never-armed.mp4", nil))
}

func TestReplacementBatchRecoveryOwnership(t *testing.T) {
	for _, kind := range []string{"owned delete", "owned move", "foreign same bytes", "uninstalled", "replaced", "absent", "weak virtual", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			fs := afero.NewOsFs()
			root := t.TempDir()
			path := filepath.Join(root, "output")
			require.NoError(t, afero.WriteFile(fs, path, []byte("bytes"), 0600))
			info, err := fs.Stat(path)
			require.NoError(t, err)
			leg := &replacementBatchLeg{destination: path, installed: true, installedID: fsutil.NewObservedBoundInstallIdentity(fs, path, info)}
			var base afero.Fs = fs
			switch kind {
			case "owned move":
				leg.rollbackOrigin = filepath.Join(root, "original")
			case "foreign same bytes":
				require.NoError(t, fs.Rename(path, path+".saved"))
				require.NoError(t, afero.WriteFile(fs, path, []byte("bytes"), 0600))
				require.NoError(t, fs.Chtimes(path, info.ModTime(), info.ModTime()))
			case "uninstalled":
				leg.installed = false
			case "replaced":
				leg.installed = false
				leg.replaced = true
			case "absent":
				require.NoError(t, fs.Remove(path))
			case "weak virtual":
				base = afero.NewMemMapFs()
				require.NoError(t, afero.WriteFile(base, path, []byte("bytes"), 0600))
				info, err = base.Stat(path)
				require.NoError(t, err)
				leg.installedID = fsutil.NewWeakBoundInstallIdentity(info)
			case "symlink":
				require.NoError(t, fs.Remove(path))
				if err := os.Symlink("source", path); err != nil {
					t.Skipf("symlink unavailable: %v", err)
				}
				info, err = os.Lstat(path)
				require.NoError(t, err)
				leg.installedID = fsutil.NewBoundInstallLinkIdentity(info, "source")
			}
			batch := &ReplacementBatch{fs: base, legs: []*replacementBatchLeg{leg}, released: []string{filepath.Join(root, "released")}}
			recovery := batch.RecoverySnapshot()
			require.Len(t, recovery.Managed, 2)
			if kind == "foreign same bytes" || kind == "uninstalled" {
				require.False(t, recovery.Unresolved)
				require.Empty(t, recovery.Deletes)
				require.Empty(t, recovery.Moves)
				return
			}
			require.True(t, recovery.Unresolved)
			if kind == "owned move" {
				require.Len(t, recovery.Moves, 1)
				require.True(t, recovery.Moves[0].Proof.IdentityStrong)
				require.NotNil(t, recovery.Moves[0].Proof.IdentityMode)
				require.Equal(t, uint32(info.Mode().Perm()), *recovery.Moves[0].Proof.IdentityMode)
			} else if kind == "replaced" {
				require.Empty(t, recovery.Deletes)
			} else {
				require.Len(t, recovery.Deletes, 1)
				if kind == "symlink" || kind == "weak virtual" {
					require.True(t, recovery.Deletes[0].RecoveryUnproven)
				}
			}
		})
	}
}
func TestReplacementBatchRecoveryReleasedUninstalled(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/out", 0755))
	batch, err := NewReplacementBatch(fs, "", nil)
	require.NoError(t, err)
	_, err = batch.BeforePublish(context.Background(), "/out/pending", false)
	require.NoError(t, err)
	require.NoError(t, batch.ReleaseUninstalled("/out/pending"))
	snapshot := batch.RecoverySnapshot()
	require.Equal(t, []string{filepath.Clean("/out/pending")}, snapshot.Managed)
	require.False(t, snapshot.Unresolved)
	require.Empty(t, snapshot.Deletes)
}

func TestReplacementBatchRecoveryFailedArm(t *testing.T) {
	for _, kind := range []string{"move", "delete", "foreign"} {
		t.Run(kind, func(t *testing.T) {
			native := afero.NewOsFs()
			path := filepath.Join(t.TempDir(), "output")
			require.NoError(t, afero.WriteFile(native, path, []byte("owned"), 0600))
			info, err := native.Stat(path)
			require.NoError(t, err)
			id := fsutil.NewObservedBoundInstallIdentity(native, path, info)
			var fs afero.Fs = &hookLstaterFS{
				hookFS: hookFS{
					Fs: native,
					openFile: func(p string, flags int, mode os.FileMode) (afero.File, error) {
						if flags&os.O_CREATE != 0 {
							return nil, os.ErrPermission
						}
						return native.OpenFile(p, flags, mode)
					},
				},
			}
			origin := path + ".original"
			if kind == "delete" {
				origin = ""
			}
			if kind == "foreign" {
				require.NoError(t, native.Rename(path, path+".saved"))
				require.NoError(t, afero.WriteFile(native, path, []byte("owned"), 0600))
				fs = native
			}
			batch, err := NewReplacementBatch(fs, "", nil)
			require.NoError(t, err)
			require.Error(t, batch.SetRollbackOriginBound(path, origin, id))
			snapshot := batch.RecoverySnapshot()
			require.Contains(t, snapshot.Managed, path)
			if kind == "foreign" {
				require.False(t, snapshot.Unresolved)
				require.Empty(t, snapshot.Moves)
				require.Empty(t, snapshot.Deletes)
			} else if kind == "move" {
				require.True(t, snapshot.Unresolved)
				require.Len(t, snapshot.Moves, 1)
				require.True(t, snapshot.Moves[0].Proof.IdentityStrong)
			} else {
				require.True(t, snapshot.Unresolved)
				require.Len(t, snapshot.Deletes, 1)
				require.True(t, snapshot.Deletes[0].IdentityStrong)
			}
		})
	}
}

func TestSetRollbackOriginBoundRequiresBoundIdentity(t *testing.T) {
	batch, err := NewReplacementBatch(afero.NewMemMapFs(), "op", nil)
	require.NoError(t, err)
	defer func() { _ = batch }()
	require.ErrorContains(t, batch.SetRollbackOriginBound("/dest.mkv", "/origin.mkv", nil),
		"requires a bound installed identity")
}

func TestSetRollbackOriginBoundRefusesWhenInstallUnobservable(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	other := filepath.Join(dir, "elsewhere.mkv")
	otherOut := filepath.Join(dir, "installed.mkv")
	require.NoError(t, afero.WriteFile(fs, other, []byte("ours"), 0o644))
	identity, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, other, otherOut, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NotNil(t, identity)

	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	missing := filepath.Join(dir, "never-published.mkv")
	require.ErrorContains(t, batch.SetRollbackOriginBound(missing, filepath.Join(dir, "origin.mkv"), identity),
		"no longer names its bound installed output")
}

func TestSetRollbackOriginBoundBoundLegRefusesSuccessor(t *testing.T) {
	fs := afero.NewOsFs()
	dir := t.TempDir()
	dst := filepath.Join(dir, "out.mkv")
	origin := filepath.Join(dir, "origin.mkv")
	require.NoError(t, afero.WriteFile(fs, dst, []byte("orig "), 0o644))

	batch, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	require.NoError(t, batch.SetRollbackOrigin(dst, origin))

	foreignSrc := filepath.Join(dir, "foreign-src.mkv")
	foreignDst := filepath.Join(dir, "foreign-dst.mkv")
	require.NoError(t, afero.WriteFile(fs, foreignSrc, []byte("foreign"), 0o644))
	foreignID, err := fsutil.CopyFileNoReplaceVerifiedInstall(fs, foreignSrc, foreignDst, func(string, os.FileInfo) error { return nil })
	require.NoError(t, err)
	require.NotNil(t, foreignID)

	require.ErrorContains(t, batch.SetRollbackOriginBound(dst, origin, foreignID),
		"no longer names its bound installed output")

	got, readErr := afero.ReadFile(fs, dst)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("orig "), got, "refusal retains the occupant byte-intact")
}

func TestObservedInstallIdentityNilInfo(t *testing.T) {
	assert.Nil(t, observedInstallIdentity(afero.NewMemMapFs(), "/anywhere.mkv", nil))
}

func TestReplacementBatchRollbackSoftLinkLeg(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a symlink-capable test host without elevation")
	}
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in.mp4")
	dst := filepath.Join(dir, "out.mp4")
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	b, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = b.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(src, dst))
	b.ObservePublishResult(dst)
	require.NoError(t, b.ConfirmPublish(context.Background(), dst))
	require.NoError(t, b.Rollback(context.Background()), "the soft-link leg rolls back like any installed output")
	exists, err := afero.Exists(fs, dst)
	require.NoError(t, err)
	assert.False(t, exists, "the link object is removed")
	exists, err = afero.Exists(fs, src)
	require.NoError(t, err)
	assert.True(t, exists, "the source is untouched")
}

func TestReplacementBatchRollbackSoftLinkLegRetainsForeignLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a symlink-capable test host without elevation")
	}
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in.mp4")
	dst := filepath.Join(dir, "out.mp4")
	require.NoError(t, os.WriteFile(src, []byte("v"), 0o644))
	b, err := NewReplacementBatch(fs, "op", nil)
	require.NoError(t, err)
	_, err = b.BeforePublish(context.Background(), dst, false)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(src, dst))
	b.ObservePublishResult(dst)
	require.NoError(t, b.ConfirmPublish(context.Background(), dst))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("f"), 0o644))
	require.NoError(t, os.Remove(dst))
	require.NoError(t, os.Symlink(foreign, dst), "a foreign link (different payload) replants the name")

	rerr := b.Rollback(context.Background())
	require.Error(t, rerr, "the foreign link is unprovable — the refusal is reported, not silent")
	link, lerr := os.Readlink(dst)
	require.NoError(t, lerr)
	assert.Equal(t, foreign, link, "the foreign link is retained byte-intact")
}
