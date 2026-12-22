package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func witnessFixture(t *testing.T) (afero.Fs, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	return fs, dir
}

func witnessJobRowRev(t *testing.T, movieID string, rev uint64) *models.Job {
	t.Helper()
	p, err := json.Marshal(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-1", Revision: rev, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: movieID}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: movieID}},
	})
	require.NoError(t, err)
	return &models.Job{Results: string(p)}
}

func witnessJobRowPosterRev(t *testing.T, posterURL string, rev uint64) *models.Job {
	t.Helper()
	p, err := json.Marshal(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-1", Revision: rev, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PI-1", Poster: models.PosterState{PosterURL: posterURL}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PI-1"}},
	})
	require.NoError(t, err)
	return &models.Job{Results: string(p)}
}

func g2JSON(v any) string { b, _ := json.Marshal(v); return string(b) }

func g2CorruptRow(t *testing.T, jobID string) *models.Job {
	t.Helper()
	j, err := jobpersist.Encode(jobpersist.Snapshot{ID: jobID, Status: models.JobStatusCompleted, Files: []string{"/f/a.mp4"}})
	require.NoError(t, err)
	j.Results = `{"domain": {"/f/a.mp4": {`
	return j
}

func g2EvictRow(t *testing.T, id, url string) *models.Job {
	t.Helper()
	p, err := json.Marshal(map[string]*resultstore.MovieResult{
		"/f/ev.mp4": {ResultID: "res-ev", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: id, Poster: models.PosterState{PosterURL: url}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/ev.mp4", MovieID: id}},
	})
	require.NoError(t, err)
	return &models.Job{Results: string(p)}
}

func TestReconcileRekeyWitnesses_Matrix(t *testing.T) {
	ctx := context.Background()
	n0, _ := (&TempDirCleaner{}).ReconcileRekeyWitnesses(ctx)
	assert.Equal(t, 0, n0)
	n1, _ := (&TempDirCleaner{fs: afero.NewMemMapFs()}).ReconcileRekeyWitnesses(ctx)
	assert.Equal(t, 0, n1)

	sibRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-a", Revision: 0, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "abc-123"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "abc-123"}},
		"/f/b.mp4": {ResultID: "res-b", Revision: 5, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-123"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "ABC-123"}},
	})}
	nilRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
		"/f/nilrow.mp4":   nil,
		"/f/nilmovie.mp4": {ResultID: "res-n", Revision: 3, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/nilmovie.mp4"}},
	})}
	pinEnv, err := jobpersist.Encode(jobpersist.Snapshot{ID: "JOB-W1", Status: models.JobStatusCompleted, Files: []string{"/f/a.mp4"}, Results: map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-a", Revision: 1, Movie: &models.Movie{ID: "NEW-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "NEW-9"}},
		"/f/b.mp4": {ResultID: "res-b", Revision: 0, Movie: &models.Movie{ID: "OLD-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "OLD-9"}},
	}})
	require.NoError(t, err)

	for _, tc := range []struct {
		name      string
		files     map[string]string
		row       *models.Job
		rowErr    error
		wrap      func(afero.Fs) afero.Fs
		wantN     int
		wantExist []string
		wantGone  []string
	}{
		{"pre-commit reverses", map[string]string{"NEW-9-full.jpg": "full", "NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, witnessJobRowRev(t, "OLD-9", 0), nil, nil, 2, []string{"OLD-9-full.jpg", "OLD-9.jpg"}, []string{".rekey-OLD-9.json"}},
		{"committed keeps", map[string]string{"NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, witnessJobRowRev(t, "NEW-9", 1), nil, nil, 0, []string{"NEW-9.jpg"}, []string{".rekey-OLD-9.json"}},
		{"case-only crash reverses", map[string]string{"ABC-123.jpg": "crop", ".rekey-abc-123.json": g2JSON(poster.RekeyWitness{OldID: "abc-123", NewID: "ABC-123"})}, witnessJobRowRev(t, "abc-123", 0), nil, nil, 1, []string{"abc-123.jpg"}, []string{".rekey-abc-123.json"}},
		{"orphaned job untouched", map[string]string{"NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, nil, database.ErrNotFound, nil, 0, []string{".rekey-OLD-9.json"}, nil},
		{"corrupt witness skipped", map[string]string{".rekey-OLD-9.json": "{not json"}, nil, nil, nil, 0, []string{".rekey-OLD-9.json"}, nil},
		{"case-folded sibling reverses", map[string]string{"ABC-123.jpg": "new", "ABC-123.jpg.bak": "old", ".rekey-abc-123.json": g2JSON(poster.RekeyWitness{OldID: "abc-123", NewID: "ABC-123"})}, sibRow, nil, nil, 1, []string{"abc-123.jpg"}, []string{".rekey-abc-123.json"}},
		{"reversal failure retains", map[string]string{"NEW-9.jpg": "crop", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, witnessJobRowRev(t, "OLD-9", 0), nil, func(b afero.Fs) afero.Fs { return newRenameFailAllFS(b, "rn") }, 0, []string{".rekey-OLD-9.json"}, nil},
		{"skips nil rows", map[string]string{".rekey-nil.json": g2JSON(poster.RekeyWitness{OldID: "OLD-N", NewID: "NEW-N"})}, nilRow, nil, nil, 0, nil, []string{".rekey-nil.json"}},
		{"pinned result ignores sibling", map[string]string{"NEW-9-full.jpg": "nf", "NEW-9.jpg": "nc", "OLD-9.jpg": "oc", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9", ResultID: "res-a"})}, pinEnv, nil, nil, 0, []string{"NEW-9.jpg"}, []string{".rekey-OLD-9.json"}},
		{"decode failure keeps witness", map[string]string{"NEW-9-full.jpg": "f", "NEW-9.jpg": "c", ".rekey-OLD-9.json": g2JSON(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})}, g2CorruptRow(t, "JOB-W1"), nil, nil, 0, []string{"NEW-9-full.jpg", ".rekey-OLD-9.json"}, nil},
		{"unsafe rekey ID kept", map[string]string{".rekey-x1.json": g2JSON(poster.RekeyWitness{OldID: "../evil", NewID: "NEW-1"})}, nil, nil, nil, 0, []string{".rekey-x1.json"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := witnessFixture(t)
			for k, v := range tc.files {
				mustWriteFile(t, fs, filepath.Join(dir, k), v)
			}
			useFS := fs
			if tc.wrap != nil {
				useFS = tc.wrap(fs)
			}
			var repo database.JobRepositoryInterface = g2RepoRow(tc.row, tc.rowErr)
			if tc.name == "corrupt witness skipped" || tc.name == "unsafe rekey ID kept" {
				repo = mocks.NewMockJobRepositoryInterface(t)
			}
			n, rerr := (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: repo}).ReconcileRekeyWitnesses(ctx)
			require.NoError(t, rerr)
			assert.Equal(t, tc.wantN, n)
			for _, p := range tc.wantExist {
				mustStatOK(t, fs, filepath.Join(dir, p))
			}
			for _, p := range tc.wantGone {
				mustNotExist(t, fs, filepath.Join(dir, p))
			}
		})
	}

	t.Run("NewJobStore reconciles witnesses at startup and clean rekey sweeps witness", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		dir := mkPosterDir(t, fs, "/tmp", "JOB-W2", map[string]string{"NEW-22.jpg": "crop", ".rekey-OLD-22.json": g2JSON(poster.RekeyWitness{OldID: "OLD-22", NewID: "NEW-22"})})
		require.NotNil(t, NewJobStore(g2RepoRow(witnessJobRowRev(t, "OLD-22", 0), nil), nil, nil, "/tmp", nil, fs))
		mustStatOK(t, fs, filepath.Join(dir, "OLD-22.jpg"))
		mustNotExist(t, fs, filepath.Join(dir, ".rekey-OLD-22.json"))

		st, fs2, dir2 := familyRelocationSetup(t)
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: fs2, tempDir: "/tmp", jobID: "JOB-9"})
		require.NoError(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}))
		mustNotExist(t, fs2, filepath.Join(dir2, ".rekey-SSNI-R1.json"))
	})
}

func TestPosterWitnessFences_Matrix(t *testing.T) {
	ctx := context.Background()
	var cfe *EditAdmissionConflictError

	assert.NoError(t, posterWitnessFence(nil, "SSNI-R1"))
	assert.NoError(t, posterWitnessFence(&posterEditEnv{}, "SSNI-R1"))
	assert.NoError(t, posterWitnessFence(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "J"}, ""))

	for _, tc := range []struct {
		name    string
		movieID string
		wFile   string
		wBody   string
		call    func(*LockedMovieOps) error
		wantSub string
	}{
		{"unresolved rekey fences rekey", "SSNI-R1", ".rekey-SSNI-R1.json", g2JSON(poster.RekeyWitness{OldID: "SSNI-R1", NewID: "SSNI-OLD-NEW"}), func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-NEW2"}) }, ""},
		{"unresolved rekey fences same-ID", "SSNI-R1", ".rekey-SSNI-R1.json", g2JSON(poster.RekeyWitness{OldID: "SSNI-R1", NewID: "SSNI-OLD-NEW"}), func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-R1"}) }, ""},
		{"escaped promote fences rekey", "AB 12", ".promote-AB%2012.json", "{}", func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "AB 13"}) }, "promote witness unresolved"},
		{"promote fences whole patch", "SSNI-R1", ".promote-SSNI-R1.json", "{}", func(m *LockedMovieOps) error {
			return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-R1", Title: "r"})
		}, "promote witness unresolved"},
		{"crop fences whole patch", "SSNI-R1", ".crop-SSNI-R1.crop-1.json", `{"poster_id":"SSNI-R1"}`, func(m *LockedMovieOps) error {
			return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-R1", Title: "r"})
		}, "crop witness unresolved"},
		{"promote fences field override", "SSNI-R1", ".promote-SSNI-R1.json", "{}", func(m *LockedMovieOps) error { _, _, e := m.ApplyFieldOverride(ctx, "res-1", "title", "dmm"); return e }, "promote witness unresolved"},
		{"crop fences field override", "SSNI-R1", ".crop-SSNI-R1.crop-9.json", `{"poster_id":"SSNI-R1"}`, func(m *LockedMovieOps) error { _, _, e := m.ApplyFieldOverride(ctx, "res-1", "title", "dmm"); return e }, "crop witness unresolved"},
		{"promote fences single save", "SSNI-R1", ".promote-SSNI-R1.json", "{}", func(m *LockedMovieOps) error {
			return m.updateMovieSingleLocked(ctx, "/f/a.mp4", &models.Movie{ID: "SSNI-R1", Title: "x"})
		}, "promote witness unresolved"},
		{"stored rekey fences single save", "SSNI-R1", ".rekey-OLD-9.json", `{"old_id":"SSNI-R1","new_id":"ELSE-9"}`, func(m *LockedMovieOps) error {
			return m.updateMovieSingleLocked(ctx, "/f/a.mp4", &models.Movie{ID: "SSNI-NEW-9", Title: "x"})
		}, "rekey witness unresolved"},
		{"dest pending witness fences rekey", "SSNI-R1", ".rekey-OTHER-X.json", g2JSON(poster.RekeyWitness{OldID: "OTHER-X", NewID: "SSNI-N9"}), func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}) }, "destination"},
		{"dest parked backup fences rekey", "SSNI-R1", "SSNI-N9.jpg.rsbak.a1.b2", "litter", func(m *LockedMovieOps) error { return m.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}) }, "in-flight rescrape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := resultstore.New(1, []string{"/f/a.mp4"})
			seedFamilyResult(st, "/f/a.mp4", "res-1", tc.movieID, "")
			fs := afero.NewMemMapFs()
			mkPosterDir(t, fs, "/tmp", "JOB-9", map[string]string{tc.wFile: tc.wBody})
			pe := newEditorForStore(st)
			pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
			err := tc.call(&LockedMovieOps{pe: pe, movieID: tc.movieID})
			require.ErrorAs(t, err, &cfe)
			if tc.wantSub != "" {
				assert.Contains(t, err.Error(), tc.wantSub)
			}
		})
	}

	t.Run("scan wedges, NewID match, rekey ID edges, park traversal & park failure", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		jxp := mkPosterDir(t, fs, "/tmp", "JXP", nil)
		require.ErrorContains(t, posterWitnessConflict(newOpenFailAfterNFS(fs, jxp, 4), "/tmp", "JXP", "PI-1"), "backup-scan")
		require.NoError(t, posterWitnessConflictCore(newOpenFailAfterNFS(fs, jxp, 4), "/tmp", "JXP", "PI-1"))

		mkPosterDir(t, fs, "/tmp", "JOB-N", map[string]string{".rekey-OLD-7.json": `{"old_id":"OLD-7","new_id":"NEW-7"}`})
		require.ErrorAs(t, posterWitnessConflict(fs, "/tmp", "JOB-N", "NEW-7"), &cfe)
		require.NoError(t, posterWitnessConflict(fs, "/tmp", "JOB-N", "UNRELATED-7"))

		hit, err := poster.HasPendingRekeyWitness(fs, "/no/such/dir", "X-1")
		require.NoError(t, err)
		assert.False(t, hit)
		je := mkPosterDir(t, fs, "/tmp", "JE", map[string]string{".rekey-x.json": "{corrupt"})
		hit, err = poster.HasPendingRekeyWitness(fs, je, "X-1")
		require.NoError(t, err)
		assert.False(t, hit)

		jb := mkPosterDir(t, fs, "/tmp", "JB", nil)
		require.ErrorContains(t, posterWitnessFence(&posterEditEnv{fs: newOpenFailAfterNFS(fs, jb, 2), tempDir: "/tmp", jobID: "JB"}, "PI-1"), "crop witness scan")
		j9 := mkPosterDir(t, fs, "/tmp", "JOB-9", map[string]string{".rekey-SSNI-R1.json": `{"old_id":"SSNI-R1"}`})
		require.ErrorContains(t, posterWitnessFence(&posterEditEnv{fs: newOpenFailSuffixFS(fs, ".rekey-SSNI-R1.json", "open"), tempDir: "/tmp", jobID: "JOB-9"}, "SSNI-R1"), "rekey witness check")

		st := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st, "/f/a.mp4", "res-1", "SSNI-R1", "")
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(fs, "JOB-9", "open"), tempDir: "/tmp", jobID: "JOB-9"})
		require.ErrorContains(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "witness scan")

		jw := mkPosterDir(t, fs, "/tmp", "JOB-W", map[string]string{".rekey-x.json": "{}"})
		pe.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(fs, ".rekey-x.json", "open"), tempDir: "/tmp", jobID: "JOB-W"})
		require.ErrorContains(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "witness scan")
		_ = jw

		jdw := mkPosterDir(t, fs, "/tmp", "JOB-DW", map[string]string{".rekey-x.json": `{"old_id":"U1","new_id":"U2"}`})
		pe.attachEnv(&posterEditEnv{fs: newOpenFailAfterNFS(fs, jdw, 5), tempDir: "/tmp", jobID: "JOB-DW"})
		require.ErrorContains(t, (&LockedMovieOps{pe: pe, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "destination check")

		_ = j9
		stRel, fsRel, dirRel := familyRelocationSetup(t)
		peRel := newEditorForStore(stRel)
		peRel.attachEnv(&posterEditEnv{fs: newOpenFailAfterNFS(fsRel, dirRel, 6), tempDir: "/tmp", jobID: "JOB-9"})
		require.ErrorContains(t, (&LockedMovieOps{pe: peRel, movieID: "SSNI-R1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "backup-scan")

		b := parkCanonicalPosterPair(fs, "/tmp/posters/JOB-X", "../escape", 0)
		assert.False(t, b.hadFull || b.hadCrop)

		pfStore := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(pfStore, "/f/a.mp4", "res-1", "PF-9", "")
		pfFS, pfJobID := afero.NewMemMapFs(), models.NewJobID()
		pfDir := mkPosterDir(t, pfFS, "/tmp", pfJobID.String(), map[string]string{"PF-9.jpg": "committed"})
		wedgedPF := newSeqRenameFailFS(pfFS, map[int]bool{1: true})
		_, err = NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{
			WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "PF-9"}, Status: scrape.StatusCompleted}},
			ResultMap: pfStore, JobID: pfJobID, PosterGen: funcPosterGen{}, Fs: wedgedPF, TempDir: "/tmp",
			Family: newMovieFamily(pfStore, lockerFunc(func([]string) func() { return func() {} }), wedgedPF, "/tmp", pfJobID.String()),
		}, RescrapeCmd{MovieID: "PF-9", FilePath: "/f/a.mp4"})
		require.ErrorContains(t, err, "backup park")
		got, _ := afero.ReadFile(pfFS, filepath.Join(pfDir, "PF-9.jpg"))
		assert.Equal(t, "committed", string(got))
	})
}

type g2FamilyGrowLookup struct {
	resultstore.Store
	extraPath   string
	extraResult *resultstore.MovieResult
}

func (l *g2FamilyGrowLookup) FindFilePathsForMovieID(id string) []string {
	return append(l.Store.FindFilePathsForMovieID(id), l.extraPath)
}
func (l *g2FamilyGrowLookup) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if fp == l.extraPath {
		return l.extraResult, nil
	}
	return l.Store.GetMovieResult(fp)
}

type g2FamIDClearedLookup struct {
	resultstore.Store
	clearID string
}

func (l g2FamIDClearedLookup) GetFileResultByResultID(id string) (*resultstore.MovieResult, string, bool) {
	r, fp, ok := l.Store.GetFileResultByResultID(id)
	if !ok || r == nil || id != l.clearID {
		return r, fp, ok
	}
	c := r.Clone()
	c.FileMatchInfo.MovieID = ""
	return c, fp, ok
}

func TestFamilyMembershipRekeyPinAndSiblingGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("JobEditor WithEcho, echo fallback, moved family, grown family, ID-less row", func(t *testing.T) {
		st := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st, "/f/a.mp4", "res-1", "JEDO-1", "")
		ed := &BatchJob{results: st, lifecycle: &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}, posterEditor: NewPosterEditor(st, nil)}
		rev, fam, err := ed.UpdateMovieFamilyWithEcho(ctx, "JEDO-1", "res-1", &models.Movie{ID: "JEDO-1", Title: "echo"}, FamilySaveOptions{})
		require.NoError(t, err)
		live, _ := st.GetMovieResult("/f/a.mp4")
		assert.Equal(t, live.Revision, *rev)
		assert.Len(t, fam, 1)

		st2 := resultstore.New(1, []string{"/f/e.mp4"})
		seedFamilyResult(st2, "/f/e.mp4", "res-e2", "FALL-2", "")
		pe2 := NewPosterEditor(g2FamIDClearedLookup{Store: st2, clearID: "res-e2"}, nil)
		pe2.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-F2"})
		r2, f2, err := pe2.UpdateMovieFamilyWithEcho(ctx, "FALL-2", "res-e2", &models.Movie{ID: "FALL-2", Title: "fallback"}, FamilySaveOptions{})
		require.NoError(t, err)
		require.NotNil(t, r2)
		assert.Contains(t, f2, "res-e2")

		var cfe *EditAdmissionConflictError
		fl := &flipFMLookup{Store: flipStore(t), byCall: map[int]string{1: "NEWB-1"}}
		peM := NewPosterEditor(fl, nil)
		peM.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-MV"})
		require.ErrorAs(t, peM.UpdateMovieFamily(ctx, "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "moved"}, FamilySaveOptions{}), &cfe)

		base := flipStore(t)
		cur, _, _ := base.GetFileResultByResultID("res-flip")
		peG := NewPosterEditor(&g2FamilyGrowLookup{Store: base, extraPath: "/f/ghost.mp4", extraResult: &resultstore.MovieResult{ResultID: "res-ghost", Revision: 9, Movie: &models.Movie{ID: "PING-1"}}}, nil)
		peG.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-GM"})
		require.ErrorAs(t, peG.UpdateMovieFamily(ctx, "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "save"}, FamilySaveOptions{ExpectedResultRevisions: map[string]uint64{"res-flip": cur.Revision}}), &cfe)

		baseI := flipStore(t)
		curI, _, _ := baseI.GetFileResultByResultID("res-flip")
		revI := curI.Revision
		peI := NewPosterEditor(&g2FamilyGrowLookup{Store: baseI, extraPath: "/f/idlest.mp4", extraResult: &resultstore.MovieResult{}}, nil)
		peI.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-IDL"})
		require.NoError(t, peI.UpdateMovieFamily(ctx, "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "save"}, FamilySaveOptions{ExpectedResultRevision: &revI}))
	})

	t.Run("rekey pin, sibling co-ownership, zero-legs fail sweeps witness", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			oldID  string
			newID  string
			addBad bool
			wantID string
		}{
			{"skips movieless part", "MIX-9", "MIX-N9", true, "res-ok"},
			{"pins initiating result", "SSNI-R7", "SSNI-N7", false, "res-ok"},
		} {
			st := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
			if tc.addBad {
				st.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-bad", Status: models.JobStatusFailed, Revision: 1, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: tc.oldID}})
			}
			seedFamilyResult(st, "/f/b.mp4", tc.wantID, tc.oldID, "")
			cur, _ := st.GetMovieResult("/f/b.mp4")
			base := afero.NewMemMapFs()
			dir := mkPosterDir(t, base, "/tmp", "JOB-PN", map[string]string{tc.oldID + ".jpg": "x"})
			pe := newEditorForStore(st)
			pe.attachEnv(&posterEditEnv{
				fs: newSeqRenameFailFS(base, map[int]bool{3: true}), tempDir: "/tmp", jobID: "JOB-PN",
				committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-PN", newKeyedMutexRegistry()),
				envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
					return &models.Job{}, nil
				},
			})
			require.Error(t, (&LockedMovieOps{pe: pe, movieID: tc.oldID}).UpdateMovieFamily(ctx, &models.Movie{ID: tc.newID}))
			data, err := afero.ReadFile(base, filepath.Join(dir, ".rekey-"+tc.oldID+".json"))
			require.NoError(t, err)
			var w poster.RekeyWitness
			require.NoError(t, json.Unmarshal(data, &w))
			assert.Equal(t, tc.wantID, w.ResultID)
			assert.Equal(t, cur.Revision, w.PrevRevision)
		}

		stSib := resultstore.New(5, []string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4", "/f/d.mp4", "/f/e.mp4"})
		seedFamilyResult(stSib, "/f/a.mp4", "res-a", "SHAR-1", "")
		stSib.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{ResultID: "res-b", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "SHAR-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "sibling-alias"}})
		stSib.SetFileMatchInfo("/f/b.mp4", models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "sibling-alias"})
		stSib.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{ResultID: "res-c", Status: models.JobStatusRunning, FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "OTHER-9"}})
		seedFamilyResult(stSib, "/f/d.mp4", "res-d", "UNREL-5", "")
		stSib.UpdateFileResult("/f/e.mp4", &resultstore.MovieResult{ResultID: "res-e", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "SHAR-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/e.mp4"}})
		peSib := newEditorForStore(stSib)
		peSib.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-9"})
		require.ErrorContains(t, (&LockedMovieOps{pe: peSib, movieID: "SHAR-1"}).UpdateMovieFamily(ctx, &models.Movie{ID: "TGT-1"}), "shared with family")

		stZ := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(stZ, "/f/a.mp4", "res-1", "SSNI-R1", "")
		fsZ := afero.NewMemMapFs()
		dirZ := mkPosterDir(t, fsZ, "/tmp", "JOB-9", nil)
		peZ := newEditorForStore(stZ)
		peZ.attachEnv(&posterEditEnv{
			fs: fsZ, tempDir: "/tmp", jobID: "JOB-9",
			committer: NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry()),
			envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
				return &models.Job{}, nil
			},
		})
		mZ := &LockedMovieOps{pe: peZ, movieID: "SSNI-R1"}
		require.ErrorContains(t, mZ.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "tx wedged")
		mustNotExist(t, fsZ, filepath.Join(dirZ, ".rekey-SSNI-R1.json"))
		require.ErrorContains(t, mZ.UpdateMovieFamily(ctx, &models.Movie{ID: "SSNI-N9"}), "tx wedged")
	})
}

func TestReconcileEvictWitness_Matrix(t *testing.T) {
	ctx := context.Background()

	t.Run("pending probe, conflict core, write/sweep wedges", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		dir := mkPosterDir(t, fs, "/tmp", "J-PE", nil)
		hit, err := poster.HasPendingEvictWitness(fs, dir, "PE-1")
		require.NoError(t, err)
		assert.False(t, hit)

		mustWriteFile(t, fs, filepath.Join(dir, ".evict-pe-1.json"), g2JSON(poster.EvictWitness{OldID: "pe-1", NewSourceURL: "https://n/y.jpg"}))
		mustWriteFile(t, fs, filepath.Join(dir, ".evict-LG-9.json"), "{}")
		hit, err = poster.HasPendingEvictWitness(fs, dir, "PE-1")
		require.NoError(t, err)
		assert.True(t, hit)
		hit, err = poster.HasPendingEvictWitness(fs, dir, "OTH-9")
		require.NoError(t, err)
		assert.False(t, hit)
		hit, err = poster.HasPendingEvictWitness(fs, dir, "LG-9")
		require.NoError(t, err)
		assert.True(t, hit)

		_, err = poster.HasPendingEvictWitness(newOpenFailSuffixFS(fs, ".evict-pe-1.json", "open"), dir, "PE-1")
		require.ErrorContains(t, err, "eviction witness scan")
		_, err = poster.HasPendingEvictWitness(newOpenFailSuffixFS(fs, dir, "open"), dir, "PE-1")
		require.ErrorContains(t, err, "eviction witness scan")

		var cfe *EditAdmissionConflictError
		require.ErrorAs(t, posterWitnessConflictCore(fs, "/tmp", "J-PE", "PE-1"), &cfe)
		require.ErrorContains(t, posterWitnessConflictCore(newOpenFailSuffixFS(fs, ".evict-pe-1.json", "open"), "/tmp", "J-PE", "PE-1"), "poster eviction witness check")

		wp := filepath.Join(dir, ".evict-pe-1.json")
		rmWedge := newRemoveFailExactOrSuffixFS(fs, ".evict-pe-1.json", "rm")
		sweepEvictionWitness(rmWedge, wp)
		mustStatOK(t, fs, wp)
		st := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st, "/f/a.mp4", "res-x", "PE-1", "")
		pe := newEditorForStore(st)
		pe.attachEnv(&posterEditEnv{fs: rmWedge, tempDir: "/tmp", jobID: "J-PE"})
		(&LockedMovieOps{pe: pe, movieID: "PE-1"}).evictStalePosterPair("PE-1", wp)
		mustStatOK(t, fs, wp)

		_, err = writeEvictWitness(&hookFS{Fs: fs, mkdirAll: func(afero.Fs, string, os.FileMode) error { return errors.New("mk") }}, "/tmp/posters/J-MW", "MW-1", "https://n/x.jpg", "")
		require.ErrorContains(t, err, "evict witness dir")
		_, err = writeEvictWitness(newCreateWedgeFS(fs, ".evict-"), dir, "EV-8", "https://new/q.jpg", "")
		require.Error(t, err)
	})

	t.Run("reconcileEvictWitness outcomes and router", func(t *testing.T) {
		nilMovRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/no-movie.mp4": {ResultID: "res-nm", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/no-movie.mp4", MovieID: "EV-M"}},
			"/f/ev.mp4":       {ResultID: "res-ev", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "EV-4", Poster: models.PosterState{PosterURL: "https://old/s.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/ev.mp4", MovieID: "EV-4"}},
		})}
		scopedUncomm := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/sibling.mp4": {ResultID: "res-sib", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MW-9", Poster: models.PosterState{PosterURL: "https://new/x.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/sibling.mp4", MovieID: "MW-9"}},
			"/f/own-row.mp4": {ResultID: "res-own", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MW-9", Poster: models.PosterState{PosterURL: "https://old/s.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/own-row.mp4", MovieID: "MW-9"}},
		})}
		scopedComm := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/own-row.mp4": {ResultID: "res-own", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "MC-2", Poster: models.PosterState{PosterURL: "https://new/x.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/own-row.mp4", MovieID: "MC-2"}},
		})}
		legacyAlias := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
			"/f/leg.mp4": {ResultID: "res-leg", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "", Poster: models.PosterState{PosterURL: "https://new/l.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/leg.mp4", MovieID: "LEG-9"}},
		})}

		for _, tc := range []struct {
			name    string
			id      string
			wBody   string
			row     *models.Job
			rowErr  error
			nilRepo bool
			wrap    func(afero.Fs) afero.Fs
			wantN   int
			wantLeg bool
			wantWit bool
		}{
			{"committed evicts", "EV-1", g2JSON(poster.EvictWitness{OldID: "EV-1", NewSourceURL: "https://new/x.jpg"}), g2EvictRow(t, "EV-1", "https://new/x.jpg"), nil, false, nil, 1, false, false},
			{"uncommitted sweeps only", "EV-9", g2JSON(poster.EvictWitness{OldID: "EV-9", NewSourceURL: "https://new/x.jpg"}), g2EvictRow(t, "EV-9", "https://old/s.jpg"), nil, false, nil, 1, true, false},
			{"leg remove wedge retains", "EV-2", g2JSON(poster.EvictWitness{OldID: "EV-2", NewSourceURL: "https://new/y.jpg"}), g2EvictRow(t, "EV-2", "https://new/y.jpg"), nil, false, func(b afero.Fs) afero.Fs { return newRemoveFailSuffixFS(b, "EV-2.jpg", "rm") }, 0, true, true},
			{"undecodable results kept", "EV-3", g2JSON(poster.EvictWitness{OldID: "EV-3", NewSourceURL: "https://new/z.jpg"}), &models.Job{Results: "{bad"}, nil, false, nil, 0, true, true},
			{"nil movie skipped", "EV-4", g2JSON(poster.EvictWitness{OldID: "EV-4", NewSourceURL: "https://new/n.jpg"}), nilMovRow, nil, false, nil, 1, true, false},
			{"sweep err retains", "EV-5", g2JSON(poster.EvictWitness{OldID: "EV-5", NewSourceURL: "https://new/s.jpg"}), g2EvictRow(t, "EV-5", "https://new/s.jpg"), nil, false, func(b afero.Fs) afero.Fs { return newRemoveFailSuffixFS(b, ".evict-EV-5.json", "rm") }, 0, false, true},
			{"unsafe ID kept", "EV-U", g2JSON(poster.EvictWitness{OldID: "../evil", NewSourceURL: "https://x/z.jpg"}), nil, nil, false, nil, 0, true, true},
			{"corrupt kept", "EV-C", "{bad", nil, nil, true, nil, 0, true, true},
			{"nil repo kept", "ENR-1", g2JSON(poster.EvictWitness{OldID: "ENR-1", NewSourceURL: "https://n/x.jpg"}), nil, nil, true, nil, 0, true, true},
			{"repo error kept", "ERE-1", g2JSON(poster.EvictWitness{OldID: "ERE-1", NewSourceURL: "https://n/x.jpg"}), nil, assert.AnError, false, nil, 0, true, true},
			{"scoped sibling ignored", "MW-9", g2JSON(poster.EvictWitness{OldID: "MW-9", NewSourceURL: "https://new/x.jpg", FilePath: "/f/own-row.mp4"}), scopedUncomm, nil, false, nil, 1, true, false},
			{"scoped own row evicts", "MC-2", g2JSON(poster.EvictWitness{OldID: "MC-2", NewSourceURL: "https://new/x.jpg", FilePath: "/f/own-row.mp4"}), scopedComm, nil, false, nil, 1, false, false},
			{"legacy empty ID alias evicts", "LEG-9", g2JSON(poster.EvictWitness{OldID: "LEG-9", NewSourceURL: "https://new/l.jpg", FilePath: "/f/leg.mp4"}), legacyAlias, nil, false, nil, 1, false, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				fs := afero.NewMemMapFs()
				dir := mkPosterDir(t, fs, "/tmp", "J-EV", map[string]string{tc.id + ".jpg": "c", tc.id + "-full.jpg": "f", ".evict-" + tc.id + ".json": tc.wBody})
				wp := filepath.Join(dir, ".evict-"+tc.id+".json")
				useFS := fs
				if tc.wrap != nil {
					useFS = tc.wrap(fs)
				}
				var repo database.JobRepositoryInterface
				if !tc.nilRepo {
					if tc.name == "unsafe ID kept" {
						repo = mocks.NewMockJobRepositoryInterface(t)
					} else {
						repo = g2RepoRow(tc.row, tc.rowErr)
					}
				}
				assert.Equal(t, tc.wantN, (&TempDirCleaner{fs: useFS, tempDir: "/tmp", jobRepo: repo}).reconcileEvictWitness(ctx, dir, "JOB-W1", wp))
				if tc.wantLeg {
					mustStatOK(t, fs, filepath.Join(dir, tc.id+".jpg"))
				} else {
					mustNotExist(t, fs, filepath.Join(dir, tc.id+".jpg"))
				}
				if tc.wantWit {
					mustStatOK(t, fs, wp)
				} else {
					mustNotExist(t, fs, wp)
				}
			})
		}

		fsR := afero.NewMemMapFs()
		dirR := mkPosterDir(t, fsR, "/tmp", "J-RT", map[string]string{"EVT-1-full.jpg": "of", "EVT-1.jpg": "oc", ".evict-EVT-1.json": g2JSON(poster.EvictWitness{OldID: "EVT-1", NewSourceURL: "https://final/z.jpg"})})
		_, err := (&TempDirCleaner{fs: fsR, tempDir: "/tmp", jobRepo: g2RepoRow(g2EvictRow(t, "EVT-1", "https://final/z.jpg"), nil)}).ReconcileRekeyWitnesses(ctx)
		require.NoError(t, err)
		mustNotExist(t, fsR, filepath.Join(dirR, "EVT-1.jpg"))
		mustNotExist(t, fsR, filepath.Join(dirR, ".evict-EVT-1.json"))
	})
}

func TestReconcilePromoteCropAndParkedBelts(t *testing.T) {
	ctx := context.Background()
	lc := &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}
	lc.Cancel()
	assert.False(t, lc.cancelled)

	otherRow := &models.Job{Results: g2JSON(map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-other", Revision: 9, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ZZ-9", Poster: models.PosterState{PosterURL: "https://shared/p.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ZZ-9"}},
		"/f/b.mp4": {ResultID: "res-target", Revision: 0, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PI-1", Poster: models.PosterState{PosterURL: "https://old/p.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PI-1"}},
	})}

	for _, tc := range []struct {
		name      string
		files     map[string]string
		row       *models.Job
		zeroMock  bool
		wantN     int
		wantCrop  string
		wantWit   string
		witExists bool
	}{
		{"promote restores bak", map[string]string{"PI-1.jpg": "new", "PI-1.jpg.bak": "old", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new/p.jpg", ResultID: "res-1", OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})}, witnessJobRowPosterRev(t, "https://old/p.jpg", 0), false, 1, "old", ".promote-PI-1.json", false},
		{"promote committed keeps", map[string]string{"PI-1.jpg": "new", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new/p.jpg", ResultID: "res-1", PrevRevision: 1})}, witnessJobRowPosterRev(t, "https://new/p.jpg", 2), false, 0, "new", ".promote-PI-1.json", false},
		{"promote same-URL refresh reverses", map[string]string{"PI-1.jpg": "new", "PI-1.jpg.bak": "old", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://same/p.jpg", ResultID: "res-1", PrevRevision: 5, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})}, witnessJobRowPosterRev(t, "https://same/p.jpg", 5), false, 1, "old", ".promote-PI-1.json", false},
		{"promote other result reverses", map[string]string{"PI-1.jpg": "new", "PI-1.jpg.bak": "old", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://shared/p.jpg", ResultID: "res-target", OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})}, otherRow, false, 1, "old", ".promote-PI-1.json", false},
		{"promote idempotent restored full", map[string]string{"PI-1-full.jpg": "old-full", "PI-1.jpg": "new", "PI-1.jpg.bak": "old-crop", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new/p.jpg", ResultID: "res-1", OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("old-full")), "crop": poster.SHA256Hex([]byte("old-crop"))}})}, witnessJobRowPosterRev(t, "https://old/p.jpg", 0), false, 1, "old-crop", ".promote-PI-1.json", false},
		{"promote decode failure keeps", map[string]string{"PI-1.jpg": "new", ".promote-PI-1.json": g2JSON(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x/p.jpg", ResultID: "res-1"})}, g2CorruptRow(t, "JOB-W1"), false, 0, "new", ".promote-PI-1.json", true},
		{"crop decode failure keeps", map[string]string{"PI-1.crop-9.jpg": "st", ".crop-PI-1.crop-9.json": g2JSON(poster.CropWitness{PosterID: "PI-1", ResultID: "res-1", StageID: "PI-1.crop-9", CroppedURL: "/x/PI-1.jpg"})}, g2CorruptRow(t, "JOB-W1"), false, 0, "", ".crop-PI-1.crop-9.json", true},
		{"promote unsafe ID kept", map[string]string{".promote-x1.json": g2JSON(poster.PromoteWitness{PosterID: "../evil", URL: "https://x/p.jpg", ResultID: "res-1"})}, nil, true, 0, "", ".promote-x1.json", true},
		{"crop unsafe stage ID kept", map[string]string{".crop-x1.json": g2JSON(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "../evil", CroppedURL: "https://x/c.jpg"})}, nil, true, 0, "", ".crop-x1.json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs, dir := witnessFixture(t)
			for k, v := range tc.files {
				mustWriteFile(t, fs, filepath.Join(dir, k), v)
			}
			var repo database.JobRepositoryInterface = g2RepoRow(tc.row, nil)
			if tc.zeroMock {
				repo = mocks.NewMockJobRepositoryInterface(t)
			}
			n, err := (&TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}).ReconcileRekeyWitnesses(ctx)
			require.NoError(t, err)
			assert.Equal(t, tc.wantN, n)
			if tc.wantCrop != "" {
				b, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
				assert.Equal(t, tc.wantCrop, string(b))
			}
			if tc.witExists {
				mustStatOK(t, fs, filepath.Join(dir, tc.wantWit))
			} else {
				mustNotExist(t, fs, filepath.Join(dir, tc.wantWit))
			}
		})
	}

	t.Run("folded stack unwinds newest first, belts, warns, basic parked", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		dir := mkPosterDir(t, mem, "/tmp", "J-FG", map[string]string{"fp-1.jpg": "opB-gen", "FP-1.jpg.rsbak.1000.1": "orig", "fp-1.jpg.rsbak.2000.1": "opA-gen"})
		g2SeedSentinel(t, mem, dir, "FP-1", "1000.1", 4)
		g2SeedSentinel(t, mem, dir, "fp-1", "2000.1", 4)
		var order []string
		tracker := &hookFS{Fs: mem, rename: func(b afero.Fs, o, n string) error { order = append(order, filepath.Base(n)); return b.Rename(o, n) }}
		(&TempDirCleaner{fs: tracker, tempDir: "/tmp", jobRepo: g2RepoRow(arbJobRow(t, "FP-1", 4), nil)}).reconcileParkedPosterBackups(ctx, "JOB-W1", dir)
		assert.Equal(t, []string{"fp-1.jpg", "FP-1.jpg"}, order)

		b1, d1 := witnessFixture(t)
		mustWriteFile(t, b1, filepath.Join(d1, "WP-1.jpg"), "live")
		mustWriteFile(t, b1, filepath.Join(d1, "WP-1.jpg.rsbak.a1.b2"), "stale")
		assert.Equal(t, 0, (&TempDirCleaner{fs: newRemoveFailAllFS(b1, "rm"), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d1))
		assert.Equal(t, 0, (&TempDirCleaner{fs: newStatFailSuffixFS(b1, "WP-1.jpg", os.ErrPermission), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d1))

		b2, d2 := witnessFixture(t)
		mustWriteFile(t, b2, filepath.Join(d2, "WP-2-full.jpg.rsbak.a1.b2"), "c")
		assert.Equal(t, 0, (&TempDirCleaner{fs: newSeqRenameFailFS(b2, map[int]bool{1: true}), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d2))

		b3, d3 := witnessFixture(t)
		mustWriteFile(t, b3, filepath.Join(d3, "PI-1.jpg"), "cur")
		mustWriteFile(t, b3, filepath.Join(d3, "PI-1.jpg.rsbak.a1.b2"), "stale")
		mustWriteFile(t, b3, filepath.Join(d3, ".promote-PI-1.json"), "{}")
		mustWriteFile(t, b3, filepath.Join(d3, "PI-9.jpg.rsbak.a1.b2"), "stale")
		mustWriteFile(t, b3, filepath.Join(d3, ".crop-PI-9.crop-x.json"), `{"poster_id":"PI-9"}`)
		assert.Equal(t, 0, (&TempDirCleaner{fs: b3, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d3))
		require.NoError(t, b3.Remove(filepath.Join(d3, ".crop-PI-9.crop-x.json")))
		mustWriteFile(t, b3, filepath.Join(d3, ".crop-PI-9.crop-y.json"), "{corrupt")
		assert.Equal(t, 1, (&TempDirCleaner{fs: b3, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d3))

		b4, d4 := witnessFixture(t)
		for k, v := range map[string]string{
			".promote-%zz.json": "{}", ".crop-x.json": "not-json", ".crop-y.json": `{"poster_id":""}`,
			"%zz.jpg.rsbak.a1.b2": "stale", "OTHER-1.jpg.rsbak.a1.b2": "r", "RD-1.jpg.rsbak.a1.b2": "r",
		} {
			mustWriteFile(t, b4, filepath.Join(d4, k), v)
		}
		assert.Equal(t, 2, (&TempDirCleaner{fs: b4, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d4))
		(&TempDirCleaner{fs: newOpenFailSuffixFS(b4, ".crop-y.json", "open"), tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d4)
		mustStatOK(t, b4, filepath.Join(d4, "%zz.jpg.rsbak.a1.b2"))

		b5, d5 := witnessFixture(t)
		for k, v := range map[string]string{"RK-1.jpg.rsbak.a1.b2": "cc", "RK-2.jpg": "live", "RK-2.jpg.rsbak.a1.b2": "stale", "RK-3-full.jpg.dlbak": "cf", "README.txt": "x"} {
			mustWriteFile(t, b5, filepath.Join(d5, k), v)
		}
		assert.Equal(t, 2, (&TempDirCleaner{fs: b5, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", d5))
		assert.Equal(t, 0, (&TempDirCleaner{fs: b5, tempDir: "/tmp"}).reconcileParkedPosterBackups(ctx, "JOB-W1", "/nonexistent"))
	})
}
