package poster

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingPosterLogManager struct {
	PosterManagerInterface
	err error
}

func (m *failingPosterLogManager) DownloadFromURL(context.Context, string, string, string, string, string) (*cropResult, error) {
	return nil, m.err
}
func (m *failingPosterLogManager) StagePosterDownload(context.Context, StagePosterRequest) (*StagedPoster, error) {
	return nil, m.err
}
func (m *failingPosterLogManager) PromoteStagedPoster(*StagedPoster) (*cropResult, error) {
	return nil, m.err
}

func TestStripSensitivePathsAndSanitizedError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{fmt.Errorf("failed to create temp file in /tmp/posters/scrape/ABC-001-full.jpg"), "failed to create temp file in [path]"},
		{fmt.Errorf("failed to write to /data/temp/posters/scrape/ABC-001.jpg"), "failed to write to [path]"},
		{fmt.Errorf("failed to download poster from https://example.com/images/poster.jpg"), "failed to download poster from [url]"},
		{fmt.Errorf("no poster or cover URL available"), "no poster or cover URL available"},
		{fmt.Errorf("download from https://cdn.example.com/img.jpg to /var/tmp/poster.jpg failed"), "download from [url] to [path] failed"},
	} {
		assert.Equal(t, tc.want, stripSensitivePaths(tc.err))
	}
	var nilErr *sanitizedError
	orig := fmt.Errorf("failed to write /tmp/posters/scrape/ABC-001.jpg")
	seErr := sanitizedErrorFrom(orig)
	var se *sanitizedError
	assert.True(t, sanitizedErrorFrom(nil) == nil && nilErr.Error() == "" && nilErr.Unwrap() == nil && errors.As(seErr, &se) && errors.Is(seErr, orig) && errors.Unwrap(seErr) == orig)
	assert.Contains(t, seErr.Error(), "[path]")
	assert.NotContains(t, seErr.Error(), "/tmp/posters")
}

func TestScrapePosterGenerator_BasicsAndLogs(t *testing.T) {
	srv := newJPEGServer(t, jpegBytes(200, 300))
	assert.NoError(t, NewScrapePosterGenerator(nil, "", "").GeneratePoster(context.Background(), "test-job", nil))
	assert.ErrorContains(t, NewScrapePosterGenerator(NewPosterManager(afero.NewMemMapFs(), "/tmp", http.DefaultClient, 0), "", "").GeneratePoster(context.Background(), "test-job", &models.Movie{ID: "TEST-001"}), "no poster or cover URL available")

	pm := NewPosterManager(afero.NewMemMapFs(), "/tmp", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
	m := &models.Movie{ID: "TEST-001", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg"}}
	require.NoError(t, NewScrapePosterGenerator(pm, "TestAgent", "").WithSSRFCheck(allowAllSSRF).GeneratePoster(context.Background(), "test-job", m))
	assert.True(t, !m.Poster.ShouldCropPoster && m.Poster.CroppedPosterURL != "")
	assert.Contains(t, m.Poster.CroppedPosterURL, "/api/v1/temp/posters/test-job/TEST-001.jpg")

	pmFail := NewPosterManager(afero.NewMemMapFs(), "/tmp", &failingHTTPClient{}, 0).WithSSRFCheck(allowAllSSRF)
	err := NewScrapePosterGenerator(pmFail, "", "").GeneratePoster(context.Background(), "test-job", &models.Movie{ID: "TEST-003", Poster: models.PosterState{PosterURL: "http://example.com/poster.jpg"}})
	var se *sanitizedError
	require.True(t, errors.As(err, &se))
	assert.ErrorContains(t, err, "failed to download image")
	assert.ErrorContains(t, err, "network failure")

	logFile := filepath.Join(t.TempDir(), "poster.log")
	require.NoError(t, logging.InitLogger(&logging.Config{Level: "warn", Format: "text", Output: logFile}))
	t.Cleanup(func() { _ = logging.InitLogger(&logging.Config{Level: "info", Format: "text", Output: "stdout"}) })
	gen := NewScrapePosterGenerator(&failingPosterLogManager{err: errors.New("image download failed with status 403")}, "", "")
	movie := &models.Movie{ID: "MIDV-294", Poster: models.PosterState{CoverURL: "https://www.javbus.com/pics/cover/b21m_b.jpg?token=secret"}}
	require.Error(t, gen.GeneratePoster(context.Background(), "job1", movie))
	_, err = gen.StagePoster(context.Background(), "job1", movie)
	require.Error(t, err)
	require.Error(t, gen.CommitStagedPoster(movie, &StagedPoster{}))
	require.Error(t, gen.GeneratePoster(context.Background(), "job1", &models.Movie{ID: "BAD-001", Poster: models.PosterState{CoverURL: "://bad-url"}}))
	data, err := os.ReadFile(logFile)
	require.NoError(t, err)
	logs := string(data)
	for _, s := range []string{
		"Failed to create temp poster for MIDV-294 (www.javbus.com): image download failed with status 403",
		"Failed to stage temp poster for MIDV-294 (www.javbus.com): image download failed with status 403",
		"Failed to promote temp poster for MIDV-294: image download failed with status 403",
		"Failed to create temp poster for BAD-001 (unknown-host):",
	} {
		assert.Contains(t, logs, s)
	}
	assert.NotContains(t, logs, "token=secret")
}

func TestScrapePosterGenerator_SSRFFallbackAndStages(t *testing.T) {
	payload := encodePosterTestJPEG(t, 600, 400)
	var posterHits, coverHits atomic.Int32
	srv := newHandlerServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/poster.jpg" {
			posterHits.Add(1)
			w.WriteHeader(403)
			return
		}
		coverHits.Add(1)
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(payload)
	})
	pm := NewPosterManager(afero.NewMemMapFs(), "/tmp/ssrf-gen", srv.Client(), 0).WithSSRFCheck(allowAllSSRF)
	genBlock := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(func(u string) error { return errors.New("blocked by ssrf: " + u) })
	m := &models.Movie{ID: "IPX-123", Poster: models.PosterState{PosterURL: srv.URL + "/poster.jpg", CoverURL: srv.URL + "/cover.jpg"}}
	require.Error(t, genBlock.GeneratePoster(context.Background(), "job1", m))
	staged, err := genBlock.StagePoster(context.Background(), "job1", m)
	require.True(t, err != nil && staged == nil && posterHits.Load()+coverHits.Load() == 0)

	genCover := NewScrapePosterGenerator(pm, "", "").WithSSRFCheck(func(u string) error {
		if u == srv.URL+"/poster.jpg" {
			return errors.New("poster blocked")
		}
		return nil
	})
	m2, m3 := &models.Movie{ID: "IPX-124", Poster: m.Poster}, &models.Movie{ID: "IPX-125", Poster: m.Poster}
	require.NoError(t, genCover.GeneratePoster(context.Background(), "job1", m2))
	staged3, err := genCover.StagePoster(context.Background(), "job1", m3)
	require.True(t, err == nil && staged3 != nil && m2.Poster.ShouldCropPoster && coverHits.Load() == 2)

	gen := NewScrapePosterGenerator(pm, "", "")
	m4, m5 := &models.Movie{ID: "FALLBACK-1", Poster: m.Poster}, &models.Movie{ID: "FALLBACK-2", Poster: m.Poster}
	require.NoError(t, gen.GeneratePoster(context.Background(), "job1", m4))
	staged5, err := gen.StagePoster(context.Background(), "job1", m5)
	require.NoError(t, err)
	require.NoError(t, gen.CommitStagedPoster(m5, staged5))
	assert.True(t, m4.Poster.PosterURL == "" && m4.Poster.ShouldCropPoster && m5.Poster.PosterURL == "" && m5.Poster.ShouldCropPoster && posterHits.Load() == 2 && coverHits.Load() == 4)

	jSrv := newJPEGServer(t, jpegBytes(200, 300))
	base := afero.NewMemMapFs()
	gs := NewScrapePosterGenerator(NewPosterManager(base, "/tmp/p2", jSrv.Client(), 0).WithSSRFCheck(allowAllSSRF), "", "")
	gm := &models.Movie{ID: "G-1", Poster: models.PosterState{CoverURL: jSrv.URL + "/cover.jpg"}}
	st, err := gs.StagePoster(context.Background(), "job1", gm)
	require.NoError(t, err)
	require.NoError(t, gs.CommitStagedPoster(gm, st))
	assert.True(t, gm.Poster.CroppedPosterURL != "" && !assert.ObjectsAreEqual("", gm.Poster.CroppedPosterURL))
	assert.Contains(t, gm.Poster.CroppedPosterURL, "G-1.jpg")
	assert.NotContains(t, gm.Poster.CroppedPosterURL, ".stage-")
	_, serr := base.Stat("/tmp/p2/posters/job1/G-1.jpg")
	assert.NoError(t, serr)
	_, err = gs.StagePoster(context.Background(), "job1", &models.Movie{ID: "G-2"})
	require.Error(t, err)

	g0 := NewScrapePosterGenerator(nil, "", "")
	for _, mv := range []*models.Movie{{ID: "X"}, nil} {
		h, err := g0.StagePoster(context.Background(), "j", mv)
		assert.True(t, err == nil && h == nil)
	}
	assert.NoError(t, g0.CommitStagedPoster(nil, nil))
	g0.DiscardStaged(NewStagedPosterHandleForTest("j", "s", "t", ""))

	wedge := errors.New("assert manager wedge")
	_, err = NewScrapePosterGenerator(&fakePosterManager{stageErr: wedge}, "", "").StagePoster(context.Background(), "j", &models.Movie{ID: "X", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}})
	require.ErrorIs(t, err, wedge)
	fm := &models.Movie{ID: "X", Poster: models.PosterState{PosterURL: "https://s/p.jpg"}}
	require.ErrorIs(t, NewScrapePosterGenerator(&fakePosterManager{promoteErr: wedge}, "", "").CommitStagedPoster(fm, NewStagedPosterHandleForTest("j", "s", "t", "")), wedge)
	assert.Empty(t, fm.Poster.CroppedPosterURL)
	require.NoError(t, NewScrapePosterGenerator(&fakePosterManager{cropRes: &cropResult{CroppedURL: "/api/x/P-9.jpg"}}, "", "").CommitStagedPoster(fm, NewStagedPosterHandleForTest("j", "s", "t", "")))
	assert.Equal(t, "/api/x/P-9.jpg", fm.Poster.CroppedPosterURL)
	fd := &fakePosterManager{}
	NewScrapePosterGenerator(fd, "", "").DiscardStaged(NewStagedPosterHandleForTest("j", "s", "t", ""))
	assert.Equal(t, 1, fd.discarded)
}
