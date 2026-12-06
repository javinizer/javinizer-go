package batch

import (
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type errProfileRepo struct {
	database.ProfileRepositoryInterface
	err error
}

func (r *errProfileRepo) FindByIDOrSlugOrName(_ context.Context, _ string) (*models.Profile, error) {
	return nil, r.err
}

func TestGetExistingNFO_UsesJobProfileConfig(t *testing.T) {
	_, deps, rt, srcDir, _ := setupBatchProfileEnv(t)

	writeExistingNFOTempFile(t, srcDir, "custom-IPX-535.nfo", existingNFOSampleXML)

	p := &profile.Profile{
		ID:   "prof-nfo",
		Slug: "prof-nfo",
		Name: "Custom NFO Profile",
		Overrides: profile.ProfileOverrides{
			Metadata: &profile.MetadataOverride{
				NFO: &profile.NFOOverride{
					FilenameTemplate: strPtrTest("custom-<ID>.nfo"),
				},
			},
		},
	}
	seedProfileForBatch(t, deps, p)

	videoPath := filepath.Join(srcDir, "IPX-535.mp4")
	scraped := &models.Movie{
		ID:          "IPX-535",
		ContentID:   "ipx00535",
		Title:       "Ayaka Tomoda",
		Description: "Scraped description",
		Maker:       "SOD",
	}

	job := deps.JobStore.CreateJobBatch([]string{videoPath})
	require.NoError(t, job.Controller().SetProfileID(p.ID))
	result := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: videoPath, MovieID: scraped.ID},
		Status:        models.JobStatusCompleted,
		Movie:         scraped,
		StartedAt:     time.Now(),
	}
	setJobResult(job, videoPath, result)

	w := callExistingNFOEndpoint(t, rt, job.GetID(), result.ResultID)
	require.Equal(t, http.StatusOK, w.Code)

	var resp contracts.ExistingNFOResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotNil(t, resp.ExistingNFO, "profile filename_template override must resolve custom-IPX-535.nfo")
	assert.Equal(t, "IPX-535", resp.ExistingNFO.ID)
	assert.Equal(t, "[MKMP-094] Ayaka Tomoda", resp.ExistingNFO.Title)
}

func TestGetExistingNFO_SnapshotErrorReturns500(t *testing.T) {
	_, deps, rt, srcDir, _ := setupBatchProfileEnv(t)
	deps.Repos.ProfileRepo = &errProfileRepo{
		ProfileRepositoryInterface: deps.Repos.ProfileRepo,
		err:                        errors.New("profile db unavailable"),
	}

	videoPath := filepath.Join(srcDir, "IPX-535.mp4")
	job := deps.JobStore.CreateJobBatch([]string{videoPath})
	require.NoError(t, job.Controller().SetProfileID("prof-broken"))
	result := &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: videoPath, MovieID: "IPX-535"},
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "IPX-535", Title: "Title"},
		StartedAt:     time.Now(),
	}
	setJobResult(job, videoPath, result)

	w := callExistingNFOEndpoint(t, rt, job.GetID(), result.ResultID)
	assert.Equal(t, http.StatusInternalServerError, w.Code)
}

func TestUpdateBatchMoviePosterCrop_UsesJobTempDirAfterReload(t *testing.T) {
	gin.SetMode(gin.TestMode)

	dirA := t.TempDir()
	dirB := t.TempDir()
	cfg := config.DefaultConfig(nil, nil)
	cfg.System.TempDir = dirA
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)

	job := deps.JobStore.CreateJobBatch([]string{"/path/to/TEMPDIR-001.mp4"})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	setJobResult(job, "/path/to/TEMPDIR-001.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "/path/to/TEMPDIR-001.mp4", MovieID: "TEMPDIR-001"},
		Status:        models.JobStatusCompleted,
		Movie: &models.Movie{
			ID:        "TEMPDIR-001",
			ContentID: "tempdir001",
			Title:     "TempDir Movie",
		},
		StartedAt: time.Now(),
	})

	posterDir := filepath.Join(dirA, "posters", job.GetID())
	require.NoError(t, deps.GetFs().MkdirAll(posterDir, 0o755))
	fullPath := filepath.Join(posterDir, "TEMPDIR-001-full.jpg")
	f, err := deps.GetFs().Create(fullPath)
	require.NoError(t, err)
	require.NoError(t, jpeg.Encode(f, image.NewRGBA(image.Rect(0, 0, 800, 600)), &jpeg.Options{Quality: 85}))
	require.NoError(t, f.Close())

	reloaded := cfg.Clone()
	reloaded.System.TempDir = dirB
	rt.SetConfig(reloaded)

	router := gin.New()
	router.POST("/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(rt))

	w := postCrop(t, router, job, "TEMPDIR-001", contracts.PosterCropRequest{
		X:      0,
		Y:      0,
		Width:  400,
		Height: 600,
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	existsInA, err := afero.Exists(deps.GetFs(), filepath.Join(dirA, "posters", job.GetID(), "TEMPDIR-001.jpg"))
	require.NoError(t, err)
	assert.True(t, existsInA, "cropped poster must be written to job's original TempDir")

	existsInB, err := afero.Exists(deps.GetFs(), filepath.Join(dirB, "posters", job.GetID(), "TEMPDIR-001.jpg"))
	require.NoError(t, err)
	assert.False(t, existsInB, "reloaded TempDir must not receive posters for an existing job")
}
