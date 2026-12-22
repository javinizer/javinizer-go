package tui

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type readinessWriter struct {
	destination io.Writer
	ready       chan struct{}
	once        sync.Once
}

func (w *readinessWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ready) })
	return w.destination.Write(p)
}

func setupTUIConfig(t *testing.T) (string, string, string, *config.Config) {
	t.Helper()
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	require.NoError(t, os.Mkdir(source, 0o755))
	configPath := filepath.Join(dir, "config.yaml")
	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	cfg.Database.DSN = filepath.Join(dir, "javinizer.db")
	cfg.Database.LogLevel = "silent"
	logPath := filepath.Join(dir, "tui.log")
	cfg.Logging.Output = logPath
	require.NoError(t, config.Save(cfg, configPath))
	return dir, source, configPath, cfg
}

func runTUICmd(t *testing.T, configPath string, timeout time.Duration, quitOnReady bool, args ...string) error {
	t.Helper()
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "isolated config")
	cmd := NewCommand()
	root.AddCommand(cmd)
	root.SetContext(ctx)
	cmd.SetIn(input)
	cmd.SetErr(io.Discard)
	output := &readinessWriter{destination: io.Discard, ready: make(chan struct{})}
	cmd.SetOut(output)
	root.SetArgs(append([]string{"tui"}, args...))

	quitSent := make(chan struct{})
	if quitOnReady {
		go func() {
			defer close(quitSent)
			select {
			case <-output.ready:
				_, _ = writer.Write([]byte("q"))
			case <-ctx.Done():
			}
		}()
	} else {
		close(quitSent)
	}
	err := root.Execute()
	<-quitSent
	return err
}

func TestConfigureTUILogging(t *testing.T) {
	logDir := t.TempDir()
	t.Setenv("JAVINIZER_LOG_DIR", logDir)
	cfg := &config.Config{}
	cfg.Logging.Output = "stdout"
	cfg.Logging.Level = "info"

	assert.Equal(t, filepath.Join(logDir, "javinizer-tui.log"), configureTUILogging(cfg, false).Output)
	assert.Equal(t, "info", configureTUILogging(cfg, false).Level)
	assert.Equal(t, "debug", configureTUILogging(cfg, true).Level)
}

func TestPR260TUICommandStartsAndQuitsWithIsolatedIO(t *testing.T) {
	_, source, configPath, cfg := setupTUIConfig(t)
	startedAt := time.Now()
	err := runTUICmd(t, configPath, 30*time.Second, true, source)
	require.NoError(t, err, "TUI must render and terminate via q (elapsed %s)", time.Since(startedAt))
	require.NoError(t, os.Remove(cfg.Logging.Output))
	require.FileExists(t, cfg.Database.DSN)
	require.FileExists(t, configPath)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	require.NotNil(t, database.NewActressRepository(db))
	require.NotNil(t, database.NewMovieRepository(db))
}

func TestPR260TUICommandCancellationIsBounded(t *testing.T) {
	_, source, configPath, cfg := setupTUIConfig(t)
	err := runTUICmd(t, configPath, 500*time.Millisecond, false, source)
	require.Error(t, err)
	require.True(t, errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled), "%v", err)
	require.NoError(t, os.Remove(cfg.Logging.Output))
}

func TestTUICommand_ProfileResolutionAndErrors(t *testing.T) {
	dir, source, configPath, cfg := setupTUIConfig(t)
	dest := filepath.Join(dir, "profile-dest")
	require.NoError(t, os.MkdirAll(dest, 0o755))

	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	moveTrue := true
	m, err := profile.EncodeModel(&profile.Profile{
		ID: "tui-prof-id", Slug: "tui-prof", Name: "TUI Profile",
		SourceDir: source, DestinationDir: dest, SelectedScrapers: []string{"r18dev"},
		Overrides: profile.ProfileOverrides{Output: &profile.OutputOverride{MoveFiles: &moveTrue}},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	t.Run("missing profile returns clear error", func(t *testing.T) {
		require.ErrorIs(t, runTUICmd(t, configPath, 10*time.Second, false, "--profile", "missing-prof"), commandutil.ErrProfileNotFound)
	})

	t.Run("profile move_files conflicts with explicit link-mode", func(t *testing.T) {
		err := runTUICmd(t, configPath, 10*time.Second, false, "--profile", "tui-prof", "--link-mode", "hard")
		require.ErrorContains(t, err, "link-mode")
	})

	t.Run("starts and quits cleanly with profile source_dir", func(t *testing.T) {
		require.NoError(t, runTUICmd(t, configPath, 30*time.Second, true, "--profile", "tui-prof"))
		_ = os.Remove(cfg.Logging.Output)
	})

	t.Run("CLI source, scrapers, and extrafanart flags override profile", func(t *testing.T) {
		overrideSource := filepath.Join(dir, "cli-source")
		require.NoError(t, os.MkdirAll(overrideSource, 0o755))
		require.NoError(t, runTUICmd(t, configPath, 30*time.Second, true,
			"--profile", "tui-prof", "--source", overrideSource, "--scrapers", "r18dev", "--extrafanart=true"))
		_ = os.Remove(cfg.Logging.Output)
	})
}
