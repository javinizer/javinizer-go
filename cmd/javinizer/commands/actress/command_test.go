package actress_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/cmd/javinizer/commands/actress"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/testutil"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupActressTestDB(t *testing.T) (string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))

	testCfg := config.DefaultConfig(nil, nil)
	testCfg.Database.DSN = dbPath
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(testCfg, configPath))

	db, err := database.New(&database.Config{Type: testCfg.Database.Type, DSN: testCfg.Database.DSN, LogLevel: testCfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())

	return configPath, dbPath
}

func seedActresses(t *testing.T, configPath string, actresses ...*models.Actress) {
	t.Helper()
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()

	repo := database.NewActressRepository(db)
	for _, actress := range actresses {
		require.NoError(t, repo.Create(context.TODO(), actress))
	}
}

func TestActressCommand_MergeInteractive(t *testing.T) {
	configPath, _ := setupActressTestDB(t)
	target := &models.Actress{DMMID: 0, FirstName: "Target", LastName: "Actor", JapaneseName: "共通"}
	source := &models.Actress{DMMID: 1, FirstName: "Source", LastName: "Actor", JapaneseName: "共通"}
	seedActresses(t, configPath, target, source)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(actress.NewCommand())
	rootCmd.SetArgs([]string{
		"actress", "merge",
		"--target", strconv.FormatUint(uint64(target.ID), 10),
		"--source", strconv.FormatUint(uint64(source.ID), 10),
		"--yes",
	})
	rootCmd.SetIn(strings.NewReader("\ns\n\n\n\n"))

	stdout, _ := testutil.CaptureOutput(t, func() {
		err := rootCmd.Execute()
		require.NoError(t, err)
	})

	assert.Contains(t, stdout, "Reviewing 5 scalar field")
	assert.Contains(t, stdout, "Merged actress")

	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := database.NewActressRepository(db)

	merged, err := repo.FindByID(context.TODO(), target.ID)
	require.NoError(t, err)
	assert.Equal(t, "Source", merged.FirstName)
}

func isolateActressCLI(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
		t.Setenv(key, filepath.Join(root, key))
	}
	return root
}

// Every invocation gets a fresh Cobra tree and exercises its public flag/RunE
// path. Capture both command writers and the export summary's process stdout.
func executeActressCLI(t *testing.T, configPath string, input io.Reader, args ...string) (string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(actress.NewCommand())
	var output, diagnostics bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&diagnostics)
	root.SetIn(input)
	root.SetArgs(append([]string{"--config", configPath, "actress"}, args...))
	var err error
	stdout, stderr := testutil.CaptureOutput(t, func() { err = root.Execute() })
	return output.String() + diagnostics.String() + stdout + stderr, err
}

type actressCLIMovieLink struct {
	MovieContentID string
	ActressID      uint
}

type actressCLIMergeState struct {
	Actresses []models.Actress
	Aliases   []models.ActressAlias
	Movies    []models.Movie
	Links     []actressCLIMovieLink
	Credits   []models.MovieCredit
}

func snapshotActressCLIMerge(t *testing.T, db *database.DB) actressCLIMergeState {
	t.Helper()
	var state actressCLIMergeState
	require.NoError(t, db.Order("id").Find(&state.Actresses).Error)
	require.NoError(t, db.Order("id").Find(&state.Aliases).Error)
	require.NoError(t, db.Order("content_id").Find(&state.Movies).Error)
	require.NoError(t, db.Table("movie_actresses").Order("movie_content_id, actress_id").Find(&state.Links).Error)
	require.NoError(t, db.Order("id").Find(&state.Credits).Error)
	return state
}

func setupActressCLIMergeFixture(t *testing.T) (string, *database.DB, models.Actress, models.Actress) {
	t.Helper()
	isolateActressCLI(t)
	configPath, _ := setupActressTestDB(t)
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	// Complete the same migrations and default-alias/word seeding as command
	// startup before taking any logical snapshots. SQLite file bytes are not
	// a useful mutation oracle across legitimate startup and WAL activity.
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	target := models.Actress{DMMID: 71001, FirstName: "Target", LastName: "Fixture", JapaneseName: "試験対象", Aliases: "target fixture alias"}
	source := models.Actress{DMMID: 71002, FirstName: "Source", LastName: "Example", JapaneseName: "試験元", Aliases: "source fixture alias"}
	seedActresses(t, configPath, &target, &source)
	aliases := []models.ActressAlias{
		{AliasName: "target fixture alias", CanonicalName: target.JapaneseName},
		{AliasName: "source fixture alias", CanonicalName: source.JapaneseName},
	}
	require.NoError(t, deps.DB.Create(&aliases).Error)
	movie := models.Movie{ContentID: "cli-merge-fixture", ID: "CLI-MERGE-FIXTURE", Title: "Merge fixture", RenderGeneration: 7, Actresses: []models.Actress{source}}
	require.NoError(t, deps.DB.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: source.FullName(), CreditedJapaneseName: source.JapaneseName, Origin: string(models.CreditOriginUser)}
	require.NoError(t, deps.DB.Create(&credit).Error)
	return configPath, deps.DB, target, source
}

func actressCLIMergeArgs(targetID, sourceID uint) []string {
	return []string{"merge", "--target", strconv.FormatUint(uint64(targetID), 10), "--source", strconv.FormatUint(uint64(sourceID), 10)}
}

func TestActressCLIInterruptedFieldReviewDoesNotMerge(t *testing.T) {
	configPath, db, target, source := setupActressCLIMergeFixture(t)
	before := snapshotActressCLIMerge(t, db)
	output, err := executeActressCLI(t, configPath, strings.NewReader(""), actressCLIMergeArgs(target.ID, source.ID)...)
	require.ErrorIs(t, err, io.EOF)
	require.Contains(t, output, "Preparing merge source")
	require.Contains(t, output, "Choose value [t=target/s=source")
	require.NotContains(t, output, "Apply merge?")
	require.NotContains(t, output, "Merged actress")
	require.Equal(t, before, snapshotActressCLIMerge(t, db), "EOF during field review must leave identities, aliases, movie links, and credits unchanged")
}

func TestActressCLILateMergeFailureRollsBackAndCanRetry(t *testing.T) {
	configPath, db, target, source := setupActressCLIMergeFixture(t)
	before := snapshotActressCLIMerge(t, db)
	// Source deletion happens after identity/DMM, alias, association, and credit
	// writes. A real constraint in this owned fixture fails that late operation.
	require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TRIGGER block_cli_merge_delete
		BEFORE DELETE ON actresses WHEN OLD.id = %d
		BEGIN SELECT RAISE(ABORT, 'blocked merge deletion'); END`, source.ID)).Error)
	args := append(actressCLIMergeArgs(target.ID, source.ID), "--non-interactive", "--prefer", "source")
	output, err := executeActressCLI(t, configPath, strings.NewReader(""), args...)
	require.ErrorContains(t, err, "blocked merge deletion")
	require.ErrorContains(t, err, fmt.Sprintf("merge source actress %d", source.ID))
	require.NotContains(t, output, "Merged actress")
	require.NotContains(t, output, "Updated movies:")
	require.Equal(t, before, snapshotActressCLIMerge(t, db), "late deletion failure must roll back all fixture state, including the temporary source DMM ID")

	require.NoError(t, db.Exec("DROP TRIGGER block_cli_merge_delete").Error)
	output, err = executeActressCLI(t, configPath, strings.NewReader(""), args...)
	require.NoError(t, err)
	require.Contains(t, output, fmt.Sprintf("Merged actress #%d into #%d", source.ID, target.ID))
	require.Contains(t, output, "Updated movies: 1")
	after := snapshotActressCLIMerge(t, db)
	require.Len(t, after.Actresses, 1, "retry must delete the source, not duplicate either identity")
	merged := after.Actresses[0]
	require.Equal(t, target.ID, merged.ID)
	require.Equal(t, source.DMMID, merged.DMMID)
	require.Equal(t, source.FirstName, merged.FirstName)
	require.Equal(t, source.LastName, merged.LastName)
	require.Equal(t, source.JapaneseName, merged.JapaneseName)
	require.Contains(t, strings.Split(merged.Aliases, "|"), "target fixture alias")
	require.Contains(t, strings.Split(merged.Aliases, "|"), "source fixture alias")
	for _, name := range []string{"target fixture alias", "source fixture alias", target.JapaneseName} {
		var alias models.ActressAlias
		require.NoError(t, db.Where("alias_name = ?", name).First(&alias).Error)
		require.Equal(t, source.JapaneseName, alias.CanonicalName)
	}
	require.Equal(t, []actressCLIMovieLink{{MovieContentID: "cli-merge-fixture", ActressID: target.ID}}, after.Links)
	require.Len(t, after.Credits, 1)
	wantCredit := before.Credits[0]
	wantCredit.ActressID = target.ID
	wantCredit.UpdatedAt = after.Credits[0].UpdatedAt
	require.Equal(t, wantCredit, after.Credits[0], "retry must move the existing credit without losing its provenance")
}

func executeCreditCLI(configPath string, args ...string) (string, error) {
	root := &cobra.Command{Use: "javinizer", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(actress.NewCommand())
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs(append([]string{"actress"}, args...))
	err := root.Execute()
	return output.String(), err
}

func TestCreditCLIValidation(t *testing.T) {
	for _, args := range [][]string{
		{"credit", "add"}, {"credit", "add", "movie"}, {"credit", "add", "movie", "extra", "--actress-id", "1"},
		{"credit", "add", "movie", "--actress-id", "0"}, {"credit", "add", " ", "--actress-id", "1"},
		{"credit", "add", "movie", "--actress-id", "-1"}, {"list", "extra"}, {"search"}, {"search", " "},
		{"list", "--limit", "0"}, {"list", "--limit", "1001"}, {"search", "name", "--offset", "-1"},
	} {
		t.Run(strconv.Itoa(len(args))+args[len(args)-1], func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "must-not-exist.yaml")
			_, err := executeCreditCLI(configPath, args...)
			require.Error(t, err)
			_, err = os.Stat(configPath)
			require.True(t, os.IsNotExist(err))
		})
	}
}

func TestCreditCLIAddDatabaseOnly(t *testing.T) {
	configPath, dbPath := setupActressTestDB(t)
	identity := &models.Actress{FirstName: "Manual", Verified: true}
	seedActresses(t, configPath, identity)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	movie := &models.Movie{ContentID: "cli-content", ID: "CLI-001", Title: "Existing"}
	require.NoError(t, db.Create(movie).Error)
	nfoPath := filepath.Join(filepath.Dir(configPath), "CLI-001.nfo")
	require.NoError(t, os.WriteFile(nfoPath, []byte("original NFO"), 0600))
	for range 2 {
		output, err := executeCreditCLI(configPath, "credit", "add", "CLI-001", "--actress-id", strconv.FormatUint(uint64(identity.ID), 10))
		require.NoError(t, err)
		require.Contains(t, output, "movie cli-content")
		require.Contains(t, output, "Existing NFO files have not been rewritten")
	}
	credits, err := database.NewMovieCreditRepository(db).ListByMovie(t.Context(), movie.ContentID)
	require.NoError(t, err)
	require.Len(t, credits, 1)
	require.Equal(t, string(models.CreditOriginUser), credits[0].Origin)
	contents, err := os.ReadFile(nfoPath)
	require.NoError(t, err)
	require.Equal(t, "original NFO", string(contents))
	output, err := executeCreditCLI(configPath, "credit", "add", "missing", "--actress-id", strconv.FormatUint(uint64(identity.ID), 10))
	require.Error(t, err)
	require.NotContains(t, output, "Database updated")
}

// The commands use fmt.Printf as well as Cobra's writer. These nonparallel tests
// capture both and the cached application logger, using a regular file so
// large lists cannot fill a pipe buffer.
func executePersistedCatalogCLI(t *testing.T, configPath string, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(actress.NewCommand())
	var output, diagnostics bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&diagnostics)
	root.SetArgs(append([]string{"--config", configPath, "actress"}, args...))
	capturePath := filepath.Join(t.TempDir(), "console.txt")
	capture, err := os.Create(capturePath)
	require.NoError(t, err)
	var commandErr, closeErr error
	func() {
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = capture, capture
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr; closeErr = capture.Close() }()
		// The logger retains its writer independently of the process handles.
		restoreLog := logging.SetOutput(capture)
		defer restoreLog()
		commandErr = root.Execute()
	}()
	require.NoError(t, closeErr)
	console, err := os.ReadFile(capturePath)
	require.NoError(t, err)
	return string(console) + diagnostics.String(), output.String(), commandErr
}

type persistedActressRow struct {
	ID                                                                    uint
	DMMID                                                                 int
	FirstName, LastName, JapaneseName, ThumbURL, Aliases, Origin, NameKey string
	Verified, AmbiguityQuarantined                                        bool
	CreatedType, CreatedValue, UpdatedValue                               string
}

type persistedActressLink struct {
	MovieContentID string
	ActressID      uint
}

type persistedActressState struct {
	Rows    []persistedActressRow
	Links   []persistedActressLink
	Credits []models.MovieCredit
}

func snapshotPersistedActresses(t *testing.T, db *database.DB) persistedActressState {
	t.Helper()
	var state persistedActressState
	// Read native SQLite storage rather than scanning the damaged time.Time.
	require.NoError(t, db.Raw(`SELECT id, dmm_id, first_name, last_name, japanese_name,
 thumb_url, aliases, verified, origin, name_key, ambiguity_quarantined,
 typeof(created_at) AS created_type, quote(created_at) AS created_value,
 quote(updated_at) AS updated_value FROM actresses ORDER BY id`).Scan(&state.Rows).Error)
	require.NoError(t, db.Table("movie_actresses").Order("movie_content_id, actress_id").Find(&state.Links).Error)
	require.NoError(t, db.Order("id").Find(&state.Credits).Error)
	return state
}

func TestActressCLIContainsDamagedPersistedCatalog(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		damaged                   any
		storageType, storageValue string
		jsonFailure               bool
	}{
		{name: "export_unreadable_timestamp", damaged: []byte{0xff}, storageType: "blob", storageValue: "X'FF'"},
		{name: "export_non_json_timestamp", damaged: int64(253402300800), storageType: "integer", storageValue: "253402300800", jsonFailure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			for _, key := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
				t.Setenv(key, filepath.Join(dir, key))
			}
			for _, key := range []string{"LOG_LEVEL", "UMASK", "JAVINIZER_TEMP_DIR", "JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_R18DEV_DUMP_PATH", "JAVINIZER_E2E_SCRAPERS"} {
				t.Setenv(key, "")
			}
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN = filepath.Join(dir, "catalog.sqlite")
			cfg.System.TempDir = filepath.Join(dir, "temp")
			cfg.System.VersionCheckEnabled = false
			cfg.Logging.Output = "stdout"
			configPath := filepath.Join(dir, "config.yaml")
			require.NoError(t, config.Save(cfg, configPath))
			cfg, err := config.LoadOrCreate(configPath)
			require.NoError(t, err)
			configBefore, err := os.ReadFile(configPath)
			require.NoError(t, err)

			// Normal dependency startup supplies the real migrations and default seeds.
			// Complete startup before snapshots; built-in word timestamps may change normally.
			deps, err := commandutil.NewDependencies(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, deps.Close()) })

			repo := database.NewActressRepository(deps.DB)
			timestamp := time.Date(2024, time.May, 6, 7, 8, 9, 0, time.UTC)
			healthy := models.Actress{DMMID: 72001, FirstName: "Healthy", LastName: "CatalogFixture", JapaneseName: "健全試験", Aliases: "healthy fixture alias", Verified: true, Origin: database.ActressOriginUser, CreatedAt: timestamp, UpdatedAt: timestamp}
			damaged := models.Actress{DMMID: 72002, FirstName: "Damaged", LastName: "CatalogFixture", JapaneseName: "破損試験", Aliases: "damaged fixture alias", Verified: true, Origin: database.ActressOriginUser, CreatedAt: timestamp, UpdatedAt: timestamp}
			require.NoError(t, repo.Create(t.Context(), &healthy))
			require.NoError(t, repo.Create(t.Context(), &damaged))
			require.NotZero(t, healthy.ID)
			require.NotZero(t, damaged.ID)
			require.NotEqual(t, healthy.ID, damaged.ID)
			// Verified user identities reach export without entering startup's candidate
			// quarantine backfill. Links/credits must survive failed read-only exports.
			movie := models.Movie{ContentID: "identity-catalog-fixture", ID: "IDENTITY-CATALOG-FIXTURE", Title: "Owned catalog fixture", Actresses: []models.Actress{healthy, damaged}}
			require.NoError(t, deps.DB.Create(&movie).Error)
			credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: damaged.ID, CreditedName: damaged.FullName(), CreditedJapaneseName: damaged.JapaneseName, Origin: string(models.CreditOriginUser)}
			require.NoError(t, deps.DB.Create(&credit).Error)
			pristine := snapshotPersistedActresses(t, deps.DB)
			require.Len(t, pristine.Rows, 2)
			for _, row := range pristine.Rows {
				require.True(t, row.Verified, "startup must not treat these identities as unverified candidates")
				require.Equal(t, database.ActressOriginUser, row.Origin)
			}
			var candidates int64
			require.NoError(t, deps.DB.Model(&models.Actress{}).Where("verified = ?", false).Count(&candidates).Error)
			require.Zero(t, candidates)
			require.Len(t, pristine.Links, 2)
			require.Len(t, pristine.Credits, 1)

			// Damaged/externally edited data, not app-generated timestamps. The existing
			// non-STRICT DATETIME column admits BLOBs and Unix seconds for year 10000.
			result := deps.DB.Exec("UPDATE actresses SET created_at = ? WHERE id = ?", tc.damaged, damaged.ID)
			require.NoError(t, result.Error)
			require.EqualValues(t, 1, result.RowsAffected)
			before := snapshotPersistedActresses(t, deps.DB)
			require.Equal(t, damaged.ID, before.Rows[1].ID)
			require.Equal(t, tc.storageType, before.Rows[1].CreatedType)
			require.Equal(t, tc.storageValue, before.Rows[1].CreatedValue)
			if tc.jsonFailure {
				readable, err := repo.FindByID(t.Context(), damaged.ID)
				require.NoError(t, err, "the year must be readable before export serialization")
				require.Equal(t, 10000, readable.CreatedAt.Year())
			}
			exportPath := filepath.Join(dir, "backup.json")
			sentinel := []byte("existing identity backup must survive a failed export\n")
			require.NoError(t, os.WriteFile(exportPath, sentinel, 0o600))
			for _, args := range [][]string{{"export", exportPath}, {"export"}} {
				console, output, err := executePersistedCatalogCLI(t, configPath, args...)
				if tc.jsonFailure {
					require.ErrorContains(t, err, "failed to marshal JSON:")
					var marshalErr *json.MarshalerError
					require.ErrorAs(t, err, &marshalErr)
					require.Equal(t, reflect.TypeOf(&time.Time{}), marshalErr.Type)
					require.ErrorContains(t, marshalErr.Err, "year outside of range")
				} else {
					require.ErrorContains(t, err, "failed to list actresses:")
					require.ErrorContains(t, err, "Scan error")
					require.ErrorContains(t, err, "created_at")
				}
				require.NotContains(t, err.Error(), "failed to initialize dependencies")
				require.Empty(t, output, "failed export must not emit partial JSON")
				for _, partial := range []string{`"first_name":`, `"dmm_id":`, healthy.JapaneseName, damaged.JapaneseName, healthy.Aliases, damaged.Aliases, "CatalogFixture", "Exported "} {
					require.NotContains(t, console, partial)
				}
				got, err := os.ReadFile(exportPath)
				require.NoError(t, err)
				require.Equal(t, sentinel, got)
				require.Equal(t, before, snapshotPersistedActresses(t, deps.DB), "failure must preserve all identities, aliases, links, credits and damaged storage")
				got, err = os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, configBefore, got)
			}

			// Repair only the timestamp and retry both destinations with fresh commands.
			result = deps.DB.Exec("UPDATE actresses SET created_at = ? WHERE id = ?", timestamp, damaged.ID)
			require.NoError(t, result.Error)
			require.EqualValues(t, 1, result.RowsAffected)
			for _, args := range [][]string{{"export", exportPath}, {"export"}} {
				console, output, err := executePersistedCatalogCLI(t, configPath, args...)
				require.NoError(t, err)
				require.Contains(t, console, "Exported 2 actress(es)")
				data := []byte(output)
				if len(args) == 2 {
					require.Empty(t, output, "file export must not also write JSON to stdout")
					data, err = os.ReadFile(exportPath)
					require.NoError(t, err)
				}
				var exported []models.Actress
				require.NoError(t, json.Unmarshal(data, &exported))
				require.ElementsMatch(t, []models.Actress{healthy, damaged}, exported, "retry must retain complete identities and their original timestamps")
				require.Equal(t, pristine, snapshotPersistedActresses(t, deps.DB), "repair and export must not duplicate or merge identities")
				got, err := os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, configBefore, got)
			}
		})
	}
}
