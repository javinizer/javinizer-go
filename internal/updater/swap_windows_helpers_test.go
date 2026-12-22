//go:build windows

package updater

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWindowsSwapHelpers(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{`C:\Program Files\Javinizer\Javinizer.exe`, "Javinizer.exe"},
		{`C:/Users/me/Javinizer.exe`, "Javinizer.exe"},
		{`Javinizer.exe`, "Javinizer.exe"},
		{`C:\foo\bar\`, ""},
	} {
		assert.Equal(t, c.want, winBase(c.in))
	}

	exe := `C:\Program Files\Javinizer\Javinizer.exe`
	newPath := `C:\Program Files\Javinizer\.javinizer-bundle-upgrade-123.tmp`
	script := renderWindowsBatScript(12345, exe, newPath)
	for _, want := range []string{
		"@echo off", `set "PID=%~1"`, `set "EXE=%~2"`, `set "NEW=%~3"`,
		":wait", `tasklist /FI "PID eq %PID%" /NH`, "ping -n 2 127.0.0.1",
		"if %COUNT% geq 60 goto cleanup", `if exist "%EXE%.old" del /f /q "%EXE%.old"`,
		`rename "%EXE%" "Javinizer.exe.old"`, `move /y "%NEW%" "%EXE%"`,
		`rename "%EXE%.old" "Javinizer.exe"`, `start "" "%EXE%"`,
		`del /f /q "%EXE%.old"`, ":cleanup", `(goto) 2>nul & del "%~f0"`,
	} {
		assert.Contains(t, script, want)
	}
	assert.NotContains(t, script, exe)
	assert.NotContains(t, script, newPath)

	const (
		createNoWindow        = uint32(0x08000000)
		detachedProcess       = uint32(0x00000008)
		createNewConsole      = uint32(0x00000010)
		createNewProcessGroup = uint32(0x00000200)
	)
	for _, tc := range []struct {
		pid                int
		exe, batch, staged string
	}{
		{41784, "C:/Program Files/Javinizer/Javinizer.exe", "C:/Users/me/AppData/Local/Temp/javinizer-update-41784.bat", "C:/Users/me/.javinizer-bundle-upgrade-41784.tmp"},
		{99, `C:\Users\John Doe\AppData\Local\Javinizer\Javinizer.exe`, `C:\Users\John Doe\AppData\Local\Temp\javinizer-update-99.bat`, `C:\Users\John Doe\AppData\Local\Javinizer\.javinizer-bundle-upgrade-99.tmp`},
	} {
		cmd := newWindowsHelperCmd(tc.pid, tc.exe, tc.batch, tc.staged)
		assert.Equal(t, []string{"cmd.exe", "/c", "call", tc.batch, strconv.Itoa(tc.pid), tc.exe, tc.staged}, cmd.Args)
		require.NotNil(t, cmd.SysProcAttr)
		flags := uint32(cmd.SysProcAttr.CreationFlags)
		assert.NotZero(t, flags&createNoWindow)
		assert.Zero(t, flags&detachedProcess)
		assert.Zero(t, flags&createNewConsole)
		assert.NotZero(t, flags&createNewProcessGroup)
		assert.True(t, cmd.SysProcAttr.HideWindow)
		assert.True(t, cmd.Stdin == nil && cmd.Stdout == nil && cmd.Stderr == nil)
	}
}
