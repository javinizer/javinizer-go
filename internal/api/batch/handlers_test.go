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

	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/api/testkit"
	"github.com/javinizer/javinizer-go/internal/assetidentity"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	ws "github.com/javinizer/javinizer-go/internal/websocket"
	"github.com/javinizer/javinizer-go/internal/worker"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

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

func fromURLStubFixture(t *testing.T, movieID string) (*core.APIDeps, *worker.BatchJob, *stubBatchJob, *gin.Engine, *httptest.Server) {
	t.Helper()
	deps := createTestDeps(t, &config.Config{System: config.SystemConfig{TempDir: "data/temp"}}, "")
	fp := "/path/to/" + movieID + ".mp4"
	job := deps.JobStore.CreateJobBatch([]string{fp})
	setJobStatus(job, models.JobStatusCompleted)
	ts := seedImgServer(t)
	stubJ := &stubBatchJob{
		id: job.GetID(),
		getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
			if id == movieID {
				return &resultstore.MovieResult{ResultID: movieID, FileMatchInfo: models.FileMatchInfo{Path: fp, MovieID: movieID}, Movie: &models.Movie{ID: movieID}}, fp, true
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
				return []string{fp}
			}
			return nil
		},
	}
	deps.JobStore = &stubJobStore{job: stubJ}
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

func TestCancelExcludeOrganizeAndModes(t *testing.T) {
	deps := createTestDeps(t, &config.Config{}, "")
	rt := testkit.GetTestRuntime(deps)
	r := gin.New()
	r.POST("/batch/:id/cancel", cancelBatchJob(rt))
	r.POST("/batch/:id/results/:resultId/exclude", excludeBatchMovie(rt))
	r.POST("/batch/:id/movies/batch-exclude", batchExcludeMovies(rt))
	cj := deps.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
	assert.True(t, performRequest(r, http.MethodPost, "/batch/"+cj.GetID()+"/cancel", nil).Code == 200 && performRequest(r, http.MethodPost, "/batch/nonexistent-job-id/cancel", nil).Code == 404)

	ej := deps.JobStore.CreateJobBatch([]string{"/p/IPX-535.mp4"})
	addMovieResult(ej, "/p/IPX-535.mp4", "IPX-535", "Test")
	assert.True(t, performRequest(r, http.MethodPost, "/batch/"+ej.GetID()+"/results/IPX-535/exclude", nil).Code == 200 && performRequest(r, http.MethodPost, "/batch/nonexistent/results/IPX-535/exclude", nil).Code == 404 && performRequest(r, http.MethodPost, "/batch/"+ej.GetID()+"/results/NOPE/exclude", nil).Code == 404)

	mp := deps.JobStore.CreateJobBatch([]string{"/p/A-CD1.mp4", "/p/A-CD2.mp4"})
	addMovieResult(mp, "/p/A-CD1.mp4", "A", "MP")
	addMovieResult(mp, "/p/A-CD2.mp4", "A", "MP")
	assert.Equal(t, 200, performRequest(r, http.MethodPost, "/batch/"+mp.GetID()+"/results/A/exclude", nil).Code)

	bulk := deps.JobStore.CreateJobBatch([]string{"/p/1.mp4", "/p/2.mp4", "/p/3.mp4"})
	addMovieResult(bulk, "/p/1.mp4", "M1", "T1")
	addMovieResult(bulk, "/p/2.mp4", "M2", "T2")
	setJobResult(bulk, "/p/3.mp4", &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/p/3.mp4", MovieID: "ABP-071"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABP-071DOD", Title: "Alias"}})
	resp := postJSON[contracts.BatchExcludeResponse](t, r, "/batch/"+bulk.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"M1", "ABP-071", "MISSING"}})
	assert.ElementsMatch(t, []string{"M1", "ABP-071"}, resp.Excluded)
	assert.True(t, len(resp.Failed) == 1 && postJSON[contracts.BatchExcludeResponse](t, r, "/batch/"+bulk.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"M2"}}).Job.Status == models.JobStatusCancelled)
	allMiss := postJSON[contracts.BatchExcludeResponse](t, r, "/batch/"+bulk.GetID()+"/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"MISS-1", "MISS-2"}})
	assert.True(t, len(allMiss.Excluded) == 0 && len(allMiss.Failed) == 2)

	temp := t.TempDir()
	allowed, denied := filepath.Join(temp, "allowed"), filepath.Join(temp, "denied")
	require.NoError(t, os.Mkdir(allowed, 0o755))
	require.NoError(t, os.Mkdir(denied, 0o755))
	for _, tc := range []struct {
		dest string
		want int
	}{{allowed, 200}, {denied, 403}, {filepath.Join(allowed, "..", "denied"), 403}} {
		c := &config.Config{Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: "organize"}}, API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{allowed}, DeniedDirectories: []string{denied}}}}
		d := createTestDeps(t, c, "")
		j := d.JobStore.CreateJobBatch([]string{"/path/to/file.mp4"})
		setJobStatus(j, models.JobStatusCompleted)
		assert.Equal(t, tc.want, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(d))), http.MethodPost, "/batch/"+j.GetID()+"/organize", contracts.OrganizeRequest{Destination: tc.dest}).Code)
	}
	scCfg := config.DefaultConfig(nil, nil)
	scCfg.API.Security.AllowedDirectories, scCfg.Output.Template.FolderFormat, scCfg.Output.Template.FileFormat = []string{"/test", "/path", "/output"}, "<ID>", "<ID>"
	sd := createTestDeps(t, scCfg, "")
	sj := sd.JobStore.CreateJobBatch([]string{"/test/file.mp4"})
	for _, st := range []models.JobStatus{models.JobStatusRunning, models.JobStatusCompleted, models.JobStatusRunning, models.JobStatusOrganized} {
		setJobStatus(sj, st)
	}
	require.NotNil(t, sj.GetStatus().OrganizedAt)
	assertStatusContains(t, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(sd))), http.MethodPost, "/batch/"+sj.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/test/output"}), 400, "Job must be completed before organizing")
	setJobStatus(sj, models.JobStatusRunning)
	defer setJobStatus(sj, models.JobStatusCompleted)
	assert.Nil(t, sj.GetStatus().OrganizedAt)

	for _, tc := range []struct {
		mode, cfgMode, errSub string
		want                  int
	}{
		{"organize", "in-place", "", 200}, {"in-place", "organize", "", 200},
		{"preview", "organize", "Preview mode should use the preview endpoint", 400},
		{"invalid-mode", "organize", "", 400}, {"", "organize", "", 200},
	} {
		c := &config.Config{Output: config.OutputConfig{Operation: config.OutputOperationConfig{OperationMode: config.GetOperationMode(tc.cfgMode)}}, API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/path", "/output"}}}}
		d := createTestDeps(t, c, "")
		j := seedCompletedJob(d, c, "/path/to/file.mp4", "TEST-001", "Test")
		assertStatusContains(t, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/organize", organizeJob(testkit.GetTestRuntime(d))), http.MethodPost, "/batch/"+j.GetID()+"/organize", contracts.OrganizeRequest{Destination: "/output", OperationMode: tc.mode}), tc.want, tc.errSub)
	}
	prevCfg := &config.Config{Output: config.OutputConfig{Template: config.OutputTemplateConfig{FolderFormat: "<ID>", FileFormat: "<ID>"}}, API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{"/path", "/output"}}}}
	pd := createTestDeps(t, prevCfg, "")
	pj := createJobWithWF(pd, prevCfg, []string{"/path/to/TEST-001.mp4"})
	addMovieResult(pj, "/path/to/TEST-001.mp4", "TEST-001", "Test Movie")
	assertStatusContains(t, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/preview", previewOrganize(testkit.GetTestRuntime(pd))), http.MethodPost, "/batch/"+pj.GetID()+"/results/TEST-001/preview", contracts.OrganizePreviewRequest{Destination: "/output", OperationMode: "invalid-mode"}), 400, "invalid operation mode")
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
	decodeSize := func() image.Point {
		f, err := os.Open(filepath.Join(posterDir, "IPX-535.jpg"))
		require.NoError(t, err)
		defer func() { _ = f.Close() }()
		img, _, err := image.Decode(f)
		require.NoError(t, err)
		return img.Bounds().Size()
	}
	maxH := 500
	w := postCrop(t, r, job, "IPX-535", contracts.PosterCropRequest{X: 350, Width: 472, Height: 600, MaxPosterHeight: &maxH})
	require.True(t, w.Code == 200 && strings.Contains(mustUnmarshal[contracts.PosterCropResponse](t, w).CroppedPosterURL, "/api/v1/temp/posters/"+job.GetID()+"/IPX-535.jpg") && decodeSize().Y <= 500)
	assertStatusContains(t, postCrop(t, r, job, "IPX-535", contracts.PosterCropRequest{X: 900, Width: 500, Height: 600}), 400, "crop bounds out of range")
	require.True(t, postCrop(t, r, job, "IPX-535", contracts.PosterCropRequest{X: 350, Width: 472, Height: 600}).Code == 200 && decodeSize() == image.Pt(472, 600))
}

func TestRescrapeBatchMovie(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	cfg.Scrapers.Priority, cfg.API.Security.AllowedDirectories = []string{"r18dev"}, []string{"/test"}
	for _, tc := range []struct {
		name, mid string
		body      any
		addRes    bool
		want      int
	}{
		{"selected", "IPX-535", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}, Force: true}, true, 422},
		{"manual", "ABC-123", contracts.BatchRescrapeRequest{ManualSearchInput: "IPX-535"}, true, 422},
		{"valid preset", "TEST-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}, Preset: "conservative"}, true, 422},
		{"invalid preset", "TEST-002", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}, Preset: "invalid_preset"}, true, 400},
		{"invalid json", "movie123", "{invalid-json", false, 400},
		{"missing", "MOVIE-001", contracts.BatchRescrapeRequest{}, false, 400},
		{"job not found", "MOVIE-001", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}}, false, 404},
		{"result not found", "NONEXISTENT-MOVIE", contracts.BatchRescrapeRequest{SelectedScrapers: []string{"r18dev"}}, true, 404},
		{"DMM URL", "KITAIKE-429", contracts.BatchRescrapeRequest{ManualSearchInput: "https://video.dmm.co.jp/amateur/content/?id=kitaike429", Force: true}, true, 422},
	} {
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
		assert.Equal(t, tc.want, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(testkit.GetTestRuntime(deps))), http.MethodPost, "/batch/"+jobID+"/results/"+tc.mid+"/rescrape", tc.body).Code, tc.name)
	}
}

func TestBatchBrowseSourcePathAndCancelCleanup(t *testing.T) {
	source, other := t.TempDir(), t.TempDir()
	file, regular := filepath.Join(source, "SYNTHETIC-001.mp4"), seedFile(t, filepath.Join(source, "not-a-directory"), "fixture")
	root := filepath.VolumeName(source) + string(filepath.Separator)
	type sc struct {
		files []string
		total int
		want  string
	}
	cases := []sc{
		{[]string{file}, 1, source}, {[]string{file, filepath.Join(source, "SYNTHETIC-001-pt2.mp4")}, 2, source},
		{nil, 1, ""}, {nil, 0, ""}, {[]string{file}, 2, ""}, {[]string{file}, -1, ""},
		{[]string{file, filepath.Join(other, "SYNTHETIC-002.mp4")}, 2, ""}, {[]string{file, filepath.Join(source, "nested", "SYNTHETIC-002.mp4")}, 2, ""},
		{[]string{""}, 1, ""}, {[]string{"relative/video.mp4"}, 1, ""}, {[]string{source + string(filepath.Separator) + ".." + string(filepath.Separator) + "video.mp4"}, 1, ""},
		{[]string{filepath.Join(source, "bad\x00.mp4")}, 1, ""}, {[]string{filepath.Join(source, "missing", "video.mp4")}, 1, filepath.Join(source, "missing")},
		{[]string{filepath.Join(regular, "video.mp4")}, 1, regular}, {[]string{filepath.Join(root, "video.mp4")}, 1, ""},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases, sc{[]string{filepath.Join(source, `part\one.mp4`)}, 1, source}, sc{[]string{`C:\videos\movie.mp4`}, 1, ""}, sc{[]string{`\\server\share\movie.mp4`}, 1, ""})
	} else {
		cases = append(cases, sc{[]string{`C:\videos\movie.mp4`}, 1, `C:\videos`}, sc{[]string{`C:\videos\one.mp4`, `D:\videos\two.mp4`}, 2, ""}, sc{[]string{`\\server\share\videos\movie.mp4`}, 1, `\\server\share\videos`}, sc{[]string{`\\server\one\videos\a.mp4`, `\\server\two\videos\b.mp4`}, 2, ""}, sc{[]string{`C:\movie.mp4`}, 1, ""}, sc{[]string{`\\server\share\movie.mp4`}, 1, ""})
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, batchBrowseSourcePath(tc.files, tc.total))
	}
	absent := filepath.Join(t.TempDir(), "missing-source")
	st := makeBatchJobStatus(t, fmt.Sprintf(`{"id":"j","total_files":1,"files":[%q],"destination":%q,"results":{}}`, filepath.Join(absent, "A.mp4"), t.TempDir()))
	assert.True(t, buildBatchJobResponse(st).BrowseSourcePath == absent && buildBatchJobSlimResponse(st).BrowseSourcePath == absent)
	st.Files = nil
	for _, resp := range []any{buildBatchJobResponse(st), buildBatchJobSlimResponse(st)} {
		raw, _ := json.Marshal(resp)
		assert.NotContains(t, string(raw), "browse_source_path")
	}

	for _, completes := range []bool{true, false} {
		deps := createTestDeps(t, &config.Config{}, "")
		fs := afero.NewMemMapFs()
		deps.Fs = fs
		rt := testkit.GetTestRuntime(deps)
		synctest.Test(t, func(t *testing.T) {
			const jid = "12345678-1234-1234-1234-123456789abc"
			rdir := filepath.Join(string(filepath.Separator), "cancel-test")
			pdir, otherP := filepath.Join(rdir, "posters", jid), filepath.Join(rdir, "posters", "other-job", "poster.jpg")
			_ = fs.MkdirAll(pdir, 0o755)
			_ = afero.WriteFile(fs, filepath.Join(pdir, "poster.jpg"), []byte("poster"), 0o644)
			_ = fs.MkdirAll(filepath.Dir(otherP), 0o755)
			_ = afero.WriteFile(fs, otherP, []byte("preserve"), 0o644)
			done, cancelCalls := make(chan struct{}), 0
			deps.JobStore = &stubJobStore{job: &stubBatchJob{id: jid, statusFn: func() *worker.BatchJobStatus {
				return &worker.BatchJobStatus{Status: models.JobStatusRunning, TempDir: rdir}
			}, cancelFn: func() { cancelCalls++ }, doneFn: func() <-chan struct{} { return done }}}
			require.True(t, performRequest(newTestRouter(http.MethodPost, "/batch/:id/cancel", cancelBatchJob(rt)), http.MethodPost, "/batch/"+jid+"/cancel", nil).Code == 200 && cancelCalls == 1)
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
			data, _ := afero.ReadFile(fs, otherP)
			require.True(t, !ok && string(data) == "preserve")
		})
	}
}

func TestDiscoverSiblingPartsAndExistingNFO(t *testing.T) {
	root := t.TempDir()
	t.Chdir(root)
	absA, absB := seedFile(t, filepath.Join(root, "absolute", "QZT-535-pt1.mp4"), "a"), seedFile(t, filepath.Join(root, "absolute", "QZT-535-pt2.mp4"), "b")
	relA := seedFile(t, filepath.Join("relative", "QZT-535-pt1.mp4"), "a")
	seedFile(t, filepath.Join("relative", "QZT-535-pt2.mp4"), "b")
	absRelA, _ := filepath.Abs(relA)
	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories, cfg.API.Security.MaxFilesPerScan = []string{root}, 100
	apiCfg := core.ConfigFromAppConfig(cfg)
	snap := testkit.GetTestRuntime(createTestDeps(t, cfg, "")).Snapshot()
	files, meta := discoverSiblingPartsWithMetadata(t.Context(), []string{absA, relA}, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
	assert.True(t, len(files) == 3 && files[2] == absB && meta[absB].PartNumber == 2)
	assert.NotContains(t, meta, absRelA)
	f, m := discoverSiblingPartsWithMetadata(context.Background(), nil, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
	assert.True(t, len(f) == 0 && m == nil)
	single, p1, p2 := seedFile(t, filepath.Join(root, "IPX-123.mp4"), "v"), seedFile(t, filepath.Join(root, "IPX-535-pt1.mp4"), "v"), seedFile(t, filepath.Join(root, "IPX-535-pt2.mp4"), "v")
	f, m = discoverSiblingPartsWithMetadata(context.Background(), []string{single}, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
	assert.True(t, len(f) == 1 && !m[single].IsMultiPart)
	f, m = discoverSiblingPartsWithMetadata(context.Background(), []string{p1}, snap, apiCfg.SecurityConfig(), apiCfg.ScannerConfig())
	assert.ElementsMatch(t, []string{p1, p2}, f)
	assert.True(t, m[p1].IsMultiPart && m[p2].IsMultiPart)
	deniedCfg := config.DefaultConfig(nil, nil)
	deniedCfg.API.Security.AllowedDirectories = []string{filepath.Join(root, "elsewhere")}
	deniedAPI := core.ConfigFromAppConfig(deniedCfg)
	f, _ = discoverSiblingPartsWithMetadata(context.Background(), []string{p1}, testkit.GetTestRuntime(createTestDeps(t, deniedCfg, "")).Snapshot(), deniedAPI.SecurityConfig(), deniedAPI.ScannerConfig())
	assert.Equal(t, []string{p1}, f)
	zeroAPI := core.ConfigFromAppConfig(&config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{root}}}})
	f, _ = discoverSiblingPartsWithMetadata(context.Background(), []string{p1}, snap, zeroAPI.SecurityConfig(), zeroAPI.ScannerConfig())
	assert.ElementsMatch(t, []string{p1, p2}, f)

	_, pdeps, prt, src, _ := setupBatchProfileEnv(t)
	pdeps.Repos.ProfileRepo = &stubProfileRepo{ProfileRepositoryInterface: pdeps.Repos.ProfileRepo, findByIDOrSlugNameFn: func(context.Context, string) (*models.Profile, error) {
		return nil, errors.New("profile db unavailable")
	}}
	pvp := filepath.Join(src, "IPX-535.mp4")
	pjob := pdeps.JobStore.CreateJobBatch([]string{pvp})
	require.NoError(t, pjob.Controller().SetProfileID("prof-broken"))
	assert.Equal(t, 500, callExistingNFOEndpoint(t, prt, pjob.GetID(), addMovieResult(pjob, pvp, "IPX-535", "Title").ResultID).Code)

	nCfg := &config.Config{Metadata: config.MetadataConfig{NFO: config.NFOConfig{Feature: config.NFOFeatureConfig{Enabled: true}, Format: config.NFOFormatConfig{FilenameTemplate: "<ID>.nfo"}}}}
	dir, d2 := t.TempDir(), t.TempDir()
	vp := filepath.Join(dir, "IPX-535.mp4")
	seedFile(t, filepath.Join(dir, "IPX-535.nfo"), `<?xml version="1.0" encoding="UTF-8"?><movie><title>[MKMP-094] Ayaka Tomoda</title><id>IPX-535</id><uniqueid type="contentid" default="true">ipx00535</uniqueid><plot>Existing plot</plot><runtime>120</runtime><maker>SOD</maker><label>IP Premium</label><genre>Digital Mosaic</genre><thumb aspect="poster">https://example.com/covers/existing.jpg</thumb></movie>`)
	seedFile(t, filepath.Join(d2, "IPX-535.nfo"), "bad << xml")
	ndeps := createTestDeps(t, nCfg, "")
	nrt := testkit.GetTestRuntime(ndeps)
	njob := ndeps.JobStore.CreateJobBatch([]string{vp})
	res := &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: vp, MovieID: "IPX-535"}, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "IPX-535", ContentID: "ipx00535", Title: "Ayaka Tomoda", Description: "Fresh description.", Runtime: 120, Maker: "SOD", Label: "IP Premium"}}
	setJobResult(njob, vp, res)
	got := mustUnmarshal[contracts.ExistingNFOResponse](t, callExistingNFOEndpoint(t, nrt, njob.GetID(), res.ResultID))
	require.True(t, got.ExistingNFO != nil && got.ExistingNFO.Title == "[MKMP-094] Ayaka Tomoda" && len(got.NFODifferences) > 0)
	assert.True(t, callExistingNFOEndpoint(t, nrt, "missing", "r").Code == 404 && callExistingNFOEndpoint(t, nrt, njob.GetID(), "missing").Code == 404)
	for _, tc := range []*resultstore.MovieResult{
		{ResultID: "badxml", FileMatchInfo: models.FileMatchInfo{Path: filepath.Join(d2, "IPX-535.mp4"), MovieID: "IPX-535"}, Movie: &models.Movie{ID: "IPX-535"}},
		{ResultID: "nonfo", FileMatchInfo: models.FileMatchInfo{Path: filepath.Join(t.TempDir(), "IPX-535.mp4"), MovieID: "IPX-535"}, Movie: &models.Movie{ID: "IPX-535"}},
		{ResultID: "nilmovie", FileMatchInfo: models.FileMatchInfo{Path: vp, MovieID: "IPX-535"}},
		{ResultID: "emptyid", FileMatchInfo: models.FileMatchInfo{Path: vp, MovieID: "IPX-535"}, Movie: &models.Movie{Title: "x"}},
		{ResultID: "emptypath", FileMatchInfo: models.FileMatchInfo{MovieID: "IPX-535"}, Movie: &models.Movie{ID: "IPX-535"}},
	} {
		j := ndeps.JobStore.CreateJobBatch([]string{vp})
		setJobResult(j, vp, tc)
		assert.Nil(t, mustUnmarshal[contracts.ExistingNFOResponse](t, callExistingNFOEndpoint(t, nrt, j.GetID(), tc.ResultID)).ExistingNFO, tc.ResultID)
	}
}

func TestFactoryUnavailableSourcesFieldOverrideAndErrors(t *testing.T) {
	bdeps := createTestDeps(t, badRegexConfig(), "")
	brt := testkit.GetTestRuntime(bdeps)
	bj := bdeps.JobStore.CreateJobBatch([]string{"/path/to/IPX-535.mp4"})
	addMovieResult(bj, "/path/to/IPX-535.mp4", "IPX-535", "Original")
	setJobStatus(bj, models.JobStatusCompleted)
	r := gin.New()
	r.POST("/batch/:id/organize", organizeJob(brt))
	r.POST("/batch/:id/update", updateBatchJob(brt))
	r.POST("/batch/:id/movies/batch-rescrape", batchRescrapeMovies(brt))
	r.POST("/batch/:id/results/:resultId/rescrape", rescrapeBatchMovie(brt))
	id := bj.GetID()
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
	_, err := StartScrapeUseCase(context.Background(), brt, StartScrapeInput{Files: []string{"/path/to/file.mp4"}, SelectedScrapers: []string{"mock"}})
	assert.Error(t, err)

	deps, job, rid := setupOverrideJob(t)
	rt := testkit.GetTestRuntime(deps)
	or := gin.New()
	or.GET("/batch/:id/results/:resultId/sources", getBatchMovieSources(rt))
	or.POST("/batch/:id/results/:resultId/field-override", overrideBatchMovieField(rt))
	sr := mustUnmarshal[contracts.SourceResultsResponse](t, performRequest(or, http.MethodGet, "/batch/"+job.GetID()+"/results/"+rid+"/sources", nil))
	require.True(t, len(sr.Results) == 2 && sr.Results[0].Source == "r18dev")
	assert.True(t, performRequest(or, http.MethodGet, "/batch/nonexistent/results/ABC/sources", nil).Code == 404 && performRequest(or, http.MethodGet, "/batch/"+job.GetID()+"/results/NOPE/sources", nil).Code == 404)
	empty := deps.JobStore.CreateJobBatch([]string{"/p/ABC-123.mp4"})
	addMovieResult(empty, "/p/ABC-123.mp4", "ABC-123", "")
	er := mustUnmarshal[contracts.SourceResultsResponse](t, performRequest(or, http.MethodGet, "/batch/"+empty.GetID()+"/results/ABC-123/sources", nil))
	require.True(t, len(er.Results) == 1 && er.Results[0].Source == "scraper")
	fo := postJSON[contracts.FieldOverrideResponse](t, or, "/batch/"+job.GetID()+"/results/"+rid+"/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"})
	assert.True(t, fo.Movie.Maker == "DMMMaker" && fo.FieldSources["maker"] == "dmm")
	assert.Equal(t, 400, doJSON(t, or, http.MethodPost, "/batch/"+job.GetID()+"/results/"+rid+"/field-override", "{bad").Code)
	assert.Equal(t, 404, doJSON(t, or, http.MethodPost, "/batch/"+job.GetID()+"/results/NOPE/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}).Code)
	assert.Equal(t, 400, doJSON(t, or, http.MethodPost, "/batch/"+job.GetID()+"/results/"+rid+"/field-override", contracts.FieldOverrideRequest{Field: "bogus_field", Source: "dmm"}).Code)

	c0, _ := newGinCtx(t)
	assert.False(t, mapBatchEditError(c0, nil))
	for _, tc := range []struct {
		err  error
		code int
	}{{worker.ErrJobGone, 410}, {worker.ErrJobNotFound, 404}, {worker.ErrMovieFamilyEmpty, 404}, {worker.ErrEditNotAdmitted, 409}, {worker.ErrFamilyRekeyed, 409}, {&worker.EditAdmissionConflictError{Message: "id"}, 409}} {
		c, w := newGinCtx(t)
		assert.True(t, mapBatchEditError(c, tc.err) && w.Code == tc.code)
	}
	c3, _ := newGinCtx(t)
	assert.False(t, mapBatchEditError(c3, errors.New("plain")))
	c4, w4 := newGinCtx(t)
	_, _, ok := admitOrWriteError(c4, func(string) (worker.BatchJobInterface, func(), error) { return nil, nil, errors.New("boom") })
	assert.True(t, !ok && w4.Code == 500)
	for _, tc := range []struct {
		err  error
		code int
	}{{errors.New("SSRF blocked: private"), 400}, {errors.New("download failed: timeout"), 502}, {errors.New("unexpected status 503"), 502}, {errors.New("plain boom"), 500}} {
		cw, ww := newGinCtx(t)
		writeEditOpError(cw, tc.err)
		assert.Equal(t, tc.code, ww.Code)
	}
	for _, tc := range []struct {
		err  error
		code int
	}{{&worker.EditAdmissionConflictError{Message: "witness"}, 409}, {fmt.Errorf("outer: %w", &worker.EditAdmissionConflictError{Message: "w"}), 409}, {errors.New("boom"), 500}} {
		cw, ww := newGinCtx(t)
		writeRescrapeOpError(cw, tc.err)
		assert.Equal(t, tc.code, ww.Code)
	}
	mj := &stubBatchJob{getFileResultFn: func(string) (*resultstore.MovieResult, string, bool) { return nil, "", false }}
	mj2 := &stubBatchJob{getFileResultFn: func(string) (*resultstore.MovieResult, string, bool) {
		return &resultstore.MovieResult{}, "/f/a.mp4", true
	}, findFilePathsFn: func(string) []string { return []string{"/f/a.mp4"} }, getMovieResultFn: func(string) (*resultstore.MovieResult, error) { return nil, errors.New("wedged") }}
	assert.True(t, currentResultRevision(mj, "nope") == nil && familyRevisions(mj, "nope") == nil && len(familyRevisions(mj2, "res-x")) == 0 && rescrapeNotAllowed(&worker.BatchJobStatus{IsDeleted: true}))
}

func TestPosterAndMockedEdgePaths(t *testing.T) {
	d1, j1, r1 := cropJobFixture(t, "CROPE-9")
	cropCalls := 0
	d1.JobStore = &stubJobStore{job: &stubBatchJob{id: j1.GetID(), getFileResultFn: func(string) (*resultstore.MovieResult, string, bool) {
		cropCalls++
		if cropCalls == 1 {
			return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-9.mp4", MovieID: "CROPE-9"}, Movie: &models.Movie{ID: "CROPE-9"}}, "/path/to/CROPE-9.mp4", true
		}
		return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-9.mp4", MovieID: "OTHER-3"}, Movie: &models.Movie{ID: "OTHER-3"}}, "/path/to/CROPE-9.mp4", true
	}}}
	assert.Equal(t, 409, postCrop(t, r1, j1, "CROPE-9", contracts.PosterCropRequest{Width: 100, Height: 100}).Code)

	d2, j2, r2 := cropJobFixture(t, "CROPE-5")
	var capOps *worker.LockedMovieOps
	_ = worker.NewPosterEditor(resultstore.New(0, nil), nil).WithMovieEditLock("CROPE-5", func(m *worker.LockedMovieOps) error { capOps = m; return nil })
	d2.JobStore = &stubJobStore{job: &stubBatchJob{id: j2.GetID(), getFileResultFn: func(string) (*resultstore.MovieResult, string, bool) {
		return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/CROPE-5.mp4", MovieID: "CROPE-5"}, Movie: &models.Movie{ID: "CROPE-5"}}, "/path/to/CROPE-5.mp4", true
	}, findFilePathsFn: func(string) []string { return []string{"/path/to/CROPE-5.mp4"} }, withMovieEditLockFn: func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(capOps) }}}
	assert.Equal(t, 404, postCrop(t, r2, j2, "CROPE-5", contracts.PosterCropRequest{Width: 100, Height: 100}).Code)

	d3, j3, r3 := cropJobFixture(t, "CROPE-7")
	d3.Fs = &brokenFS{Fs: d3.GetFs(), failRenameAt: map[int]bool{3: true, 4: true, 5: true}}
	assertStatusContains(t, postCrop(t, r3, j3, "CROPE-7", contracts.PosterCropRequest{Width: 100, Height: 100}), 500, "byte promotion")
	matches, _ := filepath.Glob(filepath.Join("data/temp/posters", j3.GetID(), ".crop-*.json"))
	require.True(t, storedMovie(t, d3, j3, "/path/to/CROPE-7.mp4").Poster.PosterCropBounds != nil && len(matches) > 0)

	d4, j4, r4 := cropJobFixture(t, "CROPE-S")
	d4.Fs = &brokenFS{Fs: d4.GetFs(), failRemove: func(n string) bool { return strings.HasSuffix(n, "-full.jpg") && strings.Contains(n, ".crop-") }}
	_ = postCrop(t, r4, j4, "CROPE-S", contracts.PosterCropRequest{Width: 100, Height: 100})

	_, j5, r5 := cropJobFixture(t, "P4-ID-001")
	p5 := filepath.Join("data/temp/posters", j5.GetID(), "P4-ID-001-full.jpg")
	id5, _ := assetidentity.Measure(afero.NewOsFs(), p5)
	require.NoError(t, os.WriteFile(p5, []byte("different"), 0o644))
	assert.Equal(t, 409, postCrop(t, r5, j5, "P4-ID-001", contracts.PosterCropRequest{Width: 100, Height: 100, ExpectedPosterRevision: &id5.Revision, ExpectedPosterFingerprint: id5.Fingerprint}).Code)

	_, j6, r6 := cropJobFixture(t, "P4-ID-002")
	assert.Equal(t, 400, doJSON(t, r6, http.MethodPatch, "/batch/"+j6.GetID()+"/results/P4-ID-002", `{"movie":{"id":"P4-ID-002","poster_crop_bounds":{"x":0,"y":0,"width":0.4,"height":1,"source_fingerprint":"not-a-sha"}}}`).Code)

	for _, tc := range []struct {
		id   string
		want int
		prep func(*core.APIDeps, *stubBatchJob, *httptest.Server) string
	}{
		{"URLC-1", 409, func(_ *core.APIDeps, m *stubBatchJob, ts *httptest.Server) string {
			c := 0
			m.getFileResultFn = func(string) (*resultstore.MovieResult, string, bool) {
				c++
				if c == 1 {
					return &resultstore.MovieResult{ResultID: "URLC-1", FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-1.mp4", MovieID: "URLC-1"}, Movie: &models.Movie{ID: "URLC-1"}}, "/path/to/URLC-1.mp4", true
				}
				return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-1.mp4", MovieID: "OTHER-9"}, Movie: &models.Movie{ID: "OTHER-9"}}, "/path/to/URLC-1.mp4", true
			}
			return ts.URL + "/pic.jpg"
		}},
		{"URLC-2", 409, func(_ *core.APIDeps, m *stubBatchJob, ts *httptest.Server) string {
			c := 0
			m.getFileResultFn = func(string) (*resultstore.MovieResult, string, bool) {
				c++
				rev := uint64(0)
				if c > 1 {
					rev = 5
				}
				return &resultstore.MovieResult{ResultID: "URLC-2", Revision: rev, FileMatchInfo: models.FileMatchInfo{Path: "/path/to/URLC-2.mp4", MovieID: "URLC-2"}, Movie: &models.Movie{ID: "URLC-2"}}, "/path/to/URLC-2.mp4", true
			}
			return ts.URL + "/pic.jpg"
		}},
		{"URLC-3", 404, func(_ *core.APIDeps, m *stubBatchJob, ts *httptest.Server) string {
			var ops *worker.LockedMovieOps
			_ = worker.NewPosterEditor(resultstore.New(0, nil), nil).WithMovieEditLock("URLC-3", func(o *worker.LockedMovieOps) error { ops = o; return nil })
			m.withMovieEditLockFn = func(_ string, fn func(*worker.LockedMovieOps) error) error { return fn(ops) }
			return ts.URL + "/pic.jpg"
		}},
		{"URLC-5", 500, func(d *core.APIDeps, _ *stubBatchJob, ts *httptest.Server) string {
			d.Fs = &brokenFS{Fs: d.GetFs(), failRenameAt: map[int]bool{1: true}}
			return ts.URL + "/pic.jpg"
		}},
		{"URLC-7", 500, func(d *core.APIDeps, _ *stubBatchJob, ts *httptest.Server) string {
			d.Fs = &brokenFS{Fs: d.GetFs(), failMkdirAll: func(string) bool { return true }}
			rt := testkit.GetTestRuntime(d)
			rt.GetRuntime().InvalidatePosterManager()
			rt.GetRuntime().GetPosterManager(func() poster.PosterManagerInterface {
				return poster.NewPosterManager(d.GetFs(), "data/temp", &http.Client{}, 0).WithSSRFCheck(func(string) error { return nil })
			})
			return ts.URL + "/pic.jpg"
		}},
	} {
		d, j, m, r, ts := fromURLStubFixture(t, tc.id)
		assert.Equal(t, tc.want, postFromURLRequest(t, r, j, tc.id, tc.prep(d, m, ts)).Code, tc.id)
	}
	_, job6, _, r6u, _ := fromURLStubFixture(t, "URLC-6")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	w6 := postFromURLRequest(t, r6u, job6, "URLC-6", "http://127.0.0.1:"+strconv.Itoa(port)+"/pic.jpg")
	assert.True(t, w6.Code == 500 || w6.Code == 502)
	d8, j8, r8, ts8 := fromURLFixtureRealJob(t, "URLC-8")
	pdir := filepath.Join("data/temp", "posters", j8.GetID())
	_ = d8.GetFs().MkdirAll(pdir, 0o755)
	_ = afero.WriteFile(d8.GetFs(), filepath.Join(pdir, ".promote-URLC-8.json"), []byte("{}"), 0o644)
	assert.Equal(t, 409, postFromURLRequest(t, r8, j8, "URLC-8", ts8.URL+"/pic.jpg").Code)
	d9, j9, r9, ts9 := fromURLFixtureRealJob(t, "URLC-9")
	d9.Fs = &brokenFS{Fs: d9.GetFs(), failRenameAt: map[int]bool{2: true}}
	_ = postFromURLRequest(t, r9, j9, "URLC-9", ts9.URL+"/pic.jpg")

	dx := createTestDeps(t, &config.Config{}, "")
	dx.JobStore = &stubJobStore{job: &stubBatchJob{
		getFileResultFn: func(string) (*resultstore.MovieResult, string, bool) {
			return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: "/f/ex.mp4", MovieID: "EX-1"}, Movie: &models.Movie{ID: "EX-1"}}, "/f/ex.mp4", true
		},
		findFilePathsFn: func(string) []string { return []string{"/f/ex.mp4"} },
		excludeFamilyFn: func(context.Context, string) error { return worker.ErrJobGone },
	}}
	assert.Equal(t, 410, performRequest(newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/exclude", excludeBatchMovie(testkit.GetTestRuntime(dx))), http.MethodPost, "/batch/job-any/results/EX-1/exclude", nil).Code)
	dx2 := createTestDeps(t, &config.Config{}, "")
	dx2.JobStore = &stubJobStore{job: &stubBatchJob{
		getFileResultFn: func(id string) (*resultstore.MovieResult, string, bool) {
			p := map[string]string{"A-1": "/f/a.mp4", "B-1": "/f/b.mp4"}[id]
			return &resultstore.MovieResult{FileMatchInfo: models.FileMatchInfo{Path: p, MovieID: id}, Movie: &models.Movie{ID: id}}, p, true
		},
		findFilePathsFn: func(id string) []string { return []string{map[string]string{"A-1": "/f/a.mp4", "B-1": "/f/b.mp4"}[id]} },
		excludeFamilyFn: func(_ context.Context, id string) error {
			if id == "A-1" {
				return nil
			}
			return worker.ErrEditNotAdmitted
		},
	}}
	bex := postJSON[contracts.BatchExcludeResponse](t, newTestRouter(http.MethodPost, "/batch/:id/movies/batch-exclude", batchExcludeMovies(testkit.GetTestRuntime(dx2))), "/batch/job-any/movies/batch-exclude", contracts.BatchExcludeRequest{ResultIDs: []string{"A-1", "B-1"}})
	require.True(t, len(bex.Failed) == 1 && len(bex.Excluded) == 1)
	for _, tc := range []struct {
		err  error
		want int
	}{{worker.ErrJobGone, 410}, {worker.ErrJobNotFound, 404}, {errors.New("permission denied"), 500}} {
		dd := createTestDeps(t, &config.Config{}, "")
		dd.JobStore = &stubJobStore{job: &stubBatchJob{}, deleteErr: tc.err}
		assert.Equal(t, tc.want, performRequest(newTestRouter(http.MethodDelete, "/batch/:id", deleteBatchJob(testkit.GetTestRuntime(dd))), http.MethodDelete, "/batch/j", nil).Code)
	}
	df := createTestDeps(t, &config.Config{}, "")
	df.JobStore = &stubJobStore{job: &stubBatchJob{applyFieldOvrFn: func(context.Context, string, string, string) (*resultstore.MovieResult, *resultstore.ProvenanceData, map[string]uint64, error) {
		return nil, nil, nil, errors.New("plain boom")
	}}}
	assert.Equal(t, 500, doJSON(t, newTestRouter(http.MethodPost, "/batch/:id/results/:resultId/field-override", overrideBatchMovieField(testkit.GetTestRuntime(df))), http.MethodPost, "/batch/j/results/FO-9/field-override", contracts.FieldOverrideRequest{Field: "maker", Source: "dmm"}).Code)
	da := createTestDeps(t, &config.Config{}, "")
	art, done := testkit.GetTestRuntime(da), make(chan struct{})
	ma := &stubBatchJob{id: "job-apply-edge", startApplyFn: func(context.Context, worker.ApplyPhaseConfig) error { close(done); return errors.New("apply wedged") }}
	da.JobStore = &stubJobStore{job: ma, persistErr: errors.New("disk read-only")}
	ca, _ := newGinCtx(t)
	prepareAndLaunchApply(ca, art, art.Snapshot(), ma, worker.ApplyPhaseConfig{}, "done")
	waitSignal(t, done, "apply start error")
}

func TestListJobsAndParseAndSafetyAndRequestHelpers(t *testing.T) {
	okCounts := func(context.Context, []string) (map[string]int64, error) { return map[string]int64{}, nil }
	for _, tc := range []struct {
		name, want string
		in         ListJobsInput
		mock       func(*stubJobRepo, *stubBatchOpRepo)
	}{
		{"negative limit", "", ListJobsInput{Limit: -1, Offset: -1}, func(jr *stubJobRepo, _ *stubBatchOpRepo) {
			jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{{ID: "kept"}}, nil }
		}},
		{"malformed plan", "", ListJobsInput{Limit: 10}, func(jr *stubJobRepo, or *stubBatchOpRepo) {
			raw := "{"
			jr.list = func(context.Context) ([]models.Job, error) {
				return []models.Job{{ID: "bad-plan", ApplyPlan: &raw}}, nil
			}
			or.countByJobIDs, or.countRevertedByJobIDs, or.countNoOpByJobIDs = okCounts, okCounts, okCounts
		}},
		{"op count err", "operation counts", ListJobsInput{Limit: 10}, func(jr *stubJobRepo, or *stubBatchOpRepo) {
			jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{sampleJob("job-1", time.Now())}, nil }
			or.countByJobIDs = func(context.Context, []string) (map[string]int64, error) { return nil, assert.AnError }
		}},
		{"revert count err", "revert counts", ListJobsInput{Limit: 10}, func(jr *stubJobRepo, or *stubBatchOpRepo) {
			jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{sampleJob("job-1", time.Now())}, nil }
			or.countByJobIDs = func(context.Context, []string) (map[string]int64, error) { return map[string]int64{"job-1": 2}, nil }
			or.countRevertedByJobIDs = func(context.Context, []string) (map[string]int64, error) { return nil, assert.AnError }
		}},
		{"noop count err", "noop counts", ListJobsInput{Limit: 10}, func(jr *stubJobRepo, or *stubBatchOpRepo) {
			jr.list = func(context.Context) ([]models.Job, error) { return []models.Job{sampleJob("job-1", time.Now())}, nil }
			or.countByJobIDs = func(context.Context, []string) (map[string]int64, error) { return map[string]int64{"job-1": 2}, nil }
			or.countRevertedByJobIDs = okCounts
			or.countNoOpByJobIDs = func(context.Context, []string) (map[string]int64, error) { return nil, assert.AnError }
		}},
	} {
		jr, or := &stubJobRepo{}, &stubBatchOpRepo{}
		tc.mock(jr, or)
		out, err := ListJobsUseCase(context.Background(), newTestAPIDeps(jr, or), tc.in)
		if tc.want != "" {
			require.True(t, out == nil && strings.Contains(err.Error(), tc.want), tc.name)
		} else if tc.name == "malformed plan" {
			require.True(t, err == nil && out.Jobs[0].ApplyPlan == nil)
		} else {
			require.True(t, err == nil && len(out.Jobs) == 0)
		}
	}
	for _, fail := range []bool{false, true} {
		var repoErr error
		if fail {
			repoErr = errors.New("database /private/library.sqlite: query SELECT private_movie")
		}
		jr := &stubJobRepo{list: func(context.Context) ([]models.Job, error) { return []models.Job{{ID: "kept"}}, repoErr }}
		c, w := newGinCtx(t)
		c.Request = httptest.NewRequest(http.MethodGet, "/jobs?limit=999&offset=3", nil)
		listBatchJobs(core.NewAPIRuntime(newTestAPIDeps(jr, nil)))(c)
		if fail {
			assert.True(t, w.Code == 500 && !strings.Contains(w.Body.String(), "private_movie"))
			assert.JSONEq(t, `{"error":"failed to list jobs"}`, w.Body.String())
		} else {
			assert.True(t, w.Code == 200 && len(mustUnmarshal[contracts.BatchJobListResponse](t, w).Jobs) == 0)
		}
	}

	fs := afero.NewMemMapFs()
	first := parseAndConvertJobResults(&models.Job{ID: "legacy", Results: `{"/movies/ABC-123.mp4":{"status":"completed"}}`}, fs)
	assert.True(t, len(parseAndConvertJobResults(&models.Job{ID: "broken", Results: "{"}, fs)) == 0 && first["/movies/ABC-123.mp4"].ResultID == uuid.NewSHA1(uuid.NameSpaceURL, []byte("/movies/ABC-123.mp4")).String())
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
	assert.True(t, strings.Contains(refreshBatchJobMovies(c, deps, st).Error(), "vanished during authoritative movie refresh") && refreshBatchJobMovies(c, nil, nil) == nil && refreshBatchJobMovies(c, deps, nil) == nil)

	snap := testkit.GetTestRuntime(deps).Snapshot()
	c1, w1 := newGinCtx(t)
	c1.Request, c1.Params = httptest.NewRequest(http.MethodPost, "/batch/missing", strings.NewReader(`{"operation_mode":"organize"}`)), gin.Params{{Key: "id", Value: "missing"}}
	_, err = prepareBatchRequest(snap, c1)
	rem, _ := io.ReadAll(c1.Request.Body)
	require.True(t, err != nil && w1.Code == 404 && string(rem) == `{"operation_mode":"organize"}`)
	live := deps.JobStore.CreateJobBatch([]string{"/a.mp4"})
	setJobStatus(live, models.JobStatusRunning)
	defer setJobStatus(live, models.JobStatusCompleted)
	c2, w2 := newGinCtx(t)
	c2.Request, c2.Params = httptest.NewRequest(http.MethodPost, "/", nil), gin.Params{{Key: "id", Value: live.GetID()}}
	_, _ = prepareBatchRequest(snap, c2)
	c3, _ := newGinCtx(t)
	c3.Request, c3.Params = httptest.NewRequest(http.MethodPost, "/", nil), gin.Params{{Key: "id", Value: live.GetID()}}
	j3, err := prepareBatchRequest(snap, c3, withSkipRunningCheck())
	require.True(t, w2.Code == 409 && err == nil && j3.GetID() == live.GetID())
	pend := deps.JobStore.CreateJobBatch([]string{"/b.mp4"})
	c4, w4 := newGinCtx(t)
	c4.Request, c4.Params = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"destination":"/out"}`)), gin.Params{{Key: "id", Value: pend.GetID()}}
	_, _ = prepareBatchRequest(snap, c4, withRequireCompleted("Must be done"))
	assertStatusContains(t, w4, 400, "Must be done")

	var out map[string]int
	cn, _ := newGinCtx(t)
	assert.ErrorIs(t, bindSingleJSON(cn, &out), io.EOF)
	for _, tc := range []struct {
		body string
		err  error
		ok   bool
	}{{`{bad`, nil, false}, {`{"a":1}{"b":2}`, errInvalidRequestBody, false}, {`{"a":1}   `, nil, true}} {
		cx, _ := newGinCtx(t)
		cx.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tc.body))
		err := bindSingleJSON(cx, &out)
		assert.True(t, (tc.ok && err == nil) || (!tc.ok && err != nil && (tc.err == nil || errors.Is(err, tc.err))))
	}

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

	sdeps := createTestDeps(t, config.DefaultConfig(nil, nil), "")
	sj := sdeps.JobStore.CreateJobBatch([]string{"test.mp4"})
	_ = sj.Controller().StartScrape(context.Background(), []string{"test.mp4"}, worker.ScrapePhaseConfig{})
	_ = sj.Controller().StartApply(context.Background(), worker.ApplyPhaseConfig{})
	assert.NotEqual(t, models.JobStatusRunning, sj.GetStatus().Status)

	ids := make([]string, bulkRescrapeWorkers+2)
	for i := range bulkRescrapeWorkers {
		ids[i] = fmt.Sprintf("PANIC-%03d", i)
	}
	ids[bulkRescrapeWorkers], ids[bulkRescrapeWorkers+1] = "SUCCESS-001", "SUCCESS-002"
	var prog []float64
	res := bulkRescrapePool(t.Context(), "batch-test", &stubBatchJob{rescrapeFn: func(_ context.Context, cmd worker.RescrapeCmd) (*worker.RescrapeResult, error) {
		if strings.HasPrefix(cmd.MovieID, "PANIC-") {
			panic("panic at /private/library/movie.nfo")
		}
		return &worker.RescrapeResult{Status: models.RescrapeStatusSuccess, Movie: &models.Movie{ID: cmd.MovieID}}, nil
	}}, ids, &contracts.BatchRescrapeRequest{}, func(_ string, _ *contracts.BulkRescrapeMovieResult, p float64) { prog = append(prog, p) })
	require.True(t, len(res) == len(ids) && prog[len(prog)-1] == 100.0)
	for _, rr := range res {
		if strings.HasPrefix(rr.MovieID, "PANIC-") {
			assert.Equal(t, "Rescrape failed unexpectedly", rr.Error)
		} else {
			assert.Equal(t, models.RescrapeStatusSuccess, rr.Status)
		}
	}
}

func TestStartScrapeUseCaseLifecyclesAndSecurityAndProgress(t *testing.T) {
	for _, failSave := range []bool{false, true} {
		_, file, _, deps, source := writeEvidenceFixture(t, "fixture")
		rt := testkit.GetTestRuntime(deps)
		entered, release := registerCreateJobBarrier(t, deps.Repos.DB.DB, "sa_cb")
		saveErr := errors.New("fixture save unavailable")
		if failSave {
			registerJobSaveFail(t, deps.Repos.DB.DB, "sa_upd", saveErr)
		}
		ret, shut := make(chan struct{}), make(chan struct{})
		var sonce sync.Once
		startShut := func() { sonce.Do(func() { go func() { rt.Shutdown(); close(shut) }() }) }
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
		require.True(t, out == nil && source.calls.Load() == 0 && rt.WaitBackgroundTasks(time.Second))
		if failSave {
			require.ErrorIs(t, rerr, saveErr)
		} else {
			require.ErrorIs(t, rerr, context.Canceled)
		}
	}
	for _, req := range []bool{false, true} {
		_, file, cfg, deps, _ := writeEvidenceFixture(t, "fixture")
		rt := testkit.GetTestRuntime(deps)
		src := &admissionBlockingSource{entered: make(chan context.Context, 1), resume: make(chan struct{})}
		deps.CoreDeps.GetRegistry().RegisterInstance(src)
		cfg.Scrapers.Priority = []string{src.Name()}
		ctx, cancel := context.WithCancel(t.Context())
		out, err := StartScrapeUseCase(ctx, rt, StartScrapeInput{ShowOfflineEvidence: req, Files: []string{file}, SelectedScrapers: []string{src.Name()}})
		require.NoError(t, err)
		sctx := <-src.entered
		cancel()
		require.NoError(t, sctx.Err())
		close(src.resume)
		job, _ := deps.JobStore.GetBatchJob(out.JobID)
		require.True(t, job.Wait() == nil && rt.WaitBackgroundTasks(5*time.Second) && src.calls.Load() == 1)
		rt.Shutdown()
	}

	cfg := config.DefaultConfig(nil, nil)
	cfg.API.Security.AllowedDirectories = []string{"/path"}
	deps := createTestDeps(t, cfg, "")
	rt := testkit.GetTestRuntime(deps)
	sr, gr := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(rt)), newTestRouter(http.MethodGet, "/batch/:id", getBatchJob(rt))
	assert.True(t, doJSON(t, sr, http.MethodPost, "/batch/scrape", "not json").Code == 400 && doJSON(t, sr, http.MethodPost, "/batch/scrape", `{"files":["/path/to/SEAM-001.mp4"],"scalar_strategy":"invalid-strategy"}`).Code == 400)
	assert.True(t, performRequest(gr, http.MethodGet, "/batch/nonexistent", nil).Code == 404 && performRequest(gr, http.MethodGet, "/batch/nonexistent?include_data=true", nil).Code == 404)
	ljob := createJobWithWF(deps, cfg, []string{"/tmp/IPX-900.mp4"})
	setJobStatus(ljob, models.JobStatusRunning)
	require.ErrorContains(t, launchJobScrape(ljob.Controller(), context.Background(), nil, worker.ScrapePhaseConfig{}), "cannot start")
	setJobStatus(ljob, models.JobStatusCompleted)

	root := t.TempDir()
	file := seedFile(t, filepath.Join(root, "IPX-900.mp4"), "video")
	ccfg := config.DefaultConfig(nil, nil)
	ccfg.API.Security.AllowedDirectories = []string{root}
	csrc := &cancellationJoinScraper{entered: make(chan struct{}), cancelled: make(chan struct{}), release: make(chan struct{})}
	ccfg.Scrapers.Priority = []string{csrc.Name()}
	cdeps := createTestDeps(t, ccfg, "")
	cdeps.CoreDeps.GetRegistry().RegisterInstance(csrc)
	crt := testkit.GetTestRuntime(cdeps)
	out, err := StartScrapeUseCase(context.Background(), crt, StartScrapeInput{Files: []string{file}, SelectedScrapers: []string{csrc.Name()}})
	require.NoError(t, err)
	cjob, _ := cdeps.GetJobStore().GetBatchJob(out.JobID)
	waitSignal(t, csrc.entered, "source entered")
	cjob.Cancel()
	waitSignal(t, csrc.cancelled, "source cancelled")
	require.False(t, crt.WaitBackgroundTasks(10*time.Millisecond))
	close(csrc.release)
	require.True(t, crt.WaitBackgroundTasks(10*time.Second))
	require.EqualError(t, cjob.Wait(), "job "+out.JobID+" cancelled")
	row, _ := cdeps.Repos.JobRepo.FindByID(context.Background(), out.JobID)
	persisted, errs := jobpersist.Decode(row)
	require.True(t, len(errs) == 0 && persisted.Status == models.JobStatusCancelled && cdeps.JobStore.DeleteJob(out.JobID) == nil)

	sroot := t.TempDir()
	parts := []string{seedFile(t, filepath.Join(sroot, "IPX-535-pt1.mp4"), "v"), seedFile(t, filepath.Join(sroot, "IPX-535-pt2.mp4"), "v"), seedFile(t, filepath.Join(sroot, "IPX-535-pt3.mp4"), "v")}
	seedFile(t, filepath.Join(sroot, "IPX-999-pt1.mp4"), "v")
	scfg := config.DefaultConfig(nil, nil)
	scfg.API.Security.AllowedDirectories, scfg.API.Security.MaxFilesPerScan, scfg.Scrapers.Priority = []string{sroot}, 100, []string{"stub-no-poster"}
	sdeps := createTestDeps(t, scfg, "")
	sdeps.CoreDeps.GetRegistry().RegisterInstance(&noPosterStubScraper{})
	srt := testkit.GetTestRuntime(sdeps)
	sout, err := StartScrapeUseCase(context.Background(), srt, StartScrapeInput{Files: parts[:2], ManualInputs: map[string]string{parts[0]: "IPX-777", parts[1]: "IPX-777"}, SelectedScrapers: []string{"stub-no-poster"}})
	require.True(t, err == nil && srt.WaitBackgroundTasks(10*time.Second))
	sjob, _ := sdeps.JobStore.GetBatchJob(sout.JobID)
	sst := sjob.GetStatus()
	assert.Equal(t, models.JobStatusCompleted, sst.Status)
	assert.ElementsMatch(t, parts, sst.Files)
	for i, p := range parts {
		assert.True(t, sst.Results[p].FileMatchInfo.MovieID == "IPX-777" && sst.Results[p].FileMatchInfo.PartNumber == i+1 && sst.Results[p].Movie.ID == "IPX-777")
	}

	allowed, outside := t.TempDir(), t.TempDir()
	outsideFile, deniedFile := seedFile(t, filepath.Join(outside, "SECRET-001.mp4"), "secret"), seedFile(t, filepath.Join(allowed, "denied", "DENIED-001.mp4"), "denied")
	escapeLink, deniedLink := filepath.Join(allowed, "IPX-001.mp4"), filepath.Join(allowed, "IPX-002.mp4")
	require.NoError(t, os.Symlink(outsideFile, escapeLink))
	require.NoError(t, os.Symlink(deniedFile, deniedLink))
	secR := newTestRouter(http.MethodPost, "/batch/scrape", batchScrape(testkit.GetTestRuntime(createTestDeps(t, &config.Config{API: config.APIConfig{Security: config.SecurityConfig{AllowedDirectories: []string{allowed}, DeniedDirectories: []string{filepath.Join(allowed, "denied")}}}}, ""))))
	for _, p := range []string{escapeLink, deniedLink, allowed} {
		assert.Equal(t, 403, doJSON(t, secR, http.MethodPost, "/batch/scrape", map[string]any{"files": []string{p}}).Code, p)
	}

	for _, tc := range []struct {
		p, t int
		want float64
	}{{0, 0, -1}, {3, 0, -1}, {1, -1, -1}, {0, 5, 0}, {3, 5, 60}, {5, 5, 100}, {6, 5, 100}, {1, 1, 100}, {-2, 5, 0}} {
		assert.Equal(t, tc.want, organizeProgressPercent(tc.p, tc.t))
	}
	var mu sync.Mutex
	var rec []float64
	bcast := makeOrganizeProgressBroadcaster(&stubBatchJob{}, false, func(m *ws.ProgressMessage) { mu.Lock(); rec = append(rec, m.Progress); mu.Unlock() })
	var wg sync.WaitGroup
	for _, v := range rand.Perm(50) {
		wg.Add(1)
		go func(p int) { defer wg.Done(); bcast(p, 50) }(v + 1)
	}
	wg.Wait()
	require.True(t, len(rec) > 0 && rec[len(rec)-1] == 100.0)
	for i := 1; i < len(rec); i++ {
		assert.Greater(t, rec[i], rec[i-1])
	}
	makeOrganizeProgressBroadcaster(&stubBatchJob{}, false, func(*ws.ProgressMessage) { t.Fatal("must not call") })(0, 0)
}
