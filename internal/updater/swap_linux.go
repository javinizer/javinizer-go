//go:build linux

package updater

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

var osExecutable = os.Executable

var evalSymlinks = filepath.EvalSymlinks

var osCreateTemp = os.CreateTemp

var newSwapHelperCmd = func(ctx context.Context, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "sh", "-c", script) //nolint:gosec // script is generated from shellQuote-escaped paths derived from os.Executable/APPIMAGE, not user input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd
}

type linuxSwapper struct{}

// NewLinuxSwapper returns a Swapper that replaces the running .AppImage in place via a detached setsid sh helper.
func NewLinuxSwapper() Swapper {
	return &linuxSwapper{}
}

func (s *linuxSwapper) Target() (string, error) {
	exePath, err := osExecutable()
	if err != nil {
		return "", fmt.Errorf("resolve AppImage target: locate executable: %w", err)
	}
	target, err := resolveAppImageTarget(os.Getenv("APPIMAGE"), exePath)
	if err != nil {
		return "", err
	}
	if !fileExistsAndExecutable(target) {
		return "", fmt.Errorf("AppImage target %q is not an executable file", target)
	}
	return target, nil
}

func (s *linuxSwapper) CanSwap() error {
	target, err := s.Target()
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	probe, err := osCreateTemp(dir, ".javinizer-probe-*.tmp")
	if err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("no write permission to %s: move the AppImage to a user-writable dir (~/Applications, ~/.local/bin, or ~/Downloads), or re-run via pkexec for a system path such as /opt", dir)
		}
		return fmt.Errorf("write-test AppImage dir %s: %w", dir, err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return nil
}

func (s *linuxSwapper) Stage(ctx context.Context, downloadedPath, assetName string) (string, error) {
	//nolint:gosec // G302: the downloaded AppImage must be executable (0o755) to run.
	if err := os.Chmod(downloadedPath, 0o755); err != nil {
		return "", fmt.Errorf("chmod staged AppImage: %w", err)
	}
	return downloadedPath, nil
}

func (s *linuxSwapper) SwapAndRelaunch(ctx context.Context, stagedPath string, oldPID int) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("spawn Linux swap helper: %w", err)
	}
	target, err := s.Target()
	if err != nil {
		return err
	}
	_, preserveExtract := os.LookupEnv("APPIMAGE_EXTRACT_AND_RUN")

	cmd := newSwapHelperCmd(context.Background(), renderLinuxHelperScript(oldPID, target, stagedPath, preserveExtract))
	cmd.Stdin = nil
	cmd.Stdout = nil
	cmd.Stderr = nil
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn Linux swap helper: %w", err)
	}
	_ = cmd.Process.Release()
	return nil
}
