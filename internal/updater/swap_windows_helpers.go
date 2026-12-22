//go:build windows

package updater

import (
	"strings"
)

const (
	windowsCreateNoWindow        = 0x08000000
	windowsCreateNewProcessGroup = 0x00000200

	windowsHelperCreationFlags = windowsCreateNoWindow | windowsCreateNewProcessGroup
)

func winBase(p string) string {
	p = strings.ReplaceAll(p, `\`, "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return p
}

func renderWindowsBatScript(pid int, exePath, newPath string) string {
	exeName := winBase(exePath)
	var b strings.Builder
	b.WriteString("@echo off\r\n")
	b.WriteString("setlocal\r\n")
	b.WriteString("set \"PID=%~1\"\r\n")
	b.WriteString("set \"EXE=%~2\"\r\n")
	b.WriteString("set \"NEW=%~3\"\r\n")
	b.WriteString("set /a COUNT=0\r\n")
	b.WriteString(":wait\r\n")
	b.WriteString("tasklist /FI \"PID eq %PID%\" /NH 2>nul | find \"%PID%\" >nul\r\n")
	b.WriteString("if not errorlevel 1 (\r\n")
	b.WriteString("  ping -n 2 127.0.0.1 >nul\r\n")
	b.WriteString("  set /a COUNT+=1\r\n")
	b.WriteString("  if %COUNT% geq 60 goto cleanup\r\n")
	b.WriteString("  goto wait\r\n")
	b.WriteString(")\r\n")
	b.WriteString("if exist \"%EXE%.old\" del /f /q \"%EXE%.old\" 2>nul\r\n")
	b.WriteString("rename \"%EXE%\" \"" + exeName + ".old\"\r\n")
	b.WriteString("if errorlevel 1 goto cleanup\r\n")
	b.WriteString("move /y \"%NEW%\" \"%EXE%\" 2>nul\r\n")
	b.WriteString("if errorlevel 1 (\r\n")
	b.WriteString("  rename \"%EXE%.old\" \"" + exeName + "\" 2>nul\r\n")
	b.WriteString("  goto cleanup\r\n")
	b.WriteString(")\r\n")
	b.WriteString("start \"\" \"%EXE%\"\r\n")
	b.WriteString("del /f /q \"%EXE%.old\" 2>nul\r\n")
	b.WriteString(":cleanup\r\n")
	b.WriteString("if exist \"%NEW%\" del /f /q \"%NEW%\" 2>nul\r\n")
	b.WriteString("(goto) 2>nul & del \"%~f0\"\r\n")
	return b.String()
}
