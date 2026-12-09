package worker

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/stretchr/testify/require"
)

type recordingAtomicStore struct {
	resultstore.Store
	calls []string
}

func (s *recordingAtomicStore) CommitResultAndProvenance(path string, result *resultstore.MovieResult, revision uint64, prov *resultstore.ProvenanceData) error {
	s.calls = append(s.calls, "commit_atomic")
	return s.Store.CommitResultAndProvenance(path, result, revision, prov)
}

var _ resultstore.Store = (*recordingAtomicStore)(nil)

func TestProvenanceRescrapeAtomicity(t *testing.T) {
	for _, family := range []bool{false, true} {
		name := "direct"
		if family {
			name = "family_locked"
		}
		t.Run(name, func(t *testing.T) {
			for _, stale := range []bool{false, true} {
				t.Run(map[bool]string{false: "atomic_commit_publishes_both", true: "stale_publishes_neither"}[stale], func(t *testing.T) {
					const path = "movie.mp4"
					store := resultstore.New(1, []string{path})
					seedFamilyResult(store, path, "stable-result", "MOV-1", "")
					oldProv := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "old-source"}}
					store.SetProvenance(path, oldProv)
					before := store.SnapshotData()
					rec := &recordingAtomicStore{Store: store}
					var target resultstore.Store = rec
					if family {
						target = &familyKeyedResultMap{Store: rec, registry: newKeyedMutexRegistry()}
					}
					incoming := &resultstore.MovieResult{ResultID: "stable-result", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MOV-1", Title: "refreshed"}}
					prov := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "new-source"}}
					revision := before.Results[path].Revision
					if stale {
						revision++
					}
					outcome, err := NewRescrapePhase().CompleteRescrape(rescrapePhaseInputs{ResultMap: target}, path, incoming, revision, "MOV-1", "MOV-1", prov)
					require.NoError(t, err)
					if stale {
						require.Equal(t, models.RescrapeStatusConflict, outcome.Status)
						require.Equal(t, []string{"commit_atomic"}, rec.calls)
						require.Equal(t, before, store.SnapshotData())
						return
					}
					require.Equal(t, models.RescrapeStatusSuccess, outcome.Status)
					require.Equal(t, []string{"commit_atomic"}, rec.calls)
					got, err := store.GetMovieResult(path)
					require.NoError(t, err)
					require.Equal(t, "refreshed", got.Movie.Title)
					require.Equal(t, "stable-result", got.ResultID)
					require.Greater(t, got.Revision, before.Results[path].Revision)
					require.Equal(t, got.Revision, *outcome.Revision)
					require.Equal(t, map[string]uint64{"stable-result": got.Revision}, outcome.Revisions)
					require.Equal(t, prov, store.GetProvenance(path))
					prov.FieldSources["title"] = "caller mutation"
					require.Equal(t, "new-source", store.GetProvenance(path).FieldSources["title"])
				})
			}
		})
	}
}

func TestFamilyProvenanceEmptyAttributionPreservesHistory(t *testing.T) {
	for _, test := range []struct {
		name string
		prov *resultstore.ProvenanceData
	}{
		{name: "nil attribution"},
		{name: "empty attribution", prov: &resultstore.ProvenanceData{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			const path = "movie.mp4"
			store := resultstore.New(1, []string{path})
			seedFamilyResult(store, path, "stable-result", "MOV-1", "")
			prior := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "retained"}}
			store.SetProvenance(path, prior)
			wrapped := &familyKeyedResultMap{Store: store, registry: newKeyedMutexRegistry()}
			before, err := store.GetMovieResult(path)
			require.NoError(t, err)
			incoming := before.Clone()
			incoming.Movie.Title = "updated"
			revisions, err := wrapped.CommitRescrape(path, incoming, before.Revision, nil, test.prov, nil)
			require.NoError(t, err)
			require.Equal(t, prior, store.GetProvenance(path))
			got, err := store.GetMovieResult(path)
			require.NoError(t, err)
			require.Equal(t, "updated", got.Movie.Title)
			require.Equal(t, map[string]uint64{"stable-result": got.Revision}, revisions)
		})
	}
}
