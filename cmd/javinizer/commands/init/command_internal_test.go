package initcmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	errDiskLoadStub   = errors.New("disk load stub failure")
	errSaveSparseStub = errors.New("save sparse stub failure")
)

func newInitTempSetup(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath, dbPath := filepath.Join(dir, "config.yaml"), filepath.Join(dir, "data", "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	require.NoError(t, config.Save(cfg, cfgPath))
	return cfgPath, dbPath
}

func noOpDeps(*config.Config) (*commandutil.CoreDeps, error) { return &commandutil.CoreDeps{}, nil }

func TestRun_Errors(t *testing.T) {
	t.Run("disk config load", func(t *testing.T) {
		path, _ := newInitTempSetup(t)
		deps := initDeps{
			loadDiskConfig:   func(string) (*config.Config, error) { return nil, errDiskLoadStub },
			saveSparseConfig: func(*config.Config, string, config.SparseSaveContext) error { t.Fatal("must not run"); return nil },
			newDeps:          noOpDeps,
		}
		err := run(&cobra.Command{}, path, deps)
		require.ErrorIs(t, err, errDiskLoadStub)
		assert.Contains(t, err.Error(), "failed to load disk config")
	})
	t.Run("save sparse", func(t *testing.T) {
		path, _ := newInitTempSetup(t)
		empty, _ := noOpDeps(nil)
		assert.NoError(t, empty.Close())
		deps := initDeps{
			loadDiskConfig:   config.Load,
			saveSparseConfig: func(*config.Config, string, config.SparseSaveContext) error { return errSaveSparseStub },
			newDeps:          noOpDeps,
		}
		err := run(&cobra.Command{}, path, deps)
		require.ErrorIs(t, err, errSaveSparseStub)
		assert.Contains(t, err.Error(), "failed to save config")
	})
	t.Run("malformed config", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "invalid.yaml")
		require.NoError(t, os.WriteFile(path, []byte("["), 0o600))
		require.ErrorContains(t, run(&cobra.Command{}, path, initDeps{}), "failed to load config:")
	})
	t.Run("blocked data directory", func(t *testing.T) {
		path, _ := newInitTempSetup(t)
		cfg, err := config.Load(path)
		require.NoError(t, err)
		blocker := filepath.Join(filepath.Dir(path), "not-a-directory")
		require.NoError(t, os.WriteFile(blocker, []byte("fixture"), 0o600))
		cfg.Database.DSN = filepath.Join(blocker, "database.sqlite")
		require.NoError(t, config.Save(cfg, path))
		t.Setenv("JAVINIZER_DB", cfg.Database.DSN)
		err = run(&cobra.Command{}, path, initDeps{})
		require.ErrorContains(t, err, "failed to create data directory:")
		var pathErr *os.PathError
		require.True(t, errors.As(err, &pathErr))
		require.Equal(t, blocker, pathErr.Path)
	})
	t.Run("dependency failure", func(t *testing.T) {
		path, dbPath := newInitTempSetup(t)
		want, calls := errors.New("dependency fixture failure"), 0
		deps := initDeps{newDeps: func(cfg *config.Config) (*commandutil.CoreDeps, error) {
			calls++
			require.Equal(t, dbPath, cfg.Database.DSN)
			return nil, want
		}}
		err := run(&cobra.Command{}, path, deps)
		require.EqualError(t, err, "failed to initialize dependencies: dependency fixture failure")
		require.ErrorIs(t, err, want)
		require.Equal(t, 1, calls)
		require.DirExists(t, filepath.Dir(dbPath))
		require.NoFileExists(t, dbPath)
	})
}
