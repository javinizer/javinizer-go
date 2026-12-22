package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

// TestUpdatePosterFromURL_DBUpsertError verifies that DB upsert failures
// are logged but do not propagate to the caller (best-effort semantics).
func TestUpdatePosterFromURL_DBUpsertError(t *testing.T) {
	job := newBatchJob([]string{"/test/file.mp4"})
	job.results.UpdateFileResult("/test/file.mp4", &resultstore.MovieResult{
		Status: models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "ABC-002",
			Poster: models.PosterState{
				PosterURL: "https://example.com/old.jpg",
			},
		},
		FileMatchInfo: models.FileMatchInfo{
			Path:    "/test/file.mp4",
			MovieID: "ABC-002",
		},
	})

	movieRepo := mocks.NewMockMovieRepositoryInterface(t)
	job.posterEditor = NewPosterEditor(job.results, movieRepo)

	existingMovie := &models.Movie{
		ID: "ABC-002",
		Poster: models.PosterState{
			PosterURL: "https://example.com/old.jpg",
		},
	}

	movieRepo.EXPECT().FindByID(context.TODO(), "ABC-002").Return(existingMovie, nil)
	movieRepo.EXPECT().Upsert(context.TODO(), existingMovie).Return(nil, errors.New("db connection lost"))

	// Best-effort: error should NOT propagate
	err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-002", "https://example.com/new.jpg", "https://example.com/new-crop.jpg")
	require.NoError(t, err)

	// In-memory state should still be updated
	result, err := job.results.GetMovieResult("/test/file.mp4")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/new.jpg", result.Movie.Poster.PosterURL)
}

// TestUpdatePosterFromURL_DBFindByIDError verifies that FindByID failures
// are logged but do not propagate to the caller (best-effort semantics).
func TestUpdatePosterFromURL_DBFindByIDError(t *testing.T) {
	job := newBatchJob([]string{"/test/file.mp4"})
	job.results.UpdateFileResult("/test/file.mp4", &resultstore.MovieResult{
		Status: models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "ABC-003",
			Poster: models.PosterState{
				PosterURL: "https://example.com/old.jpg",
			},
		},
		FileMatchInfo: models.FileMatchInfo{
			Path:    "/test/file.mp4",
			MovieID: "ABC-003",
		},
	})

	movieRepo := mocks.NewMockMovieRepositoryInterface(t)
	job.posterEditor = NewPosterEditor(job.results, movieRepo)

	movieRepo.EXPECT().FindByID(context.TODO(), "ABC-003").Return(nil, errors.New("not found"))

	// Best-effort: error should NOT propagate
	err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-003", "https://example.com/new.jpg", "https://example.com/new-crop.jpg")
	require.NoError(t, err)

	// In-memory state should still be updated
	result, err := job.results.GetMovieResult("/test/file.mp4")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/new.jpg", result.Movie.Poster.PosterURL)
}

// TestUpdatePosterFromURL_DBFindByIDReturnsNil verifies that if FindByID
// returns nil without error, Upsert is not called (movie not in DB).
func TestUpdatePosterFromURL_DBFindByIDReturnsNil(t *testing.T) {
	job := newBatchJob([]string{"/test/file.mp4"})
	job.results.UpdateFileResult("/test/file.mp4", &resultstore.MovieResult{
		Status: models.JobStatusCompleted,
		Movie: &models.Movie{
			ID: "ABC-004",
			Poster: models.PosterState{
				PosterURL: "https://example.com/old.jpg",
			},
		},
		FileMatchInfo: models.FileMatchInfo{
			Path:    "/test/file.mp4",
			MovieID: "ABC-004",
		},
	})

	movieRepo := mocks.NewMockMovieRepositoryInterface(t)
	job.posterEditor = NewPosterEditor(job.results, movieRepo)

	// FindByID returns nil movie, no error — Upsert should NOT be called
	movieRepo.EXPECT().FindByID(context.TODO(), "ABC-004").Return(nil, nil)

	err := job.posterEditor.UpdatePosterFromURL(context.TODO(), "ABC-004", "https://example.com/new.jpg", "https://example.com/new-crop.jpg")
	require.NoError(t, err)

	result, err := job.results.GetMovieResult("/test/file.mp4")
	require.NoError(t, err)
	assert.Equal(t, "https://example.com/new.jpg", result.Movie.Poster.PosterURL)
}

type failAtomicUpdater struct {
	resultstore.Store
	err error
}

func (f *failAtomicUpdater) UpdateFileResult(string, *resultstore.MovieResult) {}
func (f *failAtomicUpdater) UpsertFileResultWithProvenance(string, *resultstore.MovieResult, *resultstore.ProvenanceData) {
}
func (f *failAtomicUpdater) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if f.Store == nil {
		return nil, errors.New("not found")
	}
	return f.Store.GetMovieResult(fp)
}
func (f *failAtomicUpdater) SetProvenance(string, *resultstore.ProvenanceData) {}
func (f *failAtomicUpdater) UpdateMovie(string, *models.Movie) error           { return nil }
func (f *failAtomicUpdater) MarkExcluded(string)                               {}
func (f *failAtomicUpdater) AtomicUpdateFileResult(string, func(*resultstore.MovieResult) (*resultstore.MovieResult, error)) error {
	return f.err
}

func (f *failAtomicUpdater) AtomicUpdateFileResultWithProvenance(string, func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return f.err
}

func (f *failAtomicUpdater) AtomicUpdateFileResultWithProvenanceAfter(string, func(func() error) error, func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return f.err
}

type failTransactor struct{ err error }

func (t failTransactor) WithEditTx(context.Context, func(database.EditUnit) error) error {
	return t.err
}

type okTransactor struct{ calls int }

func (t *okTransactor) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	t.calls++
	return fn(database.EditUnit{})
}

type noFamilyLookup struct{ resultstore.Store }

func (noFamilyLookup) FindMovieResultForMovieID(string) (*resultstore.MovieResult, error) {
	return nil, nil
}

func seedFamilyResult(store resultstore.Store, path, resultID, movieID, contentID string) {
	store.UpdateFileResult(path, &resultstore.MovieResult{
		ResultID:      resultID,
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: movieID, ContentID: contentID},
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movieID},
	})
}

func newEditorForStore(store resultstore.Store) *PosterEditor {
	return NewPosterEditor(store, nil)
}

func TestPosterEditorLockRegistryLazyInit(t *testing.T) {
	pe := &PosterEditor{}
	reg := pe.lockRegistry()
	require.NotNil(t, reg)
	assert.Same(t, reg, pe.lockRegistry(), "second call returns the memoized registry")
}

// Movie ID clearing is an identity-change request — rejected up-front
// (codex P1-F): a blank ID would restamp every part's matcher key and drop
// the family out of the result index entirely.
func TestUpdateMovieFamilyRejectsEmptyID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "NE-1", "")
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "NE-1"}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "", Title: "cleared"}), &conflict)
}

func TestUpdateMovieSingleRejectsEmptyID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "NE-2", "")
	pe := newEditorForStore(store)
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, pe.UpdateMovieSingle(context.Background(), "/f/a.mp4", &models.Movie{ID: "", Title: "cleared"}), &conflict)
}

func TestPublishCandidatesRewritesRekeyedFileMatchInfo(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "OLD-1", "")
	store.SetFileMatchInfo("/f/a.mp4", models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-1"})
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "OLD-1"}
	cur, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	cand := cur.Clone()
	cand.FileMatchInfo.MovieID = "NEW-9"
	cand.Movie.ID = "NEW-9"
	require.NoError(t, m.publishCandidates(map[string]*resultstore.MovieResult{"/f/a.mp4": cand}))
	fmi, ok := store.GetFileMatchInfo("/f/a.mp4")
	require.True(t, ok)
	assert.Equal(t, "NEW-9", fmi.MovieID, "rekeyed candidates must rewrite the live match-info map")
}

func TestCommitCandidateLegacyPublishErrorSkipsPersist(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-1", "")
	persistCalled := false
	pe := NewPosterEditor(&failAtomicUpdater{Store: store, err: errors.New("boom")}, nil)
	pe.attachEnv(&posterEditEnv{persistFn: func() error {
		persistCalled = true
		return nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-1"}
	err := m.commitCandidate(context.Background(), map[string]*resultstore.MovieResult{
		"/f/a.mp4": {Movie: &models.Movie{ID: "SSNI-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "SSNI-1"}},
	}, nil, nil)
	require.Error(t, err)
	assert.False(t, persistCalled, "publish failure must stop before the persist leg")
}

func TestCommitCandidateLegacyPersistFailureIsWarnedNotReturned(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-2", "")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{persistFn: func() error { return errors.New("disk full") }})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-2"}
	require.NoError(t, m.commitCandidate(context.Background(), map[string]*resultstore.MovieResult{}, nil, nil),
		"post-commit envelope persist failures degrade to a warning (state is committed)")
}

func TestUpdateMovieFamilyRejectsNilMovie(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "X-2"}
	require.ErrorContains(t, m.UpdateMovieFamily(context.Background(), nil), "movie is required")
}

func TestUpdateMovieFamilyEmptyCandidatesIsTypedEmptyError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		Status:        models.JobStatusCompleted,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "M-EMPTY"},
	})
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "M-EMPTY"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "M-EMPTY"})
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

func TestUpdateMovieFamilyRejectsUnsafeRekeyID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-8", "")
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-8"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "../evil"})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict)
}

func TestUpdateMovieFamilyClearsStaleCroppedOnSourceChange(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-1",
		Status:   models.JobStatusCompleted,
		Movie: &models.Movie{ID: "SSNI-9", Poster: models.PosterState{
			PosterURL: "https://img.example/a.jpg",
		}},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "SSNI-9"},
	})
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-9"}
	movie := &models.Movie{ID: "SSNI-9", Poster: models.PosterState{
		PosterURL:        "https://img.example/b.jpg",
		CroppedPosterURL: "https://img.example/old-crop.jpg",
	}}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), movie))
	assert.Empty(t, movie.Poster.CroppedPosterURL, "crop URL referencing evicted bytes must be cleared with the geometry")
}

func TestUpdateMovieFamilyStalePosterFallbackToMatcherKey(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "KEY-9"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "KEY-9"},
	})
	pe := NewPosterEditor(noFamilyLookup{store}, nil)
	m := &LockedMovieOps{pe: pe, movieID: "KEY-9"}
	movie := &models.Movie{ID: "KEY-9", Poster: models.PosterState{PosterURL: "https://img.example/new.jpg"}}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), movie))
}

// --- poster-pair relocation (rekey) ---

func familyRelocationSetup(t *testing.T) (resultstore.Store, afero.Fs, string) {
	t.Helper()
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "SSNI-R1-full.jpg"), []byte("full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "SSNI-R1.jpg"), []byte("crop"), 0o644))
	return store, fs, dir
}

func TestUpdateMovieFamilyRelocationSuccessAndNewIDPairEvicted(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	movie := &models.Movie{ID: "SSNI-N9", Poster: models.PosterState{PosterURL: "https://img.example/changed.jpg"}}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), movie))
	_, errOld := fs.Stat(filepath.Join(dir, "SSNI-N9-full.jpg"))
	assert.Error(t, errOld, "relocatable pair is evicted once its source changed (it was stale at the new name)")
}

func TestUpdateMovieFamilyRelocationRejectsExistingTarget(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "SSNI-N9-full.jpg"), []byte("preexisting"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "already exists")
	for _, name := range []string{"SSNI-R1-full.jpg", "SSNI-R1.jpg"} {
		_, statErr := fs.Stat(filepath.Join(dir, name))
		assert.NoError(t, statErr, "originals must remain after a rejected relocation")
	}
}

func TestUpdateMovieFamilyCommitFailureRollsBackRelocation(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	pe := newEditorForStore(store)
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9", committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9", Poster: models.PosterState{PosterURL: "https://img.example/new.jpg"}})
	require.ErrorContains(t, err, "tx wedged")
	for _, name := range []string{"SSNI-R1-full.jpg", "SSNI-R1.jpg"} {
		_, statErr := fs.Stat(filepath.Join(dir, name))
		assert.NoError(t, statErr, "pair must be rolled back to the old identity after a failed commit")
	}
}

// codex r33 P1: a stored canonical ID carrying traversal components must
// never reach a filesystem join — the save proceeds, the pair simply stays
// at its existing name.
func TestUpdateMovieFamilySkipsRelocationForUnsafeStoredID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-1",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "../legacy-evil"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "../legacy-evil"},
	})
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/tmp/posters/JOB-9", 0o755))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "../legacy-evil"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-SAFE", Title: "t"}))
	got, err := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, err)
	assert.Equal(t, "SSNI-SAFE", got.Movie.ID, "the save itself still commits")
	for _, escaped := range []string{"/tmp/posters/legacy-evil-full.jpg", "/tmp/posters/legacy-evil.jpg", "/tmp/legacy-evil-full.jpg", "/tmp/legacy-evil.jpg"} {
		_, statErr := fs.Stat(escaped)
		assert.Error(t, statErr, "unsafe stored ID must never resolve outside the poster dir: %s", escaped)
	}
}

// --- codex r43: case-only rekeys + stat-error abort ---

// capVariantSetup relocates under a case-ONLY spelling change.
func capVariantStore(t *testing.T) (resultstore.Store, afero.Fs, string) {
	t.Helper()
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "CAP-1", "cap1-content")
	fs := afero.NewMemMapFs() // case-SENSITIVE by construction
	dir := filepath.Join("/tmp", "posters", "JOB-C1")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "CAP-1-full.jpg"), []byte("full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "CAP-1.jpg"), []byte("crop"), 0o644))
	return store, fs, dir
}

// Case-sensitive fs: a pure-capitalization rekey moves the pair (r43 P2a).
func TestUpdateMovieFamilyCaseOnlyRekeyRelocatesOnCaseSensitiveFS(t *testing.T) {
	store, fs, dir := capVariantStore(t)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-C1"})
	m := &LockedMovieOps{pe: pe, movieID: "CAP-1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "cap-1"}))
	_, statErr := fs.Stat(filepath.Join(dir, "cap-1.jpg"))
	assert.NoError(t, statErr, "pair moved to the new-case identity")
	_, oldErr := fs.Stat(filepath.Join(dir, "CAP-1.jpg"))
	assert.Error(t, oldErr, "old-case name released")
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-CAP-1.json"))
	assert.Error(t, wErr, "witness swept after commit")
}

// Case-insensitive fs: both spellings resolve to the same entry — no move.
func TestUpdateMovieFamilyCaseOnlyRekeySkipsOnCaseInsensitiveFS(t *testing.T) {
	store, fs, dir := capVariantStore(t)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-C1", ciProbe: func(string) bool { return true }})
	m := &LockedMovieOps{pe: pe, movieID: "CAP-1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "cap-1"}))
	_, statErr := fs.Stat(filepath.Join(dir, "CAP-1.jpg"))
	assert.NoError(t, statErr, "pair untouched — same on-disk entry")
}

// r43 P2b: a transient source-stat error aborts the relocation coherently —
// no commit, no moved bytes, no silent leg drop.
func TestUpdateMovieFamilyRekeyAbortsOnSourceStatError(t *testing.T) {
	store, base, dir := familyRelocationSetup(t)
	fs := newStatFailSuffixFS(base, "SSNI-R1-full.jpg", os.ErrPermission)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "source stat")
	_, statErr := base.Stat(filepath.Join(dir, "SSNI-R1-full.jpg"))
	assert.NoError(t, statErr, "nothing moved")
	got, gErr := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, gErr)
	assert.Equal(t, "SSNI-R1", got.Movie.ID, "state stays on the old identity")
}

// --- stale-pair eviction ---

func TestEvictStalePosterPairUnsafeIDNoop(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/tmp/posters/JOB-9", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/tmp/posters/sentinelfull.jpg", []byte("keep"), 0o644))
	store := resultstore.New(1, []string{"/f/a.mp4"})
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-G"}
	m.evictStalePosterPair("../../sentine", "") // would clean to a path outside JOB-9 if joined naively
	m.evictStalePosterPair("", "")              // bare-name guard
	_, err := fs.Stat("/tmp/posters/sentinelfull.jpg")
	assert.NoError(t, err, "no bytes outside the intended dir are ever removed for unsafe IDs")
}

// codex cloud P2: when the eviction witness cannot persist BEFORE the commit,
// the save aborts pre-commit — never a durable commit with zero recovery record.

func TestUpdateMovieFamilySourceChangeAbortOnWedgedEvictWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-w", "SRCW-9", "")
	mr, gerr := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, gerr)
	require.NotNil(t, mr.Movie)
	mr.Movie.Poster.PosterURL = "https://cook/old.jpg"
	mr.Movie.Poster.CoverURL = "https://cook/old-cover.jpg"
	store.UpdateFileResult("/f/a.mp4", mr)

	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/tmp/posters/J-EW2", 0o755))
	wedged := newCreateWedgeFS(fs, ".evict-")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: wedged, tempDir: "/tmp", jobID: "JOB-EW2"})
	err := pe.UpdateMovieFamily(context.Background(), "SRCW-9", "res-w", &models.Movie{ID: "SRCW-9", Poster: models.PosterState{PosterURL: "https://cook/new.jpg"}}, FamilySaveOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stale poster eviction witness")
	// the save aborted BEFORE commitCandidate → family state untouched.
	cur, cErr := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, cErr)
	assert.Equal(t, "https://cook/old.jpg", cur.Movie.Poster.PosterURL, "pre-commit state unchanged by an aborted write")
}

func TestEvictStalePosterPairWarnsOnRemoveFailure(t *testing.T) {
	store, base, dir := familyRelocationSetup(t)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: newRemoveFailAllFS(base, "simulated remove failure"), tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	m.evictStalePosterPair("SSNI-R1", "")
	_, statErr := base.Stat(filepath.Join(dir, "SSNI-R1.jpg"))
	assert.NoError(t, statErr, "failed removals leave bytes in place")
}

func overrideTestResult(store resultstore.Store) {
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-ovr",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "OVR-1", Maker: "Old Maker", Actresses: []models.Actress{{ID: 0, FirstName: "anon"}}},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OVR-1"},
	})
	store.SetProvenance("/f/a.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{}})
}

func TestApplyFieldOverrideRejectsIdentityKeys(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	overrideTestResult(store)
	pe := newEditorForStore(store)
	for _, key := range []string{"content_id", "id"} {
		m := &LockedMovieOps{pe: pe, movieID: "OVR-1"}
		_, _, err := m.ApplyFieldOverride(context.Background(), "res-ovr", key, "dmm")
		var conflict *EditAdmissionConflictError
		require.ErrorAs(t, err, &conflict, "identity keys must go through rescrape (%s)", key)
	}
}

func TestApplyFieldOverrideWrapsCommitFailure(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	movie, prov := overrideFixture()
	movie.Actresses = append(movie.Actresses, models.Actress{ID: 7, FirstName: "grown", LastName: "up"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID:      "res-ovr",
		Status:        models.JobStatusCompleted,
		Movie:         movie,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: movie.ID},
	})
	store.SetProvenance("/f/a.mp4", prov)
	pe := newEditorForStore(store)
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-1", newKeyedMutexRegistry())
	pe.attachEnv(&posterEditEnv{committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: movie.ID}
	_, _, err := m.ApplyFieldOverride(context.Background(), "res-ovr", "maker", "dmm")
	require.ErrorContains(t, err, "persist field override")
}

func excludedEditor(t *testing.T, env *posterEditEnv) (resultstore.Store, *PosterEditor) {
	t.Helper()
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "EXC-1", "")
	seedFamilyResult(store, "/f/b.mp4", "res-2", "EXC-1", "")
	pe := newEditorForStore(store)
	if env != nil {
		pe.attachEnv(env)
	}
	return store, pe
}

func TestExcludeFamilyLegacyWithoutLifecycle(t *testing.T) {
	store, pe := excludedEditor(t, nil)
	m := &LockedMovieOps{pe: pe, movieID: "EXC-1"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.True(t, store.IsAllExcluded(), "both family files must end up excluded")
}

func TestExcludeFamilyLegacyPersistErrorSurfaces(t *testing.T) {
	_, pe := excludedEditor(t, &posterEditEnv{persistFn: func() error { return errors.New("disk full") }})
	m := &LockedMovieOps{pe: pe, movieID: "EXC-1"}
	require.ErrorContains(t, m.ExcludeFamily(context.Background()), "post-exclusion persist")
}

func TestExcludeFamilyCommitterLifecyclePersistFailure(t *testing.T) {
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	tx := &okTransactor{}
	committer := NewEditCommitter(tx, newKeyedMutexRegistry(), "JOB-8", newKeyedMutexRegistry())
	_, pe := excludedEditor(t, &posterEditEnv{
		committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			return nil, nil // nil row: envelope upsert leg is gracefully skipped
		},
		lifecycle: lc,
		persistFn: func() error { return errors.New("disk full") },
	})
	m := &LockedMovieOps{pe: pe, movieID: "EXC-1"}
	err := m.ExcludeFamily(context.Background())
	require.ErrorContains(t, err, "post-exclusion lifecycle persist")
	assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus(), "all-excluded exclusion auto-cancels before the repersist fails")
}

// --- wrapper-level (pe.*) coverage: CAS guards, carry, casework ---

func TestUpdateMovieFamilyWrapperRejectsStaleSingleRevision(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-cas", "CAS-1", "")
	pe := newEditorForStore(store)
	stale := uint64(42)
	err := pe.UpdateMovieFamily(context.Background(), "CAS-1", "res-cas", &models.Movie{ID: "CAS-1"}, FamilySaveOptions{ExpectedResultRevision: &stale})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict)
}

func TestUpdateMovieFamilyWrapperMultipartCASGuards(t *testing.T) {
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "CAS-2", "")
	seedFamilyResult(store, "/f/b.mp4", "res-b", "CAS-2", "")
	pe := newEditorForStore(store)

	t.Run("multipart map omitting the target is refused outright (codex cloud P2)", func(t *testing.T) {
		bCur, _, ok := store.GetFileResultByResultID("res-b")
		require.True(t, ok)
		// every LISTED part validates — the target still needs its own revision.
		err := pe.UpdateMovieFamily(context.Background(), "CAS-2", "res-a", &models.Movie{ID: "CAS-2"}, FamilySaveOptions{ExpectedResultRevisions: map[string]uint64{"res-b": bCur.Revision}})
		require.ErrorContains(t, err, "omits the target result")
	})
	t.Run("vanished result", func(t *testing.T) {
		aCur, _, ok := store.GetFileResultByResultID("res-a")
		require.True(t, ok)
		err := pe.UpdateMovieFamily(context.Background(), "CAS-2", "res-a", &models.Movie{ID: "CAS-2"}, FamilySaveOptions{ExpectedResultRevisions: map[string]uint64{"res-a": aCur.Revision, "res-ghost": 3}})
		require.ErrorContains(t, err, "vanished for CAS check")
	})
	t.Run("stale part revision", func(t *testing.T) {
		aCur, _, ok := store.GetFileResultByResultID("res-a")
		require.True(t, ok)
		err := pe.UpdateMovieFamily(context.Background(), "CAS-2", "res-a", &models.Movie{ID: "CAS-2"}, FamilySaveOptions{ExpectedResultRevisions: map[string]uint64{"res-a": aCur.Revision, "res-b": 99}})
		require.ErrorContains(t, err, "revision stale")
	})
}

func TestUpdateMovieFamilyWrapperCarriesStoredGeometry(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	stored := &models.Movie{ID: "CAS-3", ContentID: "cas3"}
	stored.Poster.PosterCropBounds = &models.CropBounds{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5}
	stored.Poster.PosterCropSourceFull = true
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-c3", Status: models.JobStatusCompleted, Movie: stored,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "CAS-3"},
	})
	pe := newEditorForStore(store)
	payload := &models.Movie{ID: "CAS-3"}
	require.NoError(t, pe.UpdateMovieFamily(context.Background(), "CAS-3", "res-c3", payload, FamilySaveOptions{CarryCropGeometry: true}))
	require.NotNil(t, payload.Poster.PosterCropBounds, "omitted-bounds carry must restore the stored geometry under the key")
	assert.True(t, payload.Poster.PosterCropSourceFull)
}

// --- identity-change rejection arms ---

func TestUpdateMovieFamilyForeignFamilyRekeyRejected(t *testing.T) {
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/x.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "FA-1", "")
	seedFamilyResult(store, "/f/x.mp4", "res-2", "FA-2", "")
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "FA-1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "FA-2"})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict)
}

// --- single-file save arms ---

func TestUpdateMovieSingleRejectsNilMovieAndMissingResult(t *testing.T) {
	store := resultstore.New(1, []string{"/f/untracked.mp4"})
	pe := newEditorForStore(store)
	err := pe.UpdateMovieSingle(context.Background(), "/nowhere/none.mp4", nil)
	require.ErrorContains(t, err, "movie is required")
}

func TestUpdateMovieSingleMissingResultIsTypedEmptyError(t *testing.T) {
	store := resultstore.New(1, []string{"/f/tracked.mp4"})
	pe := newEditorForStore(store)
	err := pe.UpdateMovieSingle(context.Background(), "/f/tracked.mp4", &models.Movie{ID: "S-1"})
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

func TestUpdateMovieSingleRejectsConflictingContentID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-s1", "S-2", "111")
	pe := newEditorForStore(store)
	err := pe.UpdateMovieSingle(context.Background(), "/f/a.mp4", &models.Movie{ID: "S-2", ContentID: "222"})
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, err, &conflict)
}

// --- include-exclusion wrapper + remaining ExcludeFamily arms ---

func TestExcludeMovieFamilyWrapperEmptyFamily(t *testing.T) {
	store := resultstore.New(0, nil)
	pe := newEditorForStore(store)
	err := pe.ExcludeMovieFamily(context.Background(), "GHOST-1")
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

func TestExcludeFamilyCommitterWithoutLifecycleCancelsNothing(t *testing.T) {
	committer := NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-55", newKeyedMutexRegistry())
	store, pe := excludedEditor(t, &posterEditEnv{
		committer: committer,
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			return nil, nil
		},
	})
	m := &LockedMovieOps{pe: pe, movieID: "EXC-1"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.True(t, store.IsAllExcluded())
}

// --- committer-leg publish error (post-tx) ---

func TestCommitCandidateCommitterLegPublishErrorSurfaces(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "CP-1", "")
	committer := NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-CP", newKeyedMutexRegistry())
	pe := NewPosterEditor(&failAtomicUpdater{Store: store, err: errors.New("publish wedged")}, nil)
	pe.attachEnv(&posterEditEnv{committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return nil, nil
	}})
	err := pe.UpdatePosterCrop("CP-1", "https://img.example/crop.jpg", &models.CropBounds{X: 0, Y: 0, Width: 0.5, Height: 0.5}, false)
	require.ErrorContains(t, err, "publish wedged")
}

// EditAdmissionConflictError's zero-value message default.
func TestEditAdmissionConflictErrorDefaultMessage(t *testing.T) {
	var e EditAdmissionConflictError
	assert.Equal(t, "edit conflicts with job state", e.Error())
}

// backupCoverOriginal's nil guard.
func TestBackupCoverOriginalNilGuards(t *testing.T) {
	backupCoverOriginal(nil, &models.Movie{})
	backupCoverOriginal(&models.Movie{}, nil)
}

// ApplyFieldOverride wrapper: empty movieID falls back to the resultID as the
// initial key, then converges after one rekey-driven retry.
func TestApplyFieldOverrideWrapperKeyFallbackAndRetry(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	movie, prov := overrideFixture()
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-flip", Status: models.JobStatusCompleted, Movie: movie,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: movie.ID},
	})
	store.SetProvenance("/f/a.mp4", prov)
	pe := NewPosterEditor(store, nil)
	_, _, err := pe.ApplyFieldOverride(context.Background(), "res-flip", "", "maker", "dmm")
	require.NoError(t, err)
}

func TestFileFirstMovieResultNilWhenNoMovieRows(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	pe := newEditorForStore(store)
	m := &LockedMovieOps{pe: pe, movieID: "NOPE-1"}
	assert.Nil(t, fileFirstMovieResult(m, []string{"/f/a.mp4"}))
}

type errGetMovieLookup struct {
	resultstore.Store
	errPaths map[string]bool
}

func (l *errGetMovieLookup) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if l.errPaths[fp] {
		return nil, assert.AnError
	}
	return l.Store.GetMovieResult(fp)
}

// The identity walk cannot treat an unreadable row as foreign; it is skipped.
func TestForeignFamilyCheckToleratesUnreadableRows(t *testing.T) {
	inner := resultstore.New(2, []string{"/f/a.mp4", "/f/x.mp4"})
	seedFamilyResult(inner, "/f/a.mp4", "res-1", "FW-2", "")
	seedFamilyResult(inner, "/f/x.mp4", "res-2", "TGT-2", "")
	l := &errGetMovieLookup{Store: inner, errPaths: map[string]bool{"/f/x.mp4": true}}
	pe := NewPosterEditor(l, nil)
	m := &LockedMovieOps{pe: pe, movieID: "FW-2"}
	// Payload rekeys to an existing ID whose owning row is unreadable
	// mid-check: the walk skips it (fail-open for the self-check).
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "TGT-2"}))
}

type flipFMLookup struct {
	resultstore.Store
	calls  int
	byCall map[int]string
	vanish map[int]bool
}

func (f *flipFMLookup) GetFileResultByResultID(id string) (*resultstore.MovieResult, string, bool) {
	f.calls++
	if f.vanish[f.calls] {
		return nil, "", false
	}
	r, fp, ok := f.Store.GetFileResultByResultID(id)
	if !ok || r == nil {
		return r, fp, ok
	}
	c := r.Clone()
	if v := f.byCall[f.calls]; v != "" {
		c.FileMatchInfo.MovieID = v
	}
	return c, fp, true
}

func flipStore(t *testing.T) resultstore.Store {
	t.Helper()
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-flip", "PING-1", "")
	return store
}

// A family whose apparent identity changes between every resolution exhausts
// the 3-attempt retry budget before any write happens.
func TestApplyFieldOverrideWrapperExhaustsRetryBudget(t *testing.T) {
	fl := &flipFMLookup{Store: flipStore(t), byCall: map[int]string{2: "A", 3: "A", 5: "B", 6: "B", 8: "C"}}
	pe := NewPosterEditor(fl, nil)
	_, _, err := pe.ApplyFieldOverride(context.Background(), "res-flip", "PING-1", "maker", "dmm")
	assert.ErrorContains(t, err, "retry budget exhausted")
	assert.ErrorIs(t, err, ErrFamilyRekeyed)
}

// A rekey whose re-resolution finds the result gone converts to the typed
// empty-family error.
func TestApplyFieldOverrideWrapperReresolutionVanished(t *testing.T) {
	fl := &flipFMLookup{Store: flipStore(t), byCall: map[int]string{2: "A"}, vanish: map[int]bool{3: true}}
	pe := NewPosterEditor(fl, nil)
	_, _, err := pe.ApplyFieldOverride(context.Background(), "res-flip", "PING-1", "maker", "dmm")
	require.ErrorIs(t, err, ErrMovieFamilyEmpty)
}

// All-excluded must NOT cancel the job while unrelated files remain (final
// guard arm of cancelIfAll).
func TestExcludeFamilyDoesNotCancelWithRemainingWork(t *testing.T) {
	store := resultstore.New(2, []string{"/f/a.mp4", "/f/z.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "EXC-2", "")
	seedFamilyResult(store, "/f/z.mp4", "res-z", "EXC-OTHER", "")
	lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{lifecycle: lc})
	m := &LockedMovieOps{pe: pe, movieID: "EXC-2"}
	require.NoError(t, m.ExcludeFamily(context.Background()))
	assert.Equal(t, models.JobStatusRunning, lc.GetJobStatus(), "unrelated pending work keeps the job alive")
}

func arbJobRow(t *testing.T, id string, rev uint64) *models.Job {
	t.Helper()
	res := map[string]*resultstore.MovieResult{
		"/f/x.mp4": {
			ResultID:      "res-arb",
			Revision:      rev,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: id},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/x.mp4", MovieID: id},
		},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	return &models.Job{Results: string(payload)}
}

// Foreign token + FULL-leg canon match: tokenLegSHA's full-leg select path,
// and the whole drop.
func TestReconcileParkedForeignTokenFullLegCanonMatch(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "XL-9-full.jpg"), []byte("gen-committed"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "XL-9-full.jpg.rsbak.a3.d4"), []byte("orig"), 0o644))
	meta, err := json.Marshal(inFlightMeta{PosterID: "XL-9", PrevRevision: 4})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-XL-9.a3.d4"), meta, 0o644))
	seedCommitToken(t, fs, dir, "XL-9", "a2.c2", "gen-committed", true)
	seedStrandedSentinel(t, fs, dir, "XL-9", "a2.c2", 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "XL-9", 9), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 4, healed, "both markers swept + drop + token sweep")
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "XL-9-full.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "gen-committed", string(got))
	_, bErr := fs.Stat(filepath.Join(dir, "XL-9-full.jpg.rsbak.a3.d4"))
	assert.Error(t, bErr, "obsolete backup dropped via full-leg token leg")
}

// removeExactFailFS wedges one exact filename's removal.// codex cloud P1: own token proves only the IN-MEMORY commit — when the
// durable row never advanced (envelope write lost), the canonical bytes
// belong to nothing durable; restore the parked last-committed pair.
func TestReconcileParkedOwnTokenUnpersistedRestores(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-U", "a1.b2", "gen-unpersisted", "committed", 4)
	seedCommitToken(t, fs, dir, "AR-U", "a1.b2", "gen-unpersisted", false)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-U", 4), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 3, healed, "marker sweep + restore + settled token sweep")
	got, err := afero.ReadFile(fs, filepath.Join(dir, "AR-U.jpg"))
	require.NoError(t, err)
	assert.Equal(t, "committed", string(got), "canon rewound — envelope never persisted")
}

// Own token but the durable row is unreadable: undecidable ⇒ keep both.// Own token but the durable row is unreadable: undecidable ⇒ keep both.
// codex cloud P2: a wedged finalize rescan must skip ALL finalization —
// otherwise the sweeps delete provenance while a failed arbitration repair
// still pends in the same dir.
func TestFinalizeRescanUndecidableKeepsRecords(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/J-FIN"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "FB-1.jpg"), []byte("live"), 0o644))
	meta, err := json.Marshal(inFlightMeta{PosterID: "FB-1", PrevRevision: 2})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, ".inflight-FB-1.a1.b2"), meta, 0o644))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "FB-1.jpg.rsbak.a1.b2"), []byte("backup"), 0o644))
	// main sweep's ReadDir passes; the finalize rescan wedges.
	fs := newOpenFailAfterNFS(mem, dir, 1)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	_ = cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	_, mErr := mem.Stat(filepath.Join(dir, ".inflight-FB-1.a1.b2"))
	assert.NoError(t, mErr, "marker retained — finalization was undecidable")
	_, bErr := mem.Stat(filepath.Join(dir, "FB-1.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr, "backup retained")
}

// Trusted-lane wedges keep both copies — drop/restore faults never land bytes.
func TestReconcileParkedTrustedLaneWedgesKeepBoth(t *testing.T) {
	t.Run("canon-proven drop wedged", func(t *testing.T) {
		fs, dir := witnessFixture(t)
		seedArbitrationScene(t, fs, dir, "AR-TW1", "a3.d4", "winbytes", "orig", 4)
		seedCommitToken(t, fs, dir, "AR-TW1", "a2.c2", "winbytes", false)
		seedStrandedSentinel(t, fs, dir, "AR-TW1", "a2.c2", 4)
		repo := mocks.NewMockJobRepositoryInterface(t)
		repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-TW1", 9), nil)
		cl := &TempDirCleaner{fs: newRemoveFailSuffixFS(fs, ".rsbak.a3.d4", "remove blocked"), tempDir: "/tmp", jobRepo: repo}
		healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
		_, bErr := fs.Stat(filepath.Join(dir, "AR-TW1.jpg.rsbak.a3.d4"))
		assert.NoError(t, bErr, "backup kept — drop wedged")
		_ = healed
	})

	t.Run("backup-recovery restore wedged", func(t *testing.T) {
		base := afero.NewMemMapFs()
		dir := "/tmp/posters/J-TW2"
		require.NoError(t, base.MkdirAll(dir, 0o755))
		require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "AR-TW2.jpg"), []byte("gen-lost"), 0o644))
		require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "AR-TW2.jpg.rsbak.a1.b2"), []byte("winbytes"), 0o644))
		seedStrandedSentinel(t, base, dir, "AR-TW2", "a1.b2", 4)
		seedCommitToken(t, base, dir, "AR-TW2", "a2.c2", "winbytes", false)
		seedStrandedSentinel(t, base, dir, "AR-TW2", "a2.c2", 4)
		repo := mocks.NewMockJobRepositoryInterface(t)
		repo.EXPECT().FindByID(mock.Anything, "TW2").Return(arbJobRow(t, "AR-TW2", 9), nil)
		fs := newSeqRenameFailFS(base, map[int]bool{1: true})
		cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
		healed := cl.reconcileParkedPosterBackups(context.Background(), "TW2", dir)
		got, _ := afero.ReadFile(base, filepath.Join(dir, "AR-TW2.jpg"))
		assert.Equal(t, "gen-lost", string(got), "canon untouched when restore wedges")
		_ = healed
	})
}

// tokenLegSHA skip arm: a foreign token WITHOUT this leg's SHA is skipped as
// arbitration evidence (empty SHA ⇒ no evidence, never "match").
func TestReconcileParkedTokenMissingLegSHAIsSkippedEvidence(t *testing.T) {
	fs, dir := witnessFixture(t)
	// scene: canon carries winner bytes; backup is loser's; foreign token has
	// ONLY the full-leg SHA — crop-leg arbitration evidence lacks entirely.
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-SK.jpg"), []byte("win"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-SK.jpg.rsbak.a3.d4"), []byte("lost"), 0o644))
	meta, err := json.Marshal(inFlightMeta{PosterID: "AR-SK", PrevRevision: 4})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-AR-SK.a3.d4"), meta, 0o644))
	seedCommitToken(t, fs, dir, "AR-SK", "a2.c2", "fulllegonly", true)
	seedStrandedSentinel(t, fs, dir, "AR-SK", "a2.c2", 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-SK", 9), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 1, healed, "the token's own marker sweeps; ambiguity retains the bytes")
	_, bErr := fs.Stat(filepath.Join(dir, "AR-SK.jpg.rsbak.a3.d4"))
	assert.NoError(t, bErr, "backup kept — the token cannot prove this leg")
}

func TestReconcileParkedOwnTokenLookupUndecidableKeepsBoth(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-V", "a1.b2", "gen", "pre-op", 4)
	seedCommitToken(t, fs, dir, "AR-V", "a1.b2", "gen", false)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, assert.AnError)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "undecidable ⇒ token+backup+marker all persist")
}

// Own token + durable row unmoved (envelope never persisted): the restore is
// required — and a wedged restore keeps everything for the next startup.
func TestReconcileParkedOwnTokenUnpersistedRestoreWedgedKeeps(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-W", "a1.b2", "gen", "pre-op", 4)
	seedCommitToken(t, fs, dir, "AR-W", "a1.b2", "gen", false)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-W", 4), nil)
	cl := &TempDirCleaner{fs: newSeqRenameFailFS(fs, map[int]bool{1: true}), tempDir: "/tmp", jobRepo: repo}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed)
	_, bErr := fs.Stat(filepath.Join(dir, "AR-W.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr)
	_, mErr := fs.Stat(filepath.Join(dir, ".inflight-AR-W.a1.b2"))
	assert.NoError(t, mErr)
}

// seedStrandedSentinel writes the op's stranded in-flight marker so token
// vetting has provenance: content carries prev_revision, name carries nonce.
func seedStrandedSentinel(t *testing.T, fs afero.Fs, dir, id, nonce string, prevRev uint64) {
	t.Helper()
	meta, err := json.Marshal(inFlightMeta{PosterID: id, PrevRevision: prevRev})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-"+id+"."+nonce), meta, 0o644))
}

// seedCommitToken fabricates the op-attributed commit marker startup
// arbitration now uses to distinguish the winning rescrape (codex cloud P1).
func seedCommitToken(t *testing.T, fs afero.Fs, dir, id, nonce, content string, fullLeg bool) {
	t.Helper()
	meta := commitMeta{PosterID: id}
	sha := poster.SHA256Hex([]byte(content))
	if fullLeg {
		meta.FullSHA = sha
	} else {
		meta.CropSHA = sha
	}
	payload, err := json.Marshal(meta)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".commit-"+id+"."+nonce), payload, 0o644))
}

func seedArbitrationScene(t *testing.T, fs afero.Fs, dir, id, nonce, canonContent, backupContent string, prevRev uint64) {
	t.Helper()
	if canonContent != "" {
		require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, id+".jpg"), []byte(canonContent), 0o644))
	}
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, id+".jpg.rsbak."+nonce), []byte(backupContent), 0o644))
	meta, err := json.Marshal(inFlightMeta{PosterID: id, PrevRevision: prevRev})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-"+id+"."+nonce), meta, 0o644))
}

// Legacy .dlbak inline handling retains its arms after the rsbak arbitration
// split: remove happy path, wedged remove, indeterminate canon, wedged restore.
func TestReconcileDlbakLegacyBranches(t *testing.T) {
	// happy: canon present → dlbak is litter, removed
	fs1, dir1 := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs1, filepath.Join(dir1, "LD-1.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(fs1, filepath.Join(dir1, "LD-1.jpg.dlbak"), []byte("stale"), 0o644))
	cl1 := &TempDirCleaner{fs: fs1, tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 1, cl1.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir1))
	_, e1 := fs1.Stat(filepath.Join(dir1, "LD-1.jpg.dlbak"))
	assert.Error(t, e1, "dlbak litter removed when canon present")

	// wedged remove → kept
	fs2, dir2 := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs2, filepath.Join(dir2, "LD-2.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(fs2, filepath.Join(dir2, "LD-2.jpg.dlbak"), []byte("stale"), 0o644))
	cl2 := &TempDirCleaner{fs: newRemoveFailSuffixFS(fs2, ".dlbak", "remove blocked"), tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl2.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir2))
	_, e2 := fs2.Stat(filepath.Join(dir2, "LD-2.jpg.dlbak"))
	assert.NoError(t, e2, "wedged remove keeps the dlbak")

	// indeterminate canon (transient stat error) → kept both
	fs3, dir3 := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs3, filepath.Join(dir3, "LD-3.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(fs3, filepath.Join(dir3, "LD-3.jpg.dlbak"), []byte("stale"), 0o644))
	cl3 := &TempDirCleaner{fs: newStatFailSuffixFS(fs3, "LD-3.jpg", os.ErrPermission), tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl3.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir3))
	_, e3 := fs3.Stat(filepath.Join(dir3, "LD-3.jpg.dlbak"))
	assert.NoError(t, e3, "indeterminate canon keeps the dlbak")

	// canon missing + wedged restore rename → kept
	fs4, dir4 := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs4, filepath.Join(dir4, "LD-4-full.jpg.dlbak"), []byte("committed"), 0o644))
	cl4 := &TempDirCleaner{fs: newSeqRenameFailFS(fs4, map[int]bool{1: true}), tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl4.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir4))
	_, e4 := fs4.Stat(filepath.Join(dir4, "LD-4-full.jpg.dlbak"))
	assert.NoError(t, e4, "wedged restore keeps the dlbak")
}

// Equal-nonce-time ties break on the sequence part — newest op still first.
func TestReconcileParkedChainNonceSeqTieBreak(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "CH-2", "a1.1", "genB", "original", 3)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "CH-2.jpg.rsbak.a1.2"), []byte("genA"), 0o644))
	metaB, err := json.Marshal(inFlightMeta{PosterID: "CH-2", PrevRevision: 3})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-CH-2.a1.2"), metaB, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "CH-2", 3), nil).Times(2)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 4, healed)
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "CH-2.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "original", string(got), "seq tie-break still unwinds the stack in order")
}

// A stranded sentinel whose payload ID doesn't match the backup's owner keeps
// everything — provenance is evidence only for its own noun.
func TestReconcileParkedArbitrationProvenanceMismatchKeepsBoth(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-9.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-9.jpg.rsbak.a9.c9"), []byte("backup"), 0o644))
	meta, err := json.Marshal(inFlightMeta{PosterID: "OTHER-1", PrevRevision: 4})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-AR-9.a9.c9"), meta, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t) // zero expectations: mismatch precedes any lookup
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "mismatch settles nothing")
	_, bErr := fs.Stat(filepath.Join(dir, "AR-9.jpg.rsbak.a9.c9"))
	assert.NoError(t, bErr, "mismatched provenance never moves bytes")
	_, mErr := fs.Stat(filepath.Join(dir, ".inflight-AR-9.a9.c9"))
	assert.NoError(t, mErr, "marker retained while the leg pends")
}

// Committed arbitration also covers the -full.jpg leg's base trimming.
func TestReconcileParkedArbitrationCommittedFullLeg(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "ARF-9-full.jpg"), []byte("gen-committed"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "ARF-9-full.jpg.rsbak.aa.bb"), []byte("pre-op"), 0o644))
	meta, err := json.Marshal(inFlightMeta{PosterID: "ARF-9", PrevRevision: 4})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-ARF-9.aa.bb"), meta, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "ARF-9", 8), nil)
	seedCommitToken(t, fs, dir, "ARF-9", "aa.bb", "gen-committed", true)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 3, healed, "marker sweep + token-attributed drop + token sweep")
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "ARF-9-full.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "gen-committed", string(got))
}

// Uncommitted-restore with a wedged Rename keeps stranded gen AND the backup.
func TestReconcileParkedUncommittedRestoreFailKeepsBoth(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-6", "a1.b2", "gen-uncommitted", "committed", 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-6", 4), nil)
	cl := &TempDirCleaner{fs: newSeqRenameFailFS(fs, map[int]bool{1: true}), tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "restore wedged — marker retained with the leg")
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "AR-6.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "gen-uncommitted", string(got), "canon untouched when restore wedges")
	_, bErr := fs.Stat(filepath.Join(dir, "AR-6.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr)
}

// An undecodable job envelope is undecidable evidence → keep both.
func TestReconcileParkedArbitrationGarbageResultsKeepBoth(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-8", "a1.b2", "gen", "committed", 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: "{not-json"}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "garbage results — nothing settles, marker retained")
	_, bErr := fs.Stat(filepath.Join(dir, "AR-8.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr)
}

// codex cloud P2: a marker we could not even READ may carry the legs'
// arbitration record — legs AND marker are retained; a later startup with a
// readable marker still arbitrates to a decision.
func TestReconcileParkedMarkerReadFailRetainsProvenance(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	seedArbitrationScene(t, base, dir, "TR-1", "a1.b2", "gen-uncommitted", "committed", 4)

	// First startup: marker unreadable this run.
	wedged := &hookFS{
		Fs: base,
		open: func(b afero.Fs, name string) (afero.File, error) {
			if strings.Contains(filepath.ToSlash(name), ".inflight-") {
				return nil, errors.New("sentry read wedged")
			}
			return b.Open(name)
		},
	}
	repo0 := mocks.NewMockJobRepositoryInterface(t) // zero expectations: lookup never reached
	cl0 := &TempDirCleaner{fs: wedged, tempDir: "/tmp", jobRepo: repo0}
	healed0 := cl0.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed0, "unreadable marker: nothing settles")
	_, mErr := base.Stat(filepath.Join(dir, ".inflight-TR-1.a1.b2"))
	assert.NoError(t, mErr, "marker retained — it IS the legs' provenance record")
	_, bErr := base.Stat(filepath.Join(dir, "TR-1.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr, "backup retained")

	// Later startup: marker readable again — arbitration lands.
	repo1 := mocks.NewMockJobRepositoryInterface(t)
	repo1.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "TR-1", 4), nil)
	cl1 := &TempDirCleaner{fs: base, tempDir: "/tmp", jobRepo: repo1}
	healed1 := cl1.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 2, healed1, "marker sweep + uncommitted restore")
	got, rerr := afero.ReadFile(base, filepath.Join(dir, "TR-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "committed", string(got), "readable marker finally arbitrates the leg")
	_, mErr2 := base.Stat(filepath.Join(dir, ".inflight-TR-1.a1.b2"))
	assert.Error(t, mErr2, "settled legs release their marker")
}

// A-wins/B-crashes: the foreign commit token's SHA matches THIS backup's
// content — restoring it recovers the winner's committed bytes from under
// the loser's stranded generation (codex cloud P1 attribution).
func TestReconcileParkedForeignTokenRestoresCommittedBytes(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-C", "a1.b2", "genB", "genA", 4)
	seedCommitToken(t, fs, dir, "AR-C", "a2.c2", "genA", false) // winner A's token
	seedStrandedSentinel(t, fs, dir, "AR-C", "a2.c2", 4)        // its provenance — durable-advance check passes
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-C", 9), nil) // token decides — no lookup needed for attribution
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)

	assert.Equal(t, 4, healed, "parked marker sweep + restore + winner marker sweep + token sweep")
	got, err := afero.ReadFile(fs, filepath.Join(dir, "AR-C.jpg"))
	require.NoError(t, err)
	assert.Equal(t, "genA", string(got), "winner's committed bytes recovered")
}

// Own-token drop with a wedged Remove keeps the backup AND its marker.
func TestReconcileParkedOwnTokenRemoveWedgedKeeps(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-J", "a1.b2", "gen-committed", "pre-op", 4)
	seedCommitToken(t, fs, dir, "AR-J", "a1.b2", "gen-committed", false)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "AR-J", 9), nil)
	wedged := newRemoveFailSuffixFS(fs, ".rsbak.a1.b2", "remove blocked")
	cl := &TempDirCleaner{fs: wedged, tempDir: "/tmp", jobRepo: repo}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "drop wedged — everything persists for retry")
	_, bErr := fs.Stat(filepath.Join(dir, "AR-J.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr)
	_, mErr := fs.Stat(filepath.Join(dir, ".inflight-AR-J.a1.b2"))
	assert.NoError(t, mErr, "marker retained while the backup attests nothing settled")
}

// Canon-match drop with a wedged Remove keeps the loser's backup.
func TestReconcileParkedForeignTokenDropWedgedKeepsBackup(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-K", "a3.d4", "genB", "orig", 4)
	seedCommitToken(t, fs, dir, "AR-K", "a2.c2", "genB", false)
	repo := mocks.NewMockJobRepositoryInterface(t)
	wedged := newRemoveFailSuffixFS(fs, ".rsbak.a3.d4", "remove blocked")
	cl := &TempDirCleaner{fs: wedged, tempDir: "/tmp", jobRepo: repo}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed)
	_, bErr := fs.Stat(filepath.Join(dir, "AR-K.jpg.rsbak.a3.d4"))
	assert.NoError(t, bErr)
}

// A commit token whose SAME-base parked legs still pend must NOT be swept —
// it is their attribution record.
func TestCommitTokenKeptWhileFullLegPends(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-M.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-M-full.jpg"), []byte("live-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-M-full.jpg.rsbak.a9.d9"), []byte("pending-full"), 0o644))
	seedCommitToken(t, fs, dir, "AR-M", "a1.b2", "live", false)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "unprovenanced pending leg halts everything including the token sweep")
	_, tErr := fs.Stat(filepath.Join(dir, ".commit-AR-M.a1.b2"))
	assert.NoError(t, tErr, "token retained while the base's legs pend")
}

// Token sweep with a wedged Remove keeps the token for the next startup.
func TestCommitTokenSweepWedgedKeepsToken(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "AR-N.jpg"), []byte("live"), 0o644))
	seedCommitToken(t, fs, dir, "AR-N", "a1.b2", "live", false)
	cl := &TempDirCleaner{fs: newRemoveFailExactOrSuffixFS(fs, ".commit-AR-N.a1.b2", "remove wedged"), tempDir: "/tmp", jobRepo: nil}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed)
	_, tErr := fs.Stat(filepath.Join(dir, ".commit-AR-N.a1.b2"))
	assert.NoError(t, tErr, "wedged sweep keeps the token")
}

// Row scanning skips nil rows and non-matching IDs// Row scanning skips nil rows and non-matching IDs and takes the match-info
// fallback when Movie is absent — the committed decision still stands.
// The periodic stale sweep's ticker arm: sweep errors surface as warnings.
func TestStaleCleanupTickerErrorWarn(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/stallroot/posters", 0o755))
	fs := newOpenFailExactFS(base, "/stallroot/posters", errors.New("dir read wedged"))
	cl := &TempDirCleaner{fs: fs, tempDir: "/stallroot", jobRepo: nil}
	old := staleCleanupInterval
	staleCleanupInterval = 10 * time.Millisecond
	t.Cleanup(func() { staleCleanupInterval = old })
	stop := cl.StartStaleTempCleanup()
	time.Sleep(60 * time.Millisecond)
	close(stop)
}

// ...and a tick that actually removes a stale dir logs the count.
func TestStaleCleanupTickerRemovesStale(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll("/tickroot/posters", 0o755))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "STALE-9").Return(nil, database.ErrNotFound)
	cl := &TempDirCleaner{fs: base, tempDir: "/tickroot", jobRepo: repo}
	old := staleCleanupInterval
	staleCleanupInterval = 10 * time.Millisecond
	t.Cleanup(func() { staleCleanupInterval = old })
	stop := cl.StartStaleTempCleanup()
	// The stale dir appears only AFTER the startup sweep — the removal must
	// land on a periodic TICK (exercising that arm), not at startup.
	time.Sleep(40 * time.Millisecond)
	require.NoError(t, base.MkdirAll("/tickroot/posters/STALE-9", 0o755))
	time.Sleep(150 * time.Millisecond)
	close(stop)
	_, err := base.Stat("/tickroot/posters/STALE-9")
	assert.Error(t, err, "stale dir removed across ticks")
}

func TestReconcileParkedArbitrationRowScanArms(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedArbitrationScene(t, fs, dir, "AR-9", "a1.b2", "gen-committed", "pre-op", 4)
	res := map[string]*resultstore.MovieResult{
		"/f/nilrow.mp4": nil,
		"/f/other.mp4":  {ResultID: "res-o", Revision: 7, Movie: &models.Movie{ID: "OTH-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/other.mp4", MovieID: "OTH-9"}},
		"/f/tgt.mp4":    {ResultID: "res-t", Revision: 6, Status: models.JobStatusCompleted, Movie: nil, FileMatchInfo: models.FileMatchInfo{Path: "/f/tgt.mp4", MovieID: "AR-9"}},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: string(payload)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "unattributed advance ⇒ kept both (and the marker)")
	_, bErr := fs.Stat(filepath.Join(dir, "AR-9.jpg.rsbak.a1.b2"))
	assert.NoError(t, bErr, "backup kept — revision advance without a token is not attribution")
	_, mErr := fs.Stat(filepath.Join(dir, ".inflight-AR-9.a1.b2"))
	assert.NoError(t, mErr, "marker retained while the leg pends")
} // codex cloud P1: unprovenanced legacy backups are never deleted under a live

func TestCleanupPosterPaths_NilFsUsesOS(t *testing.T) {
	tmpDir := t.TempDir()
	file1 := filepath.Join(tmpDir, "poster1.jpg")
	require.NoError(t, os.WriteFile(file1, []byte("img1"), 0644))

	CleanupPosterPaths(nil, []string{file1})

	_, err1 := os.Stat(file1)
	assert.True(t, os.IsNotExist(err1), "file should be removed even with nil fs")
}

func TestOrphanedPosterPaths_CaseOnlyChangeSkipsOnCaseInsensitiveFS(t *testing.T) {
	cache := fscase.NewFSCaseCache(afero.NewMemMapFs())
	tmpDir := t.TempDir()
	jobID := "test-job-case"

	posterDir := filepath.Join(tmpDir, "posters", jobID)
	require.NoError(t, os.MkdirAll(posterDir, 0755))

	paths := OrphanedPosterPaths([]string{"abc-123"}, "ABC-123", tmpDir, models.JobID(jobID), cache)

	isCaseInsensitive := cache.IsCaseInsensitive(posterDir)
	if isCaseInsensitive {
		assert.Empty(t, paths, "case-only change on case-insensitive FS should skip paths")
	} else {
		assert.Len(t, paths, 2, "case-only change on case-sensitive FS should produce paths")
	}
}

func cropGeometryFixture() *models.CropBounds {
	return &models.CropBounds{X: 0.1, Y: 0.05, Width: 0.4, Height: 0.9, SourceAspect: 1.667}
}

// The crop endpoint's editor call stores normalized geometry next to the
// cropped preview URL for every file of the movie.
// Nil-receiver guards on the geometry helpers: defensive branches must hold
// without touching state.
func TestCropGeometryHelpers_NilGuards(t *testing.T) {
	t.Parallel()
	clearPosterCropGeometry(nil)                           // no panic
	sanitizePosterCropGeometry(nil, true, "a", "b", false) // no panic
}

// sanitizePosterCropGeometry: stored-geometry contract on whole-movie saves.
func TestSanitizePosterCropGeometry(t *testing.T) {
	const (
		curPoster = "https://cdn.example/poster.jpg"
		curCover  = "https://cdn.example/cover.jpg"
	)
	mk := func() *models.Movie {
		m := &models.Movie{ID: "CROPGEO-001"}
		m.Poster.PosterURL = curPoster
		m.Poster.CoverURL = curCover
		m.Poster.PosterCropBounds = cropGeometryFixture()
		m.Poster.PosterCropSourceFull = true
		return m
	}

	t.Run("unchanged source and intent keeps geometry", func(t *testing.T) {
		next := mk()
		sanitizePosterCropGeometry(next, true, curPoster, curCover, false)
		require.NotNil(t, next.Poster.PosterCropBounds)
	})
	t.Run("poster_url change clears", func(t *testing.T) {
		next := mk()
		next.Poster.PosterURL = "https://cdn.example/other.jpg"
		sanitizePosterCropGeometry(next, true, curPoster, curCover, false)
		assert.Nil(t, next.Poster.PosterCropBounds)
	})
	t.Run("cover_url change alone preserves (poster is the effective source)", func(t *testing.T) {
		next := mk()
		next.Poster.CoverURL = "https://cdn.example/other-cover.jpg"
		sanitizePosterCropGeometry(next, true, curPoster, curCover, false)
		require.NotNil(t, next.Poster.PosterCropBounds, "fanart churn must not discard a still-valid crop")
	})
	t.Run("cover change clears when cover is the effective source", func(t *testing.T) {
		next := mk()
		next.Poster.PosterURL = ""
		next.Poster.CoverURL = "https://cdn.example/other-cover.jpg"
		sanitizePosterCropGeometry(next, true, "", curCover, false)
		assert.Nil(t, next.Poster.PosterCropBounds)
	})
	t.Run("intent change clears", func(t *testing.T) {
		next := mk()
		next.Poster.ShouldCropPoster = true
		sanitizePosterCropGeometry(next, true, curPoster, curCover, false)
		assert.Nil(t, next.Poster.PosterCropBounds)
	})
	t.Run("invalid geometry dropped", func(t *testing.T) {
		next := mk()
		next.Poster.PosterCropBounds = &models.CropBounds{X: 0.9, Y: 0, Width: 0.5, Height: 1}
		sanitizePosterCropGeometry(next, true, curPoster, curCover, false)
		assert.Nil(t, next.Poster.PosterCropBounds)
		assert.False(t, next.Poster.PosterCropSourceFull)
	})
	t.Run("no stored current keeps geometry", func(t *testing.T) {
		next := mk()
		sanitizePosterCropGeometry(next, false, "", "", false)
		require.NotNil(t, next.Poster.PosterCropBounds)
	})
	t.Run("absent geometry normalizes flag", func(t *testing.T) {
		next := mk()
		next.Poster.PosterCropBounds = nil
		next.Poster.PosterCropSourceFull = true
		sanitizePosterCropGeometry(next, true, curPoster, curCover, false)
		assert.False(t, next.Poster.PosterCropSourceFull)
	})
}

func TestPosterRecropRetryAndResolution(t *testing.T) {
	for _, action := range []string{"unchanged", "omitted", "omitted source change", "fresh", "fresh source change", "remove", "reset baseline url", "crop endpoint", "remove endpoint", "unmeasured"} {
		t.Run(action, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.mp4")
			job := newBatchJob([]string{path})
			movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterURL: "https://example.test/a.jpg", PosterCropSourceFull: true, PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}
			job.results.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie, ErrorCode: downloader.PosterRecropRequiredCode, Error: "poster requires a fresh crop: source identity unavailable", Status: models.JobStatusFailed, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}})
			pe := NewPosterEditor(job.results, nil)
			fresh := &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("fresh source")).Fingerprint}
			edit := movie.Clone()
			edit.Title = "edited"
			opts := FamilySaveOptions{}
			resolved := false
			switch action {
			case "omitted", "omitted source change":
				opts.CarryCropGeometry = true
				edit.Poster.PosterCropBounds = nil
				if action == "omitted source change" {
					edit.Poster.PosterURL = "https://example.test/b.jpg"
				}
			case "fresh", "fresh source change":
				edit.Poster.PosterCropBounds = fresh
				resolved = true
				if action == "fresh source change" {
					edit.Poster.PosterURL = "https://example.test/b.jpg"
				}
			case "remove":
				edit.Poster.PosterCropBounds = nil
				resolved = true
			case "reset baseline url":
				edit.Poster.PosterCropBounds = nil
				edit.Poster.CroppedPosterURL = "baseline-crop.jpg"
				resolved = true
			case "crop endpoint":
				require.NoError(t, pe.UpdatePosterCrop(movie.ID, "preview.jpg", fresh, true))
				resolved = true
			case "remove endpoint":
				require.NoError(t, pe.UpdatePosterCrop(movie.ID, "", nil, false))
				resolved = true
			case "unmeasured":
				require.NoError(t, pe.UpdatePosterCrop(movie.ID, "preview.jpg", fresh, false))
			}
			if action != "unchanged" && action != "crop endpoint" && action != "remove endpoint" && action != "unmeasured" {
				require.NoError(t, pe.UpdateMovieFamily(context.Background(), movie.ID, "", edit, opts))
			}
			current, err := job.results.GetMovieResult(path)
			require.NoError(t, err)
			if resolved {
				require.Empty(t, current.ErrorCode)
				require.Empty(t, current.Error)
				if action == "remove" || action == "reset baseline url" || action == "remove endpoint" {
					require.Nil(t, current.Movie.Poster.PosterCropBounds)
				} else {
					require.Equal(t, fresh, current.Movie.Poster.PosterCropBounds)
				}
			} else {
				require.Equal(t, downloader.PosterRecropRequiredCode, current.ErrorCode)
				require.NotNil(t, current.Movie.Poster.PosterCropBounds)
			}
			dbJob, err := jobpersist.Encode(jobpersist.Snapshot{Results: map[string]*resultstore.MovieResult{path: current}})
			require.NoError(t, err)
			snapshot, errs := jobpersist.Decode(dbJob)
			require.Empty(t, errs)
			restored := snapshot.Results[path]
			wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: restored.Movie}}
			inputs := minimalApplyInputs(t, job.results, true)
			inputs.WF = wf
			cfg := ApplyPhaseConfig{Download: true, OverwriteExistingMedia: true}
			cmd, afc, execute := buildApplyCmd(path, restored.Movie, restored, inputs, cfg, context.Background())
			require.True(t, execute)
			result := applyFile(context.Background(), wf, path, restored, restored.Movie, &preparedApplyFile{cmd: cmd, afc: afc, baseline: restored.Movie.Clone(), execute: execute}, inputs, cfg)
			require.Equal(t, !resolved, result.Failed)
			if resolved {
				require.Equal(t, 1, wf.getApplyCalled())
			} else {
				require.Zero(t, wf.getApplyCalled())
			}
		})
	}
}

type blockedRecropWorkflow struct {
	stubApplyWorkflow
	started chan struct{}
	release chan struct{}
}

func (w *blockedRecropWorkflow) Apply(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	close(w.started)
	<-w.release
	return nil, &downloader.PosterRecropRequiredError{Reason: downloader.SourceFingerprintMissing, Bounds: *cmd.Movie.Poster.PosterCropBounds}
}

func TestPosterRecropConcurrentNewCrop(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	store := resultstore.New(1, []string{path})
	movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterCropSourceFull: true, PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}
	store.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}})
	before, err := store.GetMovieResult(path)
	require.NoError(t, err)
	pe := NewPosterEditor(store, nil)
	wf := &blockedRecropWorkflow{started: make(chan struct{}), release: make(chan struct{})}
	inputs := minimalApplyInputs(t, store, true)
	inputs.Family = pe.family()
	cfg := ApplyPhaseConfig{}
	cmd, afc, execute := buildApplyCmd(path, movie, before, inputs, cfg, context.Background())
	require.True(t, execute)
	done := make(chan applyFileOutcome, 1)
	go func() {
		done <- applyFile(context.Background(), wf, path, before, movie, &preparedApplyFile{cmd: cmd, afc: afc, baseline: movie.Clone(), execute: execute}, inputs, cfg)
	}()
	<-wf.started
	fresh := &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("new source")).Fingerprint}
	editErr := pe.UpdatePosterCrop(movie.ID, "new-preview.jpg", fresh, true)
	close(wf.release)
	outcome := <-done
	require.NoError(t, editErr)
	require.True(t, outcome.Failed)
	after, err := store.GetMovieResult(path)
	require.NoError(t, err)
	require.Equal(t, fresh, after.Movie.Poster.PosterCropBounds)
	require.Empty(t, after.ErrorCode)
}

func TestPosterRecropIntentComparison(t *testing.T) {
	empty := &models.Movie{}
	crop := &models.Movie{Poster: models.PosterState{PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}
	require.False(t, samePosterCropIntent(nil, empty))
	require.False(t, samePosterCropIntent(empty, nil))
	require.False(t, samePosterCropIntent(empty, crop))
	require.True(t, samePosterCropIntent(empty, empty))
	require.True(t, samePosterCropIntent(crop, crop.Clone()))
}

func TestPosterRecropLateWriteback(t *testing.T) {
	for _, newerCrop := range []bool{false, true} {
		t.Run(fmt.Sprint(newerCrop), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.mp4")
			store := resultstore.New(1, []string{path})
			movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterCropSourceFull: true, PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}
			store.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}})
			before, err := store.GetMovieResult(path)
			require.NoError(t, err)
			pe := NewPosterEditor(store, nil)
			edited := movie.Clone()
			edited.Title = "concurrent edit"
			if newerCrop {
				edited.Poster.PosterCropBounds = &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("new source")).Fingerprint}
			}
			editedDone := make(chan error, 1)
			go func() {
				editedDone <- pe.UpdateMovieFamily(context.Background(), movie.ID, "", edited, FamilySaveOptions{CarryCropGeometry: !newerCrop})
			}()
			require.NoError(t, <-editedDone)
			inputs := minimalApplyInputs(t, store, true)
			refusal := &downloader.PosterRecropRequiredError{Reason: downloader.SourceFingerprintMissing, Bounds: *movie.Poster.PosterCropBounds}
			outcome := interpretApplyResult(path, movie, time.Now(), time.Minute, inputs, ApplyPhaseConfig{}, context.Background(), &ApplyFileContext{FilePath: path, Match: before.FileMatchInfo, MovieResult: before}, nil, refusal)
			require.True(t, outcome.Failed)
			after, err := store.GetMovieResult(path)
			require.NoError(t, err)
			require.Equal(t, "concurrent edit", after.Movie.Title)
			require.Equal(t, edited.Poster.PosterCropBounds, after.Movie.Poster.PosterCropBounds)
			if newerCrop {
				require.Empty(t, after.ErrorCode)
			} else {
				require.Equal(t, downloader.PosterRecropRequiredCode, after.ErrorCode)
			}
		})
	}
}

func TestPosterRecropVerifySuccessClearsMarkerAtFileResult(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{
		PosterURL: "https://example.test/poster.jpg",
		CoverURL:  "https://example.test/cover.jpg",
		// codex r10 P1: a recrop marker is only dischargeable when stored bounds
		// exist — the nil-bounds legacy-preview state must NOT be cleared by a
		// bare fresh install. Seed bounds to represent the verified-geometry case.
		PosterCropBounds:     &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("verified source")).Fingerprint},
		PosterCropSourceFull: true,
	}}
	store := resultstore.New(1, []string{path})
	store.UpdateFileResult(path, &resultstore.MovieResult{
		Movie: movie, ErrorCode: downloader.PosterRecropRequiredCode,
		Status:        models.JobStatusCompleted,
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID},
	})
	stored, err := store.GetMovieResult(path)
	require.NoError(t, err)
	inputs := minimalApplyInputs(t, store, true)
	inputs.PosterDisabled = false
	applyResult := &workflow.ApplyResult{Movie: stored.Movie}
	applyResult.Steps.Downloaded = true
	applyResult.Steps.PosterVerified = true
	wf := &stubApplyWorkflow{applyResult: applyResult}
	cfg := ApplyPhaseConfig{Download: true, OverwriteExistingMedia: false, DryRun: false}
	cmd, afc, execute := buildApplyCmd(path, stored.Movie, stored, inputs, cfg, context.Background())
	require.True(t, execute)
	outcome := applyFile(context.Background(), wf, path, stored, stored.Movie,
		&preparedApplyFile{cmd: cmd, afc: afc, baseline: stored.Movie.Clone(), execute: execute}, inputs, cfg)
	require.False(t, outcome.Failed)
	require.Equal(t, 1, wf.getApplyCalled())
	after, err := store.GetMovieResult(path)
	require.NoError(t, err)
	require.Empty(t, after.ErrorCode)
}

func TestPosterRecropVerifyPartialFailureClearsMarker(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{
		PosterURL: "https://example.test/poster.jpg",
		CoverURL:  "https://example.test/cover.jpg",
		// codex r10 P1: same F1 invariant as the success leg — without stored
		// bounds, a non-overwrite retry's install ran no fingerprint verification,
		// so the marker must survive regardless of the apply result's partial state.
		PosterCropBounds:     &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("verified source")).Fingerprint},
		PosterCropSourceFull: true,
	}}
	store := resultstore.New(1, []string{path})
	store.UpdateFileResult(path, &resultstore.MovieResult{
		Movie: movie, ErrorCode: downloader.PosterRecropRequiredCode,
		Status:        models.JobStatusFailed,
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID},
	})
	stored, err := store.GetMovieResult(path)
	require.NoError(t, err)
	inputs := minimalApplyInputs(t, store, true)
	result := &workflow.ApplyResult{Movie: stored.Movie}
	result.Steps.Downloaded = true
	result.Steps.PosterVerified = true
	afc := &ApplyFileContext{FilePath: path, Match: stored.FileMatchInfo, MovieResult: stored}
	outcome := interpretApplyResult(path, stored.Movie, time.Now(), time.Minute, inputs, ApplyPhaseConfig{},
		context.Background(), afc, result, fmt.Errorf("nfo gen failed"))
	require.True(t, outcome.Failed)
	after, err := store.GetMovieResult(path)
	require.NoError(t, err)
	require.Empty(t, after.ErrorCode)
}

type stubPosterTeardownRescrapePhase struct {
	outcome  *RescrapeResult
	err      error
	teardown func()
}

func (s *stubPosterTeardownRescrapePhase) CompleteRescrape(rescrapePhaseInputs, string, *resultstore.MovieResult, uint64, string, string, *resultstore.ProvenanceData) (*RescrapeResult, error) {
	return nil, nil
}

func (s *stubPosterTeardownRescrapePhase) Rescrape(_ context.Context, inputs rescrapePhaseInputs, _ RescrapeCmd) (*RescrapeResult, error) {
	if inputs.onPosterTeardown != nil {
		inputs.onPosterTeardown(s.teardown)
	}
	return s.outcome, s.err
}

func TestJobControllerRescrapePersistFailureRetainsTeardown(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(&stubWorkflow{})
	boom := errors.New("disk full")
	finalized := false
	job.deps.PersistFn = func() error { return boom }
	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = true },
	}
	out, err := job.Rescrape(context.Background(), RescrapeCmd{MovieID: "MV-1"})
	require.ErrorIs(t, err, boom)
	assert.ErrorContains(t, err, "rescrape envelope persist failed")
	assert.Nil(t, out)
	assert.False(t, finalized)
}

func TestJobControllerRescrapeDeferredAndFinalize(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(&stubWorkflow{})
	persists := 0
	var finalized []string
	job.deps.PersistFn = func() error { persists++; return nil }

	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = append(finalized, "first") },
	}
	_, err := job.RescrapeDeferred(context.Background(), "batch-a", RescrapeCmd{MovieID: "MV-1"})
	require.NoError(t, err)

	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = append(finalized, "second") },
	}
	_, err = job.RescrapeDeferred(context.Background(), "batch-a", RescrapeCmd{MovieID: "MV-2"})
	require.NoError(t, err)

	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: func() { finalized = append(finalized, "batch-b") },
	}
	_, err = job.RescrapeDeferred(context.Background(), "batch-b", RescrapeCmd{MovieID: "MV-3"})
	require.NoError(t, err)

	assert.Zero(t, persists)
	assert.Empty(t, finalized)

	job.FinalizeRescrapes("batch-a")
	assert.Equal(t, []string{"first", "second"}, finalized)
	job.FinalizeRescrapes("batch-a")
	assert.Equal(t, []string{"first", "second"}, finalized)
	job.FinalizeRescrapes("batch-b")
	assert.Equal(t, []string{"first", "second", "batch-b"}, finalized)
}

func TestPosterTxNilReceiverNoops(t *testing.T) {
	var tx *posterTx
	tx.Discard()
	tx.RestoreBlind()
	assert.Nil(t, tx.FinalizeSuccess(nil, nil))
}

func TestJobControllerRescrapeDeferredEdgeCases(t *testing.T) {
	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(nil)
	res, err := job.RescrapeDeferred(context.Background(), "batch-nil", RescrapeCmd{MovieID: "MV-NIL"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.Equal(t, models.RescrapeStatusFailed, res.Status)

	job.SetWorkflow(&stubWorkflow{})
	job.rescrapePhase = &stubPosterTeardownRescrapePhase{
		outcome:  &RescrapeResult{Status: models.RescrapeStatusSuccess},
		teardown: nil,
	}
	res, err = job.RescrapeDeferred(context.Background(), "batch-notd", RescrapeCmd{MovieID: "MV-NO-TD"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
	job.FinalizeRescrapes("batch-notd")
	assert.Empty(t, job.pendingPosterTeardowns)
}

func TestJobProgressCounts(t *testing.T) {
	fs := afero.NewMemMapFs()
	store := NewJobStore(nil, nil, nil, "", nil, fs)
	iface := store.CreateJob([]string{"/a.mp4", "/b.mp4"})

	rawJob := store.jobs[models.JobID(iface.GetID())]
	require.NotNil(t, rawJob)
	rawJob.results.UpdateFileResult("/a.mp4", &resultstore.MovieResult{
		ResultID: "res-a",
		Status:   models.JobStatusCompleted,
		Movie:    &models.Movie{ID: "IPX-100"},
	})
	rawJob.lifecycle.mu.Lock()
	rawJob.lifecycle.applyGeneration = 4
	rawJob.lifecycle.mu.Unlock()

	counts := iface.GetProgressCounts()
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 1, Failed: 0, ApplyGeneration: 4}, counts)

	admitted, err := rawJob.results.GetMovieResult("/a.mp4")
	require.NoError(t, err)
	rawJob.recordApplyRetryFailure("/a.mp4", admitted, "retry failed")

	countsWithRetry := iface.GetProgressCounts()
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 0, Failed: 1, ApplyGeneration: 4}, countsWithRetry)
}

func TestClassifyWitnessFile(t *testing.T) {
	assert.Equal(t, witnessKindNone, classifyWitnessFile("poster.jpg"))
	assert.Equal(t, witnessKindNone, classifyWitnessFile("other.json"))
	assert.Equal(t, witnessKindRekey, classifyWitnessFile(poster.RekeyWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindPromote, classifyWitnessFile(poster.PromoteWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindCrop, classifyWitnessFile(poster.CropWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindEvict, classifyWitnessFile(poster.EvictWitnessPrefix+"a.json"))
}

func cropWitnessJobRow(t *testing.T, posterURL string, rev uint64) *models.Job {
	t.Helper()
	res := map[string]*resultstore.MovieResult{
		"/f/a.mp4": {
			ResultID:      "res-c1",
			Revision:      rev,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "CP-1", Poster: models.PosterState{CroppedPosterURL: posterURL}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "CP-1"},
		},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	return &models.Job{Results: string(payload)}
}

const cropWitnessFixtureURL = "/api/v1/temp/posters/JOB-W1/CP-1.jpg?v=777"

func seedCropWitness(t *testing.T, fs afero.Fs, dir string, rev uint64) {
	t.Helper()
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "stage-c1.jpg"), []byte("staged-crop"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "stage-c1-full.jpg"), []byte("staged-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "CP-1.jpg"), []byte("old-crop"), 0o644))
	w, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "stage-c1", CroppedURL: cropWitnessFixtureURL, PrevRevision: rev})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-stage-c1.json"), w, 0o644))
}

// Commit landed but the process died before the promote — startup finishes
// the rename.
func TestReconcileCropWitnessCommittedPromotesStaged(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedCropWitness(t, fs, dir, 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(cropWitnessJobRow(t, cropWitnessFixtureURL, 5), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "staged crop promoted over canonical")
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "CP-1.jpg"))
	assert.Equal(t, "staged-crop", string(content))
	_, stErr := fs.Stat(filepath.Join(dir, "stage-c1.jpg"))
	assert.Error(t, stErr, "staged file consumed")
	_, stFullErr := fs.Stat(filepath.Join(dir, "stage-c1-full.jpg"))
	assert.Error(t, stFullErr, "staged full-size copy is swept too (r52 P2b)")
	_, wErr := fs.Stat(filepath.Join(dir, ".crop-stage-c1.json"))
	assert.Error(t, wErr, "witness swept")
}

// Commit never landed: canonical untouched, staged bytes + witness dropped.
func TestReconcileCropWitnessUncommittedDropsStaged(t *testing.T) {
	fs, dir := witnessFixture(t)
	seedCropWitness(t, fs, dir, 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(cropWitnessJobRow(t, "/api/v1/temp/posters/JOB-W1/CP-1.jpg?v=111", 4), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "CP-1.jpg"))
	assert.Equal(t, "old-crop", string(content), "canonical NEVER touched pre-commit")
	_, stErr := fs.Stat(filepath.Join(dir, "stage-c1.jpg"))
	assert.Error(t, stErr, "staged fleet dropped")
}

// r52 P2a: a transient Stat error on the staged crop leg must KEEP the
// witness — bytes may still be there; IsNotExist is the only sweep-able one.
func TestReconcileCropWitnessStatErrorRetains(t *testing.T) {
	base, dir := witnessFixture(t)
	seedCropWitness(t, base, dir, 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(cropWitnessJobRow(t, cropWitnessFixtureURL, 5), nil)
	fs := newStatFailSuffixFS(base, "stage-c1.jpg", os.ErrPermission)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	_, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	_, wErr := base.Stat(filepath.Join(dir, ".crop-stage-c1.json"))
	assert.NoError(t, wErr, "witness retained on transient stat error")
}

// A transient rename failure during reconcile keeps the witness (and the
// staged bytes) for the next startup retry.
func TestReconcileCropWitnessRenameFailureRetains(t *testing.T) {
	base, dir := witnessFixture(t)
	seedCropWitness(t, base, dir, 4)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(cropWitnessJobRow(t, cropWitnessFixtureURL, 5), nil)
	fs := newRenameFailAllFS(base, "simulated rename failure")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := base.Stat(filepath.Join(dir, ".crop-stage-c1.json"))
	assert.NoError(t, wErr, "witness retained for retry")
	_, stErr := base.Stat(filepath.Join(dir, "stage-c1.jpg"))
	assert.NoError(t, stErr, "staged bytes retained too")
}
