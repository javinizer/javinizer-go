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

func setupProfileCmdEnv(t *testing.T) (string, *config.Config) {
	t.Helper()
	t.Setenv("JAVINIZER_DB", "")
	t.Setenv("JAVINIZER_CONFIG", "")
	t.Setenv("JAVINIZER_HOME", t.TempDir())
	root := t.TempDir()
	return testutil.CreateTestConfig(t, func(c *config.Config) {
		c.Database.DSN, c.Database.LogLevel = filepath.Join(root, "profiles.db"), "silent"
		c.Metadata.Translation.OpenAI.APIKey = "super-secret-openai-key"
		c.Scrapers.Proxy.Enabled, c.Scrapers.Proxy.DefaultProfile = true, "main"
		c.Scrapers.Proxy.Profiles = map[string]models.ProxyProfile{"main": {URL: "http://user:secretpass@127.0.0.1:8888"}}
	})
}

func execProfile(t *testing.T, configPath, stdin string, out io.Writer, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(profilecmd.NewCommand())
	root.SetOut(out)
	root.SetErr(io.Discard)
	if buf, ok := out.(*bytes.Buffer); ok {
		root.SetErr(buf)
	}
	if stdin != "" {
		root.SetIn(strings.NewReader(stdin))
	}
	root.SetArgs(append([]string{"profile"}, args...))
	return root.ExecuteContext(context.Background())
}

func execProfileCmd(t *testing.T, configPath, stdin string, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := execProfile(t, configPath, stdin, &out, args...)
	return out.String(), err
}

func openTestProfileDB(t *testing.T, dsn string) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestProfileCommand_CreateListShowExportImportDelete(t *testing.T) {
	configPath, cfg := setupProfileCmdEnv(t)
	out, err := execProfileCmd(t, configPath, "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "No profiles configured.")

	out, err = execProfileCmd(t, configPath, "", "create", "VR 4K", "--description", "High bitrate VR", "--source-dir", "/in/vr", "--dest-dir", "/out/vr")
	require.NoError(t, err)
	assert.Contains(t, out, `Created profile "VR 4K"`)
	assert.Contains(t, out, "slug: vr-4k")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"create", "VR 4K Duplicate", "--slug", "vr-4k"}, "already exists"}, {[]string{"create", "default"}, ""},
		{[]string{"create", "Default Profile", "--slug", "default"}, "reserved"}, {[]string{"create", "Bad Clone", "--clone-from", "missing-src"}, "source profile lookup failed"},
	} {
		_, err = execProfileCmd(t, configPath, "", tc.args...)
		require.Error(t, err)
		assert.Contains(t, err.Error(), tc.want)
	}

	out, err = execProfileCmd(t, configPath, "", "create", "VR Cloned", "--clone-from", "vr-4k", "--dest-dir", "/out/vr2")
	require.NoError(t, err)
	assert.Contains(t, out, "slug: vr-cloned")
	out, err = execProfileCmd(t, configPath, "", "list")
	require.NoError(t, err)
	for _, s := range []string{"SLUG", "vr-4k", "vr-cloned", "/in/vr", "/out/vr2", "Total: 2 profile(s)"} {
		assert.Contains(t, out, s)
	}
	out, err = execProfileCmd(t, configPath, "", "show", "vr-4k")
	require.NoError(t, err)
	for _, s := range []string{"Slug:", "vr-4k", "High bitrate VR"} {
		assert.Contains(t, out, s)
	}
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
	require.ErrorContains(t, err, "already exists")

	importFile := filepath.Join(t.TempDir(), "anime.yaml")
	require.NoError(t, os.WriteFile(importFile, []byte("slug: imported-anime\nname: Imported Anime\ndescription: Anime workflow\nsource_dir: /in/anime\ndestination_dir: /out/anime\nselected_scrapers:\n  - r18dev\noverrides:\n  output:\n    folder_format: \"<ID> [ANIME]\"\n"), 0o644))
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

	out, err = execProfileCmd(t, configPath, "name: Stdin Profile\noverrides:\n  metadata:\n    nfo:\n      enabled: false\n", "import", "-")
	require.NoError(t, err)
	assert.Contains(t, out, "slug: stdin-profile")
	out, err = execProfileCmd(t, configPath, "", "delete", "stdin-profile")
	require.NoError(t, err)
	assert.Contains(t, out, `Deleted profile "Stdin Profile"`)
	for _, args := range [][]string{{"show", "stdin-profile"}, {"delete", "stdin-profile"}} {
		_, err = execProfileCmd(t, configPath, "", args...)
		require.ErrorContains(t, err, "profile not found")
	}
}

func TestProfileCommand_ValidationAndErrorPaths(t *testing.T) {
	configPath, cfg := setupProfileCmdEnv(t)
	for _, tc := range []struct {
		stdin, want string
		args        []string
	}{
		{"", "", []string{"import", filepath.Join(t.TempDir(), "missing.yaml")}},
		{":::[bad-yaml", "unmarshal profile YAML", []string{"import", "-"}},
		{"slug: bad-op-mode\nname: Bad Op Mode\noverrides:\n  output:\n    operation_mode: bogus-mode\n", "", []string{"import", "-"}},
		{"slug: forbidden\nname: Forbidden\noverrides:\n  scrapers:\n    overrides:\n      dmm:\n        extra:\n          api_key: nope\n", "api_key", []string{"import", "-"}},
		{"", "profile not found", []string{"export", "nonexistent"}},
	} {
		_, err := execProfileCmd(t, configPath, tc.stdin, tc.args...)
		require.Error(t, err)
		assert.Contains(t, err.Error(), tc.want)
	}
	_, err := execProfileCmd(t, configPath, "", "create", "Export Target", "--slug", "export-target")
	require.NoError(t, err)
	_, err = execProfileCmd(t, configPath, "", "export", "export-target", "--output", filepath.Join(t.TempDir(), "nonexistent-dir", "out.yaml"))
	require.Error(t, err)
	db := openTestProfileDB(t, cfg.Database.DSN)
	prof, err := database.NewProfileRepository(db).FindBySlug(context.Background(), "export-target")
	require.NoError(t, err)
	decoded, err := profile.DecodeModel(prof)
	require.NoError(t, err)
	assert.Equal(t, "Export Target", decoded.Name)

	t.Setenv("JAVINIZER_CONFIG", configPath)
	out, err := execProfileCmd(t, "configs/config.yaml", "", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "export-target")

	encodedPlanProf, err := profile.EncodeModel(&profile.Profile{
		ID: "plan-prof-id", Slug: "plan-prof", Name: "Plan Prof", Version: 1,
		SelectedScrapers: []string{"libredmm"}, DefaultApplyPlan: applyplan.Default(applyplan.VideoOperationOrganize, "/out/plan"),
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), encodedPlanProf))
	showOut, err := execProfileCmd(t, configPath, "", "show", "plan-prof")
	require.NoError(t, err)
	assert.Contains(t, showOut, "Selected Scrapers:    libredmm")
	assert.Contains(t, showOut, "default_apply_plan:")
	_, err = execProfileCmd(t, configPath, "", "create", "Plan Clone", "--clone-from", "plan-prof")
	require.NoError(t, err)

	require.NoError(t, db.DB.Exec("INSERT INTO profiles (id, slug, name, version, overrides) VALUES (?, ?, ?, ?, ?)", "corrupt-id", "corrupt-slug", "Corrupt", 1, "{bad-json").Error)
	_, err = execProfileCmd(t, configPath, "", "list")
	require.ErrorContains(t, err, "failed to decode profile")

	okImport := filepath.Join(t.TempDir(), "ok.yaml")
	require.NoError(t, os.WriteFile(okImport, []byte("name: Valid Import\n"), 0o644))
	badCfgPath := testutil.UnreachableConfigPath(t)
	for _, args := range [][]string{{"list"}, {"show", "export-target"}, {"show", "export-target", "--effective"}, {"create", "Fail Open"}, {"delete", "export-target"}, {"export", "export-target"}, {"import", okImport}} {
		_, err = execProfileCmd(t, badCfgPath, "", args...)
		require.Error(t, err, "args=%v", args)
	}
}

type failingWriter struct {
	failAt, calls int
	err           error
}

func (f *failingWriter) Write(p []byte) (int, error) {
	if f.calls++; f.calls == f.failAt {
		return 0, f.err
	}
	return len(p), nil
}

func TestProfileCommand_DBAndOutputErrors(t *testing.T) {
	t.Run("OpenProfileDB failure", func(t *testing.T) {
		t.Setenv("JAVINIZER_DB", "")
		t.Setenv("JAVINIZER_CONFIG", "")
		t.Setenv("JAVINIZER_HOME", t.TempDir())
		blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
		require.NoError(t, os.WriteFile(blockingFile, []byte("x"), 0o600))
		badDBCfgPath, _ := testutil.CreateTestConfig(t, func(c *config.Config) { c.Database.DSN = filepath.Join(blockingFile, "profiles.db") })
		_, err := execProfileCmd(t, badDBCfgPath, "", "list")
		require.ErrorContains(t, err, "failed to create database directory")
	})

	configPath, cfg := setupProfileCmdEnv(t)
	db := openTestProfileDB(t, cfg.Database.DSN)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	boolTrue, provider := true, "deepl"
	badApplyProf, err := profile.EncodeModel(&profile.Profile{
		ID: "bad-effective-id", Slug: "bad-effective", Name: "Bad Effective", Version: 1,
		Overrides: profile.ProfileOverrides{Metadata: &profile.MetadataOverride{Translation: &profile.TranslationOverride{Enabled: &boolTrue, Provider: &provider}}},
	})
	require.NoError(t, err)
	require.NoError(t, database.NewProfileRepository(db).Create(context.Background(), badApplyProf))
	_, err = execProfileCmd(t, configPath, "slug: show-prof\nname: Show Prof\noverrides:\n  output:\n    folder_format: \"<ID>\"\n", "import", "-")
	require.NoError(t, err)
	_, err = execProfileCmd(t, configPath, "", "show", "bad-effective", "--effective")
	require.ErrorContains(t, err, "invalid merged config")

	writeErr := errors.New("write failed")
	for _, tc := range []struct {
		failAt int
		args   []string
	}{{1, []string{"list"}}, {2, []string{"list"}}, {1, []string{"show", "show-prof"}}, {10, []string{"show", "show-prof"}}, {11, []string{"show", "show-prof"}}} {
		require.ErrorIs(t, execProfile(t, configPath, "", &failingWriter{failAt: tc.failAt, err: writeErr}, tc.args...), writeErr)
	}
	require.NoError(t, db.DB.Exec("CREATE TRIGGER block_profile_delete BEFORE DELETE ON profiles BEGIN SELECT RAISE(ABORT, 'delete blocked'); END").Error)
	_, err = execProfileCmd(t, configPath, "", "delete", "show-prof")
	require.ErrorContains(t, err, "failed to delete profile")
	require.NoError(t, db.DB.Exec("DROP TABLE profiles").Error)
	_, err = execProfileCmd(t, configPath, "", "list")
	require.ErrorContains(t, err, "failed to list profiles")
}
