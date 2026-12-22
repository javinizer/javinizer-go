//go:build !windows

package workflow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type g3ShortWriteKeyFile struct{ *os.File }

func (f *g3ShortWriteKeyFile) Write(p []byte) (int, error) { return f.File.Write(p[:len(p)/2]) }

func TestDiscardUnpublishedArtifactSweepKey(t *testing.T) {
	newKey := func() (string, string, os.FileInfo) {
		dir := t.TempDir()
		p := filepath.Join(dir, artifactStageSecretName)
		require.NoError(t, os.WriteFile(p, nil, 0o600))
		return dir, p, mustSweepStat(t, p)
	}
	_, p1, c1 := newKey()
	require.NoError(t, os.Rename(p1, p1+".moved"))
	wfOSWrite(t, p1, "foreign")
	discardUnpublishedArtifactSweepKey(p1, c1)
	require.Equal(t, "foreign", wfOSRead(t, p1))
	_, p2, c2 := newKey()
	oldU := artifactSweepUnlinkVerified
	artifactSweepUnlinkVerified = func(fs afero.Fs, name string, v os.FileInfo) error {
		require.NoError(t, os.Rename(name, name+".moved"))
		wfOSWrite(t, name, "concurrent")
		return oldU(fs, name, v)
	}
	discardUnpublishedArtifactSweepKey(p2, c2)
	artifactSweepUnlinkVerified = oldU
	require.Equal(t, "concurrent", wfOSRead(t, p2))
	_, p3, c3 := newKey()
	require.NoError(t, os.Remove(p3))
	discardUnpublishedArtifactSweepKey(p3, c3)
	d4, p4, c4 := newKey()
	require.NoError(t, os.Chmod(d4, 0o500))
	t.Cleanup(func() { _ = os.Chmod(d4, 0o700) })
	discardUnpublishedArtifactSweepKey(p4, c4)
	if _, err := os.Lstat(p4); os.Geteuid() != 0 {
		require.NoError(t, err)
	}
	p5 := filepath.Join(t.TempDir(), "Javinizer", artifactStageSecretName)
	oldP, oldC := artifactSweepSecretPath, artifactSweepCreateKey
	t.Cleanup(func() { artifactSweepSecretPath, artifactSweepCreateKey = oldP, oldC })
	artifactSweepSecretPath = func() (string, error) { return p5, nil }
	artifactSweepCreateKey = func(name string) (artifactSweepKeyFile, error) {
		f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		return &g3ShortWriteKeyFile{f}, err
	}
	_, err := defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "short write")
	_, err = os.Lstat(p5)
	require.True(t, os.IsNotExist(err))
}
