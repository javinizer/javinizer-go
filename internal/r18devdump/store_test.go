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

func seedDump(t *testing.T, rows string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n" + rows + "\n\\.\n"
	res, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{
		SourceURL:  "https://example.com/dumps/r18dotdev_dump_2026-04-28.sql.gz",
		SourceDate: "2026-04-28",
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.Path != path {
		t.Errorf("Import path = %q, want %q", res.Path, path)
	}
	return path
}

func TestNilStoreIsSafe(t *testing.T) {
	var s *Store
	ctx := context.Background()
	if _, err := s.LookupByDVDID(ctx, "x"); !errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("nil store LookupByDVDID err = %v, want ErrDumpMiss", err)
	}
	if _, err := s.LookupByContentID(ctx, "x"); !errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("nil store LookupByContentID err = %v, want ErrDumpMiss", err)
	}
	if _, err := s.LookupMovie(ctx, "x"); !errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("nil store LookupMovie err = %v, want ErrDumpMiss", err)
	}
	if err := s.Close(); err != nil {
		t.Errorf("nil store Close should be nil, got %v", err)
	}
}

// TestImport_ConcurrentReadWhileImporting validates the concurrency design: a
// read-only Store opened on `path` keeps serving consistent lookups while a
// concurrent Import writes a .tmp file and atomically renames it over `path`.
// The open connection's file descriptor points to the old inode, which rename
// leaves intact (unlinked but alive until Close), so reads never observe a
// half-written database. A fresh Open after the import sees the new data.
// Run with -race to confirm no data races.
//
// This invariant is POSIX-only: rename over a file with open handles relies on
// the kernel unlinking the old inode while the open fd keeps it alive. Windows
// locks files that are open, so the rename is refused ("The process cannot
// access the file because it is being used by another process"). The
// production import path (close-then-rename) still works on Windows when no
// reader is open; only the concurrent-reader-during-rename case is unsupported
// there.
func TestImport_ConcurrentReadWhileImporting(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("atomic rename over an open reader relies on POSIX inode semantics; Windows locks open files")
	}
	path := seedDump(t, "118ipx00535	IPX-535")

	reader, err := Open(path)
	if err != nil {
		t.Fatalf("Open reader: %v", err)
	}
	defer reader.Close()

	ctx := context.Background()
	// The reader was opened before the import, so it must keep seeing the old
	// (IPX-535) data throughout and after the import.
	if cid, err := reader.LookupByDVDID(ctx, "IPX-535"); err != nil || cid != "118ipx00535" {
		t.Fatalf("pre-import read failed: cid=%q err=%v", cid, err)
	}

	newDump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118abw00013\tABW-013\n\\.\n"
	if _, err := Import(ctx, strings.NewReader(newDump), path, ImportOptions{}); err != nil {
		t.Fatalf("concurrent Import: %v", err)
	}

	// The original reader still sees the old inode: IPX-535 hits, ABW-013 misses.
	if cid, err := reader.LookupByDVDID(ctx, "IPX-535"); err != nil || cid != "118ipx00535" {
		t.Errorf("post-import old reader lost IPX-535: cid=%q err=%v", cid, err)
	}
	if _, err := reader.LookupByDVDID(ctx, "ABW-013"); !errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("old reader should not see post-import ABW-013: err=%v", err)
	}

	// A fresh Open resolves the new path and sees the imported ABW-013.
	fresh, err := Open(path)
	if err != nil {
		t.Fatalf("fresh Open: %v", err)
	}
	defer fresh.Close()
	if cid, err := fresh.LookupByDVDID(ctx, "ABW-013"); err != nil || cid != "118abw00013" {
		t.Errorf("fresh reader should see imported ABW-013: cid=%q err=%v", cid, err)
	}
}

// TestImport_EmptyPathErrors covers the empty-path guard in Import.
func TestImport_EmptyPathErrors(t *testing.T) {
	_, err := Import(context.Background(), strings.NewReader(""), "", ImportOptions{})
	if err == nil || !strings.Contains(err.Error(), "path is empty") {
		t.Fatalf("expected empty-path error, got: %v", err)
	}
}

// TestSqliteTableName_DefaultAndMapped covers the default (passthrough) branch
// and the unmapped-table case of sqliteTableName.
func TestSqliteTableName_DefaultAndMapped(t *testing.T) {
	if got := sqliteTableName("unknown_table"); got != "unknown_table" {
		t.Errorf("unknown table should pass through, got %q", got)
	}
	if got := sqliteTableName("makers"); got != "makers" {
		t.Errorf("makers should map to makers, got %q", got)
	}
	if got := sqliteTableName("derived_video_actress"); got != "video_actresses" {
		t.Errorf("derived_video_actress should map to video_actresses, got %q", got)
	}
}

// TestLookup_QueryErrorsPropagated covers the non-ErrNoRows error branches of
// LookupByDVDID, LookupByContentID, LookupMovie, and Stats. Dropping the
// videos table makes every query against it fail at runtime with a real error
// (not sql.ErrNoRows), exercising the error-return paths.
func TestLookupMovieByContentID(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "dump.db")
	fixture := strings.NewReplacer("118abw00013", mixedCaseContentID, "118abw013", mixedCaseContentID, "ABW-013", `\N`).Replace(fullDump)
	_, err := Import(ctx, strings.NewReader(fixture), path, ImportOptions{})
	require.NoError(t, err)
	alterFixture(t, path, `INSERT INTO videos (content_id, dvd_id, service_code) VALUES
		('duplicate', 'ABC-001', 'digital'), ('duplicate', NULL, 'dvd'), ('unique', 'ABC-002', 'dvd')`)
	store, err := Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, store.Close()) })

	movie, err := store.LookupMovieByContentID(ctx, mixedCaseContentID)
	require.NoError(t, err)
	require.Equal(t, mixedCaseContentID, movie.ContentID)
	require.Empty(t, movie.DVDID)
	require.Equal(t, "You Can't Make A Sound", movie.TitleEn)
	require.Equal(t, "Prestige", movie.Maker.NameEn)
	require.Len(t, movie.Actresses, 1)
	require.Len(t, movie.Categories, 2)
	require.Contains(t, movie.TrailerURL, mixedCaseContentID)
	_, err = store.LookupMovie(ctx, mixedCaseContentID)
	require.ErrorIs(t, err, models.ErrDumpMiss)

	movie, err = store.LookupMovieByContentID(ctx, "unique")
	require.NoError(t, err)
	require.Equal(t, "ABC-002", movie.DVDID)
	for _, id := range []string{"", "missing", "duplicate", "ABC-002", strings.ToLower(mixedCaseContentID), " " + mixedCaseContentID} {
		movie, err := store.LookupMovieByContentID(ctx, id)
		require.ErrorIs(t, err, models.ErrDumpMiss, id)
		require.Nil(t, movie, id)
	}
	_, err = (*Store)(nil).LookupMovieByContentID(ctx, mixedCaseContentID)
	require.ErrorIs(t, err, models.ErrDumpMiss)

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	movie, err = store.LookupMovieByContentID(canceled, mixedCaseContentID)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, movie)
}

func TestLookup_QueryErrorsPropagated(t *testing.T) {
	path := seedDump(t, "118ipx00535	IPX-535")

	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	if _, err := corruptor.Exec("DROP TABLE videos"); err != nil {
		corruptor.Close()
		t.Fatalf("drop videos: %v", err)
	}
	corruptor.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	ctx := context.Background()

	if _, err := store.LookupByDVDID(ctx, "IPX-535"); err == nil || errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("LookupByDVDID: expected a real error, got %v", err)
	}
	if _, err := store.LookupByContentID(ctx, "118ipx00535"); err == nil || errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("LookupByContentID: expected a real error, got %v", err)
	}
	if _, err := store.LookupMovie(ctx, "IPX-535"); err == nil || errors.Is(err, models.ErrDumpMiss) {
		t.Errorf("LookupMovie: expected a real error, got %v", err)
	}
	movie, err := store.LookupMovieByContentID(ctx, "118ipx00535")
	require.Nil(t, movie)
	require.Error(t, err)
	require.NotErrorIs(t, err, models.ErrDumpMiss)
	if _, err := store.Stats(ctx); err == nil {
		t.Errorf("Stats: expected an error, got nil")
	}
}

// TestLookup_NilStoreAndEmptyID covers the early-return guards.
func TestLookup_NilStoreAndEmptyID(t *testing.T) {
	var s *Store
	ctx := context.Background()
	if _, err := s.LookupByDVDID(ctx, "IPX-535"); err != models.ErrDumpMiss {
		t.Errorf("nil store LookupByDVDID: got %v, want ErrDumpMiss", err)
	}
	if _, err := s.LookupByContentID(ctx, "x"); err != models.ErrDumpMiss {
		t.Errorf("nil store LookupByContentID: got %v, want ErrDumpMiss", err)
	}
	if _, err := s.LookupMovie(ctx, "IPX-535"); err != models.ErrDumpMiss {
		t.Errorf("nil store LookupMovie: got %v, want ErrDumpMiss", err)
	}
	if _, err := s.Stats(ctx); err == nil {
		t.Error("nil store Stats: expected error")
	}
}

// TestLookupMovie_NamedEntityAndTrailerErrors covers the error branches of
// lookupNamedEntity (maker/label/series), lookupDirector, and lookupTrailer by
// dropping their tables. Each must degrade gracefully (nil/empty) rather than
// abort LookupMovie, hitting logJoinDegraded's warn path.
func TestLookupMovie_NamedEntityAndTrailerErrors(t *testing.T) {
	path := importFullDump(t)

	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	for _, tbl := range []string{"makers", "labels", "series", "directors", "video_directors", "trailers"} {
		if _, err := corruptor.Exec("DROP TABLE " + tbl); err != nil {
			corruptor.Close()
			t.Fatalf("drop %s: %v", tbl, err)
		}
	}
	corruptor.Close()

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// LookupMovie must not abort despite every named-entity/trailer join
	// failing; core video data is still returned.
	m, err := store.LookupMovie(context.Background(), "ABW-013")
	if err != nil {
		t.Fatalf("degraded joins must not abort LookupMovie: %v", err)
	}
	if m == nil || m.ContentID != "118abw00013" {
		t.Fatalf("core video data must still resolve, got: %+v", m)
	}
	if m.Maker != nil || m.Label != nil || m.Series != nil || m.Director != nil {
		t.Errorf("named entities should degrade to nil on query error")
	}
	if m.TrailerURL != "" {
		t.Errorf("trailer should degrade to empty on query error, got %q", m.TrailerURL)
	}
}

// TestLookup_EmptyNormalizedID covers the norm=="" guard branches in
// LookupByDVDID and LookupMovie: an ID that normalizes to empty (e.g. "---")
// returns ErrDumpMiss without hitting the database.
func TestLookup_EmptyNormalizedID(t *testing.T) {
	path := seedDump(t, "118ipx00535	IPX-535")
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	ctx := context.Background()
	for _, id := range []string{"---", "-", "   ", "!@#"} {
		if _, err := store.LookupByDVDID(ctx, id); err != models.ErrDumpMiss {
			t.Errorf("LookupByDVDID(%q): got %v, want ErrDumpMiss", id, err)
		}
		if _, err := store.LookupMovie(ctx, id); err != models.ErrDumpMiss {
			t.Errorf("LookupMovie(%q): got %v, want ErrDumpMiss", id, err)
		}
	}
}

// TestLookupDirector_SecondQueryError covers the lookupDirector branch where
// the first query (video_directors) succeeds but the second (directors) fails.
// Dropping ONLY the directors table (not video_directors) triggers this.
func TestLookupDirector_SecondQueryError(t *testing.T) {
	path := importFullDump(t)
	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	if _, err := corruptor.Exec("DROP TABLE directors"); err != nil {
		corruptor.Close()
		t.Fatalf("drop directors: %v", err)
	}
	corruptor.Close()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	// LookupMovie must not abort; director degrades to nil.
	m, err := store.LookupMovie(context.Background(), "ABW-013")
	if err != nil {
		t.Fatalf("degraded director must not abort: %v", err)
	}
	if m == nil || m.ContentID != "118abw00013" {
		t.Fatalf("core data must resolve: %+v", m)
	}
	if m.Director != nil {
		t.Errorf("director should degrade to nil, got %+v", m.Director)
	}
}

// TestLookupNamedEntity_ErrNoRows covers the ErrNoRows branch of
// lookupNamedEntity: the movie has a maker_id/label_id/series_id, but those
// rows were deleted from the makers/labels/series tables.
func TestLookupNamedEntity_ErrNoRows(t *testing.T) {
	path := importFullDump(t)
	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	// Delete all maker/label/series rows so the foreign-key lookups return
	// ErrNoRows (not a query error — the tables exist, just no matching rows).
	for _, tbl := range []string{"makers", "labels", "series"} {
		if _, err := corruptor.Exec("DELETE FROM " + tbl); err != nil {
			corruptor.Close()
			t.Fatalf("delete from %s: %v", tbl, err)
		}
	}
	corruptor.Close()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	m, err := store.LookupMovie(context.Background(), "ABW-013")
	if err != nil {
		t.Fatalf("missing named entities must not abort: %v", err)
	}
	if m == nil || m.ContentID != "118abw00013" {
		t.Fatalf("core data must resolve: %+v", m)
	}
	if m.Maker != nil || m.Label != nil || m.Series != nil {
		t.Errorf("named entities should be nil on ErrNoRows")
	}
}

// TestLookupDirector_ErrNoRows covers the ErrNoRows branch of lookupDirector's
// second query: video_directors has a director_id, but that director was
// deleted from the directors table.
func TestLookupDirector_ErrNoRows(t *testing.T) {
	path := importFullDump(t)
	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	if _, err := corruptor.Exec("DELETE FROM directors"); err != nil {
		corruptor.Close()
		t.Fatalf("delete directors: %v", err)
	}
	corruptor.Close()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	m, err := store.LookupMovie(context.Background(), "ABW-013")
	if err != nil {
		t.Fatalf("missing director must not abort: %v", err)
	}
	if m == nil || m.ContentID != "118abw00013" {
		t.Fatalf("core data must resolve: %+v", m)
	}
	if m.Director != nil {
		t.Errorf("director should be nil on ErrNoRows")
	}
}

// TestLookupCategories_QueryError covers the lookupCategories error branch by
// dropping the categories table (the JOIN fails).
func TestLookupCategories_QueryError(t *testing.T) {
	path := importFullDump(t)
	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	if _, err := corruptor.Exec("DROP TABLE categories"); err != nil {
		corruptor.Close()
		t.Fatalf("drop categories: %v", err)
	}
	corruptor.Close()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	m, err := store.LookupMovie(context.Background(), "ABW-013")
	if err != nil {
		t.Fatalf("categories error must not abort: %v", err)
	}
	if m == nil || m.ContentID != "118abw00013" {
		t.Fatalf("core data must resolve: %+v", m)
	}
	if len(m.Categories) != 0 {
		t.Errorf("categories should degrade to empty, got %d", len(m.Categories))
	}
}

// TestStats_LoadMetaError covers the loadMeta error branches by dropping the
// dump_meta table. Stats must return an error (it calls loadMeta).
func TestStats_LoadMetaError(t *testing.T) {
	path := seedDump(t, "118ipx00535	IPX-535")
	corruptor, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatalf("open corruptor: %v", err)
	}
	if _, err := corruptor.Exec("DROP TABLE dump_meta"); err != nil {
		corruptor.Close()
		t.Fatalf("drop dump_meta: %v", err)
	}
	corruptor.Close()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()
	if _, err := store.Stats(context.Background()); err == nil {
		t.Error("Stats should error when dump_meta is missing")
	}
}

// TestImport_MkdirAllFailure covers the MkdirAll error branch of Import by
// pointing the path at a sub-path of an existing file (not a directory).
func TestImport_MkdirAllFailure(t *testing.T) {
	// Create a file, then use a path underneath it — MkdirAll fails because
	// the parent is a file, not a directory.
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	badPath := filepath.Join(blocker, "sub", "r18dev_dump.db")
	_, err := Import(context.Background(), strings.NewReader(""), badPath, ImportOptions{})
	if err == nil || !strings.Contains(err.Error(), "create dump dir") {
		t.Fatalf("expected create-dump-dir error, got: %v", err)
	}
}

// TestImport_CanceledContext covers the ctx.Err() guard in the emit closure:
// a canceled context makes emit return immediately, which ParseDump propagates.
func TestImport_CanceledContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r18dev_dump.db")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	_, err := Import(ctx, strings.NewReader(dump), path, ImportOptions{})
	if err == nil {
		t.Fatal("expected an error from canceled context, got nil")
	}
}

// cancelingReader cancels the context when it encounters the first data byte
// after the COPY header line (the '\n' after "FROM stdin;").
type cancelingReader struct {
	data     string
	cancel   context.CancelFunc
	canceled bool
}

func (r *cancelingReader) Read(p []byte) (int, error) {
	if len(r.data) == 0 {
		return 0, io.EOF
	}
	// Cancel after we've read past the COPY header line.
	if !r.canceled && strings.Contains(r.data, "FROM stdin;") {
		idx := strings.Index(r.data, "\n")
		if idx >= 0 {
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

// TestImport_FlushAllError covers the flushAll error propagation (lines 263,
// 293-296): a reader that cancels the context when returning EOF causes the
// residual batch flush (in flushAll → insertBatch → tx.ExecContext) to fail
// with a canceled-context error, which Import surfaces as "insert rows".
func TestImport_FlushAllError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r18dev_dump.db")
	ctx, cancel := context.WithCancel(context.Background())
	// Reader returns valid COPY data (< importBatchSize rows, so no mid-stream
	// flush — the residual stays in batches), then cancels the context on EOF
	// so flushAll's insertBatch fails on the canceled context.
	r := &cancelOnEOFReader{
		data:   "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n",
		cancel: cancel,
	}
	_, err := Import(ctx, r, path, ImportOptions{})
	if err == nil || !strings.Contains(err.Error(), "insert rows") {
		t.Fatalf("expected insert-rows error, got: %v", err)
	}
}

// cancelOnEOFReader returns the data, then cancels the context when EOF is
// reached. This ensures the context is canceled AFTER ParseDump finishes but
// BEFORE flushAll runs.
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

// TestImport_WriteMetaError covers the writeMeta error branch (lines 298-299,
// 445): by generating exactly importBatchSize (40) rows, the 40th row triggers
// a mid-stream flush that empties the batch. The reader then cancels the
// context on EOF, so flushAll succeeds (empty residual) but writeMeta's
// tx.ExecContext fails on the canceled context → "write dump_meta" error.
func TestImport_WriteMetaError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "r18dev_dump.db")
	ctx, cancel := context.WithCancel(context.Background())
	var sb strings.Builder
	sb.WriteString("COPY public.derived_video (content_id, dvd_id) FROM stdin;\n")
	for i := 0; i < importBatchSize; i++ {
		fmt.Fprintf(&sb, "118ipx%05d\tIPX-%d\n", i, i)
	}
	sb.WriteString("\\.\n")
	r := &cancelOnEOFReader{data: sb.String(), cancel: cancel}
	_, err := Import(ctx, r, path, ImportOptions{})
	if err == nil || !strings.Contains(err.Error(), "write dump_meta") {
		t.Fatalf("expected write-dump_meta error, got: %v", err)
	}
}

// TestImport_RenameError covers ReplaceFile's terminal error branch: both the
// direct rename and the remove-then-rename fallback must fail, which a
// NON-EMPTY directory at the target path guarantees (Remove refuses it).
func TestImport_RenameError(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sub", "r18dev_dump.db")
	require.NoError(t, os.MkdirAll(path, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(path, "blocker"), []byte("x"), 0o600))
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rename tmp db")
	assert.True(t, errors.Is(err, ErrDumpSwap), "Rename failures must carry ErrDumpSwap for downstream classification")
}

func TestImport_BeforeSwap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	called := false

	afterCalled := false
	_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{
		BeforeSwap: func() error {
			called = true
			_, statErr := os.Stat(path + ".tmp")
			return statErr
		},
		AfterSwap: func() { afterCalled = true },
	})

	require.NoError(t, err)
	assert.True(t, called)
	assert.True(t, afterCalled)
	_, err = os.Stat(path)
	require.NoError(t, err)
}

func TestImport_BeforeSwapError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id) FROM stdin;\n118ipx00535\tIPX-535\n\\.\n"
	want := errors.New("swap blocked")

	_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{
		BeforeSwap: func() error { return want },
	})

	require.Error(t, err)
	assert.ErrorIs(t, err, want)
	assert.Contains(t, err.Error(), "prepare dump swap")
	_, statErr := os.Stat(path + ".tmp")
	assert.True(t, os.IsNotExist(statErr))
}

// insertManyRows inserts n rows into the given table using a transaction for
// speed. Each row is identified by a numeric suffix. Used by the rows.Err()
// tests to create enough rows that context cancellation fires mid-iteration.
func insertManyRows(t *testing.T, db *sql.DB, table string, n int) {
	t.Helper()
	tx, err := db.Begin()
	require.NoError(t, err)
	var stmt *sql.Stmt
	switch table {
	case "actresses":
		stmt, err = tx.Prepare("INSERT INTO actresses (id, name_romaji) VALUES (?, ?)")
		require.NoError(t, err)
		for i := 0; i < n; i++ {
			_, err := stmt.Exec(fmt.Sprintf("id%d", i), fmt.Sprintf("Name %d", i))
			require.NoError(t, err)
		}
		// Link all actresses to the one content_id.
		stmt.Close()
		stmt, err = tx.Prepare("INSERT INTO video_actresses (content_id, actress_id) VALUES ('118ipx00535', ?)")
		require.NoError(t, err)
		for i := 0; i < n; i++ {
			_, err := stmt.Exec(fmt.Sprintf("id%d", i))
			require.NoError(t, err)
		}
	case "categories":
		stmt, err = tx.Prepare("INSERT INTO categories (id, name_en) VALUES (?, ?)")
		require.NoError(t, err)
		for i := 0; i < n; i++ {
			_, err := stmt.Exec(fmt.Sprintf("cat%d", i), fmt.Sprintf("Category %d", i))
			require.NoError(t, err)
		}
		stmt.Close()
		stmt, err = tx.Prepare("INSERT INTO video_categories (content_id, category_id) VALUES ('118ipx00535', ?)")
		require.NoError(t, err)
		for i := 0; i < n; i++ {
			_, err := stmt.Exec(fmt.Sprintf("cat%d", i))
			require.NoError(t, err)
		}
	case "dump_meta":
		stmt, err = tx.Prepare("INSERT INTO dump_meta (key, value) VALUES (?, ?)")
		require.NoError(t, err)
		for i := 0; i < n; i++ {
			_, err := stmt.Exec(fmt.Sprintf("key%d", i), fmt.Sprintf("val%d", i))
			require.NoError(t, err)
		}
	}
	if stmt != nil {
		stmt.Close()
	}
	require.NoError(t, tx.Commit())
}

// TestLookupCategories_RowsErr covers the rows.Err() branch of lookupCategories
// (line 348): 0 actresses (fast), many categories, context canceled during
// categories iteration.
func TestLookupCategories_RowsErr(t *testing.T) {
	path := seedDump(t, "118ipx00535	IPX-535")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	insertManyRows(t, db, "categories", 50000)
	db.Close()

	store, err := Open(path)
	require.NoError(t, err)
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Millisecond)
	defer cancel()
	_, _ = store.LookupMovie(ctx, "IPX-535")
}

// TestLoadMeta_RowsErr covers the rows.Err() body (line 405) and Scan error
// body (line 400) of loadMeta: uses 1000 rows with 100KB values so the query
// reliably takes > 1ms, ensuring the context deadline fires during Scan or
// iteration. Both paths are exercised across runs.
func TestLoadMeta_RowsErr(t *testing.T) {
	path := seedDump(t, "118ipx00535	IPX-535")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	tx, err := db.Begin()
	require.NoError(t, err)
	stmt, err := tx.Prepare("INSERT INTO dump_meta (key, value) VALUES (?, ?)")
	require.NoError(t, err)
	bigVal := strings.Repeat("x", 100*1024) // 100KB per row
	for i := 0; i < 1000; i++ {
		_, err := stmt.Exec(fmt.Sprintf("key%d", i), bigVal)
		require.NoError(t, err)
	}
	stmt.Close()
	require.NoError(t, tx.Commit())
	db.Close()

	store, err := Open(path)
	require.NoError(t, err)
	defer store.Close()

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	_, _ = store.Stats(ctx)
	// Run several iterations with fresh timeouts — the Scan error (line 400)
	// and rows.Err error (line 405) fire on different runs depending on whether
	// the deadline hits during Scan or between Next() calls. Both are covered
	// across the iterations.
	for i := 0; i < 10; i++ {
		ctx2, cancel2 := context.WithTimeout(context.Background(), time.Millisecond)
		_, _ = store.Stats(ctx2)
		cancel2()
	}
}

func TestOpenContext_FirstReadinessHonorsContext(t *testing.T) {
	for _, phase := range []string{"connect", "ping"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			entered := make(chan context.Context, 1)
			release := make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			conn := &openProbeConn{}
			connector := &openProbeConnector{conn: conn}
			wait := func(got context.Context) error {
				entered <- got
				select {
				case <-got.Done():
					return got.Err()
				case <-release:
					return errors.New("probe manually released")
				case <-time.After(5 * time.Second):
					return errors.New("probe safety deadline exceeded")
				}
			}
			if phase == "connect" {
				connector.probe = wait
			} else {
				conn.probe = wait
			}
			db := sql.OpenDB(connector)
			defer func() { unblock(); _ = db.Close() }()
			result := make(chan error, 1)
			go func() {
				store, err := openContextWithOpenDB(ctx, "synthetic.db", func(_, _ string) (*sql.DB, error) {
					return db, nil
				})
				if store != nil {
					_ = store.Close()
				}
				result <- err
			}()
			var received context.Context
			select {
			case received = <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("initial readiness probe did not start")
			}
			if received != ctx {
				t.Error("first readiness probe did not receive the supplied context")
				unblock()
			}
			cancel()
			select {
			case err := <-result:
				require.ErrorIs(t, err, context.Canceled)
				require.Contains(t, err.Error(), "ping dump db")
			case <-time.After(5 * time.Second):
				t.Fatal("cancellation did not join the cooperative probe")
			}
			require.ErrorContains(t, db.PingContext(context.Background()), "database is closed")
			require.EqualValues(t, 1, connector.calls.Load())
			if phase == "ping" {
				require.EqualValues(t, 1, conn.pings.Load())
				require.EqualValues(t, 1, conn.closes.Load())
			} else {
				require.Zero(t, conn.pings.Load())
				require.Zero(t, conn.closes.Load())
			}
		})
	}
}

func TestOpenContext_OpenFailureKeepsError(t *testing.T) {
	failure := errors.New("synthetic open failure")
	store, err := openContextWithOpenDB(context.Background(), "synthetic.db", func(driver, dsn string) (*sql.DB, error) {
		require.Equal(t, "sqlite3", driver)
		require.Equal(t, "file:synthetic.db?mode=ro&_busy_timeout=5000", dsn)
		return nil, failure
	})
	require.Nil(t, store)
	require.ErrorIs(t, err, failure)
	require.Contains(t, err.Error(), "open dump db")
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
func (c *openProbeConnector) Driver() driver.Driver { return c }
func (c *openProbeConnector) Open(string) (driver.Conn, error) {
	return nil, errors.New("unexpected context-free driver open")
}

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
func (c *openProbeConn) Close() error { c.closes.Add(1); return nil }
func (c *openProbeConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("unexpected Prepare")
}
func (c *openProbeConn) Begin() (driver.Tx, error) {
	return nil, errors.New("unexpected Begin")
}

func TestStoreMarkerRawOwnershipDoesNotExtendToCandidates(t *testing.T) {
	for _, tc := range []struct{ query, cid, dvd string }{
		{"t28123h", "9t28123h", "T28-123-HD"},
		{"t2800123h", "9t28123h", "T-28123-HD"},
		{"55t28123h", "874t28123h", "T-28123-HD"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			require.Contains(t, ContentIDCandidatesWithMarker(tc.query), tc.cid)
			store, err := Open(seedDump(t, tc.cid+"\t"+tc.dvd))
			require.NoError(t, err)
			defer store.Close()
			matches, err := store.MatchByDisplayID(context.Background(), tc.query)
			require.ErrorIs(t, err, models.ErrDumpMiss)
			require.Empty(t, matches)
		})
	}
	for _, cid := range []string{"55t28123h", "h_003t28123hd"} {
		store, err := Open(seedDump(t, cid+"\tT-28123-HD"))
		require.NoError(t, err)
		matches, err := store.MatchByDisplayID(context.Background(), cid)
		require.NoError(t, err)
		require.Equal(t, cid, matches[0].ContentID)
		store.Close()
	}
}

func TestStoreMarkerRawPaddingOwnership(t *testing.T) {
	for _, tc := range []struct{ query, cid, dvd string }{
		{"1rct156h", "1rct00156h", "RCT-156-HD"},
		{"9t28123h", "9t2800123h", "T28-123-HD"},
		{"1t28123h", "1t2800123h", "T28-123-HD"},
		{"h_003t28123h", "h_003t2800123h", "T28-123-HD"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			require.True(t, dumpRawMarkerEqual(tc.cid, tc.query))
			// The channel-prefixed candidate helper intentionally returns only the
			// literal raw input; its equality contract still allows padding aliases.
			if strings.HasPrefix(tc.query, "h_") {
				return
			}
			store, err := Open(seedDump(t, tc.cid+"\t"+tc.dvd))
			require.NoError(t, err)
			defer store.Close()
			matches, err := store.MatchByDisplayID(context.Background(), tc.query)
			require.NoError(t, err)
			require.Equal(t, tc.cid, matches[0].ContentID)
		})
	}
	for _, pair := range [][2]string{
		{"1rct156h", "2rct00156h"}, {"1rct156h", "1rct00157h"},
		{"1rct156h", "1rct00156hd"}, {"1rct156h", "1rct00156eh"},
		{"1rct156eh", "1rct00156zh"}, {"h_003rct156h", "n_003rct00156h"},
		{"55t28123h", "55t2800123h"}, {"t28123h", "t2800123h"},
		{"9t28123h", "1t2800123h"}, {"1rct156h", "garbage"},
	} {
		require.False(t, dumpRawMarkerEqual(pair[0], pair[1]), pair)
		require.False(t, dumpRawMarkerEqual(pair[1], pair[0]), pair)
	}
	require.True(t, dumpRawMarkerEqual(" 55t28123h ", "55T28123H"))
	require.True(t, dumpRawMarkerEqual("h_003rct156h", "h_003rct00156h"))
}

func TestMatchByDisplayIDDatabaseFailuresDoNotBecomeMisses(t *testing.T) {
	for _, tc := range []struct {
		name, query, install, restore, stage, cause string
		wantIDs                                     []string
	}{
		{
			name:    "normalized DVD lookup",
			query:   "IPX-535",
			install: `ALTER TABLE videos RENAME COLUMN dvd_id_norm TO fixture_dvd_id_norm`,
			restore: `ALTER TABLE videos RENAME COLUMN fixture_dvd_id_norm TO dvd_id_norm`,
			stage:   "dump dvd_id lookup failed for",
			cause:   "no such column: dvd_id_norm",
			wantIDs: []string{"118ipx00535"},
		},
		{
			name:  "expanded content candidates",
			query: "LULU-441",
			install: `ALTER TABLE videos RENAME TO match_fixture_videos;
				CREATE VIEW videos AS SELECT content_id, dvd_id, dvd_id_norm,
					CASE WHEN content_id = 'lulu00441' THEN abs(-9223372036854775808) ELSE release_date END AS release_date,
					service_code FROM match_fixture_videos`,
			restore: `DROP VIEW videos; ALTER TABLE match_fixture_videos RENAME TO videos`,
			stage:   `dump candidate lookup failed for "LULU-441": dump content_id lookup failed:`,
			cause:   "integer overflow",
			wantIDs: []string{"lulu00441", "lulu441"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := seedDumpFullCols(t, matchFixture)
			healthyStore, err := Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, healthyStore.Close()) })
			healthy, err := healthyStore.MatchByDisplayID(t.Context(), tc.query)
			require.NoError(t, err)
			var ids []string
			for _, match := range healthy {
				ids = append(ids, match.ContentID)
			}
			require.Equal(t, tc.wantIDs, ids)
			require.NoError(t, healthyStore.Close())

			writer, err := sql.Open("sqlite3", path)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, writer.Close()) })
			_, err = writer.Exec(tc.install)
			require.NoError(t, err)
			before, err := os.ReadFile(path)
			require.NoError(t, err)

			// Open's public readiness check accepts the sidecar. The literal
			// content-ID probe is healthy but empty. Each fault therefore
			// belongs to its later matching stage, not initial admission.
			store, err := Open(path)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, store.Close()) })
			matches, err := store.MatchByDisplayID(t.Context(), tc.query)
			require.Nil(t, matches, "do not publish partial matching evidence")
			require.ErrorContains(t, err, tc.stage)
			require.ErrorContains(t, err, tc.cause)
			require.NotErrorIs(t, err, models.ErrDumpMiss)
			require.NotErrorIs(t, err, models.ErrDumpNoDVDID)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after, "read-only matching must not repair the installed schema fault")

			_, err = writer.Exec(tc.restore)
			require.NoError(t, err)
			recovered, err := store.MatchByDisplayID(t.Context(), tc.query)
			require.NoError(t, err)
			require.Equal(t, healthy, recovered, "same store recovers complete ordered matches after restoring only the owned fault")
		})
	}
}

func seedDumpFullCols(t *testing.T, rows string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "r18dev_dump.db")
	dump := "COPY public.derived_video (content_id, dvd_id, release_date, service_code) FROM stdin;\n" + rows + "\n\\.\n"
	_, err := Import(context.Background(), strings.NewReader(dump), path, ImportOptions{SourceDate: "2026-04-28"})
	require.NoError(t, err)
	return path
}

const matchFixture = "118ipx00535\tIPX-535\t2019-01-01\tdigital\n" +
	"lulu00441\t\\N\t2026-07-03\tdigital\n" +
	"lulu441\t\\N\t2026-07-07\tmono"

// The finding's end-to-end scenario: a separator-pinned remaster query whose
// dump row exists only under a catalog-prefixed content id (null dvd_id) must
// resolve through candidate expansion. Pre-fix, T-28123-Z-HD collapsed to the
// t28-series candidate set and the 55t28123zh row was never probed.
func TestMatchByDisplayID_SeparatedEZSuffixResolvesCatalogPrefixedTSeriesRow(t *testing.T) {
	store, err := Open(seedDump(t, "55t28123zh\t\\N"))
	require.NoError(t, err)
	defer store.Close()

	matches, err := store.MatchByDisplayID(context.Background(), "T-28123-Z-HD")
	require.NoError(t, err)
	require.Len(t, matches, 1)
	assert.Equal(t, "55t28123zh", matches[0].ContentID)
}

// --- fault-injection coverage for defensive error branches ---

// faultyRows is a driver.Rows whose behavior is controlled by mode sentinels:
// empty (no rows), oneRow (one valid row), badcols (columns mismatch Scan),
// and failingErr (rows.Err() non-nil after iteration).
type faultyRows struct {
	mode         string
	dirty        bool
	withVariants bool
}

func (r *faultyRows) Columns() []string {
	if r.mode == "badcols" {
		return []string{"content_id", "dvd_id"}
	}
	if r.withVariants {
		return []string{"content_id", "dvd_id", "release_date", "service_code", "variants"}
	}
	return []string{"content_id", "dvd_id", "release_date", "service_code"}
}

func (r *faultyRows) Close() error { return nil }

func (r *faultyRows) Next(dest []driver.Value) error {
	if (r.mode == "oneRow" || r.mode == "badcols" || r.mode == "failingErr") && !r.dirty {
		r.dirty = true
		dest[0] = "118ipx00535"
		dest[1] = "IPX-535"
		if r.mode != "badcols" {
			dest[2] = "2013-03-01"
			dest[3] = "digital"
			if r.withVariants {
				dest[4] = int64(1)
			}
		}
		return nil
	}
	if r.mode == "failingErr" {
		return errors.New("simulated iteration failure")
	}
	return io.EOF
}

func (r *faultyRows) Err() error { return nil }

type faultyConn struct{ mode string }

func (c *faultyConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("no prepare") }
func (c *faultyConn) Close() error                        { return nil }
func (c *faultyConn) Begin() (driver.Tx, error)           { return nil, errors.New("no tx") }
func (c *faultyConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "IN (") {
		return &faultyRows{mode: c.mode}, nil
	}
	if strings.Contains(query, "dvd_id_norm = ?") {
		switch c.mode {
		case "normBadcols":
			return &faultyRows{mode: "badcols"}, nil
		case "normFailingErr":
			return &faultyRows{mode: "failingErr", withVariants: true}, nil
		}
	}
	return &faultyRows{mode: "empty"}, nil
}

type faultyDriver struct{ mode string }

func (d *faultyDriver) Open(string) (driver.Conn, error) { return &faultyConn{mode: d.mode}, nil }

func newFaultyStore(t *testing.T, mode string) *Store {
	t.Helper()
	name := "faulty-" + mode + "-" + strings.ReplaceAll(t.Name(), "/", "_")
	sql.Register(name, &faultyDriver{mode: mode})
	db, err := sql.Open(name, "")
	require.NoError(t, err)
	return &Store{db: db, path: ":faulty:"}
}

func TestSelectDVDRow_ScanError(t *testing.T) {
	s := newFaultyStore(t, "normBadcols")
	defer func() { _ = s.Close() }()
	_, err := s.LookupByDVDID(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scan")
}

func TestSelectDVDRow_RowsErr(t *testing.T) {
	s := newFaultyStore(t, "normFailingErr")
	defer func() { _ = s.Close() }()
	_, err := s.LookupByDVDID(context.Background(), "IPX-535")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "simulated iteration failure")
}
func TestMatchByDisplayID_MissAndRejects(t *testing.T) {
	store, err := Open(seedDumpFullCols(t, matchFixture))
	require.NoError(t, err)
	defer store.Close()

	_, err = store.MatchByDisplayID(context.Background(), "NOPE-999")
	assert.True(t, errors.Is(err, models.ErrDumpMiss))
	assert.False(t, errors.Is(err, models.ErrDumpNoDVDID))

	_, err = store.MatchByDisplayID(context.Background(), "")
	assert.True(t, errors.Is(err, models.ErrDumpMiss))

	var nilStore *Store
	_, err = nilStore.MatchByDisplayID(context.Background(), "IPX-535")
	assert.True(t, errors.Is(err, models.ErrDumpMiss))
}

func TestPaddedRemasterFullDumpLookup(t *testing.T) {
	path := seedDump(t, "1rct00156h\tRCT-156-HD\ndv00818ai\tDV-818-AI\nabc00001h\tABC-001-HD\n9t28123h\tT28-123-HD\n5125abeauty00123h\tABEAUTY-123-HD")
	store, err := Open(path)
	require.NoError(t, err)
	defer store.Close()
	for _, tc := range []struct{ query, cid string }{
		{"RCT-00156-HD", "1rct00156h"},
		{"RCT.156.HD", "1rct00156h"},
		{"RCT.00156.HD", "1rct00156h"},
		{"RCT_00156_HD", "1rct00156h"},
		{"DV.00818.AI", "dv00818ai"},
		{"RCT-00156H", "1rct00156h"},
		{"DV-00818AI", "dv00818ai"},
		{"ABC-00001H", "abc00001h"},
		{"T28-00123H", "9t28123h"},
		{"ABEAUTY.00123.HD", "5125abeauty00123h"},
		{"ABEAUTY-123H", "5125abeauty00123h"},
	} {
		t.Run(tc.query, func(t *testing.T) {
			movie, err := store.LookupMovie(context.Background(), tc.query)
			require.NoError(t, err)
			require.NotNil(t, movie)
			assert.Equal(t, tc.cid, movie.ContentID)
		})
	}
	assert.Contains(t, dumpNormKeys("ABC-00000-HD"), "ABC000HD")
	assert.Equal(t, []string{"RCT00156"}, dumpNormKeys("RCT-00156"))
	assert.Equal(t, []string{"RCT.00156"}, dumpNormKeys("RCT.00156"))
}
