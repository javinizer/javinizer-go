package r18devdump

import (
	"context"
	"crypto/sha256"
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

// A blocked driver rollback makes the cancellation/cleanup ordering observable
// on every OS, rather than relying on Windows file-sharing timing.
func TestImport_CancellationWaitsForRollback(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	releaseRollback := sync.OnceFunc(func() { close(d.releaseRollback) })
	defer releaseRollback()
	entered := make(chan struct{})
	releaseRead := make(chan struct{})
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
	// Force the old implementation's automatic rollback to win before the
	// parser returns. The fixed implementation has no automatic rollback.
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
	require.FileExists(t, path+".tmp", "cleanup must not run while rollback owns the file")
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
	remaining, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	require.Equal(t, original, remaining)
	require.False(t, d.committed, "canceled imports must never commit")
}

func TestImport_CanceledBeforeCommitRollsBack(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d := newImportLifecycleDriver()
	close(d.releaseRollback)
	// Cancel after the final metadata write succeeds, immediately before
	// Import would otherwise commit its transaction.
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
	require.Nil(t, d.beginCtx, "canceled import must not begin a transaction")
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

// Exercise the real SQLite driver as well as the forced lifecycle interleaving.
func TestImport_CanceledStreamCleansUpAndRetries(t *testing.T) {
	path := seedDump(t, "118ipx00535\tIPX-535")
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	data := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00536\tIPX-536\n\\.\n"
	_, err = Import(ctx, &cancelingReader{data: data, cancel: cancel}, path, ImportOptions{})
	require.ErrorIs(t, err, context.Canceled)
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		require.NoFileExists(t, path+suffix)
	}
	remaining, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, remaining)
	result, err := Import(context.Background(), strings.NewReader(data), path, ImportOptions{})
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Rows)
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		require.NoFileExists(t, path+suffix)
	}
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
	return nil, errors.New("unexpected Prepare")
}
func (d *importLifecycleDriver) Close() error { close(d.closed); return nil }
func (d *importLifecycleDriver) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected Begin")
}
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

func TestImportCloseFailurePreservesPublishedDumpAndRetries(t *testing.T) {
	path := seedDump(t, "old00001\tOLD-001")
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	// File.Stat captures the Windows file ID immediately; path-based Stat
	// would resolve it lazily after the import and could mask replacement.
	originalFile, err := os.Open(path)
	require.NoError(t, err)
	originalInfo, statErr := originalFile.Stat()
	closeErr := originalFile.Close()
	require.NoError(t, statErr)
	require.NoError(t, closeErr)
	failure := errors.New("dump connection close failed")
	calls := 0
	beforeSwap, afterSwap := false, false
	const incoming = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nnew00001\tNEW-001\n\\.\n"
	result, err := importWithOpenDB(t.Context(), strings.NewReader(incoming), path, ImportOptions{
		BeforeSwap: func() error { beforeSwap = true; return nil },
		AfterSwap:  func() { afterSwap = true },
	}, func(driverName, dsn string) (*sql.DB, error) {
		calls++
		require.Equal(t, "sqlite3", driverName)
		require.Equal(t, path+".tmp?_journal_mode=WAL&_busy_timeout=5000", dsn)
		return sql.OpenDB(&closeFailureConnector{dsn: dsn, failure: failure}), nil
	})
	require.ErrorIs(t, err, failure)
	require.ErrorContains(t, err, "close temp dump db:")
	require.Equal(t, ImportResult{}, result)
	require.Equal(t, 1, calls)
	require.False(t, beforeSwap)
	require.False(t, afterSwap)
	remaining, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, remaining)
	remainingInfo, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(originalInfo, remainingInfo))
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		require.NoFileExists(t, path+suffix)
	}
	result, err = Import(t.Context(), strings.NewReader(incoming), path, ImportOptions{})
	require.NoError(t, err)
	require.Equal(t, ImportResult{Rows: 1, Path: path}, result)
	store, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	id, err := store.LookupByContentID(t.Context(), "new00001")
	require.NoError(t, err)
	require.Equal(t, "NEW-001", id)
}

// Keep real SQLite transactions, checkpointing and close behavior. Only the
// driver close verdict is fault-injected, through database/sql's supported
// connector boundary, to verify publication never follows a close failure.
type closeFailureConnector struct {
	dsn     string
	failure error
}

func (c *closeFailureConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := (&sqlite3.SQLiteDriver{}).Open(c.dsn)
	if err != nil {
		return nil, err
	}
	return &closeFailureSQLiteConn{SQLiteConn: conn.(*sqlite3.SQLiteConn), failure: c.failure}, nil
}
func (c *closeFailureConnector) Driver() driver.Driver { return &sqlite3.SQLiteDriver{} }

type closeFailureSQLiteConn struct {
	*sqlite3.SQLiteConn
	failure error
}

func (c *closeFailureSQLiteConn) Close() error {
	return errors.Join(c.SQLiteConn.Close(), c.failure)
}

func assertConstraintImportPreservesDump(t *testing.T, invalid, table string) {
	t.Helper()
	path := seedDump(t, "old00001\tOLD-001")
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	old, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = old.Close() })

	var dump strings.Builder
	dump.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := 0; i < importBatchSize; i++ {
		fmt.Fprintf(&dump, "new%05d\tNEW-%05d\n", i, i)
	}
	dump.WriteString("\\.\n" + invalid)
	beforeSwap, afterSwap := false, false
	_, err = Import(context.Background(), strings.NewReader(dump.String()), path, ImportOptions{
		RequireAllRows: true,
		BeforeSwap:     func() error { beforeSwap = true; return nil },
		AfterSwap:      func() { afterSwap = true },
	})
	assert.ErrorIs(t, err, ErrDumpInvalid)
	if err != nil {
		assert.Contains(t, err.Error(), table)
	}
	assert.False(t, beforeSwap, "invalid rows must fail before detaching the working handle")
	assert.False(t, afterSwap)
	after, readErr := os.ReadFile(path)
	require.NoError(t, readErr)
	assert.Equal(t, sha256.Sum256(before), sha256.Sum256(after), "working dump bytes must remain unchanged")
	dvdID, lookupErr := old.LookupByContentID(context.Background(), "old00001")
	assert.NoError(t, lookupErr)
	assert.Equal(t, "OLD-001", dvdID)
	fresh, openErr := Open(path)
	require.NoError(t, openErr)
	defer func() { _ = fresh.Close() }()
	dvdID, lookupErr = fresh.LookupByContentID(context.Background(), "old00001")
	assert.NoError(t, lookupErr)
	assert.Equal(t, "OLD-001", dvdID, "new readers must still find the working dump")
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		assert.NoFileExists(t, path+suffix)
	}
}

func TestImport_RequireAllRowsStillRejectsNoVideos(t *testing.T) {
	path := seedDump(t, "old00001\tOLD-001")
	_, err := Import(context.Background(), strings.NewReader("COPY public.derived_maker (id) FROM stdin;\nid1\n\\.\n"), path, ImportOptions{RequireAllRows: true})
	assert.ErrorIs(t, err, ErrDumpNoRows)
}

var errRowsAffected = errors.New("synthetic RowsAffected failure")

type failedRowsAffected struct{}

func (failedRowsAffected) LastInsertId() (int64, error) { return 0, nil }
func (failedRowsAffected) RowsAffected() (int64, error) { return 1, errRowsAffected }

func TestImport_RejectsRowsAffectedErrorBeforeSwap(t *testing.T) {
	for _, strict := range []bool{false, true} {
		t.Run(fmt.Sprintf("requireAllRows=%t", strict), func(t *testing.T) {
			d := newImportLifecycleDriver()
			d.insertResult = failedRowsAffected{}
			close(d.releaseRollback)
			path := seedDump(t, "old00001\tOLD-001")
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			beforeSwap := false
			_, err = importWithOpenDB(context.Background(), strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\nnew00001\tNEW-001\n\\.\n"), path, ImportOptions{
				RequireAllRows: strict,
				BeforeSwap:     func() error { beforeSwap = true; return nil },
			}, d.open)
			assert.ErrorIs(t, err, errRowsAffected, "an untrusted count cannot authorize installation even if it equals the batch size")
			assert.NotErrorIs(t, err, ErrDumpInvalid, "driver count failures are import failures, not invalid input")
			assert.False(t, beforeSwap)
			assert.False(t, d.committed)
			waitLifecycle(t, d.rollbackStarted)
			waitLifecycle(t, d.closed)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				assert.NoFileExists(t, path+suffix)
			}
		})
	}
}

func TestImport_OptionalNullsAndEscapedNullTextRemainValid(t *testing.T) {
	dump := "COPY public.derived_video (content_id, dvd_id, runtime_mins, title_en, title_ja) FROM stdin;\n" +
		"new00001\t\\N\t\\N\t\\N\t\\\\N\n\\.\n" +
		"COPY public.source_dmm_trailer (content_id, url) FROM stdin;\nnew00001\t\\N\n\\.\n" +
		"COPY public.derived_video_actress (content_id, actress_id, ordinality, release_date) FROM stdin;\nnew00001\tactress1\t\\N\t\\N\n\\.\n" +
		"COPY public.derived_video_category (content_id, category_id, release_date) FROM stdin;\nnew00001\tcategory1\t\\N\n\\.\n" +
		"COPY public.derived_video_director (content_id, director_id) FROM stdin;\nnew00001\tdirector1\n\\.\n"
	path := filepath.Join(t.TempDir(), "out.db")
	result, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{})
	require.NoError(t, err, "optional NULL values and absent entity blocks remain legal in tiny dumps")
	require.EqualValues(t, 1, result.Rows)
	store, err := Open(path)
	require.NoError(t, err)
	defer func() { _ = store.Close() }()
	var nullDVD, nullRuntime, nullTitle bool
	var literal string
	require.NoError(t, store.db.QueryRow("SELECT dvd_id IS NULL, runtime_mins IS NULL, title_en IS NULL, title_ja FROM videos").Scan(&nullDVD, &nullRuntime, &nullTitle, &literal))
	assert.True(t, nullDVD)
	assert.True(t, nullRuntime)
	assert.True(t, nullTitle)
	assert.Equal(t, `\N`, literal, "escaped COPY text must not become SQL NULL")
	for _, query := range []string{
		"SELECT url IS NULL FROM trailers",
		"SELECT ordinality IS NULL AND release_date IS NULL FROM video_actresses",
		"SELECT release_date IS NULL FROM video_categories",
		"SELECT count(*) = 1 FROM video_directors",
	} {
		var ok bool
		require.NoError(t, store.db.QueryRow(query).Scan(&ok))
		assert.True(t, ok, query)
	}
}

func TestImport_RejectsCOPYFieldCountBeforeSwap(t *testing.T) {
	for _, strict := range []bool{false, true} {
		for table, schema := range tableSchema {
			for _, shape := range []struct{ name, row string }{
				{"missing", "new00001"},
				{"excess", "new00001\tNEW-001\textra"},
			} {
				t.Run(fmt.Sprintf("strict_%t/%s/%s", strict, table, shape.name), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					path := seedDump(t, "old00001\tOLD-001")
					before, err := os.ReadFile(path)
					require.NoError(t, err)
					old, err := Open(path)
					require.NoError(t, err)
					t.Cleanup(func() { _ = old.Close() })
					dump := fmt.Sprintf("COPY public.%s (%s) FROM stdin;\n%s\n\\.\n", table, strings.Join(schema.columns[:2], ", "), shape.row)
					if table != derivedVideoTable {
						dump = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nnew00001\tNEW-001\n\\.\n" + dump
					}
					beforeSwap, afterSwap := false, false
					_, err = Import(ctx, strings.NewReader(dump), path, ImportOptions{
						RequireAllRows: strict,
						BeforeSwap:     func() error { beforeSwap = true; return nil },
						AfterSwap:      func() { afterSwap = true },
					})
					require.ErrorIs(t, err, ErrDumpInvalid)
					require.Contains(t, err.Error(), table)
					require.Contains(t, err.Error(), fmt.Sprintf("%d values for 2 columns", len(strings.Split(shape.row, "\t"))))
					assert.False(t, beforeSwap)
					assert.False(t, afterSwap)
					after, err := os.ReadFile(path)
					require.NoError(t, err)
					assert.Equal(t, sha256.Sum256(before), sha256.Sum256(after))
					dvdID, err := old.LookupByContentID(ctx, "old00001")
					require.NoError(t, err)
					assert.Equal(t, "OLD-001", dvdID)
					for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
						assert.NoFileExists(t, path+suffix)
					}
				})
			}
		}
	}
}

func TestImport_BatchDiagnosticCountsAndPositions(t *testing.T) {
	var videos strings.Builder
	videos.WriteString("COPY public.derived_video (content_id, dvd_id, service_code, title_en) FROM stdin;\n")
	for i := 0; i < 33; i++ {
		fmt.Fprintf(&videos, "privatekey%03d\tPRIVATE-%03d\tdigital\tprivate title\n", i, i)
	}
	for i := 0; i < 7; i++ {
		fmt.Fprintf(&videos, "privatekey%03d\tPRIVATE-%03d\tdigital\tprivate alternate title\n", i, i)
	}
	videos.WriteString("\\.\n")

	var earlier strings.Builder
	earlier.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := 0; i < importBatchSize; i++ {
		fmt.Fprintf(&earlier, "privatekey%03d\tPRIVATE-%03d\n", i, i)
	}
	earlier.WriteString("\\.\nCOPY public.derived_video (content_id, dvd_id) FROM stdin;\nprivatekey000\tOTHER-001\nprivatekey000\tOTHER-002\n\\.\n")

	for _, tc := range []struct {
		name, dump, table, keys string
		first, total, stored    int64
		nulls, duplicates       int64
	}{
		{"same composite key batch", videos.String(), derivedVideoTable, "content_id+service_code", 1, 40, 33, 0, 7},
		{"across batches and blocks", earlier.String(), derivedVideoTable, "content_id+service_code", 41, 2, 0, 0, 2},
		{"NULL and duplicate entity keys", oneRowDump +
			"COPY public.derived_actress (name_romaji, id) FROM stdin;\nprivate name\tprivatekey\nprivate name\t\\N\nprivate other name\tprivatekey\nprivate name\t\\N\n\\.\n",
			"derived_actress", "id", 1, 4, 1, 2, 1},
		{"missing required column", oneRowDump +
			"COPY public.derived_category (name_en) FROM stdin;\nprivate name\n\\.\n",
			"derived_category", "id", 1, 1, 0, 1, 0},
		{"composite key", oneRowDump +
			"COPY public.derived_video_actress (content_id, actress_id, ordinality) FROM stdin;\nprivatekey\tprivateactress\t1\nprivatekey\tprivateactress\t2\nprivatekey\t\\N\t\\N\n\\.\n",
			derivedVideoActressTable, "content_id+actress_id", 1, 3, 1, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := seedDump(t, "old00001\tOLD-001")
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			swapped := false
			_, err = Import(context.Background(), strings.NewReader(tc.dump), path, ImportOptions{
				RequireAllRows: true,
				BeforeSwap:     func() error { swapped = true; return nil },
			})
			require.ErrorIs(t, err, ErrDumpInvalid)
			var diagnostic *ImportBatchError
			require.ErrorAs(t, err, &diagnostic)
			assert.Equal(t, tc.table, diagnostic.table)
			assert.Equal(t, tc.keys, strings.Join(diagnostic.keyColumns, "+"))
			assert.Equal(t, tc.first, diagnostic.firstRow)
			assert.Equal(t, tc.total, diagnostic.totalRows)
			assert.Equal(t, tc.stored, diagnostic.storedRows)
			assert.Equal(t, tc.nulls, diagnostic.nullRows)
			assert.Contains(t, diagnostic.Error(), fmt.Sprintf("%d duplicate-key rows, %d NULL-key rows", tc.duplicates, tc.nulls))
			assert.Contains(t, diagnostic.Error(), fmt.Sprintf("source table rows %d-%d", tc.first, tc.first+tc.total-1))
			assert.Contains(t, diagnostic.Error(), "key columns: "+tc.keys)
			assert.NotContains(t, diagnostic.Error(), "private")
			assert.NotContains(t, diagnostic.Error(), "PRIVATE")
			assert.NotContains(t, diagnostic.Error(), "OTHER")
			assert.False(t, swapped)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				assert.NoFileExists(t, path+suffix)
			}
		})
	}
}

func TestImportOpenFailurePreservesPublishedDumpAndRetries(t *testing.T) {
	path := seedDump(t, "old00001\tOLD-001")
	original, err := os.ReadFile(path)
	require.NoError(t, err)
	originalInfo, err := os.Stat(path)
	require.NoError(t, err)
	failure := errors.New("dump connection unavailable")
	calls := 0
	beforeSwap, afterSwap := false, false
	const incoming = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nnew00001\tNEW-001\n\\.\n"
	result, err := importWithOpenDB(t.Context(), strings.NewReader(incoming), path, ImportOptions{
		BeforeSwap: func() error { beforeSwap = true; return nil },
		AfterSwap:  func() { afterSwap = true },
	}, func(driverName, dsn string) (*sql.DB, error) {
		calls++
		require.Equal(t, "sqlite3", driverName)
		require.Equal(t, path+".tmp?_journal_mode=WAL&_busy_timeout=5000", dsn)
		return nil, failure
	})
	require.ErrorIs(t, err, failure)
	require.ErrorContains(t, err, "open temp dump db:")
	require.Equal(t, ImportResult{}, result)
	require.Equal(t, 1, calls)
	require.False(t, beforeSwap)
	require.False(t, afterSwap)
	remaining, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, original, remaining)
	remainingInfo, err := os.Stat(path)
	require.NoError(t, err)
	require.True(t, os.SameFile(originalInfo, remainingInfo))
	for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
		require.NoFileExists(t, path+suffix)
	}
	result, err = Import(t.Context(), strings.NewReader(incoming), path, ImportOptions{})
	require.NoError(t, err)
	require.Equal(t, ImportResult{Rows: 1, Path: path}, result)
	store, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	id, err := store.LookupByContentID(t.Context(), "new00001")
	require.NoError(t, err)
	require.Equal(t, "NEW-001", id)
}

func TestImportSQLiteAuthorizationFailurePreservesPublishedDump(t *testing.T) {
	for _, tc := range []struct {
		name         string
		action       int
		argument     string
		errorContext string
	}{
		{"begin", sqlite3.SQLITE_TRANSACTION, "BEGIN", "begin tx:"},
		{"commit", sqlite3.SQLITE_TRANSACTION, "COMMIT", "commit:"},
		{"checkpoint", sqlite3.SQLITE_PRAGMA, "wal_checkpoint", "wal checkpoint:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := seedDump(t, "old00001\tOLD-001")
			original, err := os.ReadFile(path)
			require.NoError(t, err)
			originalInfo, err := os.Stat(path)
			require.NoError(t, err)
			const incoming = "COPY public.derived_video (content_id, dvd_id) FROM stdin;\nnew00001\tNEW-001\n\\.\n"
			denied := 0
			// Inject a supported SQLite authorization error on the real connection.
			// All schema/data operations and rollback remain real SQLite operations.
			open := func(driverName, dsn string) (*sql.DB, error) {
				db, err := sql.Open(driverName, dsn)
				if err != nil {
					return nil, err
				}
				t.Cleanup(func() { _ = db.Close() })
				db.SetMaxOpenConns(1)
				db.SetMaxIdleConns(1)
				conn, err := db.Conn(t.Context())
				if err != nil {
					_ = db.Close()
					return nil, err
				}
				err = conn.Raw(func(raw any) error {
					raw.(*sqlite3.SQLiteConn).RegisterAuthorizer(func(action int, argument, _, _ string) int {
						if action == tc.action && argument == tc.argument {
							denied++
							return sqlite3.SQLITE_DENY
						}
						return sqlite3.SQLITE_OK
					})
					return nil
				})
				closeErr := conn.Close()
				if err != nil {
					_ = db.Close()
					return nil, err
				}
				if closeErr != nil {
					_ = db.Close()
					return nil, closeErr
				}
				return db, nil
			}
			beforeSwap, afterSwap := false, false
			result, err := importWithOpenDB(t.Context(), strings.NewReader(incoming), path, ImportOptions{
				BeforeSwap: func() error { beforeSwap = true; return nil },
				AfterSwap:  func() { afterSwap = true },
			}, open)
			require.ErrorContains(t, err, tc.errorContext)
			var sqliteErr sqlite3.Error
			require.ErrorAs(t, err, &sqliteErr)
			require.Equal(t, sqlite3.ErrAuth, sqliteErr.Code)
			require.Equal(t, 1, denied)
			require.Equal(t, ImportResult{}, result)
			require.False(t, beforeSwap, "failed preparation must not detach the published dump")
			require.False(t, afterSwap)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				require.NoFileExists(t, path+suffix)
			}
			remaining, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, original, remaining)
			remainingInfo, err := os.Stat(path)
			require.NoError(t, err)
			require.True(t, os.SameFile(originalInfo, remainingInfo))
			require.Equal(t, originalInfo.Mode().Perm(), remainingInfo.Mode().Perm())
			old, err := Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = old.Close() })
			id, err := old.LookupByContentID(t.Context(), "old00001")
			require.NoError(t, err)
			require.Equal(t, "OLD-001", id)
			require.NoError(t, old.Close()) // Release the published handle before retry on Windows.

			result, err = Import(t.Context(), strings.NewReader(incoming), path, ImportOptions{})
			require.NoError(t, err)
			require.Equal(t, ImportResult{Rows: 1, Path: path}, result)
			for _, suffix := range []string{".tmp", ".tmp-wal", ".tmp-shm"} {
				require.NoFileExists(t, path+suffix)
			}
			fresh, err := Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { _ = fresh.Close() })
			id, err = fresh.LookupByContentID(t.Context(), "new00001")
			require.NoError(t, err)
			require.Equal(t, "NEW-001", id)
			id, err = fresh.LookupByContentID(t.Context(), "old00001")
			require.ErrorIs(t, err, models.ErrDumpMiss)
			require.Empty(t, id, "successful retry must replace, not append to, the old dump")
		})
	}
}

func TestImport_RejectsNoRecognizedRows(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantErr error
	}{
		{"empty input", "", ErrDumpNoRows},
		{"garbage text", "<html><body>503 Service Unavailable</body></html>\n", ErrDumpNoRows},
		{"copy header zero rows", "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n\\.\n", ErrDumpNoRows},
		{"unknown table with rows", "COPY public.not_a_dump_table (a) FROM stdin;\n1\n2\n\\.\n", ErrDumpNoRows},
		// Codex round on #273: rows only for a non-video table are desynced
		// garbage, not a dump — reject them like other tableless inputs.
		{"non-video table rows only", "COPY public.derived_actress (id, name_romaji) FROM stdin;\n1\tJane\n\\.\n", ErrDumpNoRows},
		// A NULL content_id is rejected before insertion, even when it is
		// the only video row and would also violate the nonempty invariant.
		{"null content_id row rejected", "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n\\N\tIPX-535\n\\.\n", ErrDumpNonCanonicalID},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.db")
			_, err := Import(context.Background(), strings.NewReader(tc.in), path, ImportOptions{})
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.wantErr)
			_, statErr := os.Stat(path)
			assert.True(t, os.IsNotExist(statErr), "no sidecar file may be installed on invariant failure")
		})
	}
}

func TestImport_ErrorsOnEOFFInsideCopyBlock(t *testing.T) {
	// A gzip-valid but SQL-truncated dump: rows stream fine but the COPY block
	// never terminates — without this check the partial database would install
	// as if complete.
	path := filepath.Join(t.TempDir(), "out.db")
	_, err := Import(context.Background(), strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n"), path, ImportOptions{})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrTruncatedDump), "want ErrTruncatedDump, got %v", err)
	_, statErr := os.Stat(path)
	assert.True(t, os.IsNotExist(statErr))

	// Sanctioned termination path still imports fine.
	path2 := filepath.Join(t.TempDir(), "ok.db")
	_, err = Import(context.Background(), strings.NewReader("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"), path2, ImportOptions{})
	require.NoError(t, err)
}

func TestImport_TypedValues(t *testing.T) {
	cases := []struct {
		name    string
		runtime string // COPY-level text value for runtime_mins (\\N = NULL)
		wantErr error
	}{
		{"integer ok", "120", nil},
		{"null ok", "\\N", nil},
		{"text rejected", "unknown", ErrDumpTypedValue},
		{"empty rejected", "", ErrDumpTypedValue},
		{"float rejected", "120.5", ErrDumpTypedValue},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "out.db")
			dump := "COPY public.derived_video (content_id, runtime_mins) FROM stdin;\n118ipx00535\t" + tc.runtime + "\n\\.\n"
			_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{})
			if tc.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.True(t, errors.Is(err, ErrDumpTypedValue), "want ErrDumpTypedValue, got %v", err)
			_, statErr := os.Stat(path)
			assert.True(t, os.IsNotExist(statErr), "no sidecar may be installed on a typed-value failure")
		})
	}
}

func TestImport_TrailerCompletenessInvariant(t *testing.T) {
	dumpVideoBlock := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n"
	dumpTrailerBlock := "COPY public.source_dmm_trailer (content_id, url) FROM stdin;\n"
	allExtra := []string{
		"COPY public.derived_actress (id, name_romaji) FROM stdin;\njanedoe\tJane Doe\n\\.\n",
		"COPY public.derived_maker (id, name_en) FROM stdin;\nm1\tMaker\n\\.\n",
		"COPY public.derived_label (id, name_en) FROM stdin;\nl1\tLabel\n\\.\n",
		"COPY public.derived_series (id, name_en) FROM stdin;\ns1\tSeries\n\\.\n",
		"COPY public.derived_director (id, name_romaji) FROM stdin;\nd1\tDir\n\\.\n",
		"COPY public.derived_category (id, name_en) FROM stdin;\nc1\tCat\n\\.\n",
		"COPY public.derived_video_actress (content_id, actress_id) FROM stdin;\ncontent0000000\tjanedoe\n\\.\n",
		"COPY public.derived_video_category (content_id, category_id) FROM stdin;\ncontent0000000\tc1\n\\.\n",
		"COPY public.derived_video_director (content_id, director_id) FROM stdin;\ncontent0000000\td1\n\\.\n",
	}

	mkDump := func(videos int, withTrailer, allBlocks bool) string {
		var b strings.Builder
		b.WriteString(dumpVideoBlock)
		for i := 0; i < videos; i++ {
			fmt.Fprintf(&b, "content%07d\tDVD-%07d\n", i, i)
		}
		b.WriteString("\\.\n")
		if allBlocks {
			for _, blk := range allExtra {
				b.WriteString(blk)
			}
		}
		if withTrailer {
			b.WriteString(dumpTrailerBlock + "content0000000\thttps://example/t.mp4\n\\.\n")
		}
		return b.String()
	}

	t.Run("production-scale without trailer rejected", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.db")
		_, err := Import(context.Background(), strings.NewReader(mkDump(1500, false, true)), path, ImportOptions{})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrTruncatedDump))
	})

	t.Run("production-scale with trailer but missing entity blocks rejected", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.db")
		_, err := Import(context.Background(), strings.NewReader(mkDump(1500, true, false)), path, ImportOptions{})
		require.Error(t, err)
		assert.True(t, errors.Is(err, ErrTruncatedDump))
		assert.Contains(t, err.Error(), "derived_actress")
	})

	t.Run("production-scale with all blocks accepted", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.db")
		_, err := Import(context.Background(), strings.NewReader(mkDump(1500, true, true)), path, ImportOptions{})
		require.NoError(t, err)
	})

	t.Run("small dumps remain exempt", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "out.db")
		_, err := Import(context.Background(), strings.NewReader(mkDump(1, false, false)), path, ImportOptions{})
		require.NoError(t, err)
	})
}
func TestReplaceFile_BothRenamesFail(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("fallback-only error path; POSIX rename fails once directly")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "new.db")
	dst := filepath.Join(dir, "blocked.db")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	// Non-empty directory: direct rename fails AND Remove refuses it.
	require.NoError(t, os.MkdirAll(dst, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dst, "blocker"), []byte("x"), 0o600))
	err := ReplaceFile(src, dst)
	require.Error(t, err)
}

func TestReplaceFile_OverwriteExistingDestination_Windows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("POSIX stays on plain os.Rename; this side effect is Windows-only")
	}
	// dst exists and gets replaced via MoveFileEx(REPLACE_EXISTING) — the
	// customer case this helper was added for.
	dir := t.TempDir()
	src := filepath.Join(dir, "new.db")
	dst := filepath.Join(dir, "old.db")
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o600))
	require.NoError(t, os.WriteFile(dst, []byte("old"), 0o600))
	require.NoError(t, ReplaceFile(src, dst))
	data, err := os.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "new", string(data))
}

func TestEnforceDumpSizeLimit(t *testing.T) {
	// Snapshot the ceiling's constant — this is the receive-time policy value.
	require.Positive(t, MaxDecompressedDumpBytes)

	t.Run("content within the limit reads cleanly", func(t *testing.T) {
		r := EnforceDumpSizeLimit(strings.NewReader("copy dump bytes"), 16)
		buf := make([]byte, 10)
		var got []byte
		for {
			n, err := r.Read(buf)
			got = append(got, buf[:n]...)
			if err != nil {
				require.ErrorIs(t, err, io.EOF)
				break
			}
		}
		assert.Contains(t, string(got), "copy dum", "reads up to the cap should all succeed")
	})

	t.Run("exactly at the limit reads to clean EOF", func(t *testing.T) {
		r := EnforceDumpSizeLimit(strings.NewReader("0123456789abcdef"), 16)
		buf := make([]byte, 16)
		var got []byte
		var finalErr error
		for finalErr == nil {
			n, err := r.Read(buf)
			got = append(got, buf[:n]...)
			finalErr = err
		}
		require.ErrorIs(t, finalErr, io.EOF)
		assert.Equal(t, "0123456789abcdef", string(got))
	})

	t.Run("inner reader returning zero-nil normalizes to EOF", func(t *testing.T) {
		// Codex: after the cap endpoint probe fires, a misbehaving inner reader
		// returning (0, nil) must not mask the clean-EOF tell to the caller.
		r := EnforceDumpSizeLimit(zeroNilReader{}, 0)
		_, err := r.Read(make([]byte, 4))
		require.ErrorIs(t, err, io.EOF)
	})

	t.Run("crossing the limit fails with the sentinel and keeps partial data", func(t *testing.T) {
		r := EnforceDumpSizeLimit(strings.NewReader("0123456789abcdef"), 8)
		buf := make([]byte, 16)
		var got []byte
		var finalErr error
		for finalErr == nil {
			n, err := r.Read(buf)
			got = append(got, buf[:n]...)
			finalErr = err
		}
		require.ErrorIs(t, finalErr, ErrDumpTooLarge)
		assert.Equal(t, "01234567", string(got))
	})

	t.Run("import stops with a classified too-large error against the tiny cap", func(t *testing.T) {
		// exercises the Import integration (fsTagReader → ErrDumpTooLarge →
		// validation classification) without generating GBs of data.
		var body strings.Builder
		body.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n")
		_, err := Import(context.Background(), EnforceDumpSizeLimit(strings.NewReader(body.String()), 8), filepath.Join(t.TempDir(), "x.db"), ImportOptions{})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrDumpTooLarge)
	})
}

type zeroNilReader struct{}

func (zeroNilReader) Read([]byte) (int, error) { return 0, nil }
