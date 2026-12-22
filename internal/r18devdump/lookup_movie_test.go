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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fullDump is a fixture containing multiple related COPY blocks so LookupMovie
// can be tested against a fully-joined movie, including a director.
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

func importFullDump(t *testing.T) string {
	t.Helper()
	path := t.TempDir() + "/r18dev_dump.db"
	_, err := Import(context.Background(), strings.NewReader(fullDump), path, ImportOptions{SourceDate: "2026-06-30"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	return path
}

// TestLookupMovie_JoinErrorDegradesGracefully verifies M1: a real query
// failure in a non-critical join (here: the actresses table is dropped) is
// logged and degraded to empty, NOT propagated as an error. The core video
// data and intact joins (maker/label/series) must still be returned so a
// single corrupt join table does not force the whole movie back to HTTP.
func TestLookupMovie_JoinErrorDegradesGracefully(t *testing.T) {
	path := importFullDump(t)

	// Corrupt the actresses table so lookupActresses' JOIN fails at runtime.
	// The read-only Store cannot do this, so open a read-write connection.
	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	if _, err := corruptor.Exec("DROP TABLE actresses"); err != nil {
		corruptor.Close()
		t.Fatalf("drop actresses: %v", err)
	}
	corruptor.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Capture log output to assert the degrade warn was genuinely emitted.
	// Without this, a regression that swallows the join error (returns
	// nil,nil instead of nil,err) would still pass: Actresses would be empty
	// either way. Asserting the warn proves the error path was taken.
	var logBuf bytes.Buffer
	restore := logging.SetOutput(&logBuf)
	defer restore()

	m, err := store.LookupMovie(context.Background(), "ABW-013")
	if err != nil {
		t.Fatalf("join error must not abort LookupMovie: %v", err)
	}
	// Core video data still present.
	assertEq(t, "ContentID", m.ContentID, "118abw00013")
	assertEq(t, "TitleEn", m.TitleEn, "You Can't Make A Sound")
	// Intact joins still resolve.
	if m.Maker == nil || m.Maker.NameEn != "Prestige" {
		t.Errorf("Maker should still resolve (table intact): %+v", m.Maker)
	}
	// Actresses degraded to empty (table dropped -> query error -> warn log).
	if len(m.Actresses) != 0 {
		t.Errorf("Actresses should degrade to empty on query error, got %d", len(m.Actresses))
	}
	// The degrade warn was genuinely emitted — proves the error path fired.
	if !strings.Contains(logBuf.String(), "actresses") || !strings.Contains(logBuf.String(), "degraded") {
		t.Errorf("expected a degraded warn for actresses in log output, got: %s", logBuf.String())
	}
}

func TestExpandGallery(t *testing.T) {
	tests := []struct {
		name        string
		first, last string
		wantCount   int
		wantFirst   string
		wantLast    string
	}{
		{"standard 1-12", ".../118abw00013jp-1", ".../118abw00013jp-12", 12, ".../118abw00013jp-1", ".../118abw00013jp-12"},
		{"single 5-5", "path/jp-5", "path/jp-5", 1, "path/jp-5", "path/jp-5"},
		{"two digits 1-10", "p/jp-1", "p/jp-10", 10, "p/jp-1", "p/jp-10"},
		{"empty first", "", "p/jp-5", 0, "", ""},
		{"empty last", "p/jp-1", "", 0, "", ""},
		{"no hyphen", "nohyphen", "nohyphen2", 0, "", ""},
		{"different prefix", "p/jp-1", "p/ps-12", 0, "", ""},
		{"non-numeric suffix", "p/jp-a", "p/jp-c", 0, "", ""},
		{"reversed range", "p/jp-5", "p/jp-1", 0, "", ""},
		{"large range guard", "p/jp-1", "p/jp-1001", 0, "", ""},
		{"exactly 1000 allowed", "p/jp-1", "p/jp-1000", 1000, "p/jp-1", "p/jp-1000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ExpandGallery(tt.first, tt.last)
			if len(got) != tt.wantCount {
				t.Fatalf("got %d URLs, want %d: %v", len(got), tt.wantCount, got)
			}
			if tt.wantCount > 0 {
				if got[0] != tt.wantFirst {
					t.Errorf("first = %q, want %q", got[0], tt.wantFirst)
				}
				if got[len(got)-1] != tt.wantLast {
					t.Errorf("last = %q, want %q", got[len(got)-1], tt.wantLast)
				}
			}
		})
	}
}

func TestNormalizeDumpURL(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"digital/video/118abw00013/118abw00013pl", "https://pics.dmm.co.jp/digital/video/118abw00013/118abw00013pl.jpg"},
		{"https://pics.dmm.co.jp/digital/video/x/xpl.jpg", "https://pics.dmm.co.jp/digital/video/x/xpl.jpg"},
		{"http://example.com/img.jpg", "http://example.com/img.jpg"},
		{"", ""},
		{"  digital/video/x/xps  ", "https://pics.dmm.co.jp/digital/video/x/xps.jpg"},
		// Already-extension paths must not double-append .jpg.
		{"digital/video/x/xpl.jpg", "https://pics.dmm.co.jp/digital/video/x/xpl.jpg"},
		{"digital/video/x/xpl.jpeg", "https://pics.dmm.co.jp/digital/video/x/xpl.jpeg"},
	}
	for _, tt := range tests {
		if got := NormalizeDumpURL(tt.in); got != tt.want {
			t.Errorf("NormalizeDumpURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// Compile-time assertion that *Store implements the full interface.
var _ models.R18DevDumpLookup = (*Store)(nil)

func assertEq(t *testing.T, field, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %q, want %q", field, got, want)
	}
}

func TestLookupMovieActressIterationFailureDegradesAndRecovers(t *testing.T) {
	path := importFullDump(t)
	store, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	healthy, err := store.LookupMovie(t.Context(), "ABW-013")
	require.NoError(t, err)
	require.NotEmpty(t, healthy.Actresses)
	require.NotNil(t, healthy.Maker)
	require.NotNil(t, healthy.Label)
	require.NotNil(t, healthy.Series)
	require.NotNil(t, healthy.Director)
	require.NotEmpty(t, healthy.Categories)

	writer, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, writer.Close()) })
	require.NoError(t, func() error {
		tx, err := writer.BeginTx(t.Context(), nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.Exec(`ALTER TABLE actresses RENAME TO iteration_fixture_actresses`); err != nil {
			return err
		}
		// A valid SQLite view prepares normally, but evaluating this integer
		// expression fails in sqlite3_step (Rows.Next), not query preparation
		// or Scan. This models an unreadable non-critical sidecar relation
		// without timing cancellation or injecting a private driver callback.
		if _, err := tx.Exec(`CREATE VIEW actresses AS
			SELECT id, abs(-9223372036854775808) AS name_romaji,
				image_url, name_kanji, name_kana FROM iteration_fixture_actresses`); err != nil {
			return err
		}
		return tx.Commit()
	}())

	var logs bytes.Buffer
	restore := logging.SetOutput(&logs)
	t.Cleanup(restore)
	degraded, err := store.LookupMovie(t.Context(), "ABW-013")
	require.NoError(t, err, "a non-critical join failure must not discard the movie")
	require.Empty(t, degraded.Actresses)
	want := *healthy
	want.Actresses = nil
	require.Equal(t, &want, degraded, "preserve every core field and unaffected join")
	// The iteration-specific wrapper distinguishes rows.Err from a missing
	// table/query error, Scan failure, or a silently swallowed error.
	require.Contains(t, logs.String(), "level=warning")
	require.Contains(t, logs.String(), "actresses lookup failed")
	require.Contains(t, logs.String(), "118abw00013")
	require.Contains(t, logs.String(), "(degraded)")
	require.Contains(t, logs.String(), "iterate actresses")
	require.Contains(t, logs.String(), "integer overflow")
	require.NotContains(t, logs.String(), "lookup cancelled")

	_, err = writer.Exec(`DROP VIEW actresses;
		ALTER TABLE iteration_fixture_actresses RENAME TO actresses`)
	require.NoError(t, err)
	logs.Reset()
	recovered, err := store.LookupMovie(t.Context(), "ABW-013")
	require.NoError(t, err)
	require.Equal(t, healthy, recovered, "the same store recovers when its owned schema fault is removed")
	require.Empty(t, logs.String(), "healthy lookup must not retain the degraded warning")
}

// Import through the normal schema, with rows deliberately inserted out of
// display order and nullable fields alongside populated fields.
const scanCancellationDump = `COPY public.derived_video (content_id, dvd_id) FROM stdin;
scan00001	SCAN-001
\.
COPY public.derived_actress (id, name_romaji, image_url, name_kanji, name_kana) FROM stdin;
300	Third	third.jpg	三	さん
100	\N	\N	\N	\N
200	First	first.jpg	一	いち
\.
COPY public.derived_video_actress (content_id, actress_id, ordinality) FROM stdin;
scan00001	300	\N
scan00001	100	2
scan00001	200	1
\.
COPY public.derived_category (id, name_en, name_ja) FROM stdin;
30	Third category	三
10	First category	一
20	\N	\N
\.
COPY public.derived_video_category (content_id, category_id) FROM stdin;
scan00001	30
scan00001	10
scan00001	20
\.
`

func TestLookupJoinScanCancellationDiscardsPartialsAndRecovers(t *testing.T) {
	path := t.TempDir() + "/dump.db"
	_, err := Import(t.Context(), strings.NewReader(scanCancellationDump), path, ImportOptions{})
	require.NoError(t, err)

	tests := []struct {
		name     string
		lookup   func(*Store, context.Context, string) (any, error)
		withScan func(*Store, context.Context, string, func(*sql.Rows, ...any) error) (any, error)
		want     any
	}{
		{
			name: "actress",
			lookup: func(s *Store, ctx context.Context, id string) (any, error) {
				return s.lookupActresses(ctx, id)
			},
			withScan: func(s *Store, ctx context.Context, id string, scan func(*sql.Rows, ...any) error) (any, error) {
				return s.lookupActressesWithScan(ctx, id, scan)
			},
			want: []models.DumpActress{
				{ID: "200", NameRomaji: "First", ImageURL: "first.jpg", NameKanji: "一", NameKana: "いち"},
				{ID: "100"},
				{ID: "300", NameRomaji: "Third", ImageURL: "third.jpg", NameKanji: "三", NameKana: "さん"},
			},
		},
		{
			name: "category",
			lookup: func(s *Store, ctx context.Context, id string) (any, error) {
				return s.lookupCategories(ctx, id)
			},
			withScan: func(s *Store, ctx context.Context, id string, scan func(*sql.Rows, ...any) error) (any, error) {
				return s.lookupCategoriesWithScan(ctx, id, scan)
			},
			want: []models.DumpNamedEntity{
				{NameEn: "First category", NameJa: "一"},
				{},
				{NameEn: "Third category", NameJa: "三"},
			},
		},
	}
	for _, tt := range tests {
		for _, cancelAt := range []int{1, 2} {
			t.Run(fmt.Sprintf("%s/row_%d", tt.name, cancelAt), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					store, err := OpenContext(t.Context(), path)
					require.NoError(t, err)
					t.Cleanup(func() { require.NoError(t, store.Close()) })
					store.db.SetMaxOpenConns(1)

					healthy, err := tt.lookup(store, t.Context(), "scan00001")
					require.NoError(t, err)
					require.Equal(t, tt.want, healthy, "preserve ordering, every field and SQL NULL values")

					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					calls, successfulScans := 0, 0
					var scanErr error
					got, err := tt.withScan(store, ctx, "scan00001", func(rows *sql.Rows, dest ...any) error {
						calls++
						if calls == cancelAt {
							require.Equal(t, 1, store.db.Stats().InUse)
							// Next has returned a real SQLite row. Cancellation can
							// close it before Scan acquires its separate rows lock.
							// Wait for database/sql's cancellation goroutine, not a
							// guessed delay or an explicit test-side Rows.Close.
							cancel()
							synctest.Wait()
							require.Equal(t, 0, store.db.Stats().InUse, "cancellation releases the sole connection")
							require.ErrorIs(t, rows.Err(), context.Canceled)
						}
						actualErr := rows.Scan(dest...)
						if calls == cancelAt {
							scanErr = actualErr
							require.ErrorIs(t, actualErr, context.Canceled, "the real Scan must supply the failure")
						} else {
							require.NoError(t, actualErr)
							successfulScans++
						}
						return actualErr
					})
					require.Equal(t, cancelAt, calls, "stop at the failing scan")
					require.Equal(t, cancelAt-1, successfulScans)
					require.Nil(t, got, "discard all earlier rows, not a partial or empty slice")
					require.ErrorIs(t, err, context.Canceled)
					require.ErrorIs(t, err, scanErr)
					require.EqualError(t, err, fmt.Sprintf("scan %s for %q: context canceled", tt.name, "scan00001"))
					require.Equal(t, 0, store.db.Stats().InUse)

					// The same store and sole connection remain usable with a
					// fresh context; canceled rows must not poison a later lookup.
					recovered, err := tt.lookup(store, t.Context(), "scan00001")
					require.NoError(t, err)
					require.Equal(t, tt.want, recovered)
					missing, err := tt.lookup(store, t.Context(), "missing00001")
					require.NoError(t, err)
					require.Nil(t, missing)
					require.Equal(t, 0, store.db.Stats().InUse)
				})
			})
		}
	}
}

func TestMarkerCandidatesRejectInvalidPinnedSeries(t *testing.T) {
	for _, series := range []string{"", "-", "_", ".", "9", "123", "!", "r!ct", "1rct", "rct1", "t29", "r ct"} {
		for _, separator := range []string{"-", "_", "."} {
			for _, tail := range []string{"123-H", "123-HD", "123-AI", "123-Z-HD", "123-E-H"} {
				input := series + separator + tail
				assert.Empty(t, ContentIDCandidatesWithMarker(input), input)
			}
		}
	}
	for _, input := range []string{" -123-HD ", "\t-123-HD\u00a0", "--123-HD", "_-123-HD"} {
		assert.Empty(t, ContentIDCandidatesWithMarker(input), input)
	}
	for _, series := range []string{"rct", "t", "t28"} {
		for _, sep := range []string{"-", "_", ".", "\t", "\u00a0"} {
			require.NotEmpty(t, ContentIDCandidatesWithMarker(series+sep+"123-HD"))
		}
	}
}

func TestMarkerCandidatesRespectPrefixedTSeriesBoundary(t *testing.T) {
	for _, marker := range []string{"h", "hd", "ai", "zhd", "eh"} {
		for _, number := range []string{"123", "00123", "123456", "000123"} {
			for _, prefix := range []string{"9", "1"} {
				input := prefix + "t28" + number + marker
				got := ContentIDCandidatesWithMarker(input)
				require.NotEmpty(t, got, input)
				assert.Equal(t, input, got[0])
				if number == "123456" {
					assert.Contains(t, got, "1t28123456"+marker)
					assert.NotContains(t, got, "55t28123456"+marker)
					continue
				}
				assert.Contains(t, got, "9t2800123"+marker)
				assert.Contains(t, got, "1t2800123"+marker)
				assert.Contains(t, got, "t2800123"+marker)
				for _, candidate := range got {
					for _, foreign := range []string{"55t", "874t", "1038t"} {
						assert.False(t, strings.HasPrefix(candidate, foreign), input+" -> "+candidate)
					}
				}
			}
		}
		for _, prefix := range []string{"55", "874", "1038"} {
			input := prefix + "t28123" + marker
			got := ContentIDCandidatesWithMarker(input)
			require.NotEmpty(t, got)
			assert.Equal(t, input, got[0])
			assert.Contains(t, got, "55t28123"+marker)
			assert.NotContains(t, got, "9t2800123"+marker)
		}
		for _, prefix := range []string{"2", "118", "9999", "0"} {
			input := prefix + "t2800123" + marker
			assert.Equal(t, []string{input}, ContentIDCandidatesWithMarker(input))
		}
		for _, prefix := range []string{"9", "1", "55", "874", "1038", "118"} {
			input := prefix + "t28" + strings.Repeat("9", 40) + marker
			assert.Equal(t, []string{input}, ContentIDCandidatesWithMarker(input))
		}
		input := "n_1137t28123" + marker
		assert.Equal(t, []string{input}, ContentIDCandidatesWithMarker(input))
	}
	got := ContentIDCandidatesWithMarker("T-28123-HD")
	assert.Contains(t, got, "55t28123h")
	assert.NotContains(t, got, "9t2800123h")
	// The legacy marker-free API has no new T28 reinterpretation.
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
	result, err := Import(context.Background(), strings.NewReader(fixture), path, ImportOptions{SourceURL: "https://example.invalid/dump.sql", RequireAllRows: true})
	require.NoError(t, err)
	require.EqualValues(t, len(rows), result.Rows)
	store, err := ValidateSidecar(context.Background(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	return store
}

func TestContentIDCasing_SameDVDRequiresExactRawIdentity(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		t.Run(fmt.Sprintf("reverse_%t", reverse), func(t *testing.T) {
			store := casingStore(t, []string{"abc001\tABC-001\t2026-01-01\tdigital", "AbC001\tABC-001\t2026-02-02\tmono"}, reverse)
			ctx := context.Background()
			for _, input := range []string{"ABC-001", "ABC001", "ABC-00001"} {
				id, err := store.LookupByDVDID(ctx, input)
				require.ErrorIs(t, err, models.ErrDumpMiss, input)
				assert.Empty(t, id)
				movie, err := store.LookupMovie(ctx, input)
				require.ErrorIs(t, err, models.ErrDumpMiss, input)
				assert.Nil(t, movie)
				matches, err := store.MatchByDisplayID(ctx, input)
				require.ErrorIs(t, err, models.ErrDumpMiss, input)
				assert.Empty(t, matches)
			}
			for _, raw := range []string{"abc001", "AbC001"} {
				id, err := store.LookupByDVDID(ctx, raw)
				require.NoError(t, err)
				assert.Equal(t, raw, id)
				movie, err := store.LookupMovie(ctx, raw)
				require.NoError(t, err)
				assert.Equal(t, raw, movie.ContentID)
			}
		})
	}
}

func TestContentIDCasing_UniqueGeneratedAliasReturnsRawID(t *testing.T) {
	store := casingStore(t, []string{"LuLu00441\t\\N\t2026-01-01\tdigital"}, false)
	matches, err := store.MatchByDisplayID(context.Background(), "LULU-441")
	require.NoError(t, err)
	assert.Equal(t, []models.DumpMatch{{ContentID: "LuLu00441", ReleaseDate: "2026-01-01", ServiceCode: "digital"}}, matches)
	_, err = store.LookupByContentID(context.Background(), "lulu00441")
	require.ErrorIs(t, err, models.ErrDumpNoDVDID)
	_, err = store.LookupMovie(context.Background(), "LuLu00441")
	require.ErrorIs(t, err, models.ErrDumpMiss, "an exact null-DVD row is still only candidate evidence")
}

// Each connection fails the selected query, allowing later-phase errors to
// prove they propagate instead of becoming misses or falling back to another ID.
type casingFaultDriver struct {
	failAt  int
	queries *int
}
type casingFaultConn struct{ casingFaultDriver }

func (d *casingFaultDriver) Open(string) (driver.Conn, error) { return &casingFaultConn{*d}, nil }
func (*casingFaultConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unused prepare")
}
func (*casingFaultConn) Close() error              { return nil }
func (*casingFaultConn) Begin() (driver.Tx, error) { return nil, errors.New("unused transaction") }
func (c *casingFaultConn) QueryContext(_ context.Context, _ string, _ []driver.NamedValue) (driver.Rows, error) {
	*c.queries++
	if *c.queries == c.failAt {
		return nil, errors.New("synthetic casing query failure")
	}
	return &faultyRows{mode: "empty"}, nil
}
func casingFaultStore(t *testing.T, failAt int) *Store {
	t.Helper()
	queries := 0
	name := fmt.Sprintf("casing-%s-%d", strings.ReplaceAll(t.Name(), "/", "-"), failAt)
	sql.Register(name, &casingFaultDriver{failAt: failAt, queries: &queries})
	db, err := sql.Open(name, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return &Store{db: db}
}
func TestContentIDLookupFaults(t *testing.T) {
	for _, failAt := range []int{1, 2} {
		t.Run(fmt.Sprintf("direct/%d", failAt), func(t *testing.T) {
			_, err := casingFaultStore(t, failAt).LookupByContentID(context.Background(), "MiXeD")
			require.ErrorContains(t, err, "synthetic casing query failure")
		})
		t.Run(fmt.Sprintf("movie/%d", failAt), func(t *testing.T) {
			_, err := casingFaultStore(t, failAt).LookupMovie(context.Background(), "IPX-535")
			require.ErrorContains(t, err, "synthetic casing query failure")
		})
	}
	for _, tc := range []struct {
		name, id string
		failAt   int
	}{{"literal", "-", 1}, {"folded", "-", 2}, {"candidate", "-", 3}, {"dvd", "IPX-535", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := casingFaultStore(t, tc.failAt).MatchByDisplayID(context.Background(), tc.id)
			require.ErrorContains(t, err, "synthetic casing query failure")
		})
	}
	for _, mode := range []string{"badcols", "failingErr"} {
		t.Run(mode, func(t *testing.T) {
			s := newFaultyStore(t, mode)
			defer s.Close()
			_, err := s.queryContentIDsSQL(context.Background(), []string{"Mixed"}, true)
			require.Error(t, err)
		})
	}
}
func TestContentIDLookupHelpers(t *testing.T) {
	assert.Equal(t, "abc-ß-İ-K-01", foldContentID("AbC-ß-İ-K-01"))
	assert.True(t, ContentIDsEqualFold("AbC001", "abc001"))
	assert.False(t, ContentIDsEqualFold("K001", "k001"), "alias equality is ASCII-only")
	var s *Store
	rows, err := s.queryContentIDs(context.Background(), nil, true)
	require.NoError(t, err)
	assert.Nil(t, rows)
	row, ok := selectContentID([]dumpDVDRow{{contentID: "AbC"}, {contentID: "abc"}}, "AbC", true)
	assert.True(t, ok)
	assert.Equal(t, "AbC", row.contentID)
	_, ok = selectContentID([]dumpDVDRow{{contentID: "AbC"}, {contentID: "abc"}}, "ABC", true)
	assert.False(t, ok)
}

func TestDumpRowIsNull(t *testing.T) {
	err := ParseDump(strings.NewReader("COPY public.test (a,b) FROM stdin;\n\\N\t\\\\N\n\\.\n"), func(row DumpRow) error {
		if !row.IsNull(0) || row.IsNull(1) || row.IsNull(-1) || row.IsNull(2) || row.Values[1] != `\N` {
			t.Fatalf("NULL distinction: %+v", row)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The 2026-10-20 upstream dump declares PRIMARY KEY (content_id, service_code).
// Public source: https://r18dotdev.s3.eu-west-1.wasabisys.com/dumps/r18dotdev_dump_2026-10-20.sql.gz
// These synthetic rows preserve that identity shape, not source titles.
func TestServiceVariants_PreserveAllRowsWithoutSelectingMetadata(t *testing.T) {
	for _, reverse := range []bool{false, true} {
		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("reverse=%t/strict=%t", reverse, strict), func(t *testing.T) {
				rows := []string{"variant00001\tFIRST-001\tdigital\tFirst", "variant00001\tSECOND-001\trental\tSecond", "variant00002\tSAFE-002\tdigital\tSafe"}
				if reverse {
					rows[0], rows[1] = rows[1], rows[0]
				}
				dump := "COPY public.derived_video (content_id, dvd_id, service_code, title_en) FROM stdin;\n" + strings.Join(rows, "\n") + "\n\\.\n" +
					"COPY public.derived_actress (id, name_romaji) FROM stdin;\n1\tShared\n\\.\n" +
					"COPY public.derived_video_actress (content_id, actress_id) FROM stdin;\nvariant00001\t1\n\\.\n"
				path := filepath.Join(t.TempDir(), "variants.db")
				result, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{SourceURL: "https://example.invalid/dump", RequireAllRows: strict})
				require.NoError(t, err)
				require.EqualValues(t, 3, result.Rows)
				store, err := ValidateSidecar(context.Background(), path)
				require.NoError(t, err)
				defer store.Close()
				for _, id := range []string{"variant00001", "VARIANT00001", "FIRST-001", "SECOND-001"} {
					_, err := store.LookupMovie(context.Background(), id)
					require.ErrorIs(t, err, models.ErrDumpMiss, id)
					_, err = store.MatchByDisplayID(context.Background(), id)
					require.ErrorIs(t, err, models.ErrDumpMiss, id)
					_, err = store.LookupByDVDID(context.Background(), id)
					require.ErrorIs(t, err, models.ErrDumpMiss, id)
				}
				_, err = store.LookupByContentID(context.Background(), "variant00001")
				require.ErrorIs(t, err, models.ErrDumpMiss)
				movie, err := store.LookupMovie(context.Background(), "SAFE-002")
				require.NoError(t, err)
				require.Equal(t, "Safe", movie.TitleEn)
			})
		}
	}
}

func TestServiceVariants_StrictCompositeDuplicatesPreserveOldDump(t *testing.T) {
	for _, service := range []string{"digital", `\N`, ""} {
		for _, tail := range []string{"FIRST-001", "SECOND-002"} {
			dump := "COPY public.derived_video (content_id, dvd_id, service_code) FROM stdin;\n" +
				"repeat00001\tFIRST-001\t" + service + "\nrepeat00001\t" + tail + "\t" + service + "\n\\.\n"
			assertConstraintImportPreservesDump(t, dump, derivedVideoTable)
		}
	}
}

type cancelOnNthErrCheckContext struct {
	context.Context
	cancelAt int32
	checks   atomic.Int32
	err      error
	done     chan struct{}
}

func (c *cancelOnNthErrCheckContext) Done() <-chan struct{} {
	if c.checks.Add(1) >= c.cancelAt {
		select {
		case <-c.done:
		default:
			close(c.done)
		}
	}
	return c.done
}

func (c *cancelOnNthErrCheckContext) Err() error {
	if c.checks.Load() >= c.cancelAt {
		return c.err
	}
	return nil
}

func (c *cancelOnNthErrCheckContext) Deadline() (time.Time, bool) { return time.Time{}, false }

func TestBatch6_LookupMoviePropagatesContextErrorsOnJoinQueries(t *testing.T) {
	path := importFullDump(t)
	store, err := Open(path)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()

	for _, tc := range []struct {
		name string
		err  error
	}{
		{"context.Canceled", context.Canceled},
		{"context.DeadlineExceeded", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			propagated := false
			for n := int32(2); n <= 20; n++ {
				ctx := &cancelOnNthErrCheckContext{
					Context:  context.Background(),
					cancelAt: n,
					err:      tc.err,
					done:     make(chan struct{}),
				}
				m, lookupErr := store.LookupMovie(ctx, "ABW-013")
				if lookupErr != nil {
					assert.Nil(t, m)
					assert.ErrorIs(t, lookupErr, tc.err)
					propagated = true
					break
				}
			}
			require.True(t, propagated)
		})
	}
}
