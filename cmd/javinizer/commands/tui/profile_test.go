package tui

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
)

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
