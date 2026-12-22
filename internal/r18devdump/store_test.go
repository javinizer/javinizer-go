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

type stubSQL struct {
	query func(context.Context, string) (driver.Rows, error)
}

func (s stubSQL) Open(string) (driver.Conn, error)  { return s, nil }
func (stubSQL) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused prepare") }
func (stubSQL) Close() error                        { return nil }
func (stubSQL) Begin() (driver.Tx, error)           { return nil, errors.New("unused tx") }
func (s stubSQL) QueryContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	return s.query(ctx, q)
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
	sql.Register(name, stubSQL{query: query})
	db, err := sql.Open(name, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedDumpCols(t *testing.T, cols, rows, srcURL string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	res, err := Import(context.Background(), strings.NewReader(copyBlock("derived_video", cols, rows)), path, ImportOptions{SourceURL: srcURL, SourceDate: "2026-04-28"})
	require.NoError(t, err)
	assert.Equal(t, path, res.Path)
	return path
}

func seedDump(t *testing.T, rows string) string {
	return seedDumpCols(t, "content_id, dvd_id", rows, "https://example.com/dumps/r18dotdev_dump_2026-04-28.sql.gz")
}

func seedDumpFullCols(t *testing.T, rows string) string {
	return seedDumpCols(t, "content_id, dvd_id, release_date, service_code", rows, "")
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
	for _, s := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		assert.NoFileExists(t, path+s)
	}
}

func TestNilStoreAndSqliteTableName(t *testing.T) {
	var s *Store
	ctx := context.Background()
	for _, fn := range []func() error{
		func() error { _, e := s.LookupByDVDID(ctx, "IPX-535"); return e },
		func() error { _, e := s.LookupByContentID(ctx, "x"); return e },
		func() error { _, e := s.LookupMovie(ctx, "IPX-535"); return e },
		func() error { _, e := s.MatchByDisplayID(ctx, "IPX-535"); return e },
	} {
		assert.ErrorIs(t, fn(), models.ErrDumpMiss)
	}
	_, err := s.Stats(ctx)
	assert.Error(t, err)
	assert.NoError(t, s.Close())
	assert.Equal(t, [3]string{"unknown_table", "makers", "video_actresses"}, [3]string{sqliteTableName("unknown_table"), sqliteTableName("makers"), sqliteTableName("derived_video_actress")})
}

func TestImport_ConcurrentReadWhileImporting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX inode semantics only")
	}
	path := seedDump(t, "118ipx00535\tIPX-535")
	reader, ctx := openDump(t, path), context.Background()
	cid, err := reader.LookupByDVDID(ctx, "IPX-535")
	require.NoError(t, err)
	assert.Equal(t, "118ipx00535", cid)
	_, err = Import(ctx, strings.NewReader(copyBlock("derived_video", "content_id, dvd_id", "118abw00013\tABW-013")), path, ImportOptions{})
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
	ctx, path := t.Context(), filepath.Join(t.TempDir(), "dump.db")
	fixture := strings.NewReplacer("118abw00013", mixedCaseContentID, "118abw013", mixedCaseContentID, "ABW-013", `\N`).Replace(fullDump)
	_, err := Import(ctx, strings.NewReader(fixture), path, ImportOptions{})
	require.NoError(t, err)
	alterFixture(t, path, `INSERT INTO videos (content_id, dvd_id, service_code) VALUES ('duplicate', 'ABC-001', 'digital'), ('duplicate', NULL, 'dvd'), ('unique', 'ABC-002', 'dvd')`)
	store := openDump(t, path)
	movie, err := store.LookupMovieByContentID(ctx, mixedCaseContentID)
	require.NoError(t, err)
	assert.True(t, movie.ContentID == mixedCaseContentID && movie.DVDID == "" && movie.TitleEn == "You Can't Make A Sound" && movie.Maker.NameEn == "Prestige" && len(movie.Actresses) == 1 && len(movie.Categories) == 2 && strings.Contains(movie.TrailerURL, mixedCaseContentID))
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
	ctx, path := context.Background(), seedDump(t, "118ipx00535\tIPX-535")
	alterFixture(t, path, "DROP TABLE videos")
	s := openDump(t, path)
	for _, fn := range []func() error{
		func() error { _, e := s.LookupByDVDID(ctx, "IPX-535"); return e },
		func() error { _, e := s.LookupByContentID(ctx, "118ipx00535"); return e },
		func() error { _, e := s.LookupMovie(ctx, "IPX-535"); return e },
		func() error { _, e := s.LookupMovieByContentID(ctx, "118ipx00535"); return e },
	} {
		err := fn()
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
			assert.True(t, m.Maker == nil && m.Label == nil && m.Series == nil && m.Director == nil && m.TrailerURL == "")
		}},
		{"drop directors", []string{"DROP TABLE directors"}, func(t *testing.T, m *models.DumpMovie) { assert.Nil(t, m.Director) }},
		{"delete entities", []string{"DELETE FROM makers", "DELETE FROM labels", "DELETE FROM series"}, func(t *testing.T, m *models.DumpMovie) {
			assert.True(t, m.Maker == nil && m.Label == nil && m.Series == nil)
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
	data             string
	cancel           context.CancelFunc
	onEOF, triggered bool
}

func (r *cancelingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		if r.onEOF && !r.triggered {
			r.cancel()
			r.triggered = true
		}
		return 0, io.EOF
	}
	if !r.onEOF && !r.triggered && strings.Contains(r.data, "FROM stdin;") {
		if idx := strings.Index(r.data, "\n"); idx >= 0 {
			n := copy(p, r.data[:idx+1])
			r.data, r.triggered = r.data[idx+1:], true
			r.cancel()
			return n, nil
		}
	}
	n := copy(p, r.data)
	r.data = r.data[n:]
	return n, nil
}

func TestImport_PathAndSwapEdgeCases(t *testing.T) {
	tmp := t.TempDir()
	blocker := filepath.Join(tmp, "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
	dirPath := filepath.Join(tmp, "sub", "r18dev_dump.db")
	require.NoError(t, os.MkdirAll(dirPath, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirPath, "blocker"), []byte("x"), 0o600))
	var sb strings.Builder
	for i := range importBatchSize {
		fmt.Fprintf(&sb, "118ipx%05d\tIPX-%d\n", i, i)
	}
	fullBatch := copyBlock("derived_video", "content_id, dvd_id", strings.TrimSuffix(sb.String(), "\n"))
	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	swapErr := errors.New("swap blocked")
	errPath := filepath.Join(tmp, "err.db")

	for _, tc := range []struct {
		name, path, want string
		in               func(context.CancelFunc) io.Reader
		ctx              context.Context
		opts             ImportOptions
		wantIs           error
	}{
		{"empty path", "", "path is empty", nil, nil, ImportOptions{}, nil},
		{"create dir", filepath.Join(blocker, "sub", "db"), "create dump dir", nil, nil, ImportOptions{}, nil},
		{"canceled ctx", filepath.Join(tmp, "c.db"), "", func(context.CancelFunc) io.Reader { return strings.NewReader(oneRowDump) }, canceledCtx, ImportOptions{}, nil},
		{"insert rows", filepath.Join(tmp, "f.db"), "insert rows", func(c context.CancelFunc) io.Reader {
			return &cancelingReader{data: oneRowDump, cancel: c, onEOF: true}
		}, nil, ImportOptions{}, nil},
		{"write dump_meta", filepath.Join(tmp, "m.db"), "write dump_meta", func(c context.CancelFunc) io.Reader { return &cancelingReader{data: fullBatch, cancel: c, onEOF: true} }, nil, ImportOptions{}, nil},
		{"rename tmp db", dirPath, "rename tmp db", func(context.CancelFunc) io.Reader { return strings.NewReader(oneRowDump) }, nil, ImportOptions{}, ErrDumpSwap},
		{"prepare dump swap", errPath, "prepare dump swap", func(context.CancelFunc) io.Reader { return strings.NewReader(oneRowDump) }, nil, ImportOptions{BeforeSwap: func() error { return swapErr }}, swapErr},
	} {
		ctx := tc.ctx
		var cancel context.CancelFunc = func() {}
		if ctx == nil {
			ctx, cancel = context.WithCancel(context.Background())
		}
		var r io.Reader = strings.NewReader("")
		if tc.in != nil {
			r = tc.in(cancel)
		}
		_, err := Import(ctx, r, tc.path, tc.opts)
		require.Error(t, err, tc.name)
		if tc.want != "" {
			assert.ErrorContains(t, err, tc.want, tc.name)
		}
		if tc.wantIs != nil {
			assert.ErrorIs(t, err, tc.wantIs, tc.name)
		}
		cancel()
	}
	assert.NoFileExists(t, errPath+".tmp")
	okPath, beforeCalled, afterCalled := filepath.Join(tmp, "ok.db"), false, false
	_, err := Import(context.Background(), strings.NewReader(oneRowDump), okPath, ImportOptions{
		BeforeSwap: func() error { beforeCalled = true; _, e := os.Stat(okPath + ".tmp"); return e },
		AfterSwap:  func() { afterCalled = true },
	})
	require.NoError(t, err)
	assert.True(t, beforeCalled && afterCalled)
	assert.FileExists(t, okPath)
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

type openProbe struct {
	connectProbe, pingProbe func(context.Context) error
	calls, pings, closes    atomic.Int64
}

type openProbeConnector struct{ p *openProbe }

func (c openProbeConnector) Connect(ctx context.Context) (driver.Conn, error) {
	c.p.calls.Add(1)
	if c.p.connectProbe != nil {
		if err := c.p.connectProbe(ctx); err != nil {
			return nil, err
		}
	}
	return c.p, nil
}
func (c openProbeConnector) Driver() driver.Driver  { return c.p }
func (*openProbe) Open(string) (driver.Conn, error) { return nil, errors.New("unexpected") }
func (p *openProbe) Ping(ctx context.Context) error {
	p.pings.Add(1)
	if p.pingProbe != nil {
		return p.pingProbe(ctx)
	}
	return ctx.Err()
}
func (p *openProbe) Close() error                      { p.closes.Add(1); return nil }
func (*openProbe) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected") }
func (*openProbe) Begin() (driver.Tx, error)           { return nil, errors.New("unexpected") }

func TestOpenContext_ReadinessAndOpenFailure(t *testing.T) {
	for _, phase := range []string{"connect", "ping"} {
		ctx, cancel := context.WithCancel(context.Background())
		entered, release := make(chan context.Context, 1), make(chan struct{})
		unblock := sync.OnceFunc(func() { close(release) })
		p := &openProbe{}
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
			p.connectProbe = wait
		} else {
			p.pingProbe = wait
		}
		db, result := sql.OpenDB(openProbeConnector{p}), make(chan error, 1)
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
		wantPing := map[bool]int64{true: 1, false: 0}[phase == "ping"]
		require.Equal(t, [3]int64{1, wantPing, wantPing}, [3]int64{p.calls.Load(), p.pings.Load(), p.closes.Load()})
	}
	failure := errors.New("synthetic open failure")
	store, err := openContextWithOpenDB(context.Background(), "synthetic.db", func(drv, dsn string) (*sql.DB, error) {
		require.Equal(t, [2]string{"sqlite3", "file:synthetic.db?mode=ro&_busy_timeout=5000"}, [2]string{drv, dsn})
		return nil, failure
	})
	require.True(t, store == nil)
	require.ErrorIs(t, err, failure)
	require.ErrorContains(t, err, "open dump db")
}

func TestStoreMarkerOwnershipAndPadding(t *testing.T) {
	ctx := context.Background()
	for _, tc := range [][3]string{{"t28123h", "9t28123h", "T28-123-HD"}, {"t2800123h", "9t28123h", "T-28123-HD"}, {"55t28123h", "874t28123h", "T-28123-HD"}} {
		require.Contains(t, ContentIDCandidatesWithMarker(tc[0]), tc[1])
		matches, err := openDump(t, seedDump(t, tc[1]+"\t"+tc[2])).MatchByDisplayID(ctx, tc[0])
		require.ErrorIs(t, err, models.ErrDumpMiss)
		require.Empty(t, matches)
	}
	for _, cid := range []string{"55t28123h", "h_003t28123hd"} {
		matches, err := openDump(t, seedDump(t, cid+"\tT-28123-HD")).MatchByDisplayID(ctx, cid)
		require.NoError(t, err)
		require.Equal(t, cid, matches[0].ContentID)
	}
	for _, tc := range [][3]string{{"1rct156h", "1rct00156h", "RCT-156-HD"}, {"9t28123h", "9t2800123h", "T28-123-HD"}, {"1t28123h", "1t2800123h", "T28-123-HD"}, {"h_003t28123h", "h_003t2800123h", "T28-123-HD"}} {
		require.True(t, dumpRawMarkerEqual(tc[1], tc[0]))
		if !strings.HasPrefix(tc[0], "h_") {
			matches, err := openDump(t, seedDump(t, tc[1]+"\t"+tc[2])).MatchByDisplayID(ctx, tc[0])
			require.NoError(t, err)
			require.Equal(t, tc[1], matches[0].ContentID)
		}
	}
	for _, pair := range [][2]string{
		{"1rct156h", "2rct00156h"}, {"1rct156h", "1rct00157h"}, {"1rct156h", "1rct00156hd"},
		{"1rct156h", "1rct00156eh"}, {"1rct156eh", "1rct00156zh"}, {"h_003rct156h", "n_003rct00156h"},
		{"55t28123h", "55t2800123h"}, {"t28123h", "t2800123h"}, {"9t28123h", "1t2800123h"}, {"1rct156h", "garbage"},
	} {
		require.False(t, dumpRawMarkerEqual(pair[0], pair[1]) || dumpRawMarkerEqual(pair[1], pair[0]))
	}
	require.True(t, dumpRawMarkerEqual(" 55t28123h ", "55T28123H") && dumpRawMarkerEqual("h_003rct156h", "h_003rct00156h"))
}

const matchFixture = "118ipx00535\tIPX-535\t2019-01-01\tdigital\nlulu00441\t\\N\t2026-07-03\tdigital\nlulu441\t\\N\t2026-07-07\tmono"

func TestMatchByDisplayID_DatabaseFailuresAndLookups(t *testing.T) {
	for _, tc := range []struct {
		query, install, restore, stage, cause string
		wantIDs                               []string
	}{
		{"IPX-535", `ALTER TABLE videos RENAME COLUMN dvd_id_norm TO fixture_dvd_id_norm`, `ALTER TABLE videos RENAME COLUMN fixture_dvd_id_norm TO dvd_id_norm`, "dump dvd_id lookup failed for", "no such column: dvd_id_norm", []string{"118ipx00535"}},
		{"LULU-441", `ALTER TABLE videos RENAME TO match_fixture_videos; CREATE VIEW videos AS SELECT content_id, dvd_id, dvd_id_norm, CASE WHEN content_id = 'lulu00441' THEN abs(-9223372036854775808) ELSE release_date END AS release_date, service_code FROM match_fixture_videos`, `DROP VIEW videos; ALTER TABLE match_fixture_videos RENAME TO videos`, `dump candidate lookup failed for "LULU-441": dump content_id lookup failed:`, "integer overflow", []string{"lulu00441", "lulu441"}},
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
		before, store := readFileBytes(t, path), openDump(t, path)
		matches, err := store.MatchByDisplayID(t.Context(), tc.query)
		require.Nil(t, matches)
		require.ErrorContains(t, err, tc.stage)
		require.ErrorContains(t, err, tc.cause)
		require.NotErrorIs(t, err, models.ErrDumpMiss)
		require.NotErrorIs(t, err, models.ErrDumpNoDVDID)
		require.Equal(t, before, readFileBytes(t, path))
		alterFixture(t, path, tc.restore)
		recovered, err := store.MatchByDisplayID(t.Context(), tc.query)
		require.NoError(t, err)
		require.Equal(t, healthy, recovered)
	}
	matches, err := openDump(t, seedDump(t, "55t28123zh\t\\N")).MatchByDisplayID(context.Background(), "T-28123-Z-HD")
	require.NoError(t, err)
	require.True(t, len(matches) == 1 && matches[0].ContentID == "55t28123zh")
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
		cols, row := []string{"content_id", "dvd_id", "release_date", "service_code"}, []driver.Value{"118ipx00535", "IPX-535", "2013-03-01", "digital"}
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
	for _, tc := range [][2]string{
		{"RCT-00156-HD", "1rct00156h"}, {"RCT.156.HD", "1rct00156h"}, {"RCT.00156.HD", "1rct00156h"},
		{"RCT_00156_HD", "1rct00156h"}, {"DV.00818.AI", "dv00818ai"}, {"RCT-00156H", "1rct00156h"},
		{"DV-00818AI", "dv00818ai"}, {"ABC-00001H", "abc00001h"}, {"T28-00123H", "9t28123h"},
		{"ABEAUTY.00123.HD", "5125abeauty00123h"}, {"ABEAUTY-123H", "5125abeauty00123h"},
	} {
		m, err := store.LookupMovie(context.Background(), tc[0])
		require.NoError(t, err, tc[0])
		assert.Equal(t, tc[1], m.ContentID, tc[0])
	}
	assert.Contains(t, dumpNormKeys("ABC-00000-HD"), "ABC000HD")
	assert.Equal(t, []string{"RCT00156"}, dumpNormKeys("RCT-00156"))
	assert.Equal(t, []string{"RCT.00156"}, dumpNormKeys("RCT.00156"))
}
