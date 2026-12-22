//go:build linux || darwin

package fsutil

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func wrapNativeNoReplaceSeams(t *testing.T, fn func(prev func(string, string) error) func(string, string) error) bool {
	t.Helper()
	prevK, prevL := renameNoReplaceKernel, publishNoReplaceLink
	renameNoReplaceKernel = fn(prevK)
	publishNoReplaceLink = fn(prevL)
	t.Cleanup(func() {
		renameNoReplaceKernel = prevK
		publishNoReplaceLink = prevL
	})
	return true
}

func hookNoReplacePlantSeams(t *testing.T, plant func()) bool {
	t.Helper()
	return wrapNativeNoReplaceSeams(t, func(prev func(string, string) error) func(string, string) error {
		return func(s, d string) error { plant(); return prev(s, d) }
	})
}

func forceNoReplaceEXDEV(t *testing.T, nCalls int) bool {
	t.Helper()
	rem := nCalls
	return wrapNativeNoReplaceSeams(t, func(prev func(string, string) error) func(string, string) error {
		return func(s, d string) error {
			if rem > 0 {
				rem--
				return syscall.EXDEV
			}
			return prev(s, d)
		}
	})
}

func swapFileAfterNPublishCalls(t *testing.T, n int, path string, content []byte) bool {
	t.Helper()
	calls := 0
	return wrapNativeNoReplaceSeams(t, func(prev func(string, string) error) func(string, string) error {
		return func(s, d string) error {
			if strings.HasPrefix(filepath.Base(s), ".nrprobe.") {
				return prev(s, d)
			}
			if calls++; calls == n {
				if err := os.WriteFile(path, content, 0o644); err != nil {
					return err
				}
			}
			return prev(s, d)
		}
	})
}

func hookNoReplacePlantSeamsLater(t *testing.T, n int, plant func()) bool {
	t.Helper()
	calls := 0
	return wrapNativeNoReplaceSeams(t, func(prev func(string, string) error) func(string, string) error {
		return func(s, d string) error {
			if calls++; calls == n {
				plant()
			}
			return prev(s, d)
		}
	})
}

func hookNoReplacePlantSeamsFirstCall(t *testing.T, action func()) bool {
	t.Helper()
	called := false
	return wrapNativeNoReplaceSeams(t, func(prev func(string, string) error) func(string, string) error {
		return func(s, d string) error {
			if !called {
				called = true
				action()
			}
			return prev(s, d)
		}
	})
}

func forceVerifiedTakeFallbackLeg(t *testing.T) {
	t.Helper()
	orig := renameNoReplaceKernel
	renameNoReplaceKernel = func(_, _ string) error { return syscall.ENOSYS }
	t.Cleanup(func() { renameNoReplaceKernel = orig })
}
