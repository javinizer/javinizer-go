package r18dev

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

func TestBalancedSQLiteCandidate(t *testing.T) {
	dump := "COPY public.derived_video (content_id, dvd_id, title_en, title_ja, runtime_mins) FROM stdin;\nLuLu00441\t\\N\tLocal title\t日本語\t144\n\\.\n"
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := r18devdump.Import(t.Context(), strings.NewReader(dump), path, r18devdump.ImportOptions{RequireAllRows: true})
	require.NoError(t, err)
	store, err := r18devdump.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	s, requests := newScraperWithBlockedHTTP(t, store)
	got, err := s.Search(t.Context(), "LULU-441")
	require.Zero(t, requests.count())
	require.NoError(t, err)
	require.Equal(t, "LuLu00441", got.ContentID)
	require.Equal(t, "LULU-441", got.ID)
	require.Equal(t, "Local title", got.Title)
	require.Equal(t, 144, got.Runtime)
}

func TestBalancedRemasterIdentity(t *testing.T) {
	for _, tc := range []struct {
		query, contentID, wantID string
	}{
		{"RCT-156H", "1rct00156h", "RCT-156H"},
		{"RCT-156-HD", "1rct00156h", "RCT-156H"},
		{"h_003abc00123hd", "h_003abc00123hd", "ABC-123H"},
		{"dv00899ai", "dv00899ai", ""},
		{"55t28123h", "55t28123h", ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			store := scraperCasingStore(t, []string{tc.contentID + "\t\\N\tLocal remaster"}, false)
			s, requests := newScraperWithBlockedHTTP(t, store)
			s.requiredFields = []string{"id", "title"}
			got, err := s.Search(t.Context(), tc.query)
			if tc.wantID == "" {
				require.Error(t, err)
				require.Nil(t, got)
				require.Positive(t, requests.count())
				return
			}
			require.Zero(t, requests.count())
			require.NoError(t, err)
			require.Equal(t, tc.wantID, got.ID)
			require.Equal(t, tc.contentID, got.ContentID)
			require.Equal(t, "Local remaster", got.Title)
		})
	}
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

func TestBalancedRegistryPolicy(t *testing.T) {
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
			instance, ok := reg.GetInstance("r18dev")
			require.True(t, ok)
			tr := &candidateAPITransport{body: `{"content_id":"lulu00441","dvd_id":"LULU-441","title_en":"Live","title_ja":"Live"}`}
			instance.(*scraper).Client.SetTransport(tr)
			for i := 1; i <= 2; i++ {
				result, err := instance.Search(t.Context(), "LULU-441")
				require.NoError(t, err)
				if tc.want == "" {
					require.Equal(t, "Live", result.Title)
					require.Equal(t, i, tr.count())
				} else {
					require.Equal(t, tc.want, result.Title)
					require.Zero(t, tr.count())
				}
			}
		})
	}
}

func TestBalancedMissingFields(t *testing.T) {
	for _, field := range []string{"originaltitle", "plot", "director", "maker", "label", "set", "premiered", "runtime", "cover", "poster", "trailer", "screenshots", "actress", "genres"} {
		t.Run(field, func(t *testing.T) {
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
}

func TestBalancedCandidateOrder(t *testing.T) {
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
		t.Run(tc.name, func(t *testing.T) {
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

func TestBalancedCancelledBeforeHTTP(t *testing.T) {
	for _, duringStats := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		dump := cancellingRows{candidateRows: candidateRows{
			stubDumpLookup: &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}}},
			rows:           map[string]*models.DumpMovie{"lulu00441": {ContentID: "lulu00441", TitleEn: "Local"}},
		}, cancel: cancel, cancelDuringStats: duringStats}
		s, requests := newScraperWithBlockedHTTP(t, dump)
		s.dumpMaxAgeDays = 1
		got, err := s.Search(ctx, "LULU-441")
		cancel()
		require.ErrorIs(t, err, context.Canceled)
		require.Nil(t, got)
		require.Zero(t, requests.count())
	}
}

func TestBalancedCandidateReadError(t *testing.T) {
	for _, err := range []error{errors.New("unreadable"), context.Canceled, context.DeadlineExceeded} {
		t.Run(err.Error(), func(t *testing.T) {
			dump := candidateRows{stubDumpLookup: &stubDumpLookup{matches: []models.DumpMatch{{ContentID: "lulu00441"}}}, err: err}
			s, _ := newScraperWithBlockedHTTP(t, dump)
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
