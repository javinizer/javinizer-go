package worker

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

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
	repo := mocks.NewMockMovieRepositoryInterface(t)
	repo.On("Upsert", mock.Anything, mock.Anything).Return(nil, errors.New("db down"))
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
