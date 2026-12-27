package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/update"
)

type stubChecker struct {
	version string
	err     error
	pre     bool
}

func (s *stubChecker) CheckLatestVersion(context.Context) (*update.VersionInfo, error) {
	if s.err != nil {
		return nil, s.err
	}
	return &update.VersionInfo{Version: s.version, TagName: s.version}, nil
}
func (s *stubChecker) SetPreRelease(b bool) { s.pre = b }

type mockSwapper struct {
	target                                   string
	targetErr, canSwapErr, stageErr, swapErr error
	stageDir, swapCalled                     bool
	mu                                       sync.Mutex
	swapPID                                  int
}

func (m *mockSwapper) Target() (string, error) { return m.target, m.targetErr }
func (m *mockSwapper) CanSwap() error          { return m.canSwapErr }
func (m *mockSwapper) Stage(_ context.Context, downloaded, _ string) (string, error) {
	if m.stageErr != nil {
		return "", m.stageErr
	}
	if !m.stageDir {
		return downloaded, nil
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(m.target), ".javinizer-stage-*")
	if err != nil {
		return "", err
	}
	bundle := filepath.Join(stageDir, "Javinizer.app")
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		return "", err
	}
	return bundle, os.WriteFile(filepath.Join(bundle, "bin"), []byte("new"), 0o755)
}
func (m *mockSwapper) SwapAndRelaunch(_ context.Context, _ string, oldPID int) error {
	m.mu.Lock()
	m.swapCalled, m.swapPID = true, oldPID
	m.mu.Unlock()
	return m.swapErr
}
func (m *mockSwapper) swapInvoked() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.swapCalled
}

type stubRelauncher struct{ called bool }

func (r *stubRelauncher) Relaunch(context.Context) error { r.called = true; return nil }

func newBundleTestServer(t *testing.T, asset []byte, checksumLine, failSuffix string) *httptest.Server {
	t.Helper()
	assetName, err := BundleAssetName(runtime.GOOS, runtime.GOARCH)
	require.NoError(t, err)
	if checksumLine == "" {
		sum := sha256.Sum256(asset)
		checksumLine = fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failSuffix != "" && strings.HasSuffix(r.URL.Path, failSuffix) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if strings.HasSuffix(r.URL.Path, "checksums.txt") {
			_, _ = w.Write([]byte(checksumLine))
			return
		}
		_, _ = w.Write(asset)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestBundleAssetNameAndAppImageArch(t *testing.T) {
	for _, c := range []struct {
		goarch, want string
		ok           bool
	}{
		{"amd64", "x86_64", true}, {"arm64", "aarch64", true}, {"386", "", false}, {"mips", "", false},
	} {
		got, ok := appImageArch(c.goarch)
		assert.Equal(t, c.want, got)
		assert.Equal(t, c.ok, ok)
	}
	for _, c := range [][3]string{
		{"darwin", "amd64", "javinizer-desktop-macos-universal.zip"},
		{"darwin", "arm64", "javinizer-desktop-macos-universal.zip"},
		{"windows", "amd64", "javinizer-desktop-windows-amd64.exe"},
		{"linux", "amd64", "javinizer-desktop-linux-x86_64.AppImage"},
		{"linux", "arm64", "javinizer-desktop-linux-aarch64.AppImage"},
	} {
		got, err := BundleAssetName(c[0], c[1])
		require.NoError(t, err)
		assert.Equal(t, c[2], got)
	}
	_, err := BundleAssetName("windows", "arm64")
	assert.Error(t, err)
	_, err = BundleAssetName("freebsd", "amd64")
	assert.Error(t, err)
}

func TestEngine_NewRelaunchAndSuccess(t *testing.T) {
	e := NewEngine(&mockSwapper{target: "/tmp/b"}, "v1.0.0")
	assert.NotNil(t, e.checker)
	assert.NoError(t, e.Relaunch(context.Background()))
	r := &stubRelauncher{}
	e = NewEngine(&mockSwapper{target: "/tmp/b"}, "v1.0.0", WithRelauncher(r))
	require.NoError(t, e.Relaunch(context.Background()))
	assert.True(t, r.called)

	for _, tc := range []struct {
		name, current, latest string
		opts                  UpgradeOptions
		wantUpToDate, wantSw  bool
		wantState             State
	}{
		{"happy_path", "v1.0.0", "v9.9.9", UpgradeOptions{}, false, true, StateRelaunching},
		{"up_to_date", "v9.9.9", "v9.9.9", UpgradeOptions{}, true, false, StateIdle},
		{"force", "v9.9.9", "v9.9.9", UpgradeOptions{Force: true}, false, true, StateRelaunching},
		{"pre_release", "v1.0.0", "v9.9.9-pre", UpgradeOptions{PreRelease: true}, false, true, StateRelaunching},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sw := &mockSwapper{target: filepath.Join(t.TempDir(), "fake-bundle")}
			chk := &stubChecker{version: tc.latest}
			srv := newBundleTestServer(t, []byte("bundle"), "", "")
			eng := NewEngine(sw, tc.current, WithChecker(chk), WithHTTPClient(srv.Client()), WithDownloadBase(srv.URL))
			res, err := eng.Upgrade(context.Background(), tc.opts)
			require.NoError(t, err)
			assert.Equal(t, tc.wantUpToDate, res.UpToDate)
			assert.Equal(t, tc.wantState, eng.Status().State)
			assert.Equal(t, tc.wantSw, sw.swapInvoked())
			assert.Equal(t, tc.opts.PreRelease, chk.pre)
			if tc.wantSw {
				assert.Greater(t, sw.swapPID, 0)
			}
		})
	}
}

type startingSwapper struct {
	*mockSwapper
	starts   int
	startErr error
}

func (s *startingSwapper) StartInstalled() error { s.starts++; return s.startErr }

func TestEngine_StartInstalledUpdate(t *testing.T) {
	require.NoError(t, NewEngine(&mockSwapper{}, "v1.0.0").StartInstalledUpdate())

	sw := &startingSwapper{mockSwapper: &mockSwapper{target: filepath.Join(t.TempDir(), "fake-bundle")}}
	srv := newBundleTestServer(t, []byte("bundle"), "", "")
	e := NewEngine(sw, "v1.0.0", WithChecker(&stubChecker{version: "v9.9.9"}), WithHTTPClient(srv.Client()), WithDownloadBase(srv.URL))
	require.NoError(t, e.StartInstalledUpdate())
	assert.Zero(t, sw.starts, "closing the app without updating must not reopen it")

	sw.swapErr = errors.New("exe locked")
	_, err := e.Upgrade(t.Context(), UpgradeOptions{})
	require.ErrorContains(t, err, "exe locked")
	require.NoError(t, e.StartInstalledUpdate())
	assert.Zero(t, sw.starts, "a failed update must not reopen the app")

	sw.swapErr = nil
	_, err = e.Upgrade(t.Context(), UpgradeOptions{})
	require.NoError(t, err)
	assert.Zero(t, sw.starts, "the new version must wait for the app to shut down")
	require.NoError(t, e.StartInstalledUpdate())
	assert.Equal(t, 1, sw.starts)

	sw.startErr = errors.New("start failed")
	require.ErrorIs(t, e.StartInstalledUpdate(), sw.startErr)
}

func TestEngine_UpgradeErrors(t *testing.T) {
	assetName, err := BundleAssetName(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		t.Skip(err)
	}
	roDir := func(t *testing.T) string {
		if os.Geteuid() == 0 || runtime.GOOS == "windows" {
			t.Skip("chmod permission test not enforceable")
		}
		d := t.TempDir()
		require.NoError(t, os.Chmod(d, 0o500))
		t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
		return d
	}

	for _, tc := range []struct {
		name, current, checksumLine, failSuffix, wantSub string
		checkerErr, wantErr                              error
		setup                                            func(*testing.T, *Engine, *mockSwapper)
		wantState                                        State
		checkEmptyDir                                    bool
	}{
		{name: "in_progress", current: "v1.0.0", setup: func(_ *testing.T, e *Engine, _ *mockSwapper) { e.setState(StateDownloading, "") }, wantErr: ErrAlreadyInProgress, wantState: StateDownloading},
		{name: "empty_version", current: "", wantSub: "current version is required", wantState: StateFailed},
		{name: "checker_err", current: "v1.0.0", checkerErr: errors.New("net down"), wantSub: "failed to check latest release", wantState: StateFailed},
		{name: "bundle_asset_err", current: "v1.0.0", wantSub: "no desktop bundle asset", wantState: StateFailed, setup: func(t *testing.T, _ *Engine, _ *mockSwapper) {
			orig := currentBundleAsset
			currentBundleAsset = func() (string, error) { return "", errors.New("no desktop bundle asset") }
			t.Cleanup(func() { currentBundleAsset = orig })
		}},
		{name: "target_err", current: "v1.0.0", wantSub: "resolve bundle target", wantState: StateFailed, setup: func(_ *testing.T, _ *Engine, sw *mockSwapper) { sw.targetErr = errors.New("no app") }},
		{name: "can_swap_err", current: "v1.0.0", wantSub: "permission denied", wantState: StateFailed, setup: func(_ *testing.T, _ *Engine, sw *mockSwapper) { sw.canSwapErr = errors.New("permission denied") }},
		{name: "mkdir_err", current: "v1.0.0", wantSub: "create target dir", wantState: StateFailed, setup: func(t *testing.T, _ *Engine, sw *mockSwapper) { sw.target = filepath.Join(roDir(t), "nested", "b") }},
		{name: "download_checksums_err", current: "v1.0.0", failSuffix: "checksums.txt", wantSub: "download checksums", wantState: StateFailed},
		{name: "parse_checksums_err", current: "v1.0.0", checksumLine: "deadbeef  other.zip\n", wantState: StateFailed},
		{name: "create_temp_err", current: "v1.0.0", wantSub: "create temp file", wantState: StateFailed, setup: func(t *testing.T, _ *Engine, sw *mockSwapper) { sw.target = filepath.Join(roDir(t), "b") }},
		{name: "download_asset_err", current: "v1.0.0", failSuffix: assetName, wantSub: "download asset", wantState: StateFailed},
		{name: "sync_err", current: "v1.0.0", wantSub: "flush asset", wantState: StateFailed, setup: func(t *testing.T, _ *Engine, _ *mockSwapper) {
			orig := syncTempFile
			syncTempFile = func(*os.File) error { return errors.New("fsync boom") }
			t.Cleanup(func() { syncTempFile = orig })
		}},
		{name: "close_err", current: "v1.0.0", wantSub: "close asset", wantState: StateFailed, setup: func(t *testing.T, _ *Engine, _ *mockSwapper) {
			orig := closeTempFile
			closeTempFile = func(f *os.File) error { _ = f.Close(); return errors.New("close boom") }
			t.Cleanup(func() { closeTempFile = orig })
		}},
		{name: "checksum_mismatch", current: "v1.0.0", checksumLine: strings.Repeat("0", 64) + "  " + assetName + "\n", wantState: StateFailed},
		{name: "stage_err", current: "v1.0.0", wantSub: "stage bundle", wantState: StateFailed, setup: func(_ *testing.T, _ *Engine, sw *mockSwapper) { sw.stageErr = errors.New("disk full") }},
		{name: "swap_err_file_cleanup", current: "v1.0.0", wantSub: "install update", wantState: StateFailed, checkEmptyDir: true, setup: func(_ *testing.T, _ *Engine, sw *mockSwapper) { sw.swapErr = errors.New("boom") }},
		{name: "swap_err_dir_cleanup", current: "v1.0.0", wantSub: "install update", wantState: StateFailed, checkEmptyDir: true, setup: func(_ *testing.T, _ *Engine, sw *mockSwapper) {
			sw.stageDir, sw.swapErr = true, errors.New("boom")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			sw := &mockSwapper{target: filepath.Join(dir, "fake-bundle")}
			srv := newBundleTestServer(t, []byte("bundle"), tc.checksumLine, tc.failSuffix)
			e := NewEngine(sw, tc.current, WithChecker(&stubChecker{version: "v9.9.9", err: tc.checkerErr}), WithHTTPClient(srv.Client()), WithDownloadBase(srv.URL))
			if tc.setup != nil {
				tc.setup(t, e, sw)
			}
			_, err := e.Upgrade(context.Background(), UpgradeOptions{})
			require.Error(t, err)
			if tc.wantErr != nil {
				assert.ErrorIs(t, err, tc.wantErr)
			}
			if tc.wantSub != "" {
				assert.ErrorContains(t, err, tc.wantSub)
			}
			assert.Equal(t, tc.wantState, e.Status().State)
			if tc.checkEmptyDir {
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				assert.Empty(t, entries)
			}
		})
	}
}
