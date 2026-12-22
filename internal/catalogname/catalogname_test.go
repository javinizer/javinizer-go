package catalogname

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func trusted(id uint, first, last string) record {
	return record{id: id, first: first, last: last, verified: true, origin: "user"}
}

func fixture(t *testing.T, path string) *sql.DB {
	t.Helper()
	uriPath := filepath.ToSlash(path)
	if !strings.HasPrefix(uriPath, "/") {
		uriPath = "/" + uriPath
	}
	db, err := sql.Open("sqlite3", (&url.URL{Scheme: "file", Path: uriPath}).String())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	_, err = db.Exec(`CREATE TABLE actresses(id INTEGER PRIMARY KEY, first_name TEXT, last_name TEXT, japanese_name TEXT, origin TEXT, verified INTEGER, ambiguity_quarantined INTEGER, aliases TEXT);
 CREATE TABLE actress_aliases(alias_name TEXT, canonical_name TEXT);
 INSERT INTO actresses VALUES(1,'Yui','Hatano','','user',1,0,'Stage Name|Other Person');`)
	require.NoError(t, err)
	return db
}

func TestResolveFailClosed(t *testing.T) {
	base := trusted(1, "Yui", "Hatano")
	candidate := record{id: 2, first: "Hatano", last: "Yui", origin: "scrape"}
	quarantined := base
	quarantined.quarantined = true
	unknownOrigin := base
	unknownOrigin.origin = "legacy"
	scraped := base
	scraped.origin = "scrape"
	imported := base
	imported.origin = "import"
	native := base
	native.japanese = "波多野結衣"

	for _, tt := range []struct {
		name, display, reason string
		records               []record
		aliases               []alias
		resolved              bool
	}{
		{"given first", "Yui Hatano", "", []record{base}, nil, true},
		{"family first", "Hatano Yui", "", []record{base}, nil, true},
		{"normalization", "  ＹＵＩ　Hatano ", "", []record{base}, nil, true},
		{"import", "Hatano Yui", "", []record{imported}, nil, true},
		{"both orders", "Hatano Yui", "ambiguous", []record{base, trusted(2, "Hatano", "Yui")}, nil, false},
		{"candidate blocks", "Hatano Yui", "ambiguous", []record{base, candidate}, nil, false},
		{"candidate alone", "Hatano Yui", "candidate", []record{candidate}, nil, false},
		{"quarantine", "Hatano Yui", "quarantined", []record{quarantined}, nil, false},
		{"unknown origin", "Hatano Yui", "untrusted_origin", []record{unknownOrigin}, nil, false},
		{"scrape origin", "Hatano Yui", "untrusted_origin", []record{scraped}, nil, false},
		{"native display", "波多野結衣", "alias_name_mismatch", []record{native}, nil, false},
		{"mononym", "Yui", "no_complete_split", []record{trusted(1, "Yui", "")}, nil, false},
		{"unknown", "Someone Else", "unknown", []record{base}, nil, false},
		{"empty", " ", "unknown", []record{base}, nil, false},
		{"alias alone", "Stage Name", "alias_name_mismatch", []record{base}, []alias{{"Stage Name", "Hatano Yui"}}, false},
		{"same owner dedup", "Hatano Yui", "", []record{base}, []alias{{"Yui Hatano", "Yui Hatano"}, {"Hatano Yui", "Hatano Yui"}}, true},
		{"alias owner blocks", "Hatano Yui", "ambiguous", []record{base, trusted(2, "Other", "Person")}, []alias{{"Hatano Yui", "Person Other"}}, false},
		{"reverse alias blocks", "Hatano Yui", "ambiguous", []record{base, trusted(2, "Other", "Person")}, []alias{{"Yui Hatano", "Person Other"}}, false},
		{"all alias orders", "Hatano Yui", "ambiguous", []record{base, trusted(2, "Other", "Person"), trusted(3, "Person", "Other")}, []alias{{"Hatano Yui", "Person Other"}}, false},
		{"dangling alias", "Hatano Yui", "invalid_alias", []record{base}, []alias{{"Hatano Yui", "Missing Person"}}, false},
		{"compound preserved", "Van Dyke Mary Jane", "", []record{trusted(1, "Mary Jane", "Van Dyke")}, nil, true},
		{"compound alias blocks", "Van Dyke Mary Jane", "ambiguous", []record{trusted(1, "Mary Jane", "Van Dyke"), trusted(2, "Other", "Person")}, []alias{{"Mary Jane Van Dyke", "Person Other"}}, false},
		{"native complete", "山田 花子", "", []record{trusted(1, "花子", "山田")}, nil, true},
	} {
		got := newSnapshot(tt.records, tt.aliases).Resolve(tt.display)
		require.Equal(t, tt.resolved, got.Resolved, tt.name)
		if tt.resolved {
			require.Equal(t, "catalog_consistent", got.Confidence, tt.name)
			require.Equal(t, tt.records[0].first, got.FirstName, tt.name)
			require.Equal(t, tt.records[0].last, got.LastName, tt.name)
			require.Equal(t, uint(1), got.CatalogID, tt.name)
		} else {
			require.Equal(t, tt.reason, got.Reason, tt.name)
			require.Equal(t, "none", got.Confidence, tt.name)
		}
	}
	require.False(t, (*Snapshot)(nil).Resolve("name").Resolved)
	require.False(t, (&Snapshot{}).Resolve("name").Resolved)

	records := []record{trusted(1, "Yui", "Hatano")}
	aliases := []alias{{"Yui Hatano", "Hatano Yui"}}
	s := newSnapshot(records, aliases)
	records[0].first, aliases[0].canonical = "Changed", "Missing"
	require.True(t, s.Resolve("Yui Hatano").Resolved)
}

func TestResolveOwnerUnionAndConcurrentReaders(t *testing.T) {
	base := trusted(0, "Mary Jane", "Van Dyke")
	other := record{id: 2, first: "Other", last: "Person", origin: "user"}
	for _, n := range []int{0, 1, 2, 17} {
		aliases := make([]alias, n)
		for i := range aliases {
			aliases[i] = alias{"Van Dyke Mary Jane", "Mary Jane Van Dyke"}
		}
		for _, reversed := range []bool{false, true} {
			for _, blocking := range []bool{false, true} {
				recs := []record{base, other}
				cur := append([]alias(nil), aliases...)
				if blocking {
					cur = append(cur, alias{"Mary Jane Van Dyke", "Other Person"})
				}
				if reversed {
					recs[0], recs[1] = recs[1], recs[0]
					for i, j := 0, len(cur)-1; i < j; i, j = i+1, j-1 {
						cur[i], cur[j] = cur[j], cur[i]
					}
				}
				snap := newSnapshot(recs, cur)
				want := Decision{Resolved: true, FirstName: base.first, LastName: base.last, CatalogID: base.id, Confidence: "catalog_consistent", Reason: "matched"}
				if blocking {
					want = Decision{Confidence: "none", Reason: "ambiguous"}
				}
				require.Equal(t, want, snap.Resolve("Van Dyke Mary Jane"))
			}
		}
	}

	snap := newSnapshot([]record{trusted(0, "Yui", "Hatano")}, []alias{{"Yui Hatano", "Hatano Yui"}, {"Hatano Yui", "Yui Hatano"}})
	matched := Decision{Resolved: true, FirstName: "Yui", LastName: "Hatano", Confidence: "catalog_consistent", Reason: "matched"}
	unknown := Decision{Confidence: "none", Reason: "unknown"}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 10 {
				for _, d := range []string{"Yui Hatano", "Hatano Yui", "Missing", " "} {
					want := matched
					if d == "Missing" || d == " " {
						want = unknown
					}
					if got := snap.Resolve(d); got != want {
						t.Errorf("Resolve(%q) = %#v", d, got)
					}
				}
			}
		})
	}
	wg.Wait()
}

func TestLoadReadOnlyDetachedSnapshot(t *testing.T) {
	filename := "catalog #%.db"
	if runtime.GOOS != "windows" {
		filename = "catalog ?mode=rw#%.db"
	}
	path := filepath.Join(t.TempDir(), filename)
	db := fixture(t, path)
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	s, err := Load(context.Background(), path)
	require.NoError(t, err)
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.True(t, s.Resolve("Hatano Yui").Resolved)
	require.Equal(t, "unknown", s.Resolve("Stage Name").Reason)
	_, err = db.Exec("UPDATE actresses SET first_name='Changed'")
	require.NoError(t, err)
	require.True(t, s.Resolve("Hatano Yui").Resolved)
	newer, err := Load(context.Background(), path)
	require.NoError(t, err)
	require.False(t, newer.Resolve("Hatano Yui").Resolved)
}

func TestLoadWALAliasesAndErrorPaths(t *testing.T) {
	walPath := filepath.Join(t.TempDir(), "wal.db")
	db := fixture(t, walPath)
	_, err := db.Exec(`PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;
		UPDATE actresses SET first_name='Committed';
		INSERT INTO actress_aliases VALUES ('Committed alias', 'Committed Hatano'), ('  ','Committed Hatano')`)
	require.NoError(t, err)
	tx, err := db.Begin()
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	_, err = tx.Exec(`UPDATE actresses SET first_name='Uncommitted';
		DELETE FROM actress_aliases WHERE alias_name='Committed alias';
		INSERT INTO actress_aliases VALUES ('Uncommitted alias', 'Uncommitted Hatano')`)
	require.NoError(t, err)
	s, err := Load(context.Background(), walPath)
	require.NoError(t, err)
	require.True(t, s.Resolve("Committed Hatano").Resolved)
	require.False(t, s.Resolve("Uncommitted Hatano").Resolved)
	require.Equal(t, "alias_name_mismatch", s.Resolve("Committed alias").Reason)
	require.Equal(t, "unknown", s.Resolve("Uncommitted alias").Reason)
	require.NoError(t, tx.Rollback())

	aliasPath := filepath.Join(t.TempDir(), "alias.db")
	adb := fixture(t, aliasPath)
	_, err = adb.Exec(`INSERT INTO actresses VALUES (2,'Other','Person','','import',1,0,'');
		INSERT INTO actress_aliases VALUES ('Yui Hatano','Person Other')`)
	require.NoError(t, err)
	s, err = Load(context.Background(), aliasPath)
	require.NoError(t, err)
	require.Equal(t, "ambiguous", s.Resolve("Hatano Yui").Reason)

	dir := t.TempDir()
	missing := filepath.Join(dir, "missing.db")
	for _, p := range []string{"", ":memory:", "file:catalog.db?mode=rw", missing, dir, "catalog\x00.db"} {
		snap, err := Load(context.Background(), p)
		require.Nil(t, snap)
		require.Error(t, err)
	}
	_, err = os.Stat(missing)
	require.True(t, os.IsNotExist(err))

	legacy := filepath.Join(dir, "legacy.db")
	ldb, err := sql.Open("sqlite3", legacy)
	require.NoError(t, err)
	_, err = ldb.Exec("CREATE TABLE actresses(id INTEGER PRIMARY KEY, first_name TEXT)")
	require.NoError(t, err)
	require.NoError(t, ldb.Close())
	_, err = Load(context.Background(), legacy)
	require.Error(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = Load(ctx, aliasPath)
	require.ErrorIs(t, err, context.Canceled)

	for _, tc := range []struct{ mutation, want string }{
		{`UPDATE actresses SET verified='not-a-boolean'`, "read catalog actress:"},
		{`DROP TABLE actress_aliases`, "read curated catalog aliases"},
	} {
		p := filepath.Join(t.TempDir(), "bad.db")
		bdb := fixture(t, p)
		_, err := bdb.Exec(tc.mutation)
		require.NoError(t, err)
		before, _ := os.ReadFile(p)
		snap, err := Load(context.Background(), p)
		require.Nil(t, snap)
		require.ErrorContains(t, err, tc.want)
		after, _ := os.ReadFile(p)
		require.Equal(t, before, after)
	}

	origOpen := sqlOpen
	t.Cleanup(func() { sqlOpen = origOpen })
	sqlOpen = func(string, string) (*sql.DB, error) { return nil, errors.New("synthetic open error") }
	_, err = Load(context.Background(), aliasPath)
	require.ErrorContains(t, err, "open catalog:")
}

func TestFinishSnapshotAndIterationFailures(t *testing.T) {
	for _, canceled := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "catalog.db")
		db := fixture(t, path)
		db.SetMaxOpenConns(1)
		_, err := db.Exec(`INSERT INTO actress_aliases VALUES ('Stage Name','Hatano Yui')`)
		require.NoError(t, err)
		before, _ := os.ReadFile(path)

		ctx, cancel := context.WithCancel(t.Context())
		tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		if canceled {
			cancel()
		}
		snap, err := finishSnapshot(tx, []record{trusted(1, "Yui", "Hatano")}, []alias{{"Stage Name", "Hatano Yui"}})
		_ = tx.Rollback()
		cancel()

		if canceled {
			require.Nil(t, snap)
			require.ErrorContains(t, err, "finish catalog snapshot: ")
			cause := errors.Unwrap(err)
			require.True(t, errors.Is(cause, context.Canceled) || errors.Is(cause, sql.ErrTxDone))
		} else {
			require.NoError(t, err)
			require.True(t, snap.Resolve("Hatano Yui").Resolved)
			require.Equal(t, "alias_name_mismatch", snap.Resolve("Stage Name").Reason)
		}
		after, _ := os.ReadFile(path)
		require.Equal(t, before, after)

		rCtx, rCancel := context.WithTimeout(t.Context(), 5*time.Second)
		_, err = db.ExecContext(rCtx, `UPDATE actresses SET first_name='Changed'`)
		rCancel()
		require.NoError(t, err)
	}

	for _, tc := range []struct{ install, restore, prefix string }{
		{
			`ALTER TABLE actresses RENAME TO f_a; CREATE VIEW actresses AS SELECT id, CASE WHEN id=2 THEN abs(-9223372036854775808) ELSE first_name END AS first_name, last_name, japanese_name, origin, verified, ambiguity_quarantined, aliases FROM f_a ORDER BY id`,
			`DROP VIEW actresses; ALTER TABLE f_a RENAME TO actresses`,
			"read catalog actresses: ",
		},
		{
			`ALTER TABLE actress_aliases RENAME TO f_al; CREATE VIEW actress_aliases AS SELECT alias_name, CASE WHEN rowid=2 THEN abs(-9223372036854775808) ELSE canonical_name END AS canonical_name FROM f_al ORDER BY rowid`,
			`DROP VIEW actress_aliases; ALTER TABLE f_al RENAME TO actress_aliases`,
			"read catalog aliases: ",
		},
	} {
		path := filepath.Join(t.TempDir(), "iter.db")
		db := fixture(t, path)
		_, err := db.Exec(`INSERT INTO actresses VALUES (2,'Other','Person','','import',1,0,'');
			INSERT INTO actress_aliases VALUES ('Stage Name','Hatano Yui'), ('Second Stage','Other Person')`)
		require.NoError(t, err)
		_, err = db.Exec(tc.install)
		require.NoError(t, err)
		snap, err := Load(t.Context(), path)
		require.Nil(t, snap)
		require.EqualError(t, err, tc.prefix+"integer overflow")
		_, err = db.Exec(tc.restore)
		require.NoError(t, err)
		rec, err := Load(t.Context(), path)
		require.NoError(t, err)
		require.True(t, rec.Resolve("Hatano Yui").Resolved)
		require.True(t, rec.Resolve("Other Person").Resolved)
	}
}

func TestLoadAfterWorkingDirectoryRemoved(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux removed-working-directory contract")
	}
	originalWD, err := os.Getwd()
	require.NoError(t, err)
	originalPWD, hadPWD := os.LookupEnv("PWD")
	parent := t.TempDir()
	emptyChild, path := filepath.Join(parent, "empty-cwd"), filepath.Join(parent, "catalog.db")
	require.NoError(t, os.Mkdir(emptyChild, 0o700))
	actress := models.Actress{FirstName: "Fixture", LastName: "Performer", Origin: database.ActressOriginUser, Verified: true}
	func() {
		db, err := database.New(&database.Config{Type: "sqlite", DSN: path, LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { require.NoError(t, db.Close()) }()
		require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
		require.NoError(t, database.NewActressRepository(db).Create(t.Context(), &actress))
	}()
	before, err := os.ReadFile(path)
	require.NoError(t, err)
	baseline, err := Load(t.Context(), path)
	require.NoError(t, err)
	want := baseline.Resolve("Fixture Performer")
	require.True(t, want.Resolved)

	assertRestored := func() {
		t.Helper()
		wd, err := os.Getwd()
		require.NoError(t, err)
		pwd, ok := os.LookupEnv("PWD")
		require.True(t, wd == originalWD && ok == hadPWD && pwd == originalPWD)
	}
	t.Run("unavailable_cwd", func(t *testing.T) {
		t.Chdir(emptyChild)
		require.NoError(t, os.Remove(emptyChild))
		snap, err := Load(t.Context(), "catalog.db")
		require.Nil(t, snap)
		require.ErrorIs(t, err, os.ErrNotExist)
		require.ErrorContains(t, err, "catalog path:")
		snap, err = Load(t.Context(), path)
		require.NoError(t, err)
		require.Equal(t, want, snap.Resolve("Fixture Performer"))
	})
	assertRestored()
	t.Run("relative_recovers", func(t *testing.T) {
		t.Chdir(parent)
		snap, err := Load(t.Context(), "catalog.db")
		require.NoError(t, err)
		require.Equal(t, want, snap.Resolve("Fixture Performer"))
	})
	assertRestored()
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.NoDirExists(t, emptyChild)
}
