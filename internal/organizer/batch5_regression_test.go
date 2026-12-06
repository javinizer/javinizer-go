package organizer

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
)

func TestOrganize_SubtitleModeRespectsStrategy(t *testing.T) {
	t.Run("in-place moves subtitles even when MoveFiles is false", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		srcDir := "/library/old-folder"
		require.NoError(t, fs.MkdirAll(srcDir, 0o755))
		videoPath := filepath.Join(srcDir, "raw-ipx-123.mp4")
		subPath := filepath.Join(srcDir, "raw-ipx-123.srt")
		require.NoError(t, afero.WriteFile(fs, videoPath, []byte("video"), 0o644))
		require.NoError(t, afero.WriteFile(fs, subPath, []byte("subtitle"), 0o644))

		cfg := &Config{
			FolderFormat:       "<ID>",
			FileFormat:         "<ID>",
			RenameFile:         true,
			MoveSubtitles:      true,
			SubtitleExtensions: []string{".srt"},
		}
		org := NewOrganizer(fs, cfg, nil, nil)
		match := models.FileMatchInfo{
			MovieID:   "IPX-123",
			Path:      videoPath,
			Name:      "raw-ipx-123.mp4",
			Extension: ".mp4",
		}
		movie := &models.Movie{ID: "IPX-123", Title: "Title"}

		res, err := org.Organize(context.Background(), OrganizeCmd{
			Match:         match,
			Movie:         movie,
			OperationMode: operationmode.OperationModeInPlace,
			MoveFiles:     false,
		})
		require.NoError(t, err)
		require.NotNil(t, res)

		expectedSub := filepath.Join(res.FolderPath, "IPX-123.srt")
		oldSubAfterRename := filepath.Join(res.FolderPath, "raw-ipx-123.srt")
		existsNew, err := afero.Exists(fs, expectedSub)
		require.NoError(t, err)
		assert.True(t, existsNew)
		existsOld, err := afero.Exists(fs, oldSubAfterRename)
		require.NoError(t, err)
		assert.False(t, existsOld)
	})

	t.Run("organize copy mode copies subtitles leaving source intact", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		srcDir := "/source"
		destDir := "/dest"
		require.NoError(t, fs.MkdirAll(srcDir, 0o755))
		require.NoError(t, fs.MkdirAll(destDir, 0o755))
		videoPath := filepath.Join(srcDir, "raw-ipx-123.mp4")
		subPath := filepath.Join(srcDir, "raw-ipx-123.srt")
		require.NoError(t, afero.WriteFile(fs, videoPath, []byte("video"), 0o644))
		require.NoError(t, afero.WriteFile(fs, subPath, []byte("subtitle"), 0o644))

		cfg := &Config{
			FolderFormat:       "<ID>",
			FileFormat:         "<ID>",
			RenameFile:         true,
			MoveSubtitles:      true,
			SubtitleExtensions: []string{".srt"},
		}
		org := NewOrganizer(fs, cfg, nil, nil)
		match := models.FileMatchInfo{
			MovieID:   "IPX-123",
			Path:      videoPath,
			Name:      "raw-ipx-123.mp4",
			Extension: ".mp4",
		}
		movie := &models.Movie{ID: "IPX-123", Title: "Title"}

		res, err := org.Organize(context.Background(), OrganizeCmd{
			Match:         match,
			Movie:         movie,
			DestDir:       destDir,
			OperationMode: operationmode.OperationModeOrganize,
			MoveFiles:     false,
		})
		require.NoError(t, err)
		require.NotNil(t, res)

		expectedSub := filepath.Join(res.FolderPath, "IPX-123.srt")
		existsNew, err := afero.Exists(fs, expectedSub)
		require.NoError(t, err)
		assert.True(t, existsNew)
		existsSrc, err := afero.Exists(fs, subPath)
		require.NoError(t, err)
		assert.True(t, existsSrc)
	})

	t.Run("staged in-place copy-intent copies subtitles", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		stageDir := "/stage/sub"
		require.NoError(t, fs.MkdirAll(stageDir, 0o755))
		videoPath := filepath.Join(stageDir, "raw-ipx-123.mp4")
		subPath := filepath.Join(stageDir, "raw-ipx-123.srt")
		require.NoError(t, afero.WriteFile(fs, videoPath, []byte("video"), 0o644))
		require.NoError(t, afero.WriteFile(fs, subPath, []byte("subtitle"), 0o644))

		cfg := &Config{
			FolderFormat:       "<ID>",
			FileFormat:         "<ID>",
			RenameFile:         true,
			MoveSubtitles:      true,
			SubtitleExtensions: []string{".srt"},
		}
		org := NewOrganizer(fs, cfg, nil, nil)
		match := models.FileMatchInfo{
			MovieID:   "IPX-123",
			Path:      videoPath,
			Name:      "raw-ipx-123.mp4",
			Extension: ".mp4",
		}
		movie := &models.Movie{ID: "IPX-123", Title: "Title"}

		res, err := org.Organize(context.Background(), OrganizeCmd{
			Match:           match,
			Movie:           movie,
			OperationMode:   operationmode.OperationModeInPlaceNoRenameFolder,
			MoveFiles:       false,
			StagingFinalDir: "/final",
		})
		require.NoError(t, err)
		require.NotNil(t, res)

		expectedSub := filepath.Join(stageDir, "IPX-123.srt")
		existsNew, err := afero.Exists(fs, expectedSub)
		require.NoError(t, err)
		assert.True(t, existsNew)
		existsOld, err := afero.Exists(fs, subPath)
		require.NoError(t, err)
		assert.True(t, existsOld)
	})
}
