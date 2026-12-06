package poster

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

type failingPosterLogManager struct {
	PosterManagerInterface
	err error
}

func (m *failingPosterLogManager) DownloadFromURL(context.Context, string, string, string, string, string) (*cropResult, error) {
	return nil, m.err
}

func (m *failingPosterLogManager) StagePosterDownload(context.Context, StagePosterRequest) (*StagedPoster, error) {
	return nil, m.err
}

func (m *failingPosterLogManager) PromoteStagedPoster(*StagedPoster) (*cropResult, error) {
	return nil, m.err
}

func TestScrapePosterGenerator_FailureLogsIncludeMovieIDAndHostOnly(t *testing.T) {
	logFile := filepath.Join(t.TempDir(), "poster.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "text", Output: logFile}))
	t.Cleanup(func() {
		_ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"})
	})

	mgr := &failingPosterLogManager{err: errors.New("image download failed with status 403")}
	gen := NewScrapePosterGenerator(mgr, "", "")
	movie := &models.Movie{
		ID:     "MIDV-294",
		Poster: models.PosterState{CoverURL: "https://www.javbus.com/pics/cover/b21m_b.jpg?token=secret"},
	}

	require.Error(t, gen.GeneratePoster(context.Background(), "job1", movie))
	_, err := gen.StagePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	require.Error(t, gen.CommitStagedPoster(movie, &StagedPoster{}))

	badURLMovie := &models.Movie{
		ID:     "BAD-001",
		Poster: models.PosterState{CoverURL: "://bad-url"},
	}
	require.Error(t, gen.GeneratePoster(context.Background(), "job1", badURLMovie))

	data, readErr := os.ReadFile(logFile)
	require.NoError(t, readErr)
	logOutput := string(data)

	assert.Contains(t, logOutput, "Failed to create temp poster for MIDV-294 (www.javbus.com): image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to stage temp poster for MIDV-294 (www.javbus.com): image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to promote temp poster for MIDV-294: image download failed with status 403")
	assert.Contains(t, logOutput, "Failed to create temp poster for BAD-001 (unknown-host):")
	assert.NotContains(t, logOutput, "token=secret")
}
