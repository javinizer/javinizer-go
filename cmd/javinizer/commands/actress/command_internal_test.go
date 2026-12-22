package actress

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func setupActressDB(t *testing.T) (string, string) {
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

func openActressDB(t *testing.T, configPath string) *database.DB {
	t.Helper()
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedActresses(t *testing.T, configPath string, actresses ...*models.Actress) {
	t.Helper()
	repo := database.NewActressRepository(openActressDB(t, configPath))
	for _, a := range actresses {
		require.NoError(t, repo.Create(context.TODO(), a))
	}
}

func newActressRoot(configPath string, in io.Reader, out io.Writer, args ...string) *cobra.Command {
	root := &cobra.Command{Use: "test", SilenceErrors: true, SilenceUsage: true}
	if configPath != "" {
		root.PersistentFlags().String("config", configPath, "config file")
	}
	root.AddCommand(NewCommand())
	if in != nil {
		root.SetIn(in)
	}
	if out != nil {
		root.SetOut(out)
	}
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"actress"}, args...))
	return root
}

func executeActressCLI(t *testing.T, configPath string, input io.Reader, captureStdio bool, args ...string) (string, string, error) {
	t.Helper()
	var out, diag bytes.Buffer
	root := newActressRoot(configPath, input, &out, args...)
	root.SetErr(&diag)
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

func isolateActressEnv(t *testing.T, dir string, clearExtra bool) {
	t.Helper()
	t.Chdir(dir)
	for _, k := range []string{"HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "JAVINIZER_HOME"} {
		t.Setenv(k, filepath.Join(dir, k))
	}
	if clearExtra {
		for _, k := range []string{"LOG_LEVEL", "UMASK", "JAVINIZER_TEMP_DIR", "JAVINIZER_DB", "JAVINIZER_LOG_DIR", "JAVINIZER_R18DEV_DUMP_PATH", "JAVINIZER_E2E_SCRAPERS"} {
			t.Setenv(k, "")
		}
	}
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
	isolateActressEnv(t, t.TempDir(), false)
	path, _ := setupActressDB(t)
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

func TestRunMerge_ErrorsAndCancellation(t *testing.T) {
	path, _ := setupActressDB(t)
	tgt := &models.Actress{DMMID: 50001, FirstName: "Tgt", LastName: "Act", JapaneseName: "ターゲット"}
	src := &models.Actress{DMMID: 50002, FirstName: "Src", LastName: "Act", JapaneseName: "ソース"}
	same := &models.Actress{DMMID: 50003, FirstName: "Same", LastName: "Act", JapaneseName: "同じ"}
	seedActresses(t, path, tgt, src, same)
	for _, tc := range []struct {
		name, cfg, in, wantErr, wantOut string
		args                            []string
	}{
		{"invalid_prefer", path, "", "invalid --prefer value", "", []string{"merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--non-interactive", "--prefer", "invalid", "--yes"}},
		{"same_source_target", path, "", "source", "", []string{"merge", "--target", strconv.Itoa(int(same.ID)), "--source", strconv.Itoa(int(same.ID)), "--non-interactive", "--prefer", "target"}},
		{"cancelled_by_confirmation", path, "t\nt\nt\nt\nt\nn\n", "", "Merge cancelled", []string{"merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID))}},
		{"contradictory_decisions", "", "", "contradictory decisions", "", []string{"merge", "--target", "1", "--source", "2", "--non-interactive", "--dry-run", "--resolve", "FIRST_NAME=source,first_name=target"}},
		{"import_file_read_error", path, "", "failed to read file", "", []string{"import", "/nonexistent/file.json"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var in io.Reader
			if tc.in != "" {
				in = strings.NewReader(tc.in)
			}
			var out bytes.Buffer
			err := newActressRoot(tc.cfg, in, &out, tc.args...).Execute()
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out.String(), tc.wantOut)
		})
	}
}

func TestActressCommand_MergeFlows(t *testing.T) {
	t.Run("interactive", func(t *testing.T) {
		path, dbPath := setupActressDB(t)
		tgt, src := &models.Actress{FirstName: "Target", LastName: "Actor", JapaneseName: "共通"}, &models.Actress{DMMID: 1, FirstName: "Source", LastName: "Actor", JapaneseName: "共通"}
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

func TestPromptMergeResolutionsAndConfirmation(t *testing.T) {
	conflict := []database.ActressMergeConflict{{Field: "first_name", TargetValue: "Target", SourceValue: "Source", DefaultResolution: "target"}}
	for _, tc := range []struct {
		name, in, wantOut, wantErr, wantRes string
		conflicts                           []database.ActressMergeConflict
	}{
		{"invalid_choice", "x\n", "", "invalid choice", "", conflict},
		{"no_conflicts", "", "No field conflicts detected", "", "", nil},
		{"empty_choice", "\n", "", "", "target", conflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			preview := &database.ActressMergePreview{Target: models.Actress{ID: 1, FirstName: "Target"}, Source: models.Actress{ID: 2, FirstName: "Source"}, Conflicts: tc.conflicts, DefaultResolutions: map[string]string{}}
			res, out, cmd := map[string]string{}, bytes.Buffer{}, &cobra.Command{}
			cmd.SetIn(bytes.NewBufferString(tc.in))
			cmd.SetOut(&out)
			err := promptMergeResolutions(cmd, preview, res)
			if tc.wantErr != "" {
				assert.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			if tc.wantOut != "" {
				assert.Contains(t, out.String(), tc.wantOut)
			}
			if tc.wantRes != "" {
				assert.Equal(t, tc.wantRes, res["first_name"])
			}
		})
	}
	cmd := &cobra.Command{}
	cmd.SetIn(bufio.NewReader(strings.NewReader("")))
	cmd.SetOut(new(bytes.Buffer))
	assert.False(t, promptConfirmation(cmd))
}

func TestCreditCatalogContracts(t *testing.T) {
	t.Run("closed_db", func(t *testing.T) {
		_, dbPath := setupActressDB(t)
		db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
		require.NoError(t, err)
		require.NoError(t, db.Close())
		for _, search := range []bool{false, true} {
			cmd, out := newCatalogCommand(search), bytes.Buffer{}
			cmd.SetContext(t.Context())
			cmd.SetOut(&out)
			require.ErrorContains(t, runActressCatalog(cmd, database.NewActressRepository(db), search, "name", 10, 0), "database is closed")
			require.Empty(t, out.String())
		}
	})
	t.Run("escapes_and_empty_json", func(t *testing.T) {
		path, _ := setupActressDB(t)
		for _, args := range [][]string{{"list", "--json"}, {"search", "missing", "--json"}} {
			var out bytes.Buffer
			require.NoError(t, newActressRoot(path, nil, &out, args...).Execute())
			require.JSONEq(t, "[]", out.String())
		}
		seedActresses(t, path, &models.Actress{FirstName: "First\nInjected\tCell", JapaneseName: "名前\fNew section", Verified: true})
		var out bytes.Buffer
		require.NoError(t, newActressRoot(path, nil, &out, "list").Execute())
		require.Contains(t, out.String(), `First\nInjected\tCell`)
		require.Contains(t, out.String(), `名前\fNew section`)
		require.NotContains(t, out.String(), "\f")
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
		path, dbPath := setupActressDB(t)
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

func TestCLIImportLegacyOverrideRequestOnly(t *testing.T) {
	path, _ := setupActressDB(t)
	db := openActressDB(t, path)
	legacy := models.Actress{DMMID: 9733, FirstName: "Legacy", Origin: database.ActressOriginImport, Verified: true}
	require.NoError(t, db.Create(&legacy).Error)
	repo, file := database.NewActressRepository(db), filepath.Join(t.TempDir(), "import.json")
	require.NoError(t, os.WriteFile(file, []byte(`[{"dmm_id":9733,"first_name":"Allowed"}]`), 0o600))
	call := func(flags ...string) (string, error) {
		var out bytes.Buffer
		err := newActressRoot(path, nil, &out, append([]string{"import", file}, flags...)...).Execute()
		return out.String(), err
	}
	_, err := call("--overwrite-legacy-names")
	require.ErrorContains(t, err, "requires --overwrite-names")
	out, err := call("--overwrite-names")
	require.NoError(t, err)
	require.Contains(t, out, "Protected: 1")
	out, err = call("--overwrite-names", "--overwrite-legacy-names")
	require.NoError(t, err)
	require.Contains(t, out, "Updated: 1")
	require.NoError(t, os.WriteFile(file, []byte(`[{"dmm_id":9733,"first_name":"Forbidden"}]`), 0o600))
	out, err = call("--overwrite-names")
	require.NoError(t, err)
	require.Contains(t, out, "Protected: 1")
	got, err := repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Allowed", got.FirstName)
}

type mergePolicyInput struct{ read func([]byte) (int, error) }

func (r mergePolicyInput) Read(p []byte) (int, error) { return r.read(p) }

func TestAuditMergeResolutionAndDeletedSource(t *testing.T) {
	t.Run("explicit_normalized_resolution", func(t *testing.T) {
		path, _ := setupActressDB(t)
		tgt, src := models.Actress{FirstName: "Target"}, models.Actress{FirstName: "Source"}
		seedActresses(t, path, &tgt, &src)
		for i := 0; i < 40; i++ {
			var out bytes.Buffer
			require.NoError(t, newActressRoot(path, nil, &out, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--non-interactive", "--dry-run", "--resolve", "FIRST_NAME=source").Execute())
			require.Contains(t, out.String(), `first_name: target="Target" source="Source" result="Source"`, "iter=%d", i)
		}
	})
	t.Run("preview_refresh_rejects_deleted_source", func(t *testing.T) {
		path, _ := setupActressDB(t)
		tgt, src := models.Actress{FirstName: "Target"}, models.Actress{FirstName: "Source"}
		seedActresses(t, path, &tgt, &src)
		db, reader := openActressDB(t, path), strings.NewReader("\n\n\n\n\n")
		in := mergePolicyInput{read: func(p []byte) (int, error) {
			require.NoError(t, db.Delete(&models.Actress{}, src.ID).Error)
			return reader.Read(p)
		}}
		require.Error(t, newActressRoot(path, in, &bytes.Buffer{}, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--yes").Execute())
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
			isolateActressEnv(t, dir, true)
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

func validProvisionOptions() provisionOptions {
	return provisionOptions{dumpPath: "dump.sql", artifactDir: "private-store", sourceURL: "https://r18.dev/dump", parserRevision: "offline-copy-v1", observedAt: "2024-02-03T04:05:06+09:00"}
}

func TestProvisionProvenanceAndResults(t *testing.T) {
	t.Run("provenance", func(t *testing.T) {
		opts := validProvisionOptions()
		prov, err := opts.provenance()
		require.NoError(t, err)
		require.True(t, prov.DatasetSHA256 == "" && prov.ObservedAt.Format(time.RFC3339) == "2024-02-02T19:05:06Z")
		for _, mutate := range []func(*provisionOptions){
			func(o *provisionOptions) { o.dumpPath = "" },
			func(o *provisionOptions) { o.artifactDir = "" },
			func(o *provisionOptions) { o.sourceURL = "" },
			func(o *provisionOptions) { o.sourceURL = "https://user:secret@r18.dev/dump" },
			func(o *provisionOptions) { o.sourceURL = "https://r18.dev/dump?token=secret" },
			func(o *provisionOptions) { o.sourceURL = "https://r18.dev/dump?" },
			func(o *provisionOptions) { o.sourceURL = "https://r18.dev/dump#secret" },
			func(o *provisionOptions) { o.sourceURL = "https://r18.dev/dump#" },
			func(o *provisionOptions) { o.sourceURL = "ftp://r18.dev/dump" },
			func(o *provisionOptions) { o.sourceURL = "https:///dump" },
			func(o *provisionOptions) { o.sourceURL = "https://r18.dev/%x" },
			func(o *provisionOptions) { o.sourceURL = " https://r18.dev/dump" },
			func(o *provisionOptions) { o.parserRevision = " " },
			func(o *provisionOptions) { o.observedAt = "" },
			func(o *provisionOptions) { o.observedAt = "today" },
			func(o *provisionOptions) { o.observedAt = "0001-01-01T00:00:00Z" },
		} {
			cp := opts
			mutate(&cp)
			_, err := cp.provenance()
			require.Error(t, err, "%+v", cp)
			assert.NotContains(t, err.Error(), "token=secret")
			assert.NotContains(t, err.Error(), "user:secret")
		}
	})
	t.Run("canceled_before_reading", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		require.ErrorIs(t, runProvisionCache(ctx, io.Discard, validProvisionOptions()), context.Canceled)
		require.Error(t, runProvisionCache(t.Context(), io.Discard, provisionOptions{}))
	})
	sentinel := errors.New("synthetic publication error")
	for _, tc := range []struct {
		name, message string
		result        artifactstore.Result
		err           error
		uncertain     bool
	}{
		{"success", "", artifactstore.Result{Published: true, CommitAttempted: true, FilesSynced: true, DirectorySynced: true}, nil, false},
		{"precommit", "did not replace current", artifactstore.Result{}, sentinel, false},
		{"uncertain", "outcome is uncertain", artifactstore.Result{CommitAttempted: true, FilesSynced: true}, errors.Join(artifactstore.ErrCommitUncertain, sentinel), true},
		{"attempted_no_sentinel", "outcome is uncertain", artifactstore.Result{CommitAttempted: true}, sentinel, true},
		{"explicit_uncertain", "outcome is uncertain", artifactstore.Result{}, artifactstore.ErrCommitUncertain, true},
		{"visible_sync_failure", "publication is visible", artifactstore.Result{Published: true, CommitAttempted: true, FilesSynced: true}, sentinel, false},
	} {
		t.Run("result_"+tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := reportProvisionResult(&out, strings.Repeat("a", 64), r18dump.Receipt{SHA256: strings.Repeat("b", 64), Bytes: 100, ActressRows: 2}, time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), tc.result, tc.err)
			if tc.err == nil {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.err)
				require.Contains(t, err.Error(), tc.message)
			}
			var r map[string]any
			require.NoError(t, json.Unmarshal(out.Bytes(), &r))
			assert.Equal(t, []any{tc.result.Published, tc.result.CommitAttempted, tc.result.FilesSynced, tc.result.DirectorySynced, tc.uncertain, "2020-01-02T03:04:05Z"}, []any{r["published"], r["commit_attempted"], r["files_synced"], r["directory_synced"], r["outcome_uncertain"], r["observed_at"]})
		})
	}
	t.Run("result_write_error", func(t *testing.T) {
		writeErr := errors.New("writer failed")
		err := reportProvisionResult(errWriter{err: writeErr}, strings.Repeat("a", 64), r18dump.Receipt{SHA256: strings.Repeat("b", 64), Bytes: 100, ActressRows: 2}, time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC), artifactstore.Result{Published: true}, sentinel)
		require.ErrorIs(t, err, writeErr)
		require.ErrorIs(t, err, sentinel)
		require.ErrorContains(t, err, "publication report failed")
	})
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

func importActressRecords(ctx context.Context, repo *database.ActressRepository, actresses []models.Actress) (int, int, int) {
	s := importActressRecordsWithOptions(ctx, repo, actresses, database.ActressImportOptions{})
	return s.Imported, s.Skipped, s.Errors
}

func requireLargeImportBench(b *testing.B) {
	b.Helper()
	if os.Getenv("JAVINIZER_BENCH_LARGE_IMPORT") != "1" {
		b.Skip("set JAVINIZER_BENCH_LARGE_IMPORT=1")
	}
}

func BenchmarkCLIImportGrowingCandidates(b *testing.B) {
	for _, c := range []int{32, 256, 1024} {
		b.Run(fmt.Sprint(c), func(b *testing.B) { benchmarkCLIImportCandidatePopulation(b, c, 100) })
	}
}

func BenchmarkCLIImportStaticCandidates85000(b *testing.B) {
	requireLargeImportBench(b)
	benchmarkCLIImportCandidatePopulation(b, 1024, 85000)
}

func benchmarkCLIImportCandidatePopulation(b *testing.B, candidates, imports int) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		db, records := importWorkload(b, "fresh", imports, true)
		pop := make([]models.Actress, candidates)
		for j := range pop {
			pop[j] = models.Actress{DMMID: 1000000 + j, JapaneseName: fmt.Sprintf("Background candidate %d", j)}
		}
		require.NoError(b, db.CreateInBatches(&pop, 64).Error)
		seed := models.Actress{DMMID: 800000, JapaneseName: "Population seed"}
		require.NoError(b, database.NewActressRepository(db).ImportUpsert(b.Context(), &seed))
		var before, after []models.Actress
		require.NoError(b, db.Where("verified = ?", false).Order("id").Find(&before).Error)
		require.Len(b, before, candidates)
		expected := append([]models.Actress(nil), records...)
		b.StartTimer()
		s := importActressRecordsWithOptions(b.Context(), database.NewActressRepository(db), records, database.ActressImportOptions{})
		b.StopTimer()
		require.True(b, s.Errors == 0 && s.Created == imports)
		require.NoError(b, db.Where("verified = ?", false).Order("id").Find(&after).Error)
		require.Equal(b, before, after)
		assertImportedWorkload(b, db, "fresh", expected, records)
		require.NoError(b, db.Close())
	}
	b.ReportMetric(float64(imports), "rows/op")
}

func BenchmarkCLICanonicalRenameImport(b *testing.B) {
	for _, size := range []int{250, 500, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				db, records := importWorkload(b, "fresh", size, true)
				for j := range records {
					if j%2 == 0 {
						records[j].DMMID = 0
					}
				}
				s := importActressRecordsWithOptions(b.Context(), database.NewActressRepository(db), records, database.ActressImportOptions{})
				require.True(b, s.Created == size && s.Errors == 0)
				ids := make([]uint, size)
				for j := range records {
					ids[j] = records[j].ID
					require.NoError(b, db.Create(&models.ActressAlias{AliasName: fmt.Sprintf("Curated stage %d", j), CanonicalName: records[j].JapaneseName}).Error)
					records[j].JapaneseName = fmt.Sprintf("Renamed %06d", j)
					if records[j].DMMID > 0 {
						records[j].ID = 0
					}
				}
				expected := append([]models.Actress(nil), records...)
				b.StartTimer()
				s = importActressRecordsWithOptions(b.Context(), database.NewActressRepository(db), records, database.ActressImportOptions{OverwriteNames: true})
				b.StopTimer()
				require.True(b, s.Errors == 0 && s.Updated == size)
				var all []models.Actress
				var aliases []models.ActressAlias
				require.NoError(b, db.Find(&all).Error)
				require.NoError(b, db.Find(&aliases).Error)
				require.Len(b, all, len(records))
				byID, byAlias := make(map[uint]models.Actress, len(all)), make(map[string]string, len(aliases))
				for _, a := range all {
					byID[a.ID] = a
				}
				for _, a := range aliases {
					byAlias[a.AliasName] = a.CanonicalName
				}
				for j, a := range expected {
					st, ok := byID[ids[j]]
					require.True(b, ok && ids[j] == records[j].ID && a.JapaneseName == st.JapaneseName && a.DMMID == st.DMMID && a.FirstName == st.FirstName && a.LastName == st.LastName)
					require.True(b, a.JapaneseName == byAlias[fmt.Sprintf("Curated stage %d", j)] && a.JapaneseName == byAlias[fmt.Sprintf("合成%06d", j)])
				}
				require.NoError(b, db.Close())
			}
			b.ReportMetric(float64(size), "rows/op")
		})
	}
}

func importWorkload(tb testing.TB, kind string, size int, disk bool) (*database.DB, []models.Actress) {
	tb.Helper()
	dsn := ":memory:"
	if disk {
		dsn = filepath.Join(tb.TempDir(), "import.db")
	}
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "silent"})
	require.NoError(tb, err)
	tb.Cleanup(func() { _ = db.Close() })
	require.NoError(tb, db.RunMigrationsOnStartup(tb.Context()))
	if kind == "candidate-heavy" || kind == "alias-heavy" || kind == "mixed-alias" {
		owner := models.Actress{Verified: true, JapaneseName: "Fixture canonical"}
		require.NoError(tb, db.Create(&owner).Error)
		for i := 0; i < 32; i++ {
			cand := models.Actress{DMMID: 900000 + i, JapaneseName: fmt.Sprintf("Fixture stage %d", i)}
			require.NoError(tb, db.Create(&cand).Error)
			if kind == "alias-heavy" || kind == "mixed-alias" {
				for j := 0; j < 4; j++ {
					name := fmt.Sprintf("Fixture alias %d %d", i, j)
					if j == 0 {
						name = cand.JapaneseName
					}
					require.NoError(tb, db.Create(&models.ActressAlias{AliasName: name, CanonicalName: owner.JapaneseName}).Error)
				}
			}
			movie := models.Movie{ID: fmt.Sprintf("fixture-%d", i), ContentID: fmt.Sprintf("fixture-%d", i)}
			require.NoError(tb, db.Create(&movie).Error)
			require.NoError(tb, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: cand.ID, CreditedName: cand.JapaneseName}).Error)
		}
		seed := models.Actress{DMMID: 800000, JapaneseName: "Fixture seed"}
		require.NoError(tb, database.NewActressRepository(db).ImportUpsert(tb.Context(), &seed))
	}
	records := make([]models.Actress, size)
	for i := range records {
		records[i] = models.Actress{DMMID: 10000 + i, FirstName: fmt.Sprintf("Synthetic%06d", i), LastName: "Workload", JapaneseName: fmt.Sprintf("合成%06d", i)}
		if strings.HasPrefix(kind, "dmmless") || (strings.HasPrefix(kind, "mixed") && i%2 == 0) {
			records[i].DMMID = 0
		}
	}
	if strings.HasSuffix(kind, "reimport") || strings.HasSuffix(kind, "update") {
		seedRecords := append([]models.Actress(nil), records...)
		imp, skip, fail := importActressRecords(tb.Context(), database.NewActressRepository(db), seedRecords)
		require.True(tb, imp == size && skip == 0 && fail == 0)
		if strings.HasSuffix(kind, "update") {
			for i := range records {
				records[i].Aliases = "Metadata only"
			}
		}
	}
	return db, records
}

func assertImportedWorkload(tb testing.TB, db *database.DB, kind string, expected, records []models.Actress) {
	tb.Helper()
	seen, byName := make(map[uint]bool, len(expected)), map[string][]models.Actress{}
	var all []models.Actress
	require.NoError(tb, db.Find(&all).Error)
	for _, a := range all {
		byName[a.JapaneseName] = append(byName[a.JapaneseName], a)
	}
	for i, rec := range expected {
		matches := byName[rec.JapaneseName]
		require.Len(tb, matches, 1)
		st := matches[0]
		require.True(tb, st.ID != 0 && !seen[st.ID] && st.ID == records[i].ID && rec.DMMID == records[i].DMMID && rec.DMMID == st.DMMID && rec.FirstName == st.FirstName && rec.LastName == st.LastName && rec.JapaneseName == st.JapaneseName && st.Verified && rec.Aliases == st.Aliases)
		if strings.HasSuffix(kind, "reimport") || strings.HasSuffix(kind, "update") {
			require.True(tb, rec.ID != 0 && rec.ID == st.ID)
		}
		seen[st.ID] = true
	}
}

func BenchmarkCLIImportWorkloads(b *testing.B) {
	for _, k := range []string{"fresh", "reimport", "update", "candidate-heavy", "alias-heavy", "dmmless", "mixed-alias", "dmmless-reimport", "dmmless-update"} {
		b.Run(k, func(b *testing.B) { benchmarkCLIImport(b, k, 1000) })
	}
}

func BenchmarkCLIImportFresh85000(b *testing.B) {
	requireLargeImportBench(b)
	benchmarkCLIImport(b, "fresh", 85000)
}

func BenchmarkCLIImportDMMlessScaling(b *testing.B) {
	for _, s := range []int{250, 500, 1000} {
		b.Run(fmt.Sprint(s), func(b *testing.B) { benchmarkCLIImport(b, "dmmless", s) })
	}
}

func BenchmarkCLIImportDMMless85000(b *testing.B) {
	requireLargeImportBench(b)
	benchmarkCLIImport(b, "dmmless", 85000)
}

func benchmarkCLIImport(b *testing.B, kind string, size int) {
	b.ReportAllocs()
	var cold, warm time.Duration
	for n := 0; n < b.N; n++ {
		b.StopTimer()
		db, records := importWorkload(b, kind, size, true)
		expected := append([]models.Actress(nil), records...)
		var all, before, after []models.Actress
		var creditsBefore, creditsAfter []models.MovieCredit
		require.NoError(b, db.Find(&all).Error)
		byName := map[string][]models.Actress{}
		for _, a := range all {
			byName[a.JapaneseName] = append(byName[a.JapaneseName], a)
		}
		if strings.HasSuffix(kind, "reimport") || strings.HasSuffix(kind, "update") {
			for i := range expected {
				m := byName[expected[i].JapaneseName]
				require.True(b, records[i].ID == 0 && len(m) == 1 && m[0].ID != 0)
				expected[i].ID = m[0].ID
			}
		}
		require.NoError(b, db.Where("dmm_id >= ? OR japanese_name = ?", 800000, "Fixture canonical").Order("id").Find(&before).Error)
		require.NoError(b, db.Order("id").Find(&creditsBefore).Error)
		b.StartTimer()
		imp, skip, fail := importActressRecords(b.Context(), database.NewActressRepository(db), records)
		b.StopTimer()
		require.Zero(b, fail)
		if strings.HasSuffix(kind, "reimport") {
			require.True(b, skip == size && imp == 0)
		} else {
			require.True(b, imp == size && skip == 0)
		}
		assertImportedWorkload(b, db, kind, expected, records)
		require.NoError(b, db.Where("dmm_id >= ? OR japanese_name = ?", 800000, "Fixture canonical").Order("id").Find(&after).Error)
		require.NoError(b, db.Order("id").Find(&creditsAfter).Error)
		require.Equal(b, before, after)
		require.Equal(b, creditsBefore, creditsAfter)
		if kind == "fresh" {
			var pb, pa models.Actress
			require.NoError(b, db.First(&pb, records[0].ID).Error)
			for a := 0; a < 2; a++ {
				probe := models.Actress{JapaneseName: expected[0].JapaneseName}
				st := time.Now()
				require.NoError(b, database.NewActressRepository(db).ImportUpsert(b.Context(), &probe))
				el := time.Since(st)
				require.True(b, probe.ID == records[0].ID && probe.DMMID == expected[0].DMMID)
				require.NoError(b, db.First(&pa, records[0].ID).Error)
				require.False(b, pa.UpdatedAt.Before(pb.UpdatedAt))
				pa.UpdatedAt = pb.UpdatedAt
				require.Equal(b, pb, pa)
				if a == 0 {
					cold += el
				} else {
					warm += el
				}
			}
		}
		require.NoError(b, db.Close())
	}
	b.ReportMetric(float64(size), "rows/op")
	if kind == "fresh" {
		b.ReportMetric(float64(cold.Nanoseconds())/float64(b.N), "first-name-ns/op")
		b.ReportMetric(float64(warm.Nanoseconds())/float64(b.N), "warm-name-ns/op")
	}
}
