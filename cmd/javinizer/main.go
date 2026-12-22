package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/scrape"
	"github.com/javinizer/javinizer-go/internal/desktop"
)

var executeFn = Execute

var osExit = os.Exit

func main() {
	osExit(run())
}

func run() (exitCode int) {
	if desktop.IsDesktopBuild() && len(os.Args) > 1 {
		attachParentConsole()
	}
	defer func() {
		if r := recover(); r != nil {
			writeCrashLog(fmt.Sprintf("panic: %v\n%s", r, debug.Stack()))
			exitCode = 1
		}
	}()
	if err := executeFn(); err != nil {
		if errors.Is(err, scrape.ErrJSONExit) {
			return 1
		}
		writeCrashLog(err.Error())
		return 1
	}
	return 0
}

func writeCrashLog(msg string) {
	_, _ = fmt.Fprintln(os.Stderr, msg)
	if !desktop.IsDesktopBuild() {
		return
	}
	dir, err := desktop.UserDataDir()
	if err != nil {
		return
	}
	path := filepath.Join(dir, "crash.log")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = fmt.Fprintf(f, "%s %s\n", time.Now().Format(time.RFC3339), msg)
}
