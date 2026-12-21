package fsutil

import (
	"fmt"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestWrapperCopyCarriesProducerIdentity(t *testing.T) {
	for _, digest := range []bool{false, true} {
		for _, swap := range []bool{false, true} {
			t.Run(fmt.Sprintf("digest=%v/swap=%v", digest, swap), func(t *testing.T) {
				base := afero.NewOsFs()
				destination := filepath.Join(t.TempDir(), "output")
				fs := &hookLstaterFS{
					hookFS: hookFS{
						Fs: base,
						rename: func(src, dst string) error {
							if err := base.Rename(src, dst); err != nil {
								return err
							}
							if swap && dst == destination {
								info, err := base.Stat(dst)
								if err != nil {
									return err
								}
								body, err := afero.ReadFile(base, dst)
								if err != nil {
									return err
								}
								if err = base.Rename(dst, dst+".saved"); err != nil {
									return err
								}
								if err = afero.WriteFile(base, dst, body, info.Mode()); err != nil {
									return err
								}
								return base.Chtimes(dst, info.ModTime(), info.ModTime())
							}
							return nil
						},
					},
				}
				source := filepath.Join(t.TempDir(), "source")
				require.NoError(t, afero.WriteFile(fs, source, []byte("same bytes"), 0600))
				file, err := fs.Open(source)
				require.NoError(t, err)
				defer file.Close()
				var identity *BoundInstallIdentity
				if digest {
					_, identity, err = copyStreamNoReplaceDigestReproof(fs, file, destination, nil, 0600)
				} else {
					identity, err = copyStreamNoReplaceInstallReproof(fs, file, destination, nil)
				}
				if swap {
					require.Error(t, err)
					require.True(t, PublishSuccessorUnproven(err))
					require.True(t, PublishCompleted(err))
					require.Nil(t, identity)
					require.FileExists(t, destination)
					require.FileExists(t, destination+".saved")
				} else {
					require.NoError(t, err)
					dev, ino, strong := identity.ObjectIdentity()
					require.True(t, strong, "native-backed wrapper must retain producer handle key")
					info, err := fs.Stat(destination)
					require.NoError(t, err)
					currentDev, currentIno, currentStrong := BoundObjectIdentity(fs, destination, info)
					require.True(t, currentStrong)
					require.Equal(t, dev, currentDev)
					require.Equal(t, ino, currentIno)
				}
			})
		}
	}
}

func TestWrapperCopyVirtualIdentityRemainsWeak(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "source", []byte("virtual"), 0600))
	file, err := fs.Open("source")
	require.NoError(t, err)
	defer file.Close()
	identity, err := copyStreamNoReplaceInstallReproof(fs, file, "output", nil)
	require.NoError(t, err)
	_, _, strong := identity.ObjectIdentity()
	require.False(t, strong)
	require.Equal(t, int64(7), identity.FileInfo().Size())
}
