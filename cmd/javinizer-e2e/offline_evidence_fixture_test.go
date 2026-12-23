package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/javinizer/javinizer-go/internal/api/batch"
	"github.com/javinizer/javinizer-go/internal/api/contracts"
	"github.com/javinizer/javinizer-go/internal/api/core"
	"github.com/javinizer/javinizer-go/internal/commandutil"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/r18devdump"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/scraper"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/logger"
)

func newOfflineEvidenceFixture(t *testing.T) (*config.Config, models.R18DevDumpLookup, *scraperutil.ScraperRegistry, models.Scraper, func()) {
	t.Helper()
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("native artifact publication deliberately unsupported on this platform")
	}
	cfg, reg := config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry()
	lookup, cleanup, err := prepareOfflineEvidenceFixture(t.Context(), t.TempDir(), cfg, reg)
	require.NoError(t, err)
	t.Cleanup(cleanup)
	require.NoError(t, cfg.Scrapers.Finalize(reg))
	_, err = scraper.NewDefaultScraperRegistryFrom(reg, scraper.ScraperRegistryConfigFromApp(cfg, reg.Names(), reg.GetAllDefaults()), nil, lookup, nil)
	require.NoError(t, err)
	s, ok := reg.GetInstance("r18dev")
	require.True(t, ok)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	return cfg, lookup, reg, s, cleanup
}

func TestOfflineEvidenceFixtureUsesGenuineDumpAndPublishedArtifact(t *testing.T) {
	cfg, lookup, _, s, cleanup := newOfflineEvidenceFixture(t)
	require.Equal(t, []string{"r18dev"}, cfg.Scrapers.Priority)
	require.True(t, cfg.Metadata.OfflineScrapeEvidence.Enabled)
	require.False(t, cfg.Metadata.ActressDatabase.OfflineNameSync.Enabled)
	require.False(t, cfg.System.VersionCheckEnabled)
	dl := cfg.Output.Download
	require.False(t, dl.DownloadActress || dl.DownloadCover || dl.DownloadPoster || dl.DownloadExtrafanart || dl.DownloadTrailer)
	dump, err := lookup.LookupMovie(t.Context(), offlineEvidenceMovieID)
	require.NoError(t, err)
	require.Equal(t, [2]string{"7", "007"}, [2]string{dump.Actresses[0].ID, dump.Actresses[1].ID})
	require.Equal(t, "Original dump actor", dump.Actresses[0].NameKanji)
	for _, id := range []string{offlineEvidenceMovieID, offlineEvidenceContentID} {
		raw, err := s.Search(t.Context(), id)
		require.NoError(t, err)
		require.Equal(t, []string{"7", "007"}, raw.R18DumpActorReferences())
		require.Equal(t, [2]string{offlineEvidenceMovieID, offlineEvidenceContentID}, [2]string{raw.ID, raw.ContentID})
		require.Equal(t, [2]string{"Original dump actor", "Original leading-zero actor"}, [2]string{raw.Actresses[0].JapaneseName, raw.Actresses[1].JapaneseName})
		for _, a := range raw.Actresses {
			require.Equal(t, 7, a.DMMID)
			require.Empty(t, a.ThumbURL)
		}
		require.Empty(t, raw.PosterURL+raw.CoverURL+raw.TrailerURL)
		require.Empty(t, raw.ScreenshotURL)
		svc, err := scrapeevidence.New(scrapeevidence.Options{Enabled: true, ArtifactDirectory: cfg.Metadata.OfflineScrapeEvidence.ArtifactDirectory, MaxAge: 168 * time.Hour})
		require.NoError(t, err)
		off, releaseOff := svc.Begin(t.Context(), false)
		require.Nil(t, scrapeevidence.Resolve(off, []*models.ScraperResult{raw}, false))
		releaseOff()
		ctx, release := svc.Begin(t.Context(), true)
		before := raw.Clone()
		report := scrapeevidence.Resolve(ctx, []*models.ScraperResult{raw}, false)
		release()
		require.Equal(t, scrapeevidence.Available, report.Outcome)
		require.Len(t, report.SnapshotDigest, 64)
		require.Len(t, report.Observations, 2)
		require.Equal(t, "7", report.Observations[0].SourceID)
		require.Equal(t, "Supplemental evidence name", report.Observations[0].JapaneseName)
		require.Equal(t, []string{"Supplemental whole alias"}, report.Observations[0].Aliases)
		require.Equal(t, "007", report.Observations[1].SourceID)
		require.Equal(t, "Supplemental leading-zero name", report.Observations[1].JapaneseName)
		require.Equal(t, before, raw)
		encoded, err := json.Marshal(raw)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "Supplemental")
		var decoded models.ScraperResult
		require.NoError(t, json.Unmarshal(encoded, &decoded))
		require.Nil(t, decoded.R18DumpActorReferences())
	}
	artDir := cfg.Metadata.OfflineScrapeEvidence.ArtifactDirectory
	cleanup()
	cleanup()
	_, err = os.Stat(filepath.Dir(artDir))
	require.True(t, os.IsNotExist(err))
	_, err = lookup.LookupMovie(t.Context(), offlineEvidenceMovieID)
	require.Error(t, err)
	_, err = s.Search(t.Context(), offlineEvidenceMovieID)
	require.ErrorContains(t, err, "fixture is closed")
}

func TestOfflineEvidenceFixtureRejectsLiveFallback(t *testing.T) {
	_, lookup, _, s, _ := newOfflineEvidenceFixture(t)
	for _, id := range []string{"FAIL-001", "EVIDENCE-999", "evidence-001", "7", "007", "https://r18.dev/videos/vod/movies/detail/-/combined=evidence00001/json"} {
		res, err := s.Search(t.Context(), id)
		require.ErrorContains(t, err, "rejects unsupported query")
		require.Nil(t, res)
	}
	_, err := s.GetURL(t.Context(), offlineEvidenceMovieID)
	require.ErrorContains(t, err, "disables URL resolution")
	_, handlesURL := s.(models.URLHandler)
	require.False(t, handlesURL)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.Search(ctx, offlineEvidenceMovieID)
	require.ErrorIs(t, err, context.Canceled)
	require.NoError(t, lookup.(*r18devdump.Store).Close())
	res, err := s.Search(t.Context(), offlineEvidenceMovieID)
	require.Nil(t, res)
	require.ErrorIs(t, err, context.Canceled)
}

func TestOfflineEvidenceFixtureConcurrentSearchAndCleanup(t *testing.T) {
	_, _, _, s, cleanup := newOfflineEvidenceFixture(t)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			res, err := s.Search(t.Context(), offlineEvidenceMovieID)
			if err != nil {
				require.ErrorContains(t, err, "fixture is closed")
				return
			}
			require.Equal(t, []string{"7", "007"}, res.R18DumpActorReferences())
		})
	}
	wg.Go(cleanup)
	wg.Wait()
}

func TestOfflineEvidenceFixtureSetupFailureDoesNotEnableCapability(t *testing.T) {
	for _, scenario := range []string{"nil-context", "nil-config", "nil-registry", "relative-path", "absent-parent", "cancelled", "platform-publication"} {
		t.Run(scenario, func(t *testing.T) {
			if scenario == "platform-publication" && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
				t.Skip("publisher supported on this platform")
			}
			dir, cfg, reg, ctx := t.TempDir(), config.DefaultConfig(nil, nil), scraperutil.NewScraperRegistry(), t.Context()
			switch scenario {
			case "nil-context":
				ctx = nil
			case "nil-config":
				cfg = nil
			case "nil-registry":
				reg = nil
			case "relative-path":
				dir = "relative"
			case "absent-parent":
				dir = filepath.Join(dir, "missing")
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			lookup, cleanup, err := prepareOfflineEvidenceFixture(ctx, dir, cfg, reg)
			require.Error(t, err)
			require.Nil(t, lookup)
			require.Nil(t, cleanup)
			if cfg != nil {
				require.False(t, cfg.Metadata.OfflineScrapeEvidence.Enabled)
			}
			if reg != nil {
				require.Empty(t, reg.Names())
			}
			if scenario != "relative-path" && scenario != "absent-parent" {
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)
				require.Empty(t, entries)
			}
		})
	}
}

func TestOfflineEvidenceFixtureGenuineSourceThroughBatchAPI(t *testing.T) {
	cfg, _, registry, _, _ := newOfflineEvidenceFixture(t)
	root := t.TempDir()
	inputDir, outputDir := filepath.Join(root, "input"), filepath.Join(root, "output")
	require.NoError(t, os.Mkdir(inputDir, 0o700))
	require.NoError(t, os.Mkdir(outputDir, 0o700))
	file := filepath.Join(inputDir, offlineEvidenceMovieID+".mp4")
	require.NoError(t, os.WriteFile(file, []byte("synthetic test video"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(inputDir, offlineEvidenceMovieID+".nfo"), []byte("existing NFO"), 0o600))
	cfg.API.Security.AllowedDirectories, cfg.System.TempDir, cfg.Metadata.Priority.Priority = []string{root}, t.TempDir(), []string{"r18dev"}
	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern, cfg.Performance.MaxWorkers = true, `(?i)([a-z]{2,10}-?\d{2,5}[a-z]?)`, 2
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(root, "application.db"), LogLevel: "silent"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
	writes := &fixtureSQLWrites{Interface: logger.Discard}
	db.Config.Logger = writes
	deps, rt, err := core.BootstrapAPIWithOpts(cfg, "", nil, &commandutil.DependenciesOptions{DB: db, ScraperRegistry: registry})
	require.NoError(t, err)
	t.Cleanup(rt.Shutdown)
	gin.SetMode(gin.TestMode)
	router := gin.New()
	g := router.Group("/api/v1")
	batch.RegisterRoutes(g, g, rt)
	req := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		b, err := json.Marshal(body)
		require.NoError(t, err)
		r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(string(b)))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	resp := req(http.MethodPost, "/batch/scrape", contracts.BatchScrapeRequest{Files: []string{file}, Force: true, SelectedScrapers: []string{"r18dev"}})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	var started contracts.BatchScrapeResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &started))
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
	job, ok := deps.GetJobStore().GetBatchJob(started.JobID)
	require.True(t, ok)
	status := job.GetStatus()
	require.Equal(t, models.JobStatusCompleted, status.Status)
	require.Len(t, status.Results, 1)
	initial := status.Results[file]
	require.NotNil(t, initial.Movie)
	require.Nil(t, status.Provenance[file].OfflineEvidence)
	path := "/batch/" + started.JobID + "/results/" + initial.ResultID
	getSources := func() contracts.SourceResultsResponse {
		t.Helper()
		r := req(http.MethodGet, path+"/sources", nil)
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		var s contracts.SourceResultsResponse
		require.NoError(t, json.Unmarshal(r.Body.Bytes(), &s))
		return s
	}
	actorNames := func() []map[string]any {
		t.Helper()
		var rows []map[string]any
		require.NoError(t, db.WithContext(t.Context()).Model(&models.Actress{}).Select("id, japanese_name, first_name, last_name").Order("id").Find(&rows).Error)
		return rows
	}
	preview := func() string {
		t.Helper()
		r := req(http.MethodPost, path+"/preview", contracts.OrganizePreviewRequest{Destination: outputDir})
		require.Equal(t, http.StatusOK, r.Code, r.Body.String())
		return r.Body.String()
	}
	before, beforeNames := getSources(), actorNames()
	require.Nil(t, before.OfflineEvidence)
	require.Len(t, before.Results, 1)
	require.Equal(t, "Original dump actor", before.Results[0].Actresses[0].JapaneseName)
	require.NotEmpty(t, beforeNames)

	require.Equal(t, http.StatusOK, req(http.MethodPost, path+"/rescrape", contracts.BatchRescrapeRequest{Force: true, SelectedScrapers: []string{"r18dev"}}).Code)
	beforeOrdRev := fixtureQuarantineRevision(t, db)
	writes.reset()
	require.Equal(t, http.StatusOK, req(http.MethodPost, path+"/rescrape", contracts.BatchRescrapeRequest{Force: true, SelectedScrapers: []string{"r18dev"}}).Code)
	ordRev, ordWrites := fixtureQuarantineRevision(t, db), writes.snapshot()
	require.NotEmpty(t, ordWrites)
	baseDB, baseFiles, baseNFO, basePrev := fixtureCanonicalRows(t, db), fixtureFiles(t, inputDir, outputDir, cfg.System.TempDir), fixtureNFO(t, job.GetStatus().Results[file].Movie), preview()

	writes.reset()
	resp = req(http.MethodPost, path+"/rescrape", contracts.BatchRescrapeRequest{Force: true, SelectedScrapers: []string{"r18dev"}, ShowOfflineEvidence: true})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.Equal(t, ordWrites, writes.snapshot())
	evRev := fixtureQuarantineRevision(t, db)
	require.Equal(t, ordRev-beforeOrdRev, evRev-ordRev)
	require.Equal(t, baseDB, fixtureCanonicalRows(t, db))
	require.Equal(t, baseNFO, fixtureNFO(t, job.GetStatus().Results[file].Movie))
	require.JSONEq(t, basePrev, preview())
	require.Equal(t, baseFiles, fixtureFiles(t, inputDir, outputDir, cfg.System.TempDir))
	var rescraped contracts.BatchRescrapeResponse
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &rescraped))
	initView := contracts.MovieViewFromModel(initial.Movie)
	require.Equal(t, initView.Actresses, rescraped.Movie.Actresses)
	require.Equal(t, initView.Credits, rescraped.Movie.Credits)
	require.Equal(t, scrapeevidence.Available, rescraped.OfflineEvidence.Outcome)
	sources := getSources()
	require.Equal(t, rescraped.OfflineEvidence, sources.OfflineEvidence)
	require.Equal(t, []string{"7", "007"}, []string{sources.OfflineEvidence.Observations[0].SourceID, sources.OfflineEvidence.Observations[1].SourceID})
	require.Equal(t, "Supplemental evidence name", sources.OfflineEvidence.Observations[0].JapaneseName)
	require.Equal(t, "Supplemental leading-zero name", sources.OfflineEvidence.Observations[1].JapaneseName)
	require.Equal(t, before.Results, sources.Results)
	require.Nil(t, sources.Results[0].R18DumpActorReferences())
	require.Equal(t, beforeNames, actorNames())
	movieJSON, err := json.Marshal(rescraped.Movie)
	require.NoError(t, err)
	require.Contains(t, string(movieJSON), "Original dump actor")
	require.NotContains(t, string(movieJSON), "Supplemental")
	require.NotContains(t, string(movieJSON), "offline_evidence")

	resp = req(http.MethodPost, path+"/rescrape", contracts.BatchRescrapeRequest{Force: true, SelectedScrapers: []string{"r18dev"}, ManualSearchInput: "EVIDENCE-999", ShowOfflineEvidence: true})
	require.Equal(t, http.StatusUnprocessableEntity, resp.Code, resp.Body.String())
	require.Contains(t, resp.Body.String(), "rejects unsupported query")
	require.Equal(t, sources, getSources())
	require.Equal(t, evRev, fixtureQuarantineRevision(t, db))
	require.Equal(t, beforeNames, actorNames())
	require.Equal(t, baseDB, fixtureCanonicalRows(t, db))
	require.Equal(t, baseFiles, fixtureFiles(t, inputDir, outputDir, cfg.System.TempDir))

	resp = req(http.MethodPost, path+"/rescrape", contracts.BatchRescrapeRequest{Force: true, SelectedScrapers: []string{"r18dev"}})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.NotContains(t, resp.Body.String(), "offline_evidence")
	after := getSources()
	require.Nil(t, after.OfflineEvidence)
	require.Equal(t, before.Results, after.Results)
	require.Equal(t, beforeNames, actorNames())

	resp = req(http.MethodPost, "/batch/scrape", contracts.BatchScrapeRequest{Files: []string{file}, Force: true, SelectedScrapers: []string{"r18dev"}, ShowOfflineEvidence: true})
	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &started))
	require.True(t, rt.WaitBackgroundTasks(10*time.Second))
	job, ok = deps.GetJobStore().GetBatchJob(started.JobID)
	require.True(t, ok)
	status = job.GetStatus()
	require.Equal(t, models.JobStatusCompleted, status.Status)
	require.Equal(t, scrapeevidence.Available, status.Provenance[file].OfflineEvidence.Outcome)
	require.Equal(t, sources.OfflineEvidence.SnapshotDigest, status.Provenance[file].OfflineEvidence.SnapshotDigest)
	require.Equal(t, beforeNames, actorNames())
}

func fixtureCanonicalTable(name string) bool {
	return name == "movies" || name == "actresses" || strings.HasPrefix(name, "actress_") || strings.HasPrefix(name, "movie_") || strings.HasPrefix(name, "credit_")
}

func fixtureCanonicalRows(t *testing.T, db *database.DB) map[string][]string {
	t.Helper()
	var tables []string
	require.NoError(t, db.WithContext(t.Context()).Raw("SELECT name FROM sqlite_master WHERE type = 'table'").Scan(&tables).Error)
	result := make(map[string][]string)
	for _, table := range tables {
		if !fixtureCanonicalTable(table) {
			continue
		}
		var rows []map[string]any
		require.NoError(t, db.WithContext(t.Context()).Table(table).Find(&rows).Error)
		result[table] = []string{}
		for _, row := range rows {
			delete(row, "updated_at")
			if table == "actress_quarantine_state" {
				delete(row, "revision")
				delete(row, "consumed_revision")
			}
			encoded, err := json.Marshal(row)
			require.NoError(t, err)
			result[table] = append(result[table], string(encoded))
		}
		sort.Strings(result[table])
	}
	for _, required := range []string{"movies", "actresses", "actress_aliases", "movie_credits", "movie_translations", "actress_translations", "actress_sync_jobs", "actress_sync_tasks", "actress_sync_bindings"} {
		require.Contains(t, result, required)
	}
	return result
}

var fixtureMutation = regexp.MustCompile("(?i)^\\s*(INSERT(?: OR \\w+)? INTO|UPDATE|DELETE FROM)\\s+[`\"]?(\\w+)")

type fixtureSQLWrites struct {
	logger.Interface
	mu     sync.Mutex
	counts map[string]int
}

func (w *fixtureSQLWrites) Trace(_ context.Context, _ time.Time, query func() (string, int64), _ error) {
	sql, _ := query()
	m := fixtureMutation.FindStringSubmatch(sql)
	if len(m) != 3 || !fixtureCanonicalTable(m[2]) {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.counts != nil {
		w.counts[strings.ToUpper(m[1])+" "+m[2]]++
	}
}
func (w *fixtureSQLWrites) reset() { w.mu.Lock(); defer w.mu.Unlock(); w.counts = make(map[string]int) }
func (w *fixtureSQLWrites) snapshot() map[string]int {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[string]int, len(w.counts))
	for k, v := range w.counts {
		out[k] = v
	}
	return out
}

func fixtureFiles(t *testing.T, dirs ...string) map[string]string {
	t.Helper()
	res := make(map[string]string)
	for _, dir := range dirs {
		require.NoError(t, filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if e.IsDir() {
				res[p] = "directory"
				return nil
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			res[p] = fmt.Sprintf("%x", sha256.Sum256(b))
			return nil
		}))
	}
	return res
}

func fixtureNFO(t *testing.T, movie *models.Movie) string {
	t.Helper()
	memfs := afero.NewMemMapFs()
	p := filepath.Join(string(filepath.Separator), "synthetic.nfo")
	require.NoError(t, nfo.NewGenerator(memfs, &nfo.Config{ActressLanguageJA: true, UseCreditedName: true, IncludeActressImages: true}).GenerateAtPath(t.Context(), movie, p, "", nil))
	b, err := afero.ReadFile(memfs, p)
	require.NoError(t, err)
	require.NotContains(t, string(b), "Supplemental")
	return string(b)
}

func fixtureQuarantineRevision(t *testing.T, db *database.DB) int64 {
	t.Helper()
	var s struct{ Revision, ConsumedRevision int64 }
	require.NoError(t, db.WithContext(t.Context()).Table("actress_quarantine_state").Take(&s).Error)
	require.Equal(t, s.Revision, s.ConsumedRevision)
	return s.Revision
}
