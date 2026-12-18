package worker

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type lockerFunc func(keys []string) func()

func (f lockerFunc) AcquireMany(keys []string) func() { return f(keys) }

func TestMovieFamilyCommitRescrapeLocksIncomingContentID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "OLD-1", ContentID: "oldcid"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"},
	})
	cur, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)

	var locked []string
	fam := newMovieFamily(store, lockerFunc(func(keys []string) func() {
		locked = append([]string(nil), keys...)
		return func() {}
	}), nil, "", "")

	incoming := &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "NEW-1", ContentID: "newcid"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"},
	}
	revs, err := fam.CommitRescrape("/f/a.mp4", incoming, cur.Revision, nil, nil, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ALIAS-1", "OLD-1", "cid:oldcid", "NEW-1", "cid:newcid"}, locked)
	assert.Contains(t, revs, "res-1")
}

func TestMovieFamilyWithWritebackSeparatesLockKeysAndWitnessIDs(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusRunning,
		Movie:         &models.Movie{ID: "CANON-1", ContentID: "storedcid"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"},
	})

	var locked []string
	var probed []string
	fam := &movieFamily{
		store: store,
		locker: lockerFunc(func(keys []string) func() {
			locked = append([]string(nil), keys...)
			return func() {}
		}),
		promoteWitness: func(id string) bool {
			probed = append(probed, id)
			return false
		},
	}

	incoming := &models.Movie{ID: "NEW-1", ContentID: "newcid"}
	err := fam.WithWriteback("/f/a.mp4", incoming, []string{"cid:extracid", "EXTRA-1"}, func() error { return nil })
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ALIAS-1", "CANON-1", "cid:storedcid", "NEW-1", "cid:newcid", "cid:extracid", "EXTRA-1"}, locked)
	assert.ElementsMatch(t, []string{"ALIAS-1", "CANON-1", "NEW-1", "EXTRA-1"}, probed)
	for _, id := range probed {
		assert.NotContains(t, id, "cid:")
	}
}

func TestMovieFamilyWithOverrideRetriesRekeyAndEchoesSnapshot(t *testing.T) {
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-a",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "CANON-1", ContentID: "cid1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-ALIAS"},
	})
	store.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID:      "res-b",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "NEW-ALIAS"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "OTHER"},
	})

	var lockedPerAttempt [][]string
	fam := newMovieFamily(store, lockerFunc(func(keys []string) func() {
		lockedPerAttempt = append(lockedPerAttempt, append([]string(nil), keys...))
		return func() {}
	}), nil, "", "")

	attempts := 0
	revs, err := fam.WithOverride("res-a", "OLD-ALIAS", func(key string) error {
		attempts++
		if attempts == 1 {
			assert.Equal(t, "OLD-ALIAS", key)
			require.NoError(t, store.AtomicUpdateFileResult("/f/a.mp4", func(r *resultstore.MovieResult) (*resultstore.MovieResult, error) {
				r.FileMatchInfo.MovieID = "NEW-ALIAS"
				return r, nil
			}))
			return ErrFamilyRekeyed
		}
		assert.Equal(t, "NEW-ALIAS", key)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	assert.Contains(t, lockedPerAttempt[0], "cid:cid1")
	assert.Contains(t, lockedPerAttempt[1], "NEW-ALIAS")
	assert.Equal(t, map[string]uint64{"res-a": 2, "res-b": 1}, revs)
}

func TestMovieFamilyEdgeBranches(t *testing.T) {
	fi := newFamilyIdentity()
	fi.addKey("   ")
	fi.addResult(nil)
	assert.Empty(t, fi.keys)

	var locked []string
	fam := newMovieFamily(nil, lockerFunc(func(keys []string) func() {
		locked = append([]string(nil), keys...)
		return func() {}
	}), nil, "", "")
	err := fam.WithIDs([]string{"cid:abc123", "MV-1"}, nil, false, func() error { return nil })
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"cid:abc123", "MV-1"}, locked)

	err = fam.WithWriteback("", nil, []string{"   ", "MV-2"}, func() error { return nil })
	require.NoError(t, err)

	_, err = (*movieFamily)(nil).CommitRescrape("/f/a.mp4", nil, 0, nil, nil, nil)
	require.ErrorContains(t, err, "store not configured")
	_, err = fam.CommitRescrape("/f/a.mp4", nil, 0, nil, nil, nil)
	require.ErrorContains(t, err, "store not configured")
}
