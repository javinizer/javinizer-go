package r18devdump

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const fullDump = `COPY public.derived_video (content_id, dvd_id, title_en, title_ja, comment_en, comment_ja, runtime_mins, release_date, sample_url, maker_id, label_id, series_id, jacket_full_url, jacket_thumb_url, gallery_full_first, gallery_full_last, gallery_thumb_first, gallery_thumb_last, site_id, service_code) FROM stdin;
118abw00013	ABW-013	You Can't Make A Sound	Airi Suzumura	\N	\N	182	2020-10-02	https://cc3001.dmm.co.jp/litevideo/freepv/1/118/118abw013/118abw013_dmb_w.mp4	40136	2062442	4012940	digital/video/118abw00013/118abw00013pl	digital/video/118abw00013/118abw00013ps	digital/video/118abw00013/118abw00013jp-1	digital/video/118abw00013/118abw00013jp-12	digital/video/118abw00013/118abw00013-1	digital/video/118abw00013/118abw00013-12	2	digital
\.
COPY public.derived_actress (id, name_romaji, image_url, name_kanji, name_kana) FROM stdin;
1019076	Airi Suzumura	suzumura_airi.jpg	鈴村あいり	すずむらあいり
\.
COPY public.derived_maker (id, name_en, name_ja) FROM stdin;
40136	Prestige	プレステージ
\.
COPY public.derived_label (id, name_en, name_ja) FROM stdin;
2062442	ABSOLUTELY WONDERFUL	ABSOLUTELY WONDERFUL
\.
COPY public.derived_series (id, name_en, name_ja) FROM stdin;
4012940	When You Can't Scream Out...	声が出せない状況で…
\.
COPY public.derived_director (id, name_kanji, name_kana, name_romaji) FROM stdin;
5001	監督名	かんとくめい	Kantoku Mei
\.
COPY public.derived_category (id, name_en, name_ja) FROM stdin;
4111	Cheating Wife	寝取り・寝取られ・NTR
5016	Squirting	潮吹き
\.
COPY public.derived_video_actress (content_id, actress_id, ordinality, release_date) FROM stdin;
118abw00013	1019076	1	2020-10-02
\.
COPY public.derived_video_category (content_id, category_id, release_date) FROM stdin;
118abw00013	4111	2020-10-02
118abw00013	5016	2020-10-02
\.
COPY public.derived_video_director (content_id, director_id) FROM stdin;
118abw00013	5001
\.
COPY public.source_dmm_trailer (content_id, url, "timestamp") FROM stdin;
118abw00013	https://cc3001.dmm.co.jp/litevideo/freepv/1/118/118abw013/118abw013_trailer.mp4	2020-10-02
\.
`

var _ models.R18DevDumpLookup = (*Store)(nil)

func importFullDump(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	_, err := Import(context.Background(), strings.NewReader(fullDump), path, ImportOptions{SourceDate: "2026-06-30"})
	require.NoError(t, err)
	return path
}

func TestExpandGalleryNormalizeURLAndDumpRowIsNull(t *testing.T) {
	for _, tt := range []struct {
		first, last         string
		wantCount           int
		wantFirst, wantLast string
	}{
		{".../118abw00013jp-1", ".../118abw00013jp-12", 12, ".../118abw00013jp-1", ".../118abw00013jp-12"},
		{"path/jp-5", "path/jp-5", 1, "path/jp-5", "path/jp-5"},
		{"p/jp-1", "p/jp-10", 10, "p/jp-1", "p/jp-10"},
		{"", "p/jp-5", 0, "", ""},
		{"p/jp-1", "", 0, "", ""},
		{"nohyphen", "nohyphen2", 0, "", ""},
		{"p/jp-1", "p/ps-12", 0, "", ""},
		{"p/jp-a", "p/jp-c", 0, "", ""},
		{"p/jp-5", "p/jp-1", 0, "", ""},
		{"p/jp-1", "p/jp-1001", 0, "", ""},
		{"p/jp-1", "p/jp-1000", 1000, "p/jp-1", "p/jp-1000"},
	} {
		got := ExpandGallery(tt.first, tt.last)
		require.Len(t, got, tt.wantCount)
		if tt.wantCount > 0 {
			assert.Equal(t, tt.wantFirst, got[0])
			assert.Equal(t, tt.wantLast, got[len(got)-1])
		}
	}

	for _, tt := range []struct{ in, want string }{
		{"digital/video/118abw00013/118abw00013pl", "https://pics.dmm.co.jp/digital/video/118abw00013/118abw00013pl.jpg"},
		{"https://pics.dmm.co.jp/digital/video/x/xpl.jpg", "https://pics.dmm.co.jp/digital/video/x/xpl.jpg"},
		{"http://example.com/img.jpg", "http://example.com/img.jpg"},
		{"", ""},
		{"  digital/video/x/xps  ", "https://pics.dmm.co.jp/digital/video/x/xps.jpg"},
		{"digital/video/x/xpl.jpg", "https://pics.dmm.co.jp/digital/video/x/xpl.jpg"},
		{"digital/video/x/xpl.jpeg", "https://pics.dmm.co.jp/digital/video/x/xpl.jpeg"},
	} {
		assert.Equal(t, tt.want, NormalizeDumpURL(tt.in))
	}

	require.NoError(t, ParseDump(strings.NewReader("COPY public.test (a,b) FROM stdin;\n\\N\t\\\\N\n\\.\n"), func(row DumpRow) error {
		assert.True(t, row.IsNull(0))
		assert.False(t, row.IsNull(1) || row.IsNull(-1) || row.IsNull(2))
		assert.Equal(t, `\N`, row.Values[1])
		return nil
	}))
}

func TestLookupMovieActressIterationFailureDegradesAndRecovers(t *testing.T) {
	path := importFullDump(t)
	store := openDump(t, path)
	healthy, err := store.LookupMovie(t.Context(), "ABW-013")
	require.NoError(t, err)
	require.NotEmpty(t, healthy.Actresses)

	alterFixture(t, path,
		`ALTER TABLE actresses RENAME TO iteration_fixture_actresses`,
		`CREATE VIEW actresses AS SELECT id, abs(-9223372036854775808) AS name_romaji, image_url, name_kanji, name_kana FROM iteration_fixture_actresses`)

	var logs bytes.Buffer
	t.Cleanup(logging.SetOutput(&logs))
	degraded, err := store.LookupMovie(t.Context(), "ABW-013")
	require.NoError(t, err)
	want := *healthy
	want.Actresses = nil
	require.Equal(t, &want, degraded)
	for _, s := range []string{"level=warning", "actresses lookup failed", "118abw00013", "(degraded)", "iterate actresses", "integer overflow"} {
		require.Contains(t, logs.String(), s)
	}
	require.NotContains(t, logs.String(), "lookup cancelled")

	alterFixture(t, path, `DROP VIEW actresses`, `ALTER TABLE iteration_fixture_actresses RENAME TO actresses`)
	logs.Reset()
	recovered, err := store.LookupMovie(t.Context(), "ABW-013")
	require.NoError(t, err)
	require.Equal(t, healthy, recovered)
	require.Empty(t, logs.String())
}

const scanCancellationDump = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nscan00001\tSCAN-001\n\\.\n" +
	"COPY public.derived_actress (id, name_romaji, image_url, name_kanji, name_kana) FROM stdin;\n300\tThird\tthird.jpg\t三\tさん\n100\t\\N\t\\N\t\\N\t\\N\n200\tFirst\tfirst.jpg\t一\tいち\n\\.\n" +
	"COPY public.derived_video_actress (content_id, actress_id, ordinality) FROM stdin;\nscan00001\t300\t\\N\nscan00001\t100\t2\nscan00001\t200\t1\n\\.\n" +
	"COPY public.derived_category (id, name_en, name_ja) FROM stdin;\n30\tThird category\t三\n10\tFirst category\t一\n20\t\\N\t\\N\n\\.\n" +
	"COPY public.derived_video_category (content_id, category_id) FROM stdin;\nscan00001\t30\nscan00001\t10\nscan00001\t20\n\\.\n"

func TestLookupJoinScanCancellationDiscardsPartialsAndRecovers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := Import(t.Context(), strings.NewReader(scanCancellationDump), path, ImportOptions{})
	require.NoError(t, err)

	for _, tt := range []struct {
		name     string
		lookup   func(*Store, context.Context, string) (any, error)
		withScan func(*Store, context.Context, string, func(*sql.Rows, ...any) error) (any, error)
		want     any
	}{
		{
			"actress",
			func(s *Store, ctx context.Context, id string) (any, error) { return s.lookupActresses(ctx, id) },
			func(s *Store, ctx context.Context, id string, scan func(*sql.Rows, ...any) error) (any, error) {
				return s.lookupActressesWithScan(ctx, id, scan)
			},
			[]models.DumpActress{
				{ID: "200", NameRomaji: "First", ImageURL: "first.jpg", NameKanji: "一", NameKana: "いち"},
				{ID: "100"},
				{ID: "300", NameRomaji: "Third", ImageURL: "third.jpg", NameKanji: "三", NameKana: "さん"},
			},
		},
		{
			"category",
			func(s *Store, ctx context.Context, id string) (any, error) { return s.lookupCategories(ctx, id) },
			func(s *Store, ctx context.Context, id string, scan func(*sql.Rows, ...any) error) (any, error) {
				return s.lookupCategoriesWithScan(ctx, id, scan)
			},
			[]models.DumpNamedEntity{{NameEn: "First category", NameJa: "一"}, {}, {NameEn: "Third category", NameJa: "三"}},
		},
	} {
		for _, cancelAt := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/row_%d", tt.name, cancelAt), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					store, err := OpenContext(t.Context(), path)
					require.NoError(t, err)
					t.Cleanup(func() { require.NoError(t, store.Close()) })
					store.db.SetMaxOpenConns(1)

					healthy, err := tt.lookup(store, t.Context(), "scan00001")
					require.NoError(t, err)
					require.Equal(t, tt.want, healthy)

					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					calls := 0
					got, err := tt.withScan(store, ctx, "scan00001", func(rows *sql.Rows, dest ...any) error {
						calls++
						if calls == cancelAt {
							cancel()
							synctest.Wait()
							require.Zero(t, store.db.Stats().InUse)
							require.ErrorIs(t, rows.Err(), context.Canceled)
						}
						return rows.Scan(dest...)
					})
					require.Equal(t, cancelAt, calls)
					require.Nil(t, got)
					require.EqualError(t, err, fmt.Sprintf("scan %s for %q: context canceled", tt.name, "scan00001"))

					recovered, err := tt.lookup(store, t.Context(), "scan00001")
					require.NoError(t, err)
					require.Equal(t, tt.want, recovered)
					missing, err := tt.lookup(store, t.Context(), "missing00001")
					require.NoError(t, err)
					require.Nil(t, missing)
				})
			})
		}
	}
}

func TestMarkerCandidatesValidationAndTSeriesBoundary(t *testing.T) {
	for _, series := range []string{"", "-", "_", ".", "9", "123", "!", "r!ct", "1rct", "rct1", "t29", "r ct"} {
		for _, sep := range []string{"-", "_", "."} {
			for _, tail := range []string{"123-H", "123-HD", "123-AI", "123-Z-HD", "123-E-H"} {
				assert.Empty(t, ContentIDCandidatesWithMarker(series+sep+tail))
			}
		}
	}
	for _, in := range []string{" -123-HD ", "\t-123-HD\u00a0", "--123-HD", "_-123-HD"} {
		assert.Empty(t, ContentIDCandidatesWithMarker(in))
	}
	for _, series := range []string{"rct", "t", "t28"} {
		for _, sep := range []string{"-", "_", ".", "\t", "\u00a0"} {
			require.NotEmpty(t, ContentIDCandidatesWithMarker(series+sep+"123-HD"))
		}
	}
	for _, marker := range []string{"h", "hd", "ai", "zhd", "eh"} {
		for _, number := range []string{"123", "00123", "123456", "000123"} {
			for _, prefix := range []string{"9", "1"} {
				in := prefix + "t28" + number + marker
				got := ContentIDCandidatesWithMarker(in)
				require.NotEmpty(t, got, in)
				assert.Equal(t, in, got[0])
				if number == "123456" {
					assert.Contains(t, got, "1t28123456"+marker)
					assert.NotContains(t, got, "55t28123456"+marker)
					continue
				}
				assert.Contains(t, got, "9t2800123"+marker)
				assert.Contains(t, got, "1t2800123"+marker)
				assert.Contains(t, got, "t2800123"+marker)
				for _, c := range got {
					assert.False(t, strings.HasPrefix(c, "55t") || strings.HasPrefix(c, "874t") || strings.HasPrefix(c, "1038t"))
				}
			}
		}
		for _, prefix := range []string{"55", "874", "1038"} {
			got := ContentIDCandidatesWithMarker(prefix + "t28123" + marker)
			assert.Contains(t, got, "55t28123"+marker)
			assert.NotContains(t, got, "9t2800123"+marker)
		}
		for _, in := range []string{"2t2800123" + marker, "118t2800123" + marker, "9t28" + strings.Repeat("9", 40) + marker, "n_1137t28123" + marker} {
			assert.Equal(t, []string{in}, ContentIDCandidatesWithMarker(in))
		}
	}
	got := ContentIDCandidatesWithMarker("T-28123-HD")
	assert.Contains(t, got, "55t28123h")
	assert.NotContains(t, got, "9t2800123h")
	assert.Contains(t, ContentIDCandidates("9t2800123"), "55t2800123")
}

const mixedCaseContentID = "1223bbspgS01_m"

func casingStore(t *testing.T, rows []string, reverse bool) *Store {
	t.Helper()
	rows = append([]string(nil), rows...)
	if reverse {
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
			rows[i], rows[j] = rows[j], rows[i]
		}
	}
	path := filepath.Join(t.TempDir(), "dump.db")
	fixture := "COPY public.derived_video (content_id, dvd_id, release_date, service_code) FROM stdin;\n" + strings.Join(rows, "\n") + "\n\\.\n"
	res, err := Import(context.Background(), strings.NewReader(fixture), path, ImportOptions{SourceURL: "https://example.invalid/dump.sql", RequireAllRows: true})
	require.NoError(t, err)
	require.EqualValues(t, len(rows), res.Rows)
	store, err := ValidateSidecar(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store
}

func TestContentIDCasing_IdentityAndGeneratedAlias(t *testing.T) {
	ctx := context.Background()
	for _, reverse := range []bool{false, true} {
		store := casingStore(t, []string{"abc001\tABC-001\t2026-01-01\tdigital", "AbC001\tABC-001\t2026-02-02\tmono"}, reverse)
		for _, in := range []string{"ABC-001", "ABC001", "ABC-00001"} {
			_, err := store.LookupByDVDID(ctx, in)
			require.ErrorIs(t, err, models.ErrDumpMiss)
			_, err = store.LookupMovie(ctx, in)
			require.ErrorIs(t, err, models.ErrDumpMiss)
			_, err = store.MatchByDisplayID(ctx, in)
			require.ErrorIs(t, err, models.ErrDumpMiss)
		}
		for _, raw := range []string{"abc001", "AbC001"} {
			id, err := store.LookupByDVDID(ctx, raw)
			require.NoError(t, err)
			assert.Equal(t, raw, id)
			m, err := store.LookupMovie(ctx, raw)
			require.NoError(t, err)
			assert.Equal(t, raw, m.ContentID)
		}
	}

	store := casingStore(t, []string{"LuLu00441\t\\N\t2026-01-01\tdigital"}, false)
	matches, err := store.MatchByDisplayID(ctx, "LULU-441")
	require.NoError(t, err)
	assert.Equal(t, []models.DumpMatch{{ContentID: "LuLu00441", ReleaseDate: "2026-01-01", ServiceCode: "digital"}}, matches)
	_, err = store.LookupByContentID(ctx, "lulu00441")
	require.ErrorIs(t, err, models.ErrDumpNoDVDID)
	_, err = store.LookupMovie(ctx, "LuLu00441")
	require.ErrorIs(t, err, models.ErrDumpMiss)
}

func TestContentIDLookupFaultsAndHelpers(t *testing.T) {
	casingFaultStore := func(t *testing.T, failAt int) *Store {
		t.Helper()
		queries := 0
		return &Store{db: openStubDB(t, func(context.Context, string) (driver.Rows, error) {
			queries++
			if queries == failAt {
				return nil, errors.New("synthetic casing query failure")
			}
			return &stubSQLRows{cols: []string{"content_id", "dvd_id", "release_date", "service_code"}}, nil
		})}
	}
	for _, failAt := range []int{1, 2} {
		_, err := casingFaultStore(t, failAt).LookupByContentID(context.Background(), "MiXeD")
		require.ErrorContains(t, err, "synthetic casing query failure")
		_, err = casingFaultStore(t, failAt).LookupMovie(context.Background(), "IPX-535")
		require.ErrorContains(t, err, "synthetic casing query failure")
	}
	for _, tc := range []struct {
		id     string
		failAt int
	}{{"-", 1}, {"-", 2}, {"-", 3}, {"IPX-535", 3}} {
		_, err := casingFaultStore(t, tc.failAt).MatchByDisplayID(context.Background(), tc.id)
		require.ErrorContains(t, err, "synthetic casing query failure")
	}
	for _, mode := range []string{"badcols", "failingErr"} {
		_, err := newFaultyStore(t, mode).queryContentIDsSQL(context.Background(), []string{"Mixed"}, true)
		require.Error(t, err)
	}

	assert.Equal(t, "abc-ß-İ-K-01", foldContentID("AbC-ß-İ-K-01"))
	assert.True(t, ContentIDsEqualFold("AbC001", "abc001"))
	assert.False(t, ContentIDsEqualFold("K001", "k001"))
	rows, err := (*Store)(nil).queryContentIDs(context.Background(), nil, true)
	require.NoError(t, err)
	assert.Nil(t, rows)
	row, ok := selectContentID([]dumpDVDRow{{contentID: "AbC"}, {contentID: "abc"}}, "AbC", true)
	assert.True(t, ok)
	assert.Equal(t, "AbC", row.contentID)
	_, ok = selectContentID([]dumpDVDRow{{contentID: "AbC"}, {contentID: "abc"}}, "ABC", true)
	assert.False(t, ok)
}

func TestServiceVariants_PreservationAndStrictDuplicates(t *testing.T) {
	ctx := context.Background()
	for _, reverse := range []bool{false, true} {
		for _, strict := range []bool{false, true} {
			rows := []string{"variant00001\tFIRST-001\tdigital\tFirst", "variant00001\tSECOND-001\trental\tSecond", "variant00002\tSAFE-002\tdigital\tSafe"}
			if reverse {
				rows[0], rows[1] = rows[1], rows[0]
			}
			dump := "COPY public.derived_video (content_id, dvd_id, service_code, title_en) FROM stdin;\n" + strings.Join(rows, "\n") + "\n\\.\n" +
				"COPY public.derived_actress (id, name_romaji) FROM stdin;\n1\tShared\n\\.\n" +
				"COPY public.derived_video_actress (content_id, actress_id) FROM stdin;\nvariant00001\t1\n\\.\n"
			path := filepath.Join(t.TempDir(), "variants.db")
			res, err := Import(ctx, strings.NewReader(dump), path, ImportOptions{SourceURL: "https://example.invalid/dump", RequireAllRows: strict})
			require.NoError(t, err)
			require.EqualValues(t, 3, res.Rows)
			store, err := ValidateSidecar(ctx, path)
			require.NoError(t, err)
			for _, id := range []string{"variant00001", "VARIANT00001", "FIRST-001", "SECOND-001"} {
				_, err = store.LookupMovie(ctx, id)
				require.ErrorIs(t, err, models.ErrDumpMiss)
				_, err = store.MatchByDisplayID(ctx, id)
				require.ErrorIs(t, err, models.ErrDumpMiss)
				_, err = store.LookupByDVDID(ctx, id)
				require.ErrorIs(t, err, models.ErrDumpMiss)
			}
			_, err = store.LookupByContentID(ctx, "variant00001")
			require.ErrorIs(t, err, models.ErrDumpMiss)
			movie, err := store.LookupMovie(ctx, "SAFE-002")
			require.NoError(t, err)
			require.Equal(t, "Safe", movie.TitleEn)
			require.NoError(t, store.Close())
		}
	}

	for _, service := range []string{"digital", `\N`, ""} {
		for _, tail := range []string{"FIRST-001", "SECOND-002"} {
			assertConstraintImportPreservesDump(t, "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\nrepeat00001\tFIRST-001\t"+service+"\nrepeat00001\t"+tail+"\t"+service+"\n\\.\n", derivedVideoTable)
		}
	}
}

func TestLookupMovie_PropagatesContextErrorsOnJoinQueries(t *testing.T) {
	path := importFullDump(t)
	for _, targetErr := range []error{context.Canceled, context.DeadlineExceeded} {
		name := fmt.Sprintf("join-cancel-%d", stubDriverSeq.Add(1))
		sql.Register(name, &legacyRecordingDriver{onQuery: func(q string) error {
			if strings.Contains(q, "FROM makers") {
				return targetErr
			}
			return nil
		}})
		db, err := sql.Open(name, "file:"+path+"?mode=ro")
		require.NoError(t, err)
		s := &Store{db: db, path: path}
		m, err := s.LookupMovie(context.Background(), "ABW-013")
		assert.Nil(t, m)
		assert.ErrorIs(t, err, targetErr)
		require.NoError(t, s.Close())
	}
}
