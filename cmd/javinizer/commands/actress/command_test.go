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
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupActressTestDB(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0o755))
	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	path := filepath.Join(dir, "config.yaml")
	require.NoError(t, config.Save(cfg, path))
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: dbPath, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return path, dbPath
}

func seedActresses(t *testing.T, configPath string, actresses ...*models.Actress) {
	t.Helper()
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	repo := database.NewActressRepository(db)
	for _, a := range actresses {
		require.NoError(t, repo.Create(context.TODO(), a))
	}
}

func executeActressCLI(t *testing.T, configPath string, input io.Reader, captureStdio bool, args ...string) (string, string, error) {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().String("config", "", "config file")
	root.AddCommand(actress.NewCommand())
	var out, diag bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&diag)
	if input != nil {
		root.SetIn(input)
	}
	root.SetArgs(append([]string{"--config", configPath, "actress"}, args...))
	if !captureStdio {
		err := root.Execute()
		return out.String() + diag.String(), out.String(), err
	}
	capturePath := filepath.Join(t.TempDir(), "console.txt")
	capture, err := os.Create(capturePath)
	require.NoError(t, err)
	var cmdErr, closeErr error
	func() {
		restoreLog := logging.SetOutput(capture)
		oldOut, oldErr := os.Stdout, os.Stderr
		os.Stdout, os.Stderr = capture, capture
		defer func() { os.Stdout, os.Stderr = oldOut, oldErr; restoreLog(); closeErr = capture.Close() }()
		cmdErr = root.Execute()
	}()
	require.NoError(t, closeErr)
	console, err := os.ReadFile(capturePath)
	require.NoError(t, err)
	return out.String() + diag.String() + string(console), out.String(), cmdErr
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
	var s actressCLIMergeState
	require.NoError(t, db.Order("id").Find(&s.Actresses).Error)
	require.NoError(t, db.Order("id").Find(&s.Aliases).Error)
	require.NoError(t, db.Order("content_id").Find(&s.Movies).Error)
	require.NoError(t, db.Table("movie_actresses").Order("movie_content_id, actress_id").Find(&s.Links).Error)
	require.NoError(t, db.Order("id").Find(&s.Credits).Error)
	return s
}

func setupActressCLIMergeFixture(t *testing.T) (string, *database.DB, models.Actress, models.Actress) {
	t.Helper()
	root := t.TempDir()
	t.Chdir(root)
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
		t.Setenv(k, filepath.Join(root, k))
	}
	path, _ := setupActressTestDB(t)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	deps, err := commandutil.NewDependencies(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, deps.Close()) })
	tgt := models.Actress{DMMID: 71001, FirstName: "Target", LastName: "Fixture", JapaneseName: "試験対象", Aliases: "target fixture alias"}
	src := models.Actress{DMMID: 71002, FirstName: "Source", LastName: "Example", JapaneseName: "試験元", Aliases: "source fixture alias"}
	seedActresses(t, path, &tgt, &src)
	require.NoError(t, deps.DB.Create(&[]models.ActressAlias{
		{AliasName: "target fixture alias", CanonicalName: tgt.JapaneseName},
		{AliasName: "source fixture alias", CanonicalName: src.JapaneseName},
	}).Error)
	movie := models.Movie{ContentID: "cli-merge-fixture", ID: "CLI-MERGE-FIXTURE", Title: "Merge fixture", RenderGeneration: 7, Actresses: []models.Actress{src}}
	require.NoError(t, deps.DB.Create(&movie).Error)
	require.NoError(t, deps.DB.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: src.ID, CreditedName: src.FullName(), CreditedJapaneseName: src.JapaneseName, Origin: string(models.CreditOriginUser)}).Error)
	return path, deps.DB, tgt, src
}

func TestActressCommand_MergeFlows(t *testing.T) {
	t.Run("interactive", func(t *testing.T) {
		path, dbPath := setupActressTestDB(t)
		tgt := &models.Actress{DMMID: 0, FirstName: "Target", LastName: "Actor", JapaneseName: "共通"}
		src := &models.Actress{DMMID: 1, FirstName: "Source", LastName: "Actor", JapaneseName: "共通"}
		seedActresses(t, path, tgt, src)
		out, _, err := executeActressCLI(t, path, strings.NewReader("\ns\n\n\n\n"), true, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--yes")
		require.NoError(t, err)
		assert.Contains(t, out, "Reviewing 5 scalar field")
		assert.Contains(t, out, "Merged actress")
		db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		merged, err := database.NewActressRepository(db).FindByID(context.TODO(), tgt.ID)
		require.NoError(t, err)
		assert.Equal(t, "Source", merged.FirstName)
	})
	t.Run("interrupted", func(t *testing.T) {
		path, db, tgt, src := setupActressCLIMergeFixture(t)
		before := snapshotActressCLIMerge(t, db)
		out, _, err := executeActressCLI(t, path, strings.NewReader(""), true, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)))
		require.ErrorIs(t, err, io.EOF)
		for _, w := range []string{"Preparing merge source", "Choose value [t=target/s=source"} {
			require.Contains(t, out, w)
		}
		for _, b := range []string{"Apply merge?", "Merged actress"} {
			require.NotContains(t, out, b)
		}
		require.Equal(t, before, snapshotActressCLIMerge(t, db))
	})
	t.Run("late_failure_rollback_retry", func(t *testing.T) {
		path, db, tgt, src := setupActressCLIMergeFixture(t)
		before := snapshotActressCLIMerge(t, db)
		require.NoError(t, db.Exec(fmt.Sprintf(`CREATE TRIGGER block_cli_merge_delete BEFORE DELETE ON actresses WHEN OLD.id = %d BEGIN SELECT RAISE(ABORT, 'blocked merge deletion'); END`, src.ID)).Error)
		args := []string{"merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--non-interactive", "--prefer", "source"}
		out, _, err := executeActressCLI(t, path, strings.NewReader(""), true, args...)
		require.ErrorContains(t, err, "blocked merge deletion")
		require.ErrorContains(t, err, fmt.Sprintf("merge source actress %d", src.ID))
		require.NotContains(t, out, "Merged actress")
		require.NotContains(t, out, "Updated movies:")
		require.Equal(t, before, snapshotActressCLIMerge(t, db))

		require.NoError(t, db.Exec("DROP TRIGGER block_cli_merge_delete").Error)
		out, _, err = executeActressCLI(t, path, strings.NewReader(""), true, args...)
		require.NoError(t, err)
		require.Contains(t, out, fmt.Sprintf("Merged actress #%d into #%d", src.ID, tgt.ID))
		require.Contains(t, out, "Updated movies: 1")
		after := snapshotActressCLIMerge(t, db)
		require.Len(t, after.Actresses, 1)
		m := after.Actresses[0]
		require.Equal(t, []any{tgt.ID, src.DMMID, src.FirstName, src.LastName, src.JapaneseName}, []any{m.ID, m.DMMID, m.FirstName, m.LastName, m.JapaneseName})
		for _, a := range []string{"target fixture alias", "source fixture alias"} {
			require.Contains(t, strings.Split(m.Aliases, "|"), a)
		}
		for _, name := range []string{"target fixture alias", "source fixture alias", tgt.JapaneseName} {
			var alias models.ActressAlias
			require.NoError(t, db.Where("alias_name = ?", name).First(&alias).Error)
			require.Equal(t, src.JapaneseName, alias.CanonicalName)
		}
		require.Equal(t, []actressCLIMovieLink{{MovieContentID: "cli-merge-fixture", ActressID: tgt.ID}}, after.Links)
		require.Len(t, after.Credits, 1)
		wantCredit := before.Credits[0]
		wantCredit.ActressID, wantCredit.UpdatedAt = tgt.ID, after.Credits[0].UpdatedAt
		require.Equal(t, wantCredit, after.Credits[0])
	})
}

func TestCreditCLIValidationAndAdd(t *testing.T) {
	for _, args := range [][]string{
		{"credit", "add"}, {"credit", "add", "movie"}, {"credit", "add", "movie", "extra", "--actress-id", "1"},
		{"credit", "add", "movie", "--actress-id", "0"}, {"credit", "add", " ", "--actress-id", "1"},
		{"credit", "add", "movie", "--actress-id", "-1"}, {"list", "extra"}, {"search"}, {"search", " "},
		{"list", "--limit", "0"}, {"list", "--limit", "1001"}, {"search", "name", "--offset", "-1"},
	} {
		t.Run(strconv.Itoa(len(args))+args[len(args)-1], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "must-not-exist.yaml")
			_, _, err := executeActressCLI(t, path, nil, false, args...)
			require.Error(t, err)
			_, err = os.Stat(path)
			require.True(t, os.IsNotExist(err))
		})
	}
	t.Run("add_db_only", func(t *testing.T) {
		path, dbPath := setupActressTestDB(t)
		identity := &models.Actress{FirstName: "Manual", Verified: true}
		seedActresses(t, path, identity)
		db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
		require.NoError(t, err)
		defer func() { _ = db.Close() }()
		movie := &models.Movie{ContentID: "cli-content", ID: "CLI-001", Title: "Existing"}
		require.NoError(t, db.Create(movie).Error)
		nfoPath := filepath.Join(filepath.Dir(path), "CLI-001.nfo")
		require.NoError(t, os.WriteFile(nfoPath, []byte("original NFO"), 0o600))
		id := strconv.Itoa(int(identity.ID))
		for range 2 {
			_, out, err := executeActressCLI(t, path, nil, false, "credit", "add", "CLI-001", "--actress-id", id)
			require.NoError(t, err)
			require.Contains(t, out, "movie cli-content")
			require.Contains(t, out, "Existing NFO files have not been rewritten")
		}
		credits, err := database.NewMovieCreditRepository(db).ListByMovie(t.Context(), movie.ContentID)
		require.NoError(t, err)
		require.Len(t, credits, 1)
		require.Equal(t, string(models.CreditOriginUser), credits[0].Origin)
		got, err := os.ReadFile(nfoPath)
		require.NoError(t, err)
		require.Equal(t, "original NFO", string(got))
		_, out, err := executeActressCLI(t, path, nil, false, "credit", "add", "missing", "--actress-id", id)
		require.Error(t, err)
		require.NotContains(t, out, "Database updated")
	})
}

type persistedActressState struct {
	Rows []struct {
		ID                                                                    uint
		DMMID                                                                 int
		FirstName, LastName, JapaneseName, ThumbURL, Aliases, Origin, NameKey string
		Verified, AmbiguityQuarantined                                        bool
		CreatedType, CreatedValue, UpdatedValue                               string
	}
	Links   []actressCLIMovieLink
	Credits []models.MovieCredit
}

func snapshotPersistedActresses(t *testing.T, db *database.DB) persistedActressState {
	t.Helper()
	var s persistedActressState
	require.NoError(t, db.Raw(`SELECT id, dmm_id, first_name, last_name, japanese_name, thumb_url, aliases, verified, origin, name_key, ambiguity_quarantined, typeof(created_at) AS created_type, quote(created_at) AS created_value, quote(updated_at) AS updated_value FROM actresses ORDER BY id`).Scan(&s.Rows).Error)
	require.NoError(t, db.Table("movie_actresses").Order("movie_content_id, actress_id").Find(&s.Links).Error)
	require.NoError(t, db.Order("id").Find(&s.Credits).Error)
	return s
}

func TestActressCLIContainsDamagedPersistedCatalog(t *testing.T) {
	for _, tc := range []struct {
		name, storageType, storageValue string
		damaged                         any
		jsonFailure                     bool
	}{
		{"export_unreadable_timestamp", "blob", "X'FF'", []byte{0xff}, false},
		{"export_non_json_timestamp", "integer", "253402300800", int64(253402300800), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
				t.Setenv(k, filepath.Join(dir, k))
			}
			for _, k := range []string{"LOG_LEVEL", "UMASK", "JAVINIZER_TEMP_DIR", "JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_R18DEV_DUMP_PATH", "JAVINIZER_E2E_SCRAPERS"} {
				t.Setenv(k, "")
			}
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN, cfg.System.TempDir, cfg.System.VersionCheckEnabled, cfg.Logging.Output = filepath.Join(dir, "catalog.sqlite"), filepath.Join(dir, "temp"), false, "stdout"
			configPath := filepath.Join(dir, "config.yaml")
			require.NoError(t, config.Save(cfg, configPath))
			cfg, err := config.LoadOrCreate(configPath)
			require.NoError(t, err)
			configBefore, err := os.ReadFile(configPath)
			require.NoError(t, err)
			deps, err := commandutil.NewDependencies(cfg)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, deps.Close()) })
			repo := database.NewActressRepository(deps.DB)
			ts := time.Date(2024, time.May, 6, 7, 8, 9, 0, time.UTC)
			healthy := models.Actress{DMMID: 72001, FirstName: "Healthy", LastName: "CatalogFixture", JapaneseName: "健全試験", Aliases: "healthy fixture alias", Verified: true, Origin: database.ActressOriginUser, CreatedAt: ts, UpdatedAt: ts}
			damaged := models.Actress{DMMID: 72002, FirstName: "Damaged", LastName: "CatalogFixture", JapaneseName: "破損試験", Aliases: "damaged fixture alias", Verified: true, Origin: database.ActressOriginUser, CreatedAt: ts, UpdatedAt: ts}
			require.NoError(t, repo.Create(t.Context(), &healthy))
			require.NoError(t, repo.Create(t.Context(), &damaged))
			movie := models.Movie{ContentID: "identity-catalog-fixture", ID: "IDENTITY-CATALOG-FIXTURE", Title: "Owned catalog fixture", Actresses: []models.Actress{healthy, damaged}}
			require.NoError(t, deps.DB.Create(&movie).Error)
			require.NoError(t, deps.DB.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: damaged.ID, CreditedName: damaged.FullName(), CreditedJapaneseName: damaged.JapaneseName, Origin: string(models.CreditOriginUser)}).Error)
			pristine := snapshotPersistedActresses(t, deps.DB)
			require.Len(t, pristine.Rows, 2)
			for _, r := range pristine.Rows {
				require.True(t, r.Verified && r.Origin == database.ActressOriginUser)
			}
			var candidates int64
			require.NoError(t, deps.DB.Model(&models.Actress{}).Where("verified = ?", false).Count(&candidates).Error)
			require.Zero(t, candidates)
			require.EqualValues(t, 1, deps.DB.Exec("UPDATE actresses SET created_at = ? WHERE id = ?", tc.damaged, damaged.ID).RowsAffected)
			before := snapshotPersistedActresses(t, deps.DB)
			require.Equal(t, tc.storageType, before.Rows[1].CreatedType)
			require.Equal(t, tc.storageValue, before.Rows[1].CreatedValue)
			if tc.jsonFailure {
				readable, err := repo.FindByID(t.Context(), damaged.ID)
				require.NoError(t, err)
				require.Equal(t, 10000, readable.CreatedAt.Year())
			}
			exportPath, sentinel := filepath.Join(dir, "backup.json"), []byte("existing identity backup must survive a failed export\n")
			require.NoError(t, os.WriteFile(exportPath, sentinel, 0o600))
			for _, args := range [][]string{{"export", exportPath}, {"export"}} {
				console, output, err := executeActressCLI(t, configPath, nil, true, args...)
				if tc.jsonFailure {
					var me *json.MarshalerError
					require.ErrorContains(t, err, "failed to marshal JSON:")
					require.ErrorAs(t, err, &me)
					require.Equal(t, reflect.TypeOf(&time.Time{}), me.Type)
					require.ErrorContains(t, me.Err, "year outside of range")
				} else {
					require.ErrorContains(t, err, "failed to list actresses:")
					require.ErrorContains(t, err, "Scan error")
					require.ErrorContains(t, err, "created_at")
				}
				require.NotContains(t, err.Error(), "failed to initialize dependencies")
				require.Empty(t, output)
				for _, p := range []string{`"first_name":`, `"dmm_id":`, healthy.JapaneseName, damaged.JapaneseName, healthy.Aliases, damaged.Aliases, "CatalogFixture", "Exported "} {
					require.NotContains(t, console, p)
				}
				got, err := os.ReadFile(exportPath)
				require.NoError(t, err)
				require.Equal(t, sentinel, got)
				require.Equal(t, before, snapshotPersistedActresses(t, deps.DB))
				got, err = os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, configBefore, got)
			}
			require.EqualValues(t, 1, deps.DB.Exec("UPDATE actresses SET created_at = ? WHERE id = ?", ts, damaged.ID).RowsAffected)
			for _, args := range [][]string{{"export", exportPath}, {"export"}} {
				console, output, err := executeActressCLI(t, configPath, nil, true, args...)
				require.NoError(t, err)
				require.Contains(t, console, "Exported 2 actress(es)")
				data := []byte(output)
				if len(args) == 2 {
					require.Empty(t, output)
					data, err = os.ReadFile(exportPath)
					require.NoError(t, err)
				}
				var exported []models.Actress
				require.NoError(t, json.Unmarshal(data, &exported))
				require.ElementsMatch(t, []models.Actress{healthy, damaged}, exported)
				require.Equal(t, pristine, snapshotPersistedActresses(t, deps.DB))
				got, err := os.ReadFile(configPath)
				require.NoError(t, err)
				require.Equal(t, configBefore, got)
			}
		})
	}
}
