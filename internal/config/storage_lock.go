package config

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	configLockWaitInterval = 50 * time.Millisecond
	configLockStaleAge     = 2 * time.Minute

	lockRetryAttempts     = 3
	lockRetryBackoff      = 100 * time.Millisecond
	lockOpenRetryAttempts = 15
)

var (
	configLockTimeout = 10 * time.Second
	osOpenFileFunc    = os.OpenFile
	osRemoveFunc      = os.Remove
	osRenameFunc      = os.Rename
	osReadFileFunc    = os.ReadFile

	lockRetryEnabled = runtime.GOOS == "windows" //nolint:goconst // OS literal repeated for readability
	lockReleaseSeq   atomic.Uint64
)

func makeConfigLockToken() string {
	return fmt.Sprintf("pid=%d,time=%d", os.Getpid(), time.Now().UnixNano())
}

func removeWithRetry(path string) error {
	if !lockRetryEnabled {
		return osRemoveFunc(path)
	}
	var lastErr error
	for attempt := 0; attempt < lockRetryAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(lockRetryBackoff * time.Duration(attempt))
		}
		lastErr = osRemoveFunc(path)
		if lastErr == nil || os.IsNotExist(lastErr) {
			return lastErr
		}
	}
	return lastErr
}

func readFileWithRetry(path string) ([]byte, error) {
	if !lockRetryEnabled {
		return osReadFileFunc(path)
	}
	var lastErr error
	for attempt := 0; attempt < lockRetryAttempts; attempt++ {
		if attempt > 0 {
			time.Sleep(lockRetryBackoff * time.Duration(attempt))
		}
		data, err := osReadFileFunc(path)
		if err == nil {
			return data, nil
		}
		lastErr = err
		if os.IsNotExist(err) {
			return nil, err
		}
	}
	return nil, lastErr
}

func removeLockFile(lockPath string) error {
	target := lockPath
	if lockRetryEnabled {
		staged := fmt.Sprintf("%s.releasing.%d", lockPath, lockReleaseSeq.Add(1))
		if err := osRenameFunc(lockPath, staged); err == nil {
			target = staged
		}
	}
	return removeWithRetry(target)
}

func releaseConfigFileLock(lockPath string, token string) {
	currentToken, err := readFileWithRetry(lockPath)
	if err != nil {
		return
	}
	if string(currentToken) != token {
		return
	}
	_ = removeLockFile(lockPath)
}

func parseConfigLockMetadata(content string) (pid int, createdUnixNano int64, ok bool) {
	pidSet := false
	timeSet := false

	parts := strings.FieldsFunc(content, func(r rune) bool {
		return r == ',' || r == '\n' || r == '\r' || r == '\t' || r == ' '
	})

	for _, part := range parts {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.TrimSpace(kv[0])
		value := strings.TrimSpace(kv[1])
		switch key {
		case "pid":
			parsedPID, err := strconv.Atoi(value)
			if err != nil {
				return 0, 0, false
			}
			pid = parsedPID
			pidSet = true
		case "time":
			parsedTime, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return 0, 0, false
			}
			createdUnixNano = parsedTime
			timeSet = true
		}
	}

	return pid, createdUnixNano, pidSet && timeSet
}

func isProcessAlive(pid int) bool {
	var process *os.Process
	var err error
	if pid > 0 {
		process, err = os.FindProcess(pid)
	}
	if err != nil || process == nil {
		return false
	}

	// FindProcess may own a native handle (a pidfd on Linux). A probe never
	// waits for the process, so release the handle before returning.
	defer func() { _ = process.Release() }()

	// Signal(0) probes process existence without sending a signal.
	err = process.Signal(syscall.Signal(0))
	if err == nil {
		return true
	}
	return err == syscall.EPERM
}

func shouldReapConfigLock(content []byte, modTime time.Time, now time.Time) bool {
	pid, createdUnixNano, ok := parseConfigLockMetadata(string(content))
	if !ok {
		// Fallback for corrupt/partial lock files (e.g., crash between create and write):
		// reclaim only when the lock file itself is stale by mtime.
		return now.Sub(modTime) > configLockStaleAge
	}

	createdAt := time.Unix(0, createdUnixNano)
	if now.Sub(createdAt) <= configLockStaleAge {
		return false
	}

	if runtime.GOOS == "windows" {
		// PID liveness probing via Signal(0) is unreliable on Windows.
		// Reclaim parseable stale locks by age, but avoid stealing our own lock.
		return pid != os.Getpid()
	}

	return !isProcessAlive(pid)
}

func lockPathMayExist(lockPath string) bool {
	_, statErr := os.Stat(lockPath)
	return statErr == nil || !os.IsNotExist(statErr)
}

func acquireConfigFileLock(path string) (func(), error) {
	lockPath := path + ".lock"
	deadline := time.Now().Add(configLockTimeout)
	token := makeConfigLockToken()
	observedContention := false
	transientOpenFailures := 0

	for {
		lockFile, err := osOpenFileFunc(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err == nil {
			if err := writeSyncClose(lockFile, []byte(token), "config lock"); err != nil {
				_ = removeLockFile(lockPath)
				return nil, err
			}

			var once sync.Once
			return func() {
				once.Do(func() {
					releaseConfigFileLock(lockPath, token)
				})
			}, nil
		}

		if !os.IsExist(err) {
			if lockRetryEnabled && os.IsPermission(err) && (observedContention || lockPathMayExist(lockPath)) {
				transientOpenFailures++
				if transientOpenFailures < lockOpenRetryAttempts && time.Now().Before(deadline) {
					time.Sleep(configLockWaitInterval)
					continue
				}
			}
			return nil, fmt.Errorf("failed to acquire config lock: %w", err)
		}
		observedContention = true
		transientOpenFailures = 0

		lockContent, readErr := os.ReadFile(lockPath)
		if readErr == nil {
			now := time.Now()
			lockInfo, statErr := os.Stat(lockPath)
			if os.IsNotExist(statErr) {
				continue
			}
			if statErr == nil && shouldReapConfigLock(lockContent, lockInfo.ModTime(), now) {
				if removeErr := removeLockFile(lockPath); removeErr == nil || os.IsNotExist(removeErr) {
					continue
				}
			}
		} else if os.IsNotExist(readErr) {
			continue
		}

		if _, statErr := os.Stat(lockPath); os.IsNotExist(statErr) {
			continue
		}

		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out waiting for config lock: %s", lockPath)
		}

		time.Sleep(configLockWaitInterval)
	}
}
