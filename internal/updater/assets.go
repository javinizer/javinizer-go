package updater

import (
	"fmt"
	"runtime"
)

// BundleAssetName returns the release-asset filename for the desktop bundle on the given GOOS/GOARCH.
func BundleAssetName(goos, goarch string) (string, error) {
	switch goos {
	case "darwin":
		return "javinizer-desktop-macos-universal.zip", nil
	case "windows":
		if goarch == "amd64" {
			return "javinizer-desktop-windows-amd64.exe", nil
		}
	case "linux":
		arch, ok := appImageArch(goarch)
		if ok {
			return "javinizer-desktop-linux-" + arch + ".AppImage", nil
		}
	}
	return "", fmt.Errorf("no desktop bundle asset for %s/%s", goos, goarch)
}

func appImageArch(goarch string) (string, bool) {
	switch goarch {
	case "amd64":
		return "x86_64", true
	case "arm64":
		return "aarch64", true
	}
	return "", false
}

var currentBundleAsset = func() (string, error) {
	return BundleAssetName(runtime.GOOS, runtime.GOARCH)
}
