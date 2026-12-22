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
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/models"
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
	t.Helper()
	p, err := json.Marshal(map[string]*resultstore.MovieResult{
		"/f/x.mp4": {ResultID: "res-arb", Revision: rev, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: id}, FileMatchInfo: models.FileMatchInfo{Path: "/f/x.mp4", MovieID: id}},
	})
	require.NoError(t, err)
	return &models.Job{Results: string(p)}
}

func cropWitnessJobRow(t *testing.T, posterURL string, rev uint64) *models.Job {
	t.Helper()
	p, err := json.Marshal(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-c1", Revision: rev, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CP-1", Poster: models.PosterState{CroppedPosterURL: posterURL}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "CP-1"}},
	})
	require.NoError(t, err)
	return &models.Job{Results: string(p)}
}

type g2FailAtomicUpdater struct {
	resultstore.Store
	err error
}

func (f *g2FailAtomicUpdater) UpdateFileResult(string, *resultstore.MovieResult) {}
func (f *g2FailAtomicUpdater) UpsertFileResultWithProvenance(string, *resultstore.MovieResult, *resultstore.ProvenanceData) {
}
func (f *g2FailAtomicUpdater) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if f.Store == nil {
		return nil, errors.New("not found")
	}
	return f.Store.GetMovieResult(fp)
}
func (f *g2FailAtomicUpdater) SetProvenance(string, *resultstore.ProvenanceData) {}
func (f *g2FailAtomicUpdater) UpdateMovie(string, *models.Movie) error           { return nil }
func (f *g2FailAtomicUpdater) MarkExcluded(string)                               {}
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
