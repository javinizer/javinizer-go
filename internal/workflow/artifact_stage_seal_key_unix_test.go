//go:build !windows

package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

type g3NoOwnerKeyFile struct{ *os.File }

func (f *g3NoOwnerKeyFile) Stat() (os.FileInfo, error) {
	info, err := f.File.Stat()
	return weakIdentityInfo{info}, err
}

func TestReadArtifactSweepSecret_POSIXPolicy(t *testing.T) {
	valid := []byte(strings.Repeat("k", artifactStageSecretBytes))
	key, err := readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.True(t, err == nil && string(key) == string(valid))
	oldPath, oldKey, oldUID := artifactSweepSecretPath, artifactSweepSecretKey, artifactSweepGeteuid
	t.Cleanup(func() {
		artifactSweepSecretPath, artifactSweepSecretKey, artifactSweepGeteuid = oldPath, oldKey, oldUID
	})
	for _, mode := range []os.FileMode{0o644, 0o660, 0o666, 0o601, 0o610} {
		p := writeSweepKeyFixture(t, valid)
		require.NoError(t, os.Chmod(p, mode))
		artifactSweepSecretPath = func() (string, error) { return p, nil }
		k, err := defaultArtifactSweepSecretKey()
		require.True(t, k == nil && err != nil && strings.Contains(err.Error(), "accessible beyond its owner") && mustSweepStat(t, p).Mode().Perm() == mode)
	}
	p0 := writeSweepKeyFixture(t, valid)
	require.ErrorContains(t, secureArtifactSweepSecretPOSIX(p0, weakIdentityInfo{mustSweepStat(t, p0)}), "cannot verify")
	artifactSweepGeteuid = func() int { return os.Geteuid() + 1 }
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.ErrorContains(t, err, "is owned by uid")
	artifactSweepGeteuid = oldUID
	dir := t.TempDir()
	target, lp := filepath.Join(dir, "attacker.key"), filepath.Join(dir, "Javinizer", artifactStageSecretName)
	require.NoError(t, os.WriteFile(target, valid, 0o600))
	require.NoError(t, os.MkdirAll(filepath.Dir(lp), 0o700))
	require.NoError(t, os.Symlink(target, lp))
	_, err = readArtifactSweepSecret(lp)
	require.True(t, err != nil && !os.IsNotExist(err))
	artifactSweepSecretPath = func() (string, error) { return lp, nil }
	_, err = defaultArtifactSweepSecretKey()
	require.True(t, err != nil && g3Lstat(t, lp).Mode()&os.ModeSymlink != 0 && wfOSRead(t, target) == string(valid))
	fp := filepath.Join(t.TempDir(), artifactStageSecretName)
	require.NoError(t, syscall.Mkfifo(fp, 0o600))
	done := make(chan error, 1)
	go func() { _, e := readArtifactSweepSecret(fp); done <- e }()
	select {
	case err = <-done:
		require.ErrorContains(t, err, "not a regular file")
	case <-time.After(2 * time.Second):
		if f, e := os.OpenFile(fp, os.O_WRONLY|syscall.O_NONBLOCK, 0); e == nil {
			_ = f.Close()
		}
		t.Fatal("FIFO blocked")
	}
	fs, up := afero.NewMemMapFs(), writeSweepKeyFixture(t, valid)
	setSweepSeams(t, fsutil.ProcessDead, nil)
	artifactSweepSecretPath, artifactSweepSecretKey = func() (string, error) { return up, nil }, defaultArtifactSweepSecretKey
	root := seedStagingRoot(t, fs, "/lib", func(m *artifactStageManifest) { m.CompletedUnixNano = 1 })
	require.NoError(t, os.Chmod(up, 0o660))
	sweepArtifactStaging(fs, "/lib")
	require.True(t, g3DirExists(t, fs, root) && mustSweepStat(t, up).Mode().Perm() == 0o660)
}

func TestArtifactSweepSecretCreate_POSIXValidationBeforeWrite(t *testing.T) {
	for _, tc := range []string{"unsafe mode", "foreign owner", "unknown owner"} {
		p := filepath.Join(t.TempDir(), artifactStageSecretName)
		oldPath, oldCreate, oldUID := artifactSweepSecretPath, artifactSweepCreateKey, artifactSweepGeteuid
		artifactSweepSecretPath = func() (string, error) { return p, nil }
		var created *os.File
		var createdPath string
		artifactSweepCreateKey = func(name string) (artifactSweepKeyFile, error) {
			f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			require.NoError(t, err)
			created, createdPath = f, name
			switch tc {
			case "unsafe mode":
				require.NoError(t, f.Chmod(0o660))
			case "foreign owner":
				artifactSweepGeteuid = func() int { return os.Geteuid() + 1 }
			case "unknown owner":
				return &g3NoOwnerKeyFile{f}, nil
			}
			return f, nil
		}
		k, err := defaultArtifactSweepSecretKey()
		require.True(t, k == nil && err != nil)
		_, wErr := created.Write([]byte("x"))
		require.Error(t, wErr)
		_, sErr := os.Lstat(createdPath)
		require.Equal(t, tc != "unknown owner", os.IsNotExist(sErr))
		artifactSweepCreateKey, artifactSweepGeteuid = oldCreate, oldUID
		if tc != "unknown owner" {
			k, err = defaultArtifactSweepSecretKey()
			require.True(t, err == nil && len(k) == artifactStageSecretBytes)
		}
		artifactSweepSecretPath = oldPath
	}
}
