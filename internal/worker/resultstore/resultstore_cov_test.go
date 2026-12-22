package resultstore

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
)

func TestResultStore_MissingCoverageEdges(t *testing.T) {
	rep := &scrapeevidence.Report{Outcome: scrapeevidence.Outcome("admitted")}
	replaced := ScrapeReplacementProvenance(nil, &ProvenanceData{OfflineEvidence: rep})
	require.NotNil(t, replaced)
	require.NotNil(t, replaced.OfflineEvidence)

	rt := newPopulatedTracker(&ResultTracker{
		Results: map[string]*MovieResult{
			"/a.mp4": {
				FileMatchInfo: models.FileMatchInfo{MovieID: "IPX-001"},
				Revision:      2,
			},
			"/nil.mp4": nil,
		},
	})
	rt.rebuildIndexesLocked()

	lookup, err := rt.FindFileForMovieID("IPX-001")
	require.NoError(t, err)
	assert.Equal(t, "/a.mp4", lookup.FilePath)
	assert.Equal(t, "IPX-001", lookup.OldMovieID)

	assert.Error(t, rt.AtomicUpdateFileResult("/missing.mp4", func(r *MovieResult) (*MovieResult, error) {
		return r, nil
	}))
	assert.Error(t, rt.AtomicUpdateFileResult("/a.mp4", func(r *MovieResult) (*MovieResult, error) {
		return nil, errors.New("boom")
	}))

	require.NoError(t, rt.UpdateMovie("/a.mp4", &models.Movie{ID: "IPX-002", ContentID: "ipx00002"}))
	assert.Equal(t, "IPX-002", rt.Results["/a.mp4"].Movie.ID)

	assert.Error(t, rt.SetFileResultRevision("/missing.mp4", 5))
}
