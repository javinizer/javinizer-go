package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCovSave_AcquireLockError(t *testing.T) {
	cs := NewConfigStorage(afero.NewMemMapFs(), errLockFactory)
	err := cs.Save(DefaultConfig(nil, nil), "/cfg/c.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lock boom")
}

func TestCovSave_AtomicReplaceError(t *testing.T) {
	base := afero.NewMemMapFs()
	cs := NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory)
	cfg := DefaultConfig(nil, nil)
	cfg.Server.Port = 19090
	err := cs.Save(cfg, "/cfg/c.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write config file")
}

func TestCovSave_ReadErrorNonNotExistFallback(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	cs := NewConfigStorage(&hookFS{Fs: base, onOpen: func(string) (afero.File, error) { return nil, errors.New("read boom") }}, noopLockFactory)
	cfg := DefaultConfig(nil, nil)
	cfg.Server.Port = 17777
	err := cs.Save(cfg, "/cfg/c.yaml")
	require.NoError(t, err)
	got, err := afero.ReadFile(base, "/cfg/c.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(got), "17777")
}

func TestCovAtomicReplace_OpenFileError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	cs := NewConfigStorage(&hookFS{Fs: base, onOpenFile: func(string, int, os.FileMode) (afero.File, error) { return nil, errors.New("openfile boom") }}, noopLockFactory)
	err := cs.atomicReplace("/cfg/c.yaml", []byte("x"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to create temp config file")
}

func TestCovAtomicReplace_WriteError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	cs := NewConfigStorage(newFailFileFS(base, errors.New("write boom"), nil, nil), noopLockFactory)
	err := cs.atomicReplace("/cfg/c.yaml", []byte("x"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write temp config file")
}

func TestCovAtomicReplace_SyncError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	cs := NewConfigStorage(newFailFileFS(base, nil, errors.New("sync boom"), nil), noopLockFactory)
	err := cs.atomicReplace("/cfg/c.yaml", []byte("x"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to sync temp config file")
}

func TestCovAtomicReplace_RenameError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	cs := NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory)
	err := cs.atomicReplace("/cfg/c.yaml", []byte("x"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to atomically replace config file")
}

func TestCovReplaceFile_RenameErrorPreservesDestination(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/dest.yaml", []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/tmp.yaml", []byte("new"), 0o644))
	fs, renameCount := newCountingFS(base, -1, 0)
	cs := NewConfigStorage(fs, noopLockFactory)
	err := cs.replaceFile("/dest.yaml", "/tmp.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to atomically replace config file")
	assert.Contains(t, err.Error(), "rename boom")
	assert.Equal(t, 1, *renameCount, "a failed rename must not move the destination to a backup")
	got, readErr := afero.ReadFile(base, "/dest.yaml")
	require.NoError(t, readErr)
	assert.Equal(t, "old", string(got))
	pending, readErr := afero.ReadFile(base, "/tmp.yaml")
	require.NoError(t, readErr)
	assert.Equal(t, "new", string(pending))
}

func TestCovReplaceFile_MissingTempPreservesDestination(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/dest.yaml", []byte("old"), 0o644))
	fs, renameCount := newCountingFS(base, -1, 1)
	cs := NewConfigStorage(fs, noopLockFactory)
	err := cs.replaceFile("/dest.yaml", "/missing-tmp.yaml")
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist)
	assert.Contains(t, err.Error(), "failed to atomically replace config file")
	assert.Equal(t, 1, *renameCount, "failure must not require rollback")
	got, readErr := afero.ReadFile(base, "/dest.yaml")
	require.NoError(t, readErr)
	assert.Equal(t, "old", string(got))
}

func TestCovReplaceFile_DoesNotNeedDestinationStat(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/dest.yaml", []byte("old"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/tmp.yaml", []byte("new"), 0o644))
	cs := NewConfigStorage(newStatErrFS(base, errors.New("stat boom")), noopLockFactory)
	require.NoError(t, cs.replaceFile("/dest.yaml", "/tmp.yaml"))
	got, err := afero.ReadFile(base, "/dest.yaml")
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
}

func TestCovUpdate_LockAcquireError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix directory permissions")
	}
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(dir, 0o755))
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	err := Update(filepath.Join(dir, "c.yaml"), func(c *Config) { c.Server.Port = 1 })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to acquire config lock")
}

func TestCovUpdate_LoadLockedError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
	require.NoError(t, os.Chmod(path, 0o000))
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	err := Update(path, func(c *Config) { c.Server.Port = 1 })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read config file")
}

func TestCovLoadLocked_ReadError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
	require.NoError(t, os.Chmod(path, 0o000))
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	_, err := loadLocked(path)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read config file")
}

func TestCovLoadLocked_MissingFileReturnsDefaults(t *testing.T) {
	cfg, err := loadLocked(filepath.Join(t.TempDir(), "missing.yaml"))
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Equal(t, CurrentConfigVersion, cfg.ConfigVersion)
}

func TestCovWriteLocked_MalformedExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte("server: ["), 0o644))
	cfg := DefaultConfig(nil, nil)
	cfg.Server.Port = 12345
	require.NoError(t, writeLocked(path, cfg))
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(got), "12345")
}

func TestCovWriteLocked_UnreadableExisting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file permissions")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	require.NoError(t, os.WriteFile(path, []byte("server:\n  port: 1\n"), 0o644))
	require.NoError(t, os.Chmod(path, 0o000))
	t.Cleanup(func() { _ = os.Chmod(path, 0o644) })
	cfg := DefaultConfig(nil, nil)
	err := writeLocked(path, cfg)
	require.NoError(t, err)
}

func TestCovWriteLocked_AtomicReplaceError(t *testing.T) {
	cfg := DefaultConfig(nil, nil)
	err := writeLocked(filepath.Join(t.TempDir(), "nodir", "c.yaml"), cfg)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to write config file")
}

func TestCovWriteLocked_NoOpWhenUnchanged(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.yaml")
	cfg := DefaultConfig(nil, nil)
	cfg.Server.Port = 2222
	require.NoError(t, writeLocked(path, cfg))
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, writeLocked(path, cfg))
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(before), string(after))
}

func TestCovLoadOrCreate_StatError(t *testing.T) {
	cs := NewConfigStorage(newStatErrFS(afero.NewMemMapFs(), errors.New("stat boom")), noopLockFactory)
	_, err := cs.LoadOrCreate("/cfg/c.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to stat config file")
}

func TestCovLoadOrCreate_MigrationSaveError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("server:\n  port: 8088\n"), 0o644))
	cs := NewConfigStorage(newCountingOpenRenameFS(base, -1, 0), noopLockFactory)
	_, err := cs.LoadOrCreate("/cfg/c.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to save migrated config")
}

func TestCovLoadOrCreate_MigrationReloadError(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", []byte("server:\n  port: 8088\n"), 0o644))
	cs := NewConfigStorage(newCountingOpenRenameFS(base, 3, -1), noopLockFactory)
	_, err := cs.LoadOrCreate("/cfg/c.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to re-load migrated config")
}

func TestCovLoadOrCreate_PostMigrationSaveSparseError(t *testing.T) {
	base := afero.NewMemMapFs()
	seedCfg := DefaultConfig(nil, nil)
	seedCfg.Logging.Output = ""
	doc, err := configToYAMLDocument(seedCfg)
	require.NoError(t, err)
	seed, err := encodeYAMLDocument(doc)
	require.NoError(t, err)
	require.NoError(t, base.MkdirAll("/cfg", DirPerm))
	require.NoError(t, afero.WriteFile(base, "/cfg/c.yaml", seed, 0o644))

	cs := NewConfigStorage(base, errLockFactory)
	_, err = cs.LoadOrCreate("/cfg/c.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to save migrated config")
	assert.Contains(t, err.Error(), "lock boom")
}

func TestCovSyncDir_SyncError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires /dev/null")
	}
	if _, err := os.Stat("/dev/null"); err != nil {
		t.Skip("/dev/null unavailable")
	}
	err := syncDir("/dev/null")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to sync directory")
}

func TestCovParseConfigLockMetadata_EmptyPart(t *testing.T) {
	pid, ts, ok := parseConfigLockMetadata("pid=123,,time=456")
	require.True(t, ok)
	assert.Equal(t, 123, pid)
	assert.Equal(t, int64(456), ts)

	_, _, ok = parseConfigLockMetadata("=,=")
	assert.False(t, ok)
}
