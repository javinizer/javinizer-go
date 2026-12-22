//go:build !windows

package downloader

import (
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestW64_CaptureReplacementBackupFacts_DeferLstatFail(t *testing.T) {
	base, backup, payload, calls := afero.NewMemMapFs(), "/w64/defer-lstat", []byte("w64 defer-lstat payload"), 0
	require.NoError(t, afero.WriteFile(base, backup, payload, 0o644))
	fs := newLstatFS(base, func(name string) (os.FileInfo, bool, error) {
		if name == backup {
			calls++
			if calls == 2 {
				return nil, false, errors.New("w64 defer lstat wedge")
			}
		}
		return baseLstat(base, name)
	})
	facts, err := captureReplacementBackupFacts(fs, backup)
	require.True(t, err == nil && facts.Size == int64(len(payload)) && facts.SHA256 == sha256Hex(payload) && calls == 2)
}

func TestW64_CaptureReplacementBackupFacts_OsFsSameFileMismatch(t *testing.T) {
	dir := t.TempDir()
	backup, subPath := filepath.Join(dir, "poster.jpg.dlbak"), filepath.Join(dir, "substitute")
	payload, substitute := []byte("w64 osfs original backup bytes"), []byte("w64 osfs substitute of a different length")
	origMtime, subMtime := time.Unix(1_000_000_000, 0), time.Unix(2_000_000_000, 0)
	require.NoError(t, os.WriteFile(backup, payload, 0o644))
	require.NoError(t, os.Chtimes(backup, origMtime, origMtime))
	require.NoError(t, os.WriteFile(subPath, substitute, 0o644))
	require.NoError(t, os.Chtimes(subPath, subMtime, subMtime))
	var swapped atomic.Bool
	prev := restoreOpenReplacementSource
	stub(t, &restoreOpenReplacementSource, func(fsys afero.Fs, backupPath string) (afero.File, error) {
		f, err := prev(fsys, backupPath)
		if err != nil {
			return nil, err
		}
		if !swapped.Swap(true) {
			if rerr := os.Rename(subPath, backupPath); rerr != nil {
				return nil, rerr
			}
		}
		return f, nil
	})
	facts, err := captureReplacementBackupFacts(afero.NewOsFs(), backup)
	require.True(t, err == nil && facts.Size == int64(len(payload)) && facts.SHA256 == sha256Hex(payload))
	require.True(t, mustLstat(t, backup).ModTime().Unix() == subMtime.Unix())
	require.Equal(t, substitute, mustReadOS(t, backup))
}

func TestW64_CaptureReplacementBackupFacts_MemMapFsBranchLegs(t *testing.T) {
	captured := time.Unix(1_000_000_000, 0)
	t.Run("name_size_identical_restores_mtime", func(t *testing.T) {
		fs, backup, payload := afero.NewMemMapFs(), "/w64/mem-ident", []byte("w64 mem identical payload")
		require.NoError(t, afero.WriteFile(fs, backup, payload, 0o644))
		require.NoError(t, fs.Chtimes(backup, captured, captured))
		facts, err := captureReplacementBackupFacts(fs, backup)
		require.True(t, err == nil && facts.Size == int64(len(payload)) && facts.SHA256 == sha256Hex(payload))
		require.Equal(t, captured.Unix(), mustStat(t, fs, backup).ModTime().Unix())
	})
	t.Run("name_size_mismatch_skips_chtimes", func(t *testing.T) {
		base, backup, sub, payload := afero.NewMemMapFs(), "/w64/mem-swap", "/w64/mem-substitute", []byte("w64 mem original payload")
		require.NoError(t, afero.WriteFile(base, backup, payload, 0o644))
		require.NoError(t, base.Chtimes(backup, captured, captured))
		mustWrite(t, base, sub, "w64 mem substitute of a different length")
		var done atomic.Bool
		fs := wrapOpenFile(base, func(n string, _ int) bool { return n == backup && done.CompareAndSwap(false, true) }, func(_ string, fh afero.File) afero.File {
			_ = base.Rename(sub, backup)
			return fh
		})
		facts, err := captureReplacementBackupFacts(fs, backup)
		require.True(t, err == nil && facts.Size == int64(len(payload)) && facts.SHA256 == sha256Hex(payload))
		require.NotEqual(t, captured.Unix(), mustStat(t, base, backup).ModTime().Unix())
		requireBody(t, base, backup, "w64 mem substitute of a different length")
	})
}
