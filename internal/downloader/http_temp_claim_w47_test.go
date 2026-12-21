package downloader

// POSTER-WRITE-HARDENING wave-51 (codex P2, PR#215) — the download temp name
// is CLAIMED (O_CREATE|O_EXCL), never truncate-opened (the pre-shape
// d.fs.Create): a pre-placed occupant at a drawn temp name keeps its bytes
// and the claim climbs to a fresh draw, an exhausted draw loop fails the
// download without touching any occupant, and a non-collision open failure
// surfaces verbatim.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func newW47TempExistOnceFs(base afero.Fs, plant []byte, once bool) (*hookFS, *atomic.Int32) {
	var fired atomic.Bool
	var claims atomic.Int32
	return &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.HasSuffix(name, ".tmp") {
				claims.Add(1)
				if !once || fired.CompareAndSwap(false, true) {
					if plant != nil {
						if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
							return nil, err
						}
					}
					return nil, os.ErrExist
				}
			}
			return base.OpenFile(name, flag, perm)
		},
	}, &claims
}

func w47MediaServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("genuine downloaded bytes"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestDownloadTempClaimW47_ClaimClimbsPastPlantAndPreservesIt(t *testing.T) {
	srv := w47MediaServer(t)
	base := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "cover.jpg")

	plant := []byte("pre-placed occupant at the first drawn temp name")
	fs, claims := newW47TempExistOnceFs(base, plant, true)
	d := NewDownloader(srv.Client(), fs, &Config{}, nil)

	result, err := d.download(context.Background(), srv.URL+"/cover.jpg", dest, MediaTypeCover)
	require.NoError(t, err)
	require.True(t, result.Downloaded)
	require.Equal(t, int32(2), claims.Load(), "the claim climbed past the planted draw")

	content, readErr := os.ReadFile(dest)
	require.NoError(t, readErr)
	require.Equal(t, "genuine downloaded bytes", string(content))

	// The planted temp name was never truncated or claimed.
	plantSeen := false
	entries, rerr := os.ReadDir(dir)
	require.NoError(t, rerr)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			plantSeen = true
			got, gerr := os.ReadFile(filepath.Join(dir, e.Name()))
			require.NoError(t, gerr)
			require.Equal(t, plant, got, "the pre-placed occupant keeps its bytes byte-intact")
		}
	}
	require.True(t, plantSeen, "the planted temp occupant is retained")
}

func TestDownloadTempClaimW47_ExhaustionFailsWithoutTouchingOccupants(t *testing.T) {
	srv := w47MediaServer(t)
	base := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "cover.jpg")

	plant := []byte("occupant at every drawn temp name")
	fs, _ := newW47TempExistOnceFs(base, plant, false)
	d := NewDownloader(srv.Client(), fs, &Config{}, nil)

	result, err := d.download(context.Background(), srv.URL+"/cover.jpg", dest, MediaTypeCover)
	require.Error(t, err)
	require.ErrorContains(t, err, "download temp names exhausted")
	require.NotNil(t, result.Error)
	require.False(t, result.Downloaded)

	// Every planted occupant survived — the claim loop never truncates.
	entries, rerr := os.ReadDir(dir)
	require.NoError(t, rerr)
	tmpCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			tmpCount++
			got, gerr := os.ReadFile(filepath.Join(dir, e.Name()))
			require.NoError(t, gerr)
			require.Equal(t, plant, got)
		}
	}
	require.Equal(t, downloadTempClaimTries, tmpCount, "one planted occupant per refused draw, all preserved")
}

func TestDownloadTempClaimW47_HardOpenFailureSurfaces(t *testing.T) {
	srv := w47MediaServer(t)
	base := afero.NewOsFs()
	dir := t.TempDir()
	dest := filepath.Join(dir, "cover.jpg")

	openErr := errors.New("temp open wedged")
	fs := &hookFS{
		Fs: base,
		openFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&os.O_EXCL != 0 && strings.HasSuffix(name, ".tmp") {
				return nil, openErr
			}
			return base.OpenFile(name, flag, perm)
		},
	}
	d := NewDownloader(srv.Client(), fs, &Config{}, nil)

	result, err := d.download(context.Background(), srv.URL+"/cover.jpg", dest, MediaTypeCover)
	require.Error(t, err)
	require.ErrorIs(t, err, openErr)
	require.NotNil(t, result.Error)
}
