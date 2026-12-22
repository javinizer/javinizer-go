//go:build linux

package updater

import (
	"fmt"
	"os"
	"strings"
)

func renderLinuxHelperScript(oldPID int, targetPath, stagedPath string, preserveExtract bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "i=0\nwhile kill -0 %d 2>/dev/null; do\n", oldPID)
	b.WriteString("  i=$((i+1))\n")
	fmt.Fprintf(&b, "  if [ \"$i\" -ge %d ]; then echo 'javinizer: timed out waiting for process exit' >&2; exit 1; fi\n", swapWaitMaxIters)
	b.WriteString("  sleep 0.2\n")
	b.WriteString("done\n")
	fmt.Fprintf(&b, "mv -f %s %s\n", shellQuote(stagedPath), shellQuote(targetPath))
	fmt.Fprintf(&b, "chmod +x %s\n", shellQuote(targetPath))
	if preserveExtract {
		b.WriteString("export APPIMAGE_EXTRACT_AND_RUN=1\n")
	}
	fmt.Fprintf(&b, "nohup %s >/dev/null 2>&1 &\n", shellQuote(targetPath))
	return b.String()
}

func resolveAppImageTarget(envAppImage, exePath string) (string, error) {
	if envAppImage != "" && fileExistsAndExecutable(envAppImage) {
		return envAppImage, nil
	}
	resolved, err := evalSymlinks(exePath)
	if err != nil {
		return "", fmt.Errorf("resolve AppImage target: APPIMAGE=%q not usable and executable path %q did not resolve: %w", envAppImage, exePath, err)
	}
	return resolved, nil
}

func fileExistsAndExecutable(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}
