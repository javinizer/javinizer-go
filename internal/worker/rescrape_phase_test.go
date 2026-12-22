package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

type stubRescrapeWorkflow struct {
	noopWorkflow
	scrapeResult *scrape.ScrapeResult
	scrapeErr    error
	mu           sync.Mutex
	scrapeCalled int
}

func (s *stubRescrapeWorkflow) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	s.mu.Lock()
	s.scrapeCalled++
	s.mu.Unlock()
	return s.scrapeResult, nil, s.scrapeErr
}

type stubResultMap struct {
	resultstore.Store
	results   map[string]*resultstore.MovieResult
	matchInfo map[string]models.FileMatchInfo
	gone      bool
	commitErr error
	mu        sync.Mutex
	committed []string
}

var _ resultstore.Store = (*stubResultMap)(nil)

func newStubResultMap() *stubResultMap {
	return &stubResultMap{Store: resultstore.New(0, nil), results: map[string]*resultstore.MovieResult{}, matchInfo: map[string]models.FileMatchInfo{}}
}

func (s *stubResultMap) IsGone() bool { return s.gone }
func (s *stubResultMap) GetFileMatchInfo(fp string) (models.FileMatchInfo, bool) {
	i, ok := s.matchInfo[fp]
	return i, ok
}
func (s *stubResultMap) GetCurrentMovieID(fp string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[fp]; r != nil {
		if r.Movie != nil && r.Movie.ID != "" {
			return r.Movie.ID
		}
		return r.FileMatchInfo.MovieID
	}
	return ""
}
func (s *stubResultMap) GetRevision(fp string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[fp]; r != nil {
		return r.Revision
	}
	return 0
}
func (s *stubResultMap) CommitResult(fp string, r *resultstore.MovieResult, exp uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.commitErr != nil {
		return s.commitErr
	}
	var cur uint64
	if c := s.results[fp]; c != nil {
		cur = c.Revision
	}
	if cur != exp {
		return fmt.Errorf("conflict: expected revision %d, got %d", exp, cur)
	}
	if info, ok := s.matchInfo[fp]; ok {
		r.FileMatchInfo = info
	}
	r.Revision = exp + 1
	s.results[fp] = r
	s.committed = append(s.committed, fp)
	return nil
}
func (s *stubResultMap) CommitResultAndProvenance(fp string, r *resultstore.MovieResult, rev uint64, _ *resultstore.ProvenanceData) error {
	return s.CommitResult(fp, r, rev)
}
func (s *stubResultMap) OtherResultUsesMovieID(ex, mid string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for fp, r := range s.results {
		if fp != ex && r != nil && r.FileMatchInfo.MovieID == mid {
			return true
		}
	}
	return false
}
func (s *stubResultMap) getCommitted() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.committed...)
}
func (s *stubResultMap) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.results[fp]; r != nil {
		return r, nil
	}
	return nil, fmt.Errorf("not found: %s", fp)
}
func (s *stubResultMap) CloneFileMatchInfo() map[string]models.FileMatchInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]models.FileMatchInfo, len(s.matchInfo))
	for k, v := range s.matchInfo {
		out[k] = v
	}
	return out
}
func (s *stubResultMap) SnapshotData() resultstore.ResultSnapshot {
	return resultstore.ResultSnapshot{}
}
func (s *stubResultMap) IsAllExcluded() bool { return false }

func makeRescrapeInputs(wf workflow.WorkflowInterface) rescrapePhaseInputs {
	return rescrapePhaseInputs{JobID: "test-rescrape-001", Concurrency: concurrencyConfig{MaxWorkers: 1}, WF: wf, ResultMap: newStubResultMap(), Lifecycle: &stubLifecycle{}}
}

func existingMovie() *models.Movie {
	return &models.Movie{ID: "OLD-001", Title: "Existing Title", Poster: models.PosterState{CoverURL: "https://old.invalid/cover.jpg", PosterURL: "https://old.invalid/poster.jpg"}}
}

func TestRescrapePhase_BasicsOrphansAndMerge(t *testing.T) {
	msg := "No results from any scraper: fc2: movie PPV-2856053 not found on FC2"
	res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF: &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusFailed, Message: msg}}, ResultMap: resultstore.New(1, []string{"f1.mp4"}), JobID: models.NewJobID(),
	}, RescrapeCmd{MovieID: "PPV-2856053", FilePath: "f1.mp4"})
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusFailed, res.Status)
	assert.Equal(t, msg, res.Error)

	rmGone := newStubResultMap()
	rmGone.gone = true
	inGone := makeRescrapeInputs(nil)
	inGone.ResultMap = rmGone
	outGone, err := NewRescrapePhase().CompleteRescrape(inGone, "/source/IPX-777.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/source/IPX-777.mp4", MovieID: "IPX-778"}, Status: models.JobStatusCompleted}, 0, "IPX-778", "IPX-777", nil)
	require.NoError(t, err)
	assert.Equal(t, models.RescrapeStatusGone, outGone.Status)

	for _, tc := range []struct {
		name, current, callerOld, next, sibling string
		want                                    []string
	}{
		{"dup", "OLD-1", "OLD-1", "NEW-1", "", []string{"OLD-1"}},
		{"stale", "CUR-1", "STALE-1", "NEW-1", "", []string{"CUR-1"}},
		{"missing caller", "OLD-1", "", "NEW-1", "", []string{"OLD-1"}},
		{"missing pred", "", "STALE-1", "NEW-1", "", nil},
		{"unchanged", "SAME-1", "STALE-1", "SAME-1", "", nil},
		{"sibling", "OLD-1", "OLD-1", "NEW-1", "OLD-1", nil},
		{"empty next", "OLD-1", "OLD-1", "", "", []string{"OLD-1"}},
	} {
		const path = "/source/movie.mp4"
		rm := resultstore.New(2, []string{path, "/source/sibling.mp4"})
		require.NoError(t, rm.CommitResult(path, &resultstore.MovieResult{Movie: &models.Movie{ID: tc.current}, Status: models.JobStatusCompleted}, 0))
		if tc.sibling != "" {
			require.NoError(t, rm.CommitResult("/source/sibling.mp4", &resultstore.MovieResult{Movie: &models.Movie{ID: tc.sibling}, Status: models.JobStatusCompleted}, 0))
		}
		in := makeRescrapeInputs(nil)
		in.ResultMap = rm
		got, cerr := NewRescrapePhase().CompleteRescrape(in, path, &resultstore.MovieResult{Movie: &models.Movie{ID: tc.next}, Status: models.JobStatusCompleted}, 1, tc.next, tc.callerOld, nil)
		require.NoError(t, cerr)
		require.Equal(t, tc.want, got.OrphanedMovieIDs, tc.name)
	}

	establishScrapedBaseline(nil, &models.Movie{})
	establishScrapedBaseline(&models.Movie{}, nil)
	outNil, err := withRescrapeStatus(rescrapeLifecycle{}, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return nil, nil, nil })
	require.NoError(t, err)
	require.Nil(t, outNil)

	warn := "Translation (test): provider unavailable"
	mr := &resultstore.MovieResult{Movie: &models.Movie{ID: "MV-1"}, OrchestrationState: models.OrchestrationState{TranslationWarning: &warn, TranslationWarningCode: "degraded"}}
	oc := &RescrapeResult{Status: models.RescrapeStatusSuccess}
	replaceRescrapeResult(oc, "/f/mv1.mp4", mr, nil)
	assert.Equal(t, [3]string{warn, "degraded", "/f/mv1.mp4"}, [3]string{oc.TranslationWarning, oc.TranslationWarningCode, oc.FilePath})

	id := models.Actress{ID: 1, FirstName: "Hidden", Verified: true}
	sc := &models.Movie{ID: "NEW-001", ContentID: "same-content", Credits: []models.MovieCredit{{ID: 1, MovieContentID: "same-content", ActressID: 1, Actress: &id, Suppressed: true}}}
	merged := mergeRescrapeMovie(&models.Movie{ID: "OLD-001", Actresses: []models.Actress{id}}, sc, workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, "file.mp4")
	cr, ok := merged.RenderingCredits()
	require.True(t, ok && len(cr) == 0)

	for _, sel := range []string{"origin", "override"} {
		for _, images := range []bool{false, true} {
			parsed, perr := nfo.ParseNFO(mkMemFS(t, map[string]string{"/legacy.nfo": `<movie><title>Existing</title><id>TEST-001</id><actor><name>Unclassified Face</name></actor></movie>`}), "/legacy.nfo")
			require.NoError(t, perr)
			act := models.Actress{ID: 1, FirstName: "Canonical", Verified: true}
			cred := models.MovieCredit{ID: 1, MovieContentID: "test001", ActressID: 1, Actress: &act, CreditedName: "Reported"}
			if sel == "origin" {
				cred.Origin = "user"
			} else {
				cred.UserOverride, cred.OverrideName = true, "Selected"
			}
			staleCrop := false
			scraped := &models.Movie{
				ID: "TEST-001", ContentID: "test001", Title: "Scraped", Actresses: []models.Actress{act}, Credits: []models.MovieCredit{cred},
				Poster: models.PosterState{ShouldCropPoster: true, OriginalShouldCropPoster: &staleCrop, OriginalPosterURL: "stale", OriginalCroppedPosterURL: "stale", OriginalCoverURL: "stale"},
			}
			if images {
				scraped.Poster.PosterURL, scraped.Poster.CroppedPosterURL, scraped.Poster.CoverURL = " https://i.invalid/p.jpg ", " https://i.invalid/c.jpg ", " https://i.invalid/v.jpg "
			}
			want := scraped.Clone()
			want.Poster.OriginalPosterURL, want.Poster.OriginalCroppedPosterURL, want.Poster.OriginalCoverURL, want.Poster.OriginalShouldCropPoster =
				strings.TrimSpace(scraped.Poster.PosterURL), strings.TrimSpace(scraped.Poster.CroppedPosterURL), strings.TrimSpace(scraped.Poster.CoverURL), nil
			if want.Poster.OriginalPosterURL != "" || want.Poster.OriginalCroppedPosterURL != "" {
				c := scraped.Poster.ShouldCropPoster
				want.Poster.OriginalShouldCropPoster = &c
			}
			before := parsed.Movie.Clone()
			got := mergeRescrapeMovie(parsed.Movie, scraped, workflow.MergeOptions{ScalarStrategy: nfo.PreferScraper, ArrayStrategy: true}, "file.mp4")
			require.Same(t, scraped, got)
			require.Equal(t, want, got)
			require.Equal(t, before, parsed.Movie)
		}
	}
}

func TestRescrapeCancellationWinnerAndMultipart(t *testing.T) {
	t.Run("cancellation after gen and success poster error winner", func(t *testing.T) {
		const file, mid = "QUERY-001.mp4", "QUERY-001"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		fs, jobID := afero.NewMemMapFs(), models.NewJobID()
		dir := mkPosterDir(t, fs, "temp", jobID.String(), map[string]string{mid + ".jpg": "committed.jpg", mid + "-full.jpg": "committed-full.jpg"})
		store := resultstore.New(1, []string{file})
		store.UpdateFileResult(file, &resultstore.MovieResult{Movie: &models.Movie{ID: mid, Title: "Committed"}, Status: models.JobStatusCompleted, Persisted: true})
		store.SetProvenance(file, &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "committed"}})
		before := store.SnapshotData()
		in := makeRescrapeInputs(&stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Status: scrape.StatusCompleted, Movie: &models.Movie{ID: mid, Title: "Uncommitted"}, FieldSources: map[string]string{"title": "new"}}})
		in.JobID, in.Fs, in.TempDir, in.ResultMap = jobID, fs, "temp", store
		in.PosterGen = funcPosterGen{fn: func(_ context.Context, jid string, m *models.Movie) error {
			for _, s := range []string{".jpg", "-full.jpg"} {
				mustWriteFile(t, fs, filepath.Join("temp", "posters", jid, m.ID+s), "uncommitted"+s)
			}
			cancel()
			return nil
		}}
		res, err := NewRescrapePhase().Rescrape(ctx, in, RescrapeCmd{FilePath: file, MovieID: mid})
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, res)
		require.Equal(t, before, store.SnapshotData())
		entries, _ := afero.ReadDir(fs, dir)
		require.Len(t, entries, 2)

		fs2, jid2 := afero.NewMemMapFs(), models.NewJobID()
		dir2 := mkPosterDir(t, fs2, "/tmp", jid2.String(), map[string]string{"LS-1-full.jpg": "OLD-full", "LS-1.jpg": "OLD-crop"})
		st2 := resultstore.New(1, []string{"/f/a.mp4"})
		seedFamilyResult(st2, "/f/a.mp4", "res-a", "LS-1", "")
		parked := parkCanonicalPosterPair(fs2, dir2, "LS-1", 0)
		mustWriteFile(t, fs2, filepath.Join(dir2, "LS-1-full.jpg"), "WINNER-full")
		mustWriteFile(t, fs2, filepath.Join(dir2, "LS-1.jpg"), "WINNER-crop")
		genErr := "download wedged"
		_, err = withRescrapeStatus(rescrapeLifecycleShim(jid2, fs2, st2), func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair = parked, true
			return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "LS-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true, PosterError: &genErr}}, nil
		})
		require.NoError(t, err)
		f, _ := afero.ReadFile(fs2, filepath.Join(dir2, "LS-1-full.jpg"))
		assert.Equal(t, "WINNER-full", string(f))
	})

	t.Run("multipart family updates and sibling revisions", func(t *testing.T) {
		const cd1, cd2, cd3, xyz = "/videos/ABC-001-cd1.mp4", "/videos/ABC-001-cd2.mp4", "/videos/ABC-001-cd3.mp4", "/videos/XYZ-002.mp4"
		for _, cmd := range []RescrapeCmd{
			{MovieID: "ABC-001", SelectedScrapers: []string{"x"}},
			{MovieID: "ABC-001", FilePath: cd2, SelectedScrapers: []string{"x"}},
			{MovieID: "ABC-001", FilePath: cd1, ManualSearchInput: "ABC-001R", SelectedScrapers: []string{"x"}},
		} {
			scraped := &models.Movie{ID: "ABC-001", Title: "NEW TITLE"}
			if cmd.ManualSearchInput != "" {
				scraped.ID = cmd.ManualSearchInput
			}
			fmi := map[string]models.FileMatchInfo{
				cd1: {Path: cd1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1, PartSuffix: "-cd1", Name: "ABC-001-cd1.mp4", Extension: ".mp4"},
				cd2: {Path: cd2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2, PartSuffix: "-cd2", Name: "ABC-001-cd2.mp4", Extension: ".mp4"},
				xyz: {Path: xyz, MovieID: "XYZ-002", Name: "XYZ-002.mp4", Extension: ".mp4"},
			}
			results := map[string]*resultstore.MovieResult{}
			for fp, info := range fmi {
				results[fp] = &resultstore.MovieResult{ResultID: "rid-" + info.Name, FileMatchInfo: info, Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: info.MovieID, Title: "OLD"}}
			}
			job := NewJobStore(nil, nil, nil, os.TempDir(), nil, nil).CreateJobBatch([]string{cd1, cd2, xyz})
			job.results.LoadResultsRaw(results, fmi)
			job.results.RebuildIndexes()
			job.SetWorkflow(&funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				return &scrape.ScrapeResult{Movie: scraped.Clone(), Status: scrape.StatusCompleted}, &workflow.OrchestrationMeta{}, nil
			}})
			out, err := job.Controller().Rescrape(context.Background(), cmd)
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, out.Status)
			for _, fp := range []string{cd1, cd2} {
				p, _ := job.results.GetMovieResult(fp)
				assert.Equal(t, "NEW TITLE", p.Movie.Title)
				assert.Equal(t, uint64(4), p.Revision)
				assert.Equal(t, out.Revisions[p.ResultID], p.Revision)
			}
			other, _ := job.results.GetMovieResult(xyz)
			assert.Equal(t, "OLD", other.Movie.Title)
		}

		assert.Nil(t, familySiblingRevisions(nil, cd1, "ABC-001"))
		st := resultstore.New(3, []string{cd1, cd2, cd3})
		fmi := map[string]models.FileMatchInfo{cd1: {Path: cd1, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 1}, cd2: {Path: cd2, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 2}, cd3: {Path: cd3, MovieID: "ABC-001", IsMultiPart: true, PartNumber: 3}}
		st.LoadResultsRaw(map[string]*resultstore.MovieResult{
			cd1: {ResultID: "r1", FileMatchInfo: fmi[cd1], Status: models.JobStatusCompleted, Revision: 3, Movie: &models.Movie{ID: "ABC-001"}},
			cd2: {ResultID: "r2", FileMatchInfo: fmi[cd2], Status: models.JobStatusCompleted, Revision: 5, Movie: &models.Movie{ID: "ABC-001"}},
			cd3: {ResultID: "r3", FileMatchInfo: fmi[cd3], Status: models.JobStatusFailed, Revision: 2},
		}, fmi)
		st.RebuildIndexes()
		assert.Equal(t, map[string]uint64{cd2: 5}, familySiblingRevisions(st, cd1, "ABC-001"))
	})
}

type g2StagingGen struct {
	stageErr  error
	stageNil  bool
	commitErr error
	discarded *int
}

func (g *g2StagingGen) GeneratePoster(context.Context, string, *models.Movie) error {
	return errors.New("legacy")
}
func (g *g2StagingGen) StagePoster(_ context.Context, _ string, m *models.Movie) (*poster.StagedPoster, error) {
	if g.stageErr != nil {
		return nil, g.stageErr
	}
	if g.stageNil {
		return nil, nil
	}
	return poster.NewStagedPosterHandleForTest("", m.ID+".stage-x", m.ID, ""), nil
}
func (g *g2StagingGen) CommitStagedPoster(*models.Movie, *poster.StagedPoster) error {
	return g.commitErr
}
func (g *g2StagingGen) DiscardStaged(*poster.StagedPoster) {
	if g.discarded != nil {
		*g.discarded++
	}
}

func TestRescrape_PosterStagingAndStatusMethods(t *testing.T) {
	for _, tc := range []struct {
		name      string
		id        string
		files     map[string]string
		legacyErr error
		stageErr  error
		stageNil  bool
		commitErr error
		wantFence bool
		wantGen   bool
		wantPErr  string
		wantDisc  int
	}{
		{"stage fail", "STG-1", nil, nil, errors.New("stage wedge"), false, nil, false, true, "stage wedge", 0},
		{"staged nil", "STG-2", nil, nil, nil, true, nil, false, false, "", 0},
		{"witness fence", "DSC-1", map[string]string{"DSC-1.jpg": "old", ".promote-DSC-1.json": "{}"}, nil, nil, false, nil, true, false, "", 1},
		{"legacy gen err", "LEG-1", nil, errors.New("legacy wedge"), nil, false, nil, false, true, "legacy wedge", 0},
		{"commit fail", "CF-9", nil, nil, nil, false, errors.New("promote wedge"), false, true, "promote wedge", 1},
	} {
		fs, jobID := afero.NewMemMapFs(), models.NewJobID()
		dir := mkPosterDir(t, fs, "/tmp", jobID.String(), tc.files)
		st := resultstore.New(1, []string{"f1.mp4"})
		seedFamilyResult(st, "f1.mp4", "res-"+tc.id, tc.id, "")
		disc := 0
		var gen poster.PosterGenerator = &g2StagingGen{stageErr: tc.stageErr, stageNil: tc.stageNil, commitErr: tc.commitErr, discarded: &disc}
		if tc.legacyErr != nil {
			gen = funcPosterGen{fn: func(context.Context, string, *models.Movie) error { return tc.legacyErr }}
		}
		res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
			WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: tc.id}, Status: scrape.StatusCompleted}},
			ResultMap: st, JobID: jobID, PosterGen: gen, Fs: fs, TempDir: "/tmp",
		}, RescrapeCmd{MovieID: tc.id, FilePath: "f1.mp4"})
		if tc.wantFence {
			var cfe *EditAdmissionConflictError
			require.ErrorAs(t, err, &cfe)
			assert.Equal(t, tc.wantDisc, disc)
			b, _ := afero.ReadFile(fs, filepath.Join(dir, tc.id+".jpg"))
			assert.Equal(t, "old", string(b))
			continue
		}
		require.NoError(t, err)
		assert.Equal(t, models.RescrapeStatusSuccess, res.Status)
		cur, _ := st.GetMovieResult("f1.mp4")
		assert.Equal(t, tc.wantGen, cur.PosterGenerated)
		if tc.wantPErr != "" {
			assert.Contains(t, *cur.PosterError, tc.wantPErr)
		}
		assert.Equal(t, tc.wantDisc, disc)
	}

	assert.Equal(t, "", models.RescrapeStatus("").String())
	for _, st := range []models.RescrapeStatus{models.RescrapeStatusSuccess, models.RescrapeStatusFailed, models.RescrapeStatusGone, models.RescrapeStatusConflict} {
		d, err := json.Marshal(st)
		require.NoError(t, err)
		var g models.RescrapeStatus
		require.NoError(t, json.Unmarshal(d, &g))
		require.Equal(t, st, g)
		v, err := st.Value()
		require.NoError(t, err)
		require.Equal(t, st.String(), v)
		require.NoError(t, g.Scan(st.String()))
		require.Equal(t, st, g)
	}
	var g models.RescrapeStatus
	require.NoError(t, json.Unmarshal([]byte(`"unknown"`), &g))
	require.Error(t, json.Unmarshal([]byte(`42`), &g))
	require.NoError(t, g.Scan(nil))
	require.NoError(t, g.Scan([]byte("success")))
	require.ErrorContains(t, g.Scan(42), "RescrapeStatus")
}
