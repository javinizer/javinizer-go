package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func mustParseYAMLDoc(t *testing.T, data string) *yaml.Node {
	t.Helper()
	doc, err := parseYAMLDocument([]byte(data))
	require.NoError(t, err)
	return doc
}

func TestConfigLockParsingAndReaping(t *testing.T) {
	now := time.Now()

	pid, ts, ok := parseConfigLockMetadata("pid=123,time=456")
	require.True(t, ok)
	assert.Equal(t, 123, pid)
	assert.Equal(t, int64(456), ts)

	_, _, ok = parseConfigLockMetadata("pid=oops,time=456")
	assert.False(t, ok)
	_, _, ok = parseConfigLockMetadata("pid=123,time=oops")
	assert.False(t, ok)
	_, _, ok = parseConfigLockMetadata("pid=123")
	assert.False(t, ok)

	assert.False(t, isProcessAlive(0))
	assert.False(t, isProcessAlive(-10))

	staleModTime := now.Add(-configLockStaleAge - time.Second)
	freshModTime := now.Add(-configLockStaleAge / 2)

	// Corrupt content: reclaim only if mtime is stale.
	assert.True(t, shouldReapConfigLock([]byte("bad metadata"), staleModTime, now))
	assert.False(t, shouldReapConfigLock([]byte("bad metadata"), freshModTime, now))

	freshToken := "pid=1,time=" + strconvI64(now.UnixNano())
	assert.False(t, shouldReapConfigLock([]byte(freshToken), staleModTime, now), "fresh token time should not be reaped")

	staleCurrentPID := "pid=" + strconvI(os.Getpid()) + ",time=" + strconvI64(now.Add(-configLockStaleAge-time.Second).UnixNano())
	if runtime.GOOS == "windows" {
		assert.False(t, shouldReapConfigLock([]byte(staleCurrentPID), staleModTime, now))
	} else {
		assert.False(t, shouldReapConfigLock([]byte(staleCurrentPID), staleModTime, now), "stale lock from current live process should not be reaped")
	}

	staleDeadPID := "pid=999999,time=" + strconvI64(now.Add(-configLockStaleAge-time.Second).UnixNano())
	assert.True(t, shouldReapConfigLock([]byte(staleDeadPID), staleModTime, now), "stale lock from dead PID should be reaped")
}

func TestSyncAndAtomicReplaceFile(t *testing.T) {
	t.Run("syncDir handles existing and missing directories", func(t *testing.T) {
		require.NoError(t, syncDir(t.TempDir()))
		err := syncDir(filepath.Join(t.TempDir(), "missing"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to open directory for sync")
	})

	t.Run("atomicReplace writes data and reports temp file create errors", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.yaml")
		require.NoError(t, defaultStorage().atomicReplace(path, []byte("hello")))

		got, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "hello", string(got))

		err = defaultStorage().atomicReplace(filepath.Join(dir, "missing", "config.yaml"), []byte("x"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create temp config file")
	})
}

func TestSaveAndLoadOrCreateBranches(t *testing.T) {
	t.Run("Save handles malformed existing YAML and no-op writes", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(path, []byte("server: ["), 0o644))

		cfg := DefaultConfig(nil, nil)
		cfg.Server.Port = 18080
		require.NoError(t, Save(cfg, path))

		loaded, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, 18080, loaded.Server.Port)

		before, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, Save(cfg, path))
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after))
	})

	t.Run("LoadOrCreate wraps save default errors", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not enforce Unix-style directory permissions")
		}
		dir := filepath.Join(t.TempDir(), "readonly")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		_, err := LoadOrCreate(filepath.Join(dir, "config.yaml"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to save default config")
	})

	t.Run("LoadOrCreate wraps migration errors", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not enforce Unix-style directory permissions")
		}
		dir := filepath.Join(t.TempDir(), "readonly")
		require.NoError(t, os.MkdirAll(dir, 0o755))
		path := filepath.Join(dir, "config.yaml")
		legacy := "server:\n  port: 8088\n"
		require.NoError(t, os.WriteFile(path, []byte(legacy), 0o644))
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

		_, err := LoadOrCreate(path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "migration failed")
	})

	t.Run("LoadOrCreate applies init defaults env only on first create", func(t *testing.T) {
		t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
		t.Setenv("JAVINIZER_INIT_ALLOWED_DIRECTORIES", "/media")
		t.Setenv("JAVINIZER_INIT_ALLOWED_ORIGINS", "http://example.com,https://app.example.com")

		path := filepath.Join(t.TempDir(), "config.yaml")
		cfg, err := LoadOrCreate(path)
		require.NoError(t, err)
		assert.Equal(t, "0.0.0.0", cfg.Server.Host)
		assert.Equal(t, []string{"/media"}, cfg.API.Security.AllowedDirectories)
		assert.Equal(t, []string{"http://example.com", "https://app.example.com"}, cfg.API.Security.AllowedOrigins)

		reloaded, err := Load(path)
		require.NoError(t, err)
		assert.Equal(t, "0.0.0.0", reloaded.Server.Host)
		assert.Equal(t, []string{"/media"}, reloaded.API.Security.AllowedDirectories)
		assert.Equal(t, []string{"http://example.com", "https://app.example.com"}, reloaded.API.Security.AllowedOrigins)
	})

	t.Run("LoadOrCreate does not override existing config with init defaults env", func(t *testing.T) {
		t.Setenv("JAVINIZER_INIT_SERVER_HOST", "0.0.0.0")
		t.Setenv("JAVINIZER_INIT_ALLOWED_DIRECTORIES", "/media")

		path := filepath.Join(t.TempDir(), "config.yaml")
		existing := DefaultConfig(nil, nil)
		existing.Server.Host = "127.0.0.1"
		existing.API.Security.AllowedDirectories = []string{"/existing"}
		require.NoError(t, Save(existing, path))

		cfg, err := LoadOrCreate(path)
		require.NoError(t, err)
		assert.Equal(t, "127.0.0.1", cfg.Server.Host)
		assert.Equal(t, []string{"/existing"}, cfg.API.Security.AllowedDirectories)
	})
}

func strconvI(v int) string {
	return strconv.Itoa(v)
}

func strconvI64(v int64) string {
	return strconv.FormatInt(v, 10)
}

func TestShouldReapConfigLock_WindowsOwnPID_Partial(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific path")
	}
	now := time.Now()
	staleTime := now.Add(-3 * time.Minute).UnixNano()
	content := []byte("pid=" + strconvI(os.Getpid()) + ",time=" + strconvI64(staleTime))
	assert.False(t, shouldReapConfigLock(content, now.Add(-3*time.Minute), now))
}

func TestShouldReapConfigLock_WindowsOtherPID_Partial(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific path")
	}
	now := time.Now()
	staleTime := now.Add(-3 * time.Minute).UnixNano()
	content := []byte("pid=999999999,time=" + strconvI64(staleTime))
	assert.True(t, shouldReapConfigLock(content, now.Add(-3*time.Minute), now))
}
