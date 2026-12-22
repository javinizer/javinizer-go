package worker

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// codex r43 P2c: the override key set folds the stored ContentID into the
// family lock ("cid:" surface) so a cross-job row collision serializes with
// any PATCH/apply holding that key.
func TestApplyFieldOverrideLocksContentIDKey(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	movie, prov := overrideFixture()
	movie.ID = "FO-9"
	movie.ContentID = "fo-9-content"
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-cid", Status: models.JobStatusCompleted, Movie: movie,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "FO-9"},
	})
	store.SetProvenance("/f/a.mp4", prov)
	pe := NewPosterEditor(store, nil)

	hold := pe.lockRegistry().Acquire("cid:fo-9-content")
	done := make(chan error, 1)
	go func() {
		_, _, err := pe.ApplyFieldOverride(context.Background(), "res-cid", "FO-9", "maker", "dmm")
		done <- err
	}()
	select {
	case <-done:
		t.Fatal("override ran while the cid key was held by a competing row write")
	case <-time.After(150 * time.Millisecond):
	}
	hold()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("override deadlocked against the released cid key")
	}
}

func TestApplyFieldOverride_UnsupportedField(t *testing.T) {
	movie, prov := overrideFixture()
	err := applyFieldOverride(movie, prov, "bogus_field", "dmm")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported field")
}

func TestApplyFieldOverride_NilProvenance(t *testing.T) {
	err := applyFieldOverride(&models.Movie{}, nil, "maker", "dmm")
	require.Error(t, err)
}

func overrideFixture() (*models.Movie, *resultstore.ProvenanceData) {
	dmmDate := time.Date(2021, 6, 1, 0, 0, 0, 0, time.UTC)
	prov := &resultstore.ProvenanceData{
		FieldSources:   map[string]string{"maker": "r18dev", "actresses": "r18dev"},
		ActressSources: map[string]string{"name:yuihatano": "r18dev"},
		ScraperResults: []*models.ScraperResult{
			{
				Source:        "r18dev",
				Title:         "R18 Title",
				Maker:         "R18 Maker",
				Genres:        []string{"HD"},
				ScreenshotURL: []string{"r18-shot"},
				Actresses:     []models.ActressInfo{{FirstName: "R18", LastName: "Actress"}},
			},
			{
				Source:           "dmm",
				ID:               "dmm-id",
				ContentID:        "dmm-content-id",
				Title:            "DMM Title",
				OriginalTitle:    "DMM Original Title",
				Description:      "DMM Description",
				Maker:            "DMM Studio",
				Label:            "DMM Label",
				Series:           "DMM Series",
				Director:         "DMM Director",
				ReleaseDate:      &dmmDate,
				Runtime:          120,
				Genres:           []string{"Drama", "Romance"},
				ScreenshotURL:    []string{"dmm-shot-1", "dmm-shot-2"},
				Actresses:        []models.ActressInfo{{DMMID: 555, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}},
				Rating:           &models.Rating{Score: 8.5, Votes: 42},
				PosterURL:        "dmm-poster-url",
				CoverURL:         "dmm-cover-url",
				TrailerURL:       "dmm-trailer-url",
				ShouldCropPoster: true,
			},
			{
				Source: "javlibrary",
				Title:  "JavLibrary Title",
			},
		},
	}
	movie := &models.Movie{
		ID:           "orig-id",
		Title:        "Orig Title",
		DisplayTitle: "Orig Title",
		Maker:        "Orig Maker",
		Actresses:    []models.Actress{{FirstName: "Orig"}},
	}
	return movie, prov
}

func TestApplyFieldOverride_AllFields(t *testing.T) {
	for _, key := range supportedFieldOverrideKeys {
		t.Run(key, func(t *testing.T) {
			movie, prov := overrideFixture()
			err := applyFieldOverride(movie, prov, key, "dmm")
			require.NoError(t, err)
			assert.Equal(t, "dmm", prov.FieldSources[key],
				"FieldSources[%s] should be dmm after override", key)

			dmm := findScraperResult(prov.ScraperResults, "dmm")
			require.NotNil(t, dmm)

			switch key {
			case "id":
				assert.Equal(t, dmm.ID, movie.ID)
			case "content_id":
				assert.Equal(t, dmm.ContentID, movie.ContentID)
			case "title", "display_title":
				assert.Equal(t, dmm.Title, movie.Title)
				assert.Equal(t, dmm.Title, movie.DisplayTitle)
			case "original_title":
				assert.Equal(t, dmm.OriginalTitle, movie.OriginalTitle)
			case "description":
				assert.Equal(t, dmm.Description, movie.Description)
			case "director":
				assert.Equal(t, dmm.Director, movie.Director)
			case "maker":
				assert.Equal(t, dmm.Maker, movie.Maker)
			case "label":
				assert.Equal(t, dmm.Label, movie.Label)
			case "series":
				assert.Equal(t, dmm.Series, movie.Series)
			case "runtime":
				assert.Equal(t, dmm.Runtime, movie.Runtime)
			case "release_date":
				require.NotNil(t, movie.ReleaseDate)
				assert.Equal(t, *dmm.ReleaseDate, *movie.ReleaseDate)
				assert.Equal(t, dmm.ReleaseDate.Year(), movie.ReleaseYear)
			case "rating_score":
				assert.Equal(t, dmm.Rating.Score, movie.RatingScore)
			case "rating_votes":
				assert.Equal(t, dmm.Rating.Votes, movie.RatingVotes)
			case "actresses":
				require.Len(t, movie.Actresses, 1)
				assert.Equal(t, "Yui", movie.Actresses[0].FirstName)
				assert.Equal(t, "dmm", prov.ActressSources["dmmid:555"])
			case "genres":
				require.Len(t, movie.Genres, 2)
				assert.Equal(t, "Drama", movie.Genres[0].Name)
			case "screenshot_urls":
				assert.Equal(t, []string{"dmm-shot-1", "dmm-shot-2"}, movie.Screenshots)
			case "poster_url":
				assert.Equal(t, dmm.PosterURL, movie.Poster.PosterURL)
			case "cover_url":
				assert.Equal(t, dmm.CoverURL, movie.Poster.CoverURL)
			case "trailer_url":
				assert.Equal(t, dmm.TrailerURL, movie.TrailerURL)
			case "should_crop_poster":
				assert.Equal(t, dmm.ShouldCropPoster, movie.Poster.ShouldCropPoster)
			}
		})
	}
}

func TestApplyFieldOverride_ConcurrentDifferentFieldsSameResult(t *testing.T) {
	for iter := 0; iter < 50; iter++ {
		movie, prov := overrideFixture()
		filePath := "test.mp4"
		resultID := "res-001"

		tracker := resultstore.New(1, []string{filePath})
		mr := &resultstore.MovieResult{
			ResultID:      resultID,
			FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movie.ID},
			Movie:         movie,
			Status:        models.JobStatusCompleted,
		}
		tracker.UpdateFileResult(filePath, mr)
		tracker.SetProvenance(filePath, prov)

		je := &BatchJob{
			results:      tracker,
			posterEditor: NewPosterEditor(tracker, nil),
		}

		var wg sync.WaitGroup
		ready := make(chan struct{})
		errs := make([]error, 2)

		wg.Add(2)
		go func() {
			defer wg.Done()
			<-ready
			_, _, errs[0] = je.ApplyFieldOverride(context.Background(), resultID, "maker", "dmm")
		}()
		go func() {
			defer wg.Done()
			<-ready
			_, _, errs[1] = je.ApplyFieldOverride(context.Background(), resultID, "title", "r18dev")
		}()
		close(ready)
		wg.Wait()

		require.NoError(t, errs[0], "maker override failed on iter %d", iter)
		require.NoError(t, errs[1], "title override failed on iter %d", iter)

		final, _, ok := tracker.GetFileResultByResultID(resultID)
		require.True(t, ok)
		require.NotNil(t, final.Movie)
		assert.Equal(t, "DMM Studio", final.Movie.Maker, "maker override lost on iter %d", iter)
		assert.Equal(t, "R18 Title", final.Movie.Title, "title override lost on iter %d", iter)

		finalProv := tracker.GetProvenance(filePath)
		require.NotNil(t, finalProv)
		assert.Equal(t, "dmm", finalProv.FieldSources["maker"], "maker provenance lost on iter %d", iter)
		assert.Equal(t, "r18dev", finalProv.FieldSources["title"], "title provenance lost on iter %d", iter)
	}
}

func TestApplyFieldOverride_NilMovie(t *testing.T) {
	_, prov := overrideFixture()
	prov = &resultstore.ProvenanceData{ScraperResults: prov.ScraperResults}
	err := applyFieldOverride(nil, prov, "maker", "dmm")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil movie")
}

func TestApplyFieldOverride_NilReleaseDateClearsYear(t *testing.T) {
	movie, prov := overrideFixture()
	movie.ReleaseYear = 1999
	dmm := findScraperResult(prov.ScraperResults, "dmm")
	require.NotNil(t, dmm)
	dmm.ReleaseDate = nil
	err := applyFieldOverride(movie, prov, "release_date", "dmm")
	require.NoError(t, err)
	assert.Nil(t, movie.ReleaseDate)
	assert.Equal(t, 0, movie.ReleaseYear)
}

func TestApplyFieldOverride_NilRatingScoresDefaultZero(t *testing.T) {
	movie, prov := overrideFixture()
	dmm := findScraperResult(prov.ScraperResults, "dmm")
	require.NotNil(t, dmm)
	dmm.Rating = nil
	require.NoError(t, applyFieldOverride(movie, prov, "rating_score", "dmm"))
	assert.Equal(t, float64(0), movie.RatingScore)
	require.NoError(t, applyFieldOverride(movie, prov, "rating_votes", "dmm"))
	assert.Equal(t, 0, movie.RatingVotes)
}

func TestApplyFieldOverride_EmptyActressListClearsSources(t *testing.T) {
	movie, prov := overrideFixture()
	dmm := findScraperResult(prov.ScraperResults, "dmm")
	dmm.Actresses = nil
	require.NoError(t, applyFieldOverride(movie, prov, "actresses", "dmm"))
	assert.Nil(t, movie.Actresses)
	assert.Nil(t, prov.ActressSources)
}

func TestApplyFieldOverride_EmptyGenreList(t *testing.T) {
	movie, prov := overrideFixture()
	dmm := findScraperResult(prov.ScraperResults, "dmm")
	dmm.Genres = nil
	require.NoError(t, applyFieldOverride(movie, prov, "genres", "dmm"))
	assert.Nil(t, movie.Genres)
}

func TestRebuildActressSources_EmptyKeySkipped(t *testing.T) {
	prov := &resultstore.ProvenanceData{}
	rebuildActressSources(prov, []models.Actress{{FirstName: "", LastName: "", JapaneseName: "", DMMID: 0}}, "dmm")
	assert.Nil(t, prov.ActressSources, "actress with no identifying fields yields no source keys")
}

func TestApplyFieldOverride_ResultNotFound(t *testing.T) {
	tracker := resultstore.New(1, []string{"x.mp4"})
	je := &BatchJob{results: tracker, posterEditor: NewPosterEditor(tracker, nil)}
	_, _, err := je.ApplyFieldOverride(context.Background(), "nope", "maker", "dmm")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestApplyFieldOverride_BogusSourceErrors(t *testing.T) {
	movie, prov := overrideFixture()
	filePath := "test.mp4"
	resultID := "res-001"
	tracker := resultstore.New(1, []string{filePath})
	tracker.UpdateFileResult(filePath, &resultstore.MovieResult{
		ResultID: resultID, FileMatchInfo: models.FileMatchInfo{Path: filePath}, Movie: movie, Status: models.JobStatusCompleted,
	})
	tracker.SetProvenance(filePath, prov)
	je := &BatchJob{results: tracker, posterEditor: NewPosterEditor(tracker, nil)}
	_, _, err := je.ApplyFieldOverride(context.Background(), resultID, "maker", "nonexistent-source")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "did not contribute")
}

func TestApplyFieldOverride_UnregisteredKeyHitsDefault(t *testing.T) {
	movie, prov := overrideFixture()
	fieldOverrideKeys["__test_no_case__"] = struct{}{}
	defer delete(fieldOverrideKeys, "__test_no_case__")
	err := applyFieldOverride(movie, prov, "__test_no_case__", "dmm")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unhandled field")
}

func TestApplyFieldOverride_PersistErrorWrapped(t *testing.T) {
	movie, _ := overrideFixture()
	filePath := "test.mp4"
	resultID := "res-001"
	tracker := resultstore.New(1, []string{filePath})
	tracker.UpdateFileResult(filePath, &resultstore.MovieResult{
		ResultID: resultID, FileMatchInfo: models.FileMatchInfo{Path: filePath}, Movie: movie, Status: models.JobStatusCompleted,
	})
	repo := mocks.NewMockMovieRepositoryInterface(t)
	repo.On("Upsert", mock.Anything, mock.Anything).Return(nil, errors.New("db down"))
	je := &BatchJob{results: tracker, posterEditor: NewPosterEditor(tracker, repo)}
	_, _, err := je.ApplyFieldOverride(context.Background(), resultID, "maker", "scraper")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "persist field override")
}

// seedPair writes the installed pair bytes for movieID inside dir.
func seedPair(t *testing.T, fs afero.Fs, dir, movieID string) {
	t.Helper()
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, dir+"/"+movieID+"-full.jpg", []byte("old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, dir+"/"+movieID+".jpg", []byte("old-crop"), 0o644))
}

// Unsafe stored canonical ID: the eviction is refused (no join over an
// unsafe path), the commit itself still lands with cleared crop state, and
// the pair bytes stay put (codex r33 parity with the PATCH path).
func TestApplyFieldOverride_SourceChangeUnsafeIDSkipsEviction(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-OV"
	store := resultstore.New(1, []string{"/f/ov.mp4"})
	store.UpdateFileResult("/f/ov.mp4", &resultstore.MovieResult{
		ResultID: "res-ov",
		Status:   models.JobStatusCompleted,
		Movie: &models.Movie{ID: "../evil", Poster: models.PosterState{
			PosterURL:        "https://old.example/p.jpg",
			CroppedPosterURL: "v1-crops/x.jpg",
		}},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/ov.mp4", MovieID: "OV-U"},
	})
	store.SetProvenance("/f/ov.mp4", &resultstore.ProvenanceData{
		ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "https://new.example/x.jpg"}},
	})
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "J-OV"})

	out, _, err := pe.ApplyFieldOverride(context.Background(), "res-ov", "OV-U", "poster_url", "dmm")
	require.NoError(t, err)
	assert.Empty(t, out.Movie.Poster.CroppedPosterURL, "state-side clearing applies (row stays coherent)")
	_, derr := fs.Stat(dir)
	assert.Error(t, derr, "no eviction machinery touched the filesystem for an unsafe ID")
}

// A wedged eviction-witness write aborts the override BEFORE any state or
// byte moves — commit never runs.
func TestApplyFieldOverride_SourceChangeWitnessWriteFailureAborts(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-OV"
	seedPair(t, base, dir, "OV-6")
	store := resultstore.New(1, []string{"/f/ov.mp4"})
	store.UpdateFileResult("/f/ov.mp4", &resultstore.MovieResult{
		ResultID:      "res-ov",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "OV-6", Poster: models.PosterState{PosterURL: "https://old.example/p.jpg", CroppedPosterURL: "v1/x.jpg"}},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/ov.mp4", MovieID: "OV-6"},
	})
	prov := &resultstore.ProvenanceData{
		FieldSources:   map[string]string{"title": "r18dev"},
		ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "https://new.example/x.jpg"}},
	}
	store.SetProvenance("/f/ov.mp4", prov)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: newCreateWedgeFS(base, ".evict-"), tempDir: "/tmp", jobID: "J-OV"})

	_, _, err := pe.ApplyFieldOverride(context.Background(), "res-ov", "OV-6", "poster_url", "dmm")
	require.ErrorContains(t, err, "stale poster eviction witness")
	got, gerr := store.GetMovieResult("/f/ov.mp4")
	require.NoError(t, gerr)
	assert.Equal(t, "https://old.example/p.jpg", got.Movie.Poster.PosterURL, "commit never ran — in-memory state unchanged")
	assert.Equal(t, "r18dev", store.GetProvenance("/f/ov.mp4").FieldSources["title"], "provenance untouched")
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		_, serr := base.Stat(dir + "/OV-6" + suffix)
		assert.NoError(t, serr, "pair intact")
	}
}

// Commit failure sweeps the never-armed witness — a stranded record would
// make the startup reconciler repeatedly evict for a commit that never
// happened.
func TestApplyFieldOverride_SourceChangeCommitFailureSweepsWitness(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-OV"
	seedPair(t, base, dir, "OV-7")
	store := resultstore.New(1, []string{"/f/ov.mp4"})
	store.UpdateFileResult("/f/ov.mp4", &resultstore.MovieResult{
		ResultID:      "res-ov",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "OV-7", Poster: models.PosterState{PosterURL: "https://old.example/p.jpg"}},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/ov.mp4", MovieID: "OV-7"},
	})
	store.SetProvenance("/f/ov.mp4", &resultstore.ProvenanceData{
		ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "https://new.example/x.jpg"}},
	})
	pe := newEditorForStore(store)
	committer := NewEditCommitter(failTransactor{err: errWedgeWorker}, newKeyedMutexRegistry(), "J-OV", newKeyedMutexRegistry())
	pe.attachEnv(&posterEditEnv{
		fs: base, tempDir: "/tmp", jobID: "J-OV", committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			return &models.Job{}, nil
		},
	})

	_, _, err := pe.ApplyFieldOverride(context.Background(), "res-ov", "OV-7", "poster_url", "dmm")
	require.ErrorIs(t, err, errWedgeWorker)
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		_, serr := base.Stat(dir + "/OV-7" + suffix)
		assert.NoError(t, serr, "eviction runs only on success — pair intact")
	}
	matches, gerr := afero.Glob(base, dir+"/.evict-*.json")
	require.NoError(t, gerr)
	assert.Empty(t, matches, "witness swept after failed commit")
}

var errWedgeWorker = errWedgeTypeWorker{}

type errWedgeTypeWorker struct{}

func (errWedgeTypeWorker) Error() string { return "tx wedged" }

// codex P2 round 5 (PR211): the canonical pair is keyed by MOVIE ID and can
// be shared by sibling results in the same job. Overriding ONE of them must
// keep the pair until no sibling references it — the other sibling's preview
// must not 404.
func TestApplyFieldOverride_EvictionGatedOnSiblingShare(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-OV"
	seedPair(t, fs, dir, "SIB-1")
	store := resultstore.New(3, []string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4"})
	for _, rec := range []struct{ fp, resID string }{{"/f/a.mp4", "res-a"}, {"/f/b.mp4", "res-b"}, {"/f/c.mp4", "res-other"}} {
		movieID := "SIB-1"
		if rec.resID == "res-other" {
			movieID = "OTHER-9" // non-matching sibling exercises the loop's ID filter
		}
		store.UpdateFileResult(rec.fp, &resultstore.MovieResult{
			ResultID:      rec.resID,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: movieID, Poster: models.PosterState{PosterURL: "https://old.example/p.jpg", CroppedPosterURL: "v1/SIB-1.jpg"}},
			FileMatchInfo: models.FileMatchInfo{Path: rec.fp, MovieID: movieID},
		})
	}
	store.SetProvenance("/f/a.mp4", &resultstore.ProvenanceData{
		ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "https://new.example/p.jpg"}},
	})
	store.SetProvenance("/f/b.mp4", &resultstore.ProvenanceData{
		ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "https://new.example/p.jpg"}},
	})
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "J-OV"})

	out, _, err := pe.ApplyFieldOverride(context.Background(), "res-a", "SIB-1", "poster_url", "dmm")
	require.NoError(t, err)
	require.NotNil(t, out)
	assert.Equal(t, "https://new.example/p.jpg", out.Movie.Poster.PosterURL)
	assert.Empty(t, out.Movie.Poster.CroppedPosterURL, "the overridden row releases its old-source pointer")

	sib, serr := store.GetMovieResult("/f/b.mp4")
	require.NoError(t, serr)
	assert.Equal(t, "https://old.example/p.jpg", sib.Movie.Poster.PosterURL)
	assert.Equal(t, "v1/SIB-1.jpg", sib.Movie.Poster.CroppedPosterURL, "sibling preview untouched")

	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		_, serr := fs.Stat(dir + "/SIB-1" + suffix)
		assert.NoError(t, serr, "pair stays while a sibling references it")
	}
	entries, gerr := afero.ReadDir(fs, dir)
	require.NoError(t, gerr)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".evict-", "no eviction witness written")
	}

	// codex P2 round 6: once the LAST sibling migrates off the old source,
	// its own override must finally evict — nobody references the old bytes.
	out2, _, err2 := pe.ApplyFieldOverride(context.Background(), "res-b", "SIB-1", "poster_url", "dmm")
	require.NoError(t, err2)
	require.NotNil(t, out2)
	assert.Empty(t, out2.Movie.Poster.CroppedPosterURL)
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		_, serr := fs.Stat(dir + "/SIB-1" + suffix)
		assert.Error(t, serr, "last-sibling migration evicts the old pair: %s", suffix)
	}
}

// codex P2 round 9 (PR211): on legacy rows whose canonical Movie.ID is
// empty, the pair's shared identity is the matcher alias — a sibling still
// on the OLD source must block eviction (its preview references the alias
// pair); once the last sibling migrates, eviction proceeds.
func TestApplyFieldOverride_SiblingShareLegacyAliasBlocksEviction(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-LEG"
	seedPair(t, fs, dir, "LEG-9")
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	for _, rec := range []struct{ fp, resID string }{{"/f/a.mp4", "res-a"}, {"/f/b.mp4", "res-b"}} {
		store.UpdateFileResult(rec.fp, &resultstore.MovieResult{
			ResultID:      rec.resID,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "", Poster: models.PosterState{PosterURL: "https://old.example/leg.jpg", CroppedPosterURL: "v1/LEG-9.jpg"}},
			FileMatchInfo: models.FileMatchInfo{Path: rec.fp, MovieID: "LEG-9"},
		})
		store.SetProvenance(rec.fp, &resultstore.ProvenanceData{
			ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "https://new.example/leg.jpg"}},
		})
	}
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "J-LEG"})

	out1, _, err1 := pe.ApplyFieldOverride(context.Background(), "res-b", "LEG-9", "poster_url", "dmm")
	require.NoError(t, err1)
	require.NotNil(t, out1)
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		_, serr := fs.Stat(dir + "/LEG-9" + suffix)
		assert.NoError(t, serr, "sibling's preview preserved while she references the old source")
	}

	// Second sibling migrates too: nobody reads the old pair now.
	out2, _, err2 := pe.ApplyFieldOverride(context.Background(), "res-a", "LEG-9", "poster_url", "dmm")
	require.NoError(t, err2)
	require.NotNil(t, out2)
	for _, suffix := range []string{"-full.jpg", ".jpg"} {
		_, serr := fs.Stat(dir + "/LEG-9" + suffix)
		assert.Error(t, serr, "last-sibling migration evicts the alias pair: %s", suffix)
	}
}

func TestLegacyFamilySaveRendersDisplayTitle(t *testing.T) {
	for _, withRepository := range []bool{false, true} {
		t.Run(map[bool]string{false: "in memory", true: "persisted"}[withRepository], func(t *testing.T) {
			const path = "synthetic.mp4"
			store := resultstore.New(1, []string{path})
			seedFamilyResult(store, path, "title-result", "TITLE-005", "title005")
			var repo database.MovieRepositoryInterface
			if withRepository {
				db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
				require.NoError(t, err)
				t.Cleanup(func() { _ = db.Close() })
				require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
				repo = database.NewMovieRepository(db)
			}
			pe := NewPosterEditor(store, repo)
			movie := &models.Movie{ID: "TITLE-005", ContentID: "title005", Title: "After", DisplayTitle: "Stale"}
			_, _, err := pe.UpdateMovieFamilyWithEcho(t.Context(), movie.ID, "title-result", movie, FamilySaveOptions{
				RenderDisplayTitle: func(_ context.Context, loaded *models.Movie) string { return loaded.ID + " " + loaded.Title },
			})
			require.NoError(t, err)
			published, _, found := store.GetFileResultByResultID("title-result")
			require.True(t, found)
			require.Equal(t, "TITLE-005 After", published.Movie.DisplayTitle)
			if withRepository {
				stored, err := repo.FindByID(t.Context(), movie.ID)
				require.NoError(t, err)
				require.Equal(t, published.Movie.DisplayTitle, stored.DisplayTitle)
			}
		})
	}
}

func TestEditCommitterRendersCreditDisplayTitleBeforeEnvelope(t *testing.T) {
	for _, failEnvelope := range []bool{false, true} {
		t.Run(map[bool]string{false: "commit", true: "rollback"}[failEnvelope], func(t *testing.T) {
			db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
			require.NoError(t, err)
			t.Cleanup(func() { _ = db.Close() })
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			repo := database.NewMovieRepository(db)
			canonical := models.Actress{FirstName: "Canonical", Verified: true, Origin: "user"}
			require.NoError(t, db.Create(&canonical).Error)
			original, err := repo.Upsert(t.Context(), &models.Movie{ID: "TITLE-006", Title: "Before", DisplayTitle: "Before derived", Actresses: []models.Actress{canonical}})
			require.NoError(t, err)
			require.NoError(t, database.NewMovieCreditRepository(db).UpdateOverride(t.Context(), original.Credits[0].ID, "Chosen", true))
			candidate := original.Clone()
			candidate.Title = "After"
			candidate.Credits = nil // ordinary API edit discards read-only credits
			published := false
			envelopeErr := errors.New("injected envelope failure")
			err = NewEditCommitter(db, nil, "", nil).Commit(t.Context(), &EditCommitPlan{
				UpsertMovie: candidate,
				RenderDisplayTitle: func(_ context.Context, loaded *models.Movie) string {
					require.Len(t, loaded.Credits, 1)
					require.NotNil(t, loaded.Credits[0].Actress)
					return loaded.Credits[0].RenderName(true, "Canonical") + " - " + loaded.Title
				},
				EnvelopeFn: func() (*models.Job, error) {
					require.Equal(t, "Chosen - After", candidate.DisplayTitle)
					if failEnvelope {
						return nil, envelopeErr
					}
					return nil, nil
				},
				Publish: func() error { published = true; return nil },
			})
			stored, readErr := repo.FindByID(t.Context(), original.ID)
			require.NoError(t, readErr)
			if failEnvelope {
				require.ErrorIs(t, err, envelopeErr)
				require.False(t, published)
				require.Equal(t, original.Title, stored.Title)
				require.Equal(t, original.DisplayTitle, stored.DisplayTitle)
			} else {
				require.NoError(t, err)
				require.True(t, published)
				require.Equal(t, candidate.DisplayTitle, stored.DisplayTitle)
				require.Equal(t, candidate.RenderGeneration, stored.RenderGeneration)
			}
		})
	}
}

func TestFamilyRevisionSnapshotNilAccessor(t *testing.T) {
	require.Nil(t, (*movieFamily)(nil).Snapshot("ANY-1"))
	require.Nil(t, newMovieFamily(nil, nil, nil, "", "").Snapshot("ANY-1"))
}

type lockerFunc func(keys []string) func()

func (f lockerFunc) AcquireMany(keys []string) func() { return f(keys) }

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

type multipartDownloadWorkflow struct {
	stubApplyWorkflow
	dl      *downloader.Downloader
	mu      sync.Mutex
	results []*workflow.ApplyResult
}

func (w *multipartDownloadWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	outcome, err := w.dl.Download(ctx, downloader.DownloadCmd{
		Movie:                  cmd.Movie,
		DestDir:                cmd.DestPath,
		Multipart:              &downloader.MultipartInfo{IsMultiPart: cmd.Match.IsMultiPart, PartNumber: cmd.Match.PartNumber, PartSuffix: cmd.Match.PartSuffix},
		OverwriteExistingMedia: cmd.OverwriteExistingMedia,
		Dedup:                  cmd.Dedup,
	})
	if err != nil && outcome == nil {
		return nil, err
	}
	result := &workflow.ApplyResult{Movie: cmd.Movie}
	if outcome != nil {
		result.DownloadPaths = outcome.CreatedPaths
	}
	w.mu.Lock()
	w.results = append(w.results, result)
	w.mu.Unlock()
	return result, err
}

func (w *multipartDownloadWorkflow) applyResults() []*workflow.ApplyResult {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]*workflow.ApplyResult(nil), w.results...)
}

func TestApplyPhase_MultipartSharedMediaDownloadsOnce(t *testing.T) {
	validJPEG := func() []byte {
		var buf bytes.Buffer
		require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 600, 400)), &jpeg.Options{Quality: 90}))
		return buf.Bytes()
	}()
	tests := []struct {
		name      string
		configure func(*downloader.Config)
		movie     func(string) *models.Movie
		path      string
		body      []byte
	}{
		{
			name: "shared trailer",
			configure: func(cfg *downloader.Config) {
				cfg.DownloadTrailer = true
				cfg.TrailerFormat = "<ID>-trailer.mp4"
			},
			movie: func(url string) *models.Movie {
				return &models.Movie{ID: "TEST-015", TrailerURL: url}
			},
			path: "/output/TEST-015-trailer.mp4",
			body: []byte("trailer bytes"),
		},
		{
			name: "shared cover",
			configure: func(cfg *downloader.Config) {
				cfg.DownloadCover = true
				cfg.FanartFormat = "<ID>-fanart.jpg"
			},
			movie: func(url string) *models.Movie {
				return &models.Movie{ID: "TEST-015", Poster: models.PosterState{CoverURL: url}}
			},
			path: "/output/TEST-015-fanart.jpg",
			body: []byte("cover bytes"),
		},
		{
			name: "shared direct poster",
			configure: func(cfg *downloader.Config) {
				cfg.DownloadPoster = true
				cfg.PosterFormat = "<ID>-poster.jpg"
			},
			movie: func(url string) *models.Movie {
				return &models.Movie{ID: "TEST-015", Poster: models.PosterState{PosterURL: url}}
			},
			path: "/output/TEST-015-poster.jpg",
			body: []byte("poster bytes"),
		},
		{
			name: "shared cropped poster",
			configure: func(cfg *downloader.Config) {
				cfg.DownloadPoster = true
				cfg.PosterFormat = "<ID>-poster.jpg"
			},
			movie: func(url string) *models.Movie {
				return &models.Movie{ID: "TEST-015", Poster: models.PosterState{CoverURL: url, ShouldCropPoster: true}}
			},
			path: "/output/TEST-015-poster.jpg",
			body: validJPEG,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/octet-stream")
				_, _ = w.Write(tc.body)
			}))
			defer server.Close()

			fs := afero.NewMemMapFs()
			cfg := &downloader.Config{MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ActressFolder: "actors"}}
			tc.configure(cfg)
			dl := downloader.NewDownloader(server.Client(), fs, cfg, nil)
			wf := &multipartDownloadWorkflow{dl: dl}
			inputs := makeApplyInputs(wf)
			inputs.Concurrency.MaxWorkers = 2
			inputs.Results = map[string]*resultstore.MovieResult{
				"/source/TEST-015-pt1.mp4": {
					FileMatchInfo: models.FileMatchInfo{Path: "/source/TEST-015-pt1.mp4", MovieID: "TEST-015", IsMultiPart: true, PartNumber: 1, PartSuffix: "-pt1"},
					Status:        models.JobStatusCompleted,
					Movie:         tc.movie(server.URL + "/media"),
				},
				"/source/TEST-015-pt2.mp4": {
					FileMatchInfo: models.FileMatchInfo{Path: "/source/TEST-015-pt2.mp4", MovieID: "TEST-015", IsMultiPart: true, PartNumber: 2, PartSuffix: "-pt2"},
					Status:        models.JobStatusCompleted,
					Movie:         tc.movie(server.URL + "/media"),
				},
			}

			NewApplyPhase().Run(context.Background(), inputs, ApplyPhaseConfig{
				Destination:            "/output",
				Download:               true,
				OverwriteExistingMedia: true,
				OrganizeOptions:        workflow.OrganizeOptions{Skip: true},
			})

			results := wf.applyResults()
			require.Len(t, results, 2)
			createdCount := 0
			for _, result := range results {
				createdCount += len(result.DownloadPaths)
			}
			assert.Equal(t, 1, createdCount)
			assert.Equal(t, int32(1), requests.Load())
			got, err := afero.ReadFile(fs, tc.path)
			require.NoError(t, err)
			if tc.name == "shared cropped poster" {
				assert.NotEmpty(t, got)
			} else {
				assert.Equal(t, tc.body, got)
			}
		})
	}
}
