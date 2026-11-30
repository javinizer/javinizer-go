//go:build !windows

package fsutil

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
)

func TestMediaStaging_ChmodRefusedStillSucceeds(t *testing.T) {
	admitAll := func(string, os.FileInfo) error { return nil }
	wantDigestBytes := sha256.Sum256([]byte("video"))
	wantDigest := hex.EncodeToString(wantDigestBytes[:])

	cases := []struct {
		name string
		run  func(t *testing.T, src, dst string)
	}{
		{
			name: "CopyFileFs",
			run: func(t *testing.T, src, dst string) {
				require.NoError(t, CopyFileFs(afero.NewOsFs(), src, dst))
			},
		},
		{
			name: "CopyFileNoReplace",
			run: func(t *testing.T, src, dst string) {
				require.NoError(t, CopyFileNoReplace(afero.NewOsFs(), src, dst))
			},
		},
		{
			name: "CopyFileNoReplaceVerifiedInstall",
			run: func(t *testing.T, src, dst string) {
				installed, err := CopyFileNoReplaceVerifiedInstall(afero.NewOsFs(), src, dst, admitAll)
				require.NoError(t, err)
				require.NotNil(t, installed)
			},
		},
		{
			name: "CopyFileNoReplaceVerifiedMode",
			run: func(t *testing.T, src, dst string) {
				installed, err := CopyFileNoReplaceVerifiedMode(afero.NewOsFs(), src, dst, admitAll, 0o644)
				require.NoError(t, err)
				require.NotNil(t, installed)
			},
		},
		{
			name: "CopyFileNoReplaceVerifiedDigestMode",
			run: func(t *testing.T, src, dst string) {
				digest, installed, err := CopyFileNoReplaceVerifiedDigestMode(afero.NewOsFs(), src, dst, admitAll, 0o644)
				require.NoError(t, err)
				require.Equal(t, wantDigest, digest)
				require.NotNil(t, installed)
			},
		},
	}

	refusals := []struct {
		name string
		err  syscall.Errno
	}{
		{"EPERM", syscall.EPERM},
		{"ENOTSUP", syscall.ENOTSUP},
		{"EOPNOTSUPP", syscall.EOPNOTSUPP},
	}

	for _, refusal := range refusals {
		for _, tc := range cases {
			t.Run(refusal.name+"/"+tc.name, func(t *testing.T) {
				calls := 0
				prev := stagedHandleChmod
				stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
					calls++
					return &os.PathError{Op: "chmod", Path: f.Name(), Err: refusal.err}
				}
				t.Cleanup(func() { stagedHandleChmod = prev })

				prevProc := syscall.Umask(0o077)
				t.Cleanup(func() { syscall.Umask(prevProc) })
				prevMask := config.UmaskValue()
				config.StoreUmask(0)
				t.Cleanup(func() { config.StoreUmask(prevMask) })

				dir := t.TempDir()
				src := filepath.Join(dir, "src.mp4")
				dst := filepath.Join(dir, "dst.mp4")
				require.NoError(t, os.WriteFile(src, []byte("video"), 0o600))

				tc.run(t, src, dst)
				require.GreaterOrEqual(t, calls, 1)

				got, err := os.ReadFile(dst)
				require.NoError(t, err)
				require.Equal(t, "video", string(got))

				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				for _, e := range entries {
					require.Contains(t, []string{"src.mp4", "dst.mp4"}, e.Name())
				}
			})
		}
	}
}

func TestProbeNoClobberPublish_ChmodRefusedStillSucceeds(t *testing.T) {
	for _, refusal := range []struct {
		name string
		err  syscall.Errno
	}{
		{"EPERM", syscall.EPERM},
		{"ENOTSUP", syscall.ENOTSUP},
		{"EOPNOTSUPP", syscall.EOPNOTSUPP},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			calls := 0
			prev := stagedHandleChmod
			stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
				calls++
				return &os.PathError{Op: "chmod", Path: f.Name(), Err: refusal.err}
			}
			t.Cleanup(func() { stagedHandleChmod = prev })

			dir := t.TempDir()
			prevProc := syscall.Umask(0o277)
			t.Cleanup(func() { syscall.Umask(prevProc) })

			require.NoError(t, ProbeNoClobberPublish(afero.NewOsFs(), dir))
			require.GreaterOrEqual(t, calls, 1)

			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			require.Empty(t, entries)
		})
	}
}

func TestMediaStaging_NonRefusalChmodErrorStillFailsClosed(t *testing.T) {
	admitAll := func(string, os.FileInfo) error { return nil }

	cases := []struct {
		name  string
		umask int
		run   func(dir, src, dst string) error
	}{
		{
			name:  "CopyFileFs",
			umask: 0o077,
			run: func(_, src, dst string) error {
				return CopyFileFs(afero.NewOsFs(), src, dst)
			},
		},
		{
			name:  "CopyFileNoReplace",
			umask: 0o077,
			run: func(_, src, dst string) error {
				return CopyFileNoReplace(afero.NewOsFs(), src, dst)
			},
		},
		{
			name:  "CopyFileNoReplaceVerifiedInstall",
			umask: 0o077,
			run: func(_, src, dst string) error {
				_, err := CopyFileNoReplaceVerifiedInstall(afero.NewOsFs(), src, dst, admitAll)
				return err
			},
		},
		{
			name:  "ProbeNoClobberPublish",
			umask: 0o277,
			run: func(dir, _, _ string) error {
				return ProbeNoClobberPublish(afero.NewOsFs(), dir)
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			prev := stagedHandleChmod
			stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
				calls++
				return &os.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EIO}
			}
			t.Cleanup(func() { stagedHandleChmod = prev })

			dir := t.TempDir()
			prevProc := syscall.Umask(tc.umask)
			t.Cleanup(func() { syscall.Umask(prevProc) })
			prevMask := config.UmaskValue()
			config.StoreUmask(0)
			t.Cleanup(func() { config.StoreUmask(prevMask) })

			src := filepath.Join(dir, "src.mp4")
			dst := filepath.Join(dir, "dst.mp4")
			if tc.name != "ProbeNoClobberPublish" {
				require.NoError(t, os.WriteFile(src, []byte("video"), 0o600))
			}

			err := tc.run(dir, src, dst)
			require.ErrorIs(t, err, syscall.EIO)
			require.GreaterOrEqual(t, calls, 1)

			entries, err := os.ReadDir(dir)
			require.NoError(t, err)
			for _, e := range entries {
				require.Equal(t, "src.mp4", e.Name())
			}
		})
	}
}

func TestPublishStagedBound_RestageRespectsModeBestEffort(t *testing.T) {
	for _, tc := range []struct {
		name           string
		modeBestEffort bool
		wantErr        bool
	}{
		{"best_effort_succeeds", true, false},
		{"strict_fails_closed", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewOsFs()
			dir := t.TempDir()
			dest := filepath.Join(dir, "video.mp4")

			prevProc := syscall.Umask(0o022)
			staged, fh, err := CreateExclusiveStagingFile(fs, dest, ".mvstg", 1, 0o644)
			syscall.Umask(prevProc)
			require.NoError(t, err)
			_, err = fh.Write([]byte("genuine staged bytes"))
			require.NoError(t, err)

			prevUmask := syscall.Umask(0o077)
			t.Cleanup(func() { syscall.Umask(prevUmask) })

			chmodCalls := 0
			prevChmod := stagedHandleChmod
			stagedHandleChmod = func(f *os.File, _ os.FileMode) error {
				chmodCalls++
				return &os.PathError{Op: "chmod", Path: f.Name(), Err: syscall.EPERM}
			}
			t.Cleanup(func() { stagedHandleChmod = prevChmod })

			publishCalls := 0
			err = PublishStagedBound(StagedPublish{
				FS: fs,
				Publish: func(pfs afero.Fs, stagedName, target string) error {
					publishCalls++
					if publishCalls == 1 {
						plant := filepath.Join(dir, "plant.tmp")
						if werr := os.WriteFile(plant, []byte("foreign plant"), 0o600); werr != nil {
							return werr
						}
						if rerr := os.Rename(plant, stagedName); rerr != nil {
							return rerr
						}
					}
					return ReplaceFile(pfs, stagedName, target)
				},
				NoReplace:      false,
				Staged:         staged,
				Handle:         fh,
				Dest:           dest,
				Suffix:         ".mvstg",
				NextOrdinal:    w30Ordinal(10),
				ModeBestEffort: tc.modeBestEffort,
			})

			require.Equal(t, 1, chmodCalls)
			if tc.wantErr {
				require.ErrorIs(t, err, syscall.EPERM)
				require.ErrorIs(t, err, ErrPublishStagedIdentityBreak)
				return
			}

			require.NoError(t, err)
			require.Equal(t, 2, publishCalls)
			got, rerr := os.ReadFile(dest)
			require.NoError(t, rerr)
			require.Equal(t, "genuine staged bytes", string(got))
		})
	}
}
