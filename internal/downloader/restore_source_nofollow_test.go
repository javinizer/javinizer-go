package downloader

import (
	"errors"
	"os"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

type openNoFollowSymlinkErrFs struct {
	afero.Fs
	err error
}

func (f *openNoFollowSymlinkErrFs) OpenFile(string, int, os.FileMode) (afero.File, error) {
	return nil, f.err
}

func TestOpenRestoreSourceNoFollowMapsSymlinkRefusal(t *testing.T) {
	fs := &openNoFollowSymlinkErrFs{Fs: afero.NewMemMapFs(), err: fsutil.ErrOpenNoFollowSymlink}
	f, err := openRestoreSourceNoFollow(fs, "/bk/poster.jpg.dlbak")
	require.Nil(t, f)
	require.True(t, errors.Is(err, ErrRestoreSourceRefused))
}
