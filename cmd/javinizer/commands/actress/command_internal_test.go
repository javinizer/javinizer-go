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
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache/artifactstore"
	"github.com/javinizer/javinizer-go/internal/actresscache/sources/r18dump"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// setupMissTestDB creates a config + migrated DB for miss-coverage tests.
func setupMissTestDB(t *testing.T) (string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "data", "test.db")
	require.NoError(t, os.MkdirAll(filepath.Dir(dbPath), 0755))

	cfg := config.DefaultConfig(nil, nil)
	cfg.Database.DSN = dbPath
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, config.Save(cfg, configPath))

	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: cfg.Database.LogLevel})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	require.NoError(t, db.Close())
	return configPath, dbPath
}

func seedMissActresses(t *testing.T, configPath string, actresses ...*models.Actress) {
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

// --- runMerge error paths (lines 76-121) ---

func TestRunMerge_InvalidPrefer(t *testing.T) {
	configPath, _ := setupMissTestDB(t)
	target := &models.Actress{DMMID: 50001, FirstName: "Tgt", LastName: "Act", JapaneseName: "ターゲット"}
	source := &models.Actress{DMMID: 50002, FirstName: "Src", LastName: "Act", JapaneseName: "ソース"}
	seedMissActresses(t, configPath, target, source)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	rootCmd.SetArgs([]string{
		"actress", "merge",
		"--target", strconv.FormatUint(uint64(target.ID), 10),
		"--source", strconv.FormatUint(uint64(source.ID), 10),
		"--non-interactive",
		"--prefer", "invalid",
		"--yes",
	})

	err := rootCmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid --prefer value")
}

func TestRunMerge_SameSourceTarget(t *testing.T) {
	configPath, _ := setupMissTestDB(t)
	a := &models.Actress{DMMID: 50003, FirstName: "Same", LastName: "Act", JapaneseName: "同じ"}
	seedMissActresses(t, configPath, a)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetArgs([]string{
		"actress", "merge",
		"--target", strconv.FormatUint(uint64(a.ID), 10),
		"--source", strconv.FormatUint(uint64(a.ID), 10),
		"--non-interactive",
		"--prefer", "target",
	})

	err := rootCmd.Execute()
	assert.Error(t, err)
}

func TestPromptMergeResolutions_InvalidChoice(t *testing.T) {
	preview := &database.ActressMergePreview{
		Target: models.Actress{ID: 1, FirstName: "Target"},
		Source: models.Actress{ID: 2, FirstName: "Source"},
		Conflicts: []database.ActressMergeConflict{
			{Field: "first_name", TargetValue: "Target", SourceValue: "Source", DefaultResolution: "target"},
		},
		DefaultResolutions: map[string]string{},
	}
	resolutions := map[string]string{}

	cmd := &cobra.Command{}
	inBuf := bytes.NewBufferString("x\n") // invalid choice
	outBuf := new(bytes.Buffer)
	cmd.SetIn(inBuf)
	cmd.SetOut(outBuf)

	err := promptMergeResolutions(cmd, preview, resolutions)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "invalid choice")
}

func TestPromptMergeResolutions_NoConflicts(t *testing.T) {
	preview := &database.ActressMergePreview{
		Target:             models.Actress{ID: 1, FirstName: "Same"},
		Source:             models.Actress{ID: 2, FirstName: "Same"},
		Conflicts:          []database.ActressMergeConflict{},
		DefaultResolutions: map[string]string{},
	}
	resolutions := map[string]string{}

	cmd := &cobra.Command{}
	outBuf := new(bytes.Buffer)
	cmd.SetOut(outBuf)

	err := promptMergeResolutions(cmd, preview, resolutions)
	assert.NoError(t, err)
	assert.Contains(t, outBuf.String(), "No field conflicts detected")
}

func TestPromptMergeResolutions_EmptyChoice(t *testing.T) {
	preview := &database.ActressMergePreview{
		Target: models.Actress{ID: 1, FirstName: "Target"},
		Source: models.Actress{ID: 2, FirstName: "Source"},
		Conflicts: []database.ActressMergeConflict{
			{Field: "first_name", TargetValue: "Target", SourceValue: "Source"},
		},
		DefaultResolutions: map[string]string{},
	}
	resolutions := map[string]string{}

	cmd := &cobra.Command{}
	inBuf := bytes.NewBufferString("\n") // empty = default target
	outBuf := new(bytes.Buffer)
	cmd.SetIn(inBuf)
	cmd.SetOut(outBuf)

	err := promptMergeResolutions(cmd, preview, resolutions)
	assert.NoError(t, err)
	assert.Equal(t, "target", resolutions["first_name"])
}

// --- promptConfirmation (0% coverage, lines 166-174) ---

func TestPromptConfirmation_ReadError(t *testing.T) {
	cmd := &cobra.Command{}
	cmd.SetIn(bufio.NewReader(strings.NewReader("")))
	outBuf := new(bytes.Buffer)
	cmd.SetOut(outBuf)

	result := promptConfirmation(cmd)
	assert.False(t, result)
}

// --- runMerge with --yes flag skips confirmation (line 119) ---

// --- runMerge cancelled by confirmation (line 119-121) ---

func TestRunMerge_CancelledByConfirmation(t *testing.T) {
	configPath, _ := setupMissTestDB(t)
	target := &models.Actress{DMMID: 60011, FirstName: "CanTgt", LastName: "Act", JapaneseName: "キャンセル"}
	source := &models.Actress{DMMID: 60012, FirstName: "CanSrc", LastName: "Act", JapaneseName: "ソース2"}
	seedMissActresses(t, configPath, target, source)

	buf := new(bytes.Buffer)
	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetOut(buf)
	// Provide answers for all conflict prompts (t=target for each), then decline confirmation with "n"
	// There may be conflicts on first_name, dmm_id, japanese_name, etc.
	rootCmd.SetIn(strings.NewReader("t\nt\nt\nt\nt\nn\n"))
	rootCmd.SetArgs([]string{
		"actress", "merge",
		"--target", strconv.FormatUint(uint64(target.ID), 10),
		"--source", strconv.FormatUint(uint64(source.ID), 10),
	})

	err := rootCmd.Execute()
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "Merge cancelled")
}

// --- runActressExport to file (lines 184-208) ---

// --- runActressImport branches (lines 216-292) ---

func TestRunActressImport_FileReadError(t *testing.T) {
	configPath, _ := setupMissTestDB(t)

	rootCmd := &cobra.Command{Use: "root"}
	rootCmd.PersistentFlags().String("config", configPath, "config file")
	rootCmd.AddCommand(NewCommand())
	rootCmd.SetArgs([]string{"actress", "import", "/nonexistent/file.json"})

	err := rootCmd.Execute()
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read file")
}

// --- runActressImport with actress having no JapaneseName and ID=0 (line 257-290) ---

// --- runActressImport with identical actress by JapaneseName but different fields (line 264-290) ---

// Suppress fmt and json imports
var _ = fmt.Sprintf
var _ = json.Marshal

func executeCreditFailureCommand(t *testing.T, configPath string, output io.Writer, args ...string) error {
	t.Helper()
	root := &cobra.Command{Use: "test", SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().String("config", configPath, "config file")
	root.AddCommand(NewCommand())
	root.SetOut(output)
	root.SetErr(io.Discard)
	root.SetArgs(append([]string{"actress"}, args...))
	return root.Execute()
}

func TestCreditCatalogClosedDatabase(t *testing.T) {
	_, dbPath := setupMissTestDB(t)
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dbPath, LogLevel: "silent"})
	require.NoError(t, err)
	require.NoError(t, db.Close())
	for _, search := range []bool{false, true} {
		cmd := newCatalogCommand(search)
		cmd.SetContext(t.Context())
		var output bytes.Buffer
		cmd.SetOut(&output)
		err := runActressCatalog(cmd, database.NewActressRepository(db), search, "name", 10, 0)
		require.ErrorContains(t, err, "database is closed")
		require.Empty(t, output.String())
	}
}

func TestCreditCatalogEscapesControlCharacters(t *testing.T) {
	path, _ := setupMissTestDB(t)
	actor := &models.Actress{FirstName: "First\nInjected\tCell", JapaneseName: "名前\fNew section", Verified: true}
	seedMissActresses(t, path, actor)
	var output bytes.Buffer
	require.NoError(t, executeCreditFailureCommand(t, path, &output, "list"))
	require.Contains(t, output.String(), `First\nInjected\tCell`)
	require.Contains(t, output.String(), `名前\fNew section`)
	require.NotContains(t, output.String(), "\f")
}

func TestCreditCatalogEmptyJSON(t *testing.T) {
	path, _ := setupMissTestDB(t)
	for _, args := range [][]string{{"list", "--json"}, {"search", "missing", "--json"}} {
		var output bytes.Buffer
		require.NoError(t, executeCreditFailureCommand(t, path, &output, args...))
		require.JSONEq(t, "[]", output.String())
	}
}

func candidatePopulationWorkload(tb testing.TB, candidates, imports int, disk bool) (*database.DB, []models.Actress, []models.Actress) {
	db, records := importWorkload(tb, "fresh", imports, disk)
	population := make([]models.Actress, candidates)
	for i := range population {
		population[i] = models.Actress{DMMID: 1000000 + i, JapaneseName: fmt.Sprintf("Background candidate %d", i)}
	}
	require.NoError(tb, db.CreateInBatches(&population, 64).Error)
	seed := models.Actress{DMMID: 800000, JapaneseName: "Population seed"}
	require.NoError(tb, database.NewActressRepository(db).ImportUpsert(tb.Context(), &seed))
	var before []models.Actress
	require.NoError(tb, db.Where("verified = ?", false).Order("id").Find(&before).Error)
	require.Len(tb, before, candidates)
	return db, records, before
}

func BenchmarkCLIImportGrowingCandidates(b *testing.B) {
	for _, candidates := range []int{32, 256, 1024} {
		b.Run(fmt.Sprint(candidates), func(b *testing.B) { benchmarkCLIImportCandidatePopulation(b, candidates, 100) })
	}
}

// Opt-in proof for a large positive import into a fixed, settled candidate graph.
// This is not a mass-promotion or missing-DMM throughput claim.
func BenchmarkCLIImportStaticCandidates85000(b *testing.B) {
	if os.Getenv("JAVINIZER_BENCH_LARGE_IMPORT") != "1" {
		b.Skip("set JAVINIZER_BENCH_LARGE_IMPORT=1")
	}
	benchmarkCLIImportCandidatePopulation(b, 1024, 85000)
}

func benchmarkCLIImportCandidatePopulation(b *testing.B, candidates, imports int) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		db, records, before := candidatePopulationWorkload(b, candidates, imports, true)
		expected := append([]models.Actress(nil), records...)
		b.StartTimer()
		summary := importActressRecordsWithOptions(b.Context(), database.NewActressRepository(db), records, database.ActressImportOptions{})
		b.StopTimer()
		require.Zero(b, summary.Errors)
		require.Equal(b, imports, summary.Created)
		var after []models.Actress
		require.NoError(b, db.Where("verified = ?", false).Order("id").Find(&after).Error)
		require.Equal(b, before, after)
		assertImportedWorkload(b, db, "fresh", expected, records)
		require.NoError(b, db.Close())
	}
	b.ReportMetric(float64(imports), "rows/op")
}

func importActressRecords(ctx context.Context, repo *database.ActressRepository, actresses []models.Actress) (imported, skipped, errorsCount int) {
	summary := importActressRecordsWithOptions(ctx, repo, actresses, database.ActressImportOptions{})
	return summary.Imported, summary.Skipped, summary.Errors
}

func TestCLIImportLegacyOverrideRequestOnly(t *testing.T) {
	configPath, _ := setupMissTestDB(t)
	cfg, err := config.Load(configPath)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	legacy := models.Actress{DMMID: 9733, FirstName: "Legacy", Origin: database.ActressOriginImport, Verified: true}
	require.NoError(t, db.Create(&legacy).Error)
	repo := database.NewActressRepository(db)
	file := filepath.Join(t.TempDir(), "import.json")
	require.NoError(t, os.WriteFile(file, []byte(`[{"dmm_id":9733,"first_name":"Allowed"}]`), 0600))
	call := func(flags ...string) (string, error) {
		root := &cobra.Command{Use: "root"}
		root.PersistentFlags().String("config", configPath, "config file")
		root.AddCommand(NewCommand())
		root.SetArgs(append([]string{"actress", "import", file}, flags...))
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetErr(&out)
		err := root.Execute()
		return out.String(), err
	}
	_, err = call("--overwrite-legacy-names")
	require.ErrorContains(t, err, "requires --overwrite-names")
	out, err := call("--overwrite-names")
	require.NoError(t, err)
	require.Contains(t, out, "Protected: 1")
	out, err = call("--overwrite-names", "--overwrite-legacy-names")
	require.NoError(t, err)
	require.Contains(t, out, "Updated: 1")
	require.NoError(t, os.WriteFile(file, []byte(`[{"dmm_id":9733,"first_name":"Forbidden"}]`), 0600))
	out, err = call("--overwrite-names")
	require.NoError(t, err)
	require.Contains(t, out, "Protected: 1")
	got, err := repo.FindByID(t.Context(), legacy.ID)
	require.NoError(t, err)
	require.Equal(t, "Allowed", got.FirstName)
}

// Seed import-owned identities and a curated alias for each. Half have no DMM
// identifier and use explicit local references, the only safe way to rename a
// name-only identity. Every expected ID is captured before the measured input.
func renameImportWorkload(tb testing.TB, size int, disk bool) (*database.DB, []models.Actress, []uint) {
	db, records := importWorkload(tb, "fresh", size, disk)
	for i := range records {
		if i%2 == 0 {
			records[i].DMMID = 0
		}
	}
	summary := importActressRecordsWithOptions(tb.Context(), database.NewActressRepository(db), records, database.ActressImportOptions{})
	require.Equal(tb, size, summary.Created)
	require.Zero(tb, summary.Errors)
	ids := make([]uint, size)
	for i := range records {
		ids[i] = records[i].ID
		require.NoError(tb, db.Create(&models.ActressAlias{AliasName: fmt.Sprintf("Curated stage %d", i), CanonicalName: records[i].JapaneseName}).Error)
		records[i].JapaneseName = fmt.Sprintf("Renamed %06d", i)
		// Only canonical Japanese names change; English representations stay stable.
		if records[i].DMMID > 0 {
			records[i].ID = 0
		}
	}
	return db, records, ids
}

func assertRenameImportWorkload(tb testing.TB, db *database.DB, expected, records []models.Actress, ids []uint) {
	var all []models.Actress
	require.NoError(tb, db.Find(&all).Error)
	require.Len(tb, all, len(records))
	byID := make(map[uint]models.Actress)
	for _, a := range all {
		byID[a.ID] = a
	}
	var aliases []models.ActressAlias
	require.NoError(tb, db.Find(&aliases).Error)
	byAlias := make(map[string]string)
	for _, a := range aliases {
		byAlias[a.AliasName] = a.CanonicalName
	}
	for i, a := range expected {
		stored, ok := byID[ids[i]]
		require.True(tb, ok)
		require.Equal(tb, ids[i], records[i].ID)
		require.Equal(tb, a.JapaneseName, stored.JapaneseName)
		require.Equal(tb, a.DMMID, stored.DMMID)
		require.Equal(tb, a.FirstName, stored.FirstName)
		require.Equal(tb, a.LastName, stored.LastName)
		require.Equal(tb, a.JapaneseName, byAlias[fmt.Sprintf("Curated stage %d", i)])
		require.Equal(tb, a.JapaneseName, byAlias[fmt.Sprintf("合成%06d", i)])
	}
}

func BenchmarkCLICanonicalRenameImport(b *testing.B) {
	for _, size := range []int{250, 500, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				db, records, ids := renameImportWorkload(b, size, true)
				expected := append([]models.Actress(nil), records...)
				b.StartTimer()
				summary := importActressRecordsWithOptions(b.Context(), database.NewActressRepository(db), records, database.ActressImportOptions{OverwriteNames: true})
				b.StopTimer()
				require.Zero(b, summary.Errors)
				require.Equal(b, size, summary.Updated)
				assertRenameImportWorkload(b, db, expected, records, ids)
				require.NoError(b, db.Close())
			}
			b.ReportMetric(float64(size), "rows/op")
		})
	}
}

// These fixtures are deliberately synthetic. They exercise the entire CLI import
// loop, not JSON decoding, network storage, or any user's catalogue.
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
			candidate := models.Actress{DMMID: 900000 + i, JapaneseName: fmt.Sprintf("Fixture stage %d", i)}
			require.NoError(tb, db.Create(&candidate).Error)
			if kind == "alias-heavy" || kind == "mixed-alias" {
				for j := 0; j < 4; j++ {
					name := fmt.Sprintf("Fixture alias %d %d", i, j)
					if j == 0 {
						name = candidate.JapaneseName
					}
					require.NoError(tb, db.Create(&models.ActressAlias{AliasName: name, CanonicalName: owner.JapaneseName}).Error)
				}
			}
			movie := models.Movie{ID: fmt.Sprintf("fixture-%d", i), ContentID: fmt.Sprintf("fixture-%d", i)}
			require.NoError(tb, db.Create(&movie).Error)
			require.NoError(tb, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: candidate.ID, CreditedName: candidate.JapaneseName}).Error)
		}
		// Establish quarantine through the same public path before taking snapshots.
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
		// Seed a separate slice: the measured input must still model ID-less JSON,
		// not reuse the database IDs written back by the initial import.
		seedRecords := append([]models.Actress(nil), records...)
		imported, skipped, failures := importActressRecords(tb.Context(), database.NewActressRepository(db), seedRecords)
		require.Equal(tb, size, imported)
		require.Zero(tb, skipped)
		require.Zero(tb, failures)
		if strings.HasSuffix(kind, "update") {
			for i := range records {
				records[i].Aliases = "Metadata only"
			}
		}
	}
	return db, records
}

// Snapshot seeded IDs from the database independently of the mutable import input.
func expectedImportWorkload(tb testing.TB, db *database.DB, kind string, records []models.Actress) []models.Actress {
	tb.Helper()
	expected := append([]models.Actress(nil), records...)
	var all []models.Actress
	require.NoError(tb, db.Find(&all).Error)
	byName := make(map[string][]models.Actress)
	for _, a := range all {
		byName[a.JapaneseName] = append(byName[a.JapaneseName], a)
	}
	if strings.HasSuffix(kind, "reimport") || strings.HasSuffix(kind, "update") {
		for i := range expected {
			require.Zero(tb, records[i].ID, "reimport and update must match ID-less inputs")
			matches := byName[expected[i].JapaneseName]
			require.Len(tb, matches, 1)
			require.NotZero(tb, matches[0].ID, "the fixture must already exist in the database")
			expected[i].ID = matches[0].ID
		}
	}
	return expected
}

func assertImportedWorkload(tb testing.TB, db *database.DB, kind string, expected, records []models.Actress) {
	tb.Helper()
	seenIDs := make(map[uint]bool, len(expected))
	var all []models.Actress
	require.NoError(tb, db.Find(&all).Error)
	byName := make(map[string][]models.Actress)
	for _, a := range all {
		byName[a.JapaneseName] = append(byName[a.JapaneseName], a)
	}
	for i, record := range expected {
		// Locate by an immutable fixture name, never an ID returned by import.
		matches := byName[record.JapaneseName]
		require.Len(tb, matches, 1)
		stored := matches[0]
		require.NotZero(tb, stored.ID)
		require.False(tb, seenIDs[stored.ID], "each fixture must retain a distinct identity")
		seenIDs[stored.ID] = true
		if strings.HasSuffix(kind, "reimport") || strings.HasSuffix(kind, "update") {
			require.NotZero(tb, record.ID)
			require.Equal(tb, record.ID, stored.ID, "existing identity IDs must be preserved")
		}
		require.Equal(tb, stored.ID, records[i].ID, "import must return the original fixture's identity")
		require.Equal(tb, record.DMMID, records[i].DMMID)
		require.Equal(tb, record.DMMID, stored.DMMID)
		require.Equal(tb, record.FirstName, stored.FirstName)
		require.Equal(tb, record.LastName, stored.LastName)
		require.Equal(tb, record.JapaneseName, stored.JapaneseName)
		require.True(tb, stored.Verified)
		require.Equal(tb, record.Aliases, stored.Aliases)
	}
}

// Run explicitly with -run '^$' -bench '^BenchmarkCLIImportWorkloads$'
// -benchtime=1x -count=3. Setup/migrations and assertions are outside the timer.
// Each operation imports a whole dataset into a fresh temporary on-disk SQLite DB.
func BenchmarkCLIImportWorkloads(b *testing.B) {
	for _, kind := range []string{"fresh", "reimport", "update", "candidate-heavy", "alias-heavy", "dmmless", "mixed-alias", "dmmless-reimport", "dmmless-update"} {
		b.Run(kind, func(b *testing.B) { benchmarkCLIImport(b, kind, 1000) })
	}
}

// The 85k case is doubly opt-in so ordinary CI and make bench stay moderate.
func BenchmarkCLIImportFresh85000(b *testing.B) {
	if os.Getenv("JAVINIZER_BENCH_LARGE_IMPORT") != "1" {
		b.Skip("set JAVINIZER_BENCH_LARGE_IMPORT=1 to run the synthetic 85k import")
	}
	benchmarkCLIImport(b, "fresh", 85000)
}

func benchmarkCLIImport(b *testing.B, kind string, size int) {
	b.ReportAllocs()
	var cold, warm time.Duration
	for n := 0; n < b.N; n++ {
		b.StopTimer()
		db, records := importWorkload(b, kind, size, true)
		expected := expectedImportWorkload(b, db, kind, records)
		var before []models.Actress
		var creditsBefore []models.MovieCredit
		require.NoError(b, db.Where("dmm_id >= ? OR japanese_name = ?", 800000, "Fixture canonical").Order("id").Find(&before).Error)
		require.NoError(b, db.Order("id").Find(&creditsBefore).Error)
		b.StartTimer()
		imported, skipped, failures := importActressRecords(b.Context(), database.NewActressRepository(db), records)
		b.StopTimer()
		require.Zero(b, failures)
		if strings.HasSuffix(kind, "reimport") {
			require.Equal(b, size, skipped)
			require.Zero(b, imported)
		} else {
			require.Equal(b, size, imported)
			require.Zero(b, skipped)
		}
		assertImportedWorkload(b, db, kind, expected, records)
		var after []models.Actress
		var creditsAfter []models.MovieCredit
		require.NoError(b, db.Where("dmm_id >= ? OR japanese_name = ?", 800000, "Fixture canonical").Order("id").Find(&after).Error)
		require.NoError(b, db.Order("id").Find(&creditsAfter).Error)
		require.Equal(b, before, after, "unrelated identities and quarantine must be unchanged")
		require.Equal(b, creditsBefore, creditsAfter, "credits must not migrate")
		if kind == "fresh" {
			// Deferred maintenance is not free: report the first name-only lookup
			// separately, then the identical warm lookup, outside import timing.
			var persistedBefore models.Actress
			require.NoError(b, db.First(&persistedBefore, records[0].ID).Error)
			for attempt := 0; attempt < 2; attempt++ {
				probe := models.Actress{JapaneseName: expected[0].JapaneseName}
				start := time.Now()
				err := database.NewActressRepository(db).ImportUpsert(b.Context(), &probe)
				elapsed := time.Since(start)
				require.NoError(b, err)
				require.Equal(b, records[0].ID, probe.ID)
				require.Equal(b, expected[0].DMMID, probe.DMMID)
				var persistedAfter models.Actress
				require.NoError(b, db.First(&persistedAfter, records[0].ID).Error)
				// Public import intentionally saves its matched row; only its
				// update timestamp may change during these name-only probes.
				require.False(b, persistedAfter.UpdatedAt.Before(persistedBefore.UpdatedAt))
				persistedAfter.UpdatedAt = persistedBefore.UpdatedAt
				require.Equal(b, persistedBefore, persistedAfter)
				if attempt == 0 {
					cold += elapsed
				} else {
					warm += elapsed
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

// Compare bounded baseline sizes and linear scaling with identical fixtures.
func BenchmarkCLIImportDMMlessScaling(b *testing.B) {
	for _, size := range []int{250, 500, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) { benchmarkCLIImport(b, "dmmless", size) })
	}
}

func BenchmarkCLIImportDMMless85000(b *testing.B) {
	if os.Getenv("JAVINIZER_BENCH_LARGE_IMPORT") != "1" {
		b.Skip("set JAVINIZER_BENCH_LARGE_IMPORT=1")
	}
	benchmarkCLIImport(b, "dmmless", 85000)
}

func TestAuditExplicitNormalizedResolution(t *testing.T) {
	path, _ := setupMissTestDB(t)
	target := models.Actress{FirstName: "Target"}
	source := models.Actress{FirstName: "Source"}
	seedMissActresses(t, path, &target, &source)
	for i := 0; i < 40; i++ {
		root := &cobra.Command{Use: "test"}
		root.PersistentFlags().String("config", path, "")
		root.AddCommand(NewCommand())
		root.SetArgs([]string{"actress", "merge", "--target", strconv.Itoa(int(target.ID)), "--source", strconv.Itoa(int(source.ID)), "--non-interactive", "--dry-run", "--resolve", "FIRST_NAME=source"})
		out := &bytes.Buffer{}
		root.SetOut(out)
		require.NoError(t, root.Execute())
		if !strings.Contains(out.String(), `first_name: target="Target" source="Source" result="Source"`) {
			t.Fatalf("explicit decision lost on iteration %d: %s", i, out.String())
		}
	}
}

func TestCLIMergeRejectsContradictoryNormalizedDecisions(t *testing.T) {
	root := &cobra.Command{Use: "test"}
	root.AddCommand(NewCommand())
	root.SetArgs([]string{"actress", "merge", "--target", "1", "--source", "2", "--non-interactive", "--dry-run", "--resolve", "FIRST_NAME=source,first_name=target"})
	require.ErrorContains(t, root.Execute(), "contradictory decisions")
}

type mergePolicyInput struct {
	read func([]byte) (int, error)
}

func (r mergePolicyInput) Read(p []byte) (int, error) { return r.read(p) }

func TestCLIMergePreviewRefreshRejectsDeletedSource(t *testing.T) {
	path, _ := setupMissTestDB(t)
	target := models.Actress{FirstName: "Target"}
	source := models.Actress{FirstName: "Source"}
	seedMissActresses(t, path, &target, &source)
	cfg, err := config.Load(path)
	require.NoError(t, err)
	db, err := database.New(&database.Config{Type: cfg.Database.Type, DSN: cfg.Database.DSN, LogLevel: "silent"})
	require.NoError(t, err)
	defer db.Close()
	root := &cobra.Command{Use: "test"}
	root.PersistentFlags().String("config", path, "")
	root.AddCommand(NewCommand())
	root.SetArgs([]string{"actress", "merge", "--target", strconv.Itoa(int(target.ID)), "--source", strconv.Itoa(int(source.ID)), "--yes"})
	root.SetOut(&bytes.Buffer{})
	reader := strings.NewReader("\n\n\n\n\n")
	root.SetIn(mergePolicyInput{read: func(p []byte) (int, error) {
		require.NoError(t, db.Delete(&models.Actress{}, source.ID).Error)
		return reader.Read(p)
	}})
	require.Error(t, root.Execute())
}

func validProvisionOptions() provisionOptions {
	return provisionOptions{
		dumpPath: "dump.sql", artifactDir: "private-store",
		sourceURL: "https://r18.dev/dump", parserRevision: "offline-copy-v1",
		observedAt: "2024-02-03T04:05:06+09:00",
	}
}

func TestProvisionProvenanceRequiresExplicitSafeAssertions(t *testing.T) {
	options := validProvisionOptions()
	provenance, err := options.provenance()
	if err != nil || provenance.DatasetSHA256 != "" || provenance.ObservedAt.Format(time.RFC3339) != "2024-02-02T19:05:06Z" {
		t.Fatalf("source freshness/provenance changed: %+v %v", provenance, err)
	}
	for _, change := range []func(*provisionOptions){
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
		copy := options
		change(&copy)
		if _, err := copy.provenance(); err == nil || strings.Contains(err.Error(), "token=secret") || strings.Contains(err.Error(), "user:secret") {
			t.Fatalf("unsafe/missing provenance accepted or secret reflected: %+v %v", copy, err)
		}
	}
}

func TestProvisionCanceledBeforeReading(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := runProvisionCache(ctx, io.Discard, validProvisionOptions()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := runProvisionCache(t.Context(), io.Discard, provisionOptions{}); err == nil {
		t.Fatal("missing provenance accepted")
	}
}

func TestProvisionResultReportsVisibilityAndUncertainty(t *testing.T) {
	sentinel := errors.New("synthetic publication error")
	for _, tc := range []struct {
		name      string
		result    artifactstore.Result
		err       error
		uncertain bool
		message   string
	}{
		{"success", artifactstore.Result{Published: true, CommitAttempted: true, FilesSynced: true, DirectorySynced: true}, nil, false, ""},
		{"precommit", artifactstore.Result{}, sentinel, false, "did not replace current"},
		{"uncertain", artifactstore.Result{CommitAttempted: true, FilesSynced: true}, errors.Join(artifactstore.ErrCommitUncertain, sentinel), true, "outcome is uncertain"},
		{"attempted-without-sentinel", artifactstore.Result{CommitAttempted: true}, sentinel, true, "outcome is uncertain"},
		{"explicit-uncertain", artifactstore.Result{}, artifactstore.ErrCommitUncertain, true, "outcome is uncertain"},
		{"visible-sync-failure", artifactstore.Result{Published: true, CommitAttempted: true, FilesSynced: true}, sentinel, false, "publication is visible"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var output bytes.Buffer
			observed := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
			err := reportProvisionResult(&output, strings.Repeat("a", 64), r18dump.Receipt{SHA256: strings.Repeat("b", 64), Bytes: 100, ActressRows: 2}, observed, tc.result, tc.err)
			if tc.err == nil && err != nil || tc.err != nil && (!errors.Is(err, tc.err) || !strings.Contains(err.Error(), tc.message)) {
				t.Fatalf("publication error changed: %v", err)
			}
			var report map[string]any
			if err := json.Unmarshal(output.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report["published"] != tc.result.Published || report["commit_attempted"] != tc.result.CommitAttempted || report["files_synced"] != tc.result.FilesSynced || report["directory_synced"] != tc.result.DirectorySynced || report["outcome_uncertain"] != tc.uncertain || report["observed_at"] != "2020-01-02T03:04:05Z" {
				t.Fatalf("misleading outcome: %s", output.String())
			}
		})
	}
}

type failedProvisionOutput struct{ err error }

func (w failedProvisionOutput) Write([]byte) (int, error) { return 0, w.err }

func TestProvisionOutputFailureRetainsCommittedOutcome(t *testing.T) {
	outputErr := errors.New("output unavailable")
	publishErr := errors.New("final sync failed")
	err := reportProvisionResult(failedProvisionOutput{outputErr}, "digest", r18dump.Receipt{}, time.Time{}, artifactstore.Result{Published: true, CommitAttempted: true, FilesSynced: true}, publishErr)
	if !errors.Is(err, outputErr) || !errors.Is(err, publishErr) || !strings.Contains(err.Error(), "published=true, commit_attempted=true") || !strings.Contains(err.Error(), "do not blindly retry") {
		t.Fatalf("lost committed outcome on output error: %v", err)
	}
}
