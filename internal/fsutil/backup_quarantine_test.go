package fsutil

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestClaimBackupQuarantineNameDefaultReaderAndOpenNoFollow(t *testing.T) {
	fs := afero.NewMemMapFs()
	backup := "/bk/poster.jpg.dlbak"
	require.NoError(t, fs.MkdirAll("/bk", 0o755))
	require.NoError(t, afero.WriteFile(fs, backup, []byte("orig"), 0o600))

	name, claim, err := ClaimBackupQuarantineName(fs, backup, nil, "")
	require.NoError(t, err)
	require.True(t, IsBackupQuarantineName(name))
	require.Equal(t, backup, OriginalBackupFromQuarantine(name))
	require.NotNil(t, claim)

	ReleaseBackupQuarantineReservation(fs, name, claim, "")
	_, err = fs.Stat(name)
	require.True(t, os.IsNotExist(err))

	f, err := OpenReadOnlyNoFollow(fs, backup)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	dir := t.TempDir()
	realFile := filepath.Join(dir, "file.bin")
	require.NoError(t, os.WriteFile(realFile, []byte("data"), 0o600))
	info, err := os.Stat(realFile)
	require.NoError(t, err)
	_, _, _ = StatIdentity(info)
}
