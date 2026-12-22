package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

func inspectionDatabase(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "names.db")
	seed, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	_, err = seed.Exec("CREATE TABLE sample (id INTEGER PRIMARY KEY, name TEXT); INSERT INTO sample VALUES (1, 'first'), (2, 'second')")
	require.NoError(t, err)
	require.NoError(t, seed.Close())
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	db, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: uriPath, RawQuery: "mode=ro&_query_only=1&_busy_timeout=10000"}).String())
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	return db
}

func inspectionTx(t *testing.T, db *sql.DB, ctx context.Context) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.ExecContext(ctx, "INSERT INTO sample VALUES (3, 'must not write')")
	require.ErrorContains(t, err, "readonly")
	return tx
}

func requireReleased(t *testing.T, db *sql.DB, tx *sql.Tx) {
	t.Helper()
	require.ErrorIs(t, tx.Rollback(), sql.ErrTxDone)
	require.Zero(t, db.Stats().InUse)
	var count int
	require.NoError(t, db.QueryRowContext(t.Context(), "SELECT count(*) FROM sample").Scan(&count))
	require.Equal(t, 2, count)
}

type observedRows struct {
	*sql.Rows
	cancelAtNext, columnsCalls, nextCalls, scanCalls, errCalls, closeCalls int
	cancel                                                                 context.CancelFunc
}

func (r *observedRows) Columns() ([]string, error) { r.columnsCalls++; return r.Rows.Columns() }
func (r *observedRows) Next() bool {
	r.nextCalls++
	ok := r.Rows.Next()
	if ok && r.nextCalls == r.cancelAtNext {
		r.cancel()
		synctest.Wait()
	}
	return ok
}
func (r *observedRows) Scan(dest ...any) error { r.scanCalls++; return r.Rows.Scan(dest...) }
func (r *observedRows) Err() error             { r.errCalls++; return r.Rows.Err() }
func (r *observedRows) Close() error           { r.closeCalls++; return r.Rows.Close() }

type inspectionCommitWriter struct {
	bytes.Buffer
	tx                  *sql.Tx
	writes              int
	commitErr, writeErr error
}

func (w *inspectionCommitWriter) Write(p []byte) (int, error) {
	w.writes++
	_, w.commitErr = w.tx.Exec("SELECT 1")
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	return w.Buffer.Write(p)
}

func TestInspectionRowsAndCommitBoundaries(t *testing.T) {
	for _, cancelNext := range []int{0, 1, 2} {
		synctest.Test(t, func(t *testing.T) {
			db := inspectionDatabase(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tx := inspectionTx(t, db, ctx)
			rows, err := tx.QueryContext(ctx, "SELECT id, name FROM sample ORDER BY id")
			require.NoError(t, err)
			obs := &observedRows{Rows: rows, cancelAtNext: cancelNext, cancel: cancel}
			if cancelNext == 0 {
				cancel()
				synctest.Wait()
			}
			result, err := readInspectionRows(obs)
			require.ErrorIs(t, err, context.Canceled)
			require.Nil(t, result)
			require.Equal(t, 1, obs.columnsCalls)
			require.Equal(t, cancelNext, obs.nextCalls)
			require.Equal(t, cancelNext, obs.scanCalls)
			require.Zero(t, obs.errCalls)
			require.Equal(t, 1, obs.closeCalls)
			requireReleased(t, db, tx)
		})
	}

	db := inspectionDatabase(t)
	tx := inspectionTx(t, db, t.Context())
	rows, err := tx.QueryContext(t.Context(), "SELECT 'first' AS name UNION ALL SELECT abs(-9223372036854775808)")
	require.NoError(t, err)
	obs := &observedRows{Rows: rows}
	res, err := readInspectionRows(obs)
	require.ErrorContains(t, err, "integer overflow")
	require.Nil(t, res)
	require.Equal(t, [4]int{2, 1, 1, 1}, [4]int{obs.nextCalls, obs.scanCalls, obs.errCalls, obs.closeCalls})
	require.NoError(t, tx.Rollback())
	requireReleased(t, db, tx)

	for _, tc := range []struct {
		query string
		want  []map[string]any
	}{
		{"SELECT id, CAST(name AS BLOB) AS name, NULL AS missing FROM sample ORDER BY id", []map[string]any{{"id": int64(1), "name": "first", "missing": nil}, {"id": int64(2), "name": "second", "missing": nil}}},
		{"SELECT id, name FROM sample WHERE 0", []map[string]any{}},
	} {
		tx := inspectionTx(t, db, t.Context())
		rows, err := tx.QueryContext(t.Context(), tc.query)
		require.NoError(t, err)
		obs := &observedRows{Rows: rows}
		got, err := readInspectionRows(obs)
		require.NoError(t, err)
		require.Equal(t, tc.want, got)
		require.Equal(t, [2]int{1, 1}, [2]int{obs.errCalls, obs.closeCalls})
		require.NoError(t, tx.Rollback())
		requireReleased(t, db, tx)
	}

	synctest.Test(t, func(t *testing.T) {
		db := inspectionDatabase(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		tx := inspectionTx(t, db, ctx)
		rows, err := tx.QueryContext(ctx, "SELECT id, name FROM sample ORDER BY id")
		require.NoError(t, err)
		actors, err := readInspectionRows(rows)
		require.NoError(t, err)
		require.Len(t, actors, 2)
		cancel()
		synctest.Wait()
		var out bytes.Buffer
		require.ErrorIs(t, commitInspection(tx, map[string][]map[string]any{"actors": actors}, &out), sql.ErrTxDone)
		require.Empty(t, out.String())
		requireReleased(t, db, tx)
	})

	for _, failWriter := range []bool{false, true} {
		tx := inspectionTx(t, db, t.Context())
		w := &inspectionCommitWriter{tx: tx}
		if failWriter {
			w.writeErr = errors.New("inspection output closed")
		}
		err := commitInspection(tx, map[string][]map[string]any{"actors": {}}, w)
		if failWriter {
			require.ErrorIs(t, err, w.writeErr)
			require.Empty(t, w.String())
		} else {
			require.NoError(t, err)
			require.Equal(t, "{\"actors\":[]}\n", w.String())
		}
		require.Equal(t, 1, w.writes)
		require.ErrorIs(t, w.commitErr, sql.ErrTxDone)
		requireReleased(t, db, tx)
	}
}

func TestFixtureServerShutdownLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, exit string
		waitReady  bool
	}{
		{"accept-before", "closed-listener", true}, {"accept-after", "closed-listener", false},
		{"signal-before", "", true}, {"signal-after", "", false},
		{"closed-before", "closed-server", true}, {"closed-after", "closed-server", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			lc := net.ListenConfig{}
			l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
			require.NoError(t, err)
			t.Cleanup(func() { _ = l.Close() })
			srv := &http.Server{ReadHeaderTimeout: time.Second}
			t.Cleanup(func() { _ = srv.Close() })
			shutdownCalled := make(chan struct{}, 1)
			srv.RegisterOnShutdown(func() { shutdownCalled <- struct{}{} })
			var probe net.Listener
			if tc.exit != "closed-server" {
				probe, err = lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
				require.NoError(t, err)
				require.NoError(t, probe.Close())
			}
			result := make(chan error, 1)
			var serveErr error
			switch tc.exit {
			case "closed-listener":
				require.NoError(t, l.Close())
				serveErr = srv.Serve(l)
				require.ErrorIs(t, serveErr, net.ErrClosed)
				result <- serveErr
			case "closed-server":
				require.NoError(t, srv.Close())
				serveErr = srv.Serve(l)
				require.ErrorIs(t, serveErr, http.ErrServerClosed)
				result <- serveErr
			default:
				go func() { result <- srv.Serve(l) }()
			}
			var ready <-chan struct{}
			if tc.waitReady {
				ready = make(chan struct{})
			}
			sig := make(chan os.Signal, 1)
			if tc.exit == "" {
				sig <- os.Interrupt
			}
			out, err := os.CreateTemp(t.TempDir(), "readiness")
			require.NoError(t, err)
			t.Cleanup(func() { _ = out.Close() })
			oldOut := os.Stdout
			os.Stdout = out
			t.Cleanup(func() { os.Stdout = oldOut })
			stopCalls := 0
			err = waitForFixtureShutdown(srv, ready, result, sig, func() {
				stopCalls++
				if probe != nil {
					require.ErrorIs(t, srv.Serve(probe), net.ErrClosed)
				}
			})
			require.Equal(t, 1, stopCalls)
			if tc.exit == "closed-listener" {
				require.Same(t, serveErr, err)
			} else {
				require.NoError(t, err)
			}
			select {
			case <-shutdownCalled:
			case <-time.After(5 * time.Second):
				t.Fatal("HTTP shutdown was not called")
			}
			if tc.exit == "" {
				select {
				case err := <-result:
					require.ErrorIs(t, err, http.ErrServerClosed)
				case <-time.After(5 * time.Second):
					t.Fatal("HTTP server did not stop")
				}
			}
			msg, err := os.ReadFile(out.Name())
			require.NoError(t, err)
			if tc.waitReady {
				require.Empty(t, msg)
			} else {
				require.Equal(t, "javinizer-sync-e2e: ready\n", string(msg))
			}
		})
	}
}
