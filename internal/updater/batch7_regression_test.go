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
	"testing"

	"github.com/javinizer/javinizer-go/internal/update"
)

type batch7StubChecker struct {
	info *update.VersionInfo
}

func (c *batch7StubChecker) CheckLatestVersion(context.Context) (*update.VersionInfo, error) {
	return c.info, nil
}

type batch7FailingSwapSwapper struct {
	target   string
	stageDir bool
}

func (s *batch7FailingSwapSwapper) Target() (string, error) { return s.target, nil }
func (s *batch7FailingSwapSwapper) CanSwap() error          { return nil }
func (s *batch7FailingSwapSwapper) Stage(_ context.Context, downloadedPath, _ string) (string, error) {
	if !s.stageDir {
		return downloadedPath, nil
	}
	stageDir, err := os.MkdirTemp(filepath.Dir(s.target), ".javinizer-stage-*")
	if err != nil {
		return "", err
	}
	bundle := filepath.Join(stageDir, "Javinizer.app")
	if err := os.MkdirAll(bundle, 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(bundle, "bin"), []byte("new"), 0o755); err != nil {
		return "", err
	}
	return bundle, nil
}
func (s *batch7FailingSwapSwapper) SwapAndRelaunch(context.Context, string, int) error {
	return errors.New("swap spawn boom")
}

func TestEngine_Upgrade_CleansStagedFilesOnSwapFailure(t *testing.T) {
	asset, err := currentBundleAsset()
	if err != nil {
		t.Skipf("no bundle asset on this platform: %v", err)
	}
	payload := []byte("fake desktop bundle payload")
	sum := sha256.Sum256(payload)
	checksums := fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), asset)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + defaultRepo + "/releases/download/v2.0.0/checksums.txt":
			_, _ = w.Write([]byte(checksums))
		case "/" + defaultRepo + "/releases/download/v2.0.0/" + asset:
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	for _, tc := range []struct {
		name     string
		stageDir bool
	}{
		{name: "single staged file", stageDir: false},
		{name: "staged bundle directory and separate temp file", stageDir: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			target := filepath.Join(dir, "Javinizer")
			swapper := &batch7FailingSwapSwapper{target: target, stageDir: tc.stageDir}
			eng := NewEngine(
				swapper,
				"v1.0.0",
				WithChecker(&batch7StubChecker{info: &update.VersionInfo{Version: "v2.0.0", TagName: "v2.0.0"}}),
				WithHTTPClient(srv.Client()),
				WithDownloadBase(srv.URL),
			)

			_, err := eng.Upgrade(context.Background(), UpgradeOptions{})
			if err == nil {
				t.Fatal("expected SwapAndRelaunch error")
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("readdir: %v", err)
			}
			if len(entries) != 0 {
				var names []string
				for _, e := range entries {
					names = append(names, e.Name())
				}
				t.Fatalf("expected staging artifacts to be cleaned up, leftover: %v", names)
			}
		})
	}
}
