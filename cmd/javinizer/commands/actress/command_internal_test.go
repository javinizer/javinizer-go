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

func setupMissTestDB(t *testing.T) (string, string) {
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

func seedMissActresses(t *testing.T, configPath string, actresses ...*models.Actress) {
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

func TestRunMerge_ErrorsAndCancellation(t *testing.T) {
	t.Run("invalid_prefer", func(t *testing.T) {
		path, _ := setupMissTestDB(t)
		tgt, src := &models.Actress{DMMID: 50001, FirstName: "Tgt", LastName: "Act", JapaneseName: "ターゲット"}, &models.Actress{DMMID: 50002, FirstName: "Src", LastName: "Act", JapaneseName: "ソース"}
		seedMissActresses(t, path, tgt, src)
		assert.ErrorContains(t, newActressRoot(path, nil, new(bytes.Buffer), "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--non-interactive", "--prefer", "invalid", "--yes").Execute(), "invalid --prefer value")
	})
	t.Run("same_source_target", func(t *testing.T) {
		path, _ := setupMissTestDB(t)
		a := &models.Actress{DMMID: 50003, FirstName: "Same", LastName: "Act", JapaneseName: "同じ"}
		seedMissActresses(t, path, a)
		id := strconv.Itoa(int(a.ID))
		assert.Error(t, newActressRoot(path, nil, nil, "merge", "--target", id, "--source", id, "--non-interactive", "--prefer", "target").Execute())
	})
	t.Run("cancelled_by_confirmation", func(t *testing.T) {
		path, _ := setupMissTestDB(t)
		tgt, src := &models.Actress{DMMID: 60011, FirstName: "CanTgt", LastName: "Act", JapaneseName: "キャンセル"}, &models.Actress{DMMID: 60012, FirstName: "CanSrc", LastName: "Act", JapaneseName: "ソース2"}
		seedMissActresses(t, path, tgt, src)
		var out bytes.Buffer
		require.NoError(t, newActressRoot(path, strings.NewReader("t\nt\nt\nt\nt\nn\n"), &out, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID))).Execute())
		assert.Contains(t, out.String(), "Merge cancelled")
	})
	t.Run("contradictory_decisions", func(t *testing.T) {
		require.ErrorContains(t, newActressRoot("", nil, nil, "merge", "--target", "1", "--source", "2", "--non-interactive", "--dry-run", "--resolve", "FIRST_NAME=source,first_name=target").Execute(), "contradictory decisions")
	})
	t.Run("import_file_read_error", func(t *testing.T) {
		path, _ := setupMissTestDB(t)
		assert.ErrorContains(t, newActressRoot(path, nil, nil, "import", "/nonexistent/file.json").Execute(), "failed to read file")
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
		_, dbPath := setupMissTestDB(t)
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
		path, _ := setupMissTestDB(t)
		for _, args := range [][]string{{"list", "--json"}, {"search", "missing", "--json"}} {
			var out bytes.Buffer
			require.NoError(t, newActressRoot(path, nil, &out, args...).Execute())
			require.JSONEq(t, "[]", out.String())
		}
		seedMissActresses(t, path, &models.Actress{FirstName: "First\nInjected\tCell", JapaneseName: "名前\fNew section", Verified: true})
		var out bytes.Buffer
		require.NoError(t, newActressRoot(path, nil, &out, "list").Execute())
		require.Contains(t, out.String(), `First\nInjected\tCell`)
		require.Contains(t, out.String(), `名前\fNew section`)
		require.NotContains(t, out.String(), "\f")
	})
}

func TestCLIImportLegacyOverrideRequestOnly(t *testing.T) {
	path, _ := setupMissTestDB(t)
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
		path, _ := setupMissTestDB(t)
		tgt, src := models.Actress{FirstName: "Target"}, models.Actress{FirstName: "Source"}
		seedMissActresses(t, path, &tgt, &src)
		for i := 0; i < 40; i++ {
			var out bytes.Buffer
			require.NoError(t, newActressRoot(path, nil, &out, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--non-interactive", "--dry-run", "--resolve", "FIRST_NAME=source").Execute())
			require.Contains(t, out.String(), `first_name: target="Target" source="Source" result="Source"`, "iter=%d", i)
		}
	})
	t.Run("preview_refresh_rejects_deleted_source", func(t *testing.T) {
		path, _ := setupMissTestDB(t)
		tgt, src := models.Actress{FirstName: "Target"}, models.Actress{FirstName: "Source"}
		seedMissActresses(t, path, &tgt, &src)
		db, reader := openActressDB(t, path), strings.NewReader("\n\n\n\n\n")
		in := mergePolicyInput{read: func(p []byte) (int, error) {
			require.NoError(t, db.Delete(&models.Actress{}, src.ID).Error)
			return reader.Read(p)
		}}
		require.Error(t, newActressRoot(path, in, &bytes.Buffer{}, "merge", "--target", strconv.Itoa(int(tgt.ID)), "--source", strconv.Itoa(int(src.ID)), "--yes").Execute())
	})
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

func BenchmarkCLIImportGrowingCandidates(b *testing.B) {
	for _, c := range []int{32, 256, 1024} {
		b.Run(fmt.Sprint(c), func(b *testing.B) { benchmarkCLIImportCandidatePopulation(b, c, 100) })
	}
}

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
	if os.Getenv("JAVINIZER_BENCH_LARGE_IMPORT") != "1" {
		b.Skip("set JAVINIZER_BENCH_LARGE_IMPORT=1")
	}
	benchmarkCLIImport(b, "fresh", 85000)
}

func BenchmarkCLIImportDMMlessScaling(b *testing.B) {
	for _, s := range []int{250, 500, 1000} {
		b.Run(fmt.Sprint(s), func(b *testing.B) { benchmarkCLIImport(b, "dmmless", s) })
	}
}

func BenchmarkCLIImportDMMless85000(b *testing.B) {
	if os.Getenv("JAVINIZER_BENCH_LARGE_IMPORT") != "1" {
		b.Skip("set JAVINIZER_BENCH_LARGE_IMPORT=1")
	}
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
