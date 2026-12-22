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

func newInitTempSetup(t *testing.T) (configPath, dbPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	configPath = filepath.Join(tmpDir, "config.yaml")
	dbPath = filepath.Join(tmpDir, "data", "javinizer.db")
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	require.NoError(t, config.Save(cfg, configPath))
	return configPath, dbPath
}

func noOpDeps() func(cfg *config.Config) (*commandutil.CoreDeps, error) {
	return func(*config.Config) (*commandutil.CoreDeps, error) {
		return &commandutil.CoreDeps{}, nil
	}
}

func TestRun_DiskConfigLoadError(t *testing.T) {
	configPath, _ := newInitTempSetup(t)
	deps := initDeps{
		loadDiskConfig: func(_ string) (*config.Config, error) {
			return nil, errDiskLoadStub
		},
		saveSparseConfig: func(_ *config.Config, _ string, _ config.SparseSaveContext) error {
			t.Fatal("saveSparseConfig must not run when disk load fails")
			return nil
		},
		newDeps: noOpDeps(),
	}
	err := run(&cobra.Command{}, configPath, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load disk config")
	assert.ErrorIs(t, err, errDiskLoadStub)
}

func TestRun_SaveSparseError(t *testing.T) {
	configPath, _ := newInitTempSetup(t)
	emptyDeps, _ := noOpDeps()(nil)
	assert.NoError(t, emptyDeps.Close())
	deps := initDeps{
		loadDiskConfig: config.Load,
		saveSparseConfig: func(_ *config.Config, _ string, _ config.SparseSaveContext) error {
			return errSaveSparseStub
		},
		newDeps: noOpDeps(),
	}
	err := run(&cobra.Command{}, configPath, deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to save config")
	assert.ErrorIs(t, err, errSaveSparseStub)
}

func TestInitRejectsMalformedConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "invalid.yaml")
	require.NoError(t, os.WriteFile(path, []byte("["), 0o600))
	err := run(&cobra.Command{}, path, initDeps{})
	require.ErrorContains(t, err, "failed to load config:")
}

func TestInitRejectsBlockedDataDirectory(t *testing.T) {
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
}

func TestInitPropagatesDependencyFailure(t *testing.T) {
	path, dbPath := newInitTempSetup(t)
	want := errors.New("dependency fixture failure")
	calls := 0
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
}
