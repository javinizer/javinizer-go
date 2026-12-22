package batch

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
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
	workermocks "github.com/javinizer/javinizer-go/internal/mocks/worker"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type fmtErrString string

func (e fmtErrString) Error() string { return string(e) }

type cropExpectedIdentityFailFs struct {
	afero.Fs
	target string
}

func (f *cropExpectedIdentityFailFs) Open(name string) (afero.File, error) {
	if name == f.target {
		return nil, errors.New("source identity read failed")
	}
	return f.Fs.Open(name)
}

type cropExpectedIdentityRotateFs struct {
	afero.Fs
	target      string
	replacement []byte
	opens       atomic.Int32
}

func (f *cropExpectedIdentityRotateFs) Open(name string) (afero.File, error) {
	if name == f.target && f.opens.Add(1) == 2 {
		_ = afero.WriteFile(f.Fs, name, f.replacement, 0o644)
	}
	return f.Fs.Open(name)
}

type stubMovieLookup struct {
	result   *resultstore.MovieResult
	filePath string
}

func (s *stubMovieLookup) FindFilePathsForMovieID(string) []string { return nil }
func (s *stubMovieLookup) FindMovieResultForMovieID(string) (*resultstore.MovieResult, error) {
	return s.result, nil
}
func (s *stubMovieLookup) GetMovieResultsForMovieID(string) []*resultstore.MovieResult { return nil }
func (s *stubMovieLookup) GetFileMatchInfosForMovieID(string) []models.FileMatchInfo   { return nil }
func (s *stubMovieLookup) GetFileResultByResultID(rid string) (*resultstore.MovieResult, string, bool) {
	if s.result != nil && s.result.ResultID == rid {
		return s.result, s.filePath, true
	}
	return nil, "", false
}
func (s *stubMovieLookup) GetProvenance(string) *resultstore.ProvenanceData { return nil }

type uncAdmissionFS struct {
	afero.Fs
	statPaths []string
}

func (fs *uncAdmissionFS) Stat(name string) (os.FileInfo, error) {
	fs.statPaths = append(fs.statPaths, name)
	return nil, os.ErrPermission
}

func previewCastView(m *models.Movie, version string) *contracts.MovieView {
	v := contracts.MovieViewFromModel(m)
	v.CastVersion = version
	return v
}

func TestBatchExcludeAndRescrapeValidationLimits(t *testing.T) {
	deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.POST("/batch/:id/movies/batch-exclude", batchExcludeMovies(rt))
	r.POST("/batch/:id/movies/batch-rescrape", batchRescrapeMovies(rt))

	tooManyEx := make([]string, bulkExcludeMaxMovies+1)
	tooManyRe := make([]string, 101)
	for i := range tooManyEx {
		tooManyEx[i] = "MOV-001"
	}
	for i := range tooManyRe {
		tooManyRe[i] = "MOV-001"
	}
	for _, tc := range []struct {
		name, path string
		body       any
		substr     string
	}{
		{"exclude empty", "/batch/some-job/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{}}, "must not be empty"},
		{"exclude invalid json", "/batch/job1/movies/batch-exclude", "not json", ""},
		{"exclude too many", "/batch/some-job/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: tooManyEx}, "must not exceed"},
		{"rescrape too many", "/batch/some-job/movies/batch-rescrape", contracts.BulkRescrapeRequest{MovieIDs: tooManyRe}, "must not exceed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doJSON(t, r, http.MethodPost, tc.path, tc.body)
			assert.Equal(t, 400, w.Code)
			if tc.substr != "" {
				assert.Contains(t, w.Body.String(), tc.substr)
			}
		})
	}
}

func TestPosterEndpointsValidationAndErrors(t *testing.T) {
	t.Run("crop dotdot, traversal, missing movie, bad movie ID", func(t *testing.T) {
		deps := createTestDeps(t, &config.Config{}, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		setJobResult(job, "/path/to/file.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "../../../etc"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "../../../etc", Title: "Bad"}})
		r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))
		body := contracts.PosterCropRequest{Width: 100, Height: 100}
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/job1/movies/../secret/poster-crop", body).Code)
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/job1/results/..%2F..%2Fetc/poster-crop", body).Code)
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/NONEXISTENT/poster-crop", body).Code)
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/..%2F..%2F..%2Fetc/poster-crop", body)
		assert.True(t, w.Code == 400 || w.Code == 404, "got %d", w.Code)
	})
	t.Run("from-url invalid json, traversal, missing, SSRF, bad movie ID", func(t *testing.T) {
		chdirTemp(t)
		deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}, Scrapers: config.ScrapersConfig{UserAgent: "TestAgent"}}, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/TEST-001.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		addMovieResult(job, "/path/to/TEST-001.mp4", "TEST-001", "Test")
		job2 := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
		setJobStatus(job2, models.JobStatusCompleted)
		setJobResult(job2, "/path/to/file.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/file.mp4", MovieID: "safemovie"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "../../etc/passwd", Title: "Evil"}})
		r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps)))
		req := contracts.PosterFromURLRequest{URL: "https://example.com/poster.jpg"}
		assert.Equal(t, 400, doJSON(t, r, http.MethodPost, "/batch/some-job/results/ABC-123/poster-from-url", "not json").Code)
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/some-id/movies/../etc/passwd/poster-from-url", req).Code)
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/some-job/results/..%2Fetc%2Fpasswd/poster-from-url", req).Code)
		assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/NONEXISTENT/poster-from-url", req).Code)
		w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/TEST-001/poster-from-url", contracts.PosterFromURLRequest{URL: "http://169.254.169.254/latest/meta-data/"})
		assert.True(t, w.Code == 400 || w.Code == 502, "got %d: %s", w.Code, w.Body.String())
		w = doJSON(t, r, http.MethodPost, "/batch/"+job2.GetID()+"/results/safemovie/poster-from-url", req)
		assert.Equal(t, 400, w.Code)
		assert.Contains(t, w.Body.String(), "invalid movie ID")
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }))
		defer ts.Close()
		assert.Equal(t, 400, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/TEST-001/poster-from-url", contracts.PosterFromURLRequest{URL: ts.URL + "/poster.jpg"}).Code)

		handler := updateBatchMoviePosterFromURL(testkit.GetTestRuntime(deps))
		for _, rid := range []string{"", ".", "../etc/passwd", "sub/movie"} {
			c, cw := newGinCtx(t)
			c.Params = gin.Params{{Key: "id", Value: "test-job"}, {Key: "resultId", Value: rid}}
			c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"url":"http://example.com/poster.jpg"}`))
			c.Request.Header.Set("Content-Type", "application/json")
			handler(c)
			assert.Equal(t, http.StatusNotFound, cw.Code, rid)
		}
	})
	t.Run("update movie invalid json and missing", func(t *testing.T) {
		deps := createTestDeps(t, &config.Config{}, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		r := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))
		assert.Equal(t, 400, doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/ABC-123", "{bad").Code)
		w := doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/NONEXISTENT", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "NONEXISTENT", Title: "Test"}})
		assert.Equal(t, 404, w.Code)
		assert.Contains(t, w.Body.String(), "not found in job")
	})
}

func TestEditEndpoints_AdmissionAndDeleteAndRollback(t *testing.T) {
	t.Run("scraping states return 409; completed and apply admitted", func(t *testing.T) {
		cases := []struct {
			name, method, path string
			body               any
		}{
			{"PATCH", http.MethodPatch, "/batch/%s/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100"}}},
			{"poster-crop", http.MethodPost, "/batch/%s/results/AAA-100/poster-crop", contracts.PosterCropRequest{Width: 10, Height: 10}},
			{"poster-from-url", http.MethodPost, "/batch/%s/results/AAA-100/poster-from-url", contracts.PosterFromURLRequest{URL: "https://x/p.jpg"}},
			{"field-override", http.MethodPost, "/batch/%s/results/AAA-100/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}},
		}
		for _, state := range []string{"pending", "running-scrape", "running-unknown"} {
			for _, tc := range cases {
				t.Run(state+"/"+tc.name, func(t *testing.T) {
					_, job, r := newEditHardeningRouter(t, &config.Config{})
					switch state {
					case "running-scrape":
						setJobStatus(job, models.JobStatusRunning)
						job.Lifecycle().SetCurrentPhase(string(worker.JobPhaseScrape))
					case "running-unknown":
						setJobStatus(job, models.JobStatusRunning)
					}
					assert.Equal(t, http.StatusConflict, doJSON(t, r, tc.method, fmt.Sprintf(tc.path, job.GetID()), tc.body).Code)
				})
			}
		}
		for _, state := range []string{"completed", "running-apply"} {
			_, job, r := newEditHardeningRouter(t, &config.Config{})
			setJobStatus(job, models.JobStatusCompleted)
			if state == "running-apply" {
				setJobStatus(job, models.JobStatusRunning)
				job.Lifecycle().SetCurrentPhase(string(worker.JobPhaseApply))
			}
			assert.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100", Title: "x"}}).Code)
		}
	})
	t.Run("exclude running 409, pending 200", func(t *testing.T) {
		for _, phase := range []string{string(worker.JobPhaseScrape), string(worker.JobPhaseApply)} {
			_, job, r := newEditHardeningRouter(t, &config.Config{})
			setJobStatus(job, models.JobStatusRunning)
			job.Lifecycle().SetCurrentPhase(phase)
			assert.Equal(t, http.StatusConflict, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/AAA-100/exclude", nil).Code)
			assert.Equal(t, http.StatusConflict, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"AAA-100"}}).Code)
		}
		_, job, r := newEditHardeningRouter(t, &config.Config{})
		assert.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/AAA-100/exclude", nil).Code)
	})
	t.Run("edit after delete 410", func(t *testing.T) {
		deps := createTestDeps(t, &config.Config{}, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-100.mp4"})
		addMovieResult(job, "/path/to/AAA-100.mp4", "AAA-100", "")
		setJobStatus(job, models.JobStatusCompleted)
		jid := job.GetID()
		require.NoError(t, deps.JobStore.DeleteJob(jid))
		r := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))
		w := doJSON(t, r, http.MethodPatch, "/batch/"+jid+"/results/AAA-100", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-100", Title: "x"}})
		assert.Equal(t, http.StatusGone, w.Code)
		assert.Contains(t, w.Body.String(), "deleted")
	})
	t.Run("tx commit failure rolls everything back", func(t *testing.T) {
		deps := createTestDeps(t, &config.Config{}, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/AAA-200.mp4"})
		addMovieResult(job, "/path/to/AAA-200.mp4", "AAA-200", "before")
		setJobStatus(job, models.JobStatusCompleted)
		require.NoError(t, deps.JobStore.PersistJobByID(job.GetID()))
		before, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
		require.NoError(t, err)
		r := newTestRouter(http.MethodPatch, "/batch/:id/results/:resultId", updateBatchMovie(testkit.GetTestRuntime(deps)))
		orig := jobpersist.MarshalFn
		jobpersist.MarshalFn = func(any) ([]byte, error) { return nil, fmtErrString("forced encode failure") }
		w := doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/AAA-200", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-200", Title: "after"}})
		jobpersist.MarshalFn = orig
		require.Equal(t, http.StatusInternalServerError, w.Code)
		after, err := deps.Repos.JobRepo.FindByID(t.Context(), job.GetID())
		require.NoError(t, err)
		assert.Equal(t, before.Results, after.Results)
		res, err := job.Results().GetMovieResult("/path/to/AAA-200.mp4")
		require.NoError(t, err)
		assert.Equal(t, "before", res.Movie.Title)
		require.Equal(t, http.StatusOK, doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/AAA-200", contracts.UpdateMovieRequest{Movie: &contracts.MovieView{ID: "AAA-200", Title: "after"}}).Code)
		mv, err := deps.Repos.MovieRepo.FindByID(t.Context(), "AAA-200")
		require.NoError(t, err)
		assert.Equal(t, "after", mv.Title)
	})
}

func TestPosterCropIdentityAndGeometry(t *testing.T) {
	t.Run("missing fingerprint pair returns 400", func(t *testing.T) {
		_, job, r := cropJobFixture(t, "P4-COV-001")
		rev := uint64(1)
		assert.Equal(t, 400, postCrop(t, r, job, "P4-COV-001", contracts.PosterCropRequest{Width: 100, Height: 100, ExpectedPosterRevision: &rev}).Code)
	})
	t.Run("identity read failure returns 409", func(t *testing.T) {
		deps, job, r := cropJobFixture(t, "P4-COV-002")
		p := filepath.Join("data/temp/posters", job.GetID(), "P4-COV-002-full.jpg")
		id, err := assetidentity.Measure(deps.GetFs(), p)
		require.NoError(t, err)
		deps.Fs = &cropExpectedIdentityFailFs{Fs: deps.GetFs(), target: p}
		w := postCrop(t, r, job, "P4-COV-002", contracts.PosterCropRequest{Width: 100, Height: 100, ExpectedPosterRevision: &id.Revision, ExpectedPosterFingerprint: id.Fingerprint})
		assert.Equal(t, 409, w.Code)
		assert.Contains(t, w.Body.String(), "poster source identity unavailable")
	})
	t.Run("identity changes during crop returns 409", func(t *testing.T) {
		deps, job, r := cropJobFixture(t, "P4-COV-003")
		p := filepath.Join("data/temp/posters", job.GetID(), "P4-COV-003-full.jpg")
		id, err := assetidentity.Measure(deps.GetFs(), p)
		require.NoError(t, err)
		writeJPEGColor(t, p+".replacement", 1000, 600, color.RGBA{R: 220, G: 30, B: 180, A: 255})
		rep, err := os.ReadFile(p + ".replacement")
		require.NoError(t, err)
		deps.Fs = &cropExpectedIdentityRotateFs{Fs: deps.GetFs(), target: p, replacement: rep}
		w := postCrop(t, r, job, "P4-COV-003", contracts.PosterCropRequest{Width: 400, Height: 600, ExpectedPosterRevision: &id.Revision, ExpectedPosterFingerprint: strings.ToLower(id.Fingerprint)})
		assert.Equal(t, 409, w.Code)
		assert.Contains(t, w.Body.String(), "changed during the crop")
	})
	t.Run("from-url clears geometry and avoids self eviction", func(t *testing.T) {
		deps, job, r := cropJobFixture(t, "CROPGEO-009")
		testkit.GetTestRuntime(deps).GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
			return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
		})
		require.Equal(t, 200, postCrop(t, r, job, "CROPGEO-009", contracts.PosterCropRequest{Width: 400, Height: 600}).Code)
		require.NotNil(t, storedMovie(t, deps, job, "/path/to/CROPGEO-009.mp4").Poster.PosterCropBounds)
		ts := seedImgServer(t)
		require.Equal(t, 200, postFromURLRequest(t, r, job, "CROPGEO-009", ts.URL+"/poster.jpg").Code)
		st := storedMovie(t, deps, job, "/path/to/CROPGEO-009.mp4")
		assert.Equal(t, ts.URL+"/poster.jpg", st.Poster.PosterURL)
		assert.Nil(t, st.Poster.PosterCropBounds)
		assert.False(t, st.Poster.PosterCropSourceFull)

		deps2, job2, r2, ts2 := fromURLFixtureRealJob(t, "P2URL-2")
		require.Equal(t, 200, postFromURLRequest(t, r2, job2, "P2URL-2", ts2.URL+"/pic.jpg").Code)
		dir := filepath.Join("data/temp", "posters", job2.GetID())
		first, err := afero.ReadFile(deps2.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"))
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(deps2.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"), []byte("SENTINEL-OLD"), 0o644))
		require.Equal(t, 200, postFromURLRequest(t, r2, job2, "P2URL-2", ts2.URL+"/pic.jpg?v=2").Code)
		second, err := afero.ReadFile(deps2.GetFs(), filepath.Join(dir, "P2URL-2-full.jpg"))
		require.NoError(t, err)
		require.NotEqual(t, "SENTINEL-OLD", string(second))
		require.Equal(t, len(first), len(second))
		entries, err := afero.ReadDir(deps2.GetFs(), dir)
		require.NoError(t, err)
		for _, e := range entries {
			for _, tok := range []string{".stage-", ".bak", ".promote-", ".evict-"} {
				assert.NotContains(t, e.Name(), tok)
			}
		}
	})
	t.Run("synced overlay keeps crop bounds", func(t *testing.T) {
		deps, job, r := cropJobFixture(t, "CROPGEO-007")
		require.Equal(t, 200, postCrop(t, r, job, "CROPGEO-007", contracts.PosterCropRequest{X: 100, Y: 60, Width: 400, Height: 540}).Code)
		body := `{"movie":{"code":"CROPGEO-007","id":"CROPGEO-007","title":"Synced Save","poster_url":"https://cdn.example/poster.jpg","cover_url":"https://cdn.example/cover.jpg","should_crop_poster":false,"poster_crop_bounds":{"x":0.1,"y":0.1,"width":0.4,"height":0.9,"source_aspect":1.6666666666666667},"poster_crop_source_full":true}}`
		require.Equal(t, 200, doJSON(t, r, http.MethodPatch, "/batch/"+job.GetID()+"/results/CROPGEO-007", body).Code)
		st := storedMovie(t, deps, job, "/path/to/CROPGEO-007.mp4")
		assert.Equal(t, "Synced Save", st.Title)
		require.NotNil(t, st.Poster.PosterCropBounds)
		assert.InDelta(t, 0.4, st.Poster.PosterCropBounds.Width, 1e-9)
		assert.True(t, st.Poster.PosterCropSourceFull)
	})
}

func TestBatchMovieSaveCollisionRelink(t *testing.T) {
	setup := func(t *testing.T, id string) (*suppressionFixture, models.Actress, models.Actress, models.CreditCollision, string) {
		t.Helper()
		f := newSuppressionFixtureWithConfig(t, 1, config.DefaultConfig(nil, nil))
		src := models.Actress{FirstName: "Source", LastName: "Legacy", Verified: true, Origin: "user"}
		tgt := models.Actress{FirstName: "Target", LastName: "Canonical", Verified: true, Origin: "user"}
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
		return f, src, tgt, col, fp
	}
	t.Run("metadata-only save preserves relink", func(t *testing.T) {
		f, _, tgt, col, fp := setup(t, "PR260-STALE-SAVE")
		before := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, f.router, http.MethodGet, "/batch/"+f.job.GetID()+"?include_data=true", nil))
		stale, rev := before.Results[fp].Movie, before.Results[fp].Revision
		require.Equal(t, 200, doJSON(t, f.router, http.MethodPost, "/actresses/collisions/"+strconv.FormatUint(uint64(col.ID), 10)+"/resolve", map[string]any{"resolution": models.CollisionResolutionReassign, "target_actress_id": tgt.ID}).Code)
		live, err := f.job.Results().GetMovieResult(fp)
		require.NoError(t, err)
		require.True(t, shouldPreserveCachedActresses(contracts.MovieViewToModel(stale), live.Movie))
		stale.Title = "After relink"
		raw, _ := json.Marshal(stale)
		var meta map[string]any
		_ = json.Unmarshal(raw, &meta)
		delete(meta, "actresses")
		require.Equal(t, 200, doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/PR260-STALE-SAVE", map[string]any{"movie": meta, "expected_result_revision": rev}).Code)
		mv, err := f.deps.Repos.MovieRepo.FindByContentID(t.Context(), "PR260-STALE-SAVE")
		require.NoError(t, err)
		assert.Equal(t, "After relink", mv.Title)
		assert.Equal(t, tgt.ID, mv.Actresses[0].ID)
		credits, err := database.NewMovieCreditRepository(f.deps.Repos.DB).ListByMovie(t.Context(), "PR260-STALE-SAVE")
		require.NoError(t, err)
		require.Len(t, credits, 1)
		assert.Equal(t, tgt.ID, credits[0].ActressID)
	})
	t.Run("explicit stale cast rejected then fresh succeeds", func(t *testing.T) {
		f, _, tgt, col, fp := setup(t, "PR260-STALE-CAST")
		before := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, f.router, http.MethodGet, "/batch/"+f.job.GetID()+"?include_data=true", nil))
		stale, rev := before.Results[fp].Movie, before.Results[fp].Revision
		stale.Actresses[0].FirstName, stale.Title = "Edited stale source", "Stale title"
		require.Equal(t, 200, doJSON(t, f.router, http.MethodPost, "/actresses/collisions/"+strconv.FormatUint(uint64(col.ID), 10)+"/resolve", map[string]any{"resolution": models.CollisionResolutionReassign, "target_actress_id": tgt.ID}).Code)
		amb := *stale
		amb.CastVersion = ""
		w := doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/PR260-STALE-CAST", contracts.UpdateMovieRequest{Movie: &amb, ExpectedResultRevision: &rev})
		require.Equal(t, http.StatusConflict, w.Code)
		require.Contains(t, w.Body.String(), "refresh")
		require.Equal(t, http.StatusConflict, doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/PR260-STALE-CAST", contracts.UpdateMovieRequest{Movie: stale, ExpectedResultRevision: &rev}).Code)
		fresh := mustUnmarshal[contracts.BatchJobResponse](t, doJSON(t, f.router, http.MethodGet, "/batch/"+f.job.GetID()+"?include_data=true", nil)).Results[fp].Movie
		fresh.Actresses[0].FirstName, fresh.Title = "Fresh intentional", "Fresh title"
		require.Equal(t, 200, doJSON(t, f.router, http.MethodPatch, "/batch/"+f.job.GetID()+"/results/PR260-STALE-CAST", contracts.UpdateMovieRequest{Movie: fresh, ExpectedResultRevision: &rev}).Code)
		mv, err := f.deps.Repos.MovieRepo.FindByContentID(t.Context(), "PR260-STALE-CAST")
		require.NoError(t, err)
		assert.Equal(t, "Fresh title", mv.Title)
		assert.Equal(t, "Fresh intentional", mv.Actresses[0].FirstName)
	})
}

func TestResolvePosterIDMatrix(t *testing.T) {
	for _, tc := range []struct {
		name, id, want string
		lookup         movieResultFinder
		wantErr        bool
	}{
		{"valid", "ABC-123", "ABC-123", &stubMovieLookup{}, false},
		{"canonical wins", "abc-123", "ABC-123", &stubMovieLookup{result: &resultstore.MovieResult{Movie: &models.Movie{ID: "ABC-123"}}}, false},
		{"traversal", "../../../etc/passwd", "", &stubMovieLookup{}, true},
		{"empty", "", "", &stubMovieLookup{}, true},
		{"dot", ".", "", &stubMovieLookup{}, true},
		{"empty movie id fallback", "TEST-001", "TEST-001", &stubMovieLookup{result: &resultstore.MovieResult{Movie: &models.Movie{}}}, false},
		{"nil result fallback", "TEST-002", "TEST-002", &stubMovieLookup{}, false},
		{"nil movie fallback", "TEST-003", "TEST-003", &stubMovieLookup{result: &resultstore.MovieResult{}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolvePosterID(tc.lookup, tc.id)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
		})
	}
	store := resultstore.New(1, []string{"/f/a.mp4"})
	store.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{ResultID: "res-1", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "CAN-7"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "AL-7"}})
	got, err := resolvePosterID(store, "AL-7")
	require.NoError(t, err)
	assert.Equal(t, "CAN-7", got)
	got, err = resolvePosterID(store, "UNINDEXED")
	require.NoError(t, err)
	assert.Equal(t, "UNINDEXED", got)
	_, err = resolvePosterID(store, "../evil")
	require.Error(t, err)
	store2 := resultstore.New(1, []string{"/f/b.mp4"})
	store2.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{ResultID: "res-2", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "a/b"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "K-2"}})
	_, err = resolvePosterID(store2, "K-2")
	require.Error(t, err)
	assert.Equal(t, "CAN-7", path.Base("CAN-7"))
}

func TestAuthorityLookupAndProjectionAndRefresh(t *testing.T) {
	t.Run("refresh prefers content identity", func(t *testing.T) {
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
		require.Equal(t, 200, w.Code)
		assert.Contains(t, w.Body.String(), "Current")
		assert.NotContains(t, w.Body.String(), "Stale")
	})
	t.Run("lookup fallbacks and errors", func(t *testing.T) {
		ctx := context.Background()
		m, err := findAuthoritativeMovie(ctx, nil, &models.Movie{}, "")
		require.True(t, m == nil && err == nil)
		m, err = findAuthoritativeMovie(ctx, authorityLookupRepo{}, nil, "")
		require.True(t, m == nil && err == nil)
		hit := &models.Movie{ContentID: "content-hit", ID: "CONTENT-HIT"}
		m, err = findAuthoritativeMovie(ctx, authorityLookupRepo{findByContentID: func(context.Context, string) (*models.Movie, error) { return hit, nil }, findByID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound }}, &models.Movie{ContentID: "content-hit"}, "")
		require.NoError(t, err)
		require.Same(t, hit, m)
		boom := errors.New("read failed")
		repo := authorityLookupRepo{
			findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound },
			findByID: func(_ context.Context, id string) (*models.Movie, error) {
				if id == "canonical" {
					return &models.Movie{ID: "canonical"}, nil
				}
				if id == "missing" {
					return nil, database.ErrNotFound
				}
				return nil, boom
			},
		}
		m, err = findAuthoritativeMovie(ctx, repo, &models.Movie{ContentID: "content", ID: "canonical"}, "alias")
		require.NoError(t, err)
		assert.Equal(t, "canonical", m.ID)
		m, err = findAuthoritativeMovie(ctx, repo, &models.Movie{ID: "missing"}, "missing")
		require.True(t, m == nil && err == nil)
		_, err = findAuthoritativeMovie(ctx, repo, &models.Movie{ID: "broken"}, "alias")
		require.ErrorIs(t, err, boom)
		_, err = findAuthoritativeMovie(ctx, authorityLookupRepo{findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, boom }}, &models.Movie{ContentID: "content"}, "")
		require.ErrorIs(t, err, boom)
		aliasRepo := authorityLookupRepo{
			findByContentID: func(context.Context, string) (*models.Movie, error) { return nil, database.ErrNotFound },
			findByID: func(_ context.Context, id string) (*models.Movie, error) {
				if id == "alias" {
					return nil, database.ErrNotFound
				}
				return &models.Movie{ID: "other"}, nil
			},
		}
		m, err = findAuthoritativeMovie(ctx, aliasRepo, &models.Movie{}, "alias")
		require.True(t, m == nil && err == nil)
		m, err = findAuthoritativeMovie(ctx, aliasRepo, &models.Movie{}, "other")
		require.NoError(t, err)
		assert.Equal(t, "other", m.ID)
		_, err = findAuthoritativeMovie(ctx, repo, &models.Movie{}, "boom")
		require.ErrorIs(t, err, boom)
	})
	t.Run("projection precedence", func(t *testing.T) {
		cids, kids := movieProjectionLookupIDs(nil, "alias")
		require.True(t, cids == nil && kids == nil)
		m, amb := projectionMovieByCanonicalID(nil, "")
		require.True(t, m == nil && !amb)
		require.Nil(t, projectionMovieByContentID(nil, "alias"))
		require.Nil(t, projectionMovieByContentID(&database.AuthoritativeMovieProjection{}, "alias"))
		require.Nil(t, findAuthoritativeMovieProjection(nil, &models.Movie{}, ""))
		require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{}, nil, ""))
		content, canonical, alias := &models.Movie{ContentID: "content", ID: "CONTENT"}, &models.Movie{ContentID: "cc", ID: "canonical"}, &models.Movie{ContentID: "ac", ID: "alias"}
		proj := &database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"content": content}, ByCanonicalID: map[string]*models.Movie{"canonical": canonical, "alias": alias}}
		require.Same(t, content, findAuthoritativeMovieProjection(proj, &models.Movie{ContentID: "content", ID: "canonical"}, "alias"))
		require.Same(t, canonical, findAuthoritativeMovieProjection(proj, &models.Movie{ID: "canonical"}, "alias"))
		require.Same(t, alias, findAuthoritativeMovieProjection(proj, &models.Movie{ID: "missing"}, "alias"))
		require.Nil(t, findAuthoritativeMovieProjection(proj, &models.Movie{ID: "missing"}, "missing"))
		colCanon := &models.Movie{ContentID: "cc", ID: "collision"}
		col := &database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"collision": {ContentID: "collision", ID: "other"}}, ByCanonicalID: map[string]*models.Movie{"collision": colCanon}}
		require.Same(t, colCanon, findAuthoritativeMovieProjection(col, &models.Movie{ID: "missing"}, "collision"))
		ambProj := &database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"alias": {ContentID: "alias", ID: "safe"}}, ByCanonicalID: map[string]*models.Movie{"alias": {ContentID: "safe", ID: "alias"}}, AmbiguousCanonicalIDs: map[string]struct{}{"duplicate": {}}}
		require.Nil(t, findAuthoritativeMovieProjection(ambProj, &models.Movie{ID: "duplicate"}, "alias"))
		ambProj.AmbiguousCanonicalIDs["alias"] = struct{}{}
		require.Nil(t, findAuthoritativeMovieProjection(ambProj, &models.Movie{ID: "missing"}, "alias"))
		require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByContentID: map[string]*models.Movie{"content": {ContentID: "wrong"}}}, &models.Movie{ContentID: "content"}, ""))
		require.Nil(t, findAuthoritativeMovieProjection(&database.AuthoritativeMovieProjection{ByCanonicalID: map[string]*models.Movie{"alias": {ID: "wrong"}}}, &models.Movie{}, "alias"))
	})
	t.Run("full get projection failure and response helpers", func(t *testing.T) {
		deps := createTestDeps(t, &config.Config{}, "")
		job := deps.JobStore.CreateJobBatch([]string{"failure.mp4"})
		setJobResult(job, "failure.mp4", &resultstore.MovieResult{Movie: &models.Movie{ContentID: "PR260-canceled-get", ID: "PR260-canceled-get", Title: "snapshot"}, FileMatchInfo: models.FileMatchInfo{MovieID: "PR260-canceled-get"}})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c, w := newGinCtx(t)
		c.Request = httptest.NewRequest(http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil).WithContext(ctx)
		getBatchJobFull(nil, deps, c, job.GetID())
		require.Equal(t, 500, w.Code)
		assert.Contains(t, w.Body.String(), "failed to refresh batch movie projections")
		assert.NotContains(t, w.Body.String(), "snapshot")
		assert.Contains(t, w.Body.String(), "canceled")

		assert.Nil(t, movieResultToResponse(nil, nil))
		assert.Nil(t, movieResultToSlimResponse(nil, nil))
		warn := "Translation (Google Translate (free)): rate limited - retry later"
		mr := &resultstore.MovieResult{ResultID: "r-1", FileMatchInfo: models.FileMatchInfo{Path: "/v/IPX-900.mp4", MovieID: "IPX-900"}, Status: models.JobStatusCompleted, OrchestrationState: models.OrchestrationState{TranslationWarning: &warn, TranslationWarningCode: "rate_limited"}}
		assert.Equal(t, warn, movieResultToResponse(mr, nil).TranslationWarning)
		assert.Equal(t, "rate_limited", movieResultToResponse(mr, nil).TranslationWarningCode)
		assert.Equal(t, "rate_limited", movieResultToSlimResponse(mr, nil).TranslationWarningCode)
	})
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
		r := gin.New()
		rt := testkit.GetTestRuntime(deps)
		r.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
		r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
		p := "/batch/" + job.GetID() + "/results/order"
		rev := uint64(1)
		view := contracts.MovieViewFromModel(stored)
		view.ActressOrder = "manual"
		view.Actresses = contracts.ActressViewSliceFromModels([]models.Actress{cast[1], cast[0]})
		view.Credits[0].OverrideName, view.Credits[0].UserOverride = "Not writable", true
		pw := doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view})
		require.Equal(t, 200, pw.Code, pw.Body.String())
		require.Equal(t, "Minami Kozue, Sakamoto Rio", mustUnmarshal[contracts.DisplayTitlePreviewResponse](t, pw).DisplayTitle)
		sw := doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev})
		require.Equal(t, 200, sw.Code, sw.Body.String())
		savedResp := mustUnmarshal[contracts.MovieResponse](t, sw)
		rev = *savedResp.Revision
		saved := savedResp.Movie
		require.Equal(t, "Minami Kozue, Sakamoto Rio", saved.DisplayTitle)
		require.Equal(t, 1, *saved.Credits[0].ManualOrder)
		require.Equal(t, 0, *saved.Credits[1].ManualOrder)
		assert.Equal(t, 409, doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view}).Code)
		assert.Equal(t, 409, doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev}).Code)
		bad := *saved
		bad.ActressOrder, bad.Actresses = "manual", nil
		assert.Equal(t, 400, doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: &bad}).Code)
		assert.Equal(t, 400, doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: &bad, ExpectedResultRevision: &rev}).Code)
		saved.ActressOrder = "reset"
		rw := doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: saved})
		require.Equal(t, 200, rw.Code)
		require.Equal(t, "Sakamoto Rio, Minami Kozue", mustUnmarshal[contracts.DisplayTitlePreviewResponse](t, rw).DisplayTitle)
		rsw := doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: saved, ExpectedResultRevision: &rev})
		require.Equal(t, 200, rsw.Code)
		reset := mustUnmarshal[contracts.MovieResponse](t, rsw).Movie
		require.Nil(t, reset.Credits[0].ManualOrder)
		require.Nil(t, reset.Credits[1].ManualOrder)
	})
	t.Run("nested rename rejects empty names atomically", func(t *testing.T) {
		for _, mode := range []string{"id-only", "empty", "whitespace", "thumbnail"} {
			t.Run(mode, func(t *testing.T) {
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
				r := gin.New()
				rt := testkit.GetTestRuntime(deps)
				r.GET("/batch/:id", getBatchJob(rt))
				r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
				r.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
				r.POST("/batch/:id/results/:resultId/preview", previewOrganize(rt))
				var resp struct {
					Results map[string]struct {
						Movie map[string]any `json:"movie"`
					} `json:"results"`
				}
				require.NoError(t, json.Unmarshal(doJSON(t, r, http.MethodGet, "/batch/"+job.GetID()+"?include_data=true", nil).Body.Bytes(), &resp))
				body := resp.Results["synthetic-part1.mp4"].Movie
				invalid := map[string]any{"id": actors[1].ID}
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
					w := doJSON(t, r, ep.method, "/batch/"+job.GetID()+"/results/part1"+ep.suffix, map[string]any{"movie": body, "operation_mode": "in-place", "expected_result_revisions": map[string]uint64{"part1": 1, "part2": 1}})
					require.Equal(t, 400, w.Code, w.Body.String())
					require.Contains(t, w.Body.String(), fmt.Sprintf("actress %d must retain at least one non-empty name", actors[1].ID))
					require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
				}
			})
		}
	})
	t.Run("credit echo preview matches save", func(t *testing.T) {
		for _, mode := range []string{"old echo", "legacy echo", "explicit restore"} {
			for _, omitCode := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/omit=%v", mode, omitCode), func(t *testing.T) {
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
						view.CastVersion = fresh.Results[f.paths[0]].Movie.CastVersion
						req.ExpectedResultRevisions = map[string]uint64{}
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
					pw := doJSON(t, f.router, http.MethodPost, "/batch/"+f.job.GetID()+"/results/suppression-result-0/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view})
					require.Equal(t, 200, pw.Code, pw.Body.String())
					proj := mustUnmarshal[contracts.DisplayTitlePreviewResponse](t, pw)
					org, _, rerr := ResolvePreviewData(t.Context(), f.deps, f.job.GetID(), "suppression-result-0", contracts.OrganizePreviewRequest{Movie: view})
					require.Nil(t, rerr)
					fac, err := rt.Snapshot().WorkflowFactory()
					require.NoError(t, err)
					require.Equal(t, proj.DisplayTitle, fac.RenderDisplayTitle(t.Context(), org))
					require.Equal(t, before, previewTableSnapshot(t, f.deps.Repos.DB))
					resp := f.patch(t, req, http.StatusOK)
					saved := f.stored(t)
					require.Equal(t, proj.DisplayTitle, saved.DisplayTitle)
					require.Equal(t, proj.DisplayTitle, resp.Movie.DisplayTitle)
					require.Equal(t, mode != "explicit restore", saved.Credits[0].Suppressed)
				})
			}
		}
	})
	t.Run("credit suppression multipart atomicity", func(t *testing.T) {
		for _, fail := range []string{"none", "stale-sibling", "missing-sibling", "envelope"} {
			t.Run(fail, func(t *testing.T) {
				f := newSuppressionFixtureWithConfig(t, 2, config.DefaultConfig(nil, nil))
				old := f.read(t)
				f.suppress(t)
				req := contracts.UpdateMovieRequest{Movie: old.Results[f.paths[0]].Movie, ExpectedResultRevisions: map[string]uint64{"suppression-result-0": 1, "suppression-result-1": 1}}
				req.Movie.Code, req.Movie.Title = "", "Family after"
				want := 200
				switch fail {
				case "stale-sibling":
					req.ExpectedResultRevisions["suppression-result-1"] = 0
					want = 409
				case "missing-sibling":
					delete(req.ExpectedResultRevisions, "suppression-result-1")
					want = 409
				case "envelope":
					require.NoError(t, f.deps.Repos.DB.Exec("CREATE TRIGGER fail_suppression_envelope BEFORE UPDATE ON jobs BEGIN SELECT RAISE(ABORT, 'synthetic envelope failure'); END").Error)
					want = 500
				}
				resp := f.patch(t, req, want)
				saved := f.stored(t)
				require.True(t, saved.Credits[0].Suppressed)
				for _, p := range f.paths {
					res, err := f.job.Results().GetMovieResult(p)
					require.NoError(t, err)
					if want == 200 {
						require.Equal(t, uint64(2), res.Revision)
						require.Equal(t, uint64(2), resp.Revisions[res.ResultID])
					} else {
						require.Equal(t, uint64(1), res.Revision)
					}
				}
			})
		}
	})
	t.Run("duplicate cast invalid rename atomic", func(t *testing.T) {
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
		for _, suffix := range []string{"/display-title-preview", "/preview", ""} {
			m := http.MethodPost
			if suffix == "" {
				m = http.MethodPatch
			}
			assert.Equal(t, 400, doJSON(t, f.router, m, "/batch/"+f.job.GetID()+"/results/suppression-result-0"+suffix, req).Code)
			assert.Equal(t, before, previewTableSnapshot(t, f.deps.Repos.DB))
		}
	})
}

func TestPreviewEndpointsAndErrors(t *testing.T) {
	t.Run("authoritative preview fallback and errors", func(t *testing.T) {
		deps := createTestDeps(t, newDisplayTitlePreviewConfig("<TITLE>"), "")
		job := deps.JobStore.CreateJobBatch([]string{"preview.mp4"})
		snap := &models.Movie{ContentID: "missing-content", ID: "missing-id", Title: "Snapshot", Credits: []models.MovieCredit{{CreditedName: "Authority"}}}
		setJobResult(job, "preview.mp4", &resultstore.MovieResult{ResultID: "result", Movie: snapshotClone(snap)})
		m, rerr := authoritativePreviewMovie(context.Background(), deps, job.GetID(), "result", nil)
		require.Nil(t, rerr)
		assert.Equal(t, "Authority", m.Credits[0].CreditedName)
		m, rerr = authoritativePreviewMovie(context.Background(), deps, job.GetID(), "result", &contracts.MovieView{Title: "Edited"})
		require.Nil(t, rerr)
		assert.Equal(t, snap.ID, m.ID)
		_, rerr = authoritativePreviewMovie(context.Background(), deps, "missing-job", "result", nil)
		assert.Equal(t, 404, rerr.Status)
		_, rerr = authoritativePreviewMovie(context.Background(), deps, job.GetID(), "missing-result", nil)
		assert.Equal(t, 404, rerr.Status)
		assert.Equal(t, 404, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/missing-job/results/result/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: &contracts.MovieView{Title: "Edited"}}).Code)
	})
	t.Run("preview organize and display title basic errors", func(t *testing.T) {
		prevCfg := newDisplayTitlePreviewConfig("[<ID>] <TITLE>")
		prevCfg.Output.Template.FolderFormat, prevCfg.Output.Template.FileFormat = "<ID>", "<ID>"
		prevCfg.API.Security.AllowedDirectories = []string{"/output"}
		deps := createTestDeps(t, prevCfg, "")
		rt := testkit.GetTestRuntime(deps)
		assert.Equal(t, 400, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(rt)), http.MethodPost, "/batch/some-id/results/TEST-001/preview", "{bad json").Code)
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(rt)), http.MethodPost, "/batch/nonexistent/results/TEST-001/preview", contracts.OrganizePreviewRequest{Destination: "/output"})
		assert.Equal(t, 404, w.Code)
		assert.Contains(t, w.Body.String(), "Job not found")
		dr := newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
		assert.Equal(t, 400, doJSON(t, dr, http.MethodPost, "/api/v1/batch/test-id/results/ABC-001/display-title-preview", `{}`).Code)
		assert.Equal(t, 400, doJSON(t, dr, http.MethodPost, "/api/v1/batch/test-id/results/ABC-001/display-title-preview", `{not json`).Code)
		badDeps := createTestDeps(t, badRegexConfig(), "")
		job := badDeps.JobStore.CreateJobBatch([]string{"preview.mp4"})
		setJobResult(job, "preview.mp4", &resultstore.MovieResult{ResultID: "ABC-001", FileMatchInfo: models.FileMatchInfo{MovieID: "MKMP-094"}, Movie: &models.Movie{ID: "MKMP-094", ContentID: "MKMP-094", Title: "Stored"}})
		assert.Equal(t, 500, doJSON(t, newTestRouter(http.MethodPost, "/api/v1/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(badDeps))), http.MethodPost, "/api/v1/batch/"+job.GetID()+"/results/ABC-001/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: &contracts.MovieView{ID: "MKMP-094", Title: "Ayaka Tomoda"}}).Code)
		projectJobDisplayTitles(context.Background(), testkit.GetTestRuntime(badDeps), &worker.BatchJobStatus{ID: "job-no-factory", Status: models.JobStatusCompleted, Results: map[string]*resultstore.MovieResult{"a.mp4": {Movie: &models.Movie{ID: "IPX-535", Title: "Title"}}}}, &contracts.BatchJobResponse{Results: map[string]*contracts.BatchFileResult{"a.mp4": {Movie: &contracts.MovieView{ID: "IPX-535", Title: "Title", DisplayTitle: "Original"}}}})
	})
	t.Run("preview organize cancellation after read does not mutate", func(t *testing.T) {
		root := t.TempDir()
		fp := filepath.Join(root, "IPX-535.mp4")
		require.NoError(t, os.WriteFile(fp, []byte("unchanged video"), 0o644))
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories, cfg.Output.Operation.OperationMode = []string{root}, "in-place"
		deps := createTestDeps(t, cfg, "")
		movie := &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Authoritative title"}
		require.NoError(t, deps.Repos.MovieRepo.Create(context.Background(), movie))
		job := createJobWithWF(deps, cfg, []string{fp})
		setJobResult(job, fp, &resultstore.MovieResult{ResultID: "preview-result", Revision: 7, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: movie.ID}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: movie.ID, ContentID: movie.ContentID, Title: "Stale"}})
		setJobStatus(job, models.JobStatusCompleted)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		repo := deps.Repos.MovieRepo
		projRepo := repo.(database.MovieProjectionRepositoryInterface)
		reads := 0
		deps.Repos.MovieRepo = authorityProjectionRepo{
			authorityLookupRepo: authorityLookupRepo{
				MovieRepositoryInterface: repo, findByID: repo.FindByID,
				findByContentID: func(rctx context.Context, cid string) (*models.Movie, error) {
					reads++
					loaded, err := repo.FindByContentID(rctx, cid)
					cancel()
					return loaded, err
				},
			},
			findProjection: projRepo.FindAuthoritativeProjections,
		}
		req := httptest.NewRequest(http.MethodPost, "/batch/"+job.GetID()+"/results/preview-result/preview", bytes.NewBufferString(`{"operation_mode":"in-place"}`)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(deps))).ServeHTTP(w, req)
		require.Equal(t, 1, reads)
		require.Equal(t, 500, w.Code)
		assert.Equal(t, "Preview failed: context canceled", mustUnmarshal[contracts.ErrorResponse](t, w).Error)
		ops, err := deps.Repos.BatchFileOpRepo.FindByBatchJobID(context.Background(), job.GetID())
		require.NoError(t, err)
		assert.Empty(t, ops)
	})
	t.Run("preview cast errors never return provisional movie", func(t *testing.T) {
		for _, mode := range []string{"no database", "persisted missing", "cast changed", "lookup failed", "rename failed", "upsert failed", "rollback failed", "invalid rename and rollback failed", "canceled"} {
			t.Run(mode, func(t *testing.T) {
				deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
				a := models.Actress{FirstName: "Original", Verified: true, Origin: "user"}
				require.NoError(t, deps.Repos.DB.Create(&a).Error)
				authority, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "ERROR-401", ID: "ERROR-401", Title: "Title", Actresses: []models.Actress{a}})
				require.NoError(t, err)
				baseline := authority.Clone()
				cand := contracts.MovieViewToModel(contracts.MovieViewFromModel(authority))
				cand.Actresses[0].FirstName = "Edited"
				version := models.ActressCastVersion(authority.Actresses)
				db, ctx, status := deps.Repos.DB, t.Context(), http.StatusInternalServerError
				switch mode {
				case "no database":
					db, status = nil, http.StatusServiceUnavailable
				case "persisted missing":
					authority.ContentID, cand.ContentID, status = "MISSING", "MISSING", http.StatusConflict
				case "cast changed":
					require.NoError(t, db.Model(&models.Actress{}).Where("id=?", a.ID).Update("first_name", "Concurrent").Error)
					status = http.StatusConflict
				case "lookup failed":
					require.NoError(t, db.Exec("ALTER TABLE movies RENAME TO hidden_movies").Error)
				case "rename failed":
					require.NoError(t, db.Exec("CREATE TRIGGER deny_preview_rename BEFORE UPDATE ON actresses BEGIN SELECT RAISE(ABORT,'denied rename'); END").Error)
				case "upsert failed":
					require.NoError(t, db.Exec("CREATE TRIGGER deny_preview_movie BEFORE UPDATE OF title ON movies BEGIN SELECT RAISE(ABORT,'denied upsert'); END").Error)
				case "rollback failed", "invalid rename and rollback failed":
					if mode == "invalid rename and rollback failed" {
						cand.Actresses[0].FirstName, status = "", http.StatusBadRequest
					}
					pool, err := db.DB.DB()
					require.NoError(t, err)
					pool.SetMaxOpenConns(1)
					conn, err := pool.Conn(t.Context())
					require.NoError(t, err)
					require.NoError(t, conn.Raw(func(c any) error {
						c.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(op int, a, _, _ string) int {
							if op == sqlite3.SQLITE_TRANSACTION && a == "ROLLBACK" {
								return sqlite3.SQLITE_DENY
							}
							return sqlite3.SQLITE_OK
						})
						return nil
					}))
					require.NoError(t, conn.Close())
				case "canceled":
					var cancel context.CancelFunc
					ctx, cancel = context.WithCancel(ctx)
					cancel()
					status = http.StatusServiceUnavailable
				}
				before := previewTableSnapshot(t, deps.Repos.DB)
				proj, rerr := previewProposedCast(ctx, db, authority, baseline, cand, previewCastView(cand, version), true)
				require.Nil(t, proj)
				require.Equal(t, status, rerr.Status, rerr.Err)
				require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
			})
		}
		deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
		authority := &models.Movie{ContentID: "NEW-401", ID: "NEW-401", Title: "Title", Actresses: []models.Actress{}}
		cand := authority.Clone()
		cand.Actresses = []models.Actress{{FirstName: "New"}}
		before := previewTableSnapshot(t, deps.Repos.DB)
		proj, rerr := previewProposedCast(t.Context(), deps.Repos.DB, authority, authority, cand, previewCastView(cand, models.ActressCastVersion(authority.Actresses)), false)
		require.Nil(t, rerr)
		require.Len(t, proj.Credits, 1)
		require.NotZero(t, proj.Credits[0].ActressID)
		require.Zero(t, cand.Actresses[0].ID)
		require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
	})
	t.Run("credit preview candidate rename matches saved quarantine", func(t *testing.T) {
		deps := createTestDeps(t, newDisplayTitlePreviewConfig("<ACTORS>"), "")
		a, b := models.Actress{FirstName: "Original", Origin: "scraper"}, models.Actress{FirstName: "Edited", Origin: "scraper"}
		require.NoError(t, deps.Repos.DB.Create(&a).Error)
		require.NoError(t, deps.Repos.DB.Create(&b).Error)
		_, err := deps.Repos.MovieRepo.Upsert(t.Context(), &models.Movie{ContentID: "REVIEW-CANDIDATE", ID: "REVIEW-CANDIDATE", Title: "Title", Actresses: []models.Actress{a}})
		require.NoError(t, err)
		authority, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), "REVIEW-CANDIDATE")
		require.NoError(t, err)
		job := deps.JobStore.CreateJobBatch([]string{"synthetic.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		setJobResult(job, "synthetic.mp4", &resultstore.MovieResult{ResultID: "candidate", Revision: 1, Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "synthetic.mp4", MovieID: "REVIEW-CANDIDATE"}, Movie: authority, PersistedMovie: true})
		r := gin.New()
		rt := testkit.GetTestRuntime(deps)
		r.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(rt))
		r.PATCH("/batch/:id/results/:resultId", updateBatchMovie(rt))
		view := contracts.MovieViewFromModel(authority)
		view.Actresses[0].FirstName, view.Actresses[0].Verified, view.Actresses[0].Origin, view.Actresses[0].NameKey = "Edited", true, "user", "forged"
		before := previewTableSnapshot(t, deps.Repos.DB)
		p := "/batch/" + job.GetID() + "/results/candidate"
		proj := mustUnmarshal[contracts.DisplayTitlePreviewResponse](t, doJSON(t, r, http.MethodPost, p+"/display-title-preview", contracts.DisplayTitlePreviewRequest{Movie: view}))
		require.Equal(t, before, previewTableSnapshot(t, deps.Repos.DB))
		rev := uint64(1)
		require.Equal(t, 200, doJSON(t, r, http.MethodPatch, p, contracts.UpdateMovieRequest{Movie: view, ExpectedResultRevision: &rev}).Code)
		stored, err := deps.Repos.MovieRepo.FindByContentID(t.Context(), "REVIEW-CANDIDATE")
		require.NoError(t, err)
		require.True(t, stored.Credits[0].Actress.AmbiguityQuarantined)
		require.Equal(t, proj.DisplayTitle, stored.DisplayTitle)
	})
	t.Run("preview organize rejects UNC before path or workflow access", func(t *testing.T) {
		for _, dest := range []string{`\\unc-policy.invalid\media`, `\\?\uNc\unc-policy.invalid\media`, `\??\UnC\unc-policy.invalid\media`, `\\.\unC\unc-policy.invalid\media`, `\\unc-policy.invalid`} {
			t.Run(dest, func(t *testing.T) {
				root := t.TempDir()
				src := filepath.Join(root, "IPX-535.mp4")
				require.NoError(t, os.WriteFile(src, []byte("unchanged source video"), 0o600))
				cfg := config.DefaultConfig(nil, nil)
				cfg.System.TempDir, cfg.Output.Operation.OperationMode = filepath.Join(root, "temp"), "organize"
				cfg.API.Security.AllowedDirectories, cfg.API.Security.AllowedUNCServers, cfg.API.Security.AllowUNC = []string{root, dest}, []string{"unc-policy.invalid"}, false
				deps := createTestDeps(t, cfg, "")
				fs := &uncAdmissionFS{Fs: afero.NewMemMapFs()}
				deps.Fs = fs
				job := deps.JobStore.CreateJobBatch([]string{src})
				setJobResult(job, src, &resultstore.MovieResult{ResultID: "preview-result", Revision: 7, FileMatchInfo: models.FileMatchInfo{Path: src, MovieID: "IPX-535"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Unchanged title"}})
				setJobStatus(job, models.JobStatusCompleted)
				reads := 0
				repo := deps.Repos.MovieRepo
				deps.Repos.MovieRepo = authorityLookupRepo{
					MovieRepositoryInterface: repo,
					findByContentID: func(ctx context.Context, id string) (*models.Movie, error) {
						reads++
						return repo.FindByContentID(ctx, id)
					},
					findByID: func(ctx context.Context, id string) (*models.Movie, error) { reads++; return repo.FindByID(ctx, id) },
				}
				r := gin.New()
				RegisterRoutes(r.Group(""), testkit.GetTestRuntime(deps))
				w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/preview-result/preview", contracts.OrganizePreviewRequest{Destination: dest, OperationMode: "organize"})
				require.Equal(t, http.StatusForbidden, w.Code)
				assert.Equal(t, "Access denied to requested directory", mustUnmarshal[contracts.ErrorResponse](t, w).Error)
				assert.Empty(t, fs.statPaths)
				assert.Zero(t, reads)
				ops, err := deps.Repos.BatchFileOpRepo.FindByBatchJobID(context.Background(), job.GetID())
				require.NoError(t, err)
				assert.Empty(t, ops)
			})
		}
	})
}

func snapshotClone(m *models.Movie) *models.Movie { return m.Clone() }

func TestProcessBulkRescrapeMovieAndDeleteBatchJob(t *testing.T) {
	mockJob := workermocks.NewMockBatchJobInterface(t)
	out := processBulkRescrapeMovie(context.Background(), "batch-test", "MV-BM", mockJob, &contracts.BatchRescrapeRequest{Preset: "bogus"})
	assert.Equal(t, models.RescrapeStatusFailed, out.Status)
	assert.Contains(t, out.Error, "invalid merge options")
	for _, tc := range []struct {
		status models.RescrapeStatus
		substr string
	}{{models.RescrapeStatusGone, "deleted during rescrape"}, {models.RescrapeStatusConflict, "Concurrent rescrape conflict"}} {
		out := processBulkRescrapeMovie(context.Background(), "batch-test", "ABC-123", &stubControlledJob{rescrapeResult: &worker.RescrapeResult{Status: tc.status}}, &contracts.BatchRescrapeRequest{})
		assert.Equal(t, models.RescrapeStatusFailed, out.Status)
		assert.Contains(t, out.Error, tc.substr)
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
	_ = image.NewRGBA
}

func TestUnnamedCreditProjectionThroughRealCollision(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprint(force), func(t *testing.T) {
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
				require.Equal(t, 200, doJSON(t, f.router, http.MethodPost, fmt.Sprintf("/actresses/collisions/%d/resolve", cols[0].ID), map[string]any{"resolution": "keep_identity"}).Code)
			}
			stored := f.stored(t)
			require.Equal(t, force, stored.Credits[0].DisplayForceCanonical)
			f.router.POST("/batch/:id/results/:resultId/display-title-preview", previewDisplayTitle(testkit.GetTestRuntime(f.deps)))
			view := f.read(t).Results[f.paths[0]].Movie
			before := previewTableSnapshot(t, f.deps.Repos.DB)
			pw := doJSON(t, f.router, http.MethodPost, "/batch/"+f.job.GetID()+"/results/suppression-result-0/display-title-preview", map[string]any{"movie": view})
			require.Equal(t, 200, pw.Code, pw.Body.String())
			require.Equal(t, before, previewTableSnapshot(t, f.deps.Repos.DB))
			preview := mustUnmarshal[contracts.DisplayTitlePreviewResponse](t, pw)
			fs := afero.NewMemMapFs()
			require.NoError(t, nfo.NewGenerator(fs, &nfo.Config{Tagline: "<ACTORS>", UseCreditedName: true, UnknownActressMode: models.UnknownActressModeSkip}).GenerateAtPath(t.Context(), stored, "/fixture.nfo", "", nil))
			data, err := afero.ReadFile(fs, "/fixture.nfo")
			require.NoError(t, err)
			var out struct {
				Actors []struct {
					Name string `xml:"name"`
				} `xml:"actor"`
				Tagline string `xml:"tagline"`
			}
			require.NoError(t, xml.Unmarshal(data, &out))
			require.Len(t, out.Actors, 1)
			require.Equal(t, "Reported Alias", out.Actors[0].Name)
			require.Equal(t, out.Actors[0].Name, preview.DisplayTitle)
			require.Equal(t, out.Actors[0].Name, out.Tagline)
		})
	}
}
