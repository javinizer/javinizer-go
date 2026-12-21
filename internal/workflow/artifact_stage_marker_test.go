package workflow

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newArtifactMarkerFailureFS(base afero.Fs, root, mode string) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpenFile: func(path string, flag int, perm os.FileMode) (afero.File, error) {
			file, err := base.OpenFile(path, flag, perm)
			if err != nil || !strings.Contains(path, ".jv-stage.artifact-marker.") {
				return file, err
			}
			return &hookFile{
				File: file,
				onWrite: func(body []byte) (int, error) {
					switch mode {
					case "write error":
						n, _ := file.Write(body[:len(body)/2])
						return n, errors.New("marker write denied")
					case "short write":
						return file.Write(body[:len(body)-1])
					}
					return file.Write(body)
				},
				onClose: func() error {
					if err := file.Close(); err != nil {
						return err
					}
					switch mode {
					case "close error":
						return errors.New("marker close denied")
					case "root replaced after write":
						info, err := base.Stat(root)
						if err != nil {
							return err
						}
						if err := base.Rename(root, root+".retained"); err != nil {
							return err
						}
						if err := base.MkdirAll(root, 0o700); err != nil {
							return err
						}
						stamp := info.ModTime().Add(time.Second)
						return base.Chtimes(root, stamp, stamp)
					}
					return nil
				},
			}, nil
		},
	}
}

func TestArtifactStageBoundMarkerFailureRetainsOriginal(t *testing.T) {
	for _, failure := range []string{"unknown identity", "write error", "short write", "close error", "root replaced after write"} {
		t.Run(failure, func(t *testing.T) {
			base := afero.NewMemMapFs()
			root := "/stage"
			require.NoError(t, base.MkdirAll(root, 0o700))
			path := filepath.Join(root, artifactStageManifestName)
			require.NoError(t, afero.WriteFile(base, path, []byte("original marker"), 0o600))
			identity := artifactStageDirectoryIdentity(base, root)
			if failure == "unknown identity" {
				identity = artifactStageDirIdentity{}
			}
			fs := newArtifactMarkerFailureFS(base, root, failure)
			err := writeArtifactStageBoundMarker(fs, root, path, []byte("replacement marker"), identity)
			require.Error(t, err)
			if failure == "root replaced after write" {
				path = filepath.Join(root+".retained", artifactStageManifestName)
			}
			body, err := afero.ReadFile(base, path)
			require.NoError(t, err)
			assert.Equal(t, "original marker", string(body))
		})
	}
}
