package catalogname

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/stretchr/testify/require"
)

func TestLoadAfterWorkingDirectoryRemoved(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux removed-working-directory contract")
	}
	originalWD, err := os.Getwd()
	require.NoError(t, err)
	originalPWD, hadPWD := os.LookupEnv("PWD")
	parent := t.TempDir()
	emptyChild := filepath.Join(parent, "empty-cwd")
	require.NoError(t, os.Mkdir(emptyChild, 0o700))
	path := filepath.Join(parent, "catalog.db")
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
		require.Equal(t, originalWD, wd)
		pwd, ok := os.LookupEnv("PWD")
		require.Equal(t, hadPWD, ok)
		require.Equal(t, originalPWD, pwd)
	}
	t.Run("unavailable cwd rejects relative catalog", func(t *testing.T) {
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
	t.Run("relative catalog recovers", func(t *testing.T) {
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
