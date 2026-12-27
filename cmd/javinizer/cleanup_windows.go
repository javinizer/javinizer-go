//go:build windows

package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	staleOldExeWait = 5 * time.Second
	staleOldExePoll = 100 * time.Millisecond
)

// cleanupStaleWindowsOldExeWithResolver removes the <exe>.old left by a desktop
// self-upgrade. Windows can't overwrite or delete a running exe, so the upgrade
// renames it to .old and the new version deletes it here at startup.
func cleanupStaleWindowsOldExeWithResolver(executable func() (string, error)) {
	exe, err := executable()
	if err != nil {
		return
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	removeOldExe(exe+".old", staleOldExeWait)
}

// removeOldExe retries until the file is gone or wait runs out. The delete only
// succeeds once the old version has exited, so this also keeps the new version
// from starting while the old one is still closing.
func removeOldExe(path string, wait time.Duration) {
	deadline := time.Now().Add(wait)
	for {
		err := os.Remove(path)
		if err == nil || errors.Is(err, fs.ErrNotExist) || time.Now().After(deadline) {
			return
		}
		time.Sleep(staleOldExePoll)
	}
}

// Resolve the running executable at the production boundary; the helper keeps
// resolution failures fail-closed without a mutable process-wide hook.
func cleanupStaleWindowsOldExe() {
	cleanupStaleWindowsOldExeWithResolver(os.Executable)
}
