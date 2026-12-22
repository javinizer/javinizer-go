package update

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/system"
)

const (
	defaultDownloadBase = "https://github.com"
	maxAssetSize        = 256 * 1024 * 1024
	maxChecksumSize     = 1 * 1024 * 1024
)

// InstallMethod describes how the running binary was installed, so the self-upgrade can defer to the right package manager instead of clobbering a managed install.
type InstallMethod int

const (
	// InstallMethodManual covers a direct binary download or build-from-source.
	InstallMethodManual InstallMethod = iota
	// InstallMethodHomebrew means the binary lives under a Homebrew Cellar; self-replacing it would diverge from brew's bookkeeping, so we hand off.
	InstallMethodHomebrew
	// InstallMethodScoop means the binary lives under a Scoop apps dir; self-replacing it would diverge from scoop's manifest, so we hand off.
	InstallMethodScoop
)

// String returns a human-readable label for the install method.
func (m InstallMethod) String() string {
	switch m {
	case InstallMethodHomebrew:
		return "homebrew"
	case InstallMethodScoop:
		return "scoop"
	default:
		return "manual"
	}
}

// AssetName returns the release asset filename for the given GOOS/GOARCH.
func AssetName(goos, goarch string) (string, error) {
	switch goos {
	case "darwin":
		return "javinizer-darwin-universal", nil
	case "linux":
		switch goarch {
		case "amd64", "arm64":
			return "javinizer-linux-" + goarch, nil
		}
	case "windows":
		if goarch == "amd64" {
			return "javinizer-windows-amd64.exe", nil
		}
	}
	return "", fmt.Errorf("no release asset for %s/%s", goos, goarch)
}

// DetectInstallMethod inspects the running executable path to guess how javinizer was installed.
func DetectInstallMethod(exePath string) InstallMethod {
	p := strings.ToLower(filepath.ToSlash(exePath))
	if strings.Contains(p, "/cellar/javinizer") || strings.Contains(p, "/linuxbrew/") && strings.Contains(p, "/cellar/") {
		return InstallMethodHomebrew
	}
	if strings.Contains(p, "/scoop/apps/javinizer") {
		return InstallMethodScoop
	}
	return InstallMethodManual
}

// ParseChecksums extracts the SHA256 hash for assetName from the contents of a checksums.txt file (sha256sum output: "<hash> <name>" or "<hash> *<name>").
func ParseChecksums(data []byte, assetName string) (string, error) {
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		hash := fields[0]
		for _, f := range fields[1:] {
			if f == assetName || strings.TrimPrefix(f, "*") == assetName {
				return hash, nil
			}
		}
	}
	return "", fmt.Errorf("checksum for %s not found in checksums.txt", assetName)
}

// UpgradeOptions configures an Upgrade run.
type UpgradeOptions struct {
	CurrentVersion  string
	Force           bool
	CheckOnly       bool
	PreRelease      bool
	Repo            string
	APIBaseURL      string
	DownloadBaseURL string
	HTTPClient      *http.Client
	Checker         Checker
	ExePath         string
	Out             io.Writer
	Environment     system.Environment
}

// UpgradeResult is the outcome of an Upgrade run.
type UpgradeResult struct {
	CurrentVersion     string
	LatestVersion      string
	TagName            string
	AssetName          string
	UpToDate           bool
	Upgraded           bool
	Handoff            bool
	InstallMethod      InstallMethod
	InstallEnvironment system.Environment
}

// Upgrade checks for, downloads, and applies the latest release, replacing the running binary in place.
func Upgrade(ctx context.Context, opts UpgradeOptions) (*UpgradeResult, error) {
	opts = resolveUpgradeDefaults(opts)
	out := opts.Out

	if opts.CurrentVersion == "" {
		return nil, errors.New("current version is required")
	}

	chk := opts.Checker
	if chk == nil {
		chk = newGitHubCheckerWithBaseURL(opts.Repo, opts.APIBaseURL)
	}
	if opts.PreRelease {
		if pc, ok := chk.(PreReleaseChecker); ok {
			pc.SetPreRelease(true)
		}
	}

	logging.Infof("Checking for the latest release (current: %s)", opts.CurrentVersion)
	latest, err := chk.CheckLatestVersion(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to check latest release: %w", err)
	}

	result := &UpgradeResult{
		CurrentVersion: opts.CurrentVersion,
		LatestVersion:  latest.Version,
		TagName:        latest.TagName,
	}
	if result.TagName == "" {
		result.TagName = latest.Version
	}

	cmp := CompareVersions(opts.CurrentVersion, latest.Version)
	result.UpToDate = cmp >= 0

	if opts.CheckOnly {
		if result.UpToDate {
			_, _ = fmt.Fprintf(out, "Already up to date: %s\n", opts.CurrentVersion)
		} else {
			_, _ = fmt.Fprintf(out, "Update available: %s (current: %s)\n", latest.Version, opts.CurrentVersion)
		}
		return result, nil
	}

	if result.UpToDate && !opts.Force {
		_, _ = fmt.Fprintf(out, "Already up to date: %s\n", opts.CurrentVersion)
		return result, nil
	}

	result.InstallEnvironment = opts.Environment

	if opts.Environment == system.EnvironmentDocker || opts.Environment == system.EnvironmentDesktop {
		result.Handoff = true
		_, _ = fmt.Fprintf(out, "%s\n", system.UpgradeInstructions(opts.Environment))
		return result, nil
	}

	return installUpgrade(ctx, opts, result, latest, upgradeTarget{goos: runtime.GOOS, goarch: runtime.GOARCH, locateExecutable: resolveExePath})
}

type upgradeTarget struct {
	goos, goarch     string
	locateExecutable func(override string) (string, error)
}

func installUpgrade(ctx context.Context, opts UpgradeOptions, result *UpgradeResult, latest *versionInfo, target upgradeTarget) (*UpgradeResult, error) {
	asset, err := AssetName(target.goos, target.goarch)
	if err != nil {
		return nil, err
	}
	result.AssetName = asset

	exePath, err := target.locateExecutable(opts.ExePath)
	if err != nil {
		return nil, fmt.Errorf("locate running binary: %w", err)
	}
	method := DetectInstallMethod(exePath)
	result.InstallMethod = method
	switch method {
	case InstallMethodHomebrew:
		result.Handoff = true
		_, _ = fmt.Fprintf(opts.Out, "Javinizer was installed with Homebrew.\n")
		_, _ = fmt.Fprintf(opts.Out, "Run `brew upgrade javinizer` to update (self-upgrade would break brew's bookkeeping).\n")
		return result, nil
	case InstallMethodScoop:
		result.Handoff = true
		_, _ = fmt.Fprintf(opts.Out, "Javinizer was installed with Scoop.\n")
		_, _ = fmt.Fprintf(opts.Out, "Run `scoop update javinizer` to update (self-upgrade would break scoop's manifest).\n")
		return result, nil
	}

	if result.UpToDate && opts.Force {
		_, _ = fmt.Fprintf(opts.Out, "Reinstalling %s (forced)...\n", latest.Version)
	} else {
		_, _ = fmt.Fprintf(opts.Out, "Upgrading %s -> %s\n", opts.CurrentVersion, latest.Version)
	}
	if latest.Prerelease || IsPrerelease(latest.Version) {
		_, _ = fmt.Fprintf(opts.Out, "Note: %s is a prerelease.\n", latest.Version)
	}

	if err := downloadAndReplace(ctx, opts, exePath, result.TagName, asset); err != nil {
		return result, err
	}

	result.Upgraded = true
	_, _ = fmt.Fprintf(opts.Out, "Upgraded to %s. Restart any running javinizer processes to use the new version.\n", latest.Version)
	return result, nil
}

func resolveUpgradeDefaults(opts UpgradeOptions) UpgradeOptions {
	if opts.Repo == "" {
		opts.Repo = defaultRepo
	}
	if opts.APIBaseURL == "" {
		opts.APIBaseURL = "https://api.github.com"
	}
	if opts.DownloadBaseURL == "" {
		opts.DownloadBaseURL = defaultDownloadBase
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 5 * time.Minute}
	}
	if opts.Out == nil {
		opts.Out = os.Stdout
	}
	return opts
}

func resolveExePath(override string) (string, error) {
	return resolveExePathWithExecutable(override, os.Executable)
}

func resolveExePathWithExecutable(override string, executable func() (string, error)) (string, error) {
	p := override
	if p == "" {
		var err error
		p, err = executable()
		if err != nil {
			return "", err
		}
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		//nolint:nilerr // intentional fallback: a resolution error is not fatal here.
		return p, nil
	}
	return resolved, nil
}

func downloadAndReplace(ctx context.Context, opts UpgradeOptions, exePath, tag, asset string) error {
	return downloadAndReplaceWithStagingFile(ctx, opts, exePath, tag, asset, func(dir, pattern string) (upgradeStagingFile, error) {
		return os.CreateTemp(dir, pattern)
	})
}

type upgradeStagingFile interface {
	io.Writer
	Name() string
	Sync() error
	Close() error
}

func downloadAndReplaceWithStagingFile(ctx context.Context, opts UpgradeOptions, exePath, tag, asset string, createTemp func(string, string) (upgradeStagingFile, error)) error {
	out := opts.Out
	dir := filepath.Dir(exePath)

	assetURL := fmt.Sprintf("%s/%s/releases/download/%s/%s", opts.DownloadBaseURL, opts.Repo, tag, asset)
	checksumURL := fmt.Sprintf("%s/%s/releases/download/%s/checksums.txt", opts.DownloadBaseURL, opts.Repo, tag)

	_, _ = fmt.Fprintf(out, "Downloading checksums...\n")
	var checksums bytes.Buffer
	if err := DownloadTo(ctx, opts.HTTPClient, checksumURL, &checksums, maxChecksumSize); err != nil {
		return fmt.Errorf("download checksums: %w", err)
	}
	expected, err := ParseChecksums(checksums.Bytes(), asset)
	if err != nil {
		return err
	}

	tmp, err := createTemp(dir, ".javinizer-upgrade-*.tmp")
	if err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("no write permission to %s — re-run with sudo, or install via Homebrew/Scoop", dir)
		}
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if err := tmp.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			logging.Debugf("closing temp upgrade file: %v", err)
		}
		_ = os.Remove(tmpPath)
	}()

	_, _ = fmt.Fprintf(out, "Downloading %s...\n", asset)
	if err := DownloadTo(ctx, opts.HTTPClient, assetURL, tmp, maxAssetSize); err != nil {
		return fmt.Errorf("download asset: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		return fmt.Errorf("flush asset: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close asset: %w", err)
	}

	if err := VerifyFileSHA256(tmpPath, expected); err != nil {
		return err
	}

	//nolint:gosec // G302: the downloaded binary must be executable (0o755) to run.
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("chmod asset: %w", err)
	}

	_, _ = fmt.Fprintf(out, "Installing...\n")
	if err := ReplaceBinary(exePath, tmpPath); err != nil {
		return err
	}
	return nil
}

// DownloadTo streams a URL into w, capping the total bytes read at maxSize.
func DownloadTo(ctx context.Context, client *http.Client, url string, w io.Writer, maxSize int64) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing non-HTTPS download URL: %s", req.URL.Redacted())
	}
	req.Header.Set("User-Agent", "Javinizer-Updater")
	req.Header.Set("Accept", "application/octet-stream")

	safeClient := *client
	baseRedirect := safeClient.CheckRedirect
	safeClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("refusing non-HTTPS redirect URL: %s", req.URL.Redacted())
		}
		if baseRedirect != nil {
			return baseRedirect(req, via)
		}
		if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		return nil
	}

	resp, err := safeClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = httpclient.DrainAndClose(resp.Body) }()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d for %s", resp.StatusCode, url)
	}
	n, err := io.Copy(w, io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return fmt.Errorf("read body: %w", err)
	}
	if n > maxSize {
		return fmt.Errorf("response exceeds maximum size of %d bytes for %s", maxSize, url)
	}
	return nil
}

// VerifyFileSHA256 reads the file at path and compares its SHA256 to expected.
func VerifyFileSHA256(path, expected string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open downloaded asset: %w", err)
	}
	defer func() { _ = f.Close() }()

	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return fmt.Errorf("hash asset: %w", err)
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if !strings.EqualFold(actual, expected) {
		return fmt.Errorf("checksum mismatch: expected %s, got %s — refusing to install", expected, actual)
	}
	logging.Debugf("Checksum verified for %s", filepath.Base(path))
	return nil
}

// ReplaceBinary atomically replaces the binary at target with the file at source.
func ReplaceBinary(target, source string) error {
	if runtime.GOOS == "windows" {
		return replaceBinaryWindows(target, source)
	}
	return replaceBinaryUnix(target, source)
}

func replaceBinaryUnix(target, source string) error {
	if err := os.Rename(source, target); err != nil {
		if os.IsPermission(err) {
			return fmt.Errorf("permission denied replacing %s — re-run with sudo, or install via Homebrew/Scoop", target)
		}
		return fmt.Errorf("replace binary: %w", err)
	}
	return nil
}

func replaceBinaryWindows(target, source string) error {
	return replaceBinaryWindowsWithRename(target, source, os.Rename)
}

func replaceBinaryWindowsWithRename(target, source string, rename func(string, string) error) error {
	old := target + ".old"

	if _, err := os.Stat(target); os.IsNotExist(err) {
		if _, err := os.Stat(old); err == nil {
			if err := rename(old, target); err != nil {
				return fmt.Errorf("restore previous binary from .old: %w", err)
			}
		}
	}

	_ = os.Remove(old)
	if err := rename(target, old); err != nil {
		return fmt.Errorf("rename current binary to .old: %w", err)
	}
	if err := rename(source, target); err != nil {
		if rbErr := rename(old, target); rbErr != nil {
			return fmt.Errorf("install new binary: %w (rollback also failed: %v; previous binary preserved at %s — rename it back manually)", err, rbErr, old)
		}
		return fmt.Errorf("install new binary: %w", err)
	}
	_ = os.Remove(old)
	return nil
}
