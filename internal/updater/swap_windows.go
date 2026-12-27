//go:build windows

package updater

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/javinizer/javinizer-go/internal/update"
)

type windowsSwapper struct {
	exePath string
}

// NewWindowsSwapper returns a Swapper for the Windows desktop build.
func NewWindowsSwapper() Swapper {
	return &windowsSwapper{}
}

func (w *windowsSwapper) Target() (string, error) {
	p := w.exePath
	if p == "" {
		var err error
		p, err = os.Executable()
		if err != nil {
			return "", fmt.Errorf("locate running exe: %w", err)
		}
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved, nil
	}
	return p, nil
}

func (w *windowsSwapper) CanSwap() error {
	target, err := w.Target()
	if err != nil {
		return err
	}
	dir := filepath.Dir(target)
	probe, err := os.CreateTemp(dir, ".javinizer-probe-*.tmp")
	if err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("permission denied writing to %s — re-run as admin or move the app to a user-writable location", dir)
		}
		return fmt.Errorf("cannot write to %s: %w", dir, err)
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return nil
}

func (w *windowsSwapper) Stage(ctx context.Context, downloadedPath, assetName string) (string, error) {
	_ = os.Chmod(downloadedPath, 0o755)
	return downloadedPath, nil
}

// SwapAndRelaunch installs the staged exe while the app is still running: Windows
// allows a running exe to be renamed, so no helper process is needed. The app
// starts the new version itself through StartInstalled once it has shut down.
func (w *windowsSwapper) SwapAndRelaunch(_ context.Context, stagedPath string, _ int) error {
	target, err := w.Target()
	if err != nil {
		return err
	}
	return update.ReplaceBinary(target, stagedPath)
}

// StartInstalled starts the newly installed exe.
func (w *windowsSwapper) StartInstalled() error {
	target, err := w.Target()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(context.Background(), target) //nolint:gosec // G204: target is this app's own executable path
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start updated app: %w", err)
	}
	return cmd.Process.Release()
}
