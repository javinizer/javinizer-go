package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/fscase"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type failTransactor struct{ err error }

func (t failTransactor) WithEditTx(context.Context, func(database.EditUnit) error) error {
	return t.err
}

type okTransactor struct{ calls int }

func (t *okTransactor) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	t.calls++
	return fn(database.EditUnit{})
}

func seedFamilyResult(store resultstore.Store, path, resultID, movieID, contentID string) {
	store.UpdateFileResult(path, &resultstore.MovieResult{
		ResultID: resultID, Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: movieID, ContentID: contentID},
		FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movieID},
	})
}

func newEditorForStore(store resultstore.Store) *PosterEditor { return NewPosterEditor(store, nil) }

func familyRelocationSetup(t *testing.T) (resultstore.Store, afero.Fs, string) {
	t.Helper()
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := mkPosterDir(t, fs, "/tmp", "JOB-9", map[string]string{"SSNI-R1-full.jpg": "full", "SSNI-R1.jpg": "crop"})
	return store, fs, dir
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

func arbJobRow(t *testing.T, id string, rev uint64) *models.Job {
	return jobRowWithResult(t, "/f/x.mp4", "res-arb", id, rev, models.PosterState{})
}

func cropWitnessJobRow(t *testing.T, posterURL string, rev uint64) *models.Job {
	return jobRowWithResult(t, "/f/a.mp4", "res-c1", "CP-1", rev, models.PosterState{CroppedPosterURL: posterURL})
}

type g2FailAtomicUpdater struct {
	resultstore.Store
	err error
}

func (f *g2FailAtomicUpdater) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if f.Store == nil {
		return nil, errors.New("not found")
	}
	return f.Store.GetMovieResult(fp)
}
func (f *g2FailAtomicUpdater) AtomicUpdateFileResult(string, func(*resultstore.MovieResult) (*resultstore.MovieResult, error)) error {
	return f.err
}
func (f *g2FailAtomicUpdater) AtomicUpdateFileResultWithProvenance(string, func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return f.err
}
func (f *g2FailAtomicUpdater) AtomicUpdateFileResultWithProvenanceAfter(string, func(func() error) error, func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	return f.err
}

type g2NoFamilyLookup struct{ resultstore.Store }

func (g2NoFamilyLookup) FindMovieResultForMovieID(string) (*resultstore.MovieResult, error) {
	return nil, nil
}

type g2ErrGetMovieLookup struct {
	resultstore.Store
	errPaths map[string]bool
}

func (l *g2ErrGetMovieLookup) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if l.errPaths[fp] {
		return nil, assert.AnError
	}
	return l.Store.GetMovieResult(fp)
}

func g2SeedSentinel(t *testing.T, fs afero.Fs, dir, id, nonce string, prevRev uint64) {
	t.Helper()
	b, _ := json.Marshal(inFlightMeta{PosterID: id, PrevRevision: prevRev})
	mustWriteFile(t, fs, filepath.Join(dir, ".inflight-"+id+"."+nonce), string(b))
}

func g2SeedCommitToken(t *testing.T, fs afero.Fs, dir, id, nonce, content string, fullLeg bool) {
	t.Helper()
	m := commitMeta{PosterID: id}
	if fullLeg {
		m.FullSHA = poster.SHA256Hex([]byte(content))
	} else {
		m.CropSHA = poster.SHA256Hex([]byte(content))
	}
	b, _ := json.Marshal(m)
	mustWriteFile(t, fs, filepath.Join(dir, ".commit-"+id+"."+nonce), string(b))
}

func g2SeedArbScene(t *testing.T, fs afero.Fs, dir, id, nonce, canon, backup string, prevRev uint64) {
	t.Helper()
	if canon != "" {
		mustWriteFile(t, fs, filepath.Join(dir, id+".jpg"), canon)
	}
	mustWriteFile(t, fs, filepath.Join(dir, id+".jpg.rsbak."+nonce), backup)
	g2SeedSentinel(t, fs, dir, id, nonce, prevRev)
}

func g2RepoRow(row *models.Job, err error) *hookJobRepo {
	return &hookJobRepo{findByIDFn: func(context.Context, string) (*models.Job, error) { return row, err }}
}

func g2NilEnvelope(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
	return nil, nil
}

func g2EmptyEnvelope(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
	return &models.Job{}, nil
}

func TestUpdatePosterFromURL_DBBestEffort(t *testing.T) {
	for _, tc := range []struct {
		name      string
		id        string
		found     bool
		findErr   error
		upsertErr error
	}{
		{"upsert error", "ABC-002", true, nil, errors.New("db lost")},
		{"find error", "ABC-003", false, errors.New("not found"), nil},
		{"find nil", "ABC-004", false, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := newBatchJob([]string{"/test/file.mp4"})
			job.results.UpdateFileResult("/test/file.mp4", &resultstore.MovieResult{
				Status: models.JobStatusCompleted, Movie: &models.Movie{ID: tc.id, Poster: models.PosterState{PosterURL: "https://example.com/old.jpg"}},
				FileMatchInfo: models.FileMatchInfo{Path: "/test/file.mp4", MovieID: tc.id},
			})
			var repo *stubMovieRepo
			if tc.found {
				ex := &models.Movie{ID: tc.id, Poster: models.PosterState{PosterURL: "https://example.com/old.jpg"}}
				repo = &stubMovieRepo{
					findByIDFn: func(_ context.Context, id string) (*models.Movie, error) {
						assert.Equal(t, tc.id, id)
						return ex, nil
					},
					upsertFn: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
						assert.Same(t, ex, m)
						return nil, tc.upsertErr
					},
				}
			} else {
				repo = &stubMovieRepo{
					findByIDFn: func(_ context.Context, id string) (*models.Movie, error) {
						assert.Equal(t, tc.id, id)
						return nil, tc.findErr
					},
				}
			}
			job.posterEditor = NewPosterEditor(job.results, repo)
			require.NoError(t, job.posterEditor.UpdatePosterFromURL(context.TODO(), tc.id, "https://example.com/new.jpg", "https://example.com/new-crop.jpg"))
			r, err := job.results.GetMovieResult("/test/file.mp4")
			require.NoError(t, err)
			assert.Equal(t, "https://example.com/new.jpg", r.Movie.Poster.PosterURL)
		})
	}
}

func TestPosterEditor_UpdateFamilySingleAndValidation(t *testing.T) {
	ctx := context.Background()
	var conflict *EditAdmissionConflictError

	pe0 := &PosterEditor{}
	assert.Same(t, pe0.lockRegistry(), pe0.lockRegistry())
	assert.Equal(t, "edit conflicts with job state", (&EditAdmissionConflictError{}).Error())
	backupCoverOriginal(nil, &models.Movie{})
	backupCoverOriginal(&models.Movie{}, nil)

	st := resultstore.New(2, []string{"/f/a.mp4", "/f/x.mp4"})
	seedFamilyResult(st, "/f/a.mp4", "res-1", "FA-1", "111")
	seedFamilyResult(st, "/f/x.mp4", "res-2", "FA-2", "")
	pe := newEditorForStore(st)
	m := &LockedMovieOps{pe: pe, movieID: "FA-1"}
	require.ErrorContains(t, m.UpdateMovieFamily(ctx, nil), "movie is required")
	for _, bad := range []*models.Movie{{ID: ""}, {ID: "../evil"}, {ID: "FA-2"}} {
		require.ErrorAs(t, m.UpdateMovieFamily(ctx, bad), &conflict)
	}
	require.ErrorContains(t, pe.UpdateMovieSingle(ctx, "/nowhere/none.mp4", nil), "movie is required")
	require.ErrorAs(t, pe.UpdateMovieSingle(ctx, "/f/a.mp4", &models.Movie{ID: ""}), &conflict)
	require.ErrorAs(t, pe.UpdateMovieSingle(ctx, "/f/a.mp4", &models.Movie{ID: "FA-1", ContentID: "222"}), &conflict)

	emptySt := resultstore.New(1, []string{"/f/a.mp4"})
	require.ErrorIs(t, newEditorForStore(emptySt).UpdateMovieSingle(ctx, "/f/a.mp4", &models.Movie{ID: "S-1"}), ErrMovieFamilyEmpty)
	assert.Nil(t, fileFirstMovieResult(&LockedMovieOps{pe: newEditorForStore(emptySt), movieID: "NOPE"}, []string{"/f/a.mp4"}))
	emptySt.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "M-EMPTY"}})
	require.ErrorIs(t, (&LockedMovieOps{pe: newEditorForStore(emptySt), movieID: "M-EMPTY"}).UpdateMovieFamily(ctx, &models.Movie{ID: "M-EMPTY"}), ErrMovieFamilyEmpty)

	inner := resultstore.New(2, []string{"/f/a.mp4", "/f/x.mp4"})
	seedFamilyResult(inner, "/f/a.mp4", "res-1", "FW-2", "")
	seedFamilyResult(inner, "/f/x.mp4", "res-2", "TGT-2", "")
	require.NoError(t, (&LockedMovieOps{pe: NewPosterEditor(&g2ErrGetMovieLookup{Store: inner, errPaths: map[string]bool{"/f/x.mp4": true}}, nil), movieID: "FW-2"}).UpdateMovieFamily(ctx, &models.Movie{ID: "TGT-2"}))

	stR := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(stR, "/f/a.mp4", "res-1", "OLD-1", "")
	stR.SetFileMatchInfo("/f/a.mp4", models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "OLD-1"})
	peR := newEditorForStore(stR)
	mR := &LockedMovieOps{pe: peR, movieID: "OLD-1"}
	cur, _ := stR.GetMovieResult("/f/a.mp4")
	cand := cur.Clone()
	cand.FileMatchInfo.MovieID, cand.Movie.ID = "NEW-9", "NEW-9"
	require.NoError(t, mR.publishCandidates(map[string]*resultstore.MovieResult{"/f/a.mp4": cand}))
	fmi, ok := stR.GetFileMatchInfo("/f/a.mp4")
	require.True(t, ok && fmi.MovieID == "NEW-9")

	persistCalled := false
	peFail := NewPosterEditor(&g2FailAtomicUpdater{Store: stR, err: errors.New("boom")}, nil)
	peFail.attachEnv(&posterEditEnv{persistFn: func() error { persistCalled = true; return nil }})
	require.Error(t, (&LockedMovieOps{pe: peFail, movieID: "NEW-9"}).commitCandidate(ctx, map[string]*resultstore.MovieResult{"/f/a.mp4": cand}, nil, nil))
	assert.False(t, persistCalled)
	peR.attachEnv(&posterEditEnv{persistFn: func() error { return errors.New("disk full") }})
	require.NoError(t, mR.commitCandidate(ctx, map[string]*resultstore.MovieResult{}, nil, nil))

	peCP := NewPosterEditor(&g2FailAtomicUpdater{Store: stR, err: errors.New("publish wedged")}, nil)
	peCP.attachEnv(&posterEditEnv{committer: NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-CP", newKeyedMutexRegistry()), envelope: g2NilEnvelope})
	require.ErrorContains(t, peCP.UpdatePosterCrop("NEW-9", "https://img.example/crop.jpg", &models.CropBounds{Width: 0.5, Height: 0.5}, false), "publish wedged")

	st2 := resultstore.New(1, []string{"/f/a.mp4"})
	st2.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-1", Status: models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "SSNI-9", Poster: models.PosterState{PosterURL: "https://img.example/a.jpg"}},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "SSNI-9"},
	})
	mv := &models.Movie{ID: "SSNI-9", Poster: models.PosterState{PosterURL: "https://img.example/b.jpg", CroppedPosterURL: "https://img.example/old-crop.jpg"}}
	require.NoError(t, (&LockedMovieOps{pe: newEditorForStore(st2), movieID: "SSNI-9"}).UpdateMovieFamily(ctx, mv))
	assert.Empty(t, mv.Poster.CroppedPosterURL)
	require.NoError(t, (&LockedMovieOps{pe: NewPosterEditor(g2NoFamilyLookup{st2}, nil), movieID: "SSNI-9"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-9", Poster: models.PosterState{PosterURL: "https://img.example/c.jpg"}}))

	stCAS := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(stCAS, "/f/a.mp4", "res-a", "CAS-2", "")
	seedFamilyResult(stCAS, "/f/b.mp4", "res-b", "CAS-2", "")
	peCAS := newEditorForStore(stCAS)
	stale := uint64(42)
	require.ErrorAs(t, peCAS.UpdateMovieFamily(ctx, "CAS-2", "res-a", &models.Movie{ID: "CAS-2"}, FamilySaveOptions{ExpectedResultRevision: &stale}), &conflict)
	aCur, _, _ := stCAS.GetFileResultByResultID("res-a")
	bCur, _, _ := stCAS.GetFileResultByResultID("res-b")
	for _, tc := range []struct {
		revs map[string]uint64
		sub  string
	}{
		{map[string]uint64{"res-b": bCur.Revision}, "omits the target result"},
		{map[string]uint64{"res-a": aCur.Revision, "res-ghost": 3}, "vanished for CAS check"},
		{map[string]uint64{"res-a": aCur.Revision, "res-b": 99}, "revision stale"},
	} {
		require.ErrorContains(t, peCAS.UpdateMovieFamily(ctx, "CAS-2", "res-a", &models.Movie{ID: "CAS-2"}, FamilySaveOptions{ExpectedResultRevisions: tc.revs}), tc.sub)
	}

	stC := resultstore.New(1, []string{"/f/a.mp4"})
	stC.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-c3", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "CAS-3"},
		Movie: &models.Movie{ID: "CAS-3", ContentID: "cas3", Poster: models.PosterState{PosterCropBounds: &models.CropBounds{X: 0.1, Y: 0.1, Width: 0.5, Height: 0.5}, PosterCropSourceFull: true}},
	})
	payload := &models.Movie{ID: "CAS-3"}
	require.NoError(t, newEditorForStore(stC).UpdateMovieFamily(ctx, "CAS-3", "res-c3", payload, FamilySaveOptions{CarryCropGeometry: true}))
	require.NotNil(t, payload.Poster.PosterCropBounds)
	assert.True(t, payload.Poster.PosterCropSourceFull)
}

func TestPosterEditor_RelocationEvictionOverridesAndExclusions(t *testing.T) {
	ctx := context.Background()

	t.Run("relocation matrix and eviction guards", func(t *testing.T) {
		st, fs, dir := familyRelocationSetup(t)
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
		require.NoError(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9", Poster: models.PosterState{PosterURL: "https://img.example/changed.jpg"}}))
		mustNotExist(t, fs, filepath.Join(dir, "SSNI-N9-full.jpg"))

		for _, tc := range []struct {
			name    string
			prep    func(afero.Fs, string) afero.Fs
			failTx  bool
			wantSub string
		}{
			{"target exists", func(f afero.Fs, d string) afero.Fs {
				mustWriteFile(t, f, filepath.Join(d, "SSNI-N9-full.jpg"), "pre")
				return f
			}, false, "already exists"},
			{"tx rollback", func(f afero.Fs, _ string) afero.Fs { return f }, true, "tx wedged"},
			{"source stat err", func(f afero.Fs, _ string) afero.Fs {
				return newStatFailSuffixFS(f, "SSNI-R1-full.jpg", os.ErrPermission)
			}, false, "source stat"},
		} {
			s, f, d := familyRelocationSetup(t)
			env := &posterEditEnv{fs: tc.prep(f, d), tempDir: "/tmp", jobID: "JOB-9"}
			if tc.failTx {
				env.committer = NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
				env.envelope = g2EmptyEnvelope
			}
			e := newEditorForStore(s)
			e.attachEnv(env)
			require.ErrorContains(t, (&LockedMovieOps{pe: e, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9", Poster: models.PosterState{PosterURL: "https://img.example/new.jpg"}}), tc.wantSub, tc.name)
			mustStatOK(t, f, filepath.Join(d, "SSNI-R1-full.jpg"))
		}

		stU := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(stU, "/f/a.mp4", "res-1", "../legacy-evil", "")
		fsU := afero.NewMemMapFs()
		mkPosterDir(t, fsU, "/tmp", "JOB-9", nil)
		peU := newEditorForStore(stU)
		peU.attachEnv(&posterEditEnv{fs: fsU, tempDir: "/tmp", jobID: "JOB-9"})
		require.NoError(t, (&LockedMovieOps{pe: peU, movieID: "../legacy-evil"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-SAFE", Title: "t"}))

		for _, ci := range []bool{false, true} {
			stC := resultstore.New(1, []string{"/f/a.mp4"})
			seedFamilyResult(stC, "/f/a.mp4", "res-1", "CAP-1", "cap1-content")
			fsC := afero.NewMemMapFs()
			dirC := mkPosterDir(t, fsC, "/tmp", "JOB-C1", map[string]string{"CAP-1-full.jpg": "full", "CAP-1.jpg": "crop"})
			env := &posterEditEnv{fs: fsC, tempDir: "/tmp", jobID: "JOB-C1"}
			if ci {
				env.ciProbe = func(string) bool { return true }
			}
			peC := newEditorForStore(stC)
			peC.attachEnv(env)
			require.NoError(t, (&LockedMovieOps{pe: peC, movieID: "CAP-1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "cap-1"}))
			if ci {
				mustStatOK(t, fsC, filepath.Join(dirC, "CAP-1.jpg"))
			} else {
				mustStatOK(t, fsC, filepath.Join(dirC, "cap-1.jpg"))
				mustNotExist(t, fsC, filepath.Join(dirC, "CAP-1.jpg"))
			}
		}

		fsE := afero.NewMemMapFs()
		mkPosterDir(t, fsE, "/tmp", "JOB-9", nil)
		mustWriteFile(t, fsE, "/tmp/posters/sentinelfull.jpg", "keep")
		peE := newEditorForStore(resultstore.New(1, []string{"/f/a.mp4"}))
		peE.attachEnv(&posterEditEnv{fs: fsE, tempDir: "/tmp", jobID: "JOB-9"})
		(&LockedMovieOps{pe: peE, movieID: "SSNI-G"}).evictStalePosterPair("../../sentine", "")
		(&LockedMovieOps{pe: peE, movieID: "SSNI-G"}).evictStalePosterPair("", "")
		mustStatOK(t, fsE, "/tmp/posters/sentinelfull.jpg")

		stW := resultstore.New(1, []string{"/f/a.mp4"})
		stW.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
			ResultID: "res-w", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "SRCW-9"},
			Movie: &models.Movie{ID: "SRCW-9", Poster: models.PosterState{PosterURL: "https://cook/old.jpg", CoverURL: "https://cook/old-cover.jpg"}},
		})
		peW := newEditorForStore(stW)
		peW.attachEnv(&posterEditEnv{fs: newCreateWedgeFS(fsE, ".evict-"), tempDir: "/tmp", jobID: "JOB-EW2"})
		require.ErrorContains(t, peW.UpdateMovieFamily(ctx, "SRCW-9", "res-w", &models.Movie{ID: "SRCW-9", Poster: models.PosterState{PosterURL: "https://cook/new.jpg"}}, FamilySaveOptions{}), "stale poster eviction witness")

		stRm, baseRm, dirRm := familyRelocationSetup(t)
		peRm := newEditorForStore(stRm)
		peRm.attachEnv(&posterEditEnv{fs: newRemoveFailAllFS(baseRm, "rm fail"), tempDir: "/tmp", jobID: "JOB-9"})
		(&LockedMovieOps{pe: peRm, movieID: "SSNI-R1"}).evictStalePosterPair("SSNI-R1", "")
		mustStatOK(t, baseRm, filepath.Join(dirRm, "SSNI-R1.jpg"))
	})

	t.Run("field overrides and family exclusions", func(t *testing.T) {
		st := resultstore.New(1, []string{"/f/a.mp4"})
		movie, prov := overrideFixture()
		movie.Actresses = append(movie.Actresses, models.Actress{ID: 7, FirstName: "grown", LastName: "up"})
		st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-ovr", Status: models.JobStatusCompleted, Movie: movie, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: movie.ID}})
		st.SetProvenance("/f/a.mp4", prov)
		pe := newEditorForStore(st)
		var conflict *EditAdmissionConflictError
		for _, k := range []string{"content_id", "id"} {
			_, _, err := (&LockedMovieOps{pe: pe, movieID: movie.ID}).ApplyFieldOverride(ctx, "res-ovr", k, "dmm")
			require.ErrorAs(t, err, &conflict)
		}
		_, _, err := pe.ApplyFieldOverride(ctx, "res-ovr", "", "maker", "dmm")
		require.NoError(t, err)
		pe.attachEnv(&posterEditEnv{committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-1", newKeyedMutexRegistry()), envelope: g2EmptyEnvelope})
		_, _, err = (&LockedMovieOps{pe: pe, movieID: movie.ID}).ApplyFieldOverride(ctx, "res-ovr", "maker", "dmm")
		require.ErrorContains(t, err, "persist field override")

		_, _, err = NewPosterEditor(&flipFMLookup{Store: flipStore(t), byCall: map[int]string{2: "A", 3: "A", 5: "B", 6: "B", 8: "C"}}, nil).ApplyFieldOverride(ctx, "res-flip", "PING-1", "maker", "dmm")
		require.ErrorIs(t, err, ErrFamilyRekeyed)
		_, _, err = NewPosterEditor(&flipFMLookup{Store: flipStore(t), byCall: map[int]string{2: "A"}, vanish: map[int]bool{3: true}}, nil).ApplyFieldOverride(ctx, "res-flip", "PING-1", "maker", "dmm")
		require.ErrorIs(t, err, ErrMovieFamilyEmpty)

		mkExcl := func(env *posterEditEnv) (resultstore.Store, *PosterEditor) {
			s := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
			seedFamilyResult(s, "/f/a.mp4", "res-1", "EXC-1", "")
			seedFamilyResult(s, "/f/b.mp4", "res-2", "EXC-1", "")
			e := newEditorForStore(s)
			if env != nil {
				e.attachEnv(env)
			}
			return s, e
		}
		s1, e1 := mkExcl(nil)
		require.NoError(t, (&LockedMovieOps{pe: e1, movieID: "EXC-1"}).ExcludeFamily(ctx))
		assert.True(t, s1.IsAllExcluded())
		_, e2 := mkExcl(&posterEditEnv{persistFn: func() error { return errors.New("disk full") }})
		require.ErrorContains(t, (&LockedMovieOps{pe: e2, movieID: "EXC-1"}).ExcludeFamily(ctx), "post-exclusion persist")
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		_, e3 := mkExcl(&posterEditEnv{committer: NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-8", newKeyedMutexRegistry()), envelope: g2NilEnvelope, lifecycle: lc, persistFn: func() error { return errors.New("disk full") }})
		require.ErrorContains(t, (&LockedMovieOps{pe: e3, movieID: "EXC-1"}).ExcludeFamily(ctx), "post-exclusion lifecycle persist")
		assert.Equal(t, models.JobStatusCancelled, lc.GetJobStatus())
		s4, e4 := mkExcl(&posterEditEnv{committer: NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JOB-55", newKeyedMutexRegistry()), envelope: g2NilEnvelope})
		require.NoError(t, (&LockedMovieOps{pe: e4, movieID: "EXC-1"}).ExcludeFamily(ctx))
		assert.True(t, s4.IsAllExcluded())
		require.ErrorIs(t, newEditorForStore(resultstore.New(0, nil)).ExcludeMovieFamily(ctx, "GHOST-1"), ErrMovieFamilyEmpty)

		stRem := resultstore.New(2, []string{"/f/a.mp4", "/f/z.mp4"})
		seedFamilyResult(stRem, "/f/a.mp4", "res-1", "EXC-2", "")
		seedFamilyResult(stRem, "/f/z.mp4", "res-z", "EXC-OTHER", "")
		lcRem := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		peRem := newEditorForStore(stRem)
		peRem.attachEnv(&posterEditEnv{lifecycle: lcRem})
		require.NoError(t, (&LockedMovieOps{pe: peRem, movieID: "EXC-2"}).ExcludeFamily(ctx))
		assert.Equal(t, models.JobStatusRunning, lcRem.GetJobStatus())
	})
}

func TestReconcileParkedArbitrationAndTokens(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name       string
		setup      func(afero.Fs, string) (afero.Fs, database.JobRepositoryInterface)
		wantHealed int
		wantImg    [2]string
	}{
		{"foreign full token", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "XL-9-full.jpg"), "gen-committed")
			mustWriteFile(t, f, filepath.Join(d, "XL-9-full.jpg.rsbak.a3.d4"), "orig")
			g2SeedSentinel(t, f, d, "XL-9", "a3.d4", 4)
			g2SeedCommitToken(t, f, d, "XL-9", "a2.c2", "gen-committed", true)
			g2SeedSentinel(t, f, d, "XL-9", "a2.c2", 4)
			return f, g2RepoRow(arbJobRow(t, "XL-9", 9), nil)
		}, 4, [2]string{"XL-9-full.jpg", "gen-committed"}},
		{"own token unpersisted restores", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-U", "a1.b2", "gen", "committed", 4)
			g2SeedCommitToken(t, f, d, "AR-U", "a1.b2", "gen", false)
			return f, g2RepoRow(arbJobRow(t, "AR-U", 4), nil)
		}, 3, [2]string{"AR-U.jpg", "committed"}},
		{"foreign token restores winner", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-C", "a1.b2", "genB", "genA", 4)
			g2SeedCommitToken(t, f, d, "AR-C", "a2.c2", "genA", false)
			g2SeedSentinel(t, f, d, "AR-C", "a2.c2", 4)
			return f, g2RepoRow(arbJobRow(t, "AR-C", 9), nil)
		}, 4, [2]string{"AR-C.jpg", "genA"}},
		{"own full token committed", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "ARF-9-full.jpg"), "gen-c")
			mustWriteFile(t, f, filepath.Join(d, "ARF-9-full.jpg.rsbak.aa.bb"), "pre")
			g2SeedSentinel(t, f, d, "ARF-9", "aa.bb", 4)
			g2SeedCommitToken(t, f, d, "ARF-9", "aa.bb", "gen-c", true)
			return f, g2RepoRow(arbJobRow(t, "ARF-9", 8), nil)
		}, 3, [2]string{"ARF-9-full.jpg", "gen-c"}},
		{"missing leg SHA skipped", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-SK", "a3.d4", "win", "lost", 4)
			g2SeedCommitToken(t, f, d, "AR-SK", "a2.c2", "fullonly", true)
			g2SeedSentinel(t, f, d, "AR-SK", "a2.c2", 4)
			return f, g2RepoRow(arbJobRow(t, "AR-SK", 9), nil)
		}, 1, [2]string{"AR-SK.jpg", "win"}},
		{"seq tie-break unwinds", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "CH-2", "a1.1", "genB", "original", 3)
			mustWriteFile(t, f, filepath.Join(d, "CH-2.jpg.rsbak.a1.2"), "genA")
			g2SeedSentinel(t, f, d, "CH-2", "a1.2", 3)
			return f, g2RepoRow(arbJobRow(t, "CH-2", 3), nil)
		}, 4, [2]string{"CH-2.jpg", "original"}},
		{"finalize rescan undecidable", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "FB-1", "a1.b2", "live", "backup", 2)
			return newOpenFailAfterNFS(f, d, 1), nil
		}, 0, [2]string{}},
		{"trusted drop wedged", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-TW1", "a3.d4", "win", "orig", 4)
			g2SeedCommitToken(t, f, d, "AR-TW1", "a2.c2", "win", false)
			g2SeedSentinel(t, f, d, "AR-TW1", "a2.c2", 4)
			return newRemoveFailSuffixFS(f, ".rsbak.a3.d4", "rm"), g2RepoRow(arbJobRow(t, "AR-TW1", 9), nil)
		}, 1, [2]string{}},
		{"trusted restore wedged", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-TW2", "a1.b2", "lost", "win", 4)
			g2SeedCommitToken(t, f, d, "AR-TW2", "a2.c2", "win", false)
			g2SeedSentinel(t, f, d, "AR-TW2", "a2.c2", 4)
			return newSeqRenameFailFS(f, map[int]bool{1: true}), g2RepoRow(arbJobRow(t, "AR-TW2", 9), nil)
		}, 1, [2]string{"AR-TW2.jpg", "lost"}},
		{"own token lookup err", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-V", "a1.b2", "gen", "pre", 4)
			g2SeedCommitToken(t, f, d, "AR-V", "a1.b2", "gen", false)
			return f, g2RepoRow(nil, assert.AnError)
		}, 0, [2]string{}},
		{"own token unpersisted restore wedge", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-W", "a1.b2", "gen", "pre", 4)
			g2SeedCommitToken(t, f, d, "AR-W", "a1.b2", "gen", false)
			return newSeqRenameFailFS(f, map[int]bool{1: true}), g2RepoRow(arbJobRow(t, "AR-W", 4), nil)
		}, 0, [2]string{}},
		{"own token rm wedge", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-J", "a1.b2", "gen", "pre", 4)
			g2SeedCommitToken(t, f, d, "AR-J", "a1.b2", "gen", false)
			return newRemoveFailSuffixFS(f, ".rsbak.a1.b2", "rm"), g2RepoRow(arbJobRow(t, "AR-J", 9), nil)
		}, 0, [2]string{}},
		{"foreign token drop wedge", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-K", "a3.d4", "genB", "orig", 4)
			g2SeedCommitToken(t, f, d, "AR-K", "a2.c2", "genB", false)
			return newRemoveFailSuffixFS(f, ".rsbak.a3.d4", "rm"), nil
		}, 0, [2]string{}},
		{"provenance mismatch", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "AR-9.jpg"), "live")
			mustWriteFile(t, f, filepath.Join(d, "AR-9.jpg.rsbak.a9.c9"), "backup")
			g2SeedSentinel(t, f, d, "OTHER-1", "a9.c9", 4)
			require.NoError(t, f.Rename(filepath.Join(d, ".inflight-OTHER-1.a9.c9"), filepath.Join(d, ".inflight-AR-9.a9.c9")))
			return f, nil
		}, 0, [2]string{}},
		{"uncommitted restore fail", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-6", "a1.b2", "gen", "committed", 4)
			return newSeqRenameFailFS(f, map[int]bool{1: true}), g2RepoRow(arbJobRow(t, "AR-6", 4), nil)
		}, 0, [2]string{}},
		{"garbage results JSON", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-8", "a1.b2", "gen", "committed", 4)
			return f, g2RepoRow(&models.Job{Results: "{not-json"}, nil)
		}, 0, [2]string{}},
		{"token kept while full pends", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "AR-M.jpg"), "live")
			mustWriteFile(t, f, filepath.Join(d, "AR-M-full.jpg"), "live-full")
			mustWriteFile(t, f, filepath.Join(d, "AR-M-full.jpg.rsbak.a9.d9"), "pend")
			g2SeedCommitToken(t, f, d, "AR-M", "a1.b2", "live", false)
			return f, nil
		}, 0, [2]string{}},
		{"token sweep wedged", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "AR-N.jpg"), "live")
			g2SeedCommitToken(t, f, d, "AR-N", "a1.b2", "live", false)
			return newRemoveFailExactOrSuffixFS(f, ".commit-AR-N.a1.b2", "rm"), nil
		}, 0, [2]string{}},
		{"row scan arms", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			g2SeedArbScene(t, f, d, "AR-9", "a1.b2", "gen", "pre", 4)
			p, _ := json.Marshal(map[string]*resultstore.MovieResult{
				"/f/nil.mp4": nil,
				"/f/o.mp4":   {ResultID: "o", Revision: 7, Movie: &models.Movie{ID: "OTH-9"}},
				"/f/t.mp4":   {ResultID: "t", Revision: 6, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/t.mp4", MovieID: "AR-9"}},
			})
			return f, g2RepoRow(&models.Job{Results: string(p)}, nil)
		}, 0, [2]string{}},
		{"dlbak happy", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "LD-1.jpg"), "live")
			mustWriteFile(t, f, filepath.Join(d, "LD-1.jpg.dlbak"), "stale")
			return f, nil
		}, 1, [2]string{}},
		{"dlbak rm wedge", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "LD-2.jpg"), "live")
			mustWriteFile(t, f, filepath.Join(d, "LD-2.jpg.dlbak"), "stale")
			return newRemoveFailSuffixFS(f, ".dlbak", "rm"), nil
		}, 0, [2]string{}},
		{"dlbak stat wedge", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "LD-2.jpg"), "live")
			mustWriteFile(t, f, filepath.Join(d, "LD-2.jpg.dlbak"), "stale")
			return newStatFailSuffixFS(f, "LD-2.jpg", os.ErrPermission), nil
		}, 0, [2]string{}},
		{"dlbak restore wedge", func(f afero.Fs, d string) (afero.Fs, database.JobRepositoryInterface) {
			mustWriteFile(t, f, filepath.Join(d, "LD-4-full.jpg.dlbak"), "c")
			return newSeqRenameFailFS(f, map[int]bool{1: true}), nil
		}, 0, [2]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, d := witnessFixture(t)
			useFS, repo := tc.setup(f, d)
			assert.Equal(t, tc.wantHealed, (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: repo}).reconcileParkedPosterBackups(ctx, "JOB-W1", d))
			if tc.wantImg[0] != "" {
				b, _ := afero.ReadFile(f, filepath.Join(d, tc.wantImg[0]))
				assert.Equal(t, tc.wantImg[1], string(b))
			}
		})
	}

	fM, dM := witnessFixture(t)
	g2SeedArbScene(t, fM, dM, "TR-1", "a1.b2", "gen", "committed", 4)
	wM := &hookFS{Fs: fM, open: func(b afero.Fs, name string) (afero.File, error) {
		if strings.Contains(filepath.ToSlash(name), ".inflight-") {
			return nil, errors.New("wedged")
		}
		return b.Open(name)
	}}
	assert.Equal(t, 0, (&TempDirCleaner{fs: wM, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", dM))
	assert.Equal(t, 2, (&TempDirCleaner{fs: fM, tempDir: "/tmp", jobRepo: g2RepoRow(arbJobRow(t, "TR-1", 4), nil)}).reconcileParkedPosterBackups(ctx, "JOB-W1", dM))

	old := staleCleanupInterval
	staleCleanupInterval = 10 * time.Millisecond
	t.Cleanup(func() { staleCleanupInterval = old })
	b1 := afero.NewMemMapFs()
	require.NoError(t, b1.MkdirAll("/stallroot/posters", 0o755))
	s1 := (&TempDirCleaner{fs: newOpenFailExactFS(b1, "/stallroot/posters", errors.New("wedged")), tempDir: "/stallroot"}).StartStaleTempCleanup()
	time.Sleep(50 * time.Millisecond)
	close(s1)

	b2 := afero.NewMemMapFs()
	require.NoError(t, b2.MkdirAll("/tickroot/posters", 0o755))
	s2 := (&TempDirCleaner{fs: b2, tempDir: "/tickroot", jobRepo: g2RepoRow(nil, database.ErrNotFound)}).StartStaleTempCleanup()
	time.Sleep(30 * time.Millisecond)
	require.NoError(t, b2.MkdirAll("/tickroot/posters/STALE-9", 0o755))
	require.Eventually(t, func() bool { _, err := b2.Stat("/tickroot/posters/STALE-9"); return err != nil }, 2*time.Second, 10*time.Millisecond)
	close(s2)

	tmpDir := t.TempDir()
	fPath := filepath.Join(tmpDir, "poster1.jpg")
	require.NoError(t, os.WriteFile(fPath, []byte("img1"), 0o644))
	CleanupPosterPaths(nil, []string{fPath})
	_, err := os.Stat(fPath)
	assert.True(t, os.IsNotExist(err))

	pDir := filepath.Join(tmpDir, "posters", "test-job-case")
	require.NoError(t, os.MkdirAll(pDir, 0o755))
	cache := fscase.NewFSCaseCache(afero.NewMemMapFs())
	paths := OrphanedPosterPaths([]string{"abc-123"}, "ABC-123", tmpDir, models.JobID("test-job-case"), cache)
	assert.Equal(t, cache.IsCaseInsensitive(pDir), len(paths) == 0)
}

func TestPosterCropGeometryAndRecropMatrix(t *testing.T) {
	clearPosterCropGeometry(nil)
	sanitizePosterCropGeometry(nil, true, "a", "b", false)
	const curP, curC = "https://cdn.example/poster.jpg", "https://cdn.example/cover.jpg"
	for _, tc := range []struct {
		name      string
		hasCur    bool
		p, c      string
		mutate    func(*models.Movie)
		wantBound bool
	}{
		{"unchanged", true, curP, curC, func(*models.Movie) {}, true},
		{"poster change", true, curP, curC, func(m *models.Movie) { m.Poster.PosterURL = "https://cdn.example/other.jpg" }, false},
		{"cover change w/ poster", true, curP, curC, func(m *models.Movie) { m.Poster.CoverURL = "https://cdn.example/other-cover.jpg" }, true},
		{"cover change as source", true, "", curC, func(m *models.Movie) {
			m.Poster.PosterURL, m.Poster.CoverURL = "", "https://cdn.example/other-cover.jpg"
		}, false},
		{"intent change", true, curP, curC, func(m *models.Movie) { m.Poster.ShouldCropPoster = true }, false},
		{"invalid bounds", true, curP, curC, func(m *models.Movie) { m.Poster.PosterCropBounds = &models.CropBounds{X: 0.9, Width: 0.5, Height: 1} }, false},
		{"no stored cur", false, "", "", func(*models.Movie) {}, true},
		{"absent bounds", true, curP, curC, func(m *models.Movie) { m.Poster.PosterCropBounds = nil }, false},
	} {
		m := &models.Movie{ID: "CG-1", Poster: models.PosterState{PosterURL: curP, CoverURL: curC, PosterCropBounds: &models.CropBounds{X: 0.1, Y: 0.05, Width: 0.4, Height: 0.9, SourceAspect: 1.667}, PosterCropSourceFull: true}}
		tc.mutate(m)
		sanitizePosterCropGeometry(m, tc.hasCur, tc.p, tc.c, false)
		assert.Equal(t, tc.wantBound, m.Poster.PosterCropBounds != nil, tc.name)
	}

	empty, crop := &models.Movie{}, &models.Movie{Poster: models.PosterState{PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}
	assert.False(t, samePosterCropIntent(nil, empty) || samePosterCropIntent(empty, nil) || samePosterCropIntent(empty, crop))
	assert.True(t, samePosterCropIntent(empty, empty) && samePosterCropIntent(crop, crop.Clone()))

	for _, action := range []string{"unchanged", "omitted", "omitted source change", "fresh", "fresh source change", "remove", "reset baseline url", "crop endpoint", "remove endpoint", "unmeasured"} {
		t.Run(action, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "movie.mp4")
			job := newBatchJob([]string{path})
			movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterURL: "https://example.test/a.jpg", PosterCropSourceFull: true, PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}
			job.results.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie, ErrorCode: downloader.PosterRecropRequiredCode, Error: "recrop", Status: models.JobStatusFailed, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}})
			pe := NewPosterEditor(job.results, nil)
			fresh := &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("fresh source")).Fingerprint}
			edit, opts, resolved := movie.Clone(), FamilySaveOptions{}, false
			edit.Title = "edited"
			switch action {
			case "omitted", "omitted source change":
				opts.CarryCropGeometry, edit.Poster.PosterCropBounds = true, nil
				if action == "omitted source change" {
					edit.Poster.PosterURL = "https://example.test/b.jpg"
				}
			case "fresh", "fresh source change":
				edit.Poster.PosterCropBounds, resolved = fresh, true
				if action == "fresh source change" {
					edit.Poster.PosterURL = "https://example.test/b.jpg"
				}
			case "remove":
				edit.Poster.PosterCropBounds, resolved = nil, true
			case "reset baseline url":
				edit.Poster.PosterCropBounds, edit.Poster.CroppedPosterURL, resolved = nil, "baseline-crop.jpg", true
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
			cur, _ := job.results.GetMovieResult(path)
			assert.Equal(t, resolved, cur.ErrorCode == "")
			dbJob, _ := jobpersist.Encode(jobpersist.Snapshot{Results: map[string]*resultstore.MovieResult{path: cur}})
			snap, _ := jobpersist.Decode(dbJob)
			restored := snap.Results[path]
			wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: restored.Movie}}
			inputs := minimalApplyInputs(t, job.results, true)
			inputs.WF = wf
			cfg := ApplyPhaseConfig{Download: true, OverwriteExistingMedia: true}
			cmd, afc, exec := buildApplyCmd(path, restored.Movie, restored, inputs, cfg, context.Background())
			require.True(t, exec)
			res := applyFile(context.Background(), wf, path, restored, restored.Movie, &preparedApplyFile{cmd: cmd, afc: afc, baseline: restored.Movie.Clone(), execute: exec}, inputs, cfg)
			require.Equal(t, !resolved, res.Failed)
		})
	}
}

func TestPosterRecropWritebackVerifyAndControllerDeferred(t *testing.T) {
	path := filepath.Join(t.TempDir(), "movie.mp4")
	fresh := &models.CropBounds{Width: .5, Height: 1, SourceFingerprint: assetidentity.FromBytes([]byte("new source")).Fingerprint}
	movie := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterCropSourceFull: true, PosterCropBounds: &models.CropBounds{Width: .4, Height: 1}}}

	store := resultstore.New(1, []string{path})
	store.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}})
	before, _ := store.GetMovieResult(path)
	pe := NewPosterEditor(store, nil)
	started, release := make(chan struct{}), make(chan struct{})
	wf := &funcWorkflow{applyFn: func(_ context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
		close(started)
		<-release
		return nil, &downloader.PosterRecropRequiredError{Reason: downloader.SourceFingerprintMissing, Bounds: *cmd.Movie.Poster.PosterCropBounds}
	}}
	inputs := minimalApplyInputs(t, store, true)
	inputs.Family = pe.family()
	cmd, afc, exec := buildApplyCmd(path, movie, before, inputs, ApplyPhaseConfig{}, context.Background())
	done := make(chan applyFileOutcome, 1)
	go func() {
		done <- applyFile(context.Background(), wf, path, before, movie, &preparedApplyFile{cmd: cmd, afc: afc, baseline: movie.Clone(), execute: exec}, inputs, ApplyPhaseConfig{})
	}()
	<-started
	require.NoError(t, pe.UpdatePosterCrop(movie.ID, "new-preview.jpg", fresh, true))
	close(release)
	require.True(t, (<-done).Failed)
	after, _ := store.GetMovieResult(path)
	require.Empty(t, after.ErrorCode)

	for _, newerCrop := range []bool{false, true} {
		st := resultstore.New(1, []string{path})
		st.UpdateFileResult(path, &resultstore.MovieResult{Movie: movie.Clone(), Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: movie.ID}})
		b0, _ := st.GetMovieResult(path)
		ed := movie.Clone()
		ed.Title = "concurrent edit"
		if newerCrop {
			ed.Poster.PosterCropBounds = fresh
		}
		require.NoError(t, NewPosterEditor(st, nil).UpdateMovieFamily(context.Background(), movie.ID, "", ed, FamilySaveOptions{CarryCropGeometry: !newerCrop}))
		refusal := &downloader.PosterRecropRequiredError{Reason: downloader.SourceFingerprintMissing, Bounds: *movie.Poster.PosterCropBounds}
		require.True(t, interpretApplyResult(path, movie, time.Now(), time.Minute, minimalApplyInputs(t, st, true), ApplyPhaseConfig{}, context.Background(), &ApplyFileContext{FilePath: path, Match: b0.FileMatchInfo, MovieResult: b0}, nil, refusal).Failed)
		a0, _ := st.GetMovieResult(path)
		assert.Equal(t, newerCrop, a0.ErrorCode == "")
	}

	mvV := &models.Movie{ID: "CROP-1", Poster: models.PosterState{PosterURL: "https://example.test/p.jpg", CoverURL: "https://example.test/c.jpg", PosterCropBounds: fresh, PosterCropSourceFull: true}}
	for _, partialFail := range []bool{false, true} {
		st := resultstore.New(1, []string{path})
		st.UpdateFileResult(path, &resultstore.MovieResult{Movie: mvV.Clone(), ErrorCode: downloader.PosterRecropRequiredCode, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: path, MovieID: mvV.ID}})
		stored, _ := st.GetMovieResult(path)
		in := minimalApplyInputs(t, st, true)
		res := &workflow.ApplyResult{Movie: stored.Movie}
		res.Steps.Downloaded, res.Steps.PosterVerified = true, true
		if partialFail {
			require.True(t, interpretApplyResult(path, stored.Movie, time.Now(), time.Minute, in, ApplyPhaseConfig{}, context.Background(), &ApplyFileContext{FilePath: path, Match: stored.FileMatchInfo, MovieResult: stored}, res, fmt.Errorf("nfo fail")).Failed)
		} else {
			c, a, e := buildApplyCmd(path, stored.Movie, stored, in, ApplyPhaseConfig{Download: true}, context.Background())
			require.False(t, applyFile(context.Background(), &stubApplyWorkflow{applyResult: res}, path, stored, stored.Movie, &preparedApplyFile{cmd: c, afc: a, baseline: stored.Movie.Clone(), execute: e}, in, ApplyPhaseConfig{Download: true}).Failed)
		}
		a0, _ := st.GetMovieResult(path)
		require.Empty(t, a0.ErrorCode)
	}

	var nilTx *posterTx
	nilTx.Discard()
	nilTx.RestoreBlind()
	assert.Nil(t, nilTx.FinalizeSuccess(nil, nil))

	job := newBatchJob([]string{"/f/a.mp4"})
	job.SetWorkflow(&stubWorkflow{})
	boom := errors.New("disk full")
	finalized := false
	job.deps.PersistFn = func() error { return boom }
	job.rescrapePhase = &g2StubTeardownPhase{outcome: &RescrapeResult{Status: models.RescrapeStatusSuccess}, teardown: func() { finalized = true }}
	_, err := job.Rescrape(context.Background(), RescrapeCmd{MovieID: "MV-1"})
	require.ErrorIs(t, err, boom)
	assert.False(t, finalized)

	var seq []string
	job.deps.PersistFn = func() error { return nil }
	for _, tc := range []struct{ batch, id, tag string }{{"a", "M1", "first"}, {"a", "M2", "second"}, {"b", "M3", "b"}} {
		tag := tc.tag
		job.rescrapePhase = &g2StubTeardownPhase{outcome: &RescrapeResult{Status: models.RescrapeStatusSuccess}, teardown: func() { seq = append(seq, tag) }}
		_, err = job.RescrapeDeferred(context.Background(), tc.batch, RescrapeCmd{MovieID: tc.id})
		require.NoError(t, err)
	}
	job.FinalizeRescrapes("a")
	job.FinalizeRescrapes("a")
	job.FinalizeRescrapes("b")
	assert.Equal(t, []string{"first", "second", "b"}, seq)

	job.SetWorkflow(nil)
	rNil, _ := job.RescrapeDeferred(context.Background(), "n", RescrapeCmd{MovieID: "N"})
	assert.Equal(t, models.RescrapeStatusFailed, rNil.Status)
	job.SetWorkflow(&stubWorkflow{})
	job.rescrapePhase = &g2StubTeardownPhase{outcome: &RescrapeResult{Status: models.RescrapeStatusSuccess}}
	_, _ = job.RescrapeDeferred(context.Background(), "n2", RescrapeCmd{MovieID: "N2"})
	job.FinalizeRescrapes("n2")

	jst := NewJobStore(nil, nil, nil, "", nil, afero.NewMemMapFs())
	iface := jst.CreateJob([]string{"/a.mp4", "/b.mp4"})
	raw := jst.jobs[models.JobID(iface.GetID())]
	raw.results.UpdateFileResult("/a.mp4", &resultstore.MovieResult{ResultID: "res-a", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-100"}})
	raw.lifecycle.applyGeneration = 4
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Completed: 1, ApplyGeneration: 4}, iface.GetProgressCounts())
	adm, _ := raw.results.GetMovieResult("/a.mp4")
	raw.recordApplyRetryFailure("/a.mp4", adm, "retry failed")
	assert.Equal(t, JobProgressCounts{TotalFiles: 2, Failed: 1, ApplyGeneration: 4}, iface.GetProgressCounts())

	assert.Equal(t, witnessKindNone, classifyWitnessFile("poster.jpg"))
	assert.Equal(t, witnessKindNone, classifyWitnessFile("other.json"))
	assert.Equal(t, witnessKindRekey, classifyWitnessFile(poster.RekeyWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindPromote, classifyWitnessFile(poster.PromoteWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindCrop, classifyWitnessFile(poster.CropWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindEvict, classifyWitnessFile(poster.EvictWitnessPrefix+"a.json"))

	const cropURL = "/api/v1/temp/posters/JOB-W1/CP-1.jpg?v=777"
	for _, tc := range []struct {
		name    string
		rowURL  string
		rowRev  uint64
		wrap    func(afero.Fs) afero.Fs
		wantN   int
		wantImg string
		wantW   bool
	}{
		{"committed promotes", cropURL, 5, nil, 1, "staged-crop", false},
		{"uncommitted drops", "/api/v1/temp/posters/JOB-W1/CP-1.jpg?v=111", 4, nil, 0, "old-crop", false},
		{"stat err retains", cropURL, 5, func(b afero.Fs) afero.Fs { return newStatFailSuffixFS(b, "stage-c1.jpg", os.ErrPermission) }, 0, "old-crop", true},
		{"rename err retains", cropURL, 5, func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, 0, "old-crop", true},
	} {
		f, d := witnessFixture(t)
		mustWriteFile(t, f, filepath.Join(d, "stage-c1.jpg"), "staged-crop")
		mustWriteFile(t, f, filepath.Join(d, "stage-c1-full.jpg"), "staged-full")
		mustWriteFile(t, f, filepath.Join(d, "CP-1.jpg"), "old-crop")
		w, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "stage-c1", CroppedURL: cropURL, PrevRevision: 4})
		mustWriteFile(t, f, filepath.Join(d, ".crop-stage-c1.json"), string(w))
		useFS := f
		if tc.wrap != nil {
			useFS = tc.wrap(f)
		}
		n, rerr := (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: g2RepoRow(cropWitnessJobRow(t, tc.rowURL, tc.rowRev), nil)}).ReconcileRekeyWitnesses(context.Background())
		require.NoError(t, rerr, tc.name)
		assert.Equal(t, tc.wantN, n, tc.name)
		got, _ := afero.ReadFile(f, filepath.Join(d, "CP-1.jpg"))
		assert.Equal(t, tc.wantImg, string(got), tc.name)
		if tc.wantW {
			mustStatOK(t, f, filepath.Join(d, ".crop-stage-c1.json"))
		} else {
			mustNotExist(t, f, filepath.Join(d, ".crop-stage-c1.json"))
		}
	}
}

type g2StubTeardownPhase struct {
	outcome  *RescrapeResult
	err      error
	teardown func()
}

func (s *g2StubTeardownPhase) CompleteRescrape(rescrapePhaseInputs, string, *resultstore.MovieResult, uint64, string, string, *resultstore.ProvenanceData) (*RescrapeResult, error) {
	return nil, nil
}
func (s *g2StubTeardownPhase) Rescrape(_ context.Context, inputs rescrapePhaseInputs, _ RescrapeCmd) (*RescrapeResult, error) {
	if inputs.onPosterTeardown != nil {
		inputs.onPosterTeardown(s.teardown)
	}
	return s.outcome, s.err
}

type actressRepoAlias = interface {
	Create(context.Context, *models.Actress) error
	FindByID(context.Context, uint) (*models.Actress, error)
	RenameNameFields(context.Context, uint, string, string, string) error
}

func seedNamedActress(t *testing.T, repo actressRepoAlias, firstName, lastName, japaneseName string) models.Actress {
	t.Helper()
	a := &models.Actress{FirstName: firstName, LastName: lastName, JapaneseName: japaneseName}
	require.NoError(t, repo.Create(context.Background(), a))
	require.NotZero(t, a.ID)
	return *a
}

func g1SeedActressJob(t *testing.T, jq *JobStore, movie *models.Movie) (*BatchJob, BatchJobInterface) {
	t.Helper()
	job := jq.CreateJobBatch([]string{"file1.mp4"})
	job.results.UpdateFileResult("file1.mp4", &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: "file1.mp4", MovieID: movie.ID}, Status: models.JobStatusCompleted, Movie: movie,
	})
	ej, ok := jq.GetBatchJob(job.ID.String())
	require.True(t, ok)
	return job, ej
}

func TestUpdateMovie_ActressRenamesAndErrors(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		withMovie, withActress bool
		wantDBName             string
	}{{true, true, "Yui-Edited"}, {true, false, "Yui"}, {false, true, "Yui"}} {
		db := newActressEditTestDB(t)
		repos := db.Repositories()
		cur := &models.Actress{DMMID: 12345, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}
		require.NoError(t, repos.ActressRepo.Create(ctx, cur))
		var mRepo database.MovieRepositoryInterface
		if tc.withMovie {
			mRepo = repos.MovieRepo
		}
		var opts []JobStoreOption
		if tc.withActress {
			opts = append(opts, WithActressRepo(repos.ActressRepo))
		}
		job, ej := g1SeedActressJob(t, NewJobStore(nil, nil, mRepo, "", nil, nil, opts...), &models.Movie{ID: "ABC-001", Actresses: []models.Actress{*cur}})
		ed := *cur
		ed.FirstName = "Yui-Edited"
		require.NoError(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Actresses: []models.Actress{ed}}))
		got, _ := repos.ActressRepo.FindByID(ctx, cur.ID)
		assert.Equal(t, tc.wantDBName, got.FirstName)
		if tc.withMovie && tc.withActress {
			res, _ := job.results.GetMovieResult("file1.mp4")
			assert.Equal(t, "Yui-Edited", res.Movie.Actresses[0].FirstName)
		}
	}

	db := newActressEditTestDB(t)
	repos := db.Repositories()
	_, ejNew := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: "ABC-001"})
	require.NoError(t, ejNew.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Actresses: []models.Actress{{FirstName: "Rookie", LastName: "Star", JapaneseName: "新人"}}}))
	found, err := repos.ActressRepo.FindByFirstNameLastName(ctx, "Rookie", "Star")
	require.NoError(t, err)
	assert.Equal(t, "Rookie", found.FirstName)

	for _, tc := range []struct {
		setup   func(*testing.T, *stubActressRepo)
		wantErr string
	}{
		{func(t *testing.T, r *stubActressRepo) {
			r.findByIDFn = func(_ context.Context, id uint) (*models.Actress, error) {
				assert.Equal(t, uint(1), id)
				return &models.Actress{ID: 1, FirstName: "Yui", JapaneseName: "波多野結衣"}, nil
			}
			r.renameNameFieldsFn = func(_ context.Context, id uint, f, l, j string) error {
				assert.Equal(t, []any{uint(1), "Yui-Edited", "", "波多野結衣"}, []any{id, f, l, j})
				return errors.New("boom")
			}
		}, "persist actress name edit"},
		{func(t *testing.T, r *stubActressRepo) {
			r.findByIDFn = func(_ context.Context, id uint) (*models.Actress, error) {
				assert.Equal(t, uint(1), id)
				return nil, errors.New("db unavailable")
			}
		}, "load actress for rename"},
	} {
		bad := &stubActressRepo{}
		tc.setup(t, bad)
		_, ej := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(bad)), &models.Movie{ID: "ABC-001", Actresses: []models.Actress{{ID: 1, FirstName: "Yui", JapaneseName: "波多野結衣"}}})
		require.ErrorContains(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Actresses: []models.Actress{{ID: 1, FirstName: "Yui-Edited", JapaneseName: "波多野結衣"}}}), tc.wantErr)
	}

	a1, a2 := seedNamedActress(t, repos.ActressRepo, "Yui", "Hatano", "波多野結衣"), seedNamedActress(t, repos.ActressRepo, "Rin", "", "rin")
	job, ej := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: "ABC-001", Title: "Old", Actresses: []models.Actress{a1, a2}})
	require.NoError(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "ABC-001", Title: "New", Actresses: []models.Actress{a1, a2}}))
	res, _ := job.results.GetMovieResult("file1.mp4")
	g1, _ := repos.ActressRepo.FindByID(ctx, a1.ID)
	g2, _ := repos.ActressRepo.FindByID(ctx, a2.ID)
	assert.True(t, res.Movie.Title == "New" && g1.UpdatedAt.Equal(a1.UpdatedAt) && g2.UpdatedAt.Equal(a2.UpdatedAt))

	const staleID uint = 999999
	job2, ej2 := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: "M-1", Actresses: []models.Actress{{ID: staleID, JapaneseName: "Y"}}})
	require.NoError(t, ej2.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "M-1", Actresses: []models.Actress{{ID: staleID, JapaneseName: "Y"}}}))
	res2, _ := job2.results.GetMovieResult("file1.mp4")
	dbGot, _ := repos.ActressRepo.FindByID(ctx, res2.Movie.Actresses[0].ID)
	assert.True(t, res2.Movie.Actresses[0].ID != staleID && res2.Movie.Actresses[0].ID != 0 && dbGot.JapaneseName == "Y")

	id := models.Actress{FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/t.jpg", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&id).Error)
	mv := models.Movie{ContentID: "THUMB-LEGACY", ID: "THUMB-LEGACY", Title: "T"}
	require.NoError(t, db.Create(&mv).Error)
	require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: id.ID, CreditedName: "Hatano Yui", OrderPinned: true}).Error)
	require.NoError(t, db.Model(&mv).Association("Actresses").Replace([]models.Actress{id}))
	_, ej3 := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo)), &models.Movie{ID: mv.ID, Title: "T", Actresses: []models.Actress{{ID: id.ID, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://old.test/t.jpg"}}})
	require.NoError(t, ej3.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: mv.ID, Title: "T", Actresses: []models.Actress{{ID: id.ID, FirstName: "Yui", LastName: "Hatano", ThumbURL: "https://new.test/t.jpg", ThumbEdited: true}}}))
	var stored models.Actress
	require.NoError(t, db.First(&stored, id.ID).Error)
	require.Equal(t, "https://new.test/t.jpg", stored.ThumbURL)

	jq := &JobStore{jobs: map[models.JobID]*BatchJob{}, actressRepo: repos.ActressRepo}
	assert.Same(t, repos.ActressRepo, jq.reconstructBatchJob(&models.Job{ID: "r1", Status: models.JobStatusCompleted, TotalFiles: 1}).deps.ActressRepo)
}

func TestApplyActressRenamesAndCastGuards(t *testing.T) {
	for _, existing := range []models.Actress{{FirstName: " First "}, {LastName: " Last "}, {JapaneseName: " 名前 "}} {
		for _, blank := range []string{"", " \t\n\u3000"} {
			for _, te := range []bool{false, true} {
				ex := existing
				ex.ID = 31
				repo := &stubActressRepo{
					findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
						assert.Equal(t, uint(31), id)
						return &ex, nil
					},
				}
				err := ApplyActressRenames(context.Background(), repo, []ActressRenamePlan{{ID: 31, FirstName: blank, LastName: blank, JapaneseName: blank, ThumbEdited: te, ThumbURL: "new"}})
				var inv *InvalidActressRenameError
				require.ErrorAs(t, fmt.Errorf("w: %w", err), &inv)
				require.Equal(t, uint(31), inv.ActressID)
			}
		}
	}

	for _, dmmID := range []int{0, 123} {
		db := newActressEditTestDB(t)
		actor := models.Actress{DMMID: dmmID, ThumbURL: "old"}
		require.NoError(t, db.Create(&actor).Error)
		for _, te := range []bool{false, true} {
			require.NoError(t, db.WithEditTx(t.Context(), func(u database.EditUnit) error {
				return ApplyActressRenames(t.Context(), u.Actresses, []ActressRenamePlan{{ID: actor.ID, ThumbEdited: te, ThumbURL: "new"}})
			}))
			got, _ := db.Repositories().ActressRepo.FindByID(t.Context(), actor.ID)
			if te {
				require.Equal(t, "new", got.ThumbURL)
			} else {
				require.True(t, got.ThumbURL == actor.ThumbURL && actor.UpdatedAt.Equal(got.UpdatedAt))
			}
		}
	}

	db := newActressEditTestDB(t)
	mv := &models.Movie{ContentID: "PR260-cg", ID: "PR260-cg", Title: "persisted"}
	require.NoError(t, db.Create(mv).Error)
	repo := database.NewMovieRepository(db)
	unit := database.EditUnit{Movies: repo}
	edit := &models.Movie{ContentID: mv.ContentID, Title: "uncommitted"}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, validateActressEdit(context.Background(), unit, edit, &ActressEditGuard{ExpectedCastVersion: "obsolete"}), &conflict)
	cur, _ := repo.FindByContentID(context.Background(), mv.ContentID)
	require.NoError(t, validateActressEdit(context.Background(), unit, edit, &ActressEditGuard{ExpectedCastVersion: models.ActressCastVersion(cur.Actresses)}))
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, validateActressEdit(cctx, unit, edit, &ActressEditGuard{ExpectedCastVersion: "obsolete"}), context.Canceled)
	fresh := &models.Movie{ID: "PR260-never", Title: "new"}
	require.NoError(t, validateActressEdit(context.Background(), unit, fresh, nil))
	require.NoError(t, validateActressEdit(context.Background(), unit, fresh, &ActressEditGuard{KnownPersisted: false}))
	require.ErrorAs(t, validateActressEdit(context.Background(), unit, fresh, &ActressEditGuard{KnownPersisted: true}), &conflict)
}

type execTransactor struct{ unit database.EditUnit }

func (x *execTransactor) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	return fn(x.unit)
}

func g1Committer(unit database.EditUnit) *EditCommitter {
	return NewEditCommitter(&execTransactor{unit: unit}, newKeyedMutexRegistry(), "JOB-C", newKeyedMutexRegistry())
}

func seedOneMovie(t *testing.T, s *JobStore, filePath, movieID string) *BatchJob {
	t.Helper()
	job := s.CreateJobBatch([]string{filePath})
	job.results.UpdateFileResult(filePath, &resultstore.MovieResult{
		FileMatchInfo: models.FileMatchInfo{Path: filePath, MovieID: movieID}, Status: models.JobStatusCompleted,
		Movie: &models.Movie{ID: movieID, Poster: models.PosterState{PosterURL: "orig.jpg"}},
	})
	job.Controller().SetJobStatus(models.JobStatusCompleted)
	return job
}

type g1StaleEnvelopeRepo struct {
	database.JobRepositoryInterface
	called bool
}

func (r *g1StaleEnvelopeRepo) CommitEnvelope(context.Context, *models.Job, uint64) (uint64, error) {
	r.called = true
	return 0, database.ErrStaleEnvelopeGeneration
}

type g1FailDeletePersist struct{ noopJobPersistence }

func (g1FailDeletePersist) DeleteJobFromDB(string) error {
	return errors.New("database deletion failed: forced")
}

type g1GatedPersist struct {
	inner    JobPersistencer
	armed    atomic.Bool
	enterUps chan<- struct{}
	release  <-chan struct{}
}

func (g *g1GatedPersist) PersistJob(j *BatchJob) error {
	if g.armed.Load() && g.enterUps != nil {
		close(g.enterUps)
		<-g.release
	}
	return g.inner.PersistJob(j)
}
func (g *g1GatedPersist) DeleteJobFromDB(id string) error { return g.inner.DeleteJobFromDB(id) }
func (g *g1GatedPersist) LoadJobs(ctx context.Context) ([]models.Job, error) {
	return g.inner.LoadJobs(ctx)
}
func (g *g1GatedPersist) UpsertJob(j *models.Job) error { return g.inner.UpsertJob(j) }

type g1RacingMarkTx struct{ store resultstore.Store }

func (tr g1RacingMarkTx) WithEditTx(_ context.Context, fn func(database.EditUnit) error) error {
	tr.store.MarkExcluded("/f/b.mp4")
	return fn(database.EditUnit{})
}

func TestEditCommitterPlansAndLegs(t *testing.T) {
	ctx := context.Background()
	var noPlan *EditCommitPlan
	assert.True(t, !noPlan.HasDBLegs() && !(&EditCommitPlan{}).HasDBLegs() && (&EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return nil, nil }}).HasDBLegs())
	c, pub := g1Committer(database.EditUnit{}), false
	require.NoError(t, c.Commit(ctx, nil))
	require.NoError(t, c.Commit(ctx, &EditCommitPlan{Publish: func() error { pub = true; return nil }}))
	assert.True(t, pub)
	require.ErrorContains(t, (*EditCommitter)(nil).Commit(ctx, &EditCommitPlan{UpsertMovie: &models.Movie{ID: "X"}}), "transaction seam")
	require.ErrorContains(t, NewEditCommitter(nil, nil, "", nil).Commit(ctx, &EditCommitPlan{UpsertMovie: &models.Movie{ID: "X"}}), "transaction seam")

	act := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			switch id {
			case 11:
				return nil, errors.New("io read")
			case 12:
				return nil, database.ErrNotFound
			case 13:
				return &models.Actress{ID: 13, FirstName: "same", LastName: "name"}, nil
			case 14:
				return &models.Actress{ID: 14, FirstName: "old", LastName: "name"}, nil
			case 21:
				return &models.Actress{ID: 21, FirstName: "same", LastName: "name", ThumbURL: "old"}, nil
			default:
				t.Fatalf("unexpected FindByID(%d)", id)
				return nil, nil
			}
		},
		renameNameFieldsFn: func(_ context.Context, id uint, f, l, j string) error {
			assert.Equal(t, []any{uint(14), "new", "name", ""}, []any{id, f, l, j})
			return errors.New("rename write")
		},
		renameIdentityFieldsFn: func(_ context.Context, id uint, f, l, j, th string) error {
			assert.Equal(t, []any{uint(21), "same", "name", "", "new"}, []any{id, f, l, j, th})
			return errors.New("thumb write")
		},
	}
	cA := g1Committer(database.EditUnit{Actresses: act})
	require.ErrorContains(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 11}}}), "load actress")
	require.ErrorContains(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 14, FirstName: "new", LastName: "name"}}}), "persist actress name edit")
	require.ErrorContains(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 21, FirstName: "same", LastName: "name", ThumbURL: "new", ThumbEdited: true}}}), "persist actress identity edit")
	require.NoError(t, cA.Commit(ctx, &EditCommitPlan{Renames: []ActressRenamePlan{{ID: 12}, {ID: 13, FirstName: "same", LastName: "name"}}}))

	ex4, ex5 := &models.Movie{ID: "M-4"}, &models.Movie{ID: "M-5"}
	movies := &stubMovieRepo{
		findByIDFn: func(_ context.Context, id string) (*models.Movie, error) {
			switch id {
			case "M-2":
				return nil, database.ErrNotFound
			case "M-3":
				return nil, errors.New("io read")
			case "M-4":
				return ex4, nil
			case "M-5":
				return ex5, nil
			default:
				t.Fatalf("unexpected FindByID(%s)", id)
				return nil, nil
			}
		},
		upsertFn: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
			switch m.ID {
			case "M-1":
				return nil, errors.New("db down")
			case "M-4":
				assert.Same(t, ex4, m)
				return nil, errors.New("db down")
			case "M-5":
				assert.Equal(t, &models.Movie{ID: "M-5", Title: "changed"}, m)
				return &models.Movie{ID: "M-5", Title: "changed"}, nil
			default:
				t.Fatalf("unexpected Upsert(%s)", m.ID)
				return nil, nil
			}
		},
	}
	cM := g1Committer(database.EditUnit{Movies: movies})
	require.ErrorContains(t, cM.Commit(ctx, &EditCommitPlan{UpsertMovie: &models.Movie{ID: "M-1"}}), "persist movie update")
	require.NoError(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-2", MutateMovie: func(m *models.Movie) { m.Title = "x" }}))
	require.ErrorContains(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-3", MutateMovie: func(*models.Movie) {}}), "find movie M-3")
	require.ErrorContains(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-4", MutateMovie: func(m *models.Movie) { m.Title = "x" }}), "persist mutated movie")
	require.NoError(t, cM.Commit(ctx, &EditCommitPlan{MutateMovieID: "M-5", MutateMovie: func(m *models.Movie) { m.Title = "changed" }}))
	assert.Equal(t, "changed", ex5.Title)

	require.ErrorContains(t, c.Commit(ctx, &EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return nil, errors.New("encode wedged") }}), "encode envelope")
	jobs := &hookJobRepo{
		upsertFn: func(_ context.Context, j *models.Job) error {
			assert.Equal(t, &models.Job{}, j)
			return errors.New("db down")
		},
	}
	require.ErrorContains(t, g1Committer(database.EditUnit{Jobs: jobs}).Commit(ctx, &EditCommitPlan{EnvelopeFn: func() (*models.Job, error) { return &models.Job{}, nil }}), "persist job envelope")

	staleRepo := &g1StaleEnvelopeRepo{}
	pub = false
	require.ErrorIs(t, NewEditCommitter(&execTransactor{unit: database.EditUnit{Jobs: staleRepo}}, newKeyedMutexRegistry(), "p6", nil).Commit(ctx, &EditCommitPlan{
		EnvelopeFn: func() (*models.Job, error) { return &models.Job{ID: "p6", Status: models.JobStatusRunning}, nil },
		Publish:    func() error { pub = true; return nil },
	}), database.ErrStaleEnvelopeGeneration)
	assert.True(t, staleRepo.called && !pub)

	for _, tc := range []struct {
		st      models.JobStatus
		phase   string
		wantErr bool
	}{
		{models.JobStatusPending, "", true}, {models.JobStatusRunning, string(JobPhaseScrape), true},
		{models.JobStatusRunning, "", true}, {models.JobStatusRunning, string(JobPhaseApply), false},
		{models.JobStatusCancelled, string(JobPhaseScrape), true}, {models.JobStatusCompleted, "", false},
		{models.JobStatusFailed, "", false}, {models.JobStatusCancelled, "", false},
	} {
		assert.Equal(t, tc.wantErr, editAdmissionError("J", tc.st, tc.phase) != nil)
	}

	db := newActressEditTestDB(t)
	repos := db.Repositories()
	missing := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			assert.Equal(t, uint(9), id)
			return nil, nil
		},
	}
	_, ej := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(missing)), &models.Movie{ID: "A-2", Actresses: []models.Actress{{ID: 9, FirstName: "G"}}})
	require.NoError(t, ej.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "A-2", Actresses: []models.Actress{{ID: 9, FirstName: "G2"}}}))

	bad := &stubActressRepo{
		findByIDFn: func(_ context.Context, id uint) (*models.Actress, error) {
			assert.Equal(t, uint(1), id)
			return &models.Actress{ID: 1, FirstName: "Y", LastName: "H", ThumbURL: "old"}, nil
		},
		renameIdentityFieldsFn: func(_ context.Context, id uint, f, l, j, th string) error {
			assert.Equal(t, []any{uint(1), "Y2", "H", "", "new"}, []any{id, f, l, j, th})
			return errors.New("boom")
		},
	}
	_, ej2 := g1SeedActressJob(t, NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(bad)), &models.Movie{ID: "A-1", Actresses: []models.Actress{{ID: 1, FirstName: "Y", LastName: "H", ThumbURL: "old"}}})
	require.ErrorContains(t, ej2.UpdateMovie(ctx, "file1.mp4", &models.Movie{ID: "A-1", Actresses: []models.Actress{{ID: 1, FirstName: "Y2", LastName: "H", ThumbURL: "new", ThumbEdited: true}}}), "persist actress identity edit")

	seeded := seedNamedActress(t, repos.ActressRepo, "Yui", "", "波多野結衣")
	store := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithActressRepo(repos.ActressRepo), WithEditTransactor(db))
	job := seedOneMovie(t, store, "/v/a.mp4", "RN-001")
	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(any) ([]byte, error) { return nil, errors.New("forced") }
	err := job.posterEditor.UpdateMovieFamily(ctx, "RN-001", "", &models.Movie{ID: "RN-001", Title: "X", Actresses: []models.Actress{{ID: seeded.ID, FirstName: "Yui-Ed", JapaneseName: "波多野結衣"}}}, FamilySaveOptions{})
	jobpersist.MarshalFn = orig
	require.Error(t, err)
	got, _ := repos.ActressRepo.FindByID(ctx, seeded.ID)
	assert.Equal(t, "Yui", got.FirstName)
}

func TestJobStorePersistLockingAndDelete(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryJobStore()
	job := seedOneMovie(t, store, "/v/a.mp4", "AAA-002")
	pe := job.posterEditor
	require.ErrorIs(t, pe.UpdatePosterCrop("NOPE", "c.jpg", nil, false), ErrMovieFamilyEmpty)
	require.ErrorIs(t, pe.UpdatePosterFromURL(ctx, "NOPE", "p.jpg", "c.jpg"), ErrMovieFamilyEmpty)
	require.ErrorIs(t, pe.UpdateMovieFamily(ctx, "NOPE", "", &models.Movie{ID: "NOPE"}, FamilySaveOptions{}), ErrMovieFamilyEmpty)

	inLock, relLock, done, urlDone := make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		done <- pe.WithMovieEditLock("AAA-002", func(m *LockedMovieOps) error {
			close(inLock)
			<-relLock
			return m.UpdateMovieFamily(ctx, &models.Movie{ID: "AAA-002", Title: "S", Poster: models.PosterState{PosterURL: "orig.jpg"}})
		})
	}()
	<-inLock
	go func() { urlDone <- pe.UpdatePosterFromURL(ctx, "AAA-002", "https://x/p.jpg", "https://x/c.jpg") }()
	g1BlockCheck(t, urlDone, 60*time.Millisecond)
	close(relLock)
	require.NoError(t, <-done)
	require.NoError(t, <-urlDone)
	res, _ := job.results.GetMovieResult("/v/a.mp4")
	assert.Equal(t, "https://x/p.jpg", res.Movie.Poster.PosterURL)

	db := newActressEditTestDB(t)
	repos := db.Repositories()
	stDB := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithEditTransactor(db))
	jE := seedOneMovie(t, stDB, "/v/a.mp4", "AAA-003")
	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(any) ([]byte, error) { return nil, errors.New("marshal fail") }
	require.ErrorContains(t, stDB.PersistJob(jE), "encode job")
	jobpersist.MarshalFn = orig

	jPar := stDB.CreateJobBatch([]string{"/v/a.mp4", "/v/b.mp4"})
	jPar.results.UpdateFileResult("/v/a.mp4", g1MR("/v/a.mp4", "A-1"))
	jPar.results.UpdateFileResult("/v/b.mp4", g1MR("/v/b.mp4", "B-1"))
	jPar.Controller().SetJobStatus(models.JobStatusCompleted)
	require.NoError(t, stDB.PersistJobByID(jPar.ID.String()))
	var wg sync.WaitGroup
	var errCnt atomic.Int32
	runP := func(id, title string) {
		defer wg.Done()
		if err := jPar.posterEditor.UpdateMovieFamily(ctx, id, "", &models.Movie{ID: id, Title: title}, FamilySaveOptions{}); err != nil {
			errCnt.Add(1)
		}
	}
	for range 8 {
		wg.Add(2)
		go runP("A-1", "a-edit")
		go runP("B-1", "b-edit")
	}
	wg.Wait()
	require.Zero(t, errCnt.Load())
	row, _ := repos.JobRepo.FindByID(ctx, jPar.ID.String())
	assert.True(t, row != nil && len(row.Results) > 0)
	assert.Contains(t, row.Results, "a-edit")
	assert.Contains(t, row.Results, "b-edit")

	jDel := seedOneMovie(t, stDB, "/v/a.mp4", "AAA-004")
	require.NoError(t, stDB.PersistJobByID(jDel.ID.String()))
	envRel := stDB.envLocks.Acquire(jDel.ID.String())
	pDone, dDone := make(chan error, 1), make(chan error, 1)
	go func() { pDone <- stDB.PersistJobByID(jDel.ID.String()) }()
	go func() { dDone <- stDB.DeleteJob(jDel.ID.String()) }()
	g1BlockCheck(t, pDone, 50*time.Millisecond)
	g1BlockCheck(t, dDone, 10*time.Millisecond)
	envRel()
	require.NoError(t, <-dDone)
	pErr := <-pDone
	rowD, errD := repos.JobRepo.FindByID(ctx, jDel.ID.String())
	require.True(t, (pErr == nil || errors.Is(pErr, ErrJobGone)) && rowD == nil && (errD == nil || database.IsNotFound(errD)))
	assert.ErrorIs(t, stDB.PersistJobByID(jDel.ID.String()), ErrJobGone)

	enterUps, relUps := make(chan struct{}), make(chan struct{})
	gated := &g1GatedPersist{inner: &dbJobPersistence{jobRepo: repos.JobRepo}, enterUps: enterUps, release: relUps}
	stG := NewJobStore(repos.JobRepo, nil, repos.MovieRepo, "", nil, nil, WithPersistence(gated))
	jG := seedOneMovie(t, stG, "/v/r5.mp4", "REC-005")
	gated.armed.Store(true)
	p2, d2 := make(chan error, 1), make(chan error, 1)
	go func() { p2 <- stG.PersistJobByID(jG.ID.String()) }()
	<-enterUps
	go func() { d2 <- stG.DeleteJob(jG.ID.String()) }()
	g1BlockCheck(t, d2, 60*time.Millisecond)
	close(relUps)
	require.True(t, <-p2 == nil && <-d2 == nil)
	r2, _ := repos.JobRepo.FindByID(ctx, jG.ID.String())
	require.Nil(t, r2)

	jDrain := seedOneMovie(t, store, "/v/a.mp4", "AAA-005")
	inEdit, finEdit, eDone, delDone := make(chan struct{}), make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		_, rel, err := store.AcquireEditAccess(jDrain.ID.String())
		if err != nil {
			eDone <- err
			return
		}
		defer rel()
		close(inEdit)
		<-finEdit
		eDone <- jDrain.posterEditor.UpdateMovieFamily(ctx, "AAA-005", "", &models.Movie{ID: "AAA-005", Title: "ed"}, FamilySaveOptions{})
	}()
	<-inEdit
	go func() { delDone <- store.DeleteJob(jDrain.ID.String()) }()
	g1BlockCheck(t, delDone, 60*time.Millisecond)
	close(finEdit)
	require.True(t, <-eDone == nil && <-delDone == nil)
	_, ok := store.GetJob(jDrain.ID.String())
	assert.False(t, ok)

	jRun := seedOneMovie(t, store, "/v/r2.mp4", "REC-002")
	jRun.Controller().SetJobStatus(models.JobStatusRunning)
	hold, err := jRun.admission.AdmitShared()
	require.NoError(t, err)
	defer hold()
	fastDone := make(chan error, 1)
	go func() { fastDone <- store.DeleteJob(jRun.ID.String()) }()
	require.ErrorContains(t, <-fastDone, "cannot delete running job")

	stFail := NewJobStore(nil, nil, repos.MovieRepo, "", nil, nil)
	stFail.persistence = g1FailDeletePersist{}
	jFail := seedOneMovie(t, stFail, "/v/a.mp4", "AAA-006")
	require.ErrorContains(t, stFail.DeleteJob(jFail.ID.String()), "database deletion failed")
	ej, rel, err := stFail.AcquireEditAccess(jFail.ID.String())
	require.NoError(t, err)
	defer rel()
	require.NoError(t, ej.UpdateMovieFamily(ctx, "AAA-006", "", &models.Movie{ID: "AAA-006", Title: "ok"}, FamilySaveOptions{}))
}

func TestExcludeFamilyAndAllExcludedTerminal(t *testing.T) {
	ctx := context.Background()
	job := newBatchJob([]string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(job.results, "/f/a.mp4", "r1", "EJ-1", "")
	seedFamilyResult(job.results, "/f/b.mp4", "r2", "EJ-1", "")
	require.NoError(t, job.ExcludeMovieFamily(ctx, "EJ-1"))
	assert.True(t, job.results.IsAllExcluded())
	require.NoError(t, job.WithMovieEditLock("EJ-1", func(m *LockedMovieOps) error { assert.Equal(t, "EJ-1", m.MovieID()); return nil }))

	mkEx := func(env *posterEditEnv) (resultstore.Store, *JobLifecycle, *LockedMovieOps) {
		s := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(s, "/f/a.mp4", "r", "FC", "")
		lc := &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})}
		env.lifecycle = lc
		pe := NewPosterEditor(s, nil)
		pe.attachEnv(env)
		return s, lc, &LockedMovieOps{pe: pe, movieID: "FC"}
	}
	_, lc1, m1 := mkEx(&posterEditEnv{persistFn: func() error { return nil }})
	require.NoError(t, m1.ExcludeFamily(ctx))
	assert.Equal(t, models.JobStatusCancelled, lc1.GetJobStatus())

	s2 := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	seedFamilyResult(s2, "/f/a.mp4", "ra", "FAM-A", "")
	seedFamilyResult(s2, "/f/b.mp4", "rb", "FAM-B", "")
	var capEx map[string]bool
	pe2 := NewPosterEditor(s2, nil)
	pe2.attachEnv(&posterEditEnv{
		committer: NewEditCommitter(g1RacingMarkTx{store: s2}, newKeyedMutexRegistry(), "JX", newKeyedMutexRegistry()),
		envelope: func(_ map[string]*resultstore.MovieResult, _ map[string]*resultstore.ProvenanceData, ex map[string]bool) (*models.Job, error) {
			capEx = ex
			return nil, nil
		},
		lifecycle: &JobLifecycle{Status: models.JobStatusRunning, done: make(chan struct{})},
	})
	require.NoError(t, (&LockedMovieOps{pe: pe2, movieID: "FAM-A"}).ExcludeFamily(ctx))
	assert.True(t, capEx["/f/a.mp4"] && capEx["/f/b.mp4"])

	nilEnv := func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return nil, nil
	}
	_, lc3, m3 := mkEx(&posterEditEnv{committer: NewEditCommitter(&okTransactor{}, newKeyedMutexRegistry(), "JM", newKeyedMutexRegistry()), envelope: nilEnv})
	require.NoError(t, m3.ExcludeFamily(ctx))
	assert.True(t, lc3.GetJobStatus() == models.JobStatusCancelled && lc3.CompletedAt != nil)
	<-lc3.Done()

	_, lc4, m4 := mkEx(&posterEditEnv{committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JT", newKeyedMutexRegistry()), envelope: nilEnv})
	require.ErrorContains(t, m4.ExcludeFamily(ctx), "tx wedged")
	assert.Equal(t, models.JobStatusRunning, lc4.GetJobStatus())

	var persisted *models.Job
	jobs := &hookJobRepo{
		upsertFn: func(_ context.Context, j *models.Job) error {
			persisted = j
			return nil
		},
	}
	var liveAtEncode models.JobStatus
	var lc5 *JobLifecycle
	_, lc5, m5 := mkEx(&posterEditEnv{
		committer: NewEditCommitter(&execTransactor{unit: database.EditUnit{Jobs: jobs}}, newKeyedMutexRegistry(), "JCC", newKeyedMutexRegistry()),
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			liveAtEncode = lc5.GetJobStatus()
			return &models.Job{Status: liveAtEncode}, nil
		},
	})
	require.NoError(t, m5.ExcludeFamily(ctx))
	assert.True(t, persisted != nil && persisted.Status == models.JobStatusCancelled && liveAtEncode == models.JobStatusRunning && lc5.GetJobStatus() == models.JobStatusCancelled)

	mkP := func(st models.JobStatus, fps ...string) (*JobLifecycle, resultstore.Store) {
		s := resultstore.New(1, []string{"/f/a.mp4"})
		for _, fp := range fps {
			seedFamilyResult(s, fp, "r-"+fp, "PM", "")
		}
		return &JobLifecycle{Status: st, done: make(chan struct{})}, s
	}
	ex := map[string]bool{"/f/a.mp4": true}
	l0, t0 := mkP(models.JobStatusRunning)
	l1, t1 := mkP(models.JobStatusRunning, "/f/a.mp4")
	l2, t2 := mkP(models.JobStatusPending, "/f/a.mp4")
	l3, t3 := mkP(models.JobStatusRunning, "/f/a.mp4", "/f/b.mp4")
	l4, t4 := mkP(models.JobStatusCompleted, "/f/a.mp4")
	assert.False(t, allExcludedTerminal(l0, ex, t0) || allExcludedTerminal(l3, ex, t3) || allExcludedTerminal(l4, ex, t4) || allExcludedTerminal(nil, ex, t1))
	assert.True(t, allExcludedTerminal(l1, ex, t1) && allExcludedTerminal(l2, ex, t2))
}

type lockerFunc func(keys []string) func()

func (f lockerFunc) AcquireMany(keys []string) func() { return f(keys) }

func overrideFixture() (*models.Movie, *resultstore.ProvenanceData) {
	dmmDate := time.Date(2021, 6, 1, 0, 0, 0, 0, time.UTC)
	prov := &resultstore.ProvenanceData{
		FieldSources:   map[string]string{"maker": "r18dev", "actresses": "r18dev"},
		ActressSources: map[string]string{"name:yuihatano": "r18dev"},
		ScraperResults: []*models.ScraperResult{
			{Source: "r18dev", Title: "R18 Title", Maker: "R18 Maker", Genres: []string{"HD"}, ScreenshotURL: []string{"r18-shot"}, Actresses: []models.ActressInfo{{FirstName: "R18", LastName: "Actress"}}},
			{
				Source: "dmm", ID: "dmm-id", ContentID: "dmm-content-id", Title: "DMM Title", OriginalTitle: "DMM Original Title",
				Description: "DMM Description", Maker: "DMM Studio", Label: "DMM Label", Series: "DMM Series", Director: "DMM Director",
				ReleaseDate: &dmmDate, Runtime: 120, Genres: []string{"Drama", "Romance"}, ScreenshotURL: []string{"dmm-shot-1", "dmm-shot-2"},
				Actresses: []models.ActressInfo{{DMMID: 555, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣"}},
				Rating:    &models.Rating{Score: 8.5, Votes: 42}, PosterURL: "dmm-poster-url", CoverURL: "dmm-cover-url", TrailerURL: "dmm-trailer-url", ShouldCropPoster: true,
			},
			{Source: "javlibrary", Title: "JavLibrary Title"},
		},
	}
	return &models.Movie{ID: "orig-id", Title: "Orig Title", DisplayTitle: "Orig Title", Maker: "Orig Maker", Actresses: []models.Actress{{FirstName: "Orig"}}}, prov
}

func g1SeedPair(t *testing.T, fs afero.Fs, dir, id string) {
	t.Helper()
	mustWriteFile(t, fs, dir+"/"+id+"-full.jpg", "old-full")
	mustWriteFile(t, fs, dir+"/"+id+".jpg", "old-crop")
}

func TestApplyFieldOverrideCoreAndEdges(t *testing.T) {
	mvAll, provAll := overrideFixture()
	dmmAll := findScraperResult(provAll.ScraperResults, "dmm")
	for _, key := range supportedFieldOverrideKeys {
		require.NoError(t, applyFieldOverride(mvAll, provAll, key, "dmm"))
		assert.Equal(t, "dmm", provAll.FieldSources[key])
	}
	assert.True(t, mvAll.ID == dmmAll.ID && mvAll.ContentID == dmmAll.ContentID && mvAll.Title == dmmAll.Title && mvAll.DisplayTitle == dmmAll.Title &&
		mvAll.OriginalTitle == dmmAll.OriginalTitle && mvAll.Description == dmmAll.Description && mvAll.Director == dmmAll.Director &&
		mvAll.Maker == dmmAll.Maker && mvAll.Label == dmmAll.Label && mvAll.Series == dmmAll.Series && mvAll.Runtime == dmmAll.Runtime &&
		mvAll.ReleaseYear == dmmAll.ReleaseDate.Year() && mvAll.RatingScore == dmmAll.Rating.Score && mvAll.RatingVotes == dmmAll.Rating.Votes &&
		provAll.ActressSources["dmmid:555"] == "dmm" && len(mvAll.Genres) == 2 && len(mvAll.Screenshots) == 2 &&
		mvAll.Poster.PosterURL == dmmAll.PosterURL && mvAll.Poster.CoverURL == dmmAll.CoverURL && mvAll.TrailerURL == dmmAll.TrailerURL && mvAll.Poster.ShouldCropPoster)

	mv, prov := overrideFixture()
	mv.Poster.PosterURL, mv.Poster.CoverURL, mv.Poster.CroppedPosterURL = "", "old-cover", "old-crop"
	require.NoError(t, applyFieldOverride(mv, prov, "cover_url", "dmm"))
	assert.Empty(t, mv.Poster.CroppedPosterURL)
	recRes := &resultstore.MovieResult{ErrorCode: downloader.PosterRecropRequiredCode, Error: RecropRefusalPrefix + " stale"}
	clearPosterRecrop(recRes)
	assert.True(t, recRes.ErrorCode == "" && recRes.Error == "")
	require.ErrorContains(t, applyFieldOverride(mv, prov, "bogus", "dmm"), "unsupported field")
	require.Error(t, applyFieldOverride(&models.Movie{}, nil, "maker", "dmm"))
	require.ErrorContains(t, applyFieldOverride(nil, &resultstore.ProvenanceData{ScraperResults: prov.ScraperResults}, "maker", "dmm"), "nil movie")
	fieldOverrideKeys["__test_no_case__"] = struct{}{}
	err := applyFieldOverride(mv, prov, "__test_no_case__", "dmm")
	delete(fieldOverrideKeys, "__test_no_case__")
	require.ErrorContains(t, err, "unhandled field")

	dmm := findScraperResult(prov.ScraperResults, "dmm")
	mv.ReleaseYear, dmm.ReleaseDate, dmm.Rating, dmm.Actresses, dmm.Genres = 1999, nil, nil, nil, nil
	for _, k := range []string{"release_date", "rating_score", "rating_votes", "actresses", "genres"} {
		require.NoError(t, applyFieldOverride(mv, prov, k, "dmm"))
	}
	assert.True(t, mv.ReleaseYear == 0 && mv.RatingScore == 0 && mv.RatingVotes == 0 && mv.Actresses == nil && prov.ActressSources == nil && mv.Genres == nil)
	pEmpty := &resultstore.ProvenanceData{}
	rebuildActressSources(pEmpty, []models.Actress{{}}, "dmm")
	assert.Nil(t, pEmpty.ActressSources)

	tr := resultstore.New(1, []string{"test.mp4"})
	je := &BatchJob{results: tr, posterEditor: NewPosterEditor(tr, nil)}
	_, _, err = je.ApplyFieldOverride(context.Background(), "nope", "maker", "dmm")
	require.ErrorContains(t, err, "not found")
	mv2, prov2 := overrideFixture()
	tr.UpdateFileResult("test.mp4", &resultstore.MovieResult{ResultID: "r1", FileMatchInfo: models.FileMatchInfo{Path: "test.mp4"}, Movie: mv2, Status: models.JobStatusCompleted})
	tr.SetProvenance("test.mp4", prov2)
	_, _, err = je.ApplyFieldOverride(context.Background(), "r1", "maker", "nonexistent")
	require.ErrorContains(t, err, "did not contribute")
	repo := &stubMovieRepo{
		upsertFn: func(context.Context, *models.Movie) (*models.Movie, error) { return nil, errors.New("db down") },
	}
	trNoProv := resultstore.New(1, []string{"test.mp4"})
	trNoProv.UpdateFileResult("test.mp4", &resultstore.MovieResult{ResultID: "r1", FileMatchInfo: models.FileMatchInfo{Path: "test.mp4"}, Movie: mv2, Status: models.JobStatusCompleted})
	_, _, err = (&BatchJob{results: trNoProv, posterEditor: NewPosterEditor(trNoProv, repo)}).ApplyFieldOverride(context.Background(), "r1", "maker", "scraper")
	require.ErrorContains(t, err, "persist field override")

	st := resultstore.New(1, []string{"/f/a.mp4"})
	mv3, prov3 := overrideFixture()
	mv3.ID, mv3.ContentID = "FO-9", "fo-9-content"
	st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-cid", Status: models.JobStatusCompleted, Movie: mv3, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "FO-9"}})
	st.SetProvenance("/f/a.mp4", prov3)
	pe := NewPosterEditor(st, nil)
	hold := pe.lockRegistry().Acquire("cid:fo-9-content")
	done := make(chan error, 1)
	go func() {
		_, _, err := pe.ApplyFieldOverride(context.Background(), "res-cid", "FO-9", "maker", "dmm")
		done <- err
	}()
	g1BlockCheck(t, done, 60*time.Millisecond)
	hold()
	require.NoError(t, <-done)

	for range 20 {
		m2, p2 := overrideFixture()
		tr2 := resultstore.New(1, []string{"test.mp4"})
		tr2.UpdateFileResult("test.mp4", &resultstore.MovieResult{ResultID: "r1", FileMatchInfo: models.FileMatchInfo{Path: "test.mp4", MovieID: m2.ID}, Movie: m2, Status: models.JobStatusCompleted})
		tr2.SetProvenance("test.mp4", p2)
		j := &BatchJob{results: tr2, posterEditor: NewPosterEditor(tr2, nil)}
		var wg sync.WaitGroup
		ready, errs := make(chan struct{}), make([]error, 2)
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-ready
			_, _, errs[0] = j.ApplyFieldOverride(context.Background(), "r1", "maker", "dmm")
		}()
		go func() {
			defer wg.Done()
			<-ready
			_, _, errs[1] = j.ApplyFieldOverride(context.Background(), "r1", "title", "r18dev")
		}()
		close(ready)
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		fin, _, _ := tr2.GetFileResultByResultID("r1")
		assert.True(t, fin.Movie.Maker == "DMM Studio" && fin.Movie.Title == "R18 Title")
	}
}

func TestApplyFieldOverridePosterEvictionGuards(t *testing.T) {
	ctx := context.Background()
	mkOv := func(id, fmiID string) resultstore.Store {
		st := resultstore.New(1, []string{"/f/ov.mp4"})
		st.UpdateFileResult("/f/ov.mp4", &resultstore.MovieResult{ResultID: "r", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: id, Poster: models.PosterState{PosterURL: "old", CroppedPosterURL: "c"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/ov.mp4", MovieID: fmiID}})
		st.SetProvenance("/f/ov.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}, ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "new"}}})
		return st
	}

	fs := afero.NewMemMapFs()
	pe1 := newEditorForStore(mkOv("../evil", "OV-U"))
	pe1.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "J-OV"})
	out, _, err := pe1.ApplyFieldOverride(ctx, "r", "OV-U", "poster_url", "dmm")
	require.NoError(t, err)
	assert.Empty(t, out.Movie.Poster.CroppedPosterURL)
	mustNotExist(t, fs, "/tmp/posters/J-OV")

	base, dir := afero.NewMemMapFs(), "/tmp/posters/J-OV"
	g1SeedPair(t, base, dir, "OV-6")
	st2 := mkOv("OV-6", "OV-6")
	pe2 := newEditorForStore(st2)
	pe2.attachEnv(&posterEditEnv{fs: newCreateWedgeFS(base, ".evict-"), tempDir: "/tmp", jobID: "J-OV"})
	_, _, err = pe2.ApplyFieldOverride(ctx, "r", "OV-6", "poster_url", "dmm")
	require.ErrorContains(t, err, "stale poster eviction witness")
	got, _ := st2.GetMovieResult("/f/ov.mp4")
	assert.Equal(t, "old", got.Movie.Poster.PosterURL)
	mustStatOK(t, base, dir+"/OV-6.jpg")

	g1SeedPair(t, base, dir, "OV-7")
	txErr := errors.New("tx wedged")
	pe3 := newEditorForStore(mkOv("OV-7", "OV-7"))
	pe3.attachEnv(&posterEditEnv{
		fs: base, tempDir: "/tmp", jobID: "J-OV",
		committer: NewEditCommitter(failTransactor{err: txErr}, newKeyedMutexRegistry(), "J-OV", newKeyedMutexRegistry()),
		envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
			return &models.Job{}, nil
		},
	})
	_, _, err = pe3.ApplyFieldOverride(ctx, "r", "OV-7", "poster_url", "dmm")
	require.ErrorIs(t, err, txErr)
	mustStatOK(t, base, dir+"/OV-7.jpg")
	m, _ := afero.Glob(base, dir+"/.evict-*.json")
	assert.Empty(t, m)

	for _, legacy := range []bool{false, true} {
		fsS, id, dirS := afero.NewMemMapFs(), "SIB-1", "/tmp/posters/J-SIB"
		g1SeedPair(t, fsS, dirS, id)
		st := resultstore.New(3, []string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4"})
		for _, rec := range []struct{ fp, rid, mid string }{{"/f/a.mp4", "ra", id}, {"/f/b.mp4", "rb", id}, {"/f/c.mp4", "rc", "OTHER"}} {
			mID := rec.mid
			if legacy && rec.mid == id {
				mID = ""
			}
			st.UpdateFileResult(rec.fp, &resultstore.MovieResult{ResultID: rec.rid, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: mID, Poster: models.PosterState{PosterURL: "old", CroppedPosterURL: "v1"}}, FileMatchInfo: models.FileMatchInfo{Path: rec.fp, MovieID: rec.mid}})
			st.SetProvenance(rec.fp, &resultstore.ProvenanceData{ScraperResults: []*models.ScraperResult{{Source: "dmm", PosterURL: "new"}}})
		}
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: fsS, tempDir: "/tmp", jobID: "J-SIB"})
		out1, _, err := pe.ApplyFieldOverride(ctx, "ra", id, "poster_url", "dmm")
		require.NoError(t, err)
		assert.Empty(t, out1.Movie.Poster.CroppedPosterURL)
		mustStatOK(t, fsS, dirS+"/"+id+".jpg")
		out2, _, err := pe.ApplyFieldOverride(ctx, "rb", id, "poster_url", "dmm")
		require.NoError(t, err)
		assert.Empty(t, out2.Movie.Poster.CroppedPosterURL)
		mustNotExist(t, fsS, dirS+"/"+id+".jpg")
		mustNotExist(t, fsS, dirS+"/"+id+"-full.jpg")
	}
}

func TestDisplayTitleRenderingAndMovieFamily(t *testing.T) {
	for _, withRepo := range []bool{false, true} {
		st := resultstore.New(1, []string{"s.mp4"})
		seedFamilyResult(st, "s.mp4", "tr", "TITLE-005", "title005")
		var repo database.MovieRepositoryInterface
		if withRepo {
			repo = database.NewMovieRepository(newActressEditTestDB(t))
		}
		mv := &models.Movie{ID: "TITLE-005", ContentID: "title005", Title: "After", DisplayTitle: "Stale"}
		_, _, err := NewPosterEditor(st, repo).UpdateMovieFamilyWithEcho(t.Context(), mv.ID, "tr", mv, FamilySaveOptions{
			RenderDisplayTitle: func(_ context.Context, l *models.Movie) string { return l.ID + " " + l.Title },
		})
		require.NoError(t, err)
		pub, _, _ := st.GetFileResultByResultID("tr")
		require.Equal(t, "TITLE-005 After", pub.Movie.DisplayTitle)
		if withRepo {
			stored, _ := repo.FindByID(t.Context(), mv.ID)
			require.Equal(t, pub.Movie.DisplayTitle, stored.DisplayTitle)
		}
	}

	for _, failEnv := range []bool{false, true} {
		db := newActressEditTestDB(t)
		repo := database.NewMovieRepository(db)
		canon := models.Actress{FirstName: "Canonical", Verified: true, Origin: "user"}
		require.NoError(t, db.Create(&canon).Error)
		orig, err := repo.Upsert(t.Context(), &models.Movie{ID: "TITLE-006", Title: "Before", DisplayTitle: "Before d", Actresses: []models.Actress{canon}})
		require.NoError(t, err)
		require.NoError(t, database.NewMovieCreditRepository(db).UpdateOverride(t.Context(), orig.Credits[0].ID, "Chosen", true))
		cand := orig.Clone()
		cand.Title, cand.Credits = "After", nil
		pub, envErr := false, errors.New("env fail")
		err = NewEditCommitter(db, nil, "", nil).Commit(t.Context(), &EditCommitPlan{
			UpsertMovie: cand,
			RenderDisplayTitle: func(_ context.Context, l *models.Movie) string {
				return l.Credits[0].RenderName(true, "Canonical") + " - " + l.Title
			},
			EnvelopeFn: func() (*models.Job, error) {
				require.Equal(t, "Chosen - After", cand.DisplayTitle)
				if failEnv {
					return nil, envErr
				}
				return nil, nil
			},
			Publish: func() error { pub = true; return nil },
		})
		stored, _ := repo.FindByID(t.Context(), orig.ID)
		if failEnv {
			require.ErrorIs(t, err, envErr)
			require.True(t, !pub && stored.DisplayTitle == orig.DisplayTitle)
		} else {
			require.NoError(t, err)
			require.True(t, pub && stored.DisplayTitle == cand.DisplayTitle)
		}
	}

	require.Nil(t, (*movieFamily)(nil).Snapshot("A"))
	require.Nil(t, newMovieFamily(nil, nil, nil, "", "").Snapshot("A"))
	fi := newFamilyIdentity()
	fi.addKey("  ")
	fi.addResult(nil)
	assert.Empty(t, fi.keys)

	st := resultstore.New(1, []string{"/f/a.mp4"})
	st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "r1", Status: models.JobStatusRunning, Movie: &models.Movie{ID: "CANON-1", ContentID: "storedcid"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ALIAS-1"}})
	var locked, probed []string
	fam := &movieFamily{store: st, locker: lockerFunc(func(ks []string) func() { locked = append([]string(nil), ks...); return func() {} }), promoteWitness: func(id string) bool { probed = append(probed, id); return false }}
	require.NoError(t, fam.WithWriteback("/f/a.mp4", &models.Movie{ID: "NEW-1", ContentID: "newcid"}, []string{"cid:extracid", "EXTRA-1"}, func() error { return nil }))
	assert.ElementsMatch(t, []string{"ALIAS-1", "CANON-1", "cid:storedcid", "NEW-1", "cid:newcid", "cid:extracid", "EXTRA-1"}, locked)
	assert.ElementsMatch(t, []string{"ALIAS-1", "CANON-1", "NEW-1", "EXTRA-1"}, probed)

	famNil := newMovieFamily(nil, lockerFunc(func(ks []string) func() { locked = ks; return func() {} }), nil, "", "")
	require.NoError(t, famNil.WithIDs([]string{"cid:abc", "MV-1"}, nil, false, func() error { return nil }))
	assert.ElementsMatch(t, []string{"cid:abc", "MV-1"}, locked)
	require.NoError(t, famNil.WithWriteback("", nil, []string{"  ", "MV-2"}, func() error { return nil }))
	_, err := (*movieFamily)(nil).CommitRescrape("/f/a.mp4", nil, 0, nil, nil, nil)
	require.ErrorContains(t, err, "store not configured")
	_, err = famNil.CommitRescrape("/f/a.mp4", nil, 0, nil, nil, nil)
	require.ErrorContains(t, err, "store not configured")
}

type g1MultipartDLWorkflow struct {
	stubApplyWorkflow
	dl      *downloader.Downloader
	mu      sync.Mutex
	results []*workflow.ApplyResult
}

func (w *g1MultipartDLWorkflow) Apply(ctx context.Context, cmd workflow.ApplyCmd) (*workflow.ApplyResult, error) {
	out, err := w.dl.Download(ctx, downloader.DownloadCmd{
		Movie: cmd.Movie, DestDir: cmd.DestPath,
		Multipart:              &downloader.MultipartInfo{IsMultiPart: cmd.Match.IsMultiPart, PartNumber: cmd.Match.PartNumber, PartSuffix: cmd.Match.PartSuffix},
		OverwriteExistingMedia: cmd.OverwriteExistingMedia, Dedup: cmd.Dedup,
	})
	if err != nil && out == nil {
		return nil, err
	}
	res := &workflow.ApplyResult{Movie: cmd.Movie}
	if out != nil {
		res.DownloadPaths = out.CreatedPaths
	}
	w.mu.Lock()
	w.results = append(w.results, res)
	w.mu.Unlock()
	return res, err
}

func TestApplyPhase_MultipartSharedMediaDownloadsOnce(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 600, 400)), &jpeg.Options{Quality: 90}))
	for _, tc := range []struct {
		name  string
		cfg   func(*downloader.Config)
		movie func(string) *models.Movie
		path  string
		body  []byte
	}{
		{"trailer", func(c *downloader.Config) { c.DownloadTrailer, c.TrailerFormat = true, "<ID>-trailer.mp4" }, func(u string) *models.Movie { return &models.Movie{ID: "TEST-015", TrailerURL: u} }, "/output/TEST-015-trailer.mp4", []byte("trailer")},
		{"cover", func(c *downloader.Config) { c.DownloadCover, c.FanartFormat = true, "<ID>-fanart.jpg" }, func(u string) *models.Movie {
			return &models.Movie{ID: "TEST-015", Poster: models.PosterState{CoverURL: u}}
		}, "/output/TEST-015-fanart.jpg", []byte("cover")},
		{"poster", func(c *downloader.Config) { c.DownloadPoster, c.PosterFormat = true, "<ID>-poster.jpg" }, func(u string) *models.Movie {
			return &models.Movie{ID: "TEST-015", Poster: models.PosterState{PosterURL: u}}
		}, "/output/TEST-015-poster.jpg", []byte("poster")},
		{"cropped", func(c *downloader.Config) { c.DownloadPoster, c.PosterFormat = true, "<ID>-poster.jpg" }, func(u string) *models.Movie {
			return &models.Movie{ID: "TEST-015", Poster: models.PosterState{CoverURL: u, ShouldCropPoster: true}}
		}, "/output/TEST-015-poster.jpg", buf.Bytes()},
	} {
		var reqs atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reqs.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write(tc.body)
		}))
		fs := afero.NewMemMapFs()
		cfg := &downloader.Config{MediaFormatConfig: organizer.MediaFormatConfig{ScreenshotFolder: "extrafanart", ActressFolder: "actors"}}
		tc.cfg(cfg)
		wf := &g1MultipartDLWorkflow{dl: downloader.NewDownloader(srv.Client(), fs, cfg, nil)}
		in := makeApplyInputs(wf)
		in.Concurrency.MaxWorkers = 2
		for i, suf := range []string{"-pt1", "-pt2"} {
			p := "/source/TEST-015" + suf + ".mp4"
			in.Results[p] = &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: "TEST-015", IsMultiPart: true, PartNumber: i + 1, PartSuffix: suf}, Status: models.JobStatusCompleted, Movie: tc.movie(srv.URL + "/m")}
		}
		NewApplyPhase().Run(context.Background(), in, ApplyPhaseConfig{Destination: "/output", Download: true, OverwriteExistingMedia: true, OrganizeOptions: workflow.OrganizeOptions{Skip: true}})
		srv.Close()
		require.Len(t, wf.results, 2)
		assert.Equal(t, 1, len(wf.results[0].DownloadPaths)+len(wf.results[1].DownloadPaths))
		assert.Equal(t, int32(1), reqs.Load())
		got, err := afero.ReadFile(fs, tc.path)
		require.NoError(t, err)
		assert.NotEmpty(t, got)
	}
}
