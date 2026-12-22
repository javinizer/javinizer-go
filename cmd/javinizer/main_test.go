package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	"github.com/javinizer/javinizer-go/internal/desktop"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func withExecuteFn(t *testing.T, stub func() error) {
	t.Helper()
	orig := executeFn
	executeFn = stub
	t.Cleanup(func() { executeFn = orig })
}

func withDesktopBuild(t *testing.T, on bool) {
	t.Helper()
	orig := desktop.BuildDesktop
	if on {
		desktop.BuildDesktop = "1"
	} else {
		desktop.BuildDesktop = "0"
	}
	t.Cleanup(func() { desktop.BuildDesktop = orig })
}

func withIsolatedUserDataDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("APPDATA", dir)
	return dir
}

func withArgs(t *testing.T, args ...string) {
	t.Helper()
	orig := os.Args
	os.Args = args
	t.Cleanup(func() { os.Args = orig })
}

func withOSExit(t *testing.T) *int {
	t.Helper()
	var code int
	orig := osExit
	osExit = func(c int) { code = c }
	t.Cleanup(func() { osExit = orig })
	return &code
}

var assertFailErr = errors.New("simulated execute failure")

func TestRun_AndMain(t *testing.T) {
	for _, tc := range []struct {
		name    string
		desktop bool
		args    []string
		stub    func() error
		want    int
		attach  *bool
	}{
		{"success", false, nil, func() error { return nil }, 0, nil},
		{"error", false, nil, func() error { return assertFailErr }, 1, nil},
		{"panic_recovered", false, nil, func() error { panic("boom") }, 1, nil},
		{"err_json_exit", false, nil, func() error { return scrape.ErrJSONExit }, 1, nil},
		{"regular_err", false, nil, func() error { return errors.New("regular error") }, 1, nil},
		{"desktop_with_args_attaches_console", true, []string{"javinizer", "--help"}, func() error { return nil }, 0, boolPtr(true)},
		{"desktop_no_args_skips_console", true, []string{"javinizer"}, func() error { return nil }, 0, boolPtr(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			origAttach := attachParentConsole
			attachParentConsole = func() { called = true }
			t.Cleanup(func() { attachParentConsole = origAttach })
			withExecuteFn(t, tc.stub)
			withDesktopBuild(t, tc.desktop)
			if tc.args != nil {
				withArgs(t, tc.args...)
			}
			assert.Equal(t, tc.want, run())
			if tc.attach != nil {
				assert.Equal(t, *tc.attach, called)
			}
		})
	}

	assert.NotPanics(t, func() { attachParentConsole() })

	for _, tc := range []struct {
		name string
		err  error
		want int
	}{
		{"main_success", nil, 0},
		{"main_error", assertFailErr, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			withDesktopBuild(t, false)
			withExecuteFn(t, func() error { return tc.err })
			code := withOSExit(t)
			main()
			assert.Equal(t, tc.want, *code)
		})
	}
}

func boolPtr(v bool) *bool { return &v }

func TestWriteCrashLog(t *testing.T) {
	t.Run("cli_stderr_only", func(t *testing.T) {
		withDesktopBuild(t, false)
		withIsolatedUserDataDir(t)
		writeCrashLog("cli error")
		dir, err := desktop.UserDataDir()
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(dir, "crash.log"))
		assert.True(t, os.IsNotExist(err))
	})
	t.Run("desktop_appends_timestamped", func(t *testing.T) {
		withDesktopBuild(t, true)
		withIsolatedUserDataDir(t)
		writeCrashLog("desktop boom")
		writeCrashLog("second")
		dir, err := desktop.UserDataDir()
		require.NoError(t, err)
		data, err := os.ReadFile(filepath.Join(dir, "crash.log"))
		require.NoError(t, err)
		s := string(data)
		assert.Contains(t, s, "desktop boom")
		assert.Contains(t, s, "second")
		assert.Regexp(t, `^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}`, strings.TrimSpace(s))
	})
	t.Run("desktop_dir_error", func(t *testing.T) {
		withDesktopBuild(t, true)
		p := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
		t.Setenv("HOME", p)
		t.Setenv("XDG_CONFIG_HOME", p)
		t.Setenv("APPDATA", p)
		writeCrashLog("no dir")
	})
	t.Run("desktop_open_error", func(t *testing.T) {
		withDesktopBuild(t, true)
		withIsolatedUserDataDir(t)
		dir, err := desktop.UserDataDir()
		require.NoError(t, err)
		require.NoError(t, os.Mkdir(filepath.Join(dir, "crash.log"), 0o700))
		writeCrashLog("open fails")
	})
}
