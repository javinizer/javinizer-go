package workflow_test

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func TestFactory_NamedDownloadProxyPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, wantProxy string
		override        bool
	}{
		{name: "enabled_download_override", override: true, wantProxy: "download"},
		{name: "disabled_override_uses_global", override: false, wantProxy: "global"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type observation struct {
				server, method, requestURI, host, proxyAuth, marker string
				close                                               bool
			}
			var mu sync.Mutex
			var observed []observation
			newEndpoint := func(name string) *httptest.Server {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					observed = append(observed, observation{
						server: name, method: r.Method, requestURI: r.RequestURI, host: r.Host,
						proxyAuth: r.Header.Get("Proxy-Authorization"), marker: r.Header.Get("X-Download-Fixture"), close: r.Close,
					})
					mu.Unlock()
					// These owned proxies answer directly; no request is forwarded.
					w.Header().Set("Content-Type", "text/plain")
					_, _ = io.WriteString(w, name+"-response")
				}))
				server.Config.SetKeepAlivesEnabled(false)
				t.Cleanup(server.Close)
				return server
			}
			origin := newEndpoint("origin")
			globalProxy := newEndpoint("global")
			downloadProxy := newEndpoint("download")

			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN = filepath.Join(t.TempDir(), "factory-proxy.db")
			cfg.System.TempDir = t.TempDir()
			cfg.Scrapers.Proxy = models.ProxyConfig{
				Enabled: true, DefaultProfile: "global",
				Profiles: map[string]models.ProxyProfile{
					"global":   {URL: globalProxy.URL, Username: "global-fixture-user", Password: "global-fixture-password"},
					"download": {URL: downloadProxy.URL, Username: "download-fixture-user", Password: "download-fixture-password"},
				},
			}
			cfg.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: tc.override, Profile: "download"}
			_, err := config.Prepare(cfg)
			require.NoError(t, err)
			original := cfg.Clone()

			db, err := database.New(database.ConfigFromAppConfig(cfg))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			factory, err := workflow.NewFactoryConfigFromRepos(cfg, scraperutil.NewScraperRegistry(), db.Repositories())
			require.NoError(t, err, "real repositories must produce a fully constructed factory")
			require.NotNil(t, factory.Scraper)
			require.NotNil(t, factory.HTTPClient)
			require.Equal(t, original, cfg, "factory construction must not rewrite configured routing")

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			destination := origin.URL + "/media/poster.jpg?fixture=named-proxy"
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, destination, nil)
			require.NoError(t, err)
			req.Header.Set("X-Download-Fixture", "preserved-marker")
			req.Close = true // The client must not retain idle connections past fixture teardown.
			resp, err := factory.HTTPClient.Do(req)
			require.NoError(t, err)
			t.Cleanup(func() { _ = resp.Body.Close() })
			body, readErr := io.ReadAll(resp.Body)
			closeErr := resp.Body.Close()
			require.NoError(t, readErr)
			require.NoError(t, closeErr)
			require.Equal(t, http.StatusOK, resp.StatusCode)
			require.Equal(t, tc.wantProxy+"-response", string(body))
			require.True(t, resp.Request.Context() == ctx, "routing must preserve the caller's request context")
			require.Empty(t, req.Header.Get("Proxy-Authorization"), "proxy credentials must not mutate the caller's headers")
			require.Equal(t, original, cfg, "routing must not rewrite either named profile")

			profile := original.Scrapers.Proxy.Profiles[tc.wantProxy]
			wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(profile.Username+":"+profile.Password))
			mu.Lock()
			got := append([]observation(nil), observed...)
			mu.Unlock()
			require.Equal(t, []observation{{
				server: tc.wantProxy, method: http.MethodGet, requestURI: destination, host: req.URL.Host,
				proxyAuth: wantAuth, marker: "preserved-marker", close: true,
			}}, got, "only the selected proxy may receive the request; origin and the other proxy must remain untouched")
		})
	}
}

// Preserve all real organizer capabilities and delegate every plan before an
// owned staging directory exists. The configured planner becomes unavailable
// once allocation has actually completed, independent of preflight call count.
// Observation is read-only and never follows symlinks or accesses private state.
type stagedApplyPlanFailure struct {
	*organizer.Organizer
	root          string
	failure       error
	stage         string
	failedCommand organizer.OrganizeCmd
	delegated     int
}

func (p *stagedApplyPlanFailure) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	if p.stage == "" {
		var stage string
		err := filepath.WalkDir(p.root, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !strings.HasPrefix(entry.Name(), ".javinizer-apply-") {
				return nil
			}
			rel, err := filepath.Rel(p.root, path)
			if err != nil {
				return err
			}
			if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("stage observation escaped fixture: %s", path)
			}
			info, err := os.Lstat(path)
			if err != nil {
				return err
			}
			if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
				return nil
			}
			stage = path
			return filepath.SkipAll
		})
		if err != nil {
			return nil, fmt.Errorf("observe allocated fixture stage: %w", err)
		}
		if stage != "" {
			p.stage, p.failedCommand = stage, cmd
			return nil, p.failure
		}
	}
	plan, err := p.Organizer.PlanOrganize(ctx, cmd)
	if err == nil {
		p.delegated++
	}
	return plan, err
}

func TestApplyPlannerFailureAfterStageAllocationPreservesSourceAndCanRetry(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("move=%t", move), func(t *testing.T) {
			root := t.TempDir()
			incoming, library := filepath.Join(root, "incoming"), filepath.Join(root, "library")
			require.NoError(t, os.MkdirAll(incoming, 0700))
			require.NoError(t, os.MkdirAll(library, 0700))
			source, foreign := filepath.Join(incoming, "PLAN-001 original.mp4"), filepath.Join(incoming, "unrelated.txt")
			require.NoError(t, os.WriteFile(source, []byte("source primary"), 0600))
			require.NoError(t, os.WriteFile(foreign, []byte("foreign content"), 0600))
			handle, err := os.Open(source)
			require.NoError(t, err)
			original, err := handle.Stat()
			require.NoError(t, err)
			require.NoError(t, handle.Close())
			foreignHandle, err := os.Open(foreign)
			require.NoError(t, err)
			foreignOriginal, err := foreignHandle.Stat()
			require.NoError(t, err)
			require.NoError(t, foreignHandle.Close())
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN = filepath.Join(root, "history.sqlite")
			cfg.System.TempDir = filepath.Join(root, "temp")
			cfg.Output.Template.FolderFormat = "<ID>"
			cfg.Output.Template.FileFormat = "<ID>"
			cfg.Output.Operation.AllowRevert = true
			_, err = config.Prepare(cfg)
			require.NoError(t, err)
			db, err := database.New(database.ConfigFromAppConfig(cfg))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			movie := models.Movie{ContentID: "planner-recovery", ID: "PLAN-001", Title: "Planner recovery", RenderGeneration: 1, RenderDirty: true}
			require.NoError(t, db.Create(&movie).Error)
			repos := db.Repositories()
			registry := scraperutil.NewScraperRegistry()
			t.Cleanup(func() { require.NoError(t, registry.Close()) })
			fc, err := workflow.NewFactoryConfigFromRepos(cfg, registry, repos)
			require.NoError(t, err)
			realPlanner, ok := fc.Organizer.(*organizer.Organizer)
			require.True(t, ok)
			failure := errors.New("configured organizer planning service unavailable")
			planner := &stagedApplyPlanFailure{Organizer: realPlanner, failure: failure, root: root}
			fc.Organizer = planner
			factory, err := workflow.NewWorkflowFactory(fc)
			require.NoError(t, err)
			apply, err := factory.NewWorkflow("planner-failure")
			require.NoError(t, err)
			cmd := workflow.ApplyCmd{Movie: &movie, PersistedMovie: true, PublicationFence: repos.MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: workflow.OrganizeOptions{MoveFiles: move}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
			result, err := apply.Apply(t.Context(), cmd)
			require.ErrorIs(t, err, failure)
			require.NotNil(t, result)
			require.Equal(t, "organize", result.FailedStep)
			require.True(t, result.PrePublication)
			require.Nil(t, result.OrganizeResult)
			require.Empty(t, result.NFOPath)
			require.GreaterOrEqual(t, planner.delegated, 1, "real pre-allocation planning must succeed")
			require.NotEmpty(t, planner.stage, "failure requires an observed allocated stage, not a call count")
			require.NoDirExists(t, planner.stage)
			require.Equal(t, source, planner.failedCommand.Match.Path)
			require.Equal(t, library, planner.failedCommand.DestDir)
			require.Equal(t, move, planner.failedCommand.MoveFiles)
			after, err := os.Stat(source)
			require.NoError(t, err)
			require.True(t, os.SameFile(original, after))
			data, err := os.ReadFile(source)
			require.NoError(t, err)
			require.Equal(t, "source primary", string(data))
			data, err = os.ReadFile(foreign)
			require.NoError(t, err)
			require.Equal(t, "foreign content", string(data))
			foreignAfter, statErr := os.Stat(foreign)
			require.NoError(t, statErr)
			require.True(t, os.SameFile(foreignOriginal, foreignAfter))
			require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
				if walkErr != nil {
					return walkErr
				}
				require.False(t, strings.HasPrefix(entry.Name(), ".javinizer-apply-"), "failed plan must clean its owned staging tree: %s", path)
				if !entry.IsDir() && strings.HasPrefix(path, library+string(filepath.Separator)) {
					t.Errorf("failed plan published a library file: %s", path)
				}
				return nil
			}))
			rows, err := repos.BatchFileOpRepo.FindByBatchJobID(t.Context(), "planner-failure")
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, models.RevertStatusNoOp, rows[0].RevertStatus)
			require.Empty(t, rows[0].NewPath)
			ledger, err := models.ParseGeneratedFiles(rows[0].GeneratedFiles)
			require.NoError(t, err)
			require.False(t, ledger.PublicationPending)
			require.Empty(t, ledger.MoveBack)
			require.Empty(t, ledger.Delete)
			require.Empty(t, ledger.PlannedDeletes)
			require.Empty(t, ledger.Replacements)
			fresh, err := repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
			require.NoError(t, err)
			cmd.Movie = fresh
			retry, err := factory.NewWorkflow("planner-retry")
			require.NoError(t, err)
			published, err := retry.Apply(t.Context(), cmd)
			require.NoError(t, err)
			require.Empty(t, published.FailedStep)
			require.NotNil(t, published.OrganizeResult)
			require.FileExists(t, published.NFOPath)
			data, err = os.ReadFile(published.OrganizeResult.NewPath)
			require.NoError(t, err)
			require.Equal(t, "source primary", string(data))
			winner, err := os.Stat(published.OrganizeResult.NewPath)
			require.NoError(t, err)
			undo, err := history.NewReverter(afero.NewOsFs(), repos.BatchFileOpRepo).RevertBatch(t.Context(), "planner-failure")
			require.NoError(t, err)
			require.Zero(t, undo.Total)
			require.Zero(t, undo.Failed)
			require.Zero(t, undo.Skipped)
			afterUndo, err := os.Stat(published.OrganizeResult.NewPath)
			require.NoError(t, err)
			require.True(t, os.SameFile(winner, afterUndo))
			data, err = os.ReadFile(published.OrganizeResult.NewPath)
			require.NoError(t, err)
			require.Equal(t, "source primary", string(data))
			require.FileExists(t, published.NFOPath)
			retained, err := repos.BatchFileOpRepo.FindByBatchJobID(t.Context(), "planner-failure")
			require.NoError(t, err)
			require.Equal(t, rows, retained)
			if move {
				require.NoFileExists(t, source)
			} else {
				require.FileExists(t, source)
			}
			data, err = os.ReadFile(foreign)
			require.NoError(t, err)
			require.Equal(t, "foreign content", string(data))
		})
	}
}

// This public generator adapter performs the real write before simulating an
// external cleanup of the private staging directory. Only a stage beneath the
// fixture root is eligible; the source/library trees are never removal targets.
type disappearingStageGenerator struct {
	nfo.GeneratorInterface
	fixtureRoot string
	removed     string
	calls       int
}

func (g *disappearingStageGenerator) ResolveAndGenerate(ctx context.Context, movie *models.Movie, dest string, names nfo.NFONameConfig, video string, tags []string) (string, error) {
	path, err := g.GeneratorInterface.ResolveAndGenerate(ctx, movie, dest, names, video, tags)
	if err != nil || path == "" {
		return path, err
	}
	g.calls++
	if g.removed != "" {
		return path, nil
	}
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if !strings.HasPrefix(filepath.Base(dir), ".javinizer-apply-") {
			continue
		}
		rel, relErr := filepath.Rel(g.fixtureRoot, dir)
		if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return "", fmt.Errorf("refuse stage eviction outside fixture: %s", dir)
		}
		stageInfo, stageErr := os.Lstat(dir)
		if stageErr != nil {
			return "", stageErr
		}
		if !stageInfo.IsDir() || stageInfo.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refuse eviction of non-directory or symlink stage: %s", dir)
		}
		if _, statErr := os.Stat(path); statErr != nil {
			return "", statErr
		}
		if removeErr := os.RemoveAll(dir); removeErr != nil {
			return "", removeErr
		}
		g.removed = dir
		return path, nil
	}
	return "", fmt.Errorf("generated NFO has no owned stage ancestor: %s", path)
}

func TestApplyStagingDisappearancePreservesSourceAndAllowsRetry(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("move=%t", move), func(t *testing.T) {
			root := t.TempDir()
			incoming, library := filepath.Join(root, "incoming"), filepath.Join(root, "library")
			require.NoError(t, os.MkdirAll(incoming, 0700))
			require.NoError(t, os.MkdirAll(library, 0700))
			source, foreign := filepath.Join(incoming, "STAGE-001 original.mp4"), filepath.Join(incoming, "unrelated.txt")
			require.NoError(t, os.WriteFile(source, []byte("owned primary bytes"), 0600))
			require.NoError(t, os.WriteFile(foreign, []byte("foreign bytes"), 0600))
			handle, err := os.Open(source)
			require.NoError(t, err)
			originalInfo, err := handle.Stat()
			require.NoError(t, err)
			require.NoError(t, handle.Close())
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN = filepath.Join(root, "history.sqlite")
			cfg.System.TempDir = filepath.Join(root, "temp")
			cfg.Output.Template.FolderFormat = "<ID>"
			cfg.Output.Template.FileFormat = "<ID>"
			cfg.Output.Operation.AllowRevert = true
			_, err = config.Prepare(cfg)
			require.NoError(t, err)
			db, err := database.New(database.ConfigFromAppConfig(cfg))
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			movie := models.Movie{ContentID: "stage-disappearance", ID: "STAGE-001", Title: "Stage disappearance", RenderGeneration: 1, RenderDirty: true}
			require.NoError(t, db.Create(&movie).Error)
			repos := db.Repositories()
			fc, err := workflow.NewFactoryConfigFromRepos(cfg, scraperutil.NewScraperRegistry(), repos)
			require.NoError(t, err)
			gen := &disappearingStageGenerator{GeneratorInterface: fc.NFOGenerator, fixtureRoot: root}
			fc.NFOGenerator = gen
			factory, err := workflow.NewWorkflowFactory(fc)
			require.NoError(t, err)
			apply, err := factory.NewWorkflow("stage-disappearance")
			require.NoError(t, err)
			cmd := workflow.ApplyCmd{Movie: &movie, PersistedMovie: true, PublicationFence: repos.MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: workflow.OrganizeOptions{MoveFiles: move}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
			result, err := apply.Apply(t.Context(), cmd)
			require.Error(t, err)
			require.ErrorIs(t, err, os.ErrNotExist)
			require.NotNil(t, result)
			require.Equal(t, "artifact_publication", result.FailedStep)
			require.Equal(t, 1, gen.calls)
			require.NotEmpty(t, gen.removed)
			require.NoDirExists(t, gen.removed)
			bytes, err := os.ReadFile(source)
			require.NoError(t, err)
			require.Equal(t, "owned primary bytes", string(bytes))
			afterInfo, err := os.Stat(source)
			require.NoError(t, err)
			require.True(t, os.SameFile(originalInfo, afterInfo), "failed publication must restore the admitted source object")
			bytes, err = os.ReadFile(foreign)
			require.NoError(t, err)
			require.Equal(t, "foreign bytes", string(bytes))
			require.NoFileExists(t, filepath.Join(library, movie.ID, movie.ID+".mp4"))
			rows, err := repos.BatchFileOpRepo.FindByBatchJobID(t.Context(), "stage-disappearance")
			require.NoError(t, err)
			require.Len(t, rows, 1)
			// Fully compensated publication is a terminal no-op: retaining target
			// ownership here could let Undo remove a later retry's output.
			require.True(t, result.PrePublication)
			require.Equal(t, models.RevertStatusNoOp, rows[0].RevertStatus)
			require.Empty(t, rows[0].NewPath)
			// NFOPath retains the original snapshot address, not publication
			// ownership; a no-op ledger must never turn it into a delete.
			require.Equal(t, filepath.Join(incoming, movie.ID+".nfo"), rows[0].NFOPath)
			require.NoFileExists(t, rows[0].NFOPath)
			ledger, err := models.ParseGeneratedFiles(rows[0].GeneratedFiles)
			require.NoError(t, err)
			require.False(t, ledger.PublicationPending)
			require.Empty(t, ledger.Delete)
			require.Empty(t, ledger.PlannedDeletes)
			if move {
				require.Len(t, ledger.MoveBack, 1, "durable move intent survives compensation, fenced by terminal NoOp")
				require.Equal(t, source, ledger.MoveBack[0].OriginalPath)
				require.NoFileExists(t, ledger.MoveBack[0].NewPath)
			} else {
				require.Empty(t, ledger.MoveBack)
			}
			require.Empty(t, ledger.Replacements)
			fresh, err := repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID)
			require.NoError(t, err)
			cmd.Movie = fresh
			retryWorkflow, err := factory.NewWorkflow("stage-disappearance-retry")
			require.NoError(t, err)
			retry, err := retryWorkflow.Apply(t.Context(), cmd)
			require.NoError(t, err)
			require.Empty(t, retry.FailedStep)
			require.NotNil(t, retry.OrganizeResult)
			require.FileExists(t, retry.NFOPath)
			bytes, err = os.ReadFile(retry.OrganizeResult.NewPath)
			require.NoError(t, err)
			require.Equal(t, "owned primary bytes", string(bytes))
			require.Equal(t, 2, gen.calls)
			if move {
				require.Equal(t, retry.OrganizeResult.NewPath, ledger.MoveBack[0].NewPath)
			}
			// A terminal no-op must not replay an old move intent against the
			// successful new job, even when it names the exact same destination.
			published, err := os.Stat(retry.OrganizeResult.NewPath)
			require.NoError(t, err)
			undo, err := history.NewReverter(afero.NewOsFs(), repos.BatchFileOpRepo).RevertBatch(t.Context(), "stage-disappearance")
			require.NoError(t, err)
			require.Zero(t, undo.Failed)
			require.Zero(t, undo.Skipped)
			stillPublished, err := os.Stat(retry.OrganizeResult.NewPath)
			require.NoError(t, err)
			require.True(t, os.SameFile(published, stillPublished))
			bytes, err = os.ReadFile(retry.OrganizeResult.NewPath)
			require.NoError(t, err)
			require.Equal(t, "owned primary bytes", string(bytes))
			require.FileExists(t, retry.NFOPath)
			retained, err := repos.BatchFileOpRepo.FindByBatchJobID(t.Context(), "stage-disappearance")
			require.NoError(t, err)
			require.Equal(t, rows, retained, "terminal no-op Undo must not rewrite the original journal")
			if move {
				require.NoFileExists(t, source)
			} else {
				require.FileExists(t, source)
			}
			bytes, err = os.ReadFile(foreign)
			require.NoError(t, err)
			require.Equal(t, "foreign bytes", string(bytes))
		})
	}
}
