package info_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/testutil"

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

	stdout, _ := testutil.CaptureOutput(t, func() {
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

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		rootEnv := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
		rootEnv.PersistentFlags().String("config", "configs/config.yaml", "config file")
		rootEnv.AddCommand(info.NewCommand())
		var out bytes.Buffer
		rootEnv.SetOut(&out)
		rootEnv.SetArgs([]string{"info"})
		require.NoError(t, rootEnv.Execute())
		assert.Contains(t, out.String(), "Config file: "+configPath)
	})

	t.Run("profile output propagates writer failures", func(t *testing.T) {
		writeErr := errors.New("profile line write failed")
		for _, prefix := range []string{
			"Profile: ",
			"Profile source dir: ",
			"Profile destination dir: ",
		} {
			t.Run(prefix, func(t *testing.T) {
				w := &updateLineFailWriter{prefix: prefix, err: writeErr}
				rootFail := &cobra.Command{Use: "root", SilenceUsage: true, SilenceErrors: true}
				rootFail.PersistentFlags().String("config", configPath, "config file")
				rootFail.SetOut(w)
				rootFail.AddCommand(info.NewCommand())
				rootFail.SetArgs([]string{"info", "--profile", "info-prof"})
				err := rootFail.Execute()
				require.ErrorIs(t, err, writeErr)
			})
		}
	})
}
