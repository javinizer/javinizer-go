package downloader

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/logging"
)

// Wave-62 (codex P2, PR#215): a FAILED install must bind its tempPath
// cleanup identically to the wave-59 skipped leg — a foreign occupant that
// replaced tempPath after validation is preserved, never pathname-unlinked.

func TestDownloadW62_FailedInstallPreservesForeignStagedOccupant(t *testing.T) {
	payload := []byte("w62-image bytes")
	server := w41MediaServer(t, payload)
	defer server.Close()

	base := afero.NewMemMapFs()
	destDir := "/output/W62-FAIL"
	dest := destDir + "/poster.jpg"
	require.NoError(t, base.MkdirAll(destDir, 0o755))

	ctx, cancel := context.WithCancel(context.Background())
	plant := []byte("w62 foreign occupant at tempPath")
	var canceled, planted bool
	fs := &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			openFile: func(name string, flags int, perm os.FileMode) (afero.File, error) {
				if !canceled && strings.HasPrefix(name, dest+".dlbusy") && flags&os.O_CREATE != 0 {
					cancel()
					canceled = true
				}
				return base.OpenFile(name, flags, perm)
			},
		},
		lstat: func(name string) (os.FileInfo, bool, error) {
			if canceled && !planted && strings.HasSuffix(name, ".tmp") {
				if err := afero.WriteFile(base, name, plant, 0o600); err != nil {
					return nil, false, err
				}
				planted = true
			}
			if ls, ok := base.(afero.Lstater); ok {
				return ls.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}

	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	defer restore()

	d := NewDownloader(server.Client(), fs, &Config{}, nil)
	result, err := d.download(ctx, server.URL+"/poster.jpg", dest, MediaTypePoster, true)
	require.Error(t, err)
	require.True(t, canceled, "the cancel fired inside the busy-marker acquisition")
	_ = result

	// The staged name a foreign occupant replaced must be preserved byte-intact.
	entries, rerr := afero.ReadDir(base, destDir)
	require.NoError(t, rerr)
	found := false
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			got, gerr := afero.ReadFile(base, destDir+"/"+e.Name())
			require.NoError(t, gerr)
			if string(got) == string(plant) {
				found = true
			}
		}
	}
	require.True(t, found, "the foreign occupant at the staged name survived the failed install's cleanup")
	// The wave-62 refusal text pinned the canceled-acquire leg; the preserving
	// cleanup log is what we actually assert (that's the codex fix surface).
	require.Contains(t, logs.String(), "no longer provably names the validated download",
		"the wave-62 preserve-dynamic log confirms foreign bytes are untouched")
}
