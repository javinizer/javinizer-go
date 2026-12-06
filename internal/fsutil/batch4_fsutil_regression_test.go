//go:build !windows

package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPublishNoReplaceFallback_RollbackComparesLstatDstToSrcIdentity(t *testing.T) {
	t.Run("symlink swap on live src pointing at foreign dst does not delete foreign dst", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "staged.bin")
		dst := filepath.Join(dir, "poster.jpg")
		require.NoError(t, os.WriteFile(src, []byte("staged bytes"), 0o644))

		sentinel := errors.New("staged remove failed")
		prevRemoveBound := publishNoReplaceRemoveBound
		t.Cleanup(func() { publishNoReplaceRemoveBound = prevRemoveBound })
		publishNoReplaceRemoveBound = func(s string, _ os.FileInfo) error {
			require.NoError(t, os.Remove(dst))
			require.NoError(t, os.WriteFile(dst, []byte("foreign occupant"), 0o644))
			require.NoError(t, os.Remove(s))
			require.NoError(t, os.Symlink(dst, s))
			return sentinel
		}

		err := publishNoReplaceFallback(src, dst)
		require.ErrorIs(t, err, sentinel)
		require.ErrorIs(t, err, ErrPublishNoReplaceRollbackUnverified)
		require.NotErrorIs(t, err, ErrPublishCompleted)

		got, rerr := os.ReadFile(dst)
		require.NoError(t, rerr)
		assert.Equal(t, "foreign occupant", string(got))
	})

	t.Run("vanished live src still verifies dst against pre-link srcIdentity", func(t *testing.T) {
		dir := t.TempDir()
		src := filepath.Join(dir, "staged.bin")
		dst := filepath.Join(dir, "poster.jpg")
		require.NoError(t, os.WriteFile(src, []byte("staged bytes"), 0o644))

		sentinel := errors.New("staged remove failed")
		rollbackSentinel := errors.New("dst remove failed")
		prevRemoveBound := publishNoReplaceRemoveBound
		prevRemove := publishNoReplaceRemove
		t.Cleanup(func() {
			publishNoReplaceRemoveBound = prevRemoveBound
			publishNoReplaceRemove = prevRemove
		})
		publishNoReplaceRemoveBound = func(s string, _ os.FileInfo) error {
			require.NoError(t, os.Remove(s))
			return sentinel
		}
		publishNoReplaceRemove = func(name string) error {
			if name == dst {
				return rollbackSentinel
			}
			return os.Remove(name)
		}

		err := publishNoReplaceFallback(src, dst)
		require.ErrorIs(t, err, ErrPublishCompleted)
		require.ErrorIs(t, err, rollbackSentinel)
	})
}

func TestFoldKeyedLock_NormalizesNFCAndNFD(t *testing.T) {
	nfc := "/library/caf\u00e9/movie.mp4"
	nfd := "/library/cafe\u0301/movie.mp4"
	assert.Equal(t, foldKeyedLock(nfc), foldKeyedLock(nfd))

	reg := NewKeyedLockRegistry()
	release := reg.Acquire(nfc)
	acquired := make(chan struct{})
	go func() {
		rel2 := reg.Acquire(nfd)
		close(acquired)
		rel2()
	}()
	select {
	case <-acquired:
		t.Fatal("NFD path should block while NFC path holds lock")
	default:
	}
	release()
	<-acquired
}
