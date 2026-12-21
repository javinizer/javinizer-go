package downloader

import (
	"errors"
	"os"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

func TestOpenRestoreSourceNoFollowMapsSymlinkRefusal(t *testing.T) {
	fs := &hookFS{
		Fs: afero.NewMemMapFs(),
		openFile: func(string, int, os.FileMode) (afero.File, error) {
			return nil, fsutil.ErrOpenNoFollowSymlink
		},
	}
	f, err := openRestoreSourceNoFollow(fs, "/bk/poster.jpg.dlbak")
	require.Nil(t, f)
	require.True(t, errors.Is(err, ErrRestoreSourceRefused))
}
