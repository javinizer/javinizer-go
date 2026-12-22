package r18dev

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/remasterid"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubDumpLookup struct {
	dvdToContent      map[string]string
	lookupMovieResult *models.DumpMovie
	lookupErr         error
	matches           []models.DumpMatch
	matchErr          error
}

func (s *stubDumpLookup) LookupByDVDID(_ context.Context, dvdID string) (string, error) {
	if s.lookupErr != nil {
		return "", s.lookupErr
	}
	if cid, ok := s.dvdToContent[normalizeIDWithoutStripping(dvdID)]; ok {
		return cid, nil
	}
	return "", models.ErrDumpMiss
}

func (s *stubDumpLookup) LookupByContentID(_ context.Context, contentID string) (string, error) {
	if s.lookupErr != nil {
		return "", s.lookupErr
	}
	for did, cid := range s.dvdToContent {
		if cid == contentID {
			return did, nil
		}
	}
	return "", models.ErrDumpMiss
}

func (s *stubDumpLookup) MatchByDisplayID(_ context.Context, id string) ([]models.DumpMatch, error) {
	if s.matchErr != nil {
		return nil, s.matchErr
	}
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	if s.matches != nil {
		return s.matches, nil
	}
	if cid, ok := s.dvdToContent[normalizeIDWithoutStripping(id)]; ok {
		return []models.DumpMatch{{ContentID: cid, DVDID: id}}, nil
	}
	return nil, models.ErrDumpMiss
}

func (s *stubDumpLookup) Stats(context.Context) (models.DumpStats, error) {
	return models.DumpStats{RowCount: int64(len(s.dvdToContent))}, nil
}

func (s *stubDumpLookup) LookupMovie(_ context.Context, dvdID string) (*models.DumpMovie, error) {
	if s.lookupErr != nil {
		return nil, s.lookupErr
	}
	if s.lookupMovieResult != nil {
		return s.lookupMovieResult, nil
	}
	if cid, ok := s.dvdToContent[normalizeIDWithoutStripping(dvdID)]; ok {
		return &models.DumpMovie{ContentID: cid, DVDID: dvdID}, nil
	}
	return nil, models.ErrDumpMiss
}

type candidateAPITransport struct {
	apiHits int32
	body    string
}

func (ct *candidateAPITransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/videos/vod/movies/detail/") {
		atomic.AddInt32(&ct.apiHits, 1)
		return jsonResp(req, 200, ct.body), nil
	}
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

func (ct *candidateAPITransport) count() int { return int(atomic.LoadInt32(&ct.apiHits)) }

type byURLTransport struct {
	hits      int32
	responder func(hit int, path string) (int, string)
}

func (bt *byURLTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/videos/vod/movies/detail/") {
		hit := int(atomic.AddInt32(&bt.hits, 1))
		code, body := bt.responder(hit, req.URL.Path)
		return jsonResp(req, code, body), nil
	}
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

const candidateCombinedJSON = `{
  "content_id": "lulu00441",
  "dvd_id": null,
  "title_en": "I Ended Up Living With My Big-assed Female Friend",
  "title_ja": "同居することになった上京デカ尻女友達",
  "release_date": "2026-07-03",
  "runtime_mins": 160,
  "maker_name_en": "LUNATICS"
}`

func newCandidateScraper(dump *stubDumpLookup, transport http.RoundTripper) *scraper {
	cfg := createTestSettings(true)
	cfg.RetryCount = 0
	s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, dump)
	s.Client.SetRetryCount(0)
	s.Client.SetTransport(transport)
	return s
}

func importTestDumpStore(t *testing.T, rows []string, validate bool) *r18devdump.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dump.db")
	fixture := "COPY public.derived_video (content_id, dvd_id, title_en) FROM stdin;\n" + strings.Join(rows, "\n") + "\n\\.\n"
	_, err := r18devdump.Import(context.Background(), strings.NewReader(fixture), path, r18devdump.ImportOptions{
		SourceURL: "https://example.invalid/synthetic.sql", RequireAllRows: validate,
	})
	require.NoError(t, err)
	var store *r18devdump.Store
	if validate {
		store, err = r18devdump.ValidateSidecar(context.Background(), path)
	} else {
		store, err = r18devdump.Open(path)
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

type candidateRows struct {
	*stubDumpLookup
	rows map[string]*models.DumpMovie
	err  error
}

func (d candidateRows) LookupMovieByContentID(_ context.Context, id string) (*models.DumpMovie, error) {
	if d.err != nil {
		return nil, d.err
	}
	if m := d.rows[id]; m != nil {
		return m, nil
	}
	return nil, models.ErrDumpMiss
}

type datedRows struct {
	candidateRows
	sourceDate string
	statsErr   error
}

func (d datedRows) Stats(context.Context) (models.DumpStats, error) {
	return models.DumpStats{SourceDate: d.sourceDate}, d.statsErr
}

type cancellingRows struct {
	candidateRows
	cancel            context.CancelFunc
	cancelDuringStats bool
}

func (d cancellingRows) LookupMovieByContentID(ctx context.Context, id string) (*models.DumpMovie, error) {
	if !d.cancelDuringStats {
		d.cancel()
	}
	return d.candidateRows.LookupMovieByContentID(ctx, id)
}

func (d cancellingRows) Stats(ctx context.Context) (models.DumpStats, error) {
	d.cancel()
	return models.DumpStats{}, ctx.Err()
}

func TestSearchFromDumpAndResultMapping(t *testing.T) {
	t.Run("zero HTTP full result", func(t *testing.T) {
		dump := &stubDumpLookup{lookupMovieResult: &models.DumpMovie{
			ContentID: "118abw00013", DVDID: "ABW-013", TitleEn: "You Can't Make A Sound", TitleJa: "Airi Suzumura",
			CommentEn: "English description", CommentJa: "日本語説明", Runtime: 182, ReleaseDate: "2020-10-02",
			SampleURL:      "https://cc3001.dmm.co.jp/litevideo/freepv/1/118/118abw013/118abw013_dmb_w.mp4",
			JacketFullURL:  "digital/video/118abw00013/118abw00013pl",
			JacketThumbURL: "digital/video/118abw00013/118abw00013ps",
			GalleryFirst:   "digital/video/118abw00013/118abw00013jp-1",
			GalleryLast:    "digital/video/118abw00013/118abw00013jp-12",
			Maker:          &models.DumpNamedEntity{NameEn: "Prestige", NameJa: "プレステージ"},
			Label:          &models.DumpNamedEntity{NameEn: "ABSOLUTELY WONDERFUL", NameJa: "ABSOLUTELY WONDERFUL"},
			Series:         &models.DumpNamedEntity{NameEn: "When You Can't Scream Out...", NameJa: "声が出せない状況で…"},
			Director:       &models.DumpDirector{NameRomaji: "Kantoku Mei", NameKanji: "監督名"},
			Actresses:      []models.DumpActress{{ID: "1019076", NameRomaji: "Airi Suzumura", NameKanji: "鈴村あいり", ImageURL: "suzumura_airi.jpg"}},
			Categories:     []models.DumpNamedEntity{{NameEn: "Cheating Wife", NameJa: "寝取り・寝取られ・NTR"}, {NameEn: "Squirting", NameJa: "潮吹き"}},
			TrailerURL:     "https://cc3001.dmm.co.jp/litevideo/freepv/1/118/118abw013/118abw013_trailer.mp4",
		}}
		s, rt := newScraperWithBlockedHTTP(t, dump)
		res, err := s.Search(context.Background(), "ABW-013")
		require.NoError(t, err)
		assert.Zero(t, rt.count())
		assert.Equal(t, "r18dev", res.Source)
		assert.Equal(t, "ABW-013", res.ID)
		assert.Equal(t, "118abw00013", res.ContentID)
		assert.Equal(t, 182, res.Runtime)
		assert.Equal(t, "You Can't Make A Sound", res.Title)
		assert.Contains(t, res.CoverURL, "118abw00013pl.jpg")
		assert.Contains(t, res.PosterURL, "118abw00013pl.jpg")
		assert.True(t, res.ShouldCropPoster)
		assert.Len(t, res.ScreenshotURL, 12)
		assert.Contains(t, res.ScreenshotURL[0], "118abw00013jp-1.jpg")
		assert.Contains(t, res.ScreenshotURL[11], "118abw00013jp-12.jpg")
		assert.Equal(t, "Prestige", res.Maker)
		assert.Equal(t, "ABSOLUTELY WONDERFUL", res.Label)
		assert.Equal(t, "When You Can't Scream Out...", res.Series)
		assert.Equal(t, "Kantoku Mei", res.Director)
		require.Len(t, res.Actresses, 1)
		assert.Equal(t, "Airi", res.Actresses[0].FirstName)
		assert.Equal(t, "Suzumura", res.Actresses[0].LastName)
		assert.Equal(t, "鈴村あいり", res.Actresses[0].JapaneseName)
		assert.Contains(t, res.Actresses[0].ThumbURL, "suzumura_airi.jpg")
		assert.Equal(t, []string{"Cheating Wife", "Squirting"}, res.Genres)
		assert.Equal(t, "https://cc3001.dmm.co.jp/litevideo/freepv/1/118/118abw013/118abw013_trailer.mp4", res.TrailerURL)
		require.Len(t, res.Translations, 2)
		assert.Equal(t, "en", res.Translations[0].Language)
		assert.Equal(t, "You Can't Make A Sound", res.Translations[0].Title)
		assert.Equal(t, "English description", res.Translations[0].Description)
		assert.Equal(t, "Prestige", res.Translations[0].Maker)
		assert.Equal(t, "Kantoku Mei", res.Translations[0].Director)
		assert.Equal(t, "ja", res.Translations[1].Language)
		assert.Equal(t, "Airi Suzumura", res.Translations[1].Title)
		assert.Equal(t, "日本語説明", res.Translations[1].Description)
		assert.Equal(t, "プレステージ", res.Translations[1].Maker)
		assert.Equal(t, "監督名", res.Translations[1].Director)
	})

	t.Run("errors and empty candidates", func(t *testing.T) {
		s, rt := newScraperWithBlockedHTTP(t, &stubDumpLookup{lookupErr: errors.New("simulated corrupt dump")})
		_, err := s.Search(context.Background(), "ABW-013")
		assert.Error(t, err)
		assert.Greater(t, rt.count(), 0)

		s, rt = newScraperWithBlockedHTTP(t, &stubDumpLookup{matchErr: errors.New("simulated read failure")})
		res, cands := s.searchFromDump(context.Background(), "IPX-535")
		assert.Nil(t, res)
		assert.Empty(t, cands)
		_, err = s.Search(context.Background(), "NOPE-999")
		assert.Error(t, err)
		assert.Greater(t, rt.count(), 0)

		for _, dump := range []*stubDumpLookup{
			{matchErr: context.Canceled},
			{matches: []models.DumpMatch{{ContentID: ""}}},
		} {
			s, _ = newScraperWithBlockedHTTP(t, dump)
			res, cands := s.searchFromDump(context.Background(), "IPX-535")
			assert.Nil(t, res)
			assert.Empty(t, cands)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 0)
		defer cancel()
		s, _ = newScraperWithBlockedHTTP(t, &stubDumpLookup{lookupErr: context.DeadlineExceeded})
		res, cands = s.searchFromDump(ctx, "IPX-535")
		assert.Nil(t, res)
		assert.Empty(t, cands)
	})

	t.Run("partial dump row fallbacks", func(t *testing.T) {
		cfg := createTestSettings(true)
		s := newScraper(&cfg, testGlobalProxy, testGlobalFlareSolverr, nil)
		res := s.resultFromDump(&models.DumpMovie{ContentID: "118abw00013", DVDID: "ABW-013", JacketThumbURL: "digital/video/118abw00013/118abw00013ps"})
		assert.Empty(t, res.CoverURL)
		assert.Contains(t, res.PosterURL, "118abw00013ps.jpg")
		assert.False(t, res.ShouldCropPoster)
		assert.Equal(t, "https://example.com/sample.mp4", s.resultFromDump(&models.DumpMovie{ContentID: "118abw00013", DVDID: "ABW-013", SampleURL: "https://example.com/sample.mp4"}).TrailerURL)
		res = s.resultFromDump(&models.DumpMovie{ContentID: "118abw00013", DVDID: "ABW-013", Actresses: []models.DumpActress{{ID: "1", NameRomaji: "Maki"}}})
		require.Len(t, res.Actresses, 1)
		assert.Contains(t, res.Actresses[0].ThumbURL, "maki.jpg")
	})

	t.Run("candidate rejection and resolution guards", func(t *testing.T) {
		s := newCandidateScraper(&stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}}}, roundTripperFunc(func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "combined=lulu00441") {
				return jsonResp(req, 200, `{}`), nil
			}
			return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
		}))
		_, err := s.Search(context.Background(), "LULU-441")
		assert.Error(t, err)

		for _, input := range []string{"-MFYD4K-224.1080p (1)", "MFYD4K-227", "MFYD8K-222"} {
			s, _ := newScraperWithBlockedHTTP(t, nil)
			s.Client.SetTransport(&byURLTransport{responder: func(_ int, path string) (int, string) {
				switch {
				case strings.Contains(path, "dvd_id="):
					return 200, `{"content_id":"mfyd00004","dvd_id":null}`
				case strings.Contains(path, "combined=mfyd00004/"):
					return 200, `{"content_id":"mfyd00004","dvd_id":"MFYD-004","title_en":"Wrong title"}`
				case strings.Contains(path, "combined=mfyd00008/"):
					return 200, `{"content_id":"mfyd00008","dvd_id":"MFYD-008","title_en":"Wrong title"}`
				default:
					return 404, ""
				}
			}})
			res, err := s.Search(t.Context(), input)
			require.Error(t, err)
			require.Nil(t, res)
		}

		res, err := newCandidateScraper(&stubDumpLookup{matches: []models.DumpMatch{{ContentID: "1rct00156", DVDID: "RCT-156"}}}, &candidateAPITransport{body: `{"content_id":"1rct00156","dvd_id":"RCT-156-HD","title_en":"Mislabeled base release"}`}).Search(context.Background(), "RCT-156H")
		require.Error(t, err)
		assert.Nil(t, res)

		s2, _ := newScraperWithBlockedHTTP(t, &stubDumpLookup{lookupMovieResult: &models.DumpMovie{ContentID: "1rct00999h", DVDID: "RCT-999-HD"}})
		r2, c2 := s2.searchFromDump(context.Background(), "RCT-156H")
		assert.Nil(t, r2)
		assert.Empty(t, c2)
	})
}

func TestDumpCasing_ExactRawMarkerStillSanitizesPublishedIdentity(t *testing.T) {
	for _, tc := range []struct{ dvd, wantID string }{
		{"RCT-156-HD", "RCT-156H"},
		{"RCT-157-HD", ""},
	} {
		t.Run(tc.dvd, func(t *testing.T) {
			const raw = "1RcT00156h"
			store := importTestDumpStore(t, []string{raw + "\t" + tc.dvd + "\tRaw source metadata"}, true)
			s, tr := newScraperWithBlockedHTTP(t, store)
			res, err := s.Search(context.Background(), raw)
			require.NoError(t, err)
			assert.Equal(t, raw, res.ContentID)
			assert.Equal(t, tc.wantID, res.ID)
			assert.Equal(t, "Raw source metadata", res.Title)
			assert.Contains(t, res.SourceURL, "combined="+raw+"/json")
			assert.Zero(t, tr.count())
		})
	}
}

func TestBalancedPolicies(t *testing.T) {
	date := func(days int) string { return time.Now().UTC().AddDate(0, 0, days).Format(time.DateOnly) }
	for _, tc := range []struct {
		name                       string
		legacy, direct             bool
		language, titleEn, titleJa string
		fields                     []string
		maxAge                     int
		date                       string
		statsErr                   error
		want                       string
	}{
		{name: "Japanese candidate", language: "ja", titleJa: "日本語", want: "日本語"},
		{name: "Japanese missing", language: "ja", titleEn: "Local"},
		{name: "English missing on direct hit", direct: true, titleJa: "日本語"},
		{name: "titleless direct hit", direct: true},
		{name: "legacy direct", legacy: true, direct: true, titleJa: "日本語", want: "日本語"},
		{name: "legacy candidate", legacy: true, titleEn: "Local"},
		{name: "age limit disabled", titleEn: "Local", date: "2019-01-01", want: "Local"},
		{name: "age inclusive", direct: true, titleEn: "Local", maxAge: 7, date: date(-7), want: "Local"},
		{name: "expired", titleEn: "Local", maxAge: 7, date: date(-8)},
		{name: "expired legacy", legacy: true, direct: true, titleEn: "Local", maxAge: 7, date: date(-8)},
		{name: "undated", titleEn: "Local", maxAge: 7},
		{name: "invalid date", titleEn: "Local", maxAge: 7, date: "invalid"},
		{name: "future date", titleEn: "Local", maxAge: 7, date: date(1)},
		{name: "unreadable date", titleEn: "Local", maxAge: 7, statsErr: errors.New("read error")},
		{name: "required fields available", titleEn: "Local", titleJa: "日本語", fields: []string{"id", "content_id", "title", "original_title", "runtime"}, want: "Local"},
		{name: "required field absent", titleEn: "Local", fields: []string{"studio"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &models.DumpMovie{ContentID: "lulu00441", TitleEn: tc.titleEn, TitleJa: tc.titleJa, Runtime: 144}
			stub := &stubDumpLookup{matches: []models.DumpMatch{{ContentID: row.ContentID}}}
			if tc.direct {
				row.DVDID = "LULU-441"
				stub.lookupMovieResult = row
			}
			dump := datedRows{candidateRows: candidateRows{stubDumpLookup: stub, rows: map[string]*models.DumpMovie{row.ContentID: row}}, sourceDate: tc.date, statsErr: tc.statsErr}
			reg := scraperutil.NewScraperRegistry()
			Register(reg)
			deps := scraperutil.ScraperDeps{Settings: createTestSettings(true), R18DevDump: dump, R18DevDumpMaxAgeDays: tc.maxAge, RequiredFields: tc.fields}
			if tc.legacy {
				deps.R18DevDumpStrategy = "legacy"
			}
			if tc.language != "" {
				deps.Settings.Language = tc.language
			}
			require.NoError(t, reg.InitInstances(map[string]scraperutil.ScraperDeps{"r18dev": deps}))
			t.Cleanup(func() { require.NoError(t, reg.Close()) })
			inst, ok := reg.GetInstance("r18dev")
			require.True(t, ok)
			tr := &candidateAPITransport{body: `{"content_id":"lulu00441","dvd_id":"LULU-441","title_en":"Live","title_ja":"Live"}`}
			inst.(*scraper).Client.SetTransport(tr)
			for i := 1; i <= 2; i++ {
				res, err := inst.Search(t.Context(), "LULU-441")
				require.NoError(t, err)
				if tc.want == "" {
					require.Equal(t, "Live", res.Title)
					require.Equal(t, i, tr.count())
				} else {
					require.Equal(t, tc.want, res.Title)
					require.Zero(t, tr.count())
				}
			}
		})
	}

	for _, field := range []string{"originaltitle", "plot", "director", "maker", "label", "set", "premiered", "runtime", "cover", "poster", "trailer", "screenshots", "actress", "genres"} {
		t.Run("missing/"+field, func(t *testing.T) {
			row := &models.DumpMovie{ContentID: "lulu00441", DVDID: "LULU-441", TitleEn: "Local"}
			tr := &candidateAPITransport{body: candidateCombinedJSON}
			s := newCandidateScraper(&stubDumpLookup{lookupMovieResult: row}, tr)
			s.requiredFields = []string{field}
			got, err := s.Search(t.Context(), row.DVDID)
			require.NoError(t, err)
			require.NotEqual(t, "Local", got.Title)
			require.Equal(t, 1, tr.count())
		})
	}

	for _, tc := range []struct {
		name   string
		first  *models.DumpMovie
		status int
		want   string
	}{
		{"prefer local", &models.DumpMovie{ContentID: "lulu00441", TitleEn: "Digital"}, 200, "Digital"},
		{"missing English title", &models.DumpMovie{ContentID: "lulu00441", TitleJa: "日本語"}, 200, "Live"},
		{"blank title", &models.DumpMovie{ContentID: "lulu00441", TitleEn: "  ", TitleJa: "日本語"}, 200, "Live"},
		{"wrong content ID", &models.DumpMovie{ContentID: "lulu99999", TitleEn: "Wrong"}, 200, "Live"},
		{"wrong published DVD", &models.DumpMovie{ContentID: "lulu00441", DVDID: "LULU-442", TitleEn: "Wrong"}, 200, "Live"},
		{"missing local row", nil, 200, "Live"},
		{"first stale then second local", nil, 404, "Mono"},
	} {
		t.Run("order/"+tc.name, func(t *testing.T) {
			dump := candidateRows{stubDumpLookup: &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}, {ContentID: "lulu441"}}}, rows: map[string]*models.DumpMovie{"lulu00441": tc.first, "lulu441": {ContentID: "lulu441", TitleEn: "Mono"}}}
			s, _ := newScraperWithBlockedHTTP(t, dump)
			tr := &byURLTransport{responder: func(_ int, path string) (int, string) {
				if !strings.Contains(path, "combined=lulu00441") {
					return 404, ""
				}
				return tc.status, `{"content_id":"lulu00441","title_en":"Live"}`
			}}
			s.Client.SetTransport(tr)
			got, err := s.Search(t.Context(), "LULU-441")
			require.NoError(t, err)
			require.Equal(t, tc.want, got.Title)
			if tc.want == "Digital" {
				require.Zero(t, tr.hits)
			} else {
				require.Equal(t, int32(1), tr.hits)
			}
		})
	}

	for _, duringStats := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		dump := cancellingRows{candidateRows: candidateRows{
			stubDumpLookup: &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}}},
			rows:           map[string]*models.DumpMovie{"lulu00441": {ContentID: "lulu00441", TitleEn: "Local"}},
		}, cancel: cancel, cancelDuringStats: duringStats}
		s, reqs := newScraperWithBlockedHTTP(t, dump)
		s.dumpMaxAgeDays = 1
		got, err := s.Search(ctx, "LULU-441")
		cancel()
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, got)
		require.Zero(t, reqs.count())
	}

	for _, err := range []error{errors.New("unreadable"), context.Canceled, context.DeadlineExceeded} {
		t.Run("readErr/"+err.Error(), func(t *testing.T) {
			s, _ := newScraperWithBlockedHTTP(t, candidateRows{stubDumpLookup: &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}}}, err: err})
			tr := &candidateAPITransport{body: candidateCombinedJSON}
			s.Client.SetTransport(tr)
			got, gotErr := s.Search(t.Context(), "LULU-441")
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				require.ErrorIs(t, gotErr, err)
				require.Zero(t, tr.count())
				return
			}
			require.NoError(t, gotErr)
			require.NotNil(t, got)
			require.Equal(t, 1, tr.count())
		})
	}
}

func TestPrefixedT28Evidence(t *testing.T) {
	prefixes := []string{"55", "874", "1038", "66", "h_66", "n_003"}
	for _, prefix := range prefixes {
		for _, tail := range []string{"123", "00123"} {
			cid := prefix + "t28" + tail + "h"
			for _, evidence := range []string{"null", "T", "T28", "padded_neighbor", "padded_neighbor_with_display"} {
				for _, route := range []string{"search", "store_then_http", "url"} {
					t.Run(cid+"/"+evidence+"/"+route, func(t *testing.T) {
						returnedCID, dvd, wantID := cid, "", ""
						if evidence == "T" {
							dvd, wantID = "T-28"+tail+"-HD", "T-28"+tail+"H"
						} else if evidence == "T28" {
							dvd, wantID = "T28-"+strings.TrimLeft(tail, "0")+"-HD", "T28-"+strings.TrimLeft(tail, "0")+"H"
						} else if strings.HasPrefix(evidence, "padded_neighbor") {
							neighbor := "00123"
							if tail == "00123" {
								neighbor = "123"
							}
							returnedCID = prefix + "t28" + neighbor + "h"
							if evidence == "padded_neighbor_with_display" {
								dvd = "T28-123-HD"
							}
						}
						display := "null"
						if dvd != "" {
							display = fmt.Sprintf("%q", dvd)
						}
						body := fmt.Sprintf(`{"content_id":%q,"dvd_id":%s,"title_en":"Identity fixture"}`, returnedCID, display)
						srv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, body) })
						s := newR18TestScraper(srv, true, "en")
						if route == "store_then_http" {
							rowDVD := dvd
							if rowDVD == "" {
								rowDVD = `\N`
							}
							s.dumpLookup = importTestDumpStore(t, []string{returnedCID + "\t" + rowDVD + "\tIdentity fixture"}, false)
						}
						var res *models.ScraperResult
						var err error
						if route == "url" {
							res, err = s.ScrapeURL(context.Background(), "https://r18.dev/videos/vod/movies/detail/-/combined="+cid+"/json")
						} else {
							res, err = s.Search(context.Background(), cid)
						}
						if strings.HasPrefix(evidence, "padded_neighbor") {
							require.Error(t, err)
							require.Nil(t, res)
							return
						}
						require.NoError(t, err)
						require.Equal(t, cid, res.ContentID)
						require.Equal(t, wantID, res.ID)
					})
				}
			}
		}
	}

	for _, prefix := range prefixes {
		for _, suffix := range []string{"h", "hd", "ai", "eh", "zhd", "eai", "zai"} {
			for _, boundary := range []string{"T", "T28"} {
				t.Run(prefix+"/"+suffix+"/"+boundary, func(t *testing.T) {
					cid := prefix + "t28123" + suffix
					number := "123"
					if boundary == "T" {
						number = "28123"
					}
					if strings.HasSuffix(suffix, "ai") {
						number = "818"
					}
					query := boundary + "-" + number + "-" + strings.ToUpper(suffix)
					marker, series := classifyRemaster(query)
					body := fmt.Sprintf(`{"content_id":%q,"dvd_id":%q}`, cid, query)
					require.True(t, markerVariationAccept([]byte(body), query, marker, series))
					require.True(t, remasterid.RawDisplayMatchesCID(cid, query))
					require.False(t, cidMatchesRemasterFuzzyQuery(cid, query, marker, series))
					require.Empty(t, resolveIDs(&r18Response{ContentID: cid}))
					srv := newRouteServer(t, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, body) })
					res, err := newR18TestScraper(srv, true, "en").Search(context.Background(), query)
					require.NoError(t, err)
					require.Equal(t, cid, res.ContentID)
					require.Equal(t, remasterid.CanonicalDisplayID(query), res.ID)
				})
			}
		}
	}
}
