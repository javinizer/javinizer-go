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

func TestImport_CancellationWaitsForRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	releaseRollback := sync.OnceFunc(func() { close(d.releaseRollback) })
	defer releaseRollback()
	entered, releaseRead := make(chan struct{}), make(chan struct{})
	releaseReader := sync.OnceFunc(func() { close(releaseRead) })
	defer releaseReader()
	path := filepath.Join(t.TempDir(), "dump.db")
	original := []byte("existing dump must remain untouched")
	require.NoError(t, os.WriteFile(path, original, 0600))
	result := make(chan error, 1)
	go func() {
		_, err := importWithOpenDB(ctx, lifecycleReader(func([]byte) (int, error) {
			close(entered)
			<-releaseRead
			return 0, ctx.Err()
		}), path, ImportOptions{}, d.open)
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
		t.Fatalf("Import returned before driver rollback finished: %v", err)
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
		t.Fatal("Import did not finish after rollback was released")
	}
	waitLifecycle(t, d.closed)
	require.NoFileExists(t, path+".tmp")
	remaining, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, remaining)
	require.False(t, d.committed)
}

func TestImport_CanceledBeforeCommitRollsBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	close(d.releaseRollback)
	writes := 0
	d.exec = func(query string) {
		if strings.HasPrefix(query, "INSERT OR REPLACE INTO dump_meta") {
			writes++
			if writes == 3 {
				cancel()
			}
		}
	}
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := importWithOpenDB(ctx, strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\nsynthetic001\tTEST-001\n\\.\n"), path, ImportOptions{}, d.open)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, d.committed)
	waitLifecycle(t, d.rollbackStarted)
	waitLifecycle(t, d.closed)
	require.NoFileExists(t, path+".tmp")
	require.NoFileExists(t, path)
}

func TestImport_CanceledAfterSchemaDoesNotBegin(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	d.exec = func(string) { cancel() }
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := importWithOpenDB(ctx, strings.NewReader(""), path, ImportOptions{}, d.open)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, d.beginCtx)
	waitLifecycle(t, d.closed)
	require.NoFileExists(t, path+".tmp")
}

func TestImport_CanceledDuringBeginDoesNotRead(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	close(d.releaseRollback)
	d.begin = cancel
	path := filepath.Join(t.TempDir(), "dump.db")
	_, err := importWithOpenDB(ctx, lifecycleReader(func([]byte) (int, error) {
		t.Error("canceled import must not start reading its stream")
		return 0, context.Canceled
	}), path, ImportOptions{}, d.open)
	require.ErrorIs(t, err, context.Canceled)
	require.False(t, d.committed)
	waitLifecycle(t, d.rollbackStarted)
	waitLifecycle(t, d.closed)
	require.NoFileExists(t, path+".tmp")
}

func TestImport_CanceledStreamCleansUpAndRetries(t *testing.T) {
	path := seedDump(t, "118ipx00535\tIPX-535")
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00536\tIPX-536\n\\.\n"
	_, err = Import(ctx, &cancelingReader{data: data, cancel: cancel}, path, ImportOptions{})
	require.ErrorIs(t, err, context.Canceled)
	assertNoTmpFiles(t, path)
	remaining, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, remaining)
	res, err := Import(context.Background(), strings.NewReader(data), path, ImportOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Rows)
	assertNoTmpFiles(t, path)
}

func waitLifecycle(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for import lifecycle event")
	}
}

type lifecycleReader func([]byte) (int, error)

func (r lifecycleReader) Read(p []byte) (int, error) { return r(p) }

type importLifecycleDriver struct {
	beginCtx        context.Context
	rollbackStarted chan struct{}
	releaseRollback chan struct{}
	closed          chan struct{}
	committed       bool
	exec            func(string)
	begin           func()
	insertResult    driver.Result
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
func (d *importLifecycleDriver) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d.exec != nil {
		d.exec(query)
	}
	if strings.HasPrefix(query, "INSERT OR IGNORE INTO videos") {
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

func (c *closeFailureSQLiteConn) Close() error {
	return errors.Join(c.SQLiteConn.Close(), c.failure)
}

func assertFailedImportPreservesAndRetries(t *testing.T, openFn func(path, driverName, dsn string) (*sql.DB, error), checkErr func(error)) {
	t.Helper()
	path := seedDump(t, "old00001\tOLD-001")
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	originalInfo, err := os.Stat(path)
	require.NoError(t, err)

	const incoming = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nnew00001\tNEW-001\n\\.\n"
	swapped := false
	res, err := importWithOpenDB(t.Context(), strings.NewReader(incoming), path, ImportOptions{
		BeforeSwap: func() error { swapped = true; return nil },
		AfterSwap:  func() { swapped = true },
	}, func(driverName, dsn string) (*sql.DB, error) { return openFn(path, driverName, dsn) })
	checkErr(err)
	require.Equal(t, ImportResult{}, res)
	require.False(t, swapped)
	assertNoTmpFiles(t, path)

	remaining, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, remaining)
	remainingInfo, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(originalInfo, remainingInfo))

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
	closeErr := errors.New("dump connection close failed")
	assertFailedImportPreservesAndRetries(t, func(path, drv, dsn string) (*sql.DB, error) {
		require.Equal(t, "sqlite3", drv)
		require.Equal(t, path+".tmp?_journal_mode=WAL&_busy_timeout=5000", dsn)
		return sql.OpenDB(&closeFailureConnector{dsn: dsn, failure: closeErr}), nil
	}, func(err error) {
		require.ErrorIs(t, err, closeErr)
		require.ErrorContains(t, err, "close temp dump db:")
	})

	openErr := errors.New("dump connection unavailable")
	assertFailedImportPreservesAndRetries(t, func(_, _, _ string) (*sql.DB, error) { return nil, openErr }, func(err error) {
		require.ErrorIs(t, err, openErr)
		require.ErrorContains(t, err, "open temp dump db:")
	})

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
			require.Equal(t, sqlite3.ErrAuth, se.Code)
			require.Equal(t, 1, denied)
		})
	}
}

func assertConstraintImportPreservesDump(t *testing.T, invalid, table string) {
	t.Helper()
	path := seedDump(t, "old00001\tOLD-001")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	old := openDump(t, path)
	var dump strings.Builder
	dump.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := range importBatchSize {
		fmt.Fprintf(&dump, "new%05d\tNEW-%05d\n", i, i)
	}
	dump.WriteString("\\.\n" + invalid)
	swapped := false
	_, err = Import(context.Background(), strings.NewReader(dump.String()), path, ImportOptions{
		RequireAllRows: true,
		BeforeSwap:     func() error { swapped = true; return nil },
		AfterSwap:      func() { swapped = true },
	})
	require.ErrorIs(t, err, ErrDumpInvalid)
	assert.ErrorContains(t, err, table)
	assert.False(t, swapped)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	id, err := old.LookupByContentID(context.Background(), "old00001")
	require.NoError(t, err)
	assert.Equal(t, "OLD-001", id)
	assertNoTmpFiles(t, path)
}

var errRowsAffected = errors.New("synthetic RowsAffected failure")

type failedRowsAffected struct{}

func (failedRowsAffected) LastInsertId() (int64, error) { return 0, nil }
func (failedRowsAffected) RowsAffected() (int64, error) { return 1, errRowsAffected }

func TestImport_RowsAffectedAndOptionalNulls(t *testing.T) {
	_, err := Import(context.Background(), strings.NewReader("COPY public.derived_maker (id) FROM stdin;\nid1\n\\.\n"), seedDump(t, "old00001\tOLD-001"), ImportOptions{RequireAllRows: true})
	assert.ErrorIs(t, err, ErrDumpNoRows)

	for _, strict := range []bool{false, true} {
		d := newImportLifecycleDriver()
		d.insertResult = failedRowsAffected{}
		close(d.releaseRollback)
		p := seedDump(t, "old00001\tOLD-001")
		before, err := os.ReadFile(p)
		require.NoError(t, err)
		swapped := false
		_, err = importWithOpenDB(context.Background(), strings.NewReader(oneRowDump), p, ImportOptions{
			RequireAllRows: strict,
			BeforeSwap:     func() error { swapped = true; return nil },
		}, d.open)
		assert.ErrorIs(t, err, errRowsAffected)
		assert.NotErrorIs(t, err, ErrDumpInvalid)
		assert.False(t, swapped || d.committed)
		waitLifecycle(t, d.rollbackStarted)
		waitLifecycle(t, d.closed)
		after, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Equal(t, before, after)
		assertNoTmpFiles(t, p)
	}

	dump := "COPY public.derived_video (content_id, dvd_id, runtime_mins, title_en, title_ja) FROM stdin;\nnew00001\t\\N\t\\N\t\\N\t\\\\N\n\\.\n" +
		"COPY public.source_dmm_trailer (content_id, url) FROM stdin;\nnew00001\t\\N\n\\.\n" +
		"COPY public.derived_video_actress (content_id, actress_id, ordinality, release_date) FROM stdin;\nnew00001\tactress1\t\\N\t\\N\n\\.\n" +
		"COPY public.derived_video_category (content_id, category_id, release_date) FROM stdin;\nnew00001\tcategory1\t\\N\n\\.\n" +
		"COPY public.derived_video_director (content_id, director_id) FROM stdin;\nnew00001\tdirector1\n\\.\n"
	out := filepath.Join(t.TempDir(), "out.db")
	res, err := Import(context.Background(), strings.NewReader(dump), out, ImportOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, res.Rows)
	store := openDump(t, out)
	var nullDVD, nullRuntime, nullTitle bool
	var literal string
	require.NoError(t, store.db.QueryRow("SELECT dvd_id IS NULL, runtime_mins IS NULL, title_en IS NULL, title_ja FROM videos").Scan(&nullDVD, &nullRuntime, &nullTitle, &literal))
	assert.True(t, nullDVD && nullRuntime && nullTitle)
	assert.Equal(t, `\N`, literal)
	for _, q := range []string{
		"SELECT url IS NULL FROM trailers",
		"SELECT ordinality IS NULL AND release_date IS NULL FROM video_actresses",
		"SELECT release_date IS NULL FROM video_categories",
		"SELECT count(*) = 1 FROM video_directors",
	} {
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
				before, err := os.ReadFile(path)
				require.NoError(t, err)
				dump := fmt.Sprintf("COPY public.%s (%s) FROM stdin;\n%s\n\\.\n", table, strings.Join(schema.columns[:2], ", "), row)
				if table != derivedVideoTable {
					dump = oneRowDump + dump
				}
				swapped := false
				_, err = Import(context.Background(), strings.NewReader(dump), path, ImportOptions{
					RequireAllRows: strict,
					BeforeSwap:     func() error { swapped = true; return nil },
				})
				require.ErrorIs(t, err, ErrDumpInvalid)
				require.ErrorContains(t, err, table)
				require.ErrorContains(t, err, fmt.Sprintf("%d values for 2 columns", len(strings.Split(row, "\t"))))
				assert.False(t, swapped)
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, before, after)
				assertNoTmpFiles(t, path)
			}
		}
	}

	var videos, earlier strings.Builder
	videos.WriteString("COPY public.derived_video (content_id, dvd_id, service_code, title_en) FROM stdin;\n")
	for i := range 33 {
		fmt.Fprintf(&videos, "privatekey%03d\tPRIVATE-%03d\tdigital\tprivate title\n", i, i)
	}
	for i := range 7 {
		fmt.Fprintf(&videos, "privatekey%03d\tPRIVATE-%03d\tdigital\tprivate alternate title\n", i, i)
	}
	videos.WriteString("\\.\n")
	earlier.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := range importBatchSize {
		fmt.Fprintf(&earlier, "privatekey%03d\tPRIVATE-%03d\n", i, i)
	}
	earlier.WriteString("\\.\nCOPY public.derived_video (content_id, dvd_id) FROM stdin;\nprivatekey000\tOTHER-001\nprivatekey000\tOTHER-002\n\\.\n")

	for _, tc := range []struct {
		dump, table, keys                   string
		first, total, stored, nulls, dupcnt int64
	}{
		{videos.String(), derivedVideoTable, "content_id+service_code", 1, 40, 33, 0, 7},
		{earlier.String(), derivedVideoTable, "content_id+service_code", 41, 2, 0, 0, 2},
		{oneRowDump + "COPY public.derived_actress (name_romaji, id) FROM stdin;\nprivate\tprivatekey\nprivate\t\\N\nprivate2\tprivatekey\nprivate\t\\N\n\\.\n", "derived_actress", "id", 1, 4, 1, 2, 1},
		{oneRowDump + "COPY public.derived_category (name_en) FROM stdin;\nprivate\n\\.\n", "derived_category", "id", 1, 1, 0, 1, 0},
		{oneRowDump + "COPY public.derived_video_actress (content_id, actress_id, ordinality) FROM stdin;\nprivatekey\tprivateactress\t1\nprivatekey\tprivateactress\t2\nprivatekey\t\\N\t\\N\n\\.\n", derivedVideoActressTable, "content_id+actress_id", 1, 3, 1, 1, 1},
	} {
		path := seedDump(t, "old00001\tOLD-001")
		before, err := os.ReadFile(path)
		require.NoError(t, err)
		_, err = Import(context.Background(), strings.NewReader(tc.dump), path, ImportOptions{RequireAllRows: true})
		require.ErrorIs(t, err, ErrDumpInvalid)
		var diag *ImportBatchError
		require.ErrorAs(t, err, &diag)
		assert.Equal(t, tc.table, diag.table)
		assert.Equal(t, tc.keys, strings.Join(diag.keyColumns, "+"))
		assert.Equal(t, tc.first, diag.firstRow)
		assert.Equal(t, tc.total, diag.totalRows)
		assert.Equal(t, tc.stored, diag.storedRows)
		assert.Equal(t, tc.nulls, diag.nullRows)
		assert.Contains(t, diag.Error(), fmt.Sprintf("%d duplicate-key rows, %d NULL-key rows", tc.dupcnt, tc.nulls))
		assert.Contains(t, diag.Error(), fmt.Sprintf("source table rows %d-%d", tc.first, tc.first+tc.total-1))
		assert.NotContains(t, diag.Error(), "private")
		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, before, after)
		assertNoTmpFiles(t, path)
	}
}

func TestImport_InvariantsTrailerCompletenessAndSizeLimit(t *testing.T) {
	for _, tc := range []struct {
		in      string
		wantErr error
	}{
		{"", ErrDumpNoRows},
		{"<html>503</html>\n", ErrDumpNoRows},
		{"COPY public.derived_video (content_id, dvd_id) FROM stdin;\n\\.\n", ErrDumpNoRows},
		{"COPY public.not_a_dump_table (a) FROM stdin;\n1\n\\.\n", ErrDumpNoRows},
		{"COPY public.derived_actress (id, name_romaji) FROM stdin;\n1\tJane\n\\.\n", ErrDumpNoRows},
		{"COPY public.derived_video (content_id, dvd_id) FROM stdin;\n\\N\tIPX-535\n\\.\n", ErrDumpNonCanonicalID},
		{"COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n", ErrTruncatedDump},
		{"COPY public.derived_video (content_id, runtime_mins) FROM stdin;\n118ipx00535\tunknown\n\\.\n", ErrDumpTypedValue},
		{"COPY public.derived_video (content_id, runtime_mins) FROM stdin;\n118ipx00535\t\n\\.\n", ErrDumpTypedValue},
		{"COPY public.derived_video (content_id, runtime_mins) FROM stdin;\n118ipx00535\t120.5\n\\.\n", ErrDumpTypedValue},
	} {
		path := filepath.Join(t.TempDir(), "out.db")
		_, err := Import(context.Background(), strings.NewReader(tc.in), path, ImportOptions{})
		require.ErrorIs(t, err, tc.wantErr)
		assert.NoFileExists(t, path)
	}
	for _, rt := range []string{"120", "\\N"} {
		_, err := Import(context.Background(), strings.NewReader("COPY public.derived_video (content_id, runtime_mins) FROM stdin;\n118ipx00535\t"+rt+"\n\\.\n"), filepath.Join(t.TempDir(), "ok.db"), ImportOptions{})
		require.NoError(t, err)
	}

	allExtra := "COPY public.derived_actress (id, name_romaji) FROM stdin;\njanedoe\tJane\n\\.\n" +
		"COPY public.derived_maker (id, name_en) FROM stdin;\nm1\tM\n\\.\n" +
		"COPY public.derived_label (id, name_en) FROM stdin;\nl1\tL\n\\.\n" +
		"COPY public.derived_series (id, name_en) FROM stdin;\ns1\tS\n\\.\n" +
		"COPY public.derived_director (id, name_romaji) FROM stdin;\nd1\tD\n\\.\n" +
		"COPY public.derived_category (id, name_en) FROM stdin;\nc1\tC\n\\.\n" +
		"COPY public.derived_video_actress (content_id, actress_id) FROM stdin;\ncontent0000000\tjanedoe\n\\.\n" +
		"COPY public.derived_video_category (content_id, category_id) FROM stdin;\ncontent0000000\tc1\n\\.\n" +
		"COPY public.derived_video_director (content_id, director_id) FROM stdin;\ncontent0000000\td1\n\\.\n"
	mkDump := func(videos int, withTrailer, withExtra bool) string {
		var b strings.Builder
		b.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
		for i := range videos {
			fmt.Fprintf(&b, "content%07d\tDVD-%07d\n", i, i)
		}
		b.WriteString("\\.\n")
		if withExtra {
			b.WriteString(allExtra)
		}
		if withTrailer {
			b.WriteString("COPY public.source_dmm_trailer (content_id, url) FROM stdin;\ncontent0000000\thttps://example/t.mp4\n\\.\n")
		}
		return b.String()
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
	got, err := io.ReadAll(EnforceDumpSizeLimit(strings.NewReader("copy dump bytes"), 16))
	require.NoError(t, err)
	assert.Equal(t, "copy dump bytes", string(got))
	got, err = io.ReadAll(EnforceDumpSizeLimit(strings.NewReader("0123456789abcdef"), 16))
	require.NoError(t, err)
	assert.Equal(t, "0123456789abcdef", string(got))
	_, err = EnforceDumpSizeLimit(zeroNilReader{}, 0).Read(make([]byte, 4))
	require.ErrorIs(t, err, io.EOF)
	got, err = io.ReadAll(EnforceDumpSizeLimit(strings.NewReader("0123456789abcdef"), 8))
	require.ErrorIs(t, err, ErrDumpTooLarge)
	assert.Equal(t, "01234567", string(got))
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
	src, dst := filepath.Join(dir, "new.db"), filepath.Join(dir, "blocked.db")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	require.NoError(t, os.MkdirAll(dst, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "blocker"), []byte("x"), 0o600))
	require.Error(t, ReplaceFile(src, dst))

	dst2 := filepath.Join(dir, "old.db")
	require.NoError(t, os.WriteFile(dst2, []byte("old"), 0o600))
	require.NoError(t, ReplaceFile(src, dst2))
	data, err := os.ReadFile(dst2)
	require.NoError(t, err)
	assert.Equal(t, "new", string(data))
}
