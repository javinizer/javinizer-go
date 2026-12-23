package batch

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/mattn/go-sqlite3"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func previewCastView(m *models.Movie, version string) *contracts.MovieView {
	v := contracts.MovieViewFromModel(m)
	v.CastVersion = version
	return v
}

func TestBatchExcludeAndRescrapeValidationLimits(t *testing.T) {
	rt := testkit.GetTestRuntime(createTestDeps(t, config.DefaultConfig(nil, nil), ""))
	r := gin.New()
	r.POST("/batch/:id/movies/batch-exclude", batchExcludeMovies(rt))
	r.POST("/batch/:id/movies/batch-rescrape", batchRescrapeMovies(rt))
	tooManyEx, tooManyRe := make([]string, bulkExcludeMaxMovies+1), make([]string, 101)
	for i := range tooManyEx {
		tooManyEx[i] = "MOV-001"
	}
	for i := range tooManyRe {
		tooManyRe[i] = "MOV-001"
	}
	for _, tc := range []struct {
		path, substr string
		body         any
	}{
		{"/batch/some-job/movies/batch-exclude", "must not be empty", contracts.BatchExcludeRequest{ResultIDs: []string{}}},
		{"/batch/job1/movies/batch-exclude", "", "not json"},
		{"/batch/some-job/movies/batch-exclude", "must not exceed", contracts.BatchExcludeRequest{ResultIDs: tooManyEx}},
		{"/batch/some-job/movies/batch-rescrape", "must not exceed", contracts.BulkRescrapeRequest{MovieIDs: tooManyRe}},
	} {
		assertStatusContains(t, doJSON(t, r, http.MethodPost, tc.path, tc.body), 400, tc.substr)
	}
}

func TestPosterEndpointsValidationAndErrors(t *testing.T) {
	chdirTemp(t)
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}, Scrapers: config.ScrapersConfig{UserAgent: "TestAgent"}}, "")
	rt := testkit.GetTestRuntime(deps)
	mkJob := func(mid, movieID string) *worker.BatchJob {
		j := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
		setJobStatus(j, models.JobStatusCompleted)
		setJobResult(j, "/path/to/file.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: mid}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: movieID, Title: "T"}})
		return j
	}
	jobBad, jobGood, jobEvil := mkJob("../../../etc", "../../../etc"), mkJob("TEST-001", "TEST-001"), mkJob("safemovie", "../../etc/passwd")
	rc := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(rt))
	cropBody := contracts.PosterCropRequest{Width: 100, Height: 100}
	for _, p := range []string{"/batch/job1/movies/../secret/poster-crop", "/batch/job1/results/..%2F..%2Fetc/poster-crop", "/batch/" + jobBad.GetID() + "/results/NONEXISTENT/poster-crop"} {
		assert.Equal(t, 404, doJSON(t, rc, http.MethodPost, p, cropBody).Code, p)
	}
	wc := doJSON(t, rc, http.MethodPost, "/batch/"+jobBad.GetID()+"/results/..%2F..%2F..%2Fetc/poster-crop", cropBody)
	assert.True(t, wc.Code == 400 || wc.Code == 404)

	ru := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt))
	req := contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"}
	assert.Equal(t, 400, doJSON(t, ru, http.MethodPost, "/batch/some-job/results/ABC-123/poster-from-url", "not json").Code)
	for _, p := range []string{"/batch/some-id/movies/../etc/passwd/poster-from-url", "/batch/some-job/results/..%2Fetc%2Fpasswd/poster-from-url", "/batch/" + jobGood.GetID() + "/results/NONEXISTENT/poster-from-url"} {
		assert.Equal(t, 404, doJSON(t, ru, http.MethodPost, p, req).Code, p)
	}
	ws := doJSON(t, ru, http.MethodPost, "/batch/"+jobGood.GetID()+"/results/TEST-001/poster-from-url", contracts.PosterFromURLRequest{URL: "http://169.254.169.254/latest/meta-data/"})
	assert.True(t, ws.Code == 400 || ws.Code == 502)
	assertStatusContains(t, doJSON(t, ru, http.MethodPost, "/batch/"+jobEvil.GetID()+"/results/safemovie/poster-from-url", req), 400, "invalid movie ID")
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
	defer ts.Close()
	assert.Equal(t, 400, doJSON(t, ru, http.MethodPost, "/batch/"+jobGood.GetID()+"/results/TEST-001/poster-from-url", contracts.PosterFromURLRequest{URL: ts.URL + "/poster.jpg"}).Code)
	handler := updateBatchMoviePosterFromURL(rt)
	for _, rid := range []string{"", ".", "../etc/passwd", "sub/movie"} {
		c, cw := newGinCtx(t)
		c.Params, c.Request = gin.Params{{Key: "id", Value: "test-job"}, {Key: "resultId", Value: rid}}, httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"url":"http://example.com/poster.jpg"}`))
		c.Request.Header.Set("Content-Type", "application/json")
		handler(c)
		assert.Equal(t, 404, cw.Code, rid)
	}
	rp := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(rt))
	assert.Equal(t, 400, doJSON(t, rp, http.MethodPatch, "/batch/"+jobGood.GetID()+"/results/ABC-123", "{bad").Code)
	assertStatusContains(t, doJSON(t, rp, http.MethodPatch, "/batch/"+jobGood.GetID()+"/results/NONEXISTENT", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "NONEXISTENT", Title: "Test"}}), 404, "not found in job")
}

func TestEditEndpoints_AdmissionAndDeleteAndRollback(t *testing.T) {
	cases := []struct {
		method, path string
		body         any
	}{
		{http.MethodPatch, "/batch/%s/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100"}}},
		{http.MethodPost, "/batch/%s/results/AAA-100/poster-crop", contracts.PosterCropRequest{Width: 10, Height: 10}},
		{http.MethodPost, "/batch/%s/results/AAA-100/poster-from-url", contracts.PosterFromURLRequest{URL: "https://x/p.jpg"}},
		{http.MethodPost, "/batch/%s/results/AAA-100/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}},
	}
	for _, state := range []string{"pending", "running-scrape", "running-unknown"} {
		for _, tc := range cases {
			_, job, r := newEditHardeningRouter(t, &config.Config{})
			if state != "pending" {
				setJobStatus(job, models.JobStatusRunning)
				if state == "running-scrape" {
					job.Lifecycle().SetCurrentPhase(string(worker.JobPhaseScrape))
				}
			}
			assert.Equal(t, 409, doJSON(t, r, tc.method, fmt.Sprintf(tc.path, job.GetID()), tc.body).Code, state+tc.path)
		}
	}
	for _, state := range []string{"completed", "running-apply"} {
		_, job, r := newEditHardeningRouter(t, &config.Config{})
		setJobStatus(job, models.JobStatusCompleted)
		if state == "running-apply" {
			setJobStatus(job, models.JobStatusRunning)
			job.Lifecycle().SetCurrentPhase(string(worker.JobPhaseApply))
		}
		assert.Equal(t, 200, doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100", Title: "x"}}).Code)
	}
	for _, phase := range []string{string(worker.JobPhaseScrape), string(worker.JobPhaseApply)} {
		_, job, r := newEditHardeningRouter(t, &config.Config{})
		setJobStatus(job, models.JobStatusRunning)
		job.Lifecycle().SetCurrentPhase(phase)
		assert.Equal(t, 409, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/AAA-100/exclude", nil).Code)
		assert.Equal(t, 409, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"AAA-100"}}).Code)
	}
	_, jok, rok := newEditHardeningRouter(t, &config.Config{})
	assert.Equal(t, 200, doJSON(t, rok, http.MethodPost, "/batch/"+jok.GetID()+"/results/AAA-100/exclude", nil).Code)

	deps := createTestDeps(t, &config.Config{}, "")
	jdel := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-100.mp4"})
	addMovieResult(jdel, "/path/to/AAA-100.mp4", "AAA-100", "")
	setJobStatus(jdel, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.DeleteJob(jdel.GetID()))
	assertStatusContains(t, doJSON(t, newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps))), http.MethodPatch, "/batch/"+jdel.GetID()+"/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100", Title: "x"}}), 410, "deleted")

	jtx := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-200.mp4"})
	addMovieResult(jtx, "/path/to/AAA-200.mp4", "AAA-200", "before")
	setJobStatus(jtx, models.JobStatusCompleted)
	require.NoError(t, deps.JobStore.PersistJobByID(jtx.GetID()))
	before, err := deps.Repos.JobRepo.FindByID(t.Context(), jtx.GetID())
	require.NoError(t, err)
	rp := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))
	orig := jobpersist.MarshalFn
	jobpersist.MarshalFn = func(any) ([]byte, error) { return nil, errors.New("forced encode failure") }
	w := doJSON(t, rp, http.MethodPatch, "/batch/"+jtx.GetID()+"/results/AAA-200", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-200", Title: "after"}})
	jobpersist.MarshalFn = orig
	after, err := deps.Repos.JobRepo.FindByID(t.Context(), jtx.GetID())
	res, gerr := jtx.Results().GetMovieResult("/path/to/AAA-200.mp4")
	require.True(t, w.Code == 500 && err == nil && gerr == nil && before.Results == after.Results && res.Movie.Title == "before")
	require.Equal(t, 200, doJSON(t, rp, http.MethodPatch, "/batch/"+jtx.GetID()+"/results/AAA-200", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-200", Title: "after"}}).Code)
	mv, err := deps.Repos.MovieRepo.FindByID(t.Context(), "AAA-200")
	require.True(t, err == nil && mv.Title == "after")
}

func TestPosterCropIdentityAndGeometry(t *testing.T) {
	_, j1, r1 := cropJobFixture(t, "P4-COV-001")
	rev := uint64(1)
	assert.Equal(t, 400, postCrop(t, r1, j1, "P4-COV-001", contracts.PosterCropRequest{Width: 100, Height: 100, ExpectedPosterRevision: &rev}).Code)

	d2, j2, r2 := cropJobFixture(t, "P4-COV-002")
	p2 := filepath.Join("data/temp/posters", j2.GetID(), "P4-COV-002-full.jpg")
	id2, err := assetidentity.Measure(d2.GetFs(), p2)
	require.NoError(t, err)
	d2.Fs = &brokenFS{Fs: d2.GetFs(), openFn: func(n string) (afero.File, error) {
		if n == p2 {
			return nil, errors.New("source identity read failed")
		}
		return nil, nil
	}}
	assertStatusContains(t, postCrop(t, r2, j2, "P4-COV-002", contracts.PosterCropRequest{Width: 100, Height: 100, ExpectedPosterRevision: &id2.Revision, ExpectedPosterFingerprint: id2.Fingerprint}), 409, "poster source identity unavailable")

	d3, j3, r3 := cropJobFixture(t, "P4-COV-003")
	p3 := filepath.Join("data/temp/posters", j3.GetID(), "P4-COV-003-full.jpg")
	id3, err := assetidentity.Measure(d3.GetFs(), p3)
	require.NoError(t, err)
	writeJPEGColor(t, p3+".replacement", 1000, 600, color.RGBA{R: 220, G: 30, B: 180, A: 255})
	rep, err := os.ReadFile(p3 + ".replacement")
	require.NoError(t, err)
	var opens atomic.Int32
	baseFS := d3.GetFs()
	d3.Fs = &brokenFS{Fs: baseFS, openFn: func(n string) (afero.File, error) {
		if n == p3 && opens.Add(1) == 2 {
			_ = afero.WriteFile(baseFS, n, rep, 0o644)
		}
		return nil, nil
	}}
	assertStatusContains(t, postCrop(t, r3, j3, "P4-COV-003", contracts.PosterCropRequest{Width: 400, Height: 600, ExpectedPosterRevision: &id3.Revision, ExpectedPosterFingerprint: strings.ToLower(id3.Fingerprint)}), 409, "changed during the crop")

	d4, j4, r4 := cropJobFixture(t, "CROPGEO-009")
	testkit.GetTestRuntime(d4).GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(d4.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
	})
	require.Equal(t, 200, postCrop(t, r4, j4, "CROPGEO-009", contracts.PosterCropRequest{Width: 400, Height: 600}).Code)
	require.NotNil(t, storedMovie(t, d4, j4, "/path/to/CROPGEO-009.mp4").Poster.PosterCropBounds)
	ts := seedImgServer(t)
	require.Equal(t, 200, postFromURLRequest(t, r4, j4, "CROPGEO-009", ts.URL+"/poster.jpg").Code)
	st := storedMovie(t, d4, j4, "/path/to/CROPGEO-009.mp4")
	assert.True(t, st.Poster.PosterURL == ts.URL+"/poster.jpg" && st.Poster.PosterCropBounds == nil && !st.Poster.PosterCropSourceFull)

	d5, j5, r5, ts5 := fromURLFixtureRealJob(t, "P2URL-2")
	require.Equal(t, 200, postFromURLRequest(t, r5, j5, "P2URL-2", ts5.URL+"/pic.jpg").Code)
	dir := filepath.Join("data/temp", "posters", j5.GetID())
	first, _ := afero.ReadFile(d5.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"))
	require.NoError(t, afero.WriteFile(d5.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"), []byte("SENTINEL-OLD"), 0o644))
	require.Equal(t, 200, postFromURLRequest(t, r5, j5, "P2URL-2", ts5.URL+"/pic.jpg?v=2").Code)
	second, _ := afero.ReadFile(d5.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"))
	require.True(t, string(second) != "SENTINEL-OLD" && len(first) == len(second))
	entries, _ := afero.ReadDir(d5.GetFs(), dir)
	for _, e := range entries {
		for _, tok := range []string{".stage-", ".bak", ".promote-", ".evict-"} {
			assert.NotContains(t, e.Name(), tok)
		}
	}

	d6, j6, r6 := cropJobFixture(t, "CROPGEO-007")
	require.Equal(t, 200, postCrop(t, r6, j6, "CROPGEO-007", contracts.PosterCropRequest{X: 100, Y: 60, Width: 400, Height: 540}).Code)
	body := `{"movie":{"code":"CROPGEO-007","id":"CROPGEO-007","title":"Synced Save","poster_url":"https://cdn.example/poster.jpg","cover_url":"https://cdn.example/cover.jpg","should_crop_poster":false,"poster_crop_bounds":{"x":0.1,"y":0.1,"width":0.4,"height":0.9,"source_aspect":1.6666666666666667},"poster_crop_source_full":true}}`
	require.Equal(t, 200, doJSON(t, r6, http.MethodPatch, "/batch/"+j6.GetID()+"/results/CROPGEO-007", body).Code)
	s6 := storedMovie(t, d6, j6, "/path/to/CROPGEO-007.mp4")
	require.True(t, s6.Poster.PosterCropBounds != nil && s6.Title == "Synced Save" && s6.Poster.PosterCropSourceFull)
	assert.InDelta(t, 0.4, s6.Poster.PosterCropBounds.Width, 1e-9)
}

func TestBatchMovieSaveCollisionRelink(t *testing.T) {
	setup := func(t *testing.T, id string) (*suppressionFixture, models.Actress, models.CreditCollision, string) {
		t.Helper()
		f := newSuppressionFixtureWithConfig(t, 1, config.DefaultConfig(nil, nil))
		src, tgt := models.Actress{FirstName: "Source", LastName: "Legacy", Verified: true, Origin: "user"}, models.Actress{FirstName: "Target", LastName: "Canonical", Verified: true, Origin: "user"}
		require.NoError(t, f.deps.Repos.DB.Create(&src).Error)
		require.NoError(t, f.deps.Repos.DB.Create(&tgt).Error)
		require.NoError(t, f.deps.Repos.DB.Create(&models.Movie{ContentID: id, ID: id, Title: "Before"}).Error)
		credit := models.MovieCredit{MovieContentID: id, ActressID: src.ID, CreditedName: src.FullName(), Origin: string(models.CreditOriginScrape)}
		require.NoError(t, f.deps.Repos.DB.Create(&credit).Error)
		require.NoError(t, f.deps.Repos.DB.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", id, src.ID).Error)
		col := models.CreditCollision{MovieContentID: id, CreditID: credit.ID, Field: models.CreditFieldIdentityLink, ReportedValue: src.FullName(), CanonicalValue: tgt.FullName(), Status: models.CollisionStatusOpen}
		require.NoError(t, f.deps.Repos.DB.Create(&col).Error)
		fp := "/path/to/" + id + ".mp4"
		job := f.deps.JobStore.CreateJobBatch([]string{fp})
		setJobStatus(job, models.JobStatusCompleted)
		setJobResult(job, fp, &resultstore.MovieResult{ResultID: id, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: id}, Status: models.JobStatusCompleted, Movie: &models.Movie{ContentID: id, ID: id, Title: "Before", Actresses: []models.Actress{src}}})
		f.job = job
		return f, tgt, col, fp
	}
	f, tgt, col, fp := setup(t, "PR260-STALE-SAVE")
	before := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, f.router, http.MethodGet, "/batch/"+f.job.GetID()+"?include_data=true", nil))
	stale, rev := before.Results[fp].Movie, before.Results[fp].Revision
	postJSON[map[string]any](t, f.router, "/actresses/collisions/"+strconv.FormatUint(uint64(col.ID), 10)+"/resolve", map[string]any{"resolution": models.CollisionResolutionReassign, "target_actress_id": tgt.ID})
	live, _ := f.job.Results().GetMovieResult(fp)
	require.True(t, shouldPreserveCachedActresses(contracts.MovieViewToModel(stale), live.Movie))
	stale.Title = "After relink"
	raw, _ := json.Marshal(stale)
	var meta map[string]any
	_ = json.Unmarshal(raw, &meta)
	delete(meta, "actresses")
	require.Equal(t, 200, doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/PR260-STALE-SAVE", map[string]any{"movie": meta, "expected_result_revision": rev}).Code)
	mv, err := f.deps.Repos.MovieRepo.FindByContentID(t.Context(), "PR260-STALE-SAVE")
	credits, cerr := database.NewMovieCreditRepository(f.deps.Repos.DB).ListByMovie(t.Context(), "PR260-STALE-SAVE")
	require.True(t, err == nil && cerr == nil && mv.Title == "After relink" && mv.Actresses[0].ID == tgt.ID && len(credits) == 1 && credits[0].ActressID == tgt.ID)

	f2, tgt2, col2, fp2 := setup(t, "PR260-STALE-CAST")
	b2 := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, f2.router, http.MethodGet, "/batch/"+f2.job.GetID()+"?include_data=true", nil))
	stale2, rev2 := b2.Results[fp2].Movie, b2.Results[fp2].Revision
	stale2.Actresses[0].FirstName, stale2.Title = "Edited stale source", "Stale title"
	postJSON[map[string]any](t, f2.router, "/actresses/collisions/"+strconv.FormatUint(uint64(col2.ID), 10)+"/resolve", map[string]any{"resolution": models.CollisionResolutionReassign, "target_actress_id": tgt2.ID})
	amb := *stale2
	amb.CastVersion = ""
	assertStatusContains(t, doJSON(t, f2.router, http.MethodPatch, "/batch/"+f2.job.GetID()+"/results/PR260-STALE-CAST", contracts.UpdateMovieRequest{Movie: &amb, ExpectedResultRevision: &rev2}), 409, "refresh")
	assert.Equal(t, 409, doJSON(t, f2.router, http.MethodPatch, "/batch/"+f2.job.GetID()+"/results/PR260-STALE-CAST", contracts.UpdateMovieRequest{Movie: stale2, ExpectedResultRevision: &rev2}).Code)
	fresh := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, f2.router, http.MethodGet, "/batch/"+f2.job.GetID()+"?include_data=true", nil)).Results[fp2].Movie
	fresh.Actresses[0].FirstName, fresh.Title = "Fresh intentional", "Fresh title"
	require.Equal(t, 200, doJSON(t, f2.router, http.MethodPatch, "/batch/"+f2.job.GetID()+"/results/PR260-STALE-CAST", contracts.UpdateMovieRequest{Movie: fresh, ExpectedResultRevision: &rev2}).Code)
	mv2, err := f2.deps.Repos.MovieRepo.FindByContentID(t.Context(), "PR260-STALE-CAST")
	require.True(t, err == nil && mv2.Title == "Fresh title" && mv2.Actresses[0].FirstName == "Fresh intentional")
}

func TestResolvePosterIDAndAuthorityAndRefresh(t *testing.T) {
	emptyLookup := &stubBatchJob{}
	for _, tc := range []struct {
		id, want string
		lookup   movieResultFinder
		wantErr  bool
	}{
		{"ABC-123", "ABC-123", emptyLookup, false},
		{"abc-123", "ABC-123", &stubBatchJob{findMovieResultFn: func(string) (*resultstore.MovieResult, error) {
			return &resultstore.MovieResult{Movie: &models.Movie{ID: "ABC-123"}}, nil
		}}, false},
		{"../../../etc/passwd", "", emptyLookup, true},
		{"", "", emptyLookup, true},
		{".", "", emptyLookup, true},
		{"TEST-001", "TEST-001", &stubBatchJob{findMovieResultFn: func(string) (*resultstore.MovieResult, error) {
			return &resultstore.MovieResult{Movie: &models.Movie{}}, nil
		}}, false},
		{"TEST-002", "TEST-002", emptyLookup, false},
		{"TEST-003", "TEST-003", &stubBatchJob{findMovieResultFn: func(string) (*resultstore.MovieResult, error) { return &resultstore.MovieResult{}, nil }}, false},
	} {
		got, err := resolvePosterID(tc.lookup, tc.id)
		assert.Equal(t, tc.wantErr, err != nil, tc.id)
		if !tc.wantErr {
			assert.Equal(t, tc.want, got, tc.id)
		}
	}
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-1", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CAN-7"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "AL-7"}})
	for _, tc := range []struct {
		id, want string
		err      bool
	}{{"AL-7", "CAN-7", false}, {"UNINDEXED", "UNINDEXED", false}, {"../evil", "", true}} {
		got, err := resolvePosterID(store, tc.id)
		assert.True(t, (err != nil) == tc.err && (tc.err || got == tc.want))
	}
	store2 := resultstore.New(1, []string{"/f/b.mp4"})
	store2.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{ResultID: "res-2", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "a/b"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "K-2"}})
	_, err := resolvePosterID(store2, "K-2")
	require.Error(t, err)

	deps := createTestDeps(t, &config.Config{}, "")
	a := models.Actress{FirstName: "Current", LastName: "Performer", Verified: true, Origin: "user"}
	require.NoError(t, deps.Repos.DB.Create(&a).Error)
	m := models.Movie{ContentID: "CONTENT-401", ID: "CANONICAL-401", Title: "Current"}
	require.NoError(t, deps.Repos.DB.Create(&m).Error)
	require.NoError(t, deps.Repos.DB.Create(&models.MovieCredit{MovieContentID: m.ContentID, ActressID: a.ID, CreditedName: "Current Credit"}).Error)
	require.NoError(t, deps.Repos.DB.Exec("INSERT INTO movie_actresses (movie_content_id, actress_id) VALUES (?, ?)", m.ContentID, a.ID).Error)
	job := deps.JobStore.CreateJobBatch([]string{"part1.mp4", "part2.mp4"})
	for i, p := range []string{"part1.mp4", "part2.mp4"} {
		setJobResult(job, p, &resultstore.MovieResult{ResultID: p, Revision: uint64(i + 1), FileMatchInfo: models.FileMatchInfo{MovieID: "MATCHER-ALIAS", PartNumber: i + 1}, Movie: &models.Movie{ContentID: m.ContentID, ID: m.ID, Actresses: []models.Actress{{FirstName: "Stale"}}}})
	}
	c, w := newGinCtx(t)
	c.Request = httptest.NewRequest(http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil)
	getBatchJobFull(nil, deps, c, job.GetID())
	require.True(t, w.Code == 200 && strings.Contains(w.Body.String(), "Current") && !strings.Contains(w.Body.String(), "Stale"))

	ctx, boom := context.Background(), errors.New("read failed")
	hit := &models.Movie{ContentID: "content-hit", ID: "CONTENT-HIT"}
	for _, fn := range []func() (*models.Movie, error){
		func() (*models.Movie, error) { return findAuthoritativeMovie(ctx, nil, &models.Movie{}, "") },
		func() (*models.Movie, error) { return findAuthoritativeMovie(ctx, authorityLookupRepo{}, nil, "") },
	} {
		mv, e := fn()
		require.True(t, mv == nil && e == nil)
	}
	mv, e := findAuthoritativeMovie(ctx, authorityLookupRepo{findByContentID: func(context.Context, string) (*models.Movie, error) { return hit, nil }, findByID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound }}, &models.Movie{ContentID: "content-hit"}, "")
	require.True(t, e == nil && mv == hit)
	repo := authorityLookupRepo{
		findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound },
		findByID: func(_ context.Context, id string) (*models.Movie, error) {
			switch id {
			case "canonical":
				return &models.Movie{ID: "canonical"}, nil
			case "other":
				return &models.Movie{ID: "other"}, nil
			case "missing", "alias":
				return nil, database.ErrNotFound
			default:
				return nil, boom
			}
		},
	}
	for _, tc := range []struct {
		r       authorityLookupRepo
		in      *models.Movie
		alias   string
		wantID  string
		wantErr bool
	}{
		{repo, &models.Movie{ContentID: "content", ID: "canonical"}, "alias", "canonical", false},
		{repo, &models.Movie{ID: "missing"}, "missing", "", false},
		{repo, &models.Movie{ID: "broken"}, "alias", "", true},
		{authorityLookupRepo{findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, boom }}, &models.Movie{ContentID: "content"}, "", "", true},
		{repo, &models.Movie{}, "alias", "", false},
		{repo, &models.Movie{}, "other", "other", false},
		{repo, &models.Movie{}, "boom", "", true},
	} {
		got, err := findAuthoritativeMovie(ctx, tc.r, tc.in, tc.alias)
		assert.Equal(t, tc.wantErr, err != nil)
		if !tc.wantErr && tc.wantID != "" {
			assert.Equal(t, tc.wantID, got.ID)
		} else if !tc.wantErr {
			assert.Nil(t, got)
		}
	}

	cids, kids := movieProjectionLookupIDs(nil, "alias")
	pm, amb := projectionMovieByCanonicalID(nil, "")
	require.True(t, cids == nil && kids == nil && pm == nil && !amb && projectionMovieByContentID(nil, "alias") == nil && projectionMovieByContentID(&database.AuthoritativeMovieProjection{}, "alias") == nil && findAuthoritativeMovieProjection(nil, &models.Movie{}, "") == nil && findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{}, nil, "") == nil)
	content, canonical, alias := &models.Movie{ContentID: "content", ID: "CONTENT"}, &models.Movie{ContentID: "cc", ID: "canonical"}, &models.Movie{ContentID: "ac", ID: "alias"}
	proj := &database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"content": content}, ByCanonicalID: map[string]*models.Movie{"canonical": canonical, "alias": alias}}
	require.Same(t, content, findAuthoritativeMovieProjection(proj, &models.Movie{ContentID: "content", ID: "canonical"}, "alias"))
	require.Same(t, canonical, findAuthoritativeMovieProjection(proj, &models.Movie{ID: "canonical"}, "alias"))
	require.Same(t, alias, findAuthoritativeMovieProjection(proj, &models.Movie{ID: "missing"}, "alias"))
	require.Nil(t, findAuthoritativeMovieProjection(proj, &models.Movie{ID: "missing"}, "missing"))
	colCanon := &models.Movie{ContentID: "cc", ID: "collision"}
	require.Same(t, colCanon, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"collision": {ContentID: "collision", ID: "other"}}, ByCanonicalID: map[string]*models.Movie{"collision": colCanon}}, &models.Movie{ID: "missing"}, "collision"))
	ambProj := &database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"alias": {ContentID: "alias", ID: "safe"}}, ByCanonicalID: map[string]*models.Movie{"alias": {ContentID: "safe", ID: "alias"}}, AmbiguousCanonicalIDs: map[string]struct{}{"duplicate": {}}}
	require.Nil(t, findAuthoritativeMovieProjection(ambProj, &models.Movie{ID: "duplicate"}, "alias"))
	ambProj.AmbiguousCanonicalIDs["alias"] = struct{}{}
	require.Nil(t, findAuthoritativeMovieProjection(ambProj, &models.Movie{ID: "missing"}, "alias"))
	require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"content": {ContentID: "wrong"}}}, &models.Movie{ContentID: "content"}, ""))
	require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByCanonicalID: map[string]*models.Movie{"alias": {ID: "wrong"}}}, &models.Movie{}, "alias"))

	jfail := deps.JobStore.CreateJobBatch([]string{"failure.mp4"})
	setJobResult(jfail, "failure.mp4", &resultstore.MovieResult{Movie: &models.Movie{ContentID: "PR260-canceled-get", ID: "PR260-canceled-get", Title: "snapshot"}, FileMatchInfo: models.FileMatchInfo{MovieID: "PR260-canceled-get"}})
	cctx, cancel := context.WithCancel(context.Background())
	cancel()
	cf, wf := newGinCtx(t)
	cf.Request = httptest.NewRequest(http.MethodGet, "/batch/"+jfail.GetID()+"?include_data=true", nil).WithContext(cctx)
	getBatchJobFull(nil, deps, cf, jfail.GetID())
	require.True(t, wf.Code == 500 && strings.Contains(wf.Body.String(), "failed to refresh batch movie projections") && !strings.Contains(wf.Body.String(), "snapshot") && strings.Contains(wf.Body.String(), "canceled"))
	warn := "Translation (Google Translate (free)): rate limited - retry later"
	mr := &resultstore.MovieResult{ResultID: "r-1", FileMatchInfo: models.FileMatchInfo{Path: "/v/IPX-900.mp4", MovieID: "IPX-900"}, Status: models.JobStatusCompleted, OrchestrationState: models.OrchestrationState{TranslationWarning: &warn, TranslationWarningCode: "rate_limited"}}
	assert.True(t, movieResultToResponse(nil, nil) == nil && movieResultToSlimResponse(nil, nil) == nil && movieResultToResponse(mr, nil).TranslationWarning == warn && movieResultToResponse(mr, nil).TranslationWarningCode == "rate_limited" && movieResultToSlimResponse(mr, nil).TranslationWarningCode == "rate_limited")
}

func TestReviewActressOrderAndNestedRenameAndCredits(t *testing.T) {
	t.Run("actress order", func(t *testing.T) {
		deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS:EN,LAST>"), "")
		cast := []models.Actress{{FirstName: "Rio", LastName: "Sakamoto", Verified: true, Origin: "user"}, {FirstName: "Kozue", LastName: "Minami", Verified: true, Origin: "user"}}
		require.NoError(t, deps.Repos.DB.Create(&cast).Error)
		stored, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "mism00459", ID: "MISM-459", Title: "Order", Actresses: cast})
		require.NoError(t, err)
		job := deps.JobStore.CreateJobBatch([]string{"MISM-459.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		setJobResult(job, "MISM-459.mp4", &resultstore.MovieResult{ResultID: "order", Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "MISM-459.mp4", MovieID: stored.ID}, Movie: stored, PersistedMovie: true})
		r, rt := gin.New(), testkit.GetTestRuntime(deps)
		r.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
		r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
		p, rev := "/batch/"+job.GetID()+"/results/order", uint64(1)
		view := contracts.MovieViewFromModel(stored)
		view.ActressOrder, view.Actresses = "manual", contracts.ActressViewSliceFromModels([]models.Actress{cast[1], cast[0]})
		view.Credits[0].OverrideName, view.Credits[0].UserOverride = "Not writable", true
		require.Equal(t, "Minami Kozue, Sakamoto Rio", postJSON[contracts.DisplayTitlePreviewResponse](t, r, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view}).DisplayTitle)
		savedResp := mustUnmarshal[contracts.MovieResponse](t, doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev}))
		rev, saved := *savedResp.Revision, savedResp.Movie
		require.True(t, saved.DisplayTitle == "Minami Kozue, Sakamoto Rio" && *saved.Credits[0].ManualOrder == 1 && *saved.Credits[1].ManualOrder == 0)
		assert.True(t, doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view}).Code == 409 && doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev}).Code == 409)
		bad := *saved
		bad.ActressOrder, bad.Actresses = "manual", nil
		assert.True(t, doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: &bad}).Code == 400 && doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: &bad, ExpectedResultRevision: &rev}).Code == 400)
		saved.ActressOrder = "reset"
		require.Equal(t, "Sakamoto Rio, Minami Kozue", postJSON[contracts.DisplayTitlePreviewResponse](t, r, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: saved}).DisplayTitle)
		reset := mustUnmarshal[contracts.MovieResponse](t, doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: saved, ExpectedResultRevision: &rev})).Movie
		require.True(t, reset.Credits[0].ManualOrder == nil && reset.Credits[1].ManualOrder == nil)
	})
	t.Run("nested rename rejects empty names atomically", func(t *testing.T) {
		for _, mode := range []string{"id-only", "empty", "whitespace", "thumbnail"} {
			deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
			actors := []models.Actress{{FirstName: "First", LastName: "Actor", Origin: "scraper"}, {JapaneseName: "名前", Verified: true, Origin: "user"}}
			require.NoError(t, deps.Repos.DB.Create(&actors).Error)
			movie, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "EMPTY-NAME-1", ID: "EMPTY-NAME-1", Title: "Stored title", Actresses: actors})
			require.NoError(t, err)
			contender := models.Actress{FirstName: "Accepted rename", LastName: "Actor", Origin: "scraper"}
			require.NoError(t, deps.Repos.DB.Create(&contender).Error)
			require.NoError(t, deps.Repos.DB.Create(&models.ActressTranslation{ActressID: actors[0].ID, Language: "en", FirstName: "Translated"}).Error)
			require.NoError(t, deps.Repos.DB.Create(&models.ActressAlias{AliasName: "Historical Actor", CanonicalName: actors[0].FullName()}).Error)
			require.NoError(t, deps.Repos.DB.Create(&models.CreditCollision{CreditID: movie.Credits[0].ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: contender.FullName(), CanonicalValue: actors[0].FullName(), Status: models.CollisionStatusOpen}).Error)
			job := deps.JobStore.CreateJobBatch([]string{"synthetic-part1.mp4", "synthetic-part2.mp4"})
			setJobStatus(job, models.JobStatusCompleted)
			for i, p := range []string{"synthetic-part1.mp4", "synthetic-part2.mp4"} {
				setJobResult(job, p, &resultstore.MovieResult{ResultID: fmt.Sprintf("part%d", i+1), Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: movie.ID, PartNumber: i + 1}, Movie: movie.Clone(), PersistedMovie: true})
			}
			r, rt := gin.New(), testkit.GetTestRuntime(deps)
			r.GET("/batch/:id", getBatchJob(rt))
			r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
			r.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
			r.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
			var resp struct {
				Results map[string]struct {
					Movie map[string]any `json:"movie"`
				} `json:"results"`
			}
			_ = json.Unmarshal(doJSON(t, r, http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil).Body.Bytes(), &resp)
			body, invalid := resp.Results["synthetic-part1.mp4"].Movie, map[string]any{"id": actors[1].ID}
			if mode != "id-only" {
				blank := ""
				if mode == "whitespace" {
					blank = " \t\n\u3000"
				}
				invalid["first_name"], invalid["last_name"], invalid["japanese_name"] = blank, blank, blank
			}
			if mode == "thumbnail" {
				invalid["thumb_edited"], invalid["thumb_url"] = true, "new-thumb"
			}
			body["actresses"], body["title"] = []any{map[string]any{"id": actors[0].ID, "first_name": "Accepted rename", "last_name": "Actor"}, invalid}, "Must roll back"
			before := previewTableSnapshot(t, deps.Repos.DB)
			for _, ep := range []struct{ method, suffix string }{{http.MethodPost, "/display-title-preview"}, {http.MethodPost, "/preview"}, {http.MethodPatch, ""}} {
				assertStatusContains(t, doJSON(t, r, ep.method, "/batch/"+job.GetID()+"/results/part1"+ep.suffix, map[string]any{"movie": body, "operation_mode": "in-place", "expected_result_revisions": map[string]uint64{"part1": 1, "part2": 1}}), 400, fmt.Sprintf("actress %d must retain at least one non-empty name", actors[1].ID))
				require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
			}
		}
	})
	t.Run("credit echo preview matches save", func(t *testing.T) {
		for _, mode := range []string{"old echo", "legacy echo", "explicit restore"} {
			for _, omitCode := range []bool{false, true} {
				f := newSuppressionFixtureWithConfig(t, 2, newDisplayTitlePreviewConfig("<ACTORS>"))
				require.NoError(t, f.deps.Repos.DB.Model(&models.Actress{}).Where("id = ?", f.actress.ID).Updates(map[string]any{"name_key": "name canonical", "verified": false, "origin": "scrape"}).Error)
				baseline := f.stored(t)
				for i, p := range f.paths {
					setJobResult(f.job, p, &resultstore.MovieResult{ResultID: fmt.Sprintf("suppression-result-%d", i), Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: f.movie.ID}, Movie: baseline.Clone(), PersistedMovie: true})
				}
				rt := testkit.GetTestRuntime(f.deps)
				f.router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
				view := f.read(t).Results[f.paths[0]].Movie
				f.suppress(t)
				fresh := f.read(t)
				req := contracts.UpdateMovieRequest{Movie: view}
				if mode == "legacy echo" {
					view.CastVersion = ""
				} else if mode == "explicit restore" {
					view.CastVersion, req.ExpectedResultRevisions = fresh.Results[f.paths[0]].Movie.CastVersion, map[string]uint64{}
					for _, res := range fresh.Results {
						req.ExpectedResultRevisions[res.ResultID] = res.Revision
					}
				}
				if omitCode {
					view.Code = ""
				}
				view.Title, view.Actresses[0].NameKey, view.Actresses[0].Verified, view.Actresses[0].Origin = "Edited title", "forged", true, "forged"
				view.Credits[0].Suppressed, view.Credits[0].OverrideName = false, "forged override"
				before := previewTableSnapshot(t, f.deps.Repos.DB)
				proj := postJSON[contracts.DisplayTitlePreviewResponse](t, f.router, "/batch/"+f.job.GetID()+"/results/suppression-result-0/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view})
				org, _, rerr := ResolvePreviewData(t.Context(), f.deps, f.job.GetID(), "suppression-result-0", contracts.OrganizePreviewRequest{Movie: view})
				fac, err := rt.Snapshot().WorkflowFactory()
				require.True(t, rerr == nil && err == nil && proj.DisplayTitle == fac.RenderDisplayTitle(t.Context(), org) && before == previewTableSnapshot(t, f.deps.Repos.DB))
				resp := f.patch(t, req, 200)
				saved := f.stored(t)
				require.True(t, saved.DisplayTitle == proj.DisplayTitle && resp.Movie.DisplayTitle == proj.DisplayTitle && saved.Credits[0].Suppressed == (mode != "explicit restore"))
			}
		}
	})
	t.Run("credit suppression multipart atomicity and dup cast", func(t *testing.T) {
		for _, fail := range []string{"none", "stale-sibling", "missing-sibling", "envelope"} {
			f := newSuppressionFixtureWithConfig(t, 2, config.DefaultConfig(nil, nil))
			old := f.read(t)
			f.suppress(t)
			req := contracts.UpdateMovieRequest{Movie: old.Results[f.paths[0]].Movie, ExpectedResultRevisions: map[string]uint64{"suppression-result-0": 1, "suppression-result-1": 1}}
			req.Movie.Code, req.Movie.Title = "", "Family after"
			want := 200
			switch fail {
			case "stale-sibling":
				req.ExpectedResultRevisions["suppression-result-1"], want = 0, 409
			case "missing-sibling":
				delete(req.ExpectedResultRevisions, "suppression-result-1")
				want = 409
			case "envelope":
				require.NoError(t, f.deps.Repos.DB.Exec("CREATE TRIGGER fail_suppression_envelope BEFORE UPDATE ON jobs BEGIN SELECT RAISE(ABORT, 'synthetic envelope failure'); END").Error)
				want = 500
			}
			resp := f.patch(t, req, want)
			require.True(t, f.stored(t).Credits[0].Suppressed)
			for _, p := range f.paths {
				res, _ := f.job.Results().GetMovieResult(p)
				if want == 200 {
					require.True(t, res.Revision == 2 && resp.Revisions[res.ResultID] == 2)
				} else {
					require.Equal(t, uint64(1), res.Revision)
				}
			}
		}
		f := newSuppressionFixtureWithConfig(t, 2, config.DefaultConfig(nil, nil))
		rt := testkit.GetTestRuntime(f.deps)
		f.router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
		f.router.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
		view := f.read(t).Results[f.paths[0]].Movie
		view.Actresses = append(view.Actresses, view.Actresses[0])
		view.Actresses[0].FirstName = "Temp"
		view.Actresses[1].FirstName, view.Actresses[1].LastName, view.Actresses[1].JapaneseName = "", "", ""
		req := map[string]any{"movie": view, "expected_result_revisions": map[string]uint64{"suppression-result-0": 1, "suppression-result-1": 1}, "operation_mode": "in-place"}
		before := previewTableSnapshot(t, f.deps.Repos.DB)
		for _, tc := range []struct{ m, s string }{{http.MethodPost, "/display-title-preview"}, {http.MethodPost, "/preview"}, {http.MethodPatch, ""}} {
			assert.True(t, doJSON(t, f.router, tc.m, "/batch/"+f.job.GetID()+"/results/suppression-result-0"+tc.s, req).Code == 400 && before == previewTableSnapshot(t, f.deps.Repos.DB))
		}
	})
}

func TestPreviewEndpointsAndErrors(t *testing.T) {
	deps := createTestDeps(t, newDisplayTitlePreviewConfig("<TITLE>"), "")
	job := deps.JobStore.CreateJobBatch([]string{"preview.mp4"})
	snap := &models.Movie{ContentID: "missing-content", ID: "missing-id", Title: "Snapshot", Credits: []models.MovieCredit{{CreditedName: "Authority"}}}
	setJobResult(job, "preview.mp4", &resultstore.MovieResult{ResultID: "result", Movie: snap.Clone()})
	m, rerr := authoritativePreviewMovie(context.Background(), deps, job.GetID(), "result", nil)
	require.True(t, rerr == nil && m.Credits[0].CreditedName == "Authority")
	m, rerr = authoritativePreviewMovie(context.Background(), deps, job.GetID(), "result", &contracts.MovieView{Title: "Edited"})
	require.True(t, rerr == nil && m.ID == snap.ID)
	_, rerr = authoritativePreviewMovie(context.Background(), deps, "missing-job", "result", nil)
	assert.Equal(t, 404, rerr.Status)
	_, rerr = authoritativePreviewMovie(context.Background(), deps, job.GetID(), "missing-result", nil)
	assert.Equal(t, 404, rerr.Status)
	assert.Equal(t, 404, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/missing-job/results/result/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: &contracts.MovieView{Title: "Edited"}}).Code)

	prevCfg := newDisplayTitlePreviewConfig("[<ID>] <TITLE>")
	prevCfg.Output.Template.FolderFormat, prevCfg.Output.Template.FileFormat, prevCfg.API.Security.AllowedDirectories = "<ID>", "<ID>", []string{"/output"}
	rt := testkit.GetTestRuntime(createTestDeps(t, prevCfg, ""))
	pr := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(rt))
	dr := newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
	assert.Equal(t, 400, doJSON(t, pr, http.MethodPost, "/batch/some-id/results/TEST-001/preview", "{bad json").Code)
	assertStatusContains(t, doJSON(t, pr, http.MethodPost, "/batch/nonexistent/results/TEST-001/preview", contracts.OrganizePreviewRequest{Destination: "/output"}), 404, "Job not found")
	assert.Equal(t, 400, doJSON(t, dr, http.MethodPost, "/api/v1/batch/test-id/results/ABC-001/display-title-preview", `{}`).Code)
	assert.Equal(t, 400, doJSON(t, dr, http.MethodPost, "/api/v1/batch/test-id/results/ABC-001/display-title-preview", `{not json`).Code)
	badDeps := createTestDeps(t, badRegexConfig(), "")
	bj := badDeps.JobStore.CreateJobBatch([]string{"preview.mp4"})
	setJobResult(bj, "preview.mp4", &resultstore.MovieResult{ResultID: "ABC-001", FileMatchInfo: models.FileMatchInfo{MovieID: "MKMP-094"}, Movie: &models.Movie{ID: "MKMP-094", ContentID: "MKMP-094", Title: "Stored"}})
	assert.Equal(t, 500, doJSON(t, newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(badDeps))), http.MethodPost, "/api/v1/batch/"+bj.GetID()+"/results/ABC-001/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: &contracts.MovieView{ID: "MKMP-094", Title: "Ayaka Tomoda"}}).Code)
	projectJobDisplayTitles(context.Background(), testkit.GetTestRuntime(badDeps), &worker.BatchJobStatus{ID: "job-no-factory", Status: models.JobStatusCompleted, Results: map[string]*resultstore.MovieResult{"a.mp4": {Movie: &models.Movie{ID: "IPX-535", Title: "Title"}}}}, &contracts.BatchJobResponse{Results: map[string]*contracts.BatchFileResult{"a.mp4": {Movie: &contracts.MovieView{ID: "IPX-535", Title: "Title", DisplayTitle: "Original"}}}})

	root := t.TempDir()
	fp := seedFile(t, filepath.Join(root, "IPX-535.mp4"), "unchanged video")
	cCfg := config.DefaultConfig(nil, nil)
	cCfg.API.Security.AllowedDirectories, cCfg.Output.Operation.OperationMode = []string{root}, "in-place"
	cDeps := createTestDeps(t, cCfg, "")
	cm := &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Authoritative title"}
	require.NoError(t, cDeps.Repos.MovieRepo.Create(context.Background(), cm))
	cj := createJobWithWF(cDeps, cCfg, []string{fp})
	setJobResult(cj, fp, &resultstore.MovieResult{ResultID: "preview-result", Revision: 7, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: cm.ID}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: cm.ID, ContentID: cm.ContentID, Title: "Stale"}})
	setJobStatus(cj, models.JobStatusCompleted)
	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	origRepo, reads := cDeps.Repos.MovieRepo, 0
	cDeps.Repos.MovieRepo = authorityProjectionRepo{
		authorityLookupRepo: authorityLookupRepo{
			MovieRepositoryInterface: origRepo, findByID: origRepo.FindByID,
			findByContentID: func(rctx context.Context, cid string) (*models.Movie, error) {
				reads++
				loaded, err := origRepo.FindByContentID(rctx, cid)
				cancel()
				return loaded, err
			},
		},
		findProjection: origRepo.(database.MovieProjectionRepositoryInterface).FindAuthoritativeProjections,
	}
	cw := doJSONCtx(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(cDeps))), cctx, http.MethodPost, "/batch/"+cj.GetID()+"/results/preview-result/preview", `{"operation_mode":"in-place"}`)
	ops, err := cDeps.Repos.BatchFileOpRepo.FindByBatchJobID(context.Background(), cj.GetID())
	require.True(t, err == nil && reads == 1 && cw.Code == 500 && len(ops) == 0 && mustUnmarshal[contracts.ErrorResponse](t, cw).Error == "Preview failed: context canceled")

	for _, mode := range []string{"no database", "persisted missing", "cast changed", "lookup failed", "rename failed", "upsert failed", "rollback failed", "invalid rename and rollback failed", "canceled"} {
		t.Run("cast_err/"+mode, func(t *testing.T) {
			ed := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
			a := models.Actress{FirstName: "Original", Verified: true, Origin: "user"}
			require.NoError(t, ed.Repos.DB.Create(&a).Error)
			authority, err := ed.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "ERROR-401", ID: "ERROR-401", Title: "Title", Actresses: []models.Actress{a}})
			require.NoError(t, err)
			baseline, cand := authority.Clone(), contracts.MovieViewToModel(contracts.MovieViewFromModel(authority))
			cand.Actresses[0].FirstName = "Edited"
			version, db, ctx, status := models.ActressCastVersion(authority.Actresses), ed.Repos.DB, t.Context(), 500
			switch mode {
			case "no database":
				db, status = nil, 503
			case "persisted missing":
				authority.ContentID, cand.ContentID, status = "MISSING", "MISSING", 409
			case "cast changed":
				require.NoError(t, db.Model(&models.Actress{}).Where("id=?", a.ID).Update("first_name", "Concurrent").Error)
				status = 409
			case "lookup failed":
				require.NoError(t, db.Exec("ALTER TABLE movies RENAME TO hidden_movies").Error)
			case "rename failed":
				require.NoError(t, db.Exec("CREATE TRIGGER deny_preview_rename BEFORE UPDATE ON actresses BEGIN SELECT RAISE(ABORT,'denied rename'); END").Error)
			case "upsert failed":
				require.NoError(t, db.Exec("CREATE TRIGGER deny_preview_movie BEFORE UPDATE OF title ON movies BEGIN SELECT RAISE(ABORT,'denied upsert'); END").Error)
			case "rollback failed", "invalid rename and rollback failed":
				if mode == "invalid rename and rollback failed" {
					cand.Actresses[0].FirstName, status = "", 400
				}
				pool, _ := db.DB.DB()
				pool.SetMaxOpenConns(1)
				conn, _ := pool.Conn(t.Context())
				_ = conn.Raw(func(c any) error {
					c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, _, _ string) int {
						if op == sqlite3.SQLITE_TRANSACTION && a == "ROLLBACK" {
							return sqlite3.SQLITE_DENY
						}
						return sqlite3.SQLITE_OK
					})
					return nil
				})
				_ = conn.Close()
			case "canceled":
				var cc context.CancelFunc
				ctx, cc = context.WithCancel(ctx)
				cc()
				status = 503
			}
			before := previewTableSnapshot(t, ed.Repos.DB)
			proj, rerr := previewProposedCast(ctx, db, authority, baseline, cand, previewCastView(cand, version), true)
			require.True(t, proj == nil && rerr.Status == status && before == previewTableSnapshot(t, ed.Repos.DB), rerr.Err)
		})
	}
	nd := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
	nAuth := &models.Movie{ContentID: "NEW-401", ID: "NEW-401", Title: "Title", Actresses: []models.Actress{}}
	nCand := nAuth.Clone()
	nCand.Actresses = []models.Actress{{FirstName: "New"}}
	nBefore := previewTableSnapshot(t, nd.Repos.DB)
	nProj, nErr := previewProposedCast(t.Context(), nd.Repos.DB, nAuth, nAuth, nCand, previewCastView(nCand, models.ActressCastVersion(nAuth.Actresses)), false)
	require.True(t, nErr == nil && len(nProj.Credits) == 1 && nProj.Credits[0].ActressID != 0 && nCand.Actresses[0].ID == 0 && nBefore == previewTableSnapshot(t, nd.Repos.DB))

	qd := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
	qa, qb := models.Actress{FirstName: "Original", Origin: "scraper"}, models.Actress{FirstName: "Edited", Origin: "scraper"}
	require.NoError(t, qd.Repos.DB.Create(&qa).Error)
	require.NoError(t, qd.Repos.DB.Create(&qb).Error)
	_, err = qd.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "REVIEW-CANDIDATE", ID: "REVIEW-CANDIDATE", Title: "Title", Actresses: []models.Actress{qa}})
	require.NoError(t, err)
	qAuth, _ := qd.Repos.MovieRepo.FindByContentID(t.Context(), "REVIEW-CANDIDATE")
	qj := qd.JobStore.CreateJobBatch([]string{"synthetic.mp4"})
	setJobStatus(qj, models.JobStatusCompleted)
	setJobResult(qj, "synthetic.mp4", &resultstore.MovieResult{ResultID: "candidate", Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "synthetic.mp4", MovieID: "REVIEW-CANDIDATE"}, Movie: qAuth, PersistedMovie: true})
	qr, qrt := gin.New(), testkit.GetTestRuntime(qd)
	qr.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(qrt))
	qr.PATCH("/batch/:id/results/:resultId", updateBatchMovie(qrt))
	qv := contracts.MovieViewFromModel(qAuth)
	qv.Actresses[0].FirstName, qv.Actresses[0].Verified, qv.Actresses[0].Origin, qv.Actresses[0].NameKey = "Edited", true, "user", "forged"
	qbBefore, qp, qRev := previewTableSnapshot(t, qd.Repos.DB), "/batch/"+qj.GetID()+"/results/candidate", uint64(1)
	qProj := postJSON[contracts.DisplayTitlePreviewResponse](t, qr, qp+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: qv})
	require.True(t, qbBefore == previewTableSnapshot(t, qd.Repos.DB) && doJSON(t, qr, http.MethodPatch, qp, contracts.UpdateMovieRequest{Movie: qv, ExpectedResultRevision: &qRev}).Code == 200)
	qStored, _ := qd.Repos.MovieRepo.FindByContentID(t.Context(), "REVIEW-CANDIDATE")
	require.True(t, qStored.Credits[0].Actress.AmbiguityQuarantined && qStored.DisplayTitle == qProj.DisplayTitle)

	for _, dest := range []string{`\\unc-policy.invalid\media`, `\\?\uNc\unc-policy.invalid\media`, `\??\UnC\unc-policy.invalid\media`, `\\.\unC\unc-policy.invalid\media`, `\\unc-policy.invalid`} {
		uRoot := t.TempDir()
		uSrc := seedFile(t, filepath.Join(uRoot, "IPX-535.mp4"), "unchanged source video")
		uCfg := config.DefaultConfig(nil, nil)
		uCfg.System.TempDir, uCfg.Output.Operation.OperationMode = filepath.Join(uRoot, "temp"), "organize"
		uCfg.API.Security.AllowedDirectories, uCfg.API.Security.AllowedUNCServers, uCfg.API.Security.AllowUNC = []string{uRoot, dest}, []string{"unc-policy.invalid"}, false
		ud := createTestDeps(t, uCfg, "")
		var statPaths []string
		ud.Fs = &brokenFS{Fs: afero.NewMemMapFs(), statFn: func(n string) (os.FileInfo, error) { statPaths = append(statPaths, n); return nil, os.ErrPermission }}
		uj := ud.JobStore.CreateJobBatch([]string{uSrc})
		setJobResult(uj, uSrc, &resultstore.MovieResult{ResultID: "preview-result", Revision: 7, FileMatchInfo: models.FileMatchInfo{Path: uSrc, MovieID: "IPX-535"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Unchanged title"}})
		setJobStatus(uj, models.JobStatusCompleted)
		uReads, uOrig := 0, ud.Repos.MovieRepo
		ud.Repos.MovieRepo = authorityLookupRepo{
			MovieRepositoryInterface: uOrig,
			findByContentID: func(ctx context.Context, id string) (*models.Movie, error) {
				uReads++
				return uOrig.FindByContentID(ctx, id)
			},
			findByID: func(ctx context.Context, id string) (*models.Movie, error) { uReads++; return uOrig.FindByID(ctx, id) },
		}
		ur := gin.New()
		g := ur.Group("")
		RegisterRoutes(g, g, testkit.GetTestRuntime(ud))
		uw := doJSON(t, ur, http.MethodPost, "/batch/"+uj.GetID()+"/results/preview-result/preview", contracts.OrganizePreviewRequest{Destination: dest, OperationMode: "organize"})
		uOps, _ := ud.Repos.BatchFileOpRepo.FindByBatchJobID(context.Background(), uj.GetID())
		require.True(t, uw.Code == 403 && mustUnmarshal[contracts.ErrorResponse](t, uw).Error == "Access denied to requested directory" && len(statPaths) == 0 && uReads == 0 && len(uOps) == 0)
	}
}

func TestProcessBulkRescrapeMovieAndDeleteBatchJob(t *testing.T) {
	out := processBulkRescrapeMovie(context.Background(), "batch-test", "MV-BM", &stubBatchJob{}, &contracts.BatchRescrapeRequest{Preset: "bogus"})
	assert.True(t, out.Status == models.RescrapeStatusFailed && strings.Contains(out.Error, "invalid merge options"))
	for _, tc := range []struct {
		status models.RescrapeStatus
		substr string
	}{{models.RescrapeStatusGone, "deleted during rescrape"}, {models.RescrapeStatusConflict, "Concurrent rescrape conflict"}} {
		out := processBulkRescrapeMovie(context.Background(), "batch-test", "ABC-123", &stubBatchJob{rescrapeFn: func(context.Context, worker.RescrapeCmd) (*worker.RescrapeResult, error) {
			return &worker.RescrapeResult{Status: tc.status}, nil
		}}, &contracts.BatchRescrapeRequest{})
		assert.True(t, out.Status == models.RescrapeStatusFailed && strings.Contains(out.Error, tc.substr))
	}
	for _, tc := range []struct {
		status models.JobStatus
		want   int
	}{{models.JobStatusCompleted, 200}, {models.JobStatusRunning, 400}} {
		deps := createTestDeps(t, &config.Config{}, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-700.mp4"})
		setJobStatus(job, tc.status)
		if tc.status == models.JobStatusRunning {
			defer setJobStatus(job, models.JobStatusCompleted)
		}
		assert.Equal(t, tc.want, performRequest(newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(deps))), http.MethodDelete, "/batch/"+job.GetID(), nil).Code)
	}
}

func TestUnnamedCreditProjectionThroughRealCollision(t *testing.T) {
	for _, force := range []bool{false, true} {
		cfg := newDisplayTitlePreviewConfig("<ACTORS>")
		cfg.Metadata.NFO.Feature.UseCreditedName = true
		f := newSuppressionFixtureWithConfig(t, 1, cfg)
		require.NoError(t, f.deps.Repos.DB.Model(&models.Actress{}).Where("id = ?", f.actress.ID).Updates(map[string]any{"first_name": "", "last_name": "", "japanese_name": "", "dmm_id": 741852}).Error)
		require.NoError(t, f.deps.Repos.DB.Model(&models.MovieCredit{}).Where("id = ?", f.credit.ID).Updates(map[string]any{"user_override": false, "override_name": "", "credited_name": "Reported Alias"}).Error)
		incoming := f.stored(t)
		incoming.Credits = []models.MovieCredit{{ActressID: f.actress.ID, CreditedName: "Reported Alias", Origin: "scrape", Source: "synthetic", Scraped: models.Actress{DMMID: 741852, FirstName: "Reported", LastName: "Alias"}}}
		_, err := f.deps.Repos.MovieRepo.Upsert(t.Context(), incoming)
		require.NoError(t, err)
		var cols []models.CreditCollision
		require.NoError(t, f.deps.Repos.DB.Where("credit_id = ? AND status = ?", f.credit.ID, models.CollisionStatusOpen).Find(&cols).Error)
		require.Len(t, cols, 1)
		if force {
			postJSON[map[string]any](t, f.router, fmt.Sprintf("/actresses/collisions/%d/resolve", cols[0].ID), map[string]any{"resolution": "keep_identity"})
		}
		stored := f.stored(t)
		require.Equal(t, force, stored.Credits[0].DisplayForceCanonical)
		f.router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(f.deps)))
		view, before := f.read(t).Results[f.paths[0]].Movie, previewTableSnapshot(t, f.deps.Repos.DB)
		preview := postJSON[contracts.DisplayTitlePreviewResponse](t, f.router, "/batch/"+f.job.GetID()+"/results/suppression-result-0/display-title-preview", map[string]any{"movie": view})
		fs := afero.NewMemMapFs()
		require.True(t, before == previewTableSnapshot(t, f.deps.Repos.DB) && nfo.NewGenerator(fs, &nfo.Config{Tagline: "<ACTORS>", UseCreditedName: true, UnknownActressMode: models.UnknownActressModeSkip}).GenerateAtPath(t.Context(), stored, "/fixture.nfo", "", nil) == nil)
		data, _ := afero.ReadFile(fs, "/fixture.nfo")
		var out struct {
			Actors []struct {
				Name string `xml:"name"`
			} `xml:"actor"`
			Tagline string `xml:"tagline"`
		}
		require.NoError(t, xml.Unmarshal(data, &out))
		require.True(t, len(out.Actors) == 1 && out.Actors[0].Name == "Reported Alias" && out.Actors[0].Name == preview.DisplayTitle && out.Actors[0].Name == out.Tagline)
	}
}
