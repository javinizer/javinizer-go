package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func privatePlatform(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires native private directories and artifact publication")
	}
}

func fixtureDB(t *testing.T, root string) *database.DB {
	t.Helper()
	for _, name := range []string{"ready", "stale", "future", "missing"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, "artifacts", name), 0o700))
	}
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "names.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	return db
}

func fixtureRunEnv(t *testing.T, root string) {
	t.Helper()
	old := os.Args
	os.Args = []string{"fixture"}
	t.Cleanup(func() { os.Args = old })
	for k, v := range map[string]string{"JAVINIZER_SYNC_E2E_ROOT": root, "JAVINIZER_SYNC_E2E_MODE": "disabled", "JAVINIZER_SYNC_E2E_PORT": "18081", "JAVINIZER_SYNC_E2E_PAUSE_AFTER": "-1"} {
		t.Setenv(k, v)
	}
}

func requireDirWriteDenied(t *testing.T, dir string) {
	t.Helper()
	f, err := os.CreateTemp(dir, "permission-probe-")
	if err == nil {
		require.NoError(t, f.Close())
		require.NoError(t, os.Remove(f.Name()))
		t.Skip("current process can write mode-0500 directories")
	}
	require.ErrorIs(t, err, os.ErrPermission)
}

func TestFixtureRootFailureBoundaries(t *testing.T) {
	privatePlatform(t)
	require.ErrorContains(t, validateRoot(filepath.Join(t.TempDir(), "absent")), "private directory")
	require.ErrorContains(t, validateRoot(t.TempDir()+"/../fixture"), "absolute and clean")
	for _, kind := range []string{"missing", "directory", "same-size-invalid", "unreadable"} {
		t.Run("marker-"+kind, func(t *testing.T) {
			root := testRoot(t)
			p := filepath.Join(root, ".javinizer-sync-e2e")
			switch kind {
			case "missing":
				require.NoError(t, os.Remove(p))
			case "directory":
				require.NoError(t, os.Remove(p))
				require.NoError(t, os.Mkdir(p, 0o700))
			case "same-size-invalid":
				require.NoError(t, os.WriteFile(p, make([]byte, len(disposableMarker)), 0o600))
			case "unreadable":
				require.NoError(t, os.Chmod(p, 0o000))
				t.Cleanup(func() { _ = os.Chmod(p, 0o600) })
				if _, err := os.ReadFile(p); err == nil {
					t.Skip("current process can read mode-0000 files")
				} else {
					require.ErrorIs(t, err, os.ErrPermission)
				}
			}
			require.Error(t, validateRoot(root))
		})
	}
	pub := testRoot(t)
	require.NoError(t, os.Chmod(pub, 0o755))
	require.ErrorContains(t, validateRoot(pub), "private directory")
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(testRoot(t), link))
	require.ErrorContains(t, validateRoot(link), "private directory")
}

func TestProvisionAndInspectFailureBoundaries(t *testing.T) {
	privatePlatform(t)
	for _, tc := range [][3]string{
		{"import", "actresses", "NEW.dmm_id = 700"}, {"manual", "actresses", "NEW.dmm_id = 704"},
		{"guard", "actress_sync_name_guards", "1"}, {"movie", "movies", "1"},
		{"credit", "movie_credits", "1"}, {"translation", "actress_translations", "1"},
	} {
		t.Run("provision-"+tc[0], func(t *testing.T) {
			root := testRoot(t)
			db := fixtureDB(t, root)
			require.NoError(t, db.Exec("CREATE TRIGGER fixture_reject BEFORE INSERT ON "+tc[1]+" WHEN "+tc[2]+" BEGIN SELECT RAISE(ABORT, 'fixture write rejected'); END").Error)
			require.ErrorContains(t, provision(root, db), "fixture write rejected")
			require.NoFileExists(t, filepath.Join(root, "fixture.json"))
			var count int64
			require.NoError(t, db.Table(tc[1]).Count(&count).Error)
			if tc[1] != "actresses" {
				require.Zero(t, count)
			}
		})
	}
	rArt := testRoot(t)
	dbArt := fixtureDB(t, rArt)
	require.NoError(t, os.RemoveAll(filepath.Join(rArt, "artifacts")))
	require.NoError(t, os.WriteFile(filepath.Join(rArt, "artifacts"), nil, 0o600))
	require.Error(t, provision(rArt, dbArt))
	require.NoFileExists(t, filepath.Join(rArt, "fixture.json"))

	rMan := testRoot(t)
	dbMan := fixtureDB(t, rMan)
	require.NoError(t, os.Mkdir(filepath.Join(rMan, "fixture.json"), 0o700))
	require.Error(t, provision(rMan, dbMan))
	require.DirExists(t, filepath.Join(rMan, "fixture.json"))

	origKey := fixtureSourceKey
	fixtureSourceKey = func(string, string) (string, error) { return "", errors.New("synthetic source key error") }
	rKey := testRoot(t)
	require.ErrorContains(t, provision(rKey, fixtureDB(t, rKey)), "synthetic source key error")
	fixtureSourceKey = origKey

	rCorrupt := testRoot(t)
	require.NoError(t, os.WriteFile(filepath.Join(rCorrupt, "names.db"), []byte("not sqlite"), 0o600))
	require.ErrorContains(t, inspect(rCorrupt), "not a database")
	rEmpty := testRoot(t)
	require.NoError(t, os.WriteFile(filepath.Join(rEmpty, "names.db"), nil, 0o600))
	require.ErrorContains(t, inspect(rEmpty), "no such table")

	rOv := testRoot(t)
	dbOv := fixtureDB(t, rOv)
	require.NoError(t, dbOv.Create(&models.Actress{FirstName: "Fixture"}).Error)
	require.NoError(t, dbOv.Exec("ALTER TABLE actresses RENAME TO fixture_actors").Error)
	require.NoError(t, dbOv.Exec("CREATE VIEW actresses AS SELECT id, dmm_id, abs(-9223372036854775808) AS first_name, last_name, japanese_name, thumb_url, aliases, verified, origin, name_key, ambiguity_quarantined FROM fixture_actors").Error)
	require.ErrorContains(t, inspect(rOv), "integer overflow")

	rBlob := testRoot(t)
	dbBlob := fixtureDB(t, rBlob)
	require.NoError(t, dbBlob.Create(&models.Actress{FirstName: "Fixture"}).Error)
	require.NoError(t, dbBlob.Exec("UPDATE actresses SET aliases = CAST('blob alias' AS BLOB)").Error)
	out, err := os.CreateTemp(t.TempDir(), "inspect")
	require.NoError(t, err)
	t.Cleanup(func() { _ = out.Close() })
	oldOut := os.Stdout
	os.Stdout = out
	t.Cleanup(func() { os.Stdout = oldOut })
	require.NoError(t, inspect(rBlob))
	b, err := os.ReadFile(out.Name())
	require.NoError(t, err)
	var data map[string][]map[string]any
	require.NoError(t, json.Unmarshal(b, &data))
	require.Equal(t, "blob alias", data["actors"][0]["aliases"])
	require.NoError(t, out.Close())
	require.ErrorIs(t, inspect(rBlob), os.ErrClosed)

	origOpen := sqlOpen
	t.Cleanup(func() { sqlOpen = origOpen })
	sqlOpen = func(string, string) (*sql.DB, error) { return nil, errors.New("synthetic sql open error") }
	rOpen := testRoot(t)
	fixtureDB(t, rOpen)
	require.ErrorContains(t, inspect(rOpen), "synthetic sql open error")
}

func TestGateFilesystemFailures(t *testing.T) {
	r1 := testRoot(t)
	require.NoError(t, os.Mkdir(filepath.Join(r1, "worker.paused"), 0o700))
	lease, err := (&gatedRepository{root: r1}).ClaimOfflineNameSync(t.Context(), "job", "worker", time.Now(), time.Minute)
	require.Error(t, err)
	require.Nil(t, lease)

	if runtime.GOOS != "windows" {
		r2 := testRoot(t)
		p := filepath.Join(r2, "worker.release")
		require.NoError(t, os.Symlink(p, p))
		lease, err = (&gatedRepository{root: r2}).ClaimOfflineNameSync(t.Context(), "job", "worker", time.Now(), time.Minute)
		require.Error(t, err)
		require.Nil(t, lease)
		require.FileExists(t, filepath.Join(r2, "worker.paused"))
	}

	r3 := testRoot(t)
	ctx, cancel := context.WithTimeout(t.Context(), 65*time.Millisecond)
	defer cancel()
	lease, err = (&gatedRepository{root: r3, pauseAfter: 2, applied: 7}).ClaimOfflineNameSync(ctx, `local "画" <>&`, "worker", time.Now(), time.Minute)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, lease)
	marker, err := os.ReadFile(filepath.Join(r3, "worker.paused"))
	require.NoError(t, err)
	require.True(t, json.Valid(marker))
	require.Equal(t, `{"applied":7,"job_id":"local \"画\" \u003c\u003e\u0026"}`, string(marker))
}

func TestRunStartupFailures(t *testing.T) {
	privatePlatform(t)
	for _, tc := range []struct {
		name, want string
		setup      func(*testing.T, string)
		noDB       bool
	}{
		{"directory-file", "fixture directories must not be symlinks", func(t *testing.T, r string) { require.NoError(t, os.WriteFile(filepath.Join(r, "tmp"), nil, 0o600)) }, true},
		{"database-corrupt", "not a database", func(t *testing.T, r string) {
			require.NoError(t, os.WriteFile(filepath.Join(r, "names.db"), []byte("not sqlite"), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(r, "fixture.json"), []byte("{}"), 0o600))
		}, false},
		{"migration-schema", "", func(t *testing.T, r string) {
			db := fixtureDB(t, r)
			require.NoError(t, db.Exec("DROP TABLE schema_migrations").Error)
			require.NoError(t, db.Exec("CREATE TABLE schema_migrations (broken TEXT)").Error)
			require.NoError(t, db.Close())
			require.NoError(t, os.WriteFile(filepath.Join(r, "fixture.json"), []byte("{}"), 0o600))
		}, false},
		{"directory-stat", "permission denied", func(t *testing.T, r string) {
			p := filepath.Join(r, "artifacts")
			require.NoError(t, os.Mkdir(p, 0o700))
			require.NoError(t, os.Chmod(p, 0o000))
			t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
			if _, err := os.Stat(filepath.Join(p, "ready")); !os.IsPermission(err) {
				t.Skip("can traverse mode-0000")
			}
		}, true},
		{"directory-create", "permission denied", func(t *testing.T, r string) {
			require.NoError(t, os.Chmod(r, 0o500))
			t.Cleanup(func() { _ = os.Chmod(r, 0o700) })
			requireDirWriteDenied(t, r)
		}, true},
		{"provision-write", "", func(t *testing.T, r string) {
			p := filepath.Join(r, "artifacts", "ready")
			require.NoError(t, os.MkdirAll(p, 0o700))
			require.NoError(t, os.Chmod(p, 0o500))
			t.Cleanup(func() { _ = os.Chmod(p, 0o700) })
			requireDirWriteDenied(t, p)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRoot(t)
			fixtureRunEnv(t, r)
			tc.setup(t, r)
			err := run()
			require.Error(t, err)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
			}
			if tc.noDB {
				require.NoFileExists(t, filepath.Join(r, "names.db"))
			}
			if tc.name == "provision-write" {
				require.NoFileExists(t, filepath.Join(r, "fixture.json"))
			}
		})
	}
	t.Run("auth-and-bind", func(t *testing.T) {
		r1, _, _ := testFixture(t)
		fixtureRunEnv(t, r1)
		p := filepath.Join(r1, "auth.sessions.json")
		require.NoError(t, os.Mkdir(p, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(p, "keep"), nil, 0o600))
		require.ErrorContains(t, run(), "failed to remove auth session file")
		require.FileExists(t, filepath.Join(r1, "auth.credentials.json"))
		require.FileExists(t, filepath.Join(p, "keep"))

		r2, _, _ := testFixture(t)
		fixtureRunEnv(t, r2)
		require.NoError(t, os.WriteFile(filepath.Join(r2, "auth.credentials.json"), []byte("invalid"), 0o600))
		require.ErrorContains(t, run(), "parse auth credential")

		r3, _, _ := testFixture(t)
		fixtureRunEnv(t, r3)
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer l.Close()
		t.Setenv("JAVINIZER_SYNC_E2E_PORT", strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
		var op *net.OpError
		require.ErrorAs(t, run(), &op)
		require.Equal(t, "listen", op.Op)
		require.FileExists(t, filepath.Join(r3, "auth.credentials.json"))

		fixtureRunEnv(t, "relative")
		require.ErrorContains(t, run(), "absolute and clean")
	})
}

func TestInspectCommandRejectsUnenforceablePrivateRoot(t *testing.T) {
	root := testRoot(t)
	info, err := os.Stat(root)
	require.NoError(t, err)
	if info.Mode().Perm()&0o077 == 0 {
		t.Skip("platform enforces private fixture directories")
	}
	fixtureRunEnv(t, root)
	os.Args = []string{"fixture", "inspect"}
	path, before := filepath.Join(root, "names.db"), []byte("existing database must not be opened or replaced")
	require.NoError(t, os.WriteFile(path, before, 0o600))
	require.ErrorContains(t, run(), "private directory")
	after, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.NoFileExists(t, filepath.Join(root, "names.db-wal"))
	require.NoFileExists(t, filepath.Join(root, "names.db-shm"))
}
