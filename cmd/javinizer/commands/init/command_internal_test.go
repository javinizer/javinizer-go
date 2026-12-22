package initcmd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/testutil"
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
	dbPath := filepath.Join(dir, "data", "javinizer.db")
	cfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = dbPath })
	return cfgPath, dbPath
}

func noOpDeps(*config.Config) (*commandutil.CoreDeps, error) { return &commandutil.CoreDeps{}, nil }

func TestRunInit_DirectoryCreation(t *testing.T) {
	cfgPath, dbPath := newInitTempSetup(t)
	dataDir := filepath.Dir(dbPath)
	root := &cobra.Command{Use: "root"}
	root.PersistentFlags().String("config", cfgPath, "config file")
	root.AddCommand(NewCommand())
	root.SetArgs([]string{"init"})
	stdout, _ := testutil.CaptureOutput(t, func() { require.NoError(t, root.Execute()) })
	info, err := os.Stat(dataDir)
	require.True(t, err == nil && info.IsDir())
	assert.Contains(t, stdout, "Created data directory")
	assert.Contains(t, stdout, dataDir)
}

func TestRun_Errors(t *testing.T) {
	t.Run("disk config load", func(t *testing.T) {
		path, _ := newInitTempSetup(t)
		err := run(&cobra.Command{}, path, initDeps{
			loadDiskConfig:   func(string) (*config.Config, error) { return nil, errDiskLoadStub },
			saveSparseConfig: func(*config.Config, string, config.SparseSaveContext) error { t.Fatal("must not run"); return nil },
			newDeps:          noOpDeps,
		})
		require.True(t, errors.Is(err, errDiskLoadStub))
		assert.Contains(t, err.Error(), "failed to load disk config")
	})
	t.Run("save sparse", func(t *testing.T) {
		path, _ := newInitTempSetup(t)
		empty, _ := noOpDeps(nil)
		assert.NoError(t, empty.Close())
		err := run(&cobra.Command{}, path, initDeps{
			loadDiskConfig:   config.Load,
			saveSparseConfig: func(*config.Config, string, config.SparseSaveContext) error { return errSaveSparseStub },
			newDeps:          noOpDeps,
		})
		require.True(t, errors.Is(err, errSaveSparseStub))
		assert.Contains(t, err.Error(), "failed to save config")
	})
	t.Run("malformed config", func(t *testing.T) {
		require.ErrorContains(t, run(&cobra.Command{}, testutil.InvalidConfigPath(t), initDeps{}), "failed to load config:")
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
		require.True(t, errors.As(err, &pathErr) && pathErr.Path == blocker)
	})
	t.Run("dependency failure", func(t *testing.T) {
		path, dbPath := newInitTempSetup(t)
		want, calls := errors.New("dependency fixture failure"), 0
		err := run(&cobra.Command{}, path, initDeps{newDeps: func(cfg *config.Config) (*commandutil.CoreDeps, error) {
			calls++
			require.Equal(t, dbPath, cfg.Database.DSN)
			return nil, want
		}})
		require.True(t, errors.Is(err, want) && err.Error() == "failed to initialize dependencies: dependency fixture failure" && calls == 1)
		require.DirExists(t, filepath.Dir(dbPath))
		require.NoFileExists(t, dbPath)
	})
}
