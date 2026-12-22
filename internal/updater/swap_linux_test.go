//go:build linux

package updater

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

var _ Swapper = NewLinuxSwapper()

func TestNewLinuxSwapper_NonNil(t *testing.T) {
	s := NewLinuxSwapper()
	if s == nil {
		t.Fatal("NewLinuxSwapper returned nil")
	}
	if _, ok := s.(*linuxSwapper); !ok {
		t.Fatalf("NewLinuxSwapper returned %T, want *linuxSwapper", s)
	}
}

func TestLinuxSwapper_Stage_PassthroughAndChmod(t *testing.T) {
	s := &linuxSwapper{}
	dir := t.TempDir()
	p := filepath.Join(dir, "staged.AppImage")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o600); err != nil {
		t.Fatalf("write staged file: %v", err)
	}

	got, err := s.Stage(context.Background(), p, "Javinizer-linux-x86_64.AppImage")
	if err != nil {
		t.Fatalf("Stage: %v", err)
	}
	if got != p {
		t.Errorf("Stage returned %q, want %q (pass-through)", got, p)
	}

	info, err := os.Stat(p)
	if err != nil {
		t.Fatalf("stat staged file: %v", err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Errorf("staged file mode = %o, want 0o755", info.Mode().Perm())
	}
}

func TestLinuxSwapper_Target_APPIMAGEEnv(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}

	t.Setenv("APPIMAGE", bundle)
	s := &linuxSwapper{}
	got, err := s.Target()
	if err != nil {
		t.Fatalf("Target: %v", err)
	}
	if got != bundle {
		t.Errorf("Target = %q, want %q", got, bundle)
	}
}

func TestLinuxSwapper_Target_FallbackToExecutable(t *testing.T) {

	t.Setenv("APPIMAGE", "")
	s := &linuxSwapper{}
	got, err := s.Target()
	if err != nil {
		t.Fatalf("Target: %v", err)
	}
	if got == "" {
		t.Error("Target returned empty path")
	}
	if !fileExistsAndExecutable(got) {
		t.Errorf("Target %q is not an executable file", got)
	}
}

func TestLinuxSwapper_CanSwap_WritableDir(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", bundle)

	s := &linuxSwapper{}
	if err := s.CanSwap(); err != nil {
		t.Errorf("CanSwap on user-writable dir: %v", err)
	}
}

func TestLinuxSwapper_CanSwap_ReadOnlyDir(t *testing.T) {

	if os.Geteuid() == 0 {
		t.Skip("CanSwap permission check is bypassed by root")
	}
	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", bundle)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod dir read-only: %v", err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	s := &linuxSwapper{}
	if err := s.CanSwap(); err == nil {
		t.Fatal("CanSwap on read-only dir should fail")
	}
}

func TestLinuxSwapper_Target_NotExecutableFallback(t *testing.T) {

	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("not executable"), 0o600); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", bundle)

	s := &linuxSwapper{}
	got, err := s.Target()
	if err != nil {
		t.Fatalf("Target should fall back to executable, not error: %v", err)
	}
	if got == bundle {
		t.Error("Target should not return the non-executable APPIMAGE; should fall back to exe")
	}
	if !fileExistsAndExecutable(got) {
		t.Errorf("fallback target %q is not executable", got)
	}
}

func TestLinuxSwapper_SwapAndRelaunch_CancelledContext(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", bundle)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	s := &linuxSwapper{}
	if err := s.SwapAndRelaunch(ctx, bundle, 1); err == nil {
		t.Fatal("SwapAndRelaunch with cancelled context should fail")
	}
}

func TestLinuxSwapper_SwapAndRelaunch_SpawnSuccess(t *testing.T) {

	dir := t.TempDir()
	target := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o600); err != nil {
		t.Fatalf("write dummy target: %v", err)
	}
	if err := os.Chmod(target, 0o755); err != nil {
		t.Fatalf("chmod dummy target: %v", err)
	}
	t.Setenv("APPIMAGE", target)

	deadPID := func(t *testing.T) int {
		t.Helper()
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatalf("pipe: %v", err)
		}
		cmd := exec.Command("sh", "-c", "exit 0")
		if err := cmd.Start(); err != nil {
			t.Fatalf("start throwaway child: %v", err)
		}
		pid := cmd.Process.Pid
		if err := cmd.Wait(); err != nil {
			t.Fatalf("wait throwaway child: %v", err)
		}
		_ = r.Close()
		_ = w.Close()
		return pid
	}(t)

	staged := filepath.Join(dir, "no-such-staged-AppImage")

	s := &linuxSwapper{}
	if err := s.SwapAndRelaunch(context.Background(), staged, deadPID); err != nil {
		t.Fatalf("SwapAndRelaunch success path: %v", err)
	}

	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("target disappeared after spawn: %v", err)
	}
	if info.Mode().Perm()&0o111 == 0 {
		t.Errorf("target lost executable bit; perm=%o", info.Mode().Perm())
	}
}

func TestLinuxSwapper_Target_ExecutableError(t *testing.T) {
	orig := osExecutable
	osExecutable = func() (string, error) {
		return "", errors.New("osExecutable seam failed")
	}
	t.Cleanup(func() { osExecutable = orig })

	s := &linuxSwapper{}
	if _, err := s.Target(); err == nil {
		t.Fatal("expected Target to fail when osExecutable errors")
	}
}

func TestLinuxSwapper_Target_ResolveSymlinkError(t *testing.T) {
	t.Setenv("APPIMAGE", "")
	orig := evalSymlinks
	evalSymlinks = func(string) (string, error) {
		return "", errors.New("evalSymlinks seam failed")
	}
	t.Cleanup(func() { evalSymlinks = orig })

	s := &linuxSwapper{}
	if _, err := s.Target(); err == nil {
		t.Fatal("expected Target to fail when evalSymlinks errors")
	}
}

func TestLinuxSwapper_Target_NotExecutableAfterFallback(t *testing.T) {
	t.Setenv("APPIMAGE", "")
	dir := t.TempDir()
	nonExec := filepath.Join(dir, "not-executable")
	if err := os.WriteFile(nonExec, []byte("no exec bit"), 0o600); err != nil {
		t.Fatalf("write non-exec file: %v", err)
	}
	orig := evalSymlinks
	evalSymlinks = func(string) (string, error) { return nonExec, nil }
	t.Cleanup(func() { evalSymlinks = orig })

	s := &linuxSwapper{}
	if _, err := s.Target(); err == nil {
		t.Fatal("expected Target to fail when fallback target is not executable")
	}
}

func TestLinuxSwapper_CanSwap_TargetError(t *testing.T) {
	orig := osExecutable
	osExecutable = func() (string, error) {
		return "", errors.New("osExecutable seam failed")
	}
	t.Cleanup(func() { osExecutable = orig })

	s := &linuxSwapper{}
	if err := s.CanSwap(); err == nil {
		t.Fatal("expected CanSwap to fail when Target fails")
	}
}

func TestLinuxSwapper_CanSwap_CreateTempNonPermissionError(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", bundle)

	orig := osCreateTemp
	osCreateTemp = func(string, string) (*os.File, error) {
		return nil, errors.New("CreateTemp seam failed: ENOSPC")
	}
	t.Cleanup(func() { osCreateTemp = orig })

	s := &linuxSwapper{}
	err := s.CanSwap()
	if err == nil {
		t.Fatal("expected CanSwap to fail when CreateTemp errors")
	}

	if strings.Contains(err.Error(), "no write permission") {
		t.Fatalf("CreateTemp non-permission error must not surface the permission hint: %v", err)
	}
}

func TestLinuxSwapper_CanSwap_CreateTempPermissionError(t *testing.T) {
	dir := t.TempDir()
	bundle := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(bundle, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", bundle)

	orig := osCreateTemp
	osCreateTemp = func(string, string) (*os.File, error) {
		return nil, syscall.EACCES
	}
	t.Cleanup(func() { osCreateTemp = orig })

	s := &linuxSwapper{}
	err := s.CanSwap()
	if err == nil {
		t.Fatal("expected CanSwap to fail with a permission error")
	}
	if !strings.Contains(err.Error(), "no write permission") {
		t.Fatalf("expected permission hint in error, got: %v", err)
	}
}

func TestLinuxSwapper_Stage_ChmodError(t *testing.T) {
	s := &linuxSwapper{}
	missing := filepath.Join(t.TempDir(), "no-such-staged-AppImage")
	if _, err := s.Stage(context.Background(), missing, "x.AppImage"); err == nil {
		t.Fatal("expected Stage to fail when Chmod errors on a missing file")
	}
}

func TestLinuxSwapper_SwapAndRelaunch_TargetError(t *testing.T) {
	orig := osExecutable
	osExecutable = func() (string, error) {
		return "", errors.New("osExecutable seam failed")
	}
	t.Cleanup(func() { osExecutable = orig })

	s := &linuxSwapper{}
	if err := s.SwapAndRelaunch(context.Background(), "/tmp/staged", 1); err == nil {
		t.Fatal("expected SwapAndRelaunch to fail when Target errors")
	}
}

func TestLinuxSwapper_SwapAndRelaunch_StartError(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "Javinizer.AppImage")
	if err := os.WriteFile(target, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatalf("write bundle: %v", err)
	}
	t.Setenv("APPIMAGE", target)

	orig := newSwapHelperCmd
	newSwapHelperCmd = func(ctx context.Context, script string) *exec.Cmd {

		return exec.CommandContext(ctx, "/this/interpreter/does/not/exist", "-c", script)
	}
	t.Cleanup(func() { newSwapHelperCmd = orig })

	s := &linuxSwapper{}
	if err := s.SwapAndRelaunch(context.Background(), "/tmp/staged", 1); err == nil {
		t.Fatal("expected cmd.Start error to be returned")
	}
}
