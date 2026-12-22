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

func TestConfigureTUILogging_HonorsJavinizerLogDirFallback(t *testing.T) {
	logDir := t.TempDir()
	t.Setenv("JAVINIZER_LOG_DIR", logDir)

	cfg := &config.Config{}
	cfg.Logging.Output = "stdout"

	logCfg := configureTUILogging(cfg, false)
	assert.Equal(t, filepath.Join(logDir, "javinizer-tui.log"), logCfg.Output)
}

func TestConfigureTUILogging_VerboseFlagSetsDebug(t *testing.T) {
	cfg := &config.Config{}
	cfg.Logging.Output = "stdout"
	cfg.Logging.Level = "info"

	assert.Equal(t, "info", configureTUILogging(cfg, false).Level, "level unchanged when verbose=false")
	assert.Equal(t, "debug", configureTUILogging(cfg, true).Level, "level overridden to debug when verbose=true")
}

type readinessWriter struct {
	destination io.Writer
	ready       chan struct{}
	once        sync.Once
}

func newReadinessWriter(destination io.Writer) *readinessWriter {
	return &readinessWriter{destination: destination, ready: make(chan struct{})}
}

func (w *readinessWriter) Write(p []byte) (int, error) {
	w.once.Do(func() { close(w.ready) })
	return w.destination.Write(p)
}

// Execute the registered command, not just a model constructor: the configured
// repositories, sort factory and event subscriber are built before Bubble Tea runs.
func TestPR260TUICommandStartsAndQuitsWithIsolatedIO(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	require.NoError(t, os.Mkdir(source, 0o755))
	configPath := filepath.Join(dir, "config.yaml")
	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	cfg.Database.DSN = filepath.Join(dir, "javinizer.db")
	logPath := filepath.Join(dir, "tui.log")
	cfg.Logging.Output = logPath
	require.NoError(t, config.Save(cfg, configPath))
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	// This command performs real config, database, and repository bootstrap before
	// Bubble Tea starts. Keep the whole operation bounded, while allowing loaded CI
	// runners enough time to reach the observable first render.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	startedAt := time.Now()
	root := &cobra.Command{Use: "javinizer"}
	root.PersistentFlags().String("config", configPath, "isolated config")
	cmd := NewCommand()
	root.AddCommand(cmd)
	root.SetContext(ctx)
	cmd.SetIn(input)
	output := newReadinessWriter(io.Discard)
	cmd.SetOut(output)
	cmd.SetErr(io.Discard)
	root.SetArgs([]string{"tui", source})
	quitSent := make(chan struct{})
	go func() {
		defer close(quitSent)
		// Send q only after Bubble Tea has rendered, rather than guessing how long
		// real command bootstrap will take on a loaded runner.
		select {
		case <-output.ready:
		case <-ctx.Done():
			return
		}
		_, _ = writer.Write([]byte("q"))
	}()
	err = root.Execute()
	require.NoError(t, err, "TUI must render and terminate via q, not the deadline (elapsed %s, context: %v)", time.Since(startedAt), ctx.Err())
	require.NoError(t, ctx.Err())
	<-quitSent
	require.NoError(t, os.Remove(logPath))
	require.FileExists(t, cfg.Database.DSN)
	require.FileExists(t, configPath)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	require.NotNil(t, database.NewActressRepository(db))
	require.NotNil(t, database.NewMovieRepository(db))
}

func TestPR260TUICommandCancellationIsBounded(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source")
	require.NoError(t, os.Mkdir(source, 0o755))
	configPath := filepath.Join(dir, "config.yaml")
	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	cfg.Database.DSN = filepath.Join(dir, "javinizer.db")
	logPath := filepath.Join(dir, "tui.log")
	cfg.Logging.Output = logPath
	require.NoError(t, config.Save(cfg, configPath))
	input, writer := io.Pipe()
	defer input.Close()
	defer writer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	root := &cobra.Command{Use: "javinizer"}
	root.PersistentFlags().String("config", configPath, "isolated config")
	cmd := NewCommand()
	root.AddCommand(cmd)
	root.SetContext(ctx)
	cmd.SetIn(input)
	cmd.SetOut(io.Discard)
	root.SetArgs([]string{"tui", source})
	err = root.Execute()
	require.Error(t, err)
	require.True(t, errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled), "%v", err)
	require.NoError(t, os.Remove(logPath))
}

func boolPtrTUI(v bool) *bool { return &v }

func TestTUICommand_ProfileResolutionAndErrors(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "profile-src")
	dest := filepath.Join(dir, "profile-dest")
	require.NoError(t, os.MkdirAll(source, 0o755))
	require.NoError(t, os.MkdirAll(dest, 0o755))

	configPath := filepath.Join(dir, "config.yaml")
	cfg, err := config.LoadOrCreate(configPath)
	require.NoError(t, err)
	cfg.Database.DSN = filepath.Join(dir, "javinizer.db")
	cfg.Database.LogLevel = "silent"
	logPath := filepath.Join(dir, "tui.log")
	cfg.Logging.Output = logPath
	require.NoError(t, config.Save(cfg, configPath))

	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	m, err := profile.EncodeModel(&profile.Profile{
		ID:               "tui-prof-id",
		Slug:             "tui-prof",
		Name:             "TUI Profile",
		SourceDir:        source,
		DestinationDir:   dest,
		SelectedScrapers: []string{"r18dev"},
		Overrides: profile.ProfileOverrides{
			Output: &profile.OutputOverride{
				MoveFiles: boolPtrTUI(true),
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	t.Run("missing profile returns clear error", func(t *testing.T) {
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", configPath, "config")
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"tui", "--profile", "missing-prof"})
		err := root.ExecuteContext(context.Background())
		require.ErrorIs(t, err, commandutil.ErrProfileNotFound)
	})

	t.Run("profile move_files conflicts with explicit link-mode", func(t *testing.T) {
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", configPath, "config")
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"tui", "--profile", "tui-prof", "--link-mode", "hard"})
		err := root.ExecuteContext(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "link-mode")
	})

	t.Run("starts and quits cleanly with profile source_dir", func(t *testing.T) {
		input, writer := io.Pipe()
		defer input.Close()
		defer writer.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		root := &cobra.Command{Use: "javinizer"}
		root.PersistentFlags().String("config", configPath, "config")
		cmd := NewCommand()
		root.AddCommand(cmd)
		root.SetContext(ctx)
		cmd.SetIn(input)
		output := newReadinessWriter(io.Discard)
		cmd.SetOut(output)
		cmd.SetErr(io.Discard)
		root.SetArgs([]string{"tui", "--profile", "tui-prof"})

		quitSent := make(chan struct{})
		go func() {
			defer close(quitSent)
			select {
			case <-output.ready:
			case <-ctx.Done():
				return
			}
			_, _ = writer.Write([]byte("q"))
		}()

		err := root.Execute()
		require.NoError(t, err)
		<-quitSent
		_ = os.Remove(logPath)
	})

	t.Run("CLI source, scrapers, and extrafanart flags override profile", func(t *testing.T) {
		overrideSource := filepath.Join(dir, "cli-source")
		require.NoError(t, os.MkdirAll(overrideSource, 0o755))

		input, writer := io.Pipe()
		defer input.Close()
		defer writer.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		root := &cobra.Command{Use: "javinizer"}
		root.PersistentFlags().String("config", configPath, "config")
		cmd := NewCommand()
		root.AddCommand(cmd)
		root.SetContext(ctx)
		cmd.SetIn(input)
		output := newReadinessWriter(io.Discard)
		cmd.SetOut(output)
		cmd.SetErr(io.Discard)
		root.SetArgs([]string{
			"tui",
			"--profile", "tui-prof",
			"--source", overrideSource,
			"--scrapers", "r18dev",
			"--extrafanart=true",
		})

		quitSent := make(chan struct{})
		go func() {
			defer close(quitSent)
			select {
			case <-output.ready:
			case <-ctx.Done():
				return
			}
			_, _ = writer.Write([]byte("q"))
		}()

		err := root.Execute()
		require.NoError(t, err)
		<-quitSent
		_ = os.Remove(logPath)
	})
}
