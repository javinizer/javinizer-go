//go:build !windows

package workflow

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestDeferredCopyPreservesAdmittedSourceMode(t *testing.T) {
	base, root, source, _, _, _, match := pr260FencedFiles(t, "verified-copy-mode")
	require.NoError(t, os.Chmod(source, 0o640))
	dest := filepath.Join(root, "library")
	org := organizer.NewOrganizer(base, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "verified-copy-mode"}, match, dest)
	cmd.Organize.Skip, cmd.Organize.MoveFiles, cmd.Download = false, false, false
	stage, _, err := verifiedStagePublish(t, &applyOrchImpl{fs: base, organizer: org}, org, base, root, source, dest, match, cmd)
	defer stage.cleanup()
	require.NoError(t, err)
	target := filepath.Join(dest, "movie", "movie.mp4")
	info, err := os.Lstat(target)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	assert.Equal(t, "video", wfOSRead(t, target))
	wfExist(t, base, source)
}
