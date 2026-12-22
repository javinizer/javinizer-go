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
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/system"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubChecker struct {
	version, tag string
	noTag        bool
	err          error
}

func (s *stubChecker) CheckLatestVersion(_ context.Context) (*VersionInfo, error) {
	if s.err != nil {
		return nil, s.err
	}
	tag := s.tag
	if tag == "" && !s.noTag {
		tag = s.version
	}
	return &VersionInfo{Version: s.version, TagName: tag}, nil
}

type rejectedDownloadTransport struct{ calls atomic.Int32 }

func (r *rejectedDownloadTransport) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls.Add(1)
	return nil, os.ErrPermission
}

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

func validAssetServer(t *testing.T, payload []byte) (*httptest.Server, string) {
	t.Helper()
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)
	checksums := fmt.Sprintf("%x  %s\n", sha256.Sum256(payload), asset)
	srv := newAssetServer(t, payload, checksums)
	t.Cleanup(srv.Close)
	return srv, asset
}

func writeFakeExe(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "javinizer")
	require.NoError(t, os.WriteFile(p, []byte("old"), 0o755))
	return p
}

func TestAssetNameAndInstallMethod(t *testing.T) {
	for _, tc := range []struct {
		goos, goarch, want string
		wantErr            bool
	}{
		{"darwin", "amd64", "javinizer-darwin-universal", false},
		{"darwin", "arm64", "javinizer-darwin-universal", false},
		{"linux", "amd64", "javinizer-linux-amd64", false},
		{"linux", "arm64", "javinizer-linux-arm64", false},
		{"windows", "amd64", "javinizer-windows-amd64.exe", false},
		{"windows", "arm64", "", true},
		{"linux", "386", "", true},
		{"freebsd", "amd64", "", true},
	} {
		got, err := AssetName(tc.goos, tc.goarch)
		if tc.wantErr {
			assert.Error(t, err)
		} else {
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		}
	}

	assert.Equal(t, "manual", InstallMethodManual.String())
	assert.Equal(t, "homebrew", InstallMethodHomebrew.String())
	assert.Equal(t, "scoop", InstallMethodScoop.String())
}

func TestUpgrade_HandoffsAndCheckOnly(t *testing.T) {
	for _, tc := range []struct {
		name        string
		opts        UpgradeOptions
		wantHandoff bool
		wantUpTo    bool
		wantMethod  InstallMethod
		wantEnv     system.Environment
		wantOut     string
	}{
		{"homebrew", UpgradeOptions{CurrentVersion: "v0.0.1", Checker: &stubChecker{version: "v9.9.9"}, ExePath: "/opt/homebrew/Cellar/javinizer/1.0.0/bin/javinizer"}, true, false, InstallMethodHomebrew, "", "brew upgrade javinizer"},
		{"desktop", UpgradeOptions{CurrentVersion: "v0.0.1", Checker: &stubChecker{version: "v9.9.9"}, ExePath: "/Applications/Javinizer.app/Contents/MacOS/javinizer", Environment: system.EnvironmentDesktop}, true, false, 0, system.EnvironmentDesktop, "releases"},
		{"docker up-to-date", UpgradeOptions{CurrentVersion: "v9.9.9", Checker: &stubChecker{version: "v9.9.9"}, Environment: system.EnvironmentDocker}, false, true, 0, "", "Already up to date"},
		{"scoop", UpgradeOptions{CurrentVersion: "v0.0.1", Checker: &stubChecker{version: "v9.9.9"}, ExePath: "C:/Users/me/scoop/apps/javinizer/current/javinizer.exe"}, true, false, InstallMethodScoop, "", "scoop update javinizer"},
		{"empty tag fallback", UpgradeOptions{CurrentVersion: "v0.0.1", CheckOnly: true, Checker: &stubChecker{version: "v9.9.9", noTag: true}}, false, false, 0, "", "v9.9.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			tc.opts.Out = &out
			res, err := Upgrade(context.Background(), tc.opts)
			require.NoError(t, err)
			assert.Equal(t, tc.wantHandoff, res.Handoff)
			assert.Equal(t, tc.wantUpTo, res.UpToDate)
			assert.False(t, res.Upgraded)
			if tc.wantMethod != 0 {
				assert.Equal(t, tc.wantMethod, res.InstallMethod)
			}
			if tc.wantEnv != "" {
				assert.Equal(t, tc.wantEnv, res.InstallEnvironment)
			}
			assert.Contains(t, out.String(), tc.wantOut)
			if tc.name == "empty tag fallback" {
				assert.Equal(t, "v9.9.9", res.TagName)
			}
		})
	}

	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	for _, tc := range []struct {
		name, current, latest, uri, body, out string
		pre, upToDate                         bool
	}{
		{"new stable", "v1.0.0", "v2.0.0", "/repos/fixture/repo/releases/latest", `{"tag_name":"v2.0.0","name":"Ignored","prerelease":false}`, "Update available: v2.0.0 (current: v1.0.0)\n", false, false},
		{"already current", "v2.0.0", "v2.0.0", "/repos/fixture/repo/releases/latest", `{"tag_name":"v2.0.0","prerelease":false}`, "Already up to date: v2.0.0\n", false, true},
		{"prerelease opt in", "v2.0.0", "v3.0.0-rc1", "/repos/fixture/repo/releases?per_page=1", `[{"tag_name":"v3.0.0-rc1","prerelease":true}]`, "Update available: v3.0.0-rc1 (current: v2.0.0)\n", true, false},
	} {
		t.Run("real-checker/"+tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "javinizer")
			require.NoError(t, os.WriteFile(target, []byte("keep"), 0o600))
			var reqs atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqs.Add(1)
				assert.Equal(t, tc.uri, r.URL.RequestURI())
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			dl := &rejectedDownloadTransport{}
			var out bytes.Buffer
			res, err := Upgrade(context.Background(), UpgradeOptions{
				CurrentVersion: tc.current, CheckOnly: true, PreRelease: tc.pre,
				Repo: "fixture/repo", APIBaseURL: srv.URL, DownloadBaseURL: "https://downloads.invalid",
				HTTPClient: &http.Client{Transport: dl}, ExePath: target, Out: &out,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.latest, res.LatestVersion)
			assert.Equal(t, tc.upToDate, res.UpToDate)
			assert.Equal(t, tc.out, out.String())
			assert.EqualValues(t, 1, reqs.Load())
			assert.Zero(t, dl.calls.Load())
		})
	}
}

func TestUpgrade_FullReplace(t *testing.T) {
	server, asset := validAssetServer(t, []byte("new-binary-content"))
	exePath := writeFakeExe(t)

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

func TestUpgrade_ForceAndPreRelease(t *testing.T) {
	for _, tc := range []struct {
		name, cur, latest, wantOut string
		force, pre                 bool
		payload                    []byte
	}{
		{"force reinstall", "v9.9.9", "v9.9.9", "forced", true, false, []byte("reinstalled")},
		{"prerelease", "v1.0.0", "v1.1.0-rc1", "prerelease", false, true, []byte("rc-binary")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := validAssetServer(t, tc.payload)
			exePath := writeFakeExe(t)
			var out bytes.Buffer
			res, err := Upgrade(context.Background(), UpgradeOptions{
				CurrentVersion: tc.cur, Force: tc.force, PreRelease: tc.pre,
				DownloadBaseURL: srv.URL, HTTPClient: srv.Client(),
				Checker: &stubChecker{version: tc.latest}, ExePath: exePath, Out: &out,
			})
			require.NoError(t, err)
			assert.True(t, res.Upgraded)
			assert.Contains(t, out.String(), tc.wantOut)
			got, err := os.ReadFile(exePath)
			require.NoError(t, err)
			assert.Equal(t, tc.payload, got)
		})
	}
}

func TestUpgrade_ErrorAborts(t *testing.T) {
	asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)

	_, err = Upgrade(context.Background(), UpgradeOptions{CurrentVersion: ""})
	require.ErrorContains(t, err, "current version is required")

	_, err = Upgrade(context.Background(), UpgradeOptions{
		CurrentVersion: "v0.0.1", Checker: &stubChecker{err: errors.New("boom")}, Out: io.Discard,
	})
	require.ErrorContains(t, err, "failed to check latest release")
	require.ErrorContains(t, err, "boom")

	for _, tc := range []struct {
		name    string
		handler http.HandlerFunc
		wantErr string
	}{
		{"checksum mismatch", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				_, _ = fmt.Fprintf(w, "deadbeef  %s\n", asset)
				return
			}
			_, _ = w.Write([]byte("new-binary-content"))
		}, "checksum mismatch"},
		{"checksums 404", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte("unused"))
		}, "download checksums"},
		{"asset 404", func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				_, _ = fmt.Fprintf(w, "%x  %s\n", sha256.Sum256([]byte("x")), asset)
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}, "download asset"},
		{"malformed checksums", func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("deadbeef  some-other-asset\n"))
		}, "not found in checksums.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(tc.handler)
			defer srv.Close()
			exePath := writeFakeExe(t)
			res, err := Upgrade(context.Background(), UpgradeOptions{
				CurrentVersion: "v0.0.1", DownloadBaseURL: srv.URL, HTTPClient: srv.Client(),
				Checker: &stubChecker{version: "v9.9.9"}, ExePath: exePath, Out: io.Discard,
			})
			require.ErrorContains(t, err, tc.wantErr)
			assert.False(t, res.Upgraded)
			got, err := os.ReadFile(exePath)
			require.NoError(t, err)
			assert.Equal(t, "old", string(got))
		})
	}

	t.Run("staging failure never downloads asset", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "not-a-directory")
		require.NoError(t, os.WriteFile(parent, []byte("preserve"), 0o600))
		calls := 0
		client := &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
			calls++
			require.True(t, strings.HasSuffix(r.URL.Path, "/checksums.txt"))
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(strings.Repeat("0", 64) + "  fixture-asset\n"))}, nil
		})}
		err := downloadAndReplace(context.Background(), UpgradeOptions{
			Repo: "fixture/repo", DownloadBaseURL: "https://offline.invalid", HTTPClient: client, Out: io.Discard,
		}, filepath.Join(parent, "javinizer"), "v99.0.0", "fixture-asset")
		require.ErrorContains(t, err, "create temp file")
		assert.Equal(t, 1, calls)
	})
}

func TestDownloadToVerifyAndResolve(t *testing.T) {
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("data")) }))
	defer httpSrv.Close()
	var buf bytes.Buffer
	require.ErrorContains(t, DownloadTo(context.Background(), httpSrv.Client(), httpSrv.URL+"/a", &buf, 1024), "non-HTTPS")
	assert.Empty(t, buf.Bytes())

	redirToHTTP := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpSrv.URL+"/a", http.StatusFound)
	}))
	defer redirToHTTP.Close()
	require.ErrorContains(t, DownloadTo(context.Background(), redirToHTTP.Client(), redirToHTTP.URL+"/a", &buf, 1024), "non-HTTPS redirect")

	oversize := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(bytes.Repeat([]byte("x"), 100)) }))
	defer oversize.Close()
	require.ErrorContains(t, DownloadTo(context.Background(), oversize.Client(), oversize.URL, &buf, 50), "exceeds maximum size")

	called := false
	chainSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer chainSrv.Close()
	c := chainSrv.Client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { called = true; return nil }
	buf.Reset()
	require.NoError(t, DownloadTo(context.Background(), c, chainSrv.URL+"/a", &buf, 1024))
	assert.True(t, called)
	assert.Equal(t, "ok", buf.String())

	loopSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	}))
	defer loopSrv.Close()
	require.ErrorContains(t, DownloadTo(context.Background(), loopSrv.Client(), loopSrv.URL+"/loop", &buf, 1024), "stopped after 10 redirects")

	dl := &rejectedDownloadTransport{}
	buf.Reset()
	require.Error(t, DownloadTo(context.Background(), &http.Client{Transport: dl}, "://invalid", &buf, 1024))
	assert.Zero(t, dl.calls.Load())

	truncSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, "partial")
	}))
	defer truncSrv.Close()
	buf.Reset()
	err := DownloadTo(context.Background(), truncSrv.Client(), truncSrv.URL, &buf, 1024)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	require.ErrorContains(t, err, "read body")

	got, err := resolveExePath(filepath.Join(t.TempDir(), "does-not-exist"))
	require.NoError(t, err)
	assert.Contains(t, got, "does-not-exist")
	require.ErrorContains(t, VerifyFileSHA256(filepath.Join(t.TempDir(), "missing"), "abc"), "open downloaded asset")
	require.ErrorContains(t, VerifyFileSHA256(t.TempDir(), "abc"), "hash asset")
}

func TestUpgrade_UnixPermissionsAndRenameErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix-only test")
	}

	t.Run("final rename over directory preserves target and cleans stage", func(t *testing.T) {
		asset, err := AssetName(runtime.GOOS, runtime.GOARCH)
		require.NoError(t, err)
		dir := t.TempDir()
		target := filepath.Join(dir, "javinizer")
		require.NoError(t, os.Mkdir(target, 0o700))
		sentinel := filepath.Join(target, "keep.txt")
		require.NoError(t, os.WriteFile(sentinel, []byte("keep"), 0o600))
		payload := "verified fixture payload\n"
		checksum := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(payload)), asset)
		client := &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
			body := payload
			if strings.HasSuffix(r.URL.Path, "/checksums.txt") {
				body = checksum
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
		})}
		var out bytes.Buffer
		res, err := Upgrade(context.Background(), UpgradeOptions{
			CurrentVersion: "v1.0.0", Repo: "fixture/repo", Checker: &stubChecker{version: "v2.0.0"},
			DownloadBaseURL: "https://downloads.invalid", HTTPClient: client, ExePath: target, Out: &out,
		})
		require.ErrorContains(t, err, "replace binary")
		assert.False(t, res.Upgraded)
		assert.Contains(t, out.String(), "Installing...\n")
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Len(t, entries, 1)
	})

	if os.Getuid() == 0 {
		t.Skip("running as root")
	}

	t.Run("create temp permission denied", func(t *testing.T) {
		srv, _ := validAssetServer(t, []byte("new"))
		dir := t.TempDir()
		exe := filepath.Join(dir, "javinizer")
		require.NoError(t, os.WriteFile(exe, []byte("old"), 0o755))
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		res, err := Upgrade(context.Background(), UpgradeOptions{
			CurrentVersion: "v0.0.1", DownloadBaseURL: srv.URL, HTTPClient: srv.Client(),
			Checker: &stubChecker{version: "v9.9.9"}, ExePath: exe, Out: io.Discard,
		})
		require.ErrorContains(t, err, "no write permission")
		assert.False(t, res.Upgraded)
	})

	t.Run("replace binary permission denied", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "javinizer")
		source := filepath.Join(dir, "new")
		require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))
		require.NoError(t, os.WriteFile(source, []byte("new"), 0o755))
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		require.ErrorContains(t, ReplaceBinary(target, source), "permission denied")
	})

	t.Run("windows restore old fails in read-only dir", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "javinizer.exe")
		require.NoError(t, os.WriteFile(target+".old", []byte("prev"), 0o755))
		require.NoError(t, os.Chmod(dir, 0o500))
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		require.ErrorContains(t, replaceBinaryWindows(target, filepath.Join(dir, "new.exe")), "restore previous binary from .old")
	})
}

func TestInstallUpgrade_TargetDiscovery(t *testing.T) {
	opts := resolveUpgradeDefaults(UpgradeOptions{
		CurrentVersion: "v1.0.0", Out: io.Discard,
		HTTPClient: &http.Client{Transport: edgeTransport(func(*http.Request) (*http.Response, error) {
			t.Fatal("unexpected download")
			return nil, nil
		})},
	})

	res, err := installUpgrade(context.Background(), opts, &UpgradeResult{}, &versionInfo{Version: "v2.0.0"}, upgradeTarget{
		goos: "freebsd", goarch: "amd64",
		locateExecutable: func(string) (string, error) { t.Fatal("unexpected locate"); return "", nil },
	})
	require.EqualError(t, err, "no release asset for freebsd/amd64")
	require.Nil(t, res)

	missing := filepath.Join(t.TempDir(), "missing-link")
	var lookupErr error
	res, err = installUpgrade(context.Background(), opts, &UpgradeResult{}, &versionInfo{Version: "v2.0.0"}, upgradeTarget{
		goos: "linux", goarch: "amd64",
		locateExecutable: func(override string) (string, error) {
			return resolveExePathWithExecutable(override, func() (string, error) {
				_, lookupErr = os.Lstat(missing)
				return "", lookupErr
			})
		},
	})
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.EqualError(t, err, "locate running binary: "+lookupErr.Error())
	require.Nil(t, res)
}

func TestReplaceBinary_Windows(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		dir := t.TempDir()
		target, source := filepath.Join(dir, "javinizer.exe"), filepath.Join(dir, "new.exe")
		require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))
		require.NoError(t, os.WriteFile(source, []byte("new"), 0o755))
		require.NoError(t, replaceBinaryWindows(target, source))
		got, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "new", string(got))
		_, err = os.Stat(target + ".old")
		assert.True(t, os.IsNotExist(err))
	})

	t.Run("rollback on missing source", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(dir, "javinizer.exe")
		require.NoError(t, os.WriteFile(target, []byte("old"), 0o755))
		require.ErrorContains(t, replaceBinaryWindows(target, filepath.Join(dir, "missing.exe")), "install new binary")
		got, err := os.ReadFile(target)
		require.NoError(t, err)
		assert.Equal(t, "old", string(got))
	})

	t.Run("missing target and no old", func(t *testing.T) {
		dir := t.TempDir()
		source := filepath.Join(dir, "new.exe")
		require.NoError(t, os.WriteFile(source, []byte("new"), 0o755))
		require.ErrorContains(t, replaceBinaryWindows(filepath.Join(dir, "missing.exe"), source), "rename current binary to .old")
	})

	for _, interrupted := range []bool{false, true} {
		t.Run(fmt.Sprintf("rollback failure interrupted=%v", interrupted), func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "javinizer.exe")
			old, source := target+".old", filepath.Join(dir, "new.exe")
			startPath := target
			if interrupted {
				startPath = old
			}
			require.NoError(t, os.WriteFile(startPath, []byte("prev"), 0o700))
			require.NoError(t, os.WriteFile(source, []byte("next"), 0o700))

			installFailure := errors.New("install rejected")
			rollbackFailure := errors.New("rollback rejected")
			installErr := &os.LinkError{Op: "rename", Old: source, New: target, Err: installFailure}
			rollbackErr := &os.LinkError{Op: "rename", Old: old, New: target, Err: rollbackFailure}
			total := 3
			if interrupted {
				total = 4
			}
			attempts := 0
			err := replaceBinaryWindowsWithRename(target, source, func(from, to string) error {
				attempts++
				if attempts == total-1 {
					return installErr
				}
				if attempts == total {
					return rollbackErr
				}
				return os.Rename(from, to)
			})
			require.Equal(t, total, attempts)
			require.ErrorIs(t, err, installFailure)
			require.NotErrorIs(t, err, rollbackFailure)
			require.ErrorContains(t, err, "rollback also failed")
			require.NoFileExists(t, target)
			got, readErr := os.ReadFile(old)
			require.NoError(t, readErr)
			assert.Equal(t, "prev", string(got))
		})
	}
}

type stagingFailureFile struct {
	*os.File
	syncErr, closeErr error
	events            *[]string
}

func (f *stagingFailureFile) Sync() error {
	*f.events = append(*f.events, "sync")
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
	logger := logging.WithField("test", t.Name()).Logger
	prev := logger.GetLevel()
	logger.SetLevel(logrus.DebugLevel)
	t.Cleanup(func() { logger.SetLevel(prev) })

	syncFail, closeFail := errors.New("flush rejected"), errors.New("close rejected")
	for _, tc := range []struct {
		name              string
		syncErr, closeErr error
		wantErr           error
		wantMsg           string
		wantCloseLog      bool
	}{
		{"flush fails", syncFail, nil, syncFail, "flush asset", false},
		{"close fails", nil, closeFail, closeFail, "close asset", false},
		{"cleanup close logged", syncFail, closeFail, syncFail, "flush asset", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "javinizer")
			require.NoError(t, os.WriteFile(target, []byte("previous"), 0o700))
			payload := []byte("replacement")
			checksum := fmt.Sprintf("%x  fixture-asset\n", sha256.Sum256(payload))
			var events []string
			var stage *stagingFailureFile
			client := &http.Client{Transport: edgeTransport(func(r *http.Request) (*http.Response, error) {
				body := []byte(checksum)
				if strings.HasSuffix(r.URL.Path, "/fixture-asset") {
					body = payload
				}
				return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}
			var logBuf bytes.Buffer
			t.Cleanup(logging.SetOutput(&logBuf))
			err := downloadAndReplaceWithStagingFile(context.Background(), UpgradeOptions{
				Repo: "fixture/repo", DownloadBaseURL: "https://offline.invalid", HTTPClient: client, Out: io.Discard,
			}, target, "v99.0.0", "fixture-asset", func(stageDir, pattern string) (upgradeStagingFile, error) {
				file, createErr := os.CreateTemp(stageDir, pattern)
				require.NoError(t, createErr)
				stage = &stagingFailureFile{File: file, syncErr: tc.syncErr, closeErr: tc.closeErr, events: &events}
				t.Cleanup(func() { _ = file.Close() })
				return stage, nil
			})
			require.ErrorIs(t, err, tc.wantErr)
			require.ErrorContains(t, err, tc.wantMsg)
			require.NoFileExists(t, stage.Name())
			if tc.wantCloseLog {
				assert.Contains(t, logBuf.String(), "closing temp upgrade file:")
			} else {
				assert.NotContains(t, logBuf.String(), "closing temp upgrade file:")
			}
			got, readErr := os.ReadFile(target)
			require.NoError(t, readErr)
			assert.Equal(t, "previous", string(got))
		})
	}
}
