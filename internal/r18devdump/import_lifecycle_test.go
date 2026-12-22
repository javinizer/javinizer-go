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
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func copyBlock(table, cols, rows string) string {
	return "COPY public." + table + " (" + cols + ") FROM stdin;\n" + rows + "\n\\.\n"
}

func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return b
}

func assertUnchanged(t *testing.T, path string, before []byte) {
	t.Helper()
	assertNoTmpFiles(t, path)
	require.Equal(t, before, readFileBytes(t, path))
}

func waitLifecycle(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for import lifecycle event")
	}
}

func TestImport_CancellationWaitsForRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	releaseRollback := sync.OnceFunc(func() { close(d.releaseRollback) })
	defer releaseRollback()
	entered, releaseRead := make(chan struct{}), make(chan struct{})
	releaseReader := sync.OnceFunc(func() { close(releaseRead) })
	defer releaseReader()
	path, original := filepath.Join(t.TempDir(), "dump.db"), []byte("existing dump must remain untouched")
	require.NoError(t, os.WriteFile(path, original, 0600))
	result := make(chan error, 1)
	go func() {
		_, err := importWithOpenDB(ctx, lifecycleReader(func([]byte) (int, error) { close(entered); <-releaseRead; return 0, ctx.Err() }), path, ImportOptions{}, d.open)
		result <- err
	}()
	waitLifecycle(t, entered)
	cancel()
	if d.beginCtx.Done() != nil {
		waitLifecycle(t, d.rollbackStarted)
	}
	releaseReader()
	waitLifecycle(t, d.rollbackStarted)
	select {
	case err := <-result:
		t.Fatalf("Import returned before rollback finished: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	require.FileExists(t, path+".tmp")
	select {
	case <-d.closed:
		t.Fatal("database closed before rollback finished")
	default:
	}
	releaseRollback()
	select {
	case err := <-result:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("Import did not finish after rollback")
	}
	waitLifecycle(t, d.closed)
	assertUnchanged(t, path, original)
	require.False(t, d.committed)
}

func TestImport_CanceledPhases(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		setup                     func(*importLifecycleDriver, context.CancelFunc)
		body                      io.Reader
		wantNoBegin, wantRollback bool
	}{
		{"before commit rolls back", func(d *importLifecycleDriver, cancel context.CancelFunc) {
			close(d.releaseRollback)
			writes := 0
			d.exec = func(q string) {
				if strings.HasPrefix(q, "INSERT OR REPLACE INTO dump_meta") {
					if writes++; writes == 3 {
						cancel()
					}
				}
			}
		}, strings.NewReader(copyBlock("derived_video", "content_id, dvd_id", "synthetic001\tTEST-001")), false, true},
		{"after schema does not begin", func(d *importLifecycleDriver, cancel context.CancelFunc) { d.exec = func(string) { cancel() } }, strings.NewReader(""), true, false},
		{"during begin does not read", func(d *importLifecycleDriver, cancel context.CancelFunc) {
			close(d.releaseRollback)
			d.begin = cancel
		}, lifecycleReader(func([]byte) (int, error) {
			t.Error("canceled import must not start reading its stream")
			return 0, context.Canceled
		}), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := newImportLifecycleDriver()
			tc.setup(d, cancel)
			path := filepath.Join(t.TempDir(), "dump.db")
			_, err := importWithOpenDB(ctx, tc.body, path, ImportOptions{}, d.open)
			require.ErrorIs(t, err, context.Canceled)
			require.False(t, d.committed)
			if tc.wantNoBegin {
				require.Nil(t, d.beginCtx)
			}
			if tc.wantRollback {
				waitLifecycle(t, d.rollbackStarted)
			}
			waitLifecycle(t, d.closed)
			assert.NoFileExists(t, path+".tmp")
			assert.NoFileExists(t, path)
		})
	}
}

func TestImport_CanceledStreamCleansUpAndRetries(t *testing.T) {
	path := seedDump(t, "118ipx00535\tIPX-535")
	original := readFileBytes(t, path)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := copyBlock("derived_video", "content_id, dvd_id", "118ipx00536\tIPX-536")
	_, err := Import(ctx, &cancelingReader{data: data, cancel: cancel}, path, ImportOptions{})
	require.ErrorIs(t, err, context.Canceled)
	assertUnchanged(t, path, original)
	res, err := Import(context.Background(), strings.NewReader(data), path, ImportOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Rows)
	assertNoTmpFiles(t, path)
}

type lifecycleReader func([]byte) (int, error)

func (r lifecycleReader) Read(p []byte) (int, error) { return r(p) }

type importLifecycleDriver struct {
	beginCtx                         context.Context
	rollbackStarted, releaseRollback chan struct{}
	closed                           chan struct{}
	committed                        bool
	exec                             func(string)
	begin                            func()
	insertResult                     driver.Result
}

func newImportLifecycleDriver() *importLifecycleDriver {
	return &importLifecycleDriver{rollbackStarted: make(chan struct{}), releaseRollback: make(chan struct{}), closed: make(chan struct{})}
}
func (d *importLifecycleDriver) open(_, dsn string) (*sql.DB, error) {
	path, _, _ := strings.Cut(dsn, "?")
	if err := os.WriteFile(path, []byte("open database"), 0600); err != nil {
		return nil, err
	}
	return sql.OpenDB(importLifecycleConnector{d}), nil
}

type importLifecycleConnector struct{ d *importLifecycleDriver }

func (c importLifecycleConnector) Connect(context.Context) (driver.Conn, error) { return c.d, nil }
func (c importLifecycleConnector) Driver() driver.Driver                        { return c.d }
func (d *importLifecycleDriver) Open(string) (driver.Conn, error)               { return d, nil }
func (d *importLifecycleDriver) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected")
}
func (d *importLifecycleDriver) Close() error              { close(d.closed); return nil }
func (d *importLifecycleDriver) Begin() (driver.Tx, error) { return nil, errors.New("unexpected") }
func (d *importLifecycleDriver) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	d.beginCtx = ctx
	if d.begin != nil {
		d.begin()
	}
	return d, nil
}
func (d *importLifecycleDriver) ExecContext(ctx context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.exec != nil {
		d.exec(q)
	}
	if strings.HasPrefix(q, "INSERT OR IGNORE INTO videos") {
		if d.insertResult != nil {
			return d.insertResult, nil
		}
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(0), nil
}
func (d *importLifecycleDriver) Commit() error { d.committed = true; return nil }
func (d *importLifecycleDriver) Rollback() error {
	close(d.rollbackStarted)
	<-d.releaseRollback
	return nil
}

type closeFailureConnector struct {
	dsn     string
	failure error
}

func (c *closeFailureConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite3.SQLiteDriver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &closeFailureSQLiteConn{conn.(*sqlite3.SQLiteConn), c.failure}, nil
}
func (*closeFailureConnector) Driver() driver.Driver { return &sqlite3.SQLiteDriver{} }

type closeFailureSQLiteConn struct {
	*sqlite3.SQLiteConn
	failure error
}

func (c *closeFailureSQLiteConn) Close() error { return errors.Join(c.SQLiteConn.Close(), c.failure) }

func assertFailedImportPreservesAndRetries(t *testing.T, openFn func(path, drv, dsn string) (*sql.DB, error), checkErr func(error)) {
	t.Helper()
	path := seedDump(t, "old00001\tOLD-001")
	original := readFileBytes(t, path)
	origInfo, err := os.Stat(path)
	require.NoError(t, err)
	incoming := copyBlock("derived_video", "content_id, dvd_id", "new00001\tNEW-001")
	swapped := false
	res, err := importWithOpenDB(t.Context(), strings.NewReader(incoming), path, ImportOptions{
		BeforeSwap: func() error { swapped = true; return nil }, AfterSwap: func() { swapped = true },
	}, func(drv, dsn string) (*sql.DB, error) { return openFn(path, drv, dsn) })
	checkErr(err)
	require.True(t, res == (ImportResult{}) && !swapped)
	assertUnchanged(t, path, original)
	remInfo, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(origInfo, remInfo))

	res, err = Import(t.Context(), strings.NewReader(incoming), path, ImportOptions{})
	require.NoError(t, err)
	require.Equal(t, ImportResult{Rows: 1, Path: path}, res)
	assertNoTmpFiles(t, path)
	fresh := openDump(t, path)
	id, err := fresh.LookupByContentID(t.Context(), "new00001")
	require.NoError(t, err)
	require.Equal(t, "NEW-001", id)
	_, err = fresh.LookupByContentID(t.Context(), "old00001")
	require.ErrorIs(t, err, models.ErrDumpMiss)
}

func TestImportOpenCloseAndAuthFailuresPreserveDump(t *testing.T) {
	closeErr, openErr := errors.New("dump connection close failed"), errors.New("dump connection unavailable")
	assertFailedImportPreservesAndRetries(t, func(path, drv, dsn string) (*sql.DB, error) {
		require.Equal(t, [2]string{"sqlite3", path + ".tmp?_journal_mode=WAL&_busy_timeout=5000"}, [2]string{drv, dsn})
		return sql.OpenDB(&closeFailureConnector{dsn: dsn, failure: closeErr}), nil
	}, func(err error) {
		require.ErrorIs(t, err, closeErr)
		require.ErrorContains(t, err, "close temp dump db:")
	})
	assertFailedImportPreservesAndRetries(t, func(_, _, _ string) (*sql.DB, error) { return nil, openErr },
		func(err error) { require.ErrorIs(t, err, openErr); require.ErrorContains(t, err, "open temp dump db:") })

	for _, tc := range []struct {
		action         int
		argument, want string
	}{
		{sqlite3.SQLITE_TRANSACTION, "BEGIN", "begin tx:"},
		{sqlite3.SQLITE_TRANSACTION, "COMMIT", "commit:"},
		{sqlite3.SQLITE_PRAGMA, "wal_checkpoint", "wal checkpoint:"},
	} {
		denied := 0
		assertFailedImportPreservesAndRetries(t, func(_, drv, dsn string) (*sql.DB, error) {
			db, err := sql.Open(drv, dsn)
			if err != nil {
				return nil, err
			}
			t.Cleanup(func() { _ = db.Close() })
			db.SetMaxOpenConns(1)
			db.SetMaxIdleConns(1)
			conn, err := db.Conn(t.Context())
			if err != nil {
				return nil, err
			}
			err = conn.Raw(func(raw any) error {
				raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, arg, _, _ string) int {
					if action == tc.action && arg == tc.argument {
						denied++
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})
				return nil
			})
			_ = conn.Close()
			return db, err
		}, func(err error) {
			require.ErrorContains(t, err, tc.want)
			var se sqlite3.Error
			require.ErrorAs(t, err, &se)
			require.True(t, se.Code == sqlite3.ErrAuth && denied == 1)
		})
	}
}

func assertConstraintImportPreservesDump(t *testing.T, invalid, table string) {
	t.Helper()
	path := seedDump(t, "old00001\tOLD-001")
	before, old := readFileBytes(t, path), openDump(t, path)
	var b strings.Builder
	for i := range importBatchSize {
		fmt.Fprintf(&b, "new%05d\tNEW-%05d\n", i, i)
	}
	dump := copyBlock("derived_video", "content_id, dvd_id", strings.TrimSuffix(b.String(), "\n")) + invalid
	swapped := false
	_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{
		RequireAllRows: true, BeforeSwap: func() error { swapped = true; return nil }, AfterSwap: func() { swapped = true },
	})
	require.ErrorIs(t, err, ErrDumpInvalid)
	assert.ErrorContains(t, err, table)
	assert.False(t, swapped)
	assertUnchanged(t, path, before)
	id, err := old.LookupByContentID(context.Background(), "old00001")
	require.NoError(t, err)
	assert.Equal(t, "OLD-001", id)
}

var errRowsAffected = errors.New("synthetic RowsAffected failure")

type failedRowsAffected struct{}

func (failedRowsAffected) LastInsertId() (int64, error) { return 0, nil }
func (failedRowsAffected) RowsAffected() (int64, error) { return 1, errRowsAffected }

func TestImport_RowsAffectedAndOptionalNulls(t *testing.T) {
	_, err := Import(context.Background(), strings.NewReader(copyBlock("derived_maker", "id", "id1")), seedDump(t, "old00001\tOLD-001"), ImportOptions{RequireAllRows: true})
	assert.ErrorIs(t, err, ErrDumpNoRows)
	for _, strict := range []bool{false, true} {
		d := newImportLifecycleDriver()
		d.insertResult = failedRowsAffected{}
		close(d.releaseRollback)
		p := seedDump(t, "old00001\tOLD-001")
		before, swapped := readFileBytes(t, p), false
		_, err = importWithOpenDB(context.Background(), strings.NewReader(oneRowDump), p, ImportOptions{RequireAllRows: strict, BeforeSwap: func() error { swapped = true; return nil }}, d.open)
		assert.ErrorIs(t, err, errRowsAffected)
		assert.NotErrorIs(t, err, ErrDumpInvalid)
		assert.False(t, swapped || d.committed)
		waitLifecycle(t, d.rollbackStarted)
		waitLifecycle(t, d.closed)
		assertUnchanged(t, p, before)
	}
	dump := copyBlock("derived_video", "content_id, dvd_id, runtime_mins, title_en, title_ja", "new00001\t\\N\t\\N\t\\N\t\\\\N") +
		copyBlock("source_dmm_trailer", "content_id, url", "new00001\t\\N") +
		copyBlock("derived_video_actress", "content_id, actress_id, ordinality, release_date", "new00001\tactress1\t\\N\t\\N") +
		copyBlock("derived_video_category", "content_id, category_id, release_date", "new00001\tcategory1\t\\N") +
		copyBlock("derived_video_director", "content_id, director_id", "new00001\tdirector1")
	out := filepath.Join(t.TempDir(), "out.db")
	res, err := Import(context.Background(), strings.NewReader(dump), out, ImportOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Rows)
	store := openDump(t, out)
	var nullDVD, nullRuntime, nullTitle bool
	var literal string
	require.NoError(t, store.db.QueryRow("SELECT dvd_id IS NULL, runtime_mins IS NULL, title_en IS NULL, title_ja FROM videos").Scan(&nullDVD, &nullRuntime, &nullTitle, &literal))
	assert.True(t, nullDVD && nullRuntime && nullTitle && literal == `\N`)
	for _, q := range []string{"SELECT url IS NULL FROM trailers", "SELECT ordinality IS NULL AND release_date IS NULL FROM video_actresses", "SELECT release_date IS NULL FROM video_categories", "SELECT count(*) = 1 FROM video_directors"} {
		var ok bool
		require.NoError(t, store.db.QueryRow(q).Scan(&ok))
		assert.True(t, ok, q)
	}
}

func TestImport_RejectsCOPYFieldCountAndBatchDiagnostics(t *testing.T) {
	for _, strict := range []bool{false, true} {
		for table, schema := range tableSchema {
			for _, row := range []string{"new00001", "new00001\tNEW-001\textra"} {
				path := seedDump(t, "old00001\tOLD-001")
				before := readFileBytes(t, path)
				dump := copyBlock(table, strings.Join(schema.columns[:2], ", "), row)
				if table != derivedVideoTable {
					dump = oneRowDump + dump
				}
				swapped := false
				_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{RequireAllRows: strict, BeforeSwap: func() error { swapped = true; return nil }})
				require.ErrorIs(t, err, ErrDumpInvalid)
				require.ErrorContains(t, err, table)
				require.ErrorContains(t, err, fmt.Sprintf("%d values for 2 columns", len(strings.Split(row, "\t"))))
				assert.False(t, swapped)
				assertUnchanged(t, path, before)
			}
		}
	}
	repeat := func(n int, fmts string) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, fmts+"\n", i, i)
		}
		return strings.TrimSuffix(b.String(), "\n")
	}
	videos := copyBlock("derived_video", "content_id, dvd_id, service_code, title_en", repeat(33, "privatekey%03d\tPRIVATE-%03d\tdigital\tprivate title")+"\n"+repeat(7, "privatekey%03d\tPRIVATE-%03d\tdigital\tprivate alternate title"))
	earlier := copyBlock("derived_video", "content_id, dvd_id", repeat(importBatchSize, "privatekey%03d\tPRIVATE-%03d")) + copyBlock("derived_video", "content_id, dvd_id", "privatekey000\tOTHER-001\nprivatekey000\tOTHER-002")
	for _, tc := range []struct {
		dump, table, keys                   string
		first, total, stored, nulls, dupcnt int64
	}{
		{videos, derivedVideoTable, "content_id+service_code", 1, 40, 33, 0, 7},
		{earlier, derivedVideoTable, "content_id+service_code", 41, 2, 0, 0, 2},
		{oneRowDump + copyBlock("derived_actress", "name_romaji, id", "private\tprivatekey\nprivate\t\\N\nprivate2\tprivatekey\nprivate\t\\N"), "derived_actress", "id", 1, 4, 1, 2, 1},
		{oneRowDump + copyBlock("derived_category", "name_en", "private"), "derived_category", "id", 1, 1, 0, 1, 0},
		{oneRowDump + copyBlock("derived_video_actress", "content_id, actress_id, ordinality", "privatekey\tprivateactress\t1\nprivatekey\tprivateactress\t2\nprivatekey\t\\N\t\\N"), derivedVideoActressTable, "content_id+actress_id", 1, 3, 1, 1, 1},
	} {
		path := seedDump(t, "old00001\tOLD-001")
		before := readFileBytes(t, path)
		_, err := Import(context.Background(), strings.NewReader(tc.dump), path, ImportOptions{RequireAllRows: true})
		require.ErrorIs(t, err, ErrDumpInvalid)
		var diag *ImportBatchError
		require.ErrorAs(t, err, &diag)
		assert.Equal(t, [2]string{tc.table, tc.keys}, [2]string{diag.table, strings.Join(diag.keyColumns, "+")})
		assert.Equal(t, [4]int64{tc.first, tc.total, tc.stored, tc.nulls}, [4]int64{diag.firstRow, diag.totalRows, diag.storedRows, diag.nullRows})
		assert.Contains(t, diag.Error(), fmt.Sprintf("%d duplicate-key rows, %d NULL-key rows", tc.dupcnt, tc.nulls))
		assert.Contains(t, diag.Error(), fmt.Sprintf("source table rows %d-%d", tc.first, tc.first+tc.total-1))
		assert.NotContains(t, diag.Error(), "private")
		assertUnchanged(t, path, before)
	}
}

func TestImport_InvariantsTrailerCompletenessAndSizeLimit(t *testing.T) {
	for _, tc := range []struct {
		in      string
		wantErr error
	}{
		{"", ErrDumpNoRows}, {"<html>503</html>\n", ErrDumpNoRows},
		{"COPY public.derived_video (content_id, dvd_id) FROM stdin;\n\\.\n", ErrDumpNoRows},
		{copyBlock("not_a_dump_table", "a", "1"), ErrDumpNoRows},
		{copyBlock("derived_actress", "id, name_romaji", "1\tJane"), ErrDumpNoRows},
		{copyBlock("derived_video", "content_id, dvd_id", "\\N\tIPX-535"), ErrDumpNonCanonicalID},
		{"COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n", ErrTruncatedDump},
		{copyBlock("derived_video", "content_id, runtime_mins", "118ipx00535\tunknown"), ErrDumpTypedValue},
		{copyBlock("derived_video", "content_id, runtime_mins", "118ipx00535\t"), ErrDumpTypedValue},
		{copyBlock("derived_video", "content_id, runtime_mins", "118ipx00535\t120.5"), ErrDumpTypedValue},
	} {
		path := filepath.Join(t.TempDir(), "out.db")
		_, err := Import(context.Background(), strings.NewReader(tc.in), path, ImportOptions{})
		require.ErrorIs(t, err, tc.wantErr)
		assert.NoFileExists(t, path)
	}
	for _, rt := range []string{"120", "\\N"} {
		_, err := Import(context.Background(), strings.NewReader(copyBlock("derived_video", "content_id, runtime_mins", "118ipx00535\t"+rt)), filepath.Join(t.TempDir(), "ok.db"), ImportOptions{})
		require.NoError(t, err)
	}
	var extra strings.Builder
	for _, e := range [][3]string{
		{"derived_actress", "id, name_romaji", "janedoe\tJane"}, {"derived_maker", "id, name_en", "m1\tM"},
		{"derived_label", "id, name_en", "l1\tL"}, {"derived_series", "id, name_en", "s1\tS"},
		{"derived_director", "id, name_romaji", "d1\tD"}, {"derived_category", "id, name_en", "c1\tC"},
		{"derived_video_actress", "content_id, actress_id", "content0000000\tjanedoe"},
		{"derived_video_category", "content_id, category_id", "content0000000\tc1"},
		{"derived_video_director", "content_id, director_id", "content0000000\td1"},
	} {
		extra.WriteString(copyBlock(e[0], e[1], e[2]))
	}
	mkDump := func(videos int, withTrailer, withExtra bool) string {
		var b strings.Builder
		for i := range videos {
			fmt.Fprintf(&b, "content%07d\tDVD-%07d\n", i, i)
		}
		out := copyBlock("derived_video", "content_id, dvd_id", strings.TrimSuffix(b.String(), "\n"))
		if withExtra {
			out += extra.String()
		}
		if withTrailer {
			out += copyBlock("source_dmm_trailer", "content_id, url", "content0000000\thttps://example/t.mp4")
		}
		return out
	}
	_, err := Import(context.Background(), strings.NewReader(mkDump(1500, false, true)), filepath.Join(t.TempDir(), "a.db"), ImportOptions{})
	require.ErrorIs(t, err, ErrTruncatedDump)
	_, err = Import(context.Background(), strings.NewReader(mkDump(1500, true, false)), filepath.Join(t.TempDir(), "b.db"), ImportOptions{})
	require.ErrorIs(t, err, ErrTruncatedDump)
	require.ErrorContains(t, err, "derived_actress")
	_, err = Import(context.Background(), strings.NewReader(mkDump(1500, true, true)), filepath.Join(t.TempDir(), "c.db"), ImportOptions{})
	require.NoError(t, err)
	_, err = Import(context.Background(), strings.NewReader(mkDump(1, false, false)), filepath.Join(t.TempDir(), "d.db"), ImportOptions{})
	require.NoError(t, err)

	require.Positive(t, MaxDecompressedDumpBytes)
	for _, tc := range []struct {
		in, want string
		limit    int64
		err      error
	}{{"copy dump bytes", "copy dump bytes", 16, nil}, {"0123456789abcdef", "0123456789abcdef", 16, nil}, {"0123456789abcdef", "01234567", 8, ErrDumpTooLarge}} {
		got, err := io.ReadAll(EnforceDumpSizeLimit(strings.NewReader(tc.in), tc.limit))
		require.ErrorIs(t, err, tc.err)
		assert.Equal(t, tc.want, string(got))
	}
	_, err = EnforceDumpSizeLimit(zeroNilReader{}, 0).Read(make([]byte, 4))
	require.ErrorIs(t, err, io.EOF)
	_, err = Import(context.Background(), EnforceDumpSizeLimit(strings.NewReader(oneRowDump), 8), filepath.Join(t.TempDir(), "x.db"), ImportOptions{})
	require.ErrorIs(t, err, ErrDumpTooLarge)
}

type zeroNilReader struct{}

func (zeroNilReader) Read([]byte) (int, error) { return 0, nil }

func TestReplaceFile_WindowsSpecific(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only ReplaceFile paths")
	}
	dir := t.TempDir()
	src, dst, dst2 := filepath.Join(dir, "new.db"), filepath.Join(dir, "blocked.db"), filepath.Join(dir, "old.db")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	require.NoError(t, os.MkdirAll(dst, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "blocker"), []byte("x"), 0o600))
	require.Error(t, ReplaceFile(src, dst))
	require.NoError(t, os.WriteFile(dst2, []byte("old"), 0o600))
	require.NoError(t, ReplaceFile(src, dst2))
	assert.Equal(t, "new", string(readFileBytes(t, dst2)))
}
