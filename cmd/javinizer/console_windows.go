//go:build windows

package main

import (
	"log"
	"os"
	"syscall"
)

// AttachConsole is not exposed by the stdlib syscall package, so bind it
// manually from kernel32. GetStdHandle + the STD_* constants are stdlib.
var (
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	procAttachConsole = kernel32.NewProc("AttachConsole")
)

// attachParentProcess is the special handle value passed to AttachConsole to
// attach to the console of the process that launched us (e.g. cmd.exe). It is
// (DWORD)-1; the stdlib does not name it.
const attachParentProcess = ^uintptr(0)

func rebindStdHandleIfInvalid(current **os.File, stdHandle int, name string, getHandle func(int) (syscall.Handle, error)) {
	if *current != nil {
		if _, err := (*current).Stat(); err == nil {
			return
		}
	}
	h, err := getHandle(stdHandle)
	if err != nil || h == 0 || h == syscall.InvalidHandle {
		return
	}
	*current = os.NewFile(uintptr(h), name)
}

// attachParentConsole is a var (not a func) so tests can assert the
// desktop-build branch in run() takes it; on Windows it does the real work.
var attachParentConsole = func() {
	r, _, _ := procAttachConsole.Call(attachParentProcess)
	if r == 0 {
		return
	}
	rebindStdHandleIfInvalid(&os.Stdin, syscall.STD_INPUT_HANDLE, "stdin", syscall.GetStdHandle)
	rebindStdHandleIfInvalid(&os.Stdout, syscall.STD_OUTPUT_HANDLE, "stdout", syscall.GetStdHandle)
	rebindStdHandleIfInvalid(&os.Stderr, syscall.STD_ERROR_HANDLE, "stderr", syscall.GetStdHandle)
	if os.Stderr != nil {
		log.SetOutput(os.Stderr)
	}
}
