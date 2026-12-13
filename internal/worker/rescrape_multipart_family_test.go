package worker

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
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
			assert.Equal(t, "ABC-001-cd1.mp4", cd1.Movie.OriginalFileName)
			assert.Equal(t, "ABC-001-cd2.mp4", cd2.Movie.OriginalFileName)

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

func TestRescrape_MultipartFamily_BeforeCommitUpdatesReachSiblings(t *testing.T) {
	savedCredits := []models.MovieCredit{
		{
			MovieContentID:       "abc001",
			ActressID:            7,
			CreditedJapaneseName: "女優A",
			OrderIndex:           0,
			Scraped:              models.Actress{JapaneseName: "女優A"},
		},
	}

	t.Run("merge-enabled rescrape propagates persisted RenderGeneration and Credits to siblings", func(t *testing.T) {
		fmi := map[string]models.FileMatchInfo{
			familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
			familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
		}
		results := map[string]*resultstore.MovieResult{}
		for fp, info := range fmi {
			results[fp] = &resultstore.MovieResult{
				ResultID:      "rid-" + info.Name,
				FileMatchInfo: info,
				Status:        models.JobStatusCompleted,
				Revision:      3,
				Movie: &models.Movie{
					ID:               "ABC-001",
					ContentID:        "abc001",
					Title:            "OLD TITLE",
					RenderGeneration: 1,
				},
			}
		}

		upsertCalled := false
		movieRepo := rescrapeUpsertStubRepo{
			upsert: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
				upsertCalled = true
				persisted := m.Clone()
				persisted.RenderGeneration = 42
				persisted.Credits = append([]models.MovieCredit(nil), savedCredits...)
				return persisted, nil
			},
		}

		jq := NewJobStore(nil, nil, movieRepo, os.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{familyCD1, familyCD2})
		job.results.LoadResultsRaw(results, fmi)
		job.results.RebuildIndexes()
		job.SetWorkflow(&fixedMovieRescrapeWF{
			movie: &models.Movie{
				ID:        "ABC-001",
				ContentID: "abc001",
				Title:     "NEW TITLE",
				Credits:   savedCredits,
			},
		})

		out, err := job.Controller().Rescrape(context.Background(), RescrapeCmd{
			MovieID:          "ABC-001",
			FilePath:         familyCD1,
			SelectedScrapers: []string{"x"},
			MergeEnabled:     true,
			Merge:            workflow.MergeOptions{ScalarStrategy: nfo.PreferScraper, ArrayStrategy: false},
		})
		require.NoError(t, err)
		require.Equal(t, models.RescrapeStatusSuccess, out.Status, out.Error)
		require.True(t, upsertCalled)

		for _, fp := range []string{familyCD1, familyCD2} {
			part := requirePart(t, job, fp)
			assert.Equal(t, "NEW TITLE", part.Movie.Title, fp)
			assert.Equal(t, int64(42), part.Movie.RenderGeneration, fp)
			assert.Equal(t, savedCredits, part.Movie.Credits, fp)
		}
	})

	t.Run("sibling revision conflict prevents beforeCommit side effect", func(t *testing.T) {
		fmi := map[string]models.FileMatchInfo{
			familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
			familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
		}
		results := map[string]*resultstore.MovieResult{}
		for fp, info := range fmi {
			results[fp] = &resultstore.MovieResult{
				ResultID:      "rid-" + info.Name,
				FileMatchInfo: info,
				Status:        models.JobStatusCompleted,
				Revision:      3,
				Movie: &models.Movie{
					ID:               "ABC-001",
					ContentID:        "abc001",
					Title:            "OLD TITLE",
					RenderGeneration: 1,
				},
			}
		}

		upsertCalled := false
		movieRepo := rescrapeUpsertStubRepo{
			upsert: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
				upsertCalled = true
				return m.Clone(), nil
			},
		}

		jq := NewJobStore(nil, nil, movieRepo, os.TempDir(), nil, nil)
		job := jq.CreateJobBatch([]string{familyCD1, familyCD2})
		job.results.LoadResultsRaw(results, fmi)
		job.results.RebuildIndexes()
		job.SetWorkflow(&fixedMovieRescrapeWF{
			movie: &models.Movie{ID: "ABC-001", ContentID: "abc001", Title: "NEW TITLE"},
			duringFn: func() {
				require.NoError(t, job.results.AtomicUpdateFileResult(familyCD2, func(cur *resultstore.MovieResult) (*resultstore.MovieResult, error) {
					next := cur.Clone()
					next.Movie.Title = "CONCURRENT EDIT"
					return next, nil
				}))
			},
		})

		out, err := job.Controller().Rescrape(context.Background(), RescrapeCmd{
			MovieID:          "ABC-001",
			FilePath:         familyCD1,
			SelectedScrapers: []string{"x"},
			MergeEnabled:     true,
			Merge:            workflow.MergeOptions{ScalarStrategy: nfo.PreferScraper, ArrayStrategy: false},
		})
		require.NoError(t, err)
		assert.Equal(t, models.RescrapeStatusConflict, out.Status)
		assert.False(t, upsertCalled)
	})
}

func TestFamilySiblingRevisions_EdgeCases(t *testing.T) {
	assert.Nil(t, familySiblingRevisions(nil, familyCD1, "ABC-001"))

	const familyCD3 = "/videos/ABC-001-cd3.mp4"
	store := resultstore.New(3, []string{familyCD1, familyCD2, familyCD3})
	fmi := map[string]models.FileMatchInfo{
		familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
		familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
		familyCD3: {Path: familyCD3, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 3, PartSuffix: "-cd3", Name: "ABC-001-cd3.mp4", Extension: ".mp4"},
	}
	results := map[string]*resultstore.MovieResult{
		familyCD1: {ResultID: "rid-1", FileMatchInfo: fmi[familyCD1], Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: "ABC-001", Title: "T1"}},
		familyCD2: {ResultID: "rid-2", FileMatchInfo: fmi[familyCD2], Status: models.JobStatusCompleted, Revision: 5, Movie: &models.Movie{ID: "ABC-001", Title: "T2"}},
		familyCD3: {ResultID: "rid-3", FileMatchInfo: fmi[familyCD3], Status: models.JobStatusFailed, Revision: 2, Movie: nil},
	}
	store.LoadResultsRaw(results, fmi)
	store.RebuildIndexes()

	got := familySiblingRevisions(store, familyCD1, "ABC-001")
	assert.Equal(t, map[string]uint64{familyCD2: 5}, got)
}

type failOnPathProvenanceCommitter struct {
	resultstore.Store
	failPath string
	err      error
}

func (f *failOnPathProvenanceCommitter) CommitFamilyAndProvenance(filePath string, result *resultstore.MovieResult, expectedRevision uint64, siblings map[string]uint64, prov *resultstore.ProvenanceData, beforeCommit func()) error {
	if _, ok := siblings[f.failPath]; ok {
		return f.err
	}
	return f.Store.CommitFamilyAndProvenance(filePath, result, expectedRevision, siblings, prov, beforeCommit)
}

func TestCommitRescrapeFamily_SiblingCommitError(t *testing.T) {
	store := resultstore.New(2, []string{familyCD1, familyCD2})
	fmi := map[string]models.FileMatchInfo{
		familyCD1: {Path: familyCD1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
		familyCD2: {Path: familyCD2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
	}
	results := map[string]*resultstore.MovieResult{
		familyCD1: {ResultID: "rid-1", FileMatchInfo: fmi[familyCD1], Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: "ABC-001", Title: "OLD"}},
		familyCD2: {ResultID: "rid-2", FileMatchInfo: fmi[familyCD2], Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: "ABC-001", Title: "OLD"}},
	}
	store.LoadResultsRaw(results, fmi)
	store.RebuildIndexes()

	wantErr := errors.New("sibling commit failed")
	committer := &failOnPathProvenanceCommitter{Store: store, failPath: familyCD2, err: wantErr}
	incoming := &resultstore.MovieResult{
		FileMatchInfo: fmi[familyCD1],
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "ABC-001", Title: "NEW"},
	}

	before := store.SnapshotData()
	err := commitRescrapeFamily(committer, familyCD1, incoming, 3, map[string]uint64{familyCD2: 3}, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "new"}}, nil)
	require.ErrorIs(t, err, wantErr)
	require.Equal(t, before, store.SnapshotData())
}
