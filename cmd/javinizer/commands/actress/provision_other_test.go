//go:build !darwin && !linux

package actress

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProvisionUnsupportedBeforeOpeningInput(t *testing.T) {
	opts := validProvisionOptions()
	opts.artifactDir = t.TempDir()
	opts.dumpPath = filepath.Join(t.TempDir(), "not-present.sql")
	var out bytes.Buffer
	err := runProvisionCache(t.Context(), &out, opts)
	require.ErrorContains(t, err, "supported only on Linux and macOS")
	require.Zero(t, out.Len())
	f, err := openProvisionInput(opts.dumpPath, 100)
	require.Error(t, err)
	require.Nil(t, f)
	entries, err := os.ReadDir(opts.artifactDir)
	require.NoError(t, err)
	require.Empty(t, entries)
}
