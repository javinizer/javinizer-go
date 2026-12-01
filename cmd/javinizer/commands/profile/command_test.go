package profile_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	profilecmd "github.com/javinizer/javinizer-go/cmd/javinizer/commands/profile"
	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/profile"
	"github.com/javinizer/javinizer-go/internal/testutil"
)

func setupProfileCmdEnv(t *testing.T, customize func(*config.Config)) (string, *config.Config) {
	t.Helper()
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_CONFIG", "")
	t.Setenv("JAVINIZER_HOME", t.TempDir())
	root := t.TempDir()
	configPath, cfg := testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN = filepath.Join(root, "profiles.db")
		c.Database.LogLevel = "silent"
		c.Metadata.Translation.OpenAI.APIKey = "super-secret-openai-key"
		c.Scrapers.Proxy.Enabled = true
		c.Scrapers.Proxy.DefaultProfile = "main"
		c.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{
			"main": {URL: "http://user:secretpass@127.0.0.1:8888"},
		}
		if customize != nil {
			customize(c)
		}
	})
	return configPath, cfg
}

func execProfileCmd(t *testing.T, configPath string, stdin string, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	cmd := profilecmd.NewCommand()
	root.AddCommand(cmd)

	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	if stdin != "" {
		root.SetIn(strings.NewReader(stdin))
	}
	root.SetArgs(append([]string{"profile"}, args...))
	err := root.ExecuteContext(context.Background())
	return out.String(), err
}

func TestProfileCommand_CreateListShowExportImportDelete(t *testing.T) {
	configPath, cfg := setupProfileCmdEnv(t, nil)

	out, err := execProfileCmd(t, configPath, "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "No profiles configured.")

	out, err = execProfileCmd(t, configPath, "", "create", "VR 4K",
		"--description", "High bitrate VR",
		"--source-dir", "/in/vr",
		"--dest-dir", "/out/vr",
	)
	require.NoError(t, err)
	assert.Contains(t, out, `Created profile "VR 4K"`)
	assert.Contains(t, out, "slug: vr-4k")

	_, err = execProfileCmd(t, configPath, "", "create", "VR 4K Duplicate", "--slug", "vr-4k")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	_, err = execProfileCmd(t, configPath, "", "create", "default")
	require.Error(t, err)

	_, err = execProfileCmd(t, configPath, "", "create", "Default Profile", "--slug", "default")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "reserved")

	out, err = execProfileCmd(t, configPath, "", "create", "VR Cloned", "--clone-from", "vr-4k", "--dest-dir", "/out/vr2")
	require.NoError(t, err)
	assert.Contains(t, out, "slug: vr-cloned")

	_, err = execProfileCmd(t, configPath, "", "create", "Bad Clone", "--clone-from", "missing-src")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "source profile lookup failed")

	out, err = execProfileCmd(t, configPath, "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "SLUG")
	assert.Contains(t, out, "vr-4k")
	assert.Contains(t, out, "vr-cloned")
	assert.Contains(t, out, "/in/vr")
	assert.Contains(t, out, "/out/vr2")
	assert.Contains(t, out, "Total: 2 profile(s)")

	out, err = execProfileCmd(t, configPath, "", "show", "vr-4k")
	require.NoError(t, err)
	assert.Contains(t, out, "Slug:")
	assert.Contains(t, out, "vr-4k")
	assert.Contains(t, out, "High bitrate VR")

	out, err = execProfileCmd(t, configPath, "", "show", "VR 4K", "--effective")
	require.NoError(t, err)
	assert.NotContains(t, out, "super-secret-openai-key")
	assert.NotContains(t, out, "secretpass")
	var parsedCfg config.Config
	require.NoError(t, yaml.Unmarshal([]byte(out), &parsedCfg))
	assert.Equal(t, cfg.Scrapers.Priority, parsedCfg.Scrapers.Priority)

	exportPath := filepath.Join(t.TempDir(), "vr-4k.yaml")
	out, err = execProfileCmd(t, configPath, "", "export", "vr-4k", "--output", exportPath)
	require.NoError(t, err)
	assert.Contains(t, out, exportPath)
	exportedBytes, err := os.ReadFile(exportPath)
	require.NoError(t, err)
	assert.Contains(t, string(exportedBytes), "slug: vr-4k")

	stdoutYAML, err := execProfileCmd(t, configPath, "", "export", "vr-4k")
	require.NoError(t, err)
	assert.Equal(t, string(exportedBytes), stdoutYAML)

	_, err = execProfileCmd(t, configPath, "", "import", exportPath)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "already exists")

	importYAML := `slug: imported-anime
name: Imported Anime
description: Anime workflow
source_dir: /in/anime
destination_dir: /out/anime
selected_scrapers:
  - r18dev
overrides:
  output:
    folder_format: "<ID> [ANIME]"
`
	importFile := filepath.Join(t.TempDir(), "anime.yaml")
	require.NoError(t, os.WriteFile(importFile, []byte(importYAML), 0o644))
	out, err = execProfileCmd(t, configPath, "", "import", importFile)
	require.NoError(t, err)
	assert.Contains(t, out, `Imported profile "Imported Anime"`)
	assert.Contains(t, out, "slug: imported-anime")

	out, err = execProfileCmd(t, configPath, "", "show", "imported-anime")
	require.NoError(t, err)
	assert.Contains(t, out, "Overridden Sections:  output")
	assert.Contains(t, out, "folder_format: <ID> [ANIME]")

	out, err = execProfileCmd(t, configPath, "", "show", "imported-anime", "--effective")
	require.NoError(t, err)
	var effectiveAnime config.Config
	require.NoError(t, yaml.Unmarshal([]byte(out), &effectiveAnime))
	assert.Equal(t, "<ID> [ANIME]", effectiveAnime.Output.Template.FolderFormat)

	out, err = execProfileCmd(t, configPath, "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "imported-anime")
	assert.Contains(t, out, "output")

	stdinYAML := `name: Stdin Profile
overrides:
  metadata:
    nfo:
      enabled: false
`
	out, err = execProfileCmd(t, configPath, stdinYAML, "import", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "slug: stdin-profile")

	out, err = execProfileCmd(t, configPath, "", "delete", "stdin-profile")
	require.NoError(t, err)
	assert.Contains(t, out, `Deleted profile "Stdin Profile"`)

	_, err = execProfileCmd(t, configPath, "", "show", "stdin-profile")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "profile not found")

	_, err = execProfileCmd(t, configPath, "", "delete", "stdin-profile")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "profile not found")
}

func TestProfileCommand_ValidationAndErrorPaths(t *testing.T) {
	configPath, cfg := setupProfileCmdEnv(t, nil)

	_, err := execProfileCmd(t, configPath, "", "import", filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)

	_, err = execProfileCmd(t, configPath, ":::[bad-yaml", "import", "-")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unmarshal profile YAML")

	badPriorityYAML := "slug: bad-priority\nname: Bad Priority\noverrides:\n  scrapers:\n    priority: []\n"
	_, err = execProfileCmd(t, configPath, badPriorityYAML, "import", "-")
	require.Error(t, err)

	badOpModeYAML := "slug: bad-op-mode\nname: Bad Op Mode\noverrides:\n  output:\n    operation_mode: bogus-mode\n"
	_, err = execProfileCmd(t, configPath, badOpModeYAML, "import", "-")
	require.Error(t, err)

	forbiddenYAML := "slug: forbidden\nname: Forbidden\noverrides:\n  scrapers:\n    overrides:\n      dmm:\n        extra:\n          api_key: nope\n"
	_, err = execProfileCmd(t, configPath, forbiddenYAML, "import", "-")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "api_key")

	_, err = execProfileCmd(t, configPath, "", "export", "nonexistent")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "profile not found")

	_, err = execProfileCmd(t, configPath, "", "create", "Export Target", "--slug", "export-target")
	require.NoError(t, err)

	badOutDir := filepath.Join(t.TempDir(), "nonexistent-dir", "out.yaml")
	_, err = execProfileCmd(t, configPath, "", "export", "export-target", "--output", badOutDir)
	require.Error(t, err)

	db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	prof, err := database.NewProfileRepository(db).FindBySlug(context.Background(), "export-target")
	require.NoError(t, err)
	decoded, err := profile.DecodeModel(prof)
	require.NoError(t, err)
	assert.Equal(t, "Export Target", decoded.Name)

	t.Run("JAVINIZER_CONFIG env fallback", func(t *testing.T) {
		t.Setenv("JAVINIZER_CONFIG", configPath)
		root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
		root.PersistentFlags().String("config", "configs/config.yaml", "config file")
		root.AddCommand(profilecmd.NewCommand())
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs([]string{"profile", "list"})
		require.NoError(t, root.Execute())
		assert.Contains(t, out.String(), "export-target")
	})

	encodedPlanProf, err := profile.EncodeModel(&profile.Profile{
		ID:               "plan-prof-id",
		Slug:             "plan-prof",
		Name:             "Plan Prof",
		Version:          1,
		SelectedScrapers: []string{"libredmm"},
		DefaultApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/out/plan"),
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), encodedPlanProf))

	showOut, err := execProfileCmd(t, configPath, "", "show", "plan-prof")
	require.NoError(t, err)
	assert.Contains(t, showOut, "Selected Scrapers:    libredmm")
	assert.Contains(t, showOut, "default_apply_plan:")

	_, err = execProfileCmd(t, configPath, "", "create", "Plan Clone", "--clone-from", "plan-prof")
	require.NoError(t, err)

	require.NoError(t, db.DB.Exec("INSERT INTO profiles (id, slug, name, version, overrides) VALUES (?, ?, ?, ?, ?)",
		"corrupt-id", "corrupt-slug", "Corrupt", 1, "{bad-json",
	).Error)

	_, err = execProfileCmd(t, configPath, "", "list")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to decode profile")

	badCfgPath := testutil.UnreachableConfigPath(t)
	for _, args := range [][]string{
		{"list"},
		{"show", "export-target"},
		{"show", "export-target", "--effective"},
		{"create", "Fail Open"},
		{"delete", "export-target"},
		{"export", "export-target"},
		{"import", importTempYAML(t)},
	} {
		_, err = execProfileCmd(t, badCfgPath, "", args...)
		require.Error(t, err, "expected error for args %v", args)
	}
}

type failingWriter struct {
	failAt int
	calls  int
	err    error
}

func (f *failingWriter) Write(p []byte) (int, error) {
	f.calls++
	if f.calls == f.failAt {
		return 0, f.err
	}
	return len(p), nil
}

func execProfileCmdWithWriter(t *testing.T, configPath string, out io.Writer, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(profilecmd.NewCommand())
	root.SetOut(out)
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"profile"}, args...))
	return root.ExecuteContext(context.Background())
}

func TestProfileCommand_DBAndOutputErrors(t *testing.T) {
	t.Run("OpenProfileDB failure in profile command", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", "")
		t.Setenv("JAVINIZER_CONFIG", "")
		t.Setenv("JAVINIZER_HOME", t.TempDir())
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0o600))
		badDBCfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) {
			c.Database.DSN = filepath.Join(blockingFile, "profiles.db")
		})
		_, err := execProfileCmd(t, badDBCfgPath, "", "list")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to create database directory")
	})

	t.Run("show effective error, output writer errors, delete trigger error, and list query error", func(t *testing.T) {
		configPath, cfg := setupProfileCmdEnv(t, nil)
		db, err := database.New(&database.Config{Type: "sqlite", DSN: cfg.Database.DSN, LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		require.NoError(t, db.RunMigrationsOnStartup(context.Background()))

		boolTrue := true
		provider := "deepl"
		badApplyProf, err := profile.EncodeModel(&profile.Profile{
			ID:      "bad-effective-id",
			Slug:    "bad-effective",
			Name:    "Bad Effective",
			Version: 1,
			Overrides: profile.ProfileOverrides{
				Metadata: &profile.MetadataOverride{
					Translation: &profile.TranslationOverride{
						Enabled:  &boolTrue,
						Provider: &provider,
					},
				},
			},
		})
		require.NoError(t, err)
		require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), badApplyProf))

		validYAML := "slug: show-prof\nname: Show Prof\noverrides:\n  output:\n    folder_format: \"<ID>\"\n"
		_, err = execProfileCmd(t, configPath, validYAML, "import", "-")
		require.NoError(t, err)

		_, err = execProfileCmd(t, configPath, "", "show", "bad-effective", "--effective")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid merged config")

		writeErr := errors.New("write failed")
		require.ErrorIs(t, execProfileCmdWithWriter(t, configPath, &failingWriter{failAt: 1, err: writeErr}, "list"), writeErr)
		require.ErrorIs(t, execProfileCmdWithWriter(t, configPath, &failingWriter{failAt: 2, err: writeErr}, "list"), writeErr)

		require.ErrorIs(t, execProfileCmdWithWriter(t, configPath, &failingWriter{failAt: 1, err: writeErr}, "show", "show-prof"), writeErr)
		require.ErrorIs(t, execProfileCmdWithWriter(t, configPath, &failingWriter{failAt: 10, err: writeErr}, "show", "show-prof"), writeErr)
		require.ErrorIs(t, execProfileCmdWithWriter(t, configPath, &failingWriter{failAt: 11, err: writeErr}, "show", "show-prof"), writeErr)

		require.NoError(t, db.DB.Exec("CREATE TRIGGER block_profile_delete BEFORE DELETE ON profiles BEGIN SELECT RAISE(ABORT, 'delete blocked'); END").Error)
		_, err = execProfileCmd(t, configPath, "", "delete", "show-prof")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to delete profile")

		require.NoError(t, db.DB.Exec("DROP TABLE profiles").Error)
		_, err = execProfileCmd(t, configPath, "", "list")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to list profiles")
	})
}

func importTempYAML(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ok.yaml")
	require.NoError(t, os.WriteFile(p, []byte("name: Valid Import\n"), 0o644))
	return p
}
