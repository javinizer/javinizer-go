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

func reserveW37Pair(t *testing.T) (afero.Fs, string, string, os.FileInfo) {
	t.Helper()
	fsys, dest := afero.NewOsFs(), filepath.Join(t.TempDir(), "poster.jpg")
	mustWriteOS(t, dest, "current")
	backup, claim, err := claimOverwriteBackupPath(fsys, dest, "w37-op")
	require.True(t, err == nil && backup != "" && claim != nil)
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
	fsys, dir := afero.NewOsFs(), t.TempDir()
	dest, staged, rec := filepath.Join(dir, "poster.jpg"), filepath.Join(dir, "poster.tmp"), &mockLedger{}
	mustWriteOS(t, dest, "current")
	mustWriteOS(t, staged, "new")
	skipped, replaced, err := newLockedDownloader(fsys).installOverwriting(context.Background(), staged, dest, downloadLedger{opID: "w37-exchange-armed", recorder: rec})
	require.True(t, err == nil && !skipped && replaced && len(rec.get()) == 1)
	requireBody(t, fsys, dest, "new")
	requireBody(t, fsys, rec.firstRecord().backupPath, "current")
}

func TestHandoffToReservedBackupW37_PlantRodeSwapKeepsAllBytes(t *testing.T) {
	fsys, dest, backup, claim := reserveW37Pair(t)
	realExchange, plant := backupExchangeKernel, "foreign occupant riding the swap"
	stub(t, &backupExchangeKernel, func(src, dst string) error {
		swapFile(t, fsys, dst, plant)
		return realExchange(src, dst)
	})
	require.ErrorIs(t, handoffToReservedBackup(fsys, dest, backup, claim), fsutil.ErrPublishCollision)
	requireBodyOS(t, dest, plant)
	requireBodyOS(t, backup, "current")
}

func TestExchangeBackupHandoffW37_UnsupportedKernelDegrades(t *testing.T) {
	for _, errno := range []syscall.Errno{syscall.ENOSYS, syscall.EINVAL, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			fsys, dest, backup, claim := reserveW37Pair(t)
			stub(t, &backupExchangeKernel, func(string, string) error { return errno })
			exchanged, err := exchangeBackupHandoff(fsys, dest, backup, claim)
			require.True(t, err == nil && !exchanged)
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
	}{{"still-ours reservation released", false}, {"foreign occupant at reservation name preserved", true}} {
		t.Run(tc.name, func(t *testing.T) {
			fsys, dest, backup, claim := reserveW37Pair(t)
			sentinel := errors.New("w37 exchange wedged")
			stub(t, &backupExchangeKernel, func(_, dst string) error {
				if tc.swapBack {
					swapFile(t, fsys, dst, "foreign occupant")
				}
				return sentinel
			})
			exchanged, err := exchangeBackupHandoff(fsys, dest, backup, claim)
			require.True(t, exchanged && errors.Is(err, sentinel))
			if tc.swapBack {
				requireBodyOS(t, backup, "foreign occupant")
			} else {
				requireMissingOS(t, backup)
			}
			requireBody(t, fsys, dest, "current")
		})
	}
}

func TestExchangeBackupHandoffW37_VirtualFilesystemSkipsExchange(t *testing.T) {
	exchanged, err := exchangeBackupHandoff(afero.NewMemMapFs(), "/d", "/b", nil)
	require.True(t, err == nil && !exchanged)
}
