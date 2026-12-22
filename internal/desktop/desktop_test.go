package desktop

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

func setEnvKeys(t *testing.T, keys []string, val string) {
	t.Helper()
	for _, k := range keys {
		t.Setenv(k, val)
	}
}

var (
	configDirEnvKeys = []string{"HOME", "XDG_CONFIG_HOME", "AppData", "LOCALAPPDATA", "USERPROFILE"}
	portableEnvKeys  = []string{"JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_DATA_DIR", "JAVINIZER_TEMP_DIR", "JAVINIZER_R18DEV_DUMP_PATH"}
)

func TestUserDataDirAndDefaultConfigPath(t *testing.T) {
	t.Run("creates dir and resolves config path", func(t *testing.T) {
		setEnvKeys(t, configDirEnvKeys, t.TempDir())
		dir, err := UserDataDir()
		require.NoError(t, err)
		info, err := os.Stat(dir)
		require.NoError(t, err)
		require.True(t, info.IsDir())
		assert.Equal(t, filepath.Join(dir, "config.yaml"), DefaultConfigPath())
	})

	t.Run("home fallback when config dir fails", func(t *testing.T) {
		origCfg, origHome := userConfigDirFn, userHomeDirFn
		t.Cleanup(func() { userConfigDirFn, userHomeDirFn = origCfg, origHome })
		tmp := t.TempDir()
		userConfigDirFn = func() (string, error) { return "", fmt.Errorf("no config dir") }
		userHomeDirFn = func() (string, error) { return tmp, nil }
		dir, err := UserDataDir()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(tmp, ".javinizer", appDataDirName), dir)
	})

	t.Run("unset env vars fallback gracefully", func(t *testing.T) {
		setEnvKeys(t, configDirEnvKeys, "")
		setEnvKeys(t, portableEnvKeys, "")
		if dir, err := UserDataDir(); err == nil {
			assert.NotEmpty(t, dir)
		}
		assert.NotEmpty(t, DefaultConfigPath())
		_ = SetupPortableEnv()
	})

	t.Run("mkdir failure under regular file blocker", func(t *testing.T) {
		blocker, err := os.CreateTemp(t.TempDir(), "blocker")
		require.NoError(t, err)
		defer func() { _ = blocker.Close() }()
		setEnvKeys(t, configDirEnvKeys, blocker.Name())
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(blocker.Name(), "sub"))
		setEnvKeys(t, portableEnvKeys, "")
		_, err = UserDataDir()
		require.Error(t, err)
		require.Error(t, SetupPortableEnv())
	})
}

func TestSetupPortableEnv(t *testing.T) {
	t.Run("sets defaults when absent", func(t *testing.T) {
		setEnvKeys(t, configDirEnvKeys, t.TempDir())
		setEnvKeys(t, portableEnvKeys, "")
		require.NoError(t, SetupPortableEnv())
		dir, err := UserDataDir()
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dir, "data", "javinizer.db"), os.Getenv("JAVINIZER_DB"))
		assert.Equal(t, filepath.Join(dir, "data", "logs"), os.Getenv("JAVINIZER_LOG_DIR"))
		assert.Equal(t, filepath.Join(dir, "data"), os.Getenv("JAVINIZER_DATA_DIR"))
		assert.Equal(t, filepath.Join(dir, "data", "temp"), os.Getenv("JAVINIZER_TEMP_DIR"))
		assert.Equal(t, filepath.Join(dir, "data", "r18dev", "r18dev_dump.db"), os.Getenv("JAVINIZER_R18DEV_DUMP_PATH"))
	})

	t.Run("preserves existing env", func(t *testing.T) {
		setEnvKeys(t, configDirEnvKeys, t.TempDir())
		want := map[string]string{
			"JAVINIZER_DB": "/custom/db.sqlite", "JAVINIZER_LOG_DIR": "/custom/logs",
			"JAVINIZER_DATA_DIR": "/custom/data", "JAVINIZER_TEMP_DIR": "/custom/temp",
			"JAVINIZER_R18DEV_DUMP_PATH": "/custom/r18dev_dump.db",
		}
		for k, v := range want {
			t.Setenv(k, v)
		}
		require.NoError(t, SetupPortableEnv())
		for k, v := range want {
			assert.Equal(t, v, os.Getenv(k))
		}
	})

	t.Run("fails when data dir blocked by file", func(t *testing.T) {
		setEnvKeys(t, configDirEnvKeys, t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", "")
		setEnvKeys(t, portableEnvKeys, "")
		dir, err := UserDataDir()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "data"), []byte("blocker"), 0o644))
		require.Error(t, SetupPortableEnv())
	})
}

func TestDesktopModeAndWSOrigin(t *testing.T) {
	assert.False(t, IsDesktopBuild())
	cases := []struct {
		origin string
		want   bool
	}{
		{"", true}, {"wails://wails.localhost", true}, {"http://wails.localhost", true},
		{"https://wails.localhost", true}, {"http://localhost:5173", true}, {"http://127.0.0.1:8080", true},
		{"http://[::1]:8080", true}, {"https://evil.example.com", false}, {"://not-a-url", false},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		assert.Equal(t, tc.want, checkDesktopWSOrigin(req), "origin=%q", tc.origin)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Origin", "wails://wails.localhost")
	assert.True(t, desktopWSUpgrader().CheckOrigin(req))
}
