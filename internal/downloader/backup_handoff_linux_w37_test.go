//go:build linux

package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func withBackupExchangeKernel(t *testing.T, fn func(src, dst string) error) {
	t.Helper()
	prev := backupExchangeKernel
	backupExchangeKernel = fn
	t.Cleanup(func() { backupExchangeKernel = prev })
}

func reserveW37Pair(t *testing.T) (afero.Fs, string, string, os.FileInfo) {
	t.Helper()
	fsys := afero.NewOsFs()
	dest := filepath.Join(t.TempDir(), "poster.jpg")
	mustWriteOS(t, dest, "current")
	backup, claim, err := claimOverwriteBackupPath(fsys, dest, "w37-op")
	require.NoError(t, err)
	require.NotEmpty(t, backup)
	require.NotNil(t, claim)
	return fsys, dest, backup, claim
}

func TestHandoffToReservedBackupW37_ExchangeSuccess(t *testing.T) {
	fsys, dest, backup, claim := reserveW37Pair(t)
	require.NoError(t, handoffToReservedBackup(fsys, dest, backup, claim))
	requireBodyOS(t, backup, "current")
	requireMissingOS(t, dest)
}

func TestInstallOverwritingW37_ExchangeLegArmedOverwriteUnchanged(t *testing.T) {
	resetBackupOrdinal(t)
	fsys := afero.NewOsFs()
	dir := t.TempDir()
	dest, staged := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.tmp")
	mustWriteOS(t, dest, "current")
	mustWriteOS(t, staged, "new")
	recorder := &mockLedger{}
	skipped, replaced, err := newLockedDownloader(fsys).installOverwriting(context.Background(), staged, dest, downloadLedger{opID: "w37-exchange-armed", recorder: recorder})
	require.NoError(t, err)
	require.False(t, skipped)
	require.True(t, replaced)
	requireBody(t, fsys, dest, "new")
	records := recorder.get()
	require.Len(t, records, 1)
	requireBody(t, fsys, records[0].backupPath, "current")
}

func TestHandoffToReservedBackupW37_PlantRodeSwapKeepsAllBytes(t *testing.T) {
	fsys, dest, backup, claim := reserveW37Pair(t)
	realExchange := backupExchangeKernel
	plant := []byte("foreign occupant riding the swap")
	withBackupExchangeKernel(t, func(src, dst string) error {
		require.NoError(t, os.Remove(dst))
		require.NoError(t, os.WriteFile(dst, plant, 0o600))
		return realExchange(src, dst)
	})
	err := handoffToReservedBackup(fsys, dest, backup, claim)
	require.ErrorIs(t, err, fsutil.ErrPublishCollision)
	requireBodyOS(t, dest, string(plant))
	requireBodyOS(t, backup, "current")
}

func TestExchangeBackupHandoffW37_UnsupportedKernelDegrades(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.ENOSYS, syscall.EINVAL, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			fsys, dest, backup, claim := reserveW37Pair(t)
			withBackupExchangeKernel(t, func(string, string) error { return errno })
			exchanged, err := exchangeBackupHandoff(fsys, dest, backup, claim)
			require.NoError(t, err)
			require.False(t, exchanged)
			require.NoError(t, handoffViaVerifiedRename(fsys, dest, backup, claim))
			requireBodyOS(t, backup, "current")
			requireMissingOS(t, dest)
		})
	}
}

func TestExchangeBackupHandoffW37_ExchangeErrorBoundCleanup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		swapBack bool
	}{
		{"still-ours reservation released", false},
		{"foreign occupant at reservation name preserved", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fsys, dest, backup, claim := reserveW37Pair(t)
			sentinel := errors.New("w37 exchange wedged")
			plant := []byte("foreign occupant")
			withBackupExchangeKernel(t, func(_, dst string) error {
				if tc.swapBack {
					require.NoError(t, os.Remove(dst))
					require.NoError(t, os.WriteFile(dst, plant, 0o600))
				}
				return sentinel
			})
			exchanged, err := exchangeBackupHandoff(fsys, dest, backup, claim)
			require.True(t, exchanged)
			require.ErrorIs(t, err, sentinel)
			if tc.swapBack {
				requireBodyOS(t, backup, string(plant))
			} else {
				requireMissingOS(t, backup)
			}
			requireBody(t, fsys, dest, "current")
		})
	}
}

func TestExchangeBackupHandoffW37_VirtualFilesystemSkipsExchange(t *testing.T) {
	exchanged, err := exchangeBackupHandoff(afero.NewMemMapFs(), "/d", "/b", nil)
	require.NoError(t, err)
	require.False(t, exchanged)
}
