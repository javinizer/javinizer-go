package info_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/info"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/profile"
)

func strPtrInfo(v string) *string        { return &v }
func strSliceInfo(v ...string) *[]string { s := append([]string{}, v...); return &s }

func TestInfoCommand_WithProfile(t *testing.T) {
	t.Setenv("JAVINIZER_DB", "")
	configPath, cfg := createTestConfig(t,
		WithScraperPriority([]string{"r18dev", "dmm"}),
		WithOutputFolder("<ID>"),
	)

	db, err := commandutil.OpenProfileDB(context.Background(), cfg)
	require.NoError(t, err)
	m, err := profile.EncodeModel(&profile.Profile{
		ID:             "info-prof-id",
		Slug:           "info-prof",
		Name:           "Info Profile",
		SourceDir:      filepath.Join(t.TempDir(), "src"),
		DestinationDir: filepath.Join(t.TempDir(), "dst"),
		Overrides: profile.ProfileOverrides{
			Scrapers: &profile.ScrapersOverride{
				Priority: strSliceInfo("dmm"),
			},
			Output: &profile.OutputOverride{
				FolderFormat: strPtrInfo("<ID> [INFO-PROF]"),
			},
		},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), m))
	require.NoError(t, db.Close())

	rootCmd := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(info.NewCommand())
	rootCmd.SetArgs([]string{"info", "--profile", "info-prof"})

	stdout, _ := captureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})
	assert.Contains(t, stdout, "Profile: Info Profile (info-prof)")
	assert.Contains(t, stdout, "Profile source dir:")
	assert.Contains(t, stdout, "Profile destination dir:")
	assert.Contains(t, stdout, "Priority: [dmm]")
	assert.Contains(t, stdout, "<ID> [INFO-PROF]")

	rootMissing := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
	rootMissing.PersistentFlags().String("config", configPath, "config file")
	rootMissing.AddCommand(info.NewCommand())
	rootMissing.SetArgs([]string{"info", "--profile", "does-not-exist"})
	err = rootMissing.Execute()
	require.ErrorIs(t, err, commandutil.ErrProfileNotFound)
}
