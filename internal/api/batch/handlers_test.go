package batch

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/sirupsen/logrus"
	logrustest "github.com/sirupsen/logrus/hooks/test"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/poster"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type errProfileRepo struct {
	database.ProfileRepositoryInterface
	err error
}

func (r *errProfileRepo) FindByIDOrSlugOrName(context.Context, string) (*models.Profile, error) {
	return nil, r.err
}

type failRemoveFullFS struct{ afero.Fs }

func (failRemoveFullFS) Remove(name string) error {
	if strings.HasSuffix(name, "-full.jpg") && strings.Contains(name, ".crop-") {
		return errors.New("remove blocked")
	}
	return nil
}

type safetyRegressionJob struct {
	worker.BatchJobInterface
	run func(context.Context, worker.RescrapeCmd) (*worker.RescrapeResult, error)
}

func (j *safetyRegressionJob) Rescrape(ctx context.Context, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return j.run(ctx, cmd)
}
func (j *safetyRegressionJob) RescrapeDeferred(ctx context.Context, _ string, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
	return j.run(ctx, cmd)
}
func (j *safetyRegressionJob) FinalizeRescrapes(string) {}

type admissionBlockingSource struct {
	noPosterStubScraper
	calls   atomic.Int32
	entered chan context.Context
	resume  chan struct{}
}

func (s *admissionBlockingSource) Search(ctx context.Context, id string) (*models.ScraperResult, error) {
	s.calls.Add(1)
	s.entered <- ctx
	select {
	case <-s.resume:
		return s.noPosterStubScraper.Search(ctx, id)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type cancellationJoinScraper struct {
	noPosterStubScraper
	entered, cancelled, release chan struct{}
}

func (s *cancellationJoinScraper) Search(ctx context.Context, _ string) (*models.ScraperResult, error) {
	close(s.entered)
	<-ctx.Done()
	close(s.cancelled)
	<-s.release
	return nil, ctx.Err()
}

func fromURLFixture(t *testing.T, movieID string) (*core.APIDeps, *worker.BatchJob, *stubBatchJob, *gin.Engine, *httptest.Server) {
	t.Helper()
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/" + movieID + ".mp4"})
	setJobStatus(job, models.JobStatusCompleted)
	ts := seedImgServer(t)
	stubJ := &stubBatchJob{
		getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
			if id == movieID {
				return &resultstore.MovieResult{ResultID: movieID, FileMatchInfo: models.FileMatchInfo{Path: "/path/to/" + movieID + ".mp4", MovieID: movieID}, Movie: &models.Movie{ID: movieID}}, "/path/to/" + movieID + ".mp4", true
			}
			return nil, "", false
		},
		findMovieResultFn: func(id string) (*resultstore.MovieResult, error) {
			if id == movieID {
				return &resultstore.MovieResult{Movie: &models.Movie{ID: movieID}}, nil
			}
			return nil, nil
		},
		findFilePathsFn: func(id string) []string {
			if id == movieID {
				return []string{"/path/to/" + movieID + ".mp4"}
			}
			return nil
		},
	}
	deps.JobStore = &cropErrorJobStore{job: stubJ}
	rt := testkit.GetTestRuntime(deps)
	rt.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
		return poster.NewPosterManager(deps.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
	})
	return deps, job, stubJ, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-from-url", updateBatchMoviePosterFromURL(rt)), ts
}

func callExistingNFOEndpoint(t *testing.T, rt *core.APIRuntime, jobID, resultID string) *httptest.ResponseRecorder {
	t.Helper()
	return performRequest(newTestRouter(http.MethodGet, "/batch/:id/results/:resultId/existing-nfo", getExistingNFO(rt)), http.MethodGet, "/batch/"+jobID+"/results/"+resultID+"/existing-nfo", nil)
}

func TestCancelBatchJob(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	r := newTestRouter(http.MethodPost, "/batch/:id/cancel", cancelBatchJob(testkit.GetTestRuntime(deps)))
	assert.Equal(t, 200, performRequest(r, http.MethodPost, "/batch/"+job.GetID()+"/cancel", nil).Code)
	assert.Equal(t, 404, performRequest(r, http.MethodPost, "/batch/nonexistent-job-id/cancel", nil).Code)
}

func TestUpdateBatchMoviePosterCrop(t *testing.T) {
	chdirTemp(t)
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	addMovieResult(job, "/path/to/IPX-535.mp4", "IPX-535", "Test Movie")
	setJobStatus(job, models.JobStatusCompleted)
	posterDir := filepath.Join("data", "temp", "posters", job.GetID())
	writeJPEGColor(t, filepath.Join(posterDir, "IPX-535-full.jpg"), 1000, 600, color.RGBA{R: 200, G: 120, B: 40, A: 255})
	r := newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/poster-crop", updateBatchMoviePosterCrop(testkit.GetTestRuntime(deps)))

	maxH := 500
	w := postCrop(t, r, job, "IPX-535", contracts.PosterCropRequest{X: 350, Y: 0, Width: 472, Height: 600, MaxPosterHeight: &maxH})
	require.Equal(t, 200, w.Code, w.Body.String())
	assert.Contains(t, mustUnmarshal[contracts.PosterCropResponse](t, w).CroppedPosterURL, "/api/v1/temp/posters/"+job.GetID()+"/IPX-535.jpg")
	out, err := os.Open(filepath.Join(posterDir, "IPX-535.jpg"))
	require.NoError(t, err)
	img, _, err := image.Decode(out)
	require.NoError(t, err)
	require.NoError(t, out.Close())
	assert.LessOrEqual(t, img.Bounds().Dy(), 500)

	w = postCrop(t, r, job, "IPX-535", contracts.PosterCropRequest{X: 900, Y: 0, Width: 500, Height: 600})
	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "crop bounds out of range")

	require.Equal(t, 200, postCrop(t, r, job, "IPX-535", contracts.PosterCropRequest{X: 350, Y: 0, Width: 472, Height: 600}).Code)
	out, err = os.Open(filepath.Join(posterDir, "IPX-535.jpg"))
	require.NoError(t, err)
	img, _, err = image.Decode(out)
	require.NoError(t, err)
	require.NoError(t, out.Close())
	assert.Equal(t, 600, img.Bounds().Dy())
	assert.Equal(t, 472, img.Bounds().Dx())
}

func TestRescrapeBatchMovie(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority = []string{"r18dev"}
	cfg.API.Security.AllowedDirectories = []string{"/test"}
	cases := []struct {
		name, mid string
		body      any
		addRes    bool
		want      int
	}{
		{"selected scrapers", "IPX-535", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}, Force: true}, true, 422},
		{"manual search", "ABC-123", contracts.BatchRescrapeRequest{ManualSearchInput: "IPX-535"}, true, 422},
		{"valid preset", "TEST-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}, Preset: "conservative"}, true, 422},
		{"invalid preset", "TEST-002", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}, Preset: "invalid_preset"}, true, 400},
		{"invalid json", "movie123", "{invalid-json", false, 400},
		{"missing scrapers and manual", "MOVIE-001", contracts.BatchRescrapeRequest{}, false, 400},
		{"job not found", "MOVIE-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}}, false, 404},
		{"result not found", "NONEXISTENT-MOVIE", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}}, true, 404},
		{"DMM URL", "KITAIKE-429", contracts.BatchRescrapeRequest{ManualSearchInput: "https://video.dmm.co.jp/amateur/content/?id=kitaike429", Force: true}, true, 422},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			deps := createTestDeps(t, cfg, "")
			jobID := "nonexistent-job"
			if tc.name != "job not found" {
				job := deps.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
				jobID = job.GetID()
				if tc.addRes {
					resID := tc.mid
					if tc.name == "result not found" {
						resID = "DIFFERENT-ID"
					}
					setJobResult(job, "/test/file.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{MovieID: resID}, Status: models.JobStatusCompleted})
				}
			}
			w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+jobID+"/results/"+tc.mid+"/rescrape", tc.body)
			assert.Equal(t, tc.want, w.Code, w.Body.String())
		})
	}
}

func TestExcludeAndBatchExclude(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.POST("/batch/:id/results/:resultId/exclude", excludeBatchMovie(rt))
	r.POST("/batch/:id/movies/batch-exclude", batchExcludeMovies(rt))

	job := deps.JobStore.CreateJobBatch([]string{"/p/IPX-535.mp4"})
	addMovieResult(job, "/p/IPX-535.mp4", "IPX-535", "Test")
	assert.Equal(t, 200, performRequest(r, http.MethodPost, "/batch/"+job.GetID()+"/results/IPX-535/exclude", nil).Code)
	assert.Equal(t, 404, performRequest(r, http.MethodPost, "/batch/nonexistent/results/IPX-535/exclude", nil).Code)
	assert.Equal(t, 404, performRequest(r, http.MethodPost, "/batch/"+job.GetID()+"/results/NOPE/exclude", nil).Code)

	mp := deps.JobStore.CreateJobBatch([]string{"/p/A-CD1.mp4", "/p/A-CD2.mp4"})
	addMovieResult(mp, "/p/A-CD1.mp4", "A", "MP")
	addMovieResult(mp, "/p/A-CD2.mp4", "A", "MP")
	assert.Equal(t, 200, performRequest(r, http.MethodPost, "/batch/"+mp.GetID()+"/results/A/exclude", nil).Code)

	bulk := deps.JobStore.CreateJobBatch([]string{"/p/1.mp4", "/p/2.mp4", "/p/3.mp4"})
	addMovieResult(bulk, "/p/1.mp4", "M1", "T1")
	addMovieResult(bulk, "/p/2.mp4", "M2", "T2")
	setJobResult(bulk, "/p/3.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/p/3.mp4", MovieID: "ABP-071"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABP-071DOD", Title: "Alias"}})
	resp := mustUnmarshal[contracts.BatchExcludeResponse](t, doJSON(t, r, http.MethodPost, "/batch/"+bulk.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"M1", "ABP-071", "MISSING"}}))
	assert.ElementsMatch(t, []string{"M1", "ABP-071"}, resp.Excluded)
	assert.Len(t, resp.Failed, 1)
	resp = mustUnmarshal[contracts.BatchExcludeResponse](t, doJSON(t, r, http.MethodPost, "/batch/"+bulk.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"M2"}}))
	assert.Equal(t, models.JobStatusCancelled, resp.Job.Status)
	allMiss := mustUnmarshal[contracts.BatchExcludeResponse](t, doJSON(t, r, http.MethodPost, "/batch/"+bulk.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"MISS-1", "MISS-2"}}))
	assert.Empty(t, allMiss.Excluded)
	assert.Len(t, allMiss.Failed, 2)
}

func TestOrganizeSecurityAndStateMachineAndModes(t *testing.T) {
	temp := t.TempDir()
	allowed, denied := filepath.Join(temp, "allowed"), filepath.Join(temp, "denied")
	require.NoError(t, os.Mkdir(allowed, 0o755))
	require.NoError(t, os.Mkdir(denied, 0o755))
	for _, tc := range []struct {
		dest string
		want int
	}{{allowed, 200}, {denied, 403}, {filepath.Join(allowed, "..", "denied"), 403}} {
		cfg := &config.Config{Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: "organize"}}, API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{allowed}, DeniedDirectories: []string{denied}}}}
		deps := createTestDeps(t, cfg, "")
		job := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
		setJobStatus(job, models.JobStatusCompleted)
		assert.Equal(t, tc.want, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{Destination: tc.dest}).Code)
	}

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{"/test", "/path", "/output"}
	cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat = "<ID>", "<ID>"
	deps := createTestDeps(t, cfg, "")
	job := deps.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
	assert.Equal(t, models.JobStatusPending, job.Lifecycle().GetJobStatus())
	setJobStatus(job, models.JobStatusRunning)
	setJobStatus(job, models.JobStatusCompleted)
	setJobStatus(job, models.JobStatusRunning)
	setJobStatus(job, models.JobStatusOrganized)
	require.NotNil(t, job.GetStatus().OrganizedAt)
	r := newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(deps)))
	w := doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/test/output"})
	assert.Equal(t, 400, w.Code)
	assert.Contains(t, w.Body.String(), "Job must be completed before organizing")
	setJobStatus(job, models.JobStatusRunning)
	defer setJobStatus(job, models.JobStatusCompleted)
	assert.Nil(t, job.GetStatus().OrganizedAt)

	for _, tc := range []struct {
		mode, cfgMode, errSub string
		want                  int
	}{
		{"organize", "in-place", "", 200},
		{"in-place", "organize", "", 200},
		{"preview", "organize", "Preview mode should use the preview endpoint", 400},
		{"invalid-mode", "organize", "", 400},
		{"", "organize", "", 200},
	} {
		c := &config.Config{
			Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: config.GetOperationMode(tc.cfgMode)}},
			API:    config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/path", "/output"}}},
		}
		d := createTestDeps(t, c, "")
		j := createJobWithWF(d, c, []string{"/path/to/file.mp4"})
		addMovieResult(j, "/path/to/file.mp4", "TEST-001", "Test")
		setJobStatus(j, models.JobStatusCompleted)
		w := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(d))), http.MethodPost, "/batch/"+j.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/output", OperationMode: tc.mode})
		assert.Equal(t, tc.want, w.Code, w.Body.String())
		if tc.errSub != "" {
			assert.Contains(t, w.Body.String(), tc.errSub)
		}
	}
	prevCfg := &config.Config{Output: config.OutputConfig{Template: config.OutputTemplateConfig{FolderFormat: "<ID>", FileFormat: "<ID>"}}, API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/path", "/output"}}}}
	pd := createTestDeps(t, prevCfg, "")
	pj := createJobWithWF(pd, prevCfg, []string{"/path/to/TEST-001.mp4"})
	addMovieResult(pj, "/path/to/TEST-001.mp4", "TEST-001", "Test Movie")
	pw := doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(pd))), http.MethodPost, "/batch/"+pj.GetID()+"/results/TEST-001/preview", contracts.OrganizePreviewRequest{Destination: "/output", OperationMode: "invalid-mode"})
	assert.Equal(t, 400, pw.Code)
	assert.Contains(t, pw.Body.String(), "invalid operation mode")
}

func TestBatchBrowseSourcePathAndCancelCleanup(t *testing.T) {
	source, other := t.TempDir(), t.TempDir()
	file := filepath.Join(source, "SYNTHETIC-001.mp4")
	regular := filepath.Join(source, "not-a-directory")
	require.NoError(t, os.WriteFile(regular, []byte("fixture"), 0o600))
	root := filepath.VolumeName(source) + string(filepath.Separator)
	type sc struct {
		name  string
		files []string
		total int
		want  string
	}
	cases := []sc{
		{"one", []string{file}, 1, source},
		{"same parent", []string{file, filepath.Join(source, "SYNTHETIC-001-pt2.mp4")}, 2, source},
		{"legacy absent", nil, 1, ""},
		{"empty", nil, 0, ""},
		{"incomplete", []string{file}, 2, ""},
		{"invalid total", []string{file}, -1, ""},
		{"diff parents", []string{file, filepath.Join(other, "SYNTHETIC-002.mp4")}, 2, ""},
		{"nested", []string{file, filepath.Join(source, "nested", "SYNTHETIC-002.mp4")}, 2, ""},
		{"empty path", []string{""}, 1, ""},
		{"relative", []string{"relative/video.mp4"}, 1, ""},
		{"unclean", []string{source + string(filepath.Separator) + ".." + string(filepath.Separator) + "video.mp4"}, 1, ""},
		{"nul", []string{filepath.Join(source, "bad\x00.mp4")}, 1, ""},
		{"missing parent", []string{filepath.Join(source, "missing", "video.mp4")}, 1, filepath.Join(source, "missing")},
		{"non-dir parent", []string{filepath.Join(regular, "video.mp4")}, 1, regular},
		{"fs root", []string{filepath.Join(root, "video.mp4")}, 1, ""},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, sc{"backslash", []string{filepath.Join(source, `part\one.mp4`)}, 1, source}, sc{"win drive", []string{`C:\videos\movie.mp4`}, 1, ""}, sc{"win unc", []string{`\\server\share\movie.mp4`}, 1, ""})
	} else {
		cases = append(cases, sc{"win drive", []string{`C:\videos\movie.mp4`}, 1, `C:\videos`}, sc{"diff drives", []string{`C:\videos\one.mp4`, `D:\videos\two.mp4`}, 2, ""}, sc{"win unc", []string{`\\server\share\videos\movie.mp4`}, 1, `\\server\share\videos`}, sc{"diff unc", []string{`\\server\one\videos\a.mp4`, `\\server\two\videos\b.mp4`}, 2, ""}, sc{"drive root", []string{`C:\movie.mp4`}, 1, ""}, sc{"unc root", []string{`\\server\share\movie.mp4`}, 1, ""})
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, batchBrowseSourcePath(tc.files, tc.total), tc.name)
	}
	absent := filepath.Join(t.TempDir(), "missing-source")
	payload, _ := json.Marshal(map[string]any{"id": "j", "total_files": 1, "files": []string{filepath.Join(absent, "A.mp4")}, "destination": t.TempDir(), "results": map[string]any{}})
	st := makeBatchJobStatus(t, string(payload))
	assert.Equal(t, absent, buildBatchJobResponse(st).BrowseSourcePath)
	assert.Equal(t, absent, buildBatchJobSlimResponse(st).BrowseSourcePath)
	st.Files = nil
	for _, resp := range []any{buildBatchJobResponse(st), buildBatchJobSlimResponse(st)} {
		raw, _ := json.Marshal(resp)
		assert.NotContains(t, string(raw), "browse_source_path")
	}

	for _, completes := range []bool{true, false} {
		t.Run(fmt.Sprintf("cancel_cleanup=%v", completes), func(t *testing.T) {
			deps := createTestDeps(t, &config.Config{}, "")
			fs := afero.NewMemMapFs()
			deps.Fs = fs
			rt := testkit.GetTestRuntime(deps)
			synctest.Test(t, func(t *testing.T) {
				const jid = "12345678-1234-1234-1234-123456789abc"
				rdir := filepath.Join(string(filepath.Separator), "cancel-test")
				pdir := filepath.Join(rdir, "posters", jid)
				otherP := filepath.Join(rdir, "posters", "other-job", "poster.jpg")
				require.NoError(t, fs.MkdirAll(pdir, 0o755))
				require.NoError(t, afero.WriteFile(fs, filepath.Join(pdir, "poster.jpg"), []byte("poster"), 0o644))
				require.NoError(t, fs.MkdirAll(filepath.Dir(otherP), 0o755))
				require.NoError(t, afero.WriteFile(fs, otherP, []byte("preserve"), 0o644))
				done := make(chan struct{})
				var cancelCalls int
				job := &stubBatchJob{
					id: jid,
					statusFn: func() *worker.BatchJobStatus {
						return &worker.BatchJobStatus{Status: models.JobStatusRunning, TempDir: rdir}
					},
					cancelFn: func() { cancelCalls++ },
					doneFn:   func() <-chan struct{} { return done },
				}
				deps.JobStore = &excludeEdgeStore{job: job}
				require.Equal(t, 200, performRequest(newTestRouter(http.MethodPost, "/batch/:id/cancel", cancelBatchJob(rt)), http.MethodPost, "/batch/"+jid+"/cancel", nil).Code)
				assert.Equal(t, 1, cancelCalls)
				synctest.Wait()
				time.Sleep(4 * time.Second)
				synctest.Wait()
				ok, _ := afero.DirExists(fs, pdir)
				require.True(t, ok)
				if completes {
					close(done)
				} else {
					time.Sleep(time.Second)
				}
				synctest.Wait()
				ok, _ = afero.Exists(fs, pdir)
				require.False(t, ok)
				data, _ := afero.ReadFile(fs, otherP)
				assert.Equal(t, "preserve", string(data))
			})
		})
	}
}

func TestDiscoverSiblingParts(t *testing.T) {
	t.Run("skips absolute paths from relative scan", func(t *testing.T) {
		root := t.TempDir()
		t.Chdir(root)
		makeParts := func(dir string) (string, string) {
			require.NoError(t, os.Mkdir(dir, 0o755))
			a, b := filepath.Join(dir, "QZT-535-pt1.mp4"), filepath.Join(dir, "QZT-535-pt2.mp4")
			require.NoError(t, os.WriteFile(a, []byte("a"), 0o644))
			require.NoError(t, os.WriteFile(b, []byte("b"), 0o644))
			return a, b
		}
		absA, absB := makeParts(filepath.Join(root, "absolute"))
		relA, relB := makeParts("relative")
		absRelA, _ := filepath.Abs(relA)
		absRelB, _ := filepath.Abs(relB)
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		apiCfg := core.ConfigFromAppConfig(cfg)
		deps := createTestDeps(t, cfg, "")
		files, meta := discoverSiblingPartsWithMetadata(t.Context(), []string{absA, relA}, testkit.GetTestRuntime(deps).Snapshot(), apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.Equal(t, []string{absA, relA, absB}, files)
		assert.Equal(t, 2, meta[absB].PartNumber)
		assert.NotContains(t, meta, absRelA)
		assert.NotContains(t, meta, absRelB)
	})
	t.Run("empty, single, multipart, disallowed", func(t *testing.T) {
		dir := t.TempDir()
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories, cfg.API.Security.MaxFilesPerScan = []string{dir}, 100
		apiCfg := core.ConfigFromAppConfig(cfg)
		deps := createTestDeps(t, cfg, "")
		snap := testkit.GetTestRuntime(deps).Snapshot()
		f, m := discoverSiblingPartsWithMetadata(context.Background(), nil, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.True(t, len(f) == 0 && m == nil)
		single := filepath.Join(dir, "IPX-123.mp4")
		p1, p2 := filepath.Join(dir, "IPX-535-pt1.mp4"), filepath.Join(dir, "IPX-535-pt2.mp4")
		for _, p := range []string{single, p1, p2} {
			require.NoError(t, os.WriteFile(p, []byte("v"), 0o644))
		}
		f, m = discoverSiblingPartsWithMetadata(context.Background(), []string{single}, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.Equal(t, []string{single}, f)
		assert.False(t, m[single].IsMultiPart)
		f, m = discoverSiblingPartsWithMetadata(context.Background(), []string{p1}, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
		assert.ElementsMatch(t, []string{p1, p2}, f)
		assert.True(t, m[p1].IsMultiPart && m[p2].IsMultiPart)
		deniedCfg := config.DefaultConfig(nil, nil)
		deniedCfg.API.Security.AllowedDirectories = []string{filepath.Join(dir, "elsewhere")}
		deniedAPI := core.ConfigFromAppConfig(deniedCfg)
		f, _ = discoverSiblingPartsWithMetadata(context.Background(), []string{p1}, testkit.GetTestRuntime(createTestDeps(t, deniedCfg, "")).Snapshot(), deniedAPI.SecurityConfig(), deniedAPI.ScannerConfig())
		assert.Equal(t, []string{p1}, f)
		zeroAPI := core.ConfigFromAppConfig(&config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{dir}}}})
		f, _ = discoverSiblingPartsWithMetadata(context.Background(), []string{p1}, snap, zeroAPI.SecurityConfig(), zeroAPI.ScannerConfig())
		assert.ElementsMatch(t, []string{p1, p2}, f)
	})
}

func TestGetExistingNFO(t *testing.T) {
	cfg := &config.Config{Metadata: config.MetadataConfig{NFO: config.NFOConfig{Feature: config.NFOFeatureConfig{Enabled: true}, Format: config.NFOFormatConfig{FilenameTemplate: "<ID>.nfo"}}}}
	t.Run("snapshot error 500", func(t *testing.T) {
		_, deps, rt, src, _ := setupBatchProfileEnv(t)
		deps.Repos.ProfileRepo = &errProfileRepo{ProfileRepositoryInterface: deps.Repos.ProfileRepo, err: errors.New("profile db unavailable")}
		vp := filepath.Join(src, "IPX-535.mp4")
		job := deps.JobStore.CreateJobBatch([]string{vp})
		require.NoError(t, job.Controller().SetProfileID("prof-broken"))
		res := addMovieResult(job, vp, "IPX-535", "Title")
		assert.Equal(t, 500, callExistingNFOEndpoint(t, rt, job.GetID(), res.ResultID).Code)
	})
	t.Run("found, missing, bad xml, not found, early returns", func(t *testing.T) {
		dir := t.TempDir()
		vp := filepath.Join(dir, "IPX-535.mp4")
		require.NoError(t, os.WriteFile(filepath.Join(dir, "IPX-535.nfo"), []byte(`<?xml version="1.0" encoding="UTF-8"?>
<movie>
  <title>[MKMP-094] Ayaka Tomoda</title>
  <id>IPX-535</id>
  <uniqueid type="contentid" default="true">ipx00535</uniqueid>
  <plot>An existing NFO plot that differs from the scraped description.</plot>
  <runtime>120</runtime>
  <maker>SOD</maker>
  <label>IP Premium</label>
  <genre>Digital Mosaic</genre>
  <thumb aspect="poster">https://example.com/covers/existing.jpg</thumb>
</movie>`), 0o644))
		deps := createTestDeps(t, cfg, "")
		rt := testkit.GetTestRuntime(deps)
		job := deps.JobStore.CreateJobBatch([]string{vp})
		res := &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: vp, MovieID: "IPX-535"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Ayaka Tomoda", Description: "A freshly scraped description.", Runtime: 120, Maker: "SOD", Label: "IP Premium"}}
		setJobResult(job, vp, res)
		got := mustUnmarshal[contracts.ExistingNFOResponse](t, callExistingNFOEndpoint(t, rt, job.GetID(), res.ResultID))
		require.NotNil(t, got.ExistingNFO)
		assert.Equal(t, "[MKMP-094] Ayaka Tomoda", got.ExistingNFO.Title)
		assert.NotEmpty(t, got.NFODifferences)
		assert.Equal(t, 404, callExistingNFOEndpoint(t, rt, "missing", "r").Code)
		assert.Equal(t, 404, callExistingNFOEndpoint(t, rt, job.GetID(), "missing").Code)

		d2 := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(d2, "IPX-535.nfo"), []byte("bad << xml"), 0o644))
		for _, tc := range []*resultstore.MovieResult{
			{ResultID: "badxml", FileMatchInfo: models.FileMatchInfo{Path: filepath.Join(d2, "IPX-535.mp4"), MovieID: "IPX-535"}, Movie: &models.Movie{ID: "IPX-535"}},
			{ResultID: "nonfo", FileMatchInfo: models.FileMatchInfo{Path: filepath.Join(t.TempDir(), "IPX-535.mp4"), MovieID: "IPX-535"}, Movie: &models.Movie{ID: "IPX-535"}},
			{ResultID: "nilmovie", FileMatchInfo: models.FileMatchInfo{Path: vp, MovieID: "IPX-535"}},
			{ResultID: "emptyid", FileMatchInfo: models.FileMatchInfo{Path: vp, MovieID: "IPX-535"}, Movie: &models.Movie{Title: "x"}},
			{ResultID: "emptypath", FileMatchInfo: models.FileMatchInfo{MovieID: "IPX-535"}, Movie: &models.Movie{ID: "IPX-535"}},
		} {
			j := deps.JobStore.CreateJobBatch([]string{vp})
			setJobResult(j, vp, tc)
			resp := mustUnmarshal[contracts.ExistingNFOResponse](t, callExistingNFOEndpoint(t, rt, j.GetID(), tc.ResultID))
			assert.Nil(t, resp.ExistingNFO, tc.ResultID)
		}
	})
}

func TestFactoryUnavailable503Endpoints(t *testing.T) {
	deps := createTestDeps(t, badRegexConfig(), "")
	rt := testkit.GetTestRuntime(deps)
	job := deps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	addMovieResult(job, "/path/to/IPX-535.mp4", "IPX-535", "Original")
	setJobStatus(job, models.JobStatusCompleted)
	r := gin.New()
	r.POST("/batch/:id/organize", organizeJob(rt))
	r.POST("/batch/:id/update", updateBatchJob(rt))
	r.POST("/batch/:id/movies/batch-rescrape", batchRescrapeMovies(rt))
	r.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(rt))
	id := job.GetID()
	for _, tc := range []struct {
		path string
		body any
	}{
		{"/batch/" + id + "/organize", contracts.OrganizeRequest{Destination: "/output"}},
		{"/batch/" + id + "/update", nil},
		{"/batch/" + id + "/movies/batch-rescrape", contracts.BulkRescrapeRequest{MovieIDs: []string{"IPX-535"}, SelectedScrapers: []string{"mock"}}},
		{"/batch/" + id + "/results/IPX-535/rescrape", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"mock"}}},
	} {
		assert.Equal(t, 503, doJSON(t, r, http.MethodPost, tc.path, tc.body).Code, tc.path)
	}
	_, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{Files: []string{"/path/to/file.mp4"}, SelectedScrapers: []string{"mock"}})
	assert.Error(t, err)
}

func TestMovieSourcesAndFieldOverride(t *testing.T) {
	deps, job, rid := setupOverrideJob(t)
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.GET("/batch/:id/results/:resultId/sources", getBatchMovieSources(rt))
	r.POST("/batch/:id/results/:resultId/field-override", overrideBatchMovieField(rt))

	sr := mustUnmarshal[contracts.SourceResultsResponse](t, performRequest(r, http.MethodGet, "/batch/"+job.GetID()+"/results/"+rid+"/sources", nil))
	require.Len(t, sr.Results, 2)
	assert.Equal(t, "r18dev", sr.Results[0].Source)
	assert.Equal(t, 404, performRequest(r, http.MethodGet, "/batch/nonexistent/results/ABC/sources", nil).Code)
	assert.Equal(t, 404, performRequest(r, http.MethodGet, "/batch/"+job.GetID()+"/results/NOPE/sources", nil).Code)

	empty := deps.JobStore.CreateJobBatch([]string{"/p/ABC-123.mp4"})
	addMovieResult(empty, "/p/ABC-123.mp4", "ABC-123", "")
	er := mustUnmarshal[contracts.SourceResultsResponse](t, performRequest(r, http.MethodGet, "/batch/"+empty.GetID()+"/results/ABC-123/sources", nil))
	require.Len(t, er.Results, 1)
	assert.Equal(t, "scraper", er.Results[0].Source)

	fo := mustUnmarshal[contracts.FieldOverrideResponse](t, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/"+rid+"/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}))
	assert.Equal(t, "DMMMaker", fo.Movie.Maker)
	assert.Equal(t, "dmm", fo.FieldSources["maker"])
	assert.Equal(t, 400, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/"+rid+"/field-override", "{bad").Code)
	assert.Equal(t, 404, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/NOPE/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}).Code)
	assert.Equal(t, 400, doJSON(t, r, http.MethodPost, "/batch/"+job.GetID()+"/results/"+rid+"/field-override", contracts.FieldOverrideRequest{Field: "bogus_field", Source: "dmm"}).Code)
}

func TestErrorMappersAndHelpers(t *testing.T) {
	c, _ := newGinCtx(t)
	assert.False(t, mapBatchEditError(c, nil))
	for _, tc := range []struct {
		err  error
		code int
	}{
		{worker.ErrJobGone, 410}, {worker.ErrJobNotFound, 404}, {worker.ErrMovieFamilyEmpty, 404},
		{worker.ErrEditNotAdmitted, 409}, {worker.ErrFamilyRekeyed, 409}, {&worker.EditAdmissionConflictError{Message: "id"}, 409},
	} {
		c2, w := newGinCtx(t)
		assert.True(t, mapBatchEditError(c2, tc.err))
		assert.Equal(t, tc.code, w.Code)
	}
	c3, _ := newGinCtx(t)
	assert.False(t, mapBatchEditError(c3, errors.New("plain")))
	c4, w4 := newGinCtx(t)
	_, _, ok := admitOrWriteError(c4, func(string) (worker.BatchJobInterface, func(), error) { return nil, nil, errors.New("boom") })
	assert.False(t, ok)
	assert.Equal(t, 500, w4.Code)

	for _, tc := range []struct {
		err  error
		code int
	}{
		{errors.New("SSRF blocked: private"), 400}, {errors.New("download failed: timeout"), 502},
		{errors.New("unexpected status 503"), 502}, {errors.New("plain boom"), 500},
	} {
		cw, ww := newGinCtx(t)
		writeEditOpError(cw, tc.err)
		assert.Equal(t, tc.code, ww.Code)
	}
	for _, tc := range []struct {
		err  error
		code int
	}{
		{&worker.EditAdmissionConflictError{Message: "witness"}, 409},
		{fmt.Errorf("outer: %w", &worker.EditAdmissionConflictError{Message: "w"}), 409},
		{errors.New("boom"), 500},
	} {
		cw, ww := newGinCtx(t)
		writeRescrapeOpError(cw, tc.err)
		assert.Equal(t, tc.code, ww.Code)
	}
	mj := &stubBatchJob{
		getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
			assert.Equal(t, "nope", id)
			return nil, "", false
		},
	}
	assert.Nil(t, currentResultRevision(mj, "nope"))
	assert.Nil(t, familyRevisions(mj, "nope"))
	mj2 := &stubBatchJob{
		getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
			assert.Equal(t, "res-x", id)
			return &resultstore.MovieResult{}, "/f/a.mp4", true
		},
		findFilePathsFn:  func(string) []string { return []string{"/f/a.mp4"} },
		getMovieResultFn: func(string) (*resultstore.MovieResult, error) { return nil, errors.New("wedged") },
	}
	assert.Empty(t, familyRevisions(mj2, "res-x"))
	assert.True(t, rescrapeNotAllowed(&worker.BatchJobStatus{IsDeleted: true}))
}

func TestPosterAndMockedEdgePaths(t *testing.T) {
	t.Run("crop family moved and commit failure and promote witness", func(t *testing.T) {
		deps, job, r := cropJobFixture(t, "CROPE-9")
		var cropCalls int
		mj := &stubBatchJob{
			getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
				assert.Equal(t, "CROPE-9", id)
				cropCalls++
				if cropCalls == 1 {
					return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-9.mp4", MovieID: "CROPE-9"}, Movie: &models.Movie{ID: "CROPE-9"}}, "/path/to/CROPE-9.mp4", true
				}
				return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-9.mp4", MovieID: "OTHER-3"}, Movie: &models.Movie{ID: "OTHER-3"}}, "/path/to/CROPE-9.mp4", true
			},
			findMovieResultFn:   func(string) (*resultstore.MovieResult, error) { return nil, nil },
			findFilePathsFn:     func(string) []string { return []string{"/path/to/CROPE-9.mp4"} },
			withMovieEditLockFn: func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(nil) },
		}
		deps.JobStore = &cropErrorJobStore{job: mj}
		assert.Equal(t, 409, postCrop(t, r, job, "CROPE-9", contracts.PosterCropRequest{Width: 100, Height: 100}).Code)

		deps2, job2, r2 := cropJobFixture(t, "CROPE-5")
		var capOps *worker.LockedMovieOps
		_ = worker.NewPosterEditor(resultstore.New(0, nil), nil).WithMovieEditLock("CROPE-5", func(m *worker.LockedMovieOps) error { capOps = m; return nil })
		mj2 := &stubBatchJob{
			getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
				assert.Equal(t, "CROPE-5", id)
				return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-5.mp4", MovieID: "CROPE-5"}, Movie: &models.Movie{ID: "CROPE-5"}}, "/path/to/CROPE-5.mp4", true
			},
			findMovieResultFn:   func(string) (*resultstore.MovieResult, error) { return nil, nil },
			findFilePathsFn:     func(string) []string { return []string{"/path/to/CROPE-5.mp4"} },
			withMovieEditLockFn: func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(capOps) },
		}
		deps2.JobStore = &cropErrorJobStore{job: mj2}
		assert.Equal(t, 404, postCrop(t, r2, job2, "CROPE-5", contracts.PosterCropRequest{Width: 100, Height: 100}).Code)

		deps3, job3, r3 := cropJobFixture(t, "CROPE-7")
		deps3.Fs = &brokenFS{Fs: deps3.GetFs(), failRenameAt: map[int]bool{3: true, 4: true, 5: true}}
		w := postCrop(t, r3, job3, "CROPE-7", contracts.PosterCropRequest{Width: 100, Height: 100})
		require.Equal(t, 500, w.Code)
		assert.Contains(t, w.Body.String(), "byte promotion")
		require.NotNil(t, storedMovie(t, deps3, job3, "/path/to/CROPE-7.mp4").Poster.PosterCropBounds)
		matches, _ := filepath.Glob(filepath.Join("data/temp/posters", job3.GetID(), ".crop-*.json"))
		require.NotEmpty(t, matches)

		deps4, job4, r4 := cropJobFixture(t, "CROPE-S")
		deps4.Fs = &failRemoveFullFS{Fs: deps4.GetFs()}
		_ = postCrop(t, r4, job4, "CROPE-S", contracts.PosterCropRequest{Width: 100, Height: 100})

		_, job5, r5 := cropJobFixture(t, "P4-ID-001")
		p5 := filepath.Join("data/temp/posters", job5.GetID(), "P4-ID-001-full.jpg")
		id5, _ := assetidentity.Measure(afero.NewOsFs(), p5)
		require.NoError(t, os.WriteFile(p5, []byte("different"), 0o644))
		assert.Equal(t, 409, postCrop(t, r5, job5, "P4-ID-001", contracts.PosterCropRequest{Width: 100, Height: 100, ExpectedPosterRevision: &id5.Revision, ExpectedPosterFingerprint: id5.Fingerprint}).Code)

		_, job6, r6 := cropJobFixture(t, "P4-ID-002")
		assert.Equal(t, 400, doJSON(t, r6, http.MethodPatch, "/batch/"+job6.GetID()+"/results/P4-ID-002", `{"movie":{"id":"P4-ID-002","poster_crop_bounds":{"x":0,"y":0,"width":0.4,"height":1,"source_fingerprint":"not-a-sha"}}}`).Code)
	})
	t.Run("from-url mock edge paths", func(t *testing.T) {
		_, job1, m1, r1, ts1 := fromURLFixture(t, "URLC-1")
		c1 := 0
		m1.getFileResultFn = func(id string) (*resultstore.MovieResult, string, bool) {
			c1++
			if c1 == 1 {
				return &resultstore.MovieResult{ResultID: "URLC-1", FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-1.mp4", MovieID: "URLC-1"}, Movie: &models.Movie{ID: "URLC-1"}}, "/path/to/URLC-1.mp4", true
			}
			return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-1.mp4", MovieID: "OTHER-9"}, Movie: &models.Movie{ID: "OTHER-9"}}, "/path/to/URLC-1.mp4", true
		}
		assert.Equal(t, 409, postFromURLRequest(t, r1, job1, "URLC-1", ts1.URL+"/pic.jpg").Code)

		_, job2, m2, r2, ts2 := fromURLFixture(t, "URLC-2")
		c2 := 0
		m2.getFileResultFn = func(string) (*resultstore.MovieResult, string, bool) {
			c2++
			if c2 == 1 {
				return &resultstore.MovieResult{ResultID: "URLC-2", FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-2.mp4", MovieID: "URLC-2"}, Movie: &models.Movie{ID: "URLC-2"}}, "/path/to/URLC-2.mp4", true
			}
			return &resultstore.MovieResult{ResultID: "URLC-2", Revision: 5, FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-2.mp4", MovieID: "URLC-2"}, Movie: &models.Movie{ID: "URLC-2"}}, "/path/to/URLC-2.mp4", true
		}
		assert.Equal(t, 409, postFromURLRequest(t, r2, job2, "URLC-2", ts2.URL+"/pic.jpg").Code)

		_, job3, m3, r3, ts3 := fromURLFixture(t, "URLC-3")
		var capOps *worker.LockedMovieOps
		_ = worker.NewPosterEditor(resultstore.New(0, nil), nil).WithMovieEditLock("URLC-3", func(m *worker.LockedMovieOps) error { capOps = m; return nil })
		m3.withMovieEditLockFn = func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(capOps) }
		assert.Equal(t, 404, postFromURLRequest(t, r3, job3, "URLC-3", ts3.URL+"/pic.jpg").Code)

		deps5, job5, _, r5, ts5 := fromURLFixture(t, "URLC-5")
		deps5.Fs = &brokenFS{Fs: deps5.GetFs(), failRenameAt: map[int]bool{1: true}}
		assert.Equal(t, 500, postFromURLRequest(t, r5, job5, "URLC-5", ts5.URL+"/pic.jpg").Code)

		_, job6, _, r6, _ := fromURLFixture(t, "URLC-6")
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		port := ln.Addr().(*net.TCPAddr).Port
		_ = ln.Close()
		w6 := postFromURLRequest(t, r6, job6, "URLC-6", "http://127.0.0.1:"+strconv.Itoa(port)+"/pic.jpg")
		assert.True(t, w6.Code == 500 || w6.Code == 502)

		deps7, job7, _, r7, ts7 := fromURLFixture(t, "URLC-7")
		deps7.Fs = &brokenFS{Fs: deps7.GetFs(), failMkdirAll: func(string) bool { return true }}
		rt7 := testkit.GetTestRuntime(deps7)
		rt7.GetRuntime().InvalidatePosterManager()
		rt7.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
			return poster.NewPosterManager(deps7.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
		})
		assert.Equal(t, 500, postFromURLRequest(t, r7, job7, "URLC-7", ts7.URL+"/pic.jpg").Code)

		deps8, job8, r8, ts8 := fromURLFixtureRealJob(t, "URLC-8")
		pdir := filepath.Join("data/temp", "posters", job8.GetID())
		_ = deps8.GetFs().MkdirAll(pdir, 0o755)
		_ = afero.WriteFile(deps8.GetFs(), filepath.Join(pdir, ".promote-URLC-8.json"), []byte("{}"), 0o644)
		assert.Equal(t, 409, postFromURLRequest(t, r8, job8, "URLC-8", ts8.URL+"/pic.jpg").Code)

		deps9, job9, r9, ts9 := fromURLFixtureRealJob(t, "URLC-9")
		deps9.Fs = &brokenFS{Fs: deps9.GetFs(), failRenameAt: map[int]bool{2: true}}
		_ = postFromURLRequest(t, r9, job9, "URLC-9", ts9.URL+"/pic.jpg")
	})
	t.Run("exclude, delete, field override, apply start errors", func(t *testing.T) {
		mj := &stubBatchJob{
			getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
				assert.Equal(t, "EX-1", id)
				return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/f/ex.mp4", MovieID: "EX-1"}, Movie: &models.Movie{ID: "EX-1"}}, "/f/ex.mp4", true
			},
			findFilePathsFn: func(string) []string { return []string{"/f/ex.mp4"} },
			excludeFamilyFn: func(_ context.Context, id string) error {
				assert.Equal(t, "EX-1", id)
				return worker.ErrJobGone
			},
		}
		d := createTestDeps(t, &config.Config{}, "")
		d.JobStore = &excludeEdgeStore{job: mj}
		assert.Equal(t, 410, performRequest(newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/exclude", excludeBatchMovie(testkit.GetTestRuntime(d))), http.MethodPost, "/batch/job-any/results/EX-1/exclude", nil).Code)

		mj2 := &stubBatchJob{
			getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
				if id == "A-1" {
					return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "A-1"}, Movie: &models.Movie{ID: "A-1"}}, "/f/a.mp4", true
				}
				return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "B-1"}, Movie: &models.Movie{ID: "B-1"}}, "/f/b.mp4", true
			},
			findFilePathsFn: func(id string) []string {
				if id == "A-1" {
					return []string{"/f/a.mp4"}
				}
				return []string{"/f/b.mp4"}
			},
			excludeFamilyFn: func(_ context.Context, id string) error {
				if id == "A-1" {
					return nil
				}
				return worker.ErrEditNotAdmitted
			},
		}
		d2 := createTestDeps(t, &config.Config{}, "")
		d2.JobStore = &excludeEdgeStore{job: mj2}
		resp := mustUnmarshal[contracts.BatchExcludeResponse](t, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(d2))), http.MethodPost, "/batch/job-any/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"A-1", "B-1"}}))
		require.Len(t, resp.Failed, 1)
		require.Len(t, resp.Excluded, 1)

		for _, tc := range []struct {
			err  error
			want int
		}{{worker.ErrJobGone, 410}, {worker.ErrJobNotFound, 404}, {errors.New("permission denied"), 500}} {
			dd := createTestDeps(t, &config.Config{}, "")
			dd.JobStore = &excludeEdgeStore{job: &stubBatchJob{}, deleteErr: tc.err}
			assert.Equal(t, tc.want, performRequest(newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(dd))), http.MethodDelete, "/batch/j", nil).Code)
		}

		mf := &stubBatchJob{
			applyFieldOvrFn: func(_ context.Context, rid, field, src string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
				assert.Equal(t, []string{"FO-9", "maker", "dmm"}, []string{rid, field, src})
				return nil, nil, nil, errors.New("plain boom")
			},
		}
		df := createTestDeps(t, &config.Config{}, "")
		df.JobStore = &excludeEdgeStore{job: mf}
		assert.Equal(t, 500, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(df))), http.MethodPost, "/batch/j/results/FO-9/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}).Code)

		da := createTestDeps(t, &config.Config{}, "")
		rt := testkit.GetTestRuntime(da)
		done := make(chan struct{})
		ma := &stubBatchJob{
			id:           "job-apply-edge",
			startApplyFn: func(context.Context, worker.ApplyPhaseConfig) error { close(done); return errors.New("apply wedged") },
		}
		da.JobStore = &excludeEdgeStore{job: ma, persistErr: errors.New("disk read-only")}
		c, _ := newGinCtx(t)
		prepareAndLaunchApply(c, rt, rt.Snapshot(), ma, worker.ApplyPhaseConfig{}, "done")
		waitSignal(t, done, "apply start error")
	})
}

type stubBatchOpRepo struct {
	database.BatchFileOperationRepositoryInterface
	countByJobIDs         func(context.Context, []string) (map[string]int64, error)
	countRevertedByJobIDs func(context.Context, []string) (map[string]int64, error)
	countNoOpByJobIDs     func(context.Context, []string) (map[string]int64, error)
}

func (r *stubBatchOpRepo) CountByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countByJobIDs(ctx, ids)
}
func (r *stubBatchOpRepo) CountRevertedByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countRevertedByJobIDs(ctx, ids)
}
func (r *stubBatchOpRepo) CountNoOpByBatchJobIDs(ctx context.Context, ids []string) (map[string]int64, error) {
	return r.countNoOpByJobIDs(ctx, ids)
}

func TestListJobsAndParseAndSafetyAndRequestHelpers(t *testing.T) {
	t.Run("list jobs pagination, errors, malformed plan", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			in   ListJobsInput
			mock func(*testing.T, *stubJobRepo, *stubBatchOpRepo)
			want string
		}{
			{"negative limit", ListJobsInput{Limit: -1, Offset: -1}, func(_ *testing.T, jr *stubJobRepo, _ *stubBatchOpRepo) {
				jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{{ID: "kept"}}, nil }
			}, ""},
			{"malformed plan", ListJobsInput{Limit: 10}, func(t *testing.T, jr *stubJobRepo, or *stubBatchOpRepo) {
				raw := "{"
				jr.list = func(context.Context) ([]models.Job, error) {
					return []models.Job{{ID: "bad-plan", ApplyPlan: &raw}}, nil
				}
				or.countByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"bad-plan"}, ids)
					return map[string]int64{}, nil
				}
				or.countRevertedByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"bad-plan"}, ids)
					return map[string]int64{}, nil
				}
				or.countNoOpByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"bad-plan"}, ids)
					return map[string]int64{}, nil
				}
			}, ""},
			{"op count err", ListJobsInput{Limit: 10}, func(t *testing.T, jr *stubJobRepo, or *stubBatchOpRepo) {
				jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{sampleJob("job-1", time.Now())}, nil }
				or.countByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"job-1"}, ids)
					return nil, assert.AnError
				}
			}, "operation counts"},
			{"revert count err", ListJobsInput{Limit: 10}, func(t *testing.T, jr *stubJobRepo, or *stubBatchOpRepo) {
				jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{sampleJob("job-1", time.Now())}, nil }
				or.countByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"job-1"}, ids)
					return map[string]int64{"job-1": 2}, nil
				}
				or.countRevertedByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"job-1"}, ids)
					return nil, assert.AnError
				}
			}, "revert counts"},
			{"noop count err", ListJobsInput{Limit: 10}, func(t *testing.T, jr *stubJobRepo, or *stubBatchOpRepo) {
				jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{sampleJob("job-1", time.Now())}, nil }
				or.countByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"job-1"}, ids)
					return map[string]int64{"job-1": 2}, nil
				}
				or.countRevertedByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"job-1"}, ids)
					return map[string]int64{}, nil
				}
				or.countNoOpByJobIDs = func(_ context.Context, ids []string) (map[string]int64, error) {
					assert.Equal(t, []string{"job-1"}, ids)
					return nil, assert.AnError
				}
			}, "noop counts"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				jr, or := &stubJobRepo{}, &stubBatchOpRepo{}
				tc.mock(t, jr, or)
				out, err := ListJobsUseCase(context.Background(), newTestAPIDeps(t, jr, or), tc.in)
				if tc.want != "" {
					require.ErrorContains(t, err, tc.want)
					assert.Nil(t, out)
					return
				}
				require.NoError(t, err)
				if tc.name == "malformed plan" {
					assert.Nil(t, out.Jobs[0].ApplyPlan)
				} else {
					assert.Empty(t, out.Jobs)
				}
			})
		}
		for _, fail := range []bool{false, true} {
			var repoErr error
			if fail {
				repoErr = errors.New("list unavailable")
			}
			jr := &stubJobRepo{list: func(context.Context) ([]models.Job, error) { return []models.Job{{ID: "kept"}}, repoErr }}
			c, w := newGinCtx(t)
			c.Request = httptest.NewRequest(http.MethodGet, "/jobs?limit=999&offset=3", nil)
			listBatchJobs(core.NewAPIRuntime(newTestAPIDeps(t, jr, nil)))(c)
			if fail {
				assert.Equal(t, 500, w.Code)
				assert.JSONEq(t, `{"error":"failed to list jobs"}`, w.Body.String())
			} else {
				assert.Equal(t, 200, w.Code)
				assert.Empty(t, mustUnmarshal[contracts.BatchJobListResponse](t, w).Jobs)
			}
		}
		const detail = "database /private/library.sqlite: query SELECT private_movie"
		jr := &stubJobRepo{list: func(context.Context) ([]models.Job, error) { return nil, errors.New(detail) }}
		w := performRequest(newTestRouter(http.MethodGet, "/jobs", listBatchJobs(core.NewAPIRuntime(newTestAPIDeps(t, jr, nil)))), http.MethodGet, "/jobs", nil)
		require.Equal(t, 500, w.Code)
		assert.NotContains(t, w.Body.String(), detail)
		assert.JSONEq(t, `{"error":"failed to list jobs"}`, w.Body.String())
	})
	t.Run("parse job results, refresh deleted, bindSingleJSON, prepareBatchRequest", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		assert.Empty(t, parseAndConvertJobResults(&models.Job{ID: "broken", Results: "{"}, fs))
		first := parseAndConvertJobResults(&models.Job{ID: "legacy", Results: `{"/movies/ABC-123.mp4":{"status":"completed"}}`}, fs)
		assert.Equal(t, uuid.NewSHA1(uuid.NameSpaceURL, []byte("/movies/ABC-123.mp4")).String(), first["/movies/ABC-123.mp4"].ResultID)
		assert.Equal(t, first, parseAndConvertJobResults(&models.Job{ID: "legacy", Results: `{"/movies/ABC-123.mp4":{"status":"completed"}}`}, fs))

		deps := createTestDeps(t, &config.Config{}, "")
		_, err := deps.Repos.MovieRepo.Upsert(nil, &models.Movie{ID: "PR260-refresh-vanished", ContentID: "PR260-refresh-vanished", Title: "db"})
		require.NoError(t, err)
		job := deps.JobStore.CreateJobBatch([]string{"vanished.mp4"})
		addMovieResult(job, "vanished.mp4", "PR260-refresh-vanished", "snapshot")
		st := job.GetStatus()
		require.NoError(t, deps.JobStore.DeleteJob(job.GetID()))
		c, _ := newGinCtx(t)
		c.Request = httptest.NewRequest(http.MethodGet, "/batch/vanished?include_data=true", nil)
		assert.ErrorContains(t, refreshBatchJobMovies(c, deps, st), "vanished during authoritative movie refresh")
		assert.NoError(t, refreshBatchJobMovies(c, nil, nil))
		assert.NoError(t, refreshBatchJobMovies(c, deps, nil))

		snap := testkit.GetTestRuntime(deps).Snapshot()
		c1, w1 := newGinCtx(t)
		c1.Request, c1.Params = httptest.NewRequest(http.MethodPost, "/batch/missing", strings.NewReader(`{"operation_mode":"organize"}`)), gin.Params{{Key: "id", Value: "missing"}}
		_, err = prepareBatchRequest(snap, c1)
		require.Error(t, err)
		assert.Equal(t, 404, w1.Code)
		rem, _ := io.ReadAll(c1.Request.Body)
		assert.Equal(t, `{"operation_mode":"organize"}`, string(rem))

		live := deps.JobStore.CreateJobBatch([]string{"/a.mp4"})
		setJobStatus(live, models.JobStatusRunning)
		defer setJobStatus(live, models.JobStatusCompleted)
		c2, w2 := newGinCtx(t)
		c2.Request, c2.Params = httptest.NewRequest(http.MethodPost, "/", nil), gin.Params{{Key: "id", Value: live.GetID()}}
		_, err = prepareBatchRequest(snap, c2)
		assert.Equal(t, 409, w2.Code)
		c3, _ := newGinCtx(t)
		c3.Request, c3.Params = httptest.NewRequest(http.MethodPost, "/", nil), gin.Params{{Key: "id", Value: live.GetID()}}
		j3, err := prepareBatchRequest(snap, c3, withSkipRunningCheck())
		require.NoError(t, err)
		assert.Equal(t, live.GetID(), j3.GetID())

		pend := deps.JobStore.CreateJobBatch([]string{"/b.mp4"})
		c4, w4 := newGinCtx(t)
		c4.Request, c4.Params = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"destination":"/out"}`)), gin.Params{{Key: "id", Value: pend.GetID()}}
		_, err = prepareBatchRequest(snap, c4, withRequireCompleted("Must be done"))
		assert.Equal(t, 400, w4.Code)
		assert.Contains(t, w4.Body.String(), "Must be done")

		var out map[string]int
		cn, _ := newGinCtx(t)
		assert.ErrorIs(t, bindSingleJSON(cn, &out), io.EOF)
		for _, tc := range []struct {
			body string
			err  error
		}{{`{bad`, nil}, {`{"a":1}{"b":2}`, errInvalidRequestBody}, {`{"a":1}   `, nil}} {
			cx, _ := newGinCtx(t)
			cx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
			err := bindSingleJSON(cx, &out)
			if tc.body == `{"a":1}   ` {
				require.NoError(t, err)
			} else if tc.err != nil {
				assert.ErrorIs(t, err, tc.err)
			} else {
				assert.Error(t, err)
			}
		}
	})
	t.Run("broadcast serialization, cleanup, panic recovery, safety regressions", func(t *testing.T) {
		broadcastProgress(nil, nil)
		rt := core.NewRuntimeState()
		rt.SetWebSocketHubForTesting(ws.NewHub())
		logger := logging.WithField("test", "progress broadcast").Logger
		oldHooks, oldLevel := logger.ReplaceHooks(make(logrus.LevelHooks)), logger.GetLevel()
		logger.SetLevel(logrus.WarnLevel)
		hook := logrustest.NewLocal(logger)
		t.Cleanup(func() { logger.ReplaceHooks(oldHooks); logger.SetLevel(oldLevel) })
		msg := &ws.ProgressMessage{JobID: "ser-job", MessageArgs: map[string]any{"unsupported": make(chan struct{})}}
		require.NotPanics(t, func() { broadcastProgress(rt, msg) })
		require.Len(t, hook.AllEntries(), 1)
		hook.Reset()
		msg.MessageArgs = map[string]any{"filename": "fixture.mp4"}
		require.NotPanics(t, func() { broadcastProgress(rt, msg) })
		require.Empty(t, hook.AllEntries())

		base := afero.NewMemMapFs()
		_ = base.MkdirAll("/temporary/posters/12345678-1234-1234-1234-123456789012", 0o700)
		_ = afero.WriteFile(base, "/temporary/keep.txt", []byte("preserve"), 0o600)
		_ = afero.WriteFile(base, "/temporary/posters/12345678-1234-1234-1234-123456789012/poster.jpg", []byte("poster"), 0o600)
		cleanupJobTempPosters(base, "../..", "/temporary")
		cleanupJobTempPosters(afero.NewReadOnlyFs(base), "12345678-1234-1234-1234-123456789012", "/temporary")
		d, _ := afero.ReadFile(base, "/temporary/keep.txt")
		assert.Equal(t, "preserve", string(d))

		deps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
		job := deps.JobStore.CreateJobBatch([]string{"test.mp4"})
		_ = job.Controller().StartScrape(context.Background(), []string{"test.mp4"}, worker.ScrapePhaseConfig{})
		_ = job.Controller().StartApply(context.Background(), worker.ApplyPhaseConfig{})
		assert.NotEqual(t, models.JobStatusRunning, job.GetStatus().Status)

		ids := make([]string, bulkRescrapeWorkers+2)
		for i := 0; i < bulkRescrapeWorkers; i++ {
			ids[i] = fmt.Sprintf("PANIC-%03d", i)
		}
		ids[bulkRescrapeWorkers], ids[bulkRescrapeWorkers+1] = "SUCCESS-001", "SUCCESS-002"
		var prog []float64
		res := bulkRescrapePool(t.Context(), "batch-test", &safetyRegressionJob{run: func(_ context.Context, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
			if strings.HasPrefix(cmd.MovieID, "PANIC-") {
				panic("panic at /private/library/movie.nfo")
			}
			return &worker.RescrapeResult{Status: models.RescrapeStatusSuccess, Movie: &models.Movie{ID: cmd.MovieID}}, nil
		}}, ids, &contracts.BatchRescrapeRequest{}, func(_ string, _ *contracts.BulkRescrapeMovieResult, p float64) { prog = append(prog, p) })
		require.Len(t, res, len(ids))
		assert.Equal(t, 100.0, prog[len(prog)-1])
		for _, r := range res {
			if strings.HasPrefix(r.MovieID, "PANIC-") {
				assert.Equal(t, "Rescrape failed unexpectedly", r.Error)
			} else {
				assert.Equal(t, models.RescrapeStatusSuccess, r.Status)
			}
		}
	})
}

func TestStartScrapeUseCaseLifecycles(t *testing.T) {
	t.Run("shutdown during create", func(t *testing.T) {
		for _, failSave := range []bool{false, true} {
			t.Run(fmt.Sprintf("failSave=%v", failSave), func(t *testing.T) {
				_, file, _, deps, source := writeEvidenceFixture(t, "fixture")
				rt := testkit.GetTestRuntime(deps)
				entered, resume := make(chan struct{}), make(chan struct{})
				var blocked atomic.Bool
				var once sync.Once
				release := func() { once.Do(func() { close(resume) }) }
				require.NoError(t, deps.Repos.DB.Callback().Create().Before("gorm:create").Register("sa_cb", func(tx *gorm.DB) {
					if tx.Statement.Table == "jobs" && blocked.CompareAndSwap(false, true) {
						close(entered)
						<-resume
					}
				}))
				defer func() { _ = deps.Repos.DB.Callback().Create().Remove("sa_cb") }()
				saveErr := errors.New("fixture save unavailable")
				if failSave {
					require.NoError(t, deps.Repos.DB.Callback().Update().Before("gorm:update").Register("sa_upd", func(tx *gorm.DB) {
						if _, ok := tx.Statement.Dest.(*models.Job); tx.Statement.Table == "jobs" && ok {
							_ = tx.AddError(saveErr)
						}
					}))
					defer func() { _ = deps.Repos.DB.Callback().Update().Remove("sa_upd") }()
				}
				ret, shut := make(chan struct{}), make(chan struct{})
				var sonce sync.Once
				startShut := func() { sonce.Do(func() { go func() { rt.Shutdown(); close(shut) }() }) }
				defer func() { release(); startShut(); waitSignal(t, ret, "ret"); waitSignal(t, shut, "shut") }()
				var out *StartScrapeOutput
				var rerr error
				go func() {
					out, rerr = StartScrapeUseCase(t.Context(), rt, StartScrapeInput{ShowOfflineEvidence: true, Files: []string{file}, SelectedScrapers: []string{source.Name()}})
					close(ret)
				}()
				waitSignal(t, entered, "create barrier")
				startShut()
				waitSignal(t, rt.ServerCtx().Done(), "root cancel")
				release()
				waitSignal(t, ret, "return")
				waitSignal(t, shut, "shutdown")
				require.Nil(t, out)
				require.Zero(t, source.calls.Load())
				if failSave {
					require.ErrorIs(t, rerr, saveErr)
				} else {
					require.ErrorIs(t, rerr, context.Canceled)
				}
				require.True(t, rt.WaitBackgroundTasks(time.Second))
			})
		}
	})
	t.Run("accepted job outlives request", func(t *testing.T) {
		for _, req := range []bool{false, true} {
			_, file, cfg, deps, _ := writeEvidenceFixture(t, "fixture")
			rt := testkit.GetTestRuntime(deps)
			src := &admissionBlockingSource{entered: make(chan context.Context, 1), resume: make(chan struct{})}
			deps.CoreDeps.GetRegistry().RegisterInstance(src)
			cfg.Scrapers.Priority = []string{src.Name()}
			var once sync.Once
			rel := func() { once.Do(func() { close(src.resume) }) }
			defer func() { rel(); rt.Shutdown() }()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out, err := StartScrapeUseCase(ctx, rt, StartScrapeInput{ShowOfflineEvidence: req, Files: []string{file}, SelectedScrapers: []string{src.Name()}})
			require.NoError(t, err)
			sctx := <-src.entered
			cancel()
			require.NoError(t, sctx.Err())
			rel()
			job, _ := deps.JobStore.GetBatchJob(out.JobID)
			require.NoError(t, job.Wait())
			require.True(t, rt.WaitBackgroundTasks(5*time.Second))
			assert.Equal(t, int32(1), src.calls.Load())
		}
	})
	t.Run("invalid json, seam error, get not found, launch error", func(t *testing.T) {
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{"/path"}
		deps := createTestDeps(t, cfg, "")
		rt := testkit.GetTestRuntime(deps)
		assert.Equal(t, 400, doJSON(t, newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt)), http.MethodPost, "/batch/scrape", "not json").Code)
		assert.Equal(t, 400, doJSON(t, newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt)), http.MethodPost, "/batch/scrape", `{"files":["/path/to/SEAM-001.mp4"],"scalar_strategy":"invalid-strategy"}`).Code)
		gr := newTestRouter(http.MethodGet, "/batch/:id", getBatchJob(rt))
		assert.Equal(t, 404, performRequest(gr, http.MethodGet, "/batch/nonexistent", nil).Code)
		assert.Equal(t, 404, performRequest(gr, http.MethodGet, "/batch/nonexistent?include_data=true", nil).Code)
		job := createJobWithWF(deps, cfg, []string{"/tmp/IPX-900.mp4"})
		setJobStatus(job, models.JobStatusRunning)
		defer setJobStatus(job, models.JobStatusCompleted)
		require.ErrorContains(t, launchJobScrape(job.Controller(), context.Background(), nil, worker.ScrapePhaseConfig{}), "cannot start")
	})
	t.Run("async launch wait error path", func(t *testing.T) {
		root := t.TempDir()
		file := filepath.Join(root, "IPX-900.mp4")
		require.NoError(t, os.WriteFile(file, []byte("video"), 0o600))
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories = []string{root}
		src := &cancellationJoinScraper{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
		cfg.Scrapers.Priority = []string{src.Name()}
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(src)
		rt := testkit.GetTestRuntime(deps)
		var once sync.Once
		rel := func() { once.Do(func() { close(src.release) }) }
		defer rel()
		out, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{Files: []string{file}, SelectedScrapers: []string{src.Name()}})
		require.NoError(t, err)
		job, _ := deps.GetJobStore().GetBatchJob(out.JobID)
		defer job.Cancel()
		waitSignal(t, src.entered, "source entered")
		job.Cancel()
		waitSignal(t, src.cancelled, "source cancelled")
		require.False(t, rt.WaitBackgroundTasks(10*time.Millisecond))
		rel()
		require.True(t, rt.WaitBackgroundTasks(10*time.Second))
		require.EqualError(t, job.Wait(), "job "+out.JobID+" cancelled")
		row, err := deps.Repos.JobRepo.FindByID(context.Background(), out.JobID)
		require.NoError(t, err)
		persisted, errs := jobpersist.Decode(row)
		require.Empty(t, errs)
		assert.Equal(t, models.JobStatusCancelled, persisted.Status)
		require.NoError(t, deps.JobStore.DeleteJob(out.JobID))
	})
	t.Run("discovers sibling once and propagates manual input", func(t *testing.T) {
		root := t.TempDir()
		parts := []string{filepath.Join(root, "IPX-535-pt1.mp4"), filepath.Join(root, "IPX-535-pt2.mp4"), filepath.Join(root, "IPX-535-pt3.mp4")}
		for _, p := range append(append([]string{}, parts...), filepath.Join(root, "IPX-999-pt1.mp4")) {
			require.NoError(t, os.WriteFile(p, []byte("video"), 0o644))
		}
		cfg := config.DefaultConfig(nil, nil)
		cfg.API.Security.AllowedDirectories, cfg.API.Security.MaxFilesPerScan = []string{root}, 100
		cfg.Scrapers.Priority = []string{"stub-no-poster"}
		deps := createTestDeps(t, cfg, "")
		deps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
		rt := testkit.GetTestRuntime(deps)
		out, err := StartScrapeUseCase(context.Background(), rt, StartScrapeInput{Files: parts[:2], ManualInputs: map[string]string{parts[0]: "IPX-777", parts[1]: "IPX-777"}, SelectedScrapers: []string{"stub-no-poster"}})
		require.NoError(t, err)
		require.True(t, rt.WaitBackgroundTasks(10*time.Second))
		job, _ := deps.JobStore.GetBatchJob(out.JobID)
		st := job.GetStatus()
		assert.Equal(t, models.JobStatusCompleted, st.Status)
		assert.ElementsMatch(t, parts, st.Files)
		for i, p := range parts {
			assert.Equal(t, "IPX-777", st.Results[p].FileMatchInfo.MovieID)
			assert.Equal(t, i+1, st.Results[p].FileMatchInfo.PartNumber)
			assert.Equal(t, "IPX-777", st.Results[p].Movie.ID)
		}
	})
}

func TestBatchScrape_BlocksSymlinkFileEscapeAndDirectories(t *testing.T) {
	allowed, outside := t.TempDir(), t.TempDir()
	denied := filepath.Join(allowed, "denied")
	require.NoError(t, os.MkdirAll(denied, 0o755))
	outsideFile, deniedFile := filepath.Join(outside, "SECRET-001.mp4"), filepath.Join(denied, "DENIED-001.mp4")
	require.NoError(t, os.WriteFile(outsideFile, []byte("secret"), 0o644))
	require.NoError(t, os.WriteFile(deniedFile, []byte("denied"), 0o644))
	escapeLink, deniedLink := filepath.Join(allowed, "IPX-001.mp4"), filepath.Join(allowed, "IPX-002.mp4")
	require.NoError(t, os.Symlink(outsideFile, escapeLink))
	require.NoError(t, os.Symlink(deniedFile, deniedLink))
	cfg := &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{allowed}, DeniedDirectories: []string{denied}}}}
	r := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(testkit.GetTestRuntime(createTestDeps(t, cfg, ""))))
	for _, p := range []string{escapeLink, deniedLink, allowed} {
		assert.Equal(t, http.StatusForbidden, doJSON(t, r, http.MethodPost, "/batch/scrape", map[string]any{"files": []string{p}}).Code, p)
	}
}

func TestIntegrationProgressBroadcasterAndResolvers(t *testing.T) {
	for _, tc := range []struct {
		processed, total int
		want             float64
	}{{0, 0, -1}, {3, 0, -1}, {1, -1, -1}, {0, 5, 0}, {3, 5, 60}, {5, 5, 100}, {6, 5, 100}, {1, 1, 100}, {-2, 5, 0}} {
		assert.Equal(t, tc.want, organizeProgressPercent(tc.processed, tc.total))
	}
	var mu sync.Mutex
	var rec []float64
	bcast := makeOrganizeProgressBroadcaster(&stubControlledJob{}, false, func(m *ws.ProgressMessage) { mu.Lock(); rec = append(rec, m.Progress); mu.Unlock() })
	var wg sync.WaitGroup
	for _, v := range rand.Perm(50) {
		wg.Add(1)
		go func(p int) { defer wg.Done(); bcast(p, 50) }(v + 1)
	}
	wg.Wait()
	require.NotEmpty(t, rec)
	for i := 1; i < len(rec); i++ {
		assert.Greater(t, rec[i], rec[i-1])
	}
	assert.Equal(t, 100.0, rec[len(rec)-1])
	makeOrganizeProgressBroadcaster(&stubControlledJob{}, false, func(*ws.ProgressMessage) { t.Fatal("must not call") })(0, 0)

	for _, upd := range []bool{false, true} {
		rt, conns := setupWSHub(t)
		snap := core.NewSnapshotForTesting(rt, core.APIConfig{})
		var opts worker.ApplyPhaseConfig
		var err error
		if upd {
			opts, err = resolveUpdateApplyConfig(snap, &stubControlledJob{}, contracts.UpdateRequest{})
			require.NoError(t, err)
			opts.OnFileProgress(2, 5)
		} else {
			opts, err = resolveOrganizeApplyConfig(snap, &stubControlledJob{}, contracts.OrganizeRequest{OperationMode: string(operationmode.OperationModeInPlace)})
			require.NoError(t, err)
			opts.OnFileProgress(3, 5)
		}
		require.NoError(t, conns.clientConn.SetReadDeadline(time.Now().Add(2*time.Second)))
		data, err := readUntilMessage(conns.clientConn, "stub-job")
		require.NoError(t, err)
		var msg ws.ProgressMessage
		require.NoError(t, json.Unmarshal(data, &msg))
		assert.Equal(t, "stub-job", msg.JobID)
		assert.Equal(t, ws.ProgressStatusPending, msg.Status)
		if upd {
			assert.Equal(t, 40.0, msg.Progress)
		} else {
			assert.Equal(t, 60.0, msg.Progress)
		}
	}
}
