package r18devdump

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

type legacyQueryRecorder struct {
	mu      sync.Mutex
	queries []string
}

func (r *legacyQueryRecorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	q := r.queries
	r.queries = nil
	return q
}

type legacyRecordingDriver struct {
	recorder *legacyQueryRecorder
	onQuery  func(string) error
}
type legacyRecordingConn struct {
	*sqlite3.SQLiteConn
	recorder *legacyQueryRecorder
	onQuery  func(string) error
}

func (d *legacyRecordingDriver) Open(name string) (driver.Conn, error) {
	c, err := (&sqlite3.SQLiteDriver{}).Open(name)
	if err != nil {
		return nil, err
	}
	return &legacyRecordingConn{c.(*sqlite3.SQLiteConn), d.recorder, d.onQuery}, nil
}

func (c *legacyRecordingConn) QueryContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Rows, error) {
	if c.recorder != nil {
		c.recorder.mu.Lock()
		c.recorder.queries = append(c.recorder.queries, q)
		c.recorder.mu.Unlock()
	}
	if c.onQuery != nil {
		if err := c.onQuery(q); err != nil {
			return nil, err
		}
	}
	return c.SQLiteConn.QueryContext(ctx, q, args)
}

func openRecordedStore(t *testing.T, path string, d *legacyRecordingDriver) *Store {
	t.Helper()
	name := fmt.Sprintf("legacy-recording-%d", stubDriverSeq.Add(1))
	sql.Register(name, d)
	db, err := sql.Open(name, "file:"+path+"?mode=ro")
	require.NoError(t, err)
	s := &Store{db: db, path: path}
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return s
}

func recordedLegacyStore(t *testing.T, rows string) (*Store, *legacyQueryRecorder, string) {
	t.Helper()
	path := seedDump(t, rows)
	ddl := strings.Replace(tableSchema[derivedVideoTable].create, "CREATE TABLE videos (", "CREATE TABLE videos_old (", 1)
	ddl = strings.Replace(ddl, "PRIMARY KEY (content_id, service_code)", "PRIMARY KEY (content_id)", 1)
	alterFixture(t, path, ddl, "INSERT INTO videos_old SELECT * FROM videos", "DROP TABLE videos", "ALTER TABLE videos_old RENAME TO videos", "CREATE INDEX idx_videos_dvd_id_norm ON videos(dvd_id_norm)")
	rec := &legacyQueryRecorder{}
	return openRecordedStore(t, path, &legacyRecordingDriver{recorder: rec}), rec, path
}

func TestLegacyContentIDLookup_SeekBudgetFallsBackWithoutPartialIdentity(t *testing.T) {
	var b strings.Builder
	for i := range 256 {
		row := []byte("abcdefgh00002")
		for j := range 8 {
			if i&(1<<j) != 0 {
				row[j] -= 32
			}
		}
		fmt.Fprintf(&b, "%s\t\\N\n", row)
	}
	store, rec, _ := recordedLegacyStore(t, strings.TrimSuffix(b.String(), "\n"))
	got, err := store.queryContentIDs(context.Background(), []string{"abcdefgh00001", "ABCDefgh00002"}, true)
	require.NoError(t, err)
	require.Len(t, got, 256)
	seeks, scans := 0, 0
	for _, q := range rec.take() {
		if q == contentIDAliasSeekSQL {
			seeks++
		}
		if strings.Contains(q, "COLLATE NOCASE IN") {
			scans++
		}
	}
	require.Equal(t, contentIDAliasSeeksPerID+extraContentIDAliasSeeks, seeks)
	require.Equal(t, 1, scans)
}

func TestNextContentIDAlias_BruteForceOracle(t *testing.T) {
	r, alphabet := rand.New(rand.NewSource(715)), []byte{'a', 'B', 'c', '0', '_', 0x80, 0xff}
	for range 300 {
		raw := make([]byte, r.Intn(8))
		for i := range raw {
			raw[i] = alphabet[r.Intn(len(alphabet))]
		}
		high := foldContentID(string(raw))
		low := []byte(high)
		for i, c := range low {
			if c >= 'a' && c <= 'z' {
				low[i] -= 32
			}
		}
		variants := []string{string(low)}
		for i := range low {
			if low[i] != high[i] {
				for _, v := range append([]string(nil), variants...) {
					b := []byte(v)
					b[i] = high[i]
					variants = append(variants, string(b))
				}
			}
		}
		sort.Strings(variants)
		bounds := append([]string{"", string(raw), string(raw) + "!"}, variants...)
		for range 8 {
			b := make([]byte, r.Intn(10))
			for j := range b {
				b[j] = byte(r.Intn(256))
			}
			bounds = append(bounds, string(b))
		}
		for _, after := range bounds {
			idx := sort.Search(len(variants), func(i int) bool { return variants[i] > after })
			got, ok := nextContentIDAlias(string(low), high, after)
			require.Equal(t, idx < len(variants), ok, "raw=%q after=%q", raw, after)
			if ok {
				require.Equal(t, variants[idx], got, "raw=%q after=%q", raw, after)
			}
		}
	}
	require.Equal(t, "abc\xff", foldContentID("AbC\xff"))
}

func TestLegacyContentIDLookup_EmbeddedNULAndDuplicateBudget(t *testing.T) {
	store, rec, path := recordedLegacyStore(t, "valid00001\tFIRST-001")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	_, err = db.Exec("INSERT INTO videos(content_id,dvd_id) VALUES(?,?)", "AbC\x00x", "SECOND-002")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	rows, err := store.queryContentIDs(context.Background(), []string{"abc\x00z"}, true)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, "AbC\x00x", rows[0].contentID)
	for _, q := range rec.take() {
		require.NotEqual(t, contentIDAliasSeekSQL, q)
	}

	store2, rec2, _ := recordedLegacyStore(t, "AbC00001\tFIRST-001")
	ids := make([]string, 200)
	for i := range ids {
		ids[i] = map[bool]string{true: "abc00001", false: "ABC00001"}[i%2 == 0]
	}
	matches, err := store2.queryContentIDs(context.Background(), ids, true)
	require.NoError(t, err)
	require.Len(t, matches, 1)
	require.Equal(t, "AbC00001", matches[0].contentID)
	seeks := 0
	for _, q := range rec2.take() {
		if q == contentIDAliasSeekSQL {
			seeks++
		}
		require.NotContains(t, q, "COLLATE NOCASE IN")
	}
	require.LessOrEqual(t, seeks, contentIDAliasSeeksPerID)
}

func TestLegacyContentIDLookup_CanceledCallerAndProbeFaults(t *testing.T) {
	store, _, _ := recordedLegacyStore(t, "AbC00001\tFIRST-001")
	store.db.SetMaxOpenConns(1)
	held, err := store.db.Conn(context.Background())
	require.NoError(t, err)
	defer held.Close()
	first := make(chan error, 1)
	go func() { _, err := store.hasContentFoldIndex(context.Background()); first <- err }()
	require.Eventually(t, func() bool { return store.db.Stats().WaitCount > 0 }, time.Second, time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	second := make(chan error, 1)
	go func() { _, err := store.hasContentFoldIndex(ctx); second <- err }()
	select {
	case err := <-second:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(time.Second):
		t.Error("canceled probe waited for an unrelated database operation")
	}
	require.NoError(t, held.Close())
	require.NoError(t, <-first)

	for _, tc := range []struct {
		name   string
		val    driver.Value
		eofErr error
	}{{"scan", "not an integer", nil}, {"iterate", int64(1), errors.New("index iteration failed")}} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Store{db: openStubDB(t, func(context.Context, string) (driver.Rows, error) {
				return &stubSQLRows{cols: []string{"found"}, rows: [][]driver.Value{{tc.val}}, eofErr: tc.eofErr}, nil
			})}
			_, err := s.hasContentFoldIndex(context.Background())
			require.ErrorContains(t, err, "index probe failed")
			require.False(t, s.contentIndexKnown)
		})
	}
}
