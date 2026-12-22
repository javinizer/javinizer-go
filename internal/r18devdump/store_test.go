package r18devdump

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var stubDriverSeq atomic.Uint64

type stubSQLDriver struct {
	query func(context.Context, string) (driver.Rows, error)
}

func (d stubSQLDriver) Open(string) (driver.Conn, error) { return stubSQLConn(d), nil }

type stubSQLConn struct {
	query func(context.Context, string) (driver.Rows, error)
}

func (stubSQLConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused prepare") }
func (stubSQLConn) Close() error                        { return nil }
func (stubSQLConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused tx") }
func (c stubSQLConn) QueryContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	return c.query(ctx, q)
}

type stubSQLRows struct {
	cols   []string
	rows   [][]driver.Value
	idx    int
	eofErr error
}

func (r *stubSQLRows) Columns() []string { return r.cols }
func (r *stubSQLRows) Close() error      { return nil }
func (r *stubSQLRows) Next(dest []driver.Value) error {
	if r.idx < len(r.rows) {
		copy(dest, r.rows[r.idx])
		r.idx++
		return nil
	}
	if r.eofErr != nil {
		return r.eofErr
	}
	return io.EOF
}

func openStubDB(t *testing.T, query func(context.Context, string) (driver.Rows, error)) *sql.DB {
	t.Helper()
	name := fmt.Sprintf("stub-sql-%d", stubDriverSeq.Add(1))
	sql.Register(name, stubSQLDriver{query: query})
	db, err := sql.Open(name, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedDump(t *testing.T, rows string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n" + rows + "\n\\.\n"
	res, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{
		SourceURL: "https://example.com/dumps/r18dotdev_dump_2026-04-28.sql.gz", SourceDate: "2026-04-28",
	})
	require.NoError(t, err)
	assert.Equal(t, path, res.Path)
	return path
}

func seedDumpFullCols(t *testing.T, rows string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id, release_date, service_code) FROM stdin;\n" + rows + "\n\\.\n"
	_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{SourceDate: "2026-04-28"})
	require.NoError(t, err)
	return path
}

func openDump(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func assertNoTmpFiles(t *testing.T, path string) {
	t.Helper()
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		assert.NoFileExists(t, path+suffix)
	}
}

func TestNilStoreAndSqliteTableName(t *testing.T) {
	var s *Store
	ctx := context.Background()
	_, err := s.LookupByDVDID(ctx, "IPX-535")
	assert.ErrorIs(t, err, models.ErrDumpMiss)
	_, err = s.LookupByContentID(ctx, "x")
	assert.ErrorIs(t, err, models.ErrDumpMiss)
	_, err = s.LookupMovie(ctx, "IPX-535")
	assert.ErrorIs(t, err, models.ErrDumpMiss)
	_, err = s.MatchByDisplayID(ctx, "IPX-535")
	assert.ErrorIs(t, err, models.ErrDumpMiss)
	_, err = s.Stats(ctx)
	assert.Error(t, err)
	assert.NoError(t, s.Close())

	assert.Equal(t, "unknown_table", sqliteTableName("unknown_table"))
	assert.Equal(t, "makers", sqliteTableName("makers"))
	assert.Equal(t, "video_actresses", sqliteTableName("derived_video_actress"))
}

func TestImport_ConcurrentReadWhileImporting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX inode semantics only")
	}
	path := seedDump(t, "118ipx00535\tIPX-535")
	reader := openDump(t, path)
	ctx := context.Background()
	cid, err := reader.LookupByDVDID(ctx, "IPX-535")
	require.NoError(t, err)
	assert.Equal(t, "118ipx00535", cid)

	_, err = Import(ctx, strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118abw00013\tABW-013\n\\.\n"), path, ImportOptions{})
	require.NoError(t, err)
	cid, err = reader.LookupByDVDID(ctx, "IPX-535")
	require.NoError(t, err)
	assert.Equal(t, "118ipx00535", cid)
	_, err = reader.LookupByDVDID(ctx, "ABW-013")
	assert.ErrorIs(t, err, models.ErrDumpMiss)

	cid, err = openDump(t, path).LookupByDVDID(ctx, "ABW-013")
	require.NoError(t, err)
	assert.Equal(t, "118abw00013", cid)
}

func TestLookupMovieByContentID(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "dump.db")
	fixture := strings.NewReplacer("118abw00013", mixedCaseContentID, "118abw013", mixedCaseContentID, "ABW-013", `\N`).Replace(fullDump)
	_, err := Import(ctx, strings.NewReader(fixture), path, ImportOptions{})
	require.NoError(t, err)
	alterFixture(t, path, `INSERT INTO videos (content_id, dvd_id, service_code) VALUES ('duplicate', 'ABC-001', 'digital'), ('duplicate', NULL, 'dvd'), ('unique', 'ABC-002', 'dvd')`)
	store := openDump(t, path)

	movie, err := store.LookupMovieByContentID(ctx, mixedCaseContentID)
	require.NoError(t, err)
	assert.Equal(t, mixedCaseContentID, movie.ContentID)
	assert.Empty(t, movie.DVDID)
	assert.Equal(t, "You Can't Make A Sound", movie.TitleEn)
	assert.Equal(t, "Prestige", movie.Maker.NameEn)
	assert.Len(t, movie.Actresses, 1)
	assert.Len(t, movie.Categories, 2)
	assert.Contains(t, movie.TrailerURL, mixedCaseContentID)
	_, err = store.LookupMovie(ctx, mixedCaseContentID)
	require.ErrorIs(t, err, models.ErrDumpMiss)

	movie, err = store.LookupMovieByContentID(ctx, "unique")
	require.NoError(t, err)
	assert.Equal(t, "ABC-002", movie.DVDID)
	for _, id := range []string{"", "missing", "duplicate", "ABC-002", strings.ToLower(mixedCaseContentID), " " + mixedCaseContentID} {
		m, err := store.LookupMovieByContentID(ctx, id)
		require.ErrorIs(t, err, models.ErrDumpMiss, id)
		require.Nil(t, m)
	}
	_, err = (*Store)(nil).LookupMovieByContentID(ctx, mixedCaseContentID)
	require.ErrorIs(t, err, models.ErrDumpMiss)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = store.LookupMovieByContentID(canceled, mixedCaseContentID)
	require.ErrorIs(t, err, context.Canceled)
}

func TestLookup_ErrorsAndDegradation(t *testing.T) {
	ctx := context.Background()

	path := seedDump(t, "118ipx00535\tIPX-535")
	alterFixture(t, path, "DROP TABLE videos")
	s := openDump(t, path)
	for _, err := range []error{
		func() error { _, e := s.LookupByDVDID(ctx, "IPX-535"); return e }(),
		func() error { _, e := s.LookupByContentID(ctx, "118ipx00535"); return e }(),
		func() error { _, e := s.LookupMovie(ctx, "IPX-535"); return e }(),
		func() error { _, e := s.LookupMovieByContentID(ctx, "118ipx00535"); return e }(),
	} {
		require.Error(t, err)
		assert.NotErrorIs(t, err, models.ErrDumpMiss)
	}
	_, err := s.Stats(ctx)
	assert.Error(t, err)

	s2 := openDump(t, seedDump(t, "118ipx00535\tIPX-535"))
	for _, id := range []string{"---", "-", "   ", "!@#"} {
		_, err = s2.LookupByDVDID(ctx, id)
		assert.ErrorIs(t, err, models.ErrDumpMiss)
		_, err = s2.LookupMovie(ctx, id)
		assert.ErrorIs(t, err, models.ErrDumpMiss)
	}

	for _, tc := range []struct {
		name  string
		stmts []string
		check func(*testing.T, *models.DumpMovie)
	}{
		{"drop actresses", []string{"DROP TABLE actresses"}, func(t *testing.T, m *models.DumpMovie) { assert.Empty(t, m.Actresses) }},
		{"drop entities+trailers", []string{"DROP TABLE makers", "DROP TABLE labels", "DROP TABLE series", "DROP TABLE directors", "DROP TABLE video_directors", "DROP TABLE trailers"}, func(t *testing.T, m *models.DumpMovie) {
			assert.Nil(t, m.Maker)
			assert.Nil(t, m.Label)
			assert.Nil(t, m.Series)
			assert.Nil(t, m.Director)
			assert.Empty(t, m.TrailerURL)
		}},
		{"drop directors", []string{"DROP TABLE directors"}, func(t *testing.T, m *models.DumpMovie) { assert.Nil(t, m.Director) }},
		{"delete entities", []string{"DELETE FROM makers", "DELETE FROM labels", "DELETE FROM series"}, func(t *testing.T, m *models.DumpMovie) {
			assert.Nil(t, m.Maker)
			assert.Nil(t, m.Label)
			assert.Nil(t, m.Series)
		}},
		{"delete directors", []string{"DELETE FROM directors"}, func(t *testing.T, m *models.DumpMovie) { assert.Nil(t, m.Director) }},
		{"drop categories", []string{"DROP TABLE categories"}, func(t *testing.T, m *models.DumpMovie) { assert.Empty(t, m.Categories) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := importFullDump(t)
			alterFixture(t, p, tc.stmts...)
			m, err := openDump(t, p).LookupMovie(ctx, "ABW-013")
			require.NoError(t, err)
			require.Equal(t, "118abw00013", m.ContentID)
			tc.check(t, m)
		})
	}

	pMeta := seedDump(t, "118ipx00535\tIPX-535")
	alterFixture(t, pMeta, "DROP TABLE dump_meta")
	_, err = openDump(t, pMeta).Stats(ctx)
	assert.Error(t, err)
}

type cancelingReader struct {
	data     string
	cancel   context.CancelFunc
	canceled bool
}

func (r *cancelingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	if !r.canceled && strings.Contains(r.data, "FROM stdin;") {
		if idx := strings.Index(r.data, "\n"); idx >= 0 {
			n := copy(p, r.data[:idx+1])
			r.data = r.data[idx+1:]
			r.cancel()
			r.canceled = true
			return n, nil
		}
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

type cancelOnEOFReader struct {
	data     string
	cancel   context.CancelFunc
	canceled bool
}

func (r *cancelOnEOFReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		if !r.canceled {
			r.cancel()
			r.canceled = true
		}
		return 0, io.EOF
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestImport_PathAndSwapEdgeCases(t *testing.T) {
	_, err := Import(context.Background(), strings.NewReader(""), "", ImportOptions{})
	require.ErrorContains(t, err, "path is empty")

	blocker := filepath.Join(t.TempDir(), "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	_, err = Import(context.Background(), strings.NewReader(""), filepath.Join(blocker, "sub", "db"), ImportOptions{})
	require.ErrorContains(t, err, "create dump dir")

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Import(ctx, strings.NewReader(oneRowDump), filepath.Join(t.TempDir(), "c.db"), ImportOptions{})
	require.Error(t, err)

	ctx2, cancel2 := context.WithCancel(context.Background())
	_, err = Import(ctx2, &cancelOnEOFReader{data: oneRowDump, cancel: cancel2}, filepath.Join(t.TempDir(), "f.db"), ImportOptions{})
	require.ErrorContains(t, err, "insert rows")

	var sb strings.Builder
	sb.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := range importBatchSize {
		fmt.Fprintf(&sb, "118ipx%05d\tIPX-%d\n", i, i)
	}
	sb.WriteString("\\.\n")
	ctx3, cancel3 := context.WithCancel(context.Background())
	_, err = Import(ctx3, &cancelOnEOFReader{data: sb.String(), cancel: cancel3}, filepath.Join(t.TempDir(), "m.db"), ImportOptions{})
	require.ErrorContains(t, err, "write dump_meta")

	dirPath := filepath.Join(t.TempDir(), "sub", "r18dev_dump.db")
	require.NoError(t, os.MkdirAll(dirPath, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirPath, "blocker"), []byte("x"), 0o600))
	_, err = Import(context.Background(), strings.NewReader(oneRowDump), dirPath, ImportOptions{})
	require.ErrorIs(t, err, ErrDumpSwap)
	assert.ErrorContains(t, err, "rename tmp db")

	okPath := filepath.Join(t.TempDir(), "ok.db")
	beforeCalled, afterCalled := false, false
	_, err = Import(context.Background(), strings.NewReader(oneRowDump), okPath, ImportOptions{
		BeforeSwap: func() error { beforeCalled = true; _, e := os.Stat(okPath + ".tmp"); return e },
		AfterSwap:  func() { afterCalled = true },
	})
	require.NoError(t, err)
	assert.True(t, beforeCalled && afterCalled)
	assert.FileExists(t, okPath)

	want := errors.New("swap blocked")
	errPath := filepath.Join(t.TempDir(), "err.db")
	_, err = Import(context.Background(), strings.NewReader(oneRowDump), errPath, ImportOptions{BeforeSwap: func() error { return want }})
	require.ErrorIs(t, err, want)
	assert.ErrorContains(t, err, "prepare dump swap")
	assert.NoFileExists(t, errPath+".tmp")
}

func TestRowsErr_CategoriesAndLoadMeta(t *testing.T) {
	s1 := &Store{db: openStubDB(t, func(_ context.Context, q string) (driver.Rows, error) {
		if strings.Contains(q, "video_categories") {
			return &stubSQLRows{cols: []string{"name_en", "name_ja"}, rows: [][]driver.Value{{"A", "B"}}, eofErr: errors.New("cat iter err")}, nil
		}
		return &stubSQLRows{cols: []string{"key", "value"}, rows: [][]driver.Value{{"source_url", "u"}}, eofErr: errors.New("meta iter err")}, nil
	})}
	_, err := s1.lookupCategories(context.Background(), "118ipx00535")
	require.ErrorContains(t, err, "cat iter err")
	_, err = s1.loadMeta(context.Background())
	require.ErrorContains(t, err, "meta iter err")

	s2 := &Store{db: openStubDB(t, func(context.Context, string) (driver.Rows, error) {
		return &stubSQLRows{cols: []string{"key"}, rows: [][]driver.Value{{"source_url"}}}, nil
	})}
	_, err = s2.loadMeta(context.Background())
	require.ErrorContains(t, err, "scan dump_meta")
}

type openProbeConnector struct {
	conn  *openProbeConn
	probe func(context.Context) error
	calls atomic.Int64
}

func (c *openProbeConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.calls.Add(1)
	if c.probe != nil {
		if err := c.probe(ctx); err != nil {
			return nil, err
		}
	}
	return c.conn, nil
}
func (c *openProbeConnector) Driver() driver.Driver          { return c }
func (*openProbeConnector) Open(string) (driver.Conn, error) { return nil, errors.New("unexpected") }

type openProbeConn struct {
	probe  func(context.Context) error
	pings  atomic.Int64
	closes atomic.Int64
}

func (c *openProbeConn) Ping(ctx context.Context) error {
	c.pings.Add(1)
	if c.probe != nil {
		return c.probe(ctx)
	}
	return ctx.Err()
}
func (c *openProbeConn) Close() error                      { c.closes.Add(1); return nil }
func (*openProbeConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected") }
func (*openProbeConn) Begin() (driver.Tx, error)           { return nil, errors.New("unexpected") }

func TestOpenContext_ReadinessAndOpenFailure(t *testing.T) {
	for _, phase := range []string{"connect", "ping"} {
		ctx, cancel := context.WithCancel(context.Background())
		entered, release := make(chan context.Context, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		conn := &openProbeConn{}
		connector := &openProbeConnector{conn: conn}
		wait := func(got context.Context) error {
			entered <- got
			select {
			case <-got.Done():
				return got.Err()
			case <-release:
				return errors.New("released")
			case <-time.After(5 * time.Second):
				return errors.New("timeout")
			}
		}
		if phase == "connect" {
			connector.probe = wait
		} else {
			conn.probe = wait
		}
		db := sql.OpenDB(connector)
		result := make(chan error, 1)
		go func() {
			store, err := openContextWithOpenDB(ctx, "synthetic.db", func(_, _ string) (*sql.DB, error) { return db, nil })
			if store != nil {
				_ = store.Close()
			}
			result <- err
		}()
		select {
		case got := <-entered:
			require.Equal(t, ctx, got)
		case <-time.After(5 * time.Second):
			t.Fatal("probe did not start")
		}
		cancel()
		select {
		case err := <-result:
			require.ErrorIs(t, err, context.Canceled)
			require.ErrorContains(t, err, "ping dump db")
		case <-time.After(5 * time.Second):
			t.Fatal("cancellation did not join probe")
		}
		unblock()
		require.ErrorContains(t, db.PingContext(context.Background()), "database is closed")
		require.EqualValues(t, 1, connector.calls.Load())
		if phase == "ping" {
			require.EqualValues(t, 1, conn.pings.Load())
			require.EqualValues(t, 1, conn.closes.Load())
		} else {
			require.Zero(t, conn.pings.Load())
			require.Zero(t, conn.closes.Load())
		}
	}

	failure := errors.New("synthetic open failure")
	store, err := openContextWithOpenDB(context.Background(), "synthetic.db", func(drv, dsn string) (*sql.DB, error) {
		require.Equal(t, "sqlite3", drv)
		require.Equal(t, "file:synthetic.db?mode=ro&_busy_timeout=5000", dsn)
		return nil, failure
	})
	require.Nil(t, store)
	require.ErrorIs(t, err, failure)
	require.ErrorContains(t, err, "open dump db")
}

func TestStoreMarkerOwnershipAndPadding(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct{ query, cid, dvd string }{
		{"t28123h", "9t28123h", "T28-123-HD"},
		{"t2800123h", "9t28123h", "T-28123-HD"},
		{"55t28123h", "874t28123h", "T-28123-HD"},
	} {
		require.Contains(t, ContentIDCandidatesWithMarker(tc.query), tc.cid)
		matches, err := openDump(t, seedDump(t, tc.cid+"\t"+tc.dvd)).MatchByDisplayID(ctx, tc.query)
		require.ErrorIs(t, err, models.ErrDumpMiss)
		require.Empty(t, matches)
	}
	for _, cid := range []string{"55t28123h", "h_003t28123hd"} {
		matches, err := openDump(t, seedDump(t, cid+"\tT-28123-HD")).MatchByDisplayID(ctx, cid)
		require.NoError(t, err)
		require.Equal(t, cid, matches[0].ContentID)
	}
	for _, tc := range []struct{ query, cid, dvd string }{
		{"1rct156h", "1rct00156h", "RCT-156-HD"},
		{"9t28123h", "9t2800123h", "T28-123-HD"},
		{"1t28123h", "1t2800123h", "T28-123-HD"},
		{"h_003t28123h", "h_003t2800123h", "T28-123-HD"},
	} {
		require.True(t, dumpRawMarkerEqual(tc.cid, tc.query))
		if !strings.HasPrefix(tc.query, "h_") {
			matches, err := openDump(t, seedDump(t, tc.cid+"\t"+tc.dvd)).MatchByDisplayID(ctx, tc.query)
			require.NoError(t, err)
			require.Equal(t, tc.cid, matches[0].ContentID)
		}
	}
	for _, pair := range [][2]string{
		{"1rct156h", "2rct00156h"}, {"1rct156h", "1rct00157h"}, {"1rct156h", "1rct00156hd"},
		{"1rct156h", "1rct00156eh"}, {"1rct156eh", "1rct00156zh"}, {"h_003rct156h", "n_003rct00156h"},
		{"55t28123h", "55t2800123h"}, {"t28123h", "t2800123h"}, {"9t28123h", "1t2800123h"}, {"1rct156h", "garbage"},
	} {
		require.False(t, dumpRawMarkerEqual(pair[0], pair[1]) || dumpRawMarkerEqual(pair[1], pair[0]))
	}
	require.True(t, dumpRawMarkerEqual(" 55t28123h ", "55T28123H"))
	require.True(t, dumpRawMarkerEqual("h_003rct156h", "h_003rct00156h"))
}

const matchFixture = "118ipx00535\tIPX-535\t2019-01-01\tdigital\nlulu00441\t\\N\t2026-07-03\tdigital\nlulu441\t\\N\t2026-07-07\tmono"

func TestMatchByDisplayID_DatabaseFailuresAndLookups(t *testing.T) {
	for _, tc := range []struct {
		query, install, restore, stage, cause string
		wantIDs                               []string
	}{
		{
			"IPX-535",
			`ALTER TABLE videos RENAME COLUMN dvd_id_norm TO fixture_dvd_id_norm`,
			`ALTER TABLE videos RENAME COLUMN fixture_dvd_id_norm TO dvd_id_norm`,
			"dump dvd_id lookup failed for", "no such column: dvd_id_norm", []string{"118ipx00535"},
		},
		{
			"LULU-441",
			`ALTER TABLE videos RENAME TO match_fixture_videos; CREATE VIEW videos AS SELECT content_id, dvd_id, dvd_id_norm, CASE WHEN content_id = 'lulu00441' THEN abs(-9223372036854775808) ELSE release_date END AS release_date, service_code FROM match_fixture_videos`,
			`DROP VIEW videos; ALTER TABLE match_fixture_videos RENAME TO videos`,
			`dump candidate lookup failed for "LULU-441": dump content_id lookup failed:`, "integer overflow", []string{"lulu00441", "lulu441"},
		},
	} {
		path := seedDumpFullCols(t, matchFixture)
		hs := openDump(t, path)
		healthy, err := hs.MatchByDisplayID(t.Context(), tc.query)
		require.NoError(t, err)
		var ids []string
		for _, m := range healthy {
			ids = append(ids, m.ContentID)
		}
		require.Equal(t, tc.wantIDs, ids)
		require.NoError(t, hs.Close())

		alterFixture(t, path, tc.install)
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		store := openDump(t, path)
		matches, err := store.MatchByDisplayID(t.Context(), tc.query)
		require.Nil(t, matches)
		require.ErrorContains(t, err, tc.stage)
		require.ErrorContains(t, err, tc.cause)
		require.NotErrorIs(t, err, models.ErrDumpMiss)
		require.NotErrorIs(t, err, models.ErrDumpNoDVDID)
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, before, after)

		alterFixture(t, path, tc.restore)
		recovered, err := store.MatchByDisplayID(t.Context(), tc.query)
		require.NoError(t, err)
		require.Equal(t, healthy, recovered)
	}

	matches, err := openDump(t, seedDump(t, "55t28123zh\t\\N")).MatchByDisplayID(context.Background(), "T-28123-Z-HD")
	require.NoError(t, err)
	require.Len(t, matches, 1)
	assert.Equal(t, "55t28123zh", matches[0].ContentID)

	ms := openDump(t, seedDumpFullCols(t, matchFixture))
	_, err = ms.MatchByDisplayID(context.Background(), "NOPE-999")
	assert.ErrorIs(t, err, models.ErrDumpMiss)
	assert.NotErrorIs(t, err, models.ErrDumpNoDVDID)
	_, err = ms.MatchByDisplayID(context.Background(), "")
	assert.ErrorIs(t, err, models.ErrDumpMiss)
}

func newFaultyStore(t *testing.T, mode string) *Store {
	t.Helper()
	mk := func(badcols, failErr, withVariants bool) driver.Rows {
		if badcols {
			return &stubSQLRows{cols: []string{"content_id", "dvd_id"}, rows: [][]driver.Value{{"118ipx00535", "IPX-535"}}}
		}
		cols := []string{"content_id", "dvd_id", "release_date", "service_code"}
		row := []driver.Value{"118ipx00535", "IPX-535", "2013-03-01", "digital"}
		if withVariants {
			cols, row = append(cols, "variants"), append(row, int64(1))
		}
		var eofErr error
		if failErr {
			eofErr = errors.New("simulated iteration failure")
		}
		return &stubSQLRows{cols: cols, rows: [][]driver.Value{row}, eofErr: eofErr}
	}
	return &Store{path: ":faulty:", db: openStubDB(t, func(_ context.Context, q string) (driver.Rows, error) {
		if strings.Contains(q, "IN (") {
			return mk(mode == "badcols", mode == "failingErr", false), nil
		}
		if strings.Contains(q, "dvd_id_norm = ?") && (mode == "normBadcols" || mode == "normFailingErr") {
			return mk(mode == "normBadcols", mode == "normFailingErr", mode == "normFailingErr"), nil
		}
		return &stubSQLRows{cols: []string{"content_id", "dvd_id", "release_date", "service_code"}}, nil
	})}
}

func TestSelectDVDRow_FaultsAndPaddedRemasterLookup(t *testing.T) {
	_, err := newFaultyStore(t, "normBadcols").LookupByDVDID(context.Background(), "IPX-535")
	require.ErrorContains(t, err, "scan")
	_, err = newFaultyStore(t, "normFailingErr").LookupByDVDID(context.Background(), "IPX-535")
	require.ErrorContains(t, err, "simulated iteration failure")

	store := openDump(t, seedDump(t, "1rct00156h\tRCT-156-HD\ndv00818ai\tDV-818-AI\nabc00001h\tABC-001-HD\n9t28123h\tT28-123-HD\n5125abeauty00123h\tABEAUTY-123-HD"))
	for _, tc := range []struct{ query, cid string }{
		{"RCT-00156-HD", "1rct00156h"}, {"RCT.156.HD", "1rct00156h"}, {"RCT.00156.HD", "1rct00156h"},
		{"RCT_00156_HD", "1rct00156h"}, {"DV.00818.AI", "dv00818ai"}, {"RCT-00156H", "1rct00156h"},
		{"DV-00818AI", "dv00818ai"}, {"ABC-00001H", "abc00001h"}, {"T28-00123H", "9t28123h"},
		{"ABEAUTY.00123.HD", "5125abeauty00123h"}, {"ABEAUTY-123H", "5125abeauty00123h"},
	} {
		m, err := store.LookupMovie(context.Background(), tc.query)
		require.NoError(t, err, tc.query)
		assert.Equal(t, tc.cid, m.ContentID, tc.query)
	}
	assert.Contains(t, dumpNormKeys("ABC-00000-HD"), "ABC000HD")
	assert.Equal(t, []string{"RCT00156"}, dumpNormKeys("RCT-00156"))
	assert.Equal(t, []string{"RCT.00156"}, dumpNormKeys("RCT.00156"))
}
