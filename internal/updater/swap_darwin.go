//go:build darwin

package updater

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

var executableFunc = os.Executable

var newSwapHelperCmd = func(ctx context.Context, script string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "sh", "-c", script) //nolint:gosec // script is generated from shellQuote-escaped paths derived from os.Executable, not user input
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd
}

var closeZipEntry = func(f *os.File) error { return f.Close() }

var chmodZipEntry = os.Chmod

const macAppBundleName = "Javinizer.app"

type darwinSwapper struct{}

// NewDarwinSwapper returns a macOS Swapper backed by the running .app bundle.
func NewDarwinSwapper() Swapper { return &darwinSwapper{} }

func (s *darwinSwapper) Target() (string, error) {
	exe, err := executableFunc()
	if err != nil {
		return "", fmt.Errorf("locate running binary: %w", err)
	}
	return appBundlePath(exe)
}

func (s *darwinSwapper) CanSwap() error {
	app, err := s.Target()
	if err != nil {
		return err
	}
	parent := filepath.Dir(app)
	if err := unix.Access(parent, unix.W_OK); err != nil {
		return fmt.Errorf("no write permission on %s (move the app to ~/Applications or re-run with sudo): %w", parent, err)
	}
	return nil
}

func (s *darwinSwapper) Stage(ctx context.Context, downloadedPath, assetName string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	app, err := s.Target()
	if err != nil {
		return "", err
	}
	base := filepath.Dir(app)
	stageDir, err := os.MkdirTemp(base, ".javinizer-stage-*")
	if err != nil {
		return "", fmt.Errorf("create staging dir: %w", err)
	}
	if err := unzipTo(downloadedPath, stageDir); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", err
	}
	staged := filepath.Join(stageDir, macAppBundleName)
	if _, err := os.Stat(staged); err != nil {
		_ = os.RemoveAll(stageDir)
		return "", fmt.Errorf("staged %s missing after unzip: %w", macAppBundleName, err)
	}
	_ = os.Remove(downloadedPath)
	return staged, nil
}

func (s *darwinSwapper) SwapAndRelaunch(ctx context.Context, stagedPath string, oldPID int) error {
	if oldPID <= 0 {
		return fmt.Errorf("invalid oldPID: %d", oldPID)
	}
	app, err := s.Target()
	if err != nil {
		return err
	}
	script := darwinSwapScript(app, stagedPath, oldPID)
	cmd := newSwapHelperCmd(context.Background(), script)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start swap helper: %w", err)
	}
	return nil
}

func appBundlePath(execPath string) (string, error) {
	if candidate := filepath.Dir(filepath.Dir(filepath.Dir(execPath))); isAppBundle(candidate) {
		return candidate, nil
	}
	dir := filepath.Dir(execPath)
	for i := 0; i < maxAppWalkUp; i++ {
		if isAppBundle(dir) {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return "", fmt.Errorf("could not locate .app bundle from executable path %s", execPath)
}

const maxAppWalkUp = 16

func isAppBundle(path string) bool {
	return strings.HasSuffix(filepath.Base(path), ".app")
}

func darwinSwapScript(app, staged string, oldPID int) string {
	appOld := app + ".old"
	return strings.Join([]string{
		fmt.Sprintf("i=0; while kill -0 %d 2>/dev/null; do i=$((i+1)); if [ \"$i\" -ge %d ]; then echo 'javinizer: timed out waiting for process exit' >&2; exit 1; fi; sleep 0.2; done", oldPID, swapWaitMaxIters),
		"rm -rf " + shellQuote(appOld) + " 2>/dev/null || true",
		"if mv " + shellQuote(app) + " " + shellQuote(appOld) + "; then",
		"  if mv " + shellQuote(staged) + " " + shellQuote(app) + "; then",
		"    xattr -cr " + shellQuote(app),
		"    open -n " + shellQuote(app),
		"    rm -rf " + shellQuote(appOld) + " 2>/dev/null || true",
		"    rmdir " + shellQuote(filepath.Dir(staged)) + " 2>/dev/null || true",
		"  else",
		"    rm -rf " + shellQuote(app) + " 2>/dev/null || true",
		"    mv " + shellQuote(appOld) + " " + shellQuote(app),
		"    echo 'javinizer: swap failed; restored previous bundle' >&2",
		"  fi",
		"else",
		"  echo 'javinizer: could not move current bundle aside; aborting swap' >&2",
		"fi",
	}, "\n")
}

func unzipTo(zipPath, destDir string) error {
	r, err := zip.OpenReader(zipPath)
	if err != nil {
		return fmt.Errorf("open zip %s: %w", zipPath, err)
	}
	defer func() { _ = r.Close() }()
	for _, f := range r.File {
		if err := extractZipFile(f, destDir); err != nil {
			return err
		}
	}
	return nil
}

func extractZipFile(f *zip.File, destDir string) error {
	name := filepath.Join(destDir, f.Name) //nolint:gosec // traversal guarded by isWithinDir check below
	if !isWithinDir(name, destDir) {
		return fmt.Errorf("zip entry escapes dest dir: %s", f.Name)
	}
	mode := f.Mode()
	if f.FileInfo().IsDir() {
		if err := validateExtractParent(name, destDir, true); err != nil {
			return err
		}
		return os.MkdirAll(name, mode.Perm()|0o700)
	}
	if mode&os.ModeSymlink != 0 {
		return extractZipSymlink(f, name, destDir)
	}
	return extractZipRegular(f, name, destDir, mode)
}

func validateExtractParent(name, destDir string, checkTarget bool) error {
	resolvedDest, err := filepath.EvalSymlinks(destDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("resolve dest dir %s: %w", destDir, err)
	}
	target := filepath.Dir(name)
	if checkTarget {
		target = name
	}
	cleanDest := filepath.Clean(destDir)
	cleanTarget := filepath.Clean(target)
	if cleanTarget == cleanDest {
		return nil
	}
	rel := strings.TrimPrefix(cleanTarget, cleanDest+string(os.PathSeparator))
	cur := destDir
	for _, part := range strings.Split(rel, string(os.PathSeparator)) {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return fmt.Errorf("lstat %s: %w", cur, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(cur)
			if err != nil || !isWithinDir(resolved, resolvedDest) {
				return fmt.Errorf("zip entry escapes dest dir via symlink: %s", name)
			}
		}
	}
	return nil
}

func extractZipRegular(f *zip.File, name, destDir string, mode os.FileMode) error {
	if err := validateExtractParent(name, destDir, false); err != nil {
		return err
	}
	if info, err := os.Lstat(name); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("zip entry would overwrite symlink: %s", f.Name)
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		return err
	}
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open zip entry %s: %w", f.Name, err)
	}
	defer func() { _ = rc.Close() }()
	out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode.Perm()|0o600)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}
	if _, err := io.Copy(out, rc); err != nil { //nolint:gosec // bundle is size-capped and SHA256-verified before extraction
		_ = out.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := closeZipEntry(out); err != nil {
		return fmt.Errorf("close %s: %w", name, err)
	}
	if err := chmodZipEntry(name, mode.Perm()); err != nil {
		return fmt.Errorf("chmod %s: %w", name, err)
	}
	return nil
}

func extractZipSymlink(f *zip.File, name, destDir string) error {
	rc, err := f.Open()
	if err != nil {
		return fmt.Errorf("open symlink entry %s: %w", f.Name, err)
	}
	target, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		return fmt.Errorf("read symlink target %s: %w", f.Name, err)
	}
	targetStr := string(target)
	if filepath.IsAbs(targetStr) || !isWithinDir(filepath.Join(filepath.Dir(name), targetStr), destDir) {
		return fmt.Errorf("zip symlink target escapes dest dir: %s -> %s", f.Name, targetStr)
	}
	if err := validateExtractParent(name, destDir, false); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(name), 0o750); err != nil {
		return err
	}
	if resolvedDest, err := filepath.EvalSymlinks(destDir); err == nil {
		resolvedParent, err := filepath.EvalSymlinks(filepath.Dir(name))
		if err != nil || !isWithinDir(resolvedParent, resolvedDest) || !isWithinDir(filepath.Join(resolvedParent, targetStr), resolvedDest) {
			return fmt.Errorf("zip symlink target escapes dest dir: %s -> %s", f.Name, targetStr)
		}
	}
	_ = os.Remove(name)
	if err := os.Symlink(targetStr, name); err != nil {
		return fmt.Errorf("create symlink %s: %w", f.Name, err)
	}
	return nil
}

func isWithinDir(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
