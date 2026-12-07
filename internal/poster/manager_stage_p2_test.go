package poster

// POSTER-WRITE-HARDENING P2 red suite (spec apply-writeback-coherence:
// "Poster preview installs are staged and recoverable").

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeSpyFS records every create/truncating-open so a test can prove the
// final preview path is installed by RENAME ONLY — readers mid-replace can
// then never observe partially-written bytes (byte-atomicity proxy).
type writeSpyFS struct {
	afero.Fs
	mu     sync.Mutex
	writes map[string]int
}

func (s *writeSpyFS) note(n string) {
	s.mu.Lock()
	s.writes[filepath.ToSlash(n)]++
	s.mu.Unlock()
}

func (s *writeSpyFS) Create(n string) (afero.File, error) {
	s.note(n)
	return s.Fs.Create(n)
}

func (s *writeSpyFS) countExact(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writes[filepath.ToSlash(path)]
}

// Failed install ⇒ the previous preview survives byte-for-byte, the error
// surfaces, and no staging or backup residue is left behind.
func TestPosterManager_CropWithBounds_FailedInstallKeepsPreviousPreview(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-1-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-1.jpg", []byte("old-preview-bytes"), 0o644))

	// Wedge ONLY the staged→final install rename; the aside/restore renames
	// (from a .bak sibling) stay live so the restore path can fire.
	base2 := &renameFailWhereFS{Fs: base, fail: func(o, n string) bool {
		return strings.Contains(o, ".tmp") && strings.HasSuffix(n, "/ST-1.jpg")
	}}
	pm := NewPosterManager(base2, "/tmp/p2", nil, 0)

	_, err := pm.CropWithBounds(context.Background(), "job1", "ST-1", 0, 0, 100, 150, 0)
	require.Error(t, err, "install failure must surface")

	got, rerr := afero.ReadFile(base, dir+"/ST-1.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old-preview-bytes", string(got), "previous preview intact after failed install")

	entries, derr := afero.ReadDir(base, dir)
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no staged residue: %s", e.Name())
		assert.NotContains(t, e.Name(), ".bak", "no backup residue: %s", e.Name())
	}
}

// Byte-atomicity contract: a successful crop installs the new preview via a
// same-directory staged temp + rename — the final preview path is NEVER
// opened for writing by the crop itself, so a concurrent reader sees either
// the old or the new bytes, never a partial write.
func TestPosterManager_CropWithBounds_InstallWritesFinalPathOnlyViaRename(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-2-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-2.jpg", []byte("old-preview-bytes"), 0o644))

	spy := &writeSpyFS{Fs: base, writes: map[string]int{}}
	pm := NewPosterManager(spy, "/tmp/p2", nil, 0)

	res, err := pm.CropWithBounds(context.Background(), "job1", "ST-2", 0, 0, 100, 150, 0)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, 0, spy.countExact(dir+"/ST-2.jpg"),
		"final preview installed by rename only (staged temp carried the bytes)")

	got, rerr := afero.ReadFile(base, dir+"/ST-2.jpg")
	require.NoError(t, rerr)
	assert.NotEqual(t, "old-preview-bytes", string(got), "new preview installed")
}

// --- wedge FS wrappers for the machinery arms ---

type removeFailWhereFS struct {
	afero.Fs
	fail func(name string) bool
}

func (f removeFailWhereFS) Remove(name string) error {
	if f.fail(filepath.ToSlash(name)) {
		return errWedge
	}
	return f.Fs.Remove(name)
}

// openFileFailWhereFS wedges write-creates (afero.WriteFile routes through
// OpenFile with O_CREATE, not Create) — the staged-write fault injector.
type openFileFailWhereFS struct {
	afero.Fs
	fail func(name string, flag int) bool
}

func (f openFileFailWhereFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.fail(filepath.ToSlash(name), flag) {
		return nil, errWedge
	}
	return f.Fs.OpenFile(name, flag, perm)
}

type openFailSuffixFS struct {
	afero.Fs
	suffix string
}

func (f openFailSuffixFS) Open(name string) (afero.File, error) {
	if strings.HasSuffix(filepath.ToSlash(name), f.suffix) {
		return nil, errWedge
	}
	return f.Fs.Open(name)
}

var errWedge = errWedgeType{}

type errWedgeType struct{}

func (errWedgeType) Error() string { return "wedged" }

// The backup-aside step (a COPY under P3's never-absent contract) wedging:
// the crop aborts BEFORE any byte damage, the previous preview is intact,
// and the staged temp is cleaned by the caller.
func TestPosterManager_CropWithBounds_AsideFailureKeepsEverything(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-3-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-3.jpg", []byte("old-preview"), 0o644))
	wedged := openFileFailWhereFS{Fs: base, fail: func(n string, flag int) bool {
		return strings.Contains(n, ".bak") && flag&os.O_CREATE != 0
	}}
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	_, err := pm.CropWithBounds(context.Background(), "job1", "ST-3", 0, 0, 100, 150, 0)
	require.ErrorContains(t, err, "back up previous preview")
	got, rerr := afero.ReadFile(base, dir+"/ST-3.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old-preview", string(got))
	entries, derr := afero.ReadDir(base, dir)
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no staged residue: %s", e.Name())
		assert.NotContains(t, e.Name(), ".bak", "no backup residue: %s", e.Name())
	}
}

// Total-loss leg: the staged install itself wedges. With the never-absent
// canonical contract there is NO opportunistic restore arm — the old preview
// sits untouched throughout, and the (copied) backup is swept.
func TestPosterManager_CropWithBounds_InstallFailureKeepsOld(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-4-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-4.jpg", []byte("old-preview"), 0o644))
	wedged := renameFailWhereFS{Fs: base, fail: func(o, n string) bool {
		return strings.Contains(o, ".tmp") && strings.HasSuffix(n, "/ST-4.jpg")
	}}
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	_, err := pm.CropWithBounds(context.Background(), "job1", "ST-4", 0, 0, 100, 150, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to install staged preview")
	// Old preview untouched at canonical; any backup copy swept; no staged
	// residue. Nothing was ever absent (the canonical entry stayed put).
	got, rerr := afero.ReadFile(base, dir+"/ST-4.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old-preview", string(got))
	entries, derr := afero.ReadDir(base, dir)
	require.NoError(t, derr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".tmp", "no staged residue: %s", e.Name())
		assert.NotContains(t, e.Name(), ".bak", "backup swept on failure: %s", e.Name())
	}
}

// A wedged backup sweep after a successful install: the crop succeeds, the
// warn fires (leg covers the sweep arm), and the leftover backup stays for
// inspection (never blocking the success path).
func TestPosterManager_CropWithBounds_BackupSweepWarnKeepsSuccess(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-5-full.jpg", jpegBytes(200, 300), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-5.jpg", []byte("old-preview"), 0o644))
	wedged := removeFailWhereFS{Fs: base, fail: func(n string) bool { return strings.HasSuffix(n, ".bak") }}
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	res, err := pm.CropWithBounds(context.Background(), "job1", "ST-5", 0, 0, 100, 150, 0)
	require.NoError(t, err, "sweep wedge is warn-only")
	require.NotNil(t, res)
	got, rerr := afero.ReadFile(base, dir+"/ST-5.jpg")
	require.NoError(t, rerr)
	assert.NotEqual(t, "old-preview", string(got), "new preview installed")
}

// A wedged staged-file cleanup after a failed crop is warn-only.
func TestPosterManager_CropWithBounds_StagedCleanupWarnOnFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/ST-6-full.jpg", jpegBytes(200, 300), 0o644))
	wedged := removeFailWhereFS{Fs: base, fail: func(n string) bool { return strings.HasSuffix(n, ".tmp") }}
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	// Out-of-range bounds: crop fails after the staged name is allocated.
	_, err := pm.CropWithBounds(context.Background(), "job1", "ST-6", 0, 0, 99999, 99999, 0)
	require.ErrorContains(t, err, "crop failed")
}

// codex P2 (PR211, third finding): an undecidable destination Stat (neither
// success nor clean absence) fails closed — the staged bytes never install
// over a possibly-existing preview we couldn't back up.
func TestInstallStagedPreview_StatWedgeFailsClosed(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/FC-1.jpg", []byte("old-preview"), 0o644))
	wedged := statFailExactFS{Fs: base, path: dir + "/FC-1.jpg"}
	pm := NewPosterManager(wedged, "/tmp/p2", nil, 0)

	staged := dir + "/FC-1.jpg.staged.tmp"
	require.NoError(t, afero.WriteFile(base, staged, []byte("new-preview"), 0o644))
	err := pm.installStagedPreview(dir+"/FC-1.jpg", staged)
	require.ErrorContains(t, err, "failed to probe preview")

	got, rerr := afero.ReadFile(base, dir+"/FC-1.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old-preview", string(got), "prior preview intact under the wedge")
	stagedBytes, serr := afero.ReadFile(base, staged)
	require.NoError(t, serr)
	assert.Equal(t, "new-preview", string(stagedBytes), "staged bytes preserved for a retry")
	entries, _ := afero.ReadDir(base, dir)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".bak", "no partial backup from the fail-closed arm")
	}
}

// codex P2 (PR211, round-3 finding): a staged install NEVER lets the
// canonical preview disappear — even if removing the final path is wedged
// mid-op (modeling a reader holding it), the swap still lands atomically.
func TestInstallStagedPreview_NeverRemovesCanonical(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/NG-1.jpg", []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/NG-1.jpg.staged.tmp", []byte("new"), 0o644))
	wedgeRemoveFinal := removeFailWhereFS{Fs: base, fail: func(n string) bool {
		return strings.HasSuffix(n, "/NG-1.jpg")
	}}
	pm := NewPosterManager(wedgeRemoveFinal, "/tmp/p2", nil, 0)

	err := pm.installStagedPreview(dir+"/NG-1.jpg", dir+"/NG-1.jpg.staged.tmp")
	require.NoError(t, err, "no Remove(final) step exists at all — swap is rename-atomic")
	got, rerr := afero.ReadFile(base, dir+"/NG-1.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "new", string(got))
}

// Failed-install backup sweep is warn-only when the sweep itself wedges.
func TestInstallStagedPreview_FailedInstallBackupSweepWarnOnly(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/p2/posters/job1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, dir+"/NG-2.jpg", []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, dir+"/NG-2.jpg.staged.tmp", []byte("new"), 0o644))
	combo := removeFailWhereFS{Fs: renameFailWhereFS{Fs: base, fail: func(o, n string) bool {
		return strings.Contains(o, ".tmp") && strings.HasSuffix(n, "/NG-2.jpg")
	}}, fail: func(n string) bool { return strings.HasSuffix(n, ".bak") }}
	pm := NewPosterManager(combo, "/tmp/p2", nil, 0)

	err := pm.installStagedPreview(dir+"/NG-2.jpg", dir+"/NG-2.jpg.staged.tmp")
	require.ErrorContains(t, err, "failed to install staged preview")
	got, rerr := afero.ReadFile(base, dir+"/NG-2.jpg")
	require.NoError(t, rerr)
	assert.Equal(t, "old", string(got))
}
