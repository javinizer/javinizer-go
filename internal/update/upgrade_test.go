package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stubChecker returns a fixed latest version without touching the network.
type stubChecker struct {
	version string
	err     error
}

func (s *stubChecker) CheckLatestVersion(_ context.Context) (*VersionInfo, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &VersionInfo{Version: s.version, TagName: s.version}, nil
}

func TestAssetName(t *testing.T) {
	tests := []struct {
		name    string
		goos    string
		goarch  string
		want    string
		wantErr bool
	}{
		{"darwin universal", "darwin", "amd64", "javinizer-darwin-universal", false},
		{"darwin arm64 still universal", "darwin", "arm64", "javinizer-darwin-universal", false},
		{"linux amd64", "linux", "amd64", "javinizer-linux-amd64", false},
		{"linux arm64", "linux", "arm64", "javinizer-linux-arm64", false},
		{"windows amd64", "windows", "amd64", "javinizer-windows-amd64.exe", false},
		{"windows arm64 unsupported (no CI build)", "windows", "arm64", "", true},
		{"linux 386 unsupported", "linux", "386", "", true},
		{"freebsd unsupported", "freebsd", "amd64", "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AssetName(tc.goos, tc.goarch)
			if tc.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestInstallMethodString(t *testing.T) {
	tests := []struct {
		method InstallMethod
		want   string
	}{
		{InstallMethodManual, "manual"},
		{InstallMethodHomebrew, "homebrew"},
		{InstallMethodScoop, "scoop"},
	}
	for _, tc := range tests {
		t.Run(tc.want, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.method.String())
		})
	}
}

func TestUpgrade_HomebrewHandoff(t *testing.T) {
	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v0.0.1",
		Checker:        &stubChecker{version: "v9.9.9"},
		ExePath:        "/opt/homebrew/Cellar/javinizer/1.0.0/bin/javinizer",
		Out:            &out,
	})
	require.NoError(t, err)
	assert.True(t, res.Handoff)
	assert.False(t, res.Upgraded)
	assert.Equal(t, InstallMethodHomebrew, res.InstallMethod)
	assert.Contains(t, out.String(), "brew upgrade javinizer")
}

// TestUpgrade_DesktopHandoff verifies a desktop bundle never attempts an
// inner-binary swap (it would orphan the .app/.exe/.AppImage wrapper). It
// hands off pointing at the GitHub releases page instead.
func TestUpgrade_DesktopHandoff(t *testing.T) {
	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v0.0.1",
		Checker:        &stubChecker{version: "v9.9.9"},
		ExePath:        "/Applications/Javinizer.app/Contents/MacOS/javinizer",
		Environment:    system.EnvironmentDesktop,
		Out:            &out,
	})
	require.NoError(t, err)
	assert.True(t, res.Handoff, "desktop must hand off, not self-swap")
	assert.False(t, res.Upgraded)
	assert.Equal(t, system.EnvironmentDesktop, res.InstallEnvironment)
	assert.Contains(t, out.String(), "releases")
}

// TestUpgrade_DockerUpToDateNoHandoff confirms the environment handoff only
// fires when an upgrade would actually happen — an up-to-date docker install
// reports "already up to date" without telling the user to docker pull.
func TestUpgrade_DockerUpToDateNoHandoff(t *testing.T) {
	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v9.9.9",
		Checker:        &stubChecker{version: "v9.9.9"},
		Environment:    system.EnvironmentDocker,
		Out:            &out,
	})
	require.NoError(t, err)
	assert.False(t, res.Handoff, "up-to-date must not hand off")
	assert.True(t, res.UpToDate)
	assert.Contains(t, out.String(), "Already up to date")
}

// newAssetServer serves a release asset plus its checksums.txt from a fake
// release download tree over TLS. DownloadTo enforces HTTPS, so test servers
// must be TLS; server.Client() returns a client that trusts the test cert.
func newAssetServer(t *testing.T, assetBytes []byte, checksums string) *httptest.Server {
	t.Helper()
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/checksums.txt"):
			_, _ = w.Write([]byte(checksums))
		case strings.HasSuffix(r.URL.Path, "javinizer-darwin-universal"),
			strings.HasSuffix(r.URL.Path, "javinizer-linux-amd64"),
			strings.HasSuffix(r.URL.Path, "javinizer-linux-arm64"),
			strings.HasSuffix(r.URL.Path, "javinizer-windows-amd64.exe"):
			_, _ = w.Write(assetBytes)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
}

func TestUpgrade_ChecksumMismatch_Aborts(t *testing.T) {
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	assetBytes := []byte("new-binary-content")
	// Deliberately wrong checksum.
	checksums := fmt.Sprintf("deadbeef  %s\n", asset)
	server := newAssetServer(t, assetBytes, checksums)
	defer server.Close()

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v0.0.1",
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.Error(t, err)
	assert.False(t, res.Upgraded)
	assert.Contains(t, err.Error(), "checksum mismatch")

	// The running binary must be untouched on verification failure.
	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
}

func TestUpgrade_Force_ReinstallLatest(t *testing.T) {
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	assetBytes := []byte("reinstalled")
	sum := sha256.Sum256(assetBytes)
	checksums := fmt.Sprintf("%x  %s\n", sum, asset)
	server := newAssetServer(t, assetBytes, checksums)
	defer server.Close()

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v9.9.9", // same as latest — would be "up to date" without --force
		Force:           true,
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.NoError(t, err)
	assert.True(t, res.Upgraded)
	assert.Contains(t, out.String(), "forced")

	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "reinstalled", string(got))
}

func TestUpgrade_ScoopHandoff(t *testing.T) {
	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v0.0.1",
		Checker:        &stubChecker{version: "v9.9.9"},
		ExePath:        "C:/Users/me/scoop/apps/javinizer/current/javinizer.exe",
		Out:            &out,
	})
	require.NoError(t, err)
	assert.True(t, res.Handoff)
	assert.False(t, res.Upgraded)
	assert.Equal(t, InstallMethodScoop, res.InstallMethod)
	assert.Contains(t, out.String(), "scoop update javinizer")
}

func TestUpgrade_ChecksumsDownloadFailure_Aborts(t *testing.T) {
	// A release missing checksums.txt (the asset is served but checksums 404)
	// must abort without touching the running binary.
	assetBytes := []byte("new-binary-content")
	sum := sha256.Sum256(assetBytes)
	// Server serves the asset but 404s checksums.txt.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(assetBytes)
	}))
	defer server.Close()
	_ = sum

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v0.0.1",
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.Error(t, err)
	assert.False(t, res.Upgraded)
	assert.Contains(t, err.Error(), "download checksums")

	// Running binary untouched.
	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
}

func TestReplaceBinary_Windows_Success(t *testing.T) {
	// replaceBinaryWindows uses only os.Rename/os.Remove, so it is testable on
	// any OS despite the runtime.GOOS gate in ReplaceBinary.
	dir := t.TempDir()
	target := filepath.Join(dir, "javinizer.exe")
	source := filepath.Join(dir, "new.exe")
	require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))
	require.NoError(t, os.WriteFile(source, []byte("new"), 0o755))

	require.NoError(t, replaceBinaryWindows(target, source))

	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "new", string(got))
	// The .old backup must be cleaned up on success.
	_, err = os.Stat(target + ".old")
	assert.True(t, os.IsNotExist(err), ".old should be removed on success")
}

func TestReplaceBinary_Windows_RollbackOnFailure(t *testing.T) {
	// If the new-binary rename fails (source missing), the previous binary is
	// restored to target and an error is returned — the install is not bricked.
	dir := t.TempDir()
	target := filepath.Join(dir, "javinizer.exe")
	require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))
	// No source file -> the second os.Rename(source, target) will fail.

	err := replaceBinaryWindows(target, filepath.Join(dir, "missing.exe"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "install new binary")

	// Previous binary restored.
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
}

func TestUpgrade_PreRelease_AllowsPrereleaseUpgrade(t *testing.T) {
	// End-to-end: with PreRelease, a newer prerelease is installed through the
	// full download/verify/replace path (the prerelease tag flows into the
	// download URL). Confirms prereleases are accepted, not rejected, when opted in.
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	assetBytes := []byte("rc-binary")
	sum := sha256.Sum256(assetBytes)
	checksums := fmt.Sprintf("%x  %s\n", sum, asset)
	server := newAssetServer(t, assetBytes, checksums)
	defer server.Close()

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v1.0.0",
		PreRelease:      true,
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v1.1.0-rc1"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.NoError(t, err)
	assert.True(t, res.Upgraded)
	assert.Equal(t, "v1.1.0-rc1", res.LatestVersion)
	assert.Contains(t, out.String(), "prerelease")

	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "rc-binary", string(got))
}

func TestDownloadTo_RefusesNonHTTPS(t *testing.T) {
	// DownloadTo must refuse a plain-HTTP URL outright: a checksum fetched over
	// the same insecure channel as the binary authenticates nothing.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("data"))
	}))
	defer server.Close()

	var buf bytes.Buffer
	err := DownloadTo(context.Background(), server.Client(), server.URL+"/asset", &buf, 1024)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-HTTPS")
	assert.Empty(t, buf.Bytes())
}

func TestDownloadTo_RefusesHTTPRedirect(t *testing.T) {
	// A TLS server that redirects to a plain-HTTP target: the upgrade must
	// refuse to follow the redirect rather than fetch the asset insecurely.
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("insecure"))
	}))
	defer target.Close()

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/asset", http.StatusFound)
	}))
	defer server.Close()

	var buf bytes.Buffer
	err := DownloadTo(context.Background(), server.Client(), server.URL+"/asset", &buf, 1024)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-HTTPS redirect")
	assert.Empty(t, buf.Bytes())
}

func TestDownloadTo_ErrorsWhenExceedingSizeCap(t *testing.T) {
	// An oversized response must fail closed rather than be silently truncated
	// into a partial (and potentially valid-looking) parse.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 100))
	}))
	defer server.Close()

	var buf bytes.Buffer
	err := DownloadTo(context.Background(), server.Client(), server.URL, &buf, 50)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds maximum size")
}

func TestDownloadTo_ChainsBaseCheckRedirect(t *testing.T) {
	// A caller-supplied CheckRedirect must still be invoked (chained) after the
	// HTTPS check passes, so custom redirect policy is preserved.
	called := false
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/asset" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer server.Close()

	c := server.Client()
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		called = true
		return nil
	}
	var buf bytes.Buffer
	require.NoError(t, DownloadTo(context.Background(), c, server.URL+"/asset", &buf, 1024))
	assert.True(t, called, "base CheckRedirect must be chained after the HTTPS check")
	assert.Equal(t, "ok", buf.String())
}

func TestDownloadTo_StopsAfterTenRedirects(t *testing.T) {
	// An HTTPS redirect loop must be bounded; DownloadTo refuses to follow past
	// 10 redirects rather than looping forever.
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	}))
	defer server.Close()

	var buf bytes.Buffer
	err := DownloadTo(context.Background(), server.Client(), server.URL+"/loop", &buf, 1024)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stopped after 10 redirects")
}

func TestUpgrade_EmptyCurrentVersion_ReturnsError(t *testing.T) {
	// Also exercises resolveUpgradeDefaults' default HTTPClient + Out paths
	// (both nil -> production defaults) before the version guard fires.
	_, err := Upgrade(context.Background(), UpgradeOptions{CurrentVersion: ""})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "current version is required")
}

func TestResolveExePath_FallbackOnSymlinkError(t *testing.T) {
	// A path that does not exist makes EvalSymlinks fail; resolveExePath falls
	// back to the raw path rather than erroring, so an interrupted upgrade
	// (binary just replaced) still yields a usable target.
	got, err := resolveExePath(filepath.Join(t.TempDir(), "does-not-exist"))
	require.NoError(t, err)
	assert.Contains(t, got, "does-not-exist")
}

func TestVerifyFileSHA256_OpenError(t *testing.T) {
	err := VerifyFileSHA256(filepath.Join(t.TempDir(), "missing"), "abc")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "open downloaded asset")
}

func TestUpgrade_DownloadAssetFailure_Aborts(t *testing.T) {
	// checksums.txt is served (valid) but the asset 404s: the upgrade must abort
	// with a "download asset" error and leave the running binary untouched.
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	assetBytes := []byte("never-served")
	sum := sha256.Sum256(assetBytes)
	checksums := fmt.Sprintf("%x  %s\n", sum, asset)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
			_, _ = w.Write([]byte(checksums))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v0.0.1",
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.Error(t, err)
	assert.False(t, res.Upgraded)
	assert.Contains(t, err.Error(), "download asset")

	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
}

func TestUpgrade_CheckerError_ReturnsWrappedError(t *testing.T) {
	// Covers the CheckLatestVersion error branch: the checker failing must
	// surface a wrapped "failed to check latest release" error.
	var out bytes.Buffer
	_, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v0.0.1",
		Checker:        &stubChecker{err: errors.New("boom")},
		Out:            &out,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to check latest release")
	assert.Contains(t, err.Error(), "boom")
}

func TestUpgrade_EmptyTagNameFallsBackToVersion(t *testing.T) {
	// Covers the `if result.TagName == ""` branch: a checker returning a
	// VersionInfo with no TagName must fall back to Version for the download URL.
	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v0.0.1",
		CheckOnly:      true,
		Checker:        &emptyTagChecker{version: "v9.9.9"},
		Out:            &out,
	})
	require.NoError(t, err)
	assert.Equal(t, "v9.9.9", res.TagName, "empty TagName must fall back to Version")
}

// emptyTagChecker returns a VersionInfo with an empty TagName so the
// TagName-fallback branch in Upgrade is exercised.
type emptyTagChecker struct{ version string }

func (c *emptyTagChecker) CheckLatestVersion(_ context.Context) (*VersionInfo, error) {
	return &VersionInfo{Version: c.version}, nil
}

func TestReplaceBinary_Windows_MissingTargetNoOld(t *testing.T) {
	// Covers the `rename current binary to .old` error branch: when target is
	// missing and no .old exists, os.Rename(target, old) fails. replaceBinaryWindows
	// uses only os.Rename/os.Remove so it is testable on any OS.
	dir := t.TempDir()
	source := filepath.Join(dir, "new.exe")
	require.NoError(t, os.WriteFile(source, []byte("new"), 0o755))

	err := replaceBinaryWindows(filepath.Join(dir, "missing.exe"), source)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rename current binary to .old")
}

func TestReplaceBinary_Windows_RestoreOldFails(t *testing.T) {
	// Covers the `restore previous binary from .old` error branch: target is
	// missing, .old exists, but restoring it fails because the directory is
	// read-only (the rename can't write target into the dir).
	if runtime.GOOS == "windows" {
		t.Skip("read-only-dir technique is Unix-only")
	}
	if os.Getuid() == 0 {
		t.Skip("running as root")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "javinizer.exe")
	old := target + ".old"
	require.NoError(t, os.WriteFile(old, []byte("previous"), 0o755))
	// Read-only dir: os.Rename(old, target) cannot create target here.
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	err := replaceBinaryWindows(target, filepath.Join(dir, "new.exe"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "restore previous binary from .old")
}

func TestUpgrade_MalformedChecksums_Aborts(t *testing.T) {
	// Covers the ParseChecksums error branch in downloadAndReplace: checksums.txt
	// is served but does not list the asset, so parsing fails before any download.
	// Checksums for a DIFFERENT asset -> ParseChecksums won't find ours.
	checksums := "deadbeef  some-other-asset\n"
	server := newAssetServer(t, []byte("unused"), checksums)
	defer server.Close()

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v0.0.1",
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.Error(t, err)
	assert.False(t, res.Upgraded)
	assert.Contains(t, err.Error(), "not found in checksums.txt")

	// Running binary untouched.
	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "old", string(got))
}

func TestUpgrade_CreateTempPermissionDenied_Aborts(t *testing.T) {
	// Covers the CreateTemp permission-error branch in downloadAndReplace: the
	// target directory is read-only, so the temp file cannot be created. The
	// checksums download succeeds (proving the flow got past it) before failing.
	if runtime.GOOS == "windows" {
		t.Skip("read-only-dir technique is Unix-only")
	}
	if os.Getuid() == 0 {
		t.Skip("running as root")
	}
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	assetBytes := []byte("new-binary-content")
	sum := sha256.Sum256(assetBytes)
	checksums := fmt.Sprintf("%x  %s\n", sum, asset)
	server := newAssetServer(t, assetBytes, checksums)
	defer server.Close()

	dir := t.TempDir()
	exePath := filepath.Join(dir, "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))
	// Read-only dir: CreateTemp cannot write here.
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v0.0.1",
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.Error(t, err)
	assert.False(t, res.Upgraded)
	assert.Contains(t, err.Error(), "no write permission")
}

func TestUpgrade_ReplaceBinaryFailure_Aborts(t *testing.T) {
	// Covers the ReplaceBinary error branch: the checksums + asset download +
	// verify all succeed, but the final binary replace fails because the target
	// directory is read-only. (The Upgrade-level path hits CreateTemp first when
	// the dir is locked; this direct call isolates ReplaceBinary's own error
	// branch, which downloadAndReplace surfaces unchanged.)
	if runtime.GOOS == "windows" {
		t.Skip("read-only-dir technique is Unix-only")
	}
	if os.Getuid() == 0 {
		t.Skip("running as root")
	}
	dir := t.TempDir()
	target := filepath.Join(dir, "javinizer")
	source := filepath.Join(dir, "new")
	require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))
	require.NoError(t, os.WriteFile(source, []byte("new"), 0o755))
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	err := ReplaceBinary(target, source)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "permission denied")
}

func TestInstallUpgradeRejectsUnsupportedTargetBeforeDiscovery(t *testing.T) {
	opts, out := upgradeTargetTestOptions(t)
	result, err := installUpgrade(context.Background(), opts, &UpgradeResult{},
		&versionInfo{Version: "v2.0.0"}, upgradeTarget{
			goos: "freebsd", goarch: "amd64",
			locateExecutable: func(override string) (string, error) {
				t.Fatal("unsupported release target must not discover the executable")
				return "", nil
			},
		})
	require.EqualError(t, err, "no release asset for freebsd/amd64")
	require.Nil(t, result)
	require.Empty(t, out.String())
}

func TestInstallUpgradeReportsExecutableDiscoveryFailure(t *testing.T) {
	opts, out := upgradeTargetTestOptions(t)
	dir := t.TempDir()
	missing := filepath.Join(dir, "executable-link")
	target := filepath.Join(dir, "javinizer")
	original := []byte("installed binary")
	require.NoError(t, os.WriteFile(target, original, 0600))
	var lookupErr error
	lookups := 0
	result, err := installUpgrade(context.Background(), opts, &UpgradeResult{},
		&versionInfo{Version: "v2.0.0"}, upgradeTarget{
			goos: "linux", goarch: "amd64",
			locateExecutable: func(override string) (string, error) {
				return resolveExePathWithExecutable(override, func() (string, error) {
					lookups++
					// Mirror the empty path returned by failed executable discovery.
					_, lookupErr = os.Lstat(missing)
					return "", lookupErr
				})
			},
		})
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.ErrorIs(t, err, lookupErr)
	require.EqualError(t, err, "locate running binary: "+lookupErr.Error())
	require.Nil(t, result)
	require.Equal(t, 1, lookups)
	require.Empty(t, out.String())
	got, err := os.ReadFile(target)
	require.NoError(t, err)
	require.Equal(t, original, got)
}

func upgradeTargetTestOptions(t *testing.T) (UpgradeOptions, *bytes.Buffer) {
	t.Helper()
	out := &bytes.Buffer{}
	return resolveUpgradeDefaults(UpgradeOptions{
		CurrentVersion: "v1.0.0",
		Out:            out,
		HTTPClient: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("install must not start a download when its local target cannot be selected")
			return nil, nil
		})},
	}), out
}

func TestReplaceBinaryWindowsRollbackFailurePreservesRecoveryFiles(t *testing.T) {
	t.Parallel()

	for _, interrupted := range []bool{false, true} {
		name := "installed binary"
		if interrupted {
			name = "recover interrupted upgrade first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			target := filepath.Join(dir, "javinizer recovery.exe")
			old := target + ".old"
			source := filepath.Join(dir, "new replacement.exe")
			original := []byte("previous working executable")
			replacement := []byte("new replacement executable")
			originalPath := target
			if interrupted {
				originalPath = old
			}
			require.NoError(t, os.WriteFile(originalPath, original, 0o700))
			require.NoError(t, os.WriteFile(source, replacement, 0o700))
			// File.Stat captures identity from a handle. On Windows, os.Stat
			// can defer identity lookup until SameFile, after the path moved.
			snapshotIdentity := func(path string) os.FileInfo {
				t.Helper()
				file, openErr := os.Open(path)
				require.NoError(t, openErr)
				info, statErr := file.Stat()
				closeErr := file.Close() // release the handle before any rename
				require.NoError(t, statErr)
				require.NoError(t, closeErr)
				return info
			}
			originalInfo := snapshotIdentity(originalPath)
			sourceInfo := snapshotIdentity(source)

			installFailure := errors.New("fixture replacement rename rejected")
			rollbackFailure := errors.New("fixture rollback rename rejected")
			installErr := &os.LinkError{Op: "rename", Old: source, New: target, Err: installFailure}
			rollbackErr := &os.LinkError{Op: "rename", Old: old, New: target, Err: rollbackFailure}
			type renameAttempt struct{ from, to string }
			wantAttempts := []renameAttempt{{target, old}, {source, target}, {old, target}}
			if interrupted {
				wantAttempts = append([]renameAttempt{{old, target}}, wantAttempts...)
			}
			var attempts []renameAttempt
			err := replaceBinaryWindowsWithRename(target, source, func(from, to string) error {
				attempts = append(attempts, renameAttempt{from, to})
				require.LessOrEqual(t, len(attempts), len(wantAttempts), "no rename may follow a failed rollback")
				require.Equal(t, wantAttempts[len(attempts)-1], attempts[len(attempts)-1])
				switch len(attempts) {
				case len(wantAttempts) - 1, len(wantAttempts):
					// The preceding renames are real: both install and rollback
					// fail with the original binary already safe at .old.
					retained, readErr := os.ReadFile(old)
					require.NoError(t, readErr)
					require.Equal(t, original, retained)
					require.NoFileExists(t, target)
					if len(attempts) == len(wantAttempts)-1 {
						return installErr
					}
					return rollbackErr
				default:
					return os.Rename(from, to)
				}
			})

			require.Equal(t, wantAttempts, attempts)
			require.ErrorIs(t, err, installFailure, "the install failure must remain the primary wrapped cause")
			require.NotErrorIs(t, err, rollbackFailure, "rollback failure is a recovery diagnostic, not the primary cause")
			var wrapped *os.LinkError
			require.ErrorAs(t, err, &wrapped)
			require.Same(t, installErr, wrapped)
			require.EqualError(t, err, "install new binary: "+installErr.Error()+
				" (rollback also failed: "+rollbackErr.Error()+"; previous binary preserved at "+old+" — rename it back manually)")

			// Failed rollback must not fall through to successful-install cleanup.
			// Retain both original inodes, modes and bytes for manual recovery/retry.
			require.NoFileExists(t, target)
			for _, file := range []struct {
				path     string
				contents []byte
				before   os.FileInfo
			}{
				{old, original, originalInfo},
				{source, replacement, sourceInfo},
			} {
				after := snapshotIdentity(file.path)
				require.True(t, os.SameFile(file.before, after), "recovery file must preserve its inode: %s", file.path)
				require.Equal(t, file.before.Mode(), after.Mode())
				retained, readErr := os.ReadFile(file.path)
				require.NoError(t, readErr)
				require.Equal(t, file.contents, retained)
			}
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 2, "only the original backup and replacement source should remain")
			require.Equal(t, filepath.Base(old), entries[0].Name())
			require.Equal(t, filepath.Base(source), entries[1].Name())
		})
	}
}

// stagingFailureFile retains the real file for writes, descriptor ownership,
// hashing and removal. Only the selected persistence operation reports failure.
type stagingFailureFile struct {
	*os.File
	syncErr, closeErr error
	events            *[]string
	syncContents      []byte
	syncReadErr       error
}

func (f *stagingFailureFile) Sync() error {
	*f.events = append(*f.events, "sync")
	f.syncContents, f.syncReadErr = os.ReadFile(f.Name())
	if f.syncErr != nil {
		return &os.PathError{Op: "sync", Path: f.Name(), Err: f.syncErr}
	}
	return f.File.Sync()
}

func (f *stagingFailureFile) Close() error {
	*f.events = append(*f.events, "close")
	if err := f.File.Close(); err != nil {
		return err
	}
	if f.closeErr != nil {
		return &os.PathError{Op: "close", Path: f.Name(), Err: f.closeErr}
	}
	return nil
}

func TestUpgradeStagingFailuresPreserveInstalledBinary(t *testing.T) {
	// The debug logger is shared; these cases must not run in parallel.
	logger := logging.WithField("test", t.Name()).Logger
	level := logger.GetLevel()
	logger.SetLevel(logrus.DebugLevel)
	t.Cleanup(func() { logger.SetLevel(level) })

	syncFailure := errors.New("fixture flush rejected")
	closeFailure := errors.New("fixture close rejected")
	for _, tc := range []struct {
		name              string
		syncErr, closeErr error
		wantErr           error
		wantMessage       string
		wantEvents        []string
		wantCloseLog      bool
	}{
		{
			name: "flush fails", syncErr: syncFailure, wantErr: syncFailure,
			wantMessage: "flush asset", wantEvents: []string{"create", "download", "sync", "close"},
		},
		{
			name: "explicit close fails", closeErr: closeFailure, wantErr: closeFailure,
			wantMessage: "close asset", wantEvents: []string{"create", "download", "sync", "close", "close"},
		},
		{
			name: "cleanup close does not mask flush failure", syncErr: syncFailure, closeErr: closeFailure,
			wantErr: syncFailure, wantMessage: "flush asset", wantCloseLog: true,
			wantEvents: []string{"create", "download", "sync", "close"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "javinizer")
			original := []byte("previous executable")
			require.NoError(t, os.WriteFile(target, original, 0o700))
			before, err := os.Stat(target)
			require.NoError(t, err)
			payload := []byte("verified replacement executable")
			asset := "fixture-asset"
			checksum := fmt.Sprintf("%x  %s\n", sha256.Sum256(payload), asset)
			var events, requests []string
			var stage *stagingFailureFile
			client := &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
				requests = append(requests, r.URL.Path)
				body := []byte(checksum)
				if strings.HasSuffix(r.URL.Path, "/"+asset) {
					require.NotNil(t, stage)
					events = append(events, "download")
					body = payload
				} else {
					require.Equal(t, "/fixture/repo/releases/download/v99.0.0/checksums.txt", r.URL.Path)
					require.Nil(t, stage, "checksums must be fetched before creating the stage")
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}
			var out, log bytes.Buffer
			restoreOutput := logging.SetOutput(&log)
			t.Cleanup(restoreOutput)
			err = downloadAndReplaceWithStagingFile(context.Background(), UpgradeOptions{
				Repo: "fixture/repo", DownloadBaseURL: "https://offline.invalid", HTTPClient: client, Out: &out,
			}, target, "v99.0.0", asset, func(stageDir, pattern string) (upgradeStagingFile, error) {
				require.Equal(t, dir, stageDir, "atomic publication requires the target filesystem")
				require.Equal(t, ".javinizer-upgrade-*.tmp", pattern)
				require.Nil(t, stage, "only one staging resource may be allocated")
				file, createErr := os.CreateTemp(stageDir, pattern)
				require.NoError(t, createErr)
				stage = &stagingFailureFile{File: file, syncErr: tc.syncErr, closeErr: tc.closeErr, events: &events}
				t.Cleanup(func() { _ = file.Close() })
				events = append(events, "create")
				return stage, nil
			})
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorContains(t, err, tc.wantMessage)
			var fileErr *os.PathError
			require.ErrorAs(t, err, &fileErr)
			require.Equal(t, stage.Name(), fileErr.Path)
			require.Equal(t, tc.wantEvents, events)
			require.NoError(t, stage.syncReadErr)
			require.Equal(t, payload, stage.syncContents, "flush must run only after the full payload has been written")
			require.Equal(t, []string{
				"/fixture/repo/releases/download/v99.0.0/checksums.txt",
				"/fixture/repo/releases/download/v99.0.0/" + asset,
			}, requests)
			if tc.wantCloseLog {
				require.Contains(t, log.String(), "closing temp upgrade file:")
				require.Contains(t, log.String(), closeFailure.Error())
				require.False(t, errors.Is(err, closeFailure), "cleanup must not replace the primary failure")
			} else {
				require.NotContains(t, log.String(), "closing temp upgrade file:", "an already-closed file must not produce a cleanup error")
			}
			require.NotContains(t, log.String(), "Checksum verified", "a non-durable stage must not advance to verification")
			require.NotContains(t, out.String(), "Installing...")
			_, err = stage.File.Write([]byte("closed"))
			require.ErrorIs(t, err, os.ErrClosed, "failure must release the real staging descriptor")
			require.NoFileExists(t, stage.Name())
			after, err := os.Stat(target)
			require.NoError(t, err)
			require.True(t, os.SameFile(before, after), "failure must not replace the installed inode")
			require.Equal(t, before.Mode(), after.Mode())
			retained, err := os.ReadFile(target)
			require.NoError(t, err)
			require.Equal(t, original, retained)
			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Len(t, entries, 1, "failure must leave neither a stage nor a backup")
			require.Equal(t, filepath.Base(target), entries[0].Name())
		})
	}
}

func TestUpgrade_FullReplace(t *testing.T) {
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	assetBytes := []byte("new-binary-content")
	sum := sha256.Sum256(assetBytes)
	checksums := fmt.Sprintf("%x  %s\n", sum, asset)
	server := newAssetServer(t, assetBytes, checksums)
	defer server.Close()

	exePath := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(exePath, []byte("old"), 0o755))

	var out bytes.Buffer
	res, err := Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion:  "v0.0.1",
		DownloadBaseURL: server.URL,
		HTTPClient:      server.Client(),
		Checker:         &stubChecker{version: "v9.9.9"},
		ExePath:         exePath,
		Out:             &out,
	})
	require.NoError(t, err)
	assert.True(t, res.Upgraded)
	assert.Equal(t, "v9.9.9", res.LatestVersion)
	assert.Equal(t, asset, res.AssetName)

	got, err := os.ReadFile(exePath)
	require.NoError(t, err)
	assert.Equal(t, "new-binary-content", string(got))
}
