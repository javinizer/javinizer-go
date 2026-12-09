package worker

import (
	"context"
	"os"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fixedMovieRescrapeWF struct {
	stubRescrapeWF
	movie    *models.Movie
	duringFn func()
}

func (s *fixedMovieRescrapeWF) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if s.duringFn != nil {
		s.duringFn()
	}
	return &scrape.ScrapeResult{Movie: s.movie.Clone(), Status: scrape.StatusCompleted}, &workflow.OrchestrationMeta{}, nil
}

const (
	familyCD1 = "/videos/ABC-001-cd1.mp4"
	familyCD2 = "/videos/ABC-001-cd2.mp4"
	familyXYZ = "/videos/XYZ-002.mp4"
)

// newMultipartFamilyJob builds a completed job holding a two-part movie and an
// unrelated movie, with the real rescrape phase and a workflow that resolves
// every scrape to scraped.
func newMultipartFamilyJob(t *testing.T, scraped *models.Movie) *BatchJob {
	t.Helper()
	fmi := map[string]models.FileMatchInfo{
		familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
		familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
		familyXYZ: {Path: familyXYZ, MovieID: "XYZ-002", Name: "XYZ-002.mp4", Extension: ".mp4"},
	}
	results := map[string]*resultstore.MovieResult{}
	for fp, info := range fmi {
		title := "OLD TITLE"
		if fp == familyXYZ {
			title = "UNRELATED"
		}
		results[fp] = &resultstore.MovieResult{
			ResultID:      "rid-" + info.Name,
			FileMatchInfo: info,
			Status:        models.JobStatusCompleted,
			Revision:      3,
			Movie:         &models.Movie{ID: info.MovieID, Title: title},
		}
	}
	jq := NewJobStore(nil, nil, nil, os.TempDir(), nil, nil)
	job := jq.CreateJobBatch([]string{familyCD1, familyCD2, familyXYZ})
	job.results.LoadResultsRaw(results, fmi)
	job.results.RebuildIndexes()
	job.SetWorkflow(&fixedMovieRescrapeWF{movie: scraped})
	return job
}

func requirePart(t *testing.T, job *BatchJob, fp string) *resultstore.MovieResult {
	t.Helper()
	r, err := job.results.GetMovieResult(fp)
	require.NoError(t, err)
	require.NotNil(t, r.Movie, fp)
	return r
}

// TestRescrape_MultipartFamily_UpdatesEveryPart: apply organizes each part from
// its own result, so a rescrape that lands on one part only sends the other
// parts to the organizer with the old metadata.
func TestRescrape_MultipartFamily_UpdatesEveryPart(t *testing.T) {
	cases := []struct {
		name string
		cmd  RescrapeCmd
	}{
		{"bulk rescrape by movie ID", RescrapeCmd{MovieID: "ABC-001", SelectedScrapers: []string{"x"}}},
		{"single rescrape of the second part", RescrapeCmd{MovieID: "ABC-001", FilePath: familyCD2, SelectedScrapers: []string{"x"}}},
		{"manual search to a new ID", RescrapeCmd{MovieID: "ABC-001", FilePath: familyCD1, ManualSearchInput: "ABC-001R", SelectedScrapers: []string{"x"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scraped := &models.Movie{ID: "ABC-001", Title: "NEW TITLE"}
			if tc.cmd.ManualSearchInput != "" {
				scraped.ID = tc.cmd.ManualSearchInput
			}
			job := newMultipartFamilyJob(t, scraped)

			out, err := job.Controller().Rescrape(context.Background(), tc.cmd)
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, out.Status, out.Error)

			for _, fp := range []string{familyCD1, familyCD2} {
				part := requirePart(t, job, fp)
				assert.Equal(t, "NEW TITLE", part.Movie.Title, fp)
				assert.Equal(t, scraped.ID, part.Movie.ID, fp)
				assert.Equal(t, uint64(4), part.Revision, fp)
				assert.Equal(t, out.Revisions[part.ResultID], part.Revision, "response revisions must cover %s", fp)
			}
			cd1, cd2 := requirePart(t, job, familyCD1), requirePart(t, job, familyCD2)
			assert.Equal(t, 1, cd1.FileMatchInfo.PartNumber)
			assert.Equal(t, 2, cd2.FileMatchInfo.PartNumber)
			assert.Equal(t, familyCD2, cd2.FileMatchInfo.Path)
			assert.Equal(t, "rid-ABC-001-cd2.mp4", cd2.ResultID)

			other := requirePart(t, job, familyXYZ)
			assert.Equal(t, "UNRELATED", other.Movie.Title)
			assert.Equal(t, uint64(3), other.Revision)
		})
	}
}

// A part changed while the scrape ran must not be overwritten, and the other
// part must not move on alone.
func TestRescrape_MultipartFamily_SiblingChangedDuringScrapeConflicts(t *testing.T) {
	wf := &fixedMovieRescrapeWF{movie: &models.Movie{ID: "ABC-001", Title: "NEW TITLE"}}
	job := newMultipartFamilyJob(t, wf.movie)
	job.SetWorkflow(wf)
	wf.duringFn = func() {
		require.NoError(t, job.results.AtomicUpdateFileResult(familyCD2, func(cur *resultstore.MovieResult) (*resultstore.MovieResult, error) {
			next := cur.Clone()
			next.Movie.Title = "CONCURRENT EDIT"
			return next, nil
		}))
	}

	out, err := job.Controller().Rescrape(context.Background(), RescrapeCmd{MovieID: "ABC-001", FilePath: familyCD1, SelectedScrapers: []string{"x"}})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusConflict, out.Status)
	assert.Equal(t, "OLD TITLE", requirePart(t, job, familyCD1).Movie.Title)
	assert.Equal(t, "CONCURRENT EDIT", requirePart(t, job, familyCD2).Movie.Title)
}
