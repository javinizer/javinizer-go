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

func g4ExtOk[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func g4ExtRead(t *testing.T, p string) string {
	t.Helper()
	return string(g4ExtOk(os.ReadFile(p)))
}

func TestFactory_NamedDownloadProxyPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		override   bool
	}{{"enabled_download_override", "download", true}, {"disabled_override_uses_global", "global", false}} {
		t.Run(tc.name, func(t *testing.T) {
			type obs struct {
				srv, method, uri, host, auth, marker string
				close                                bool
			}
			var mu sync.Mutex
			var observed []obs
			newEp := func(name string) *httptest.Server {
				s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					observed = append(observed, obs{name, r.Method, r.RequestURI, r.Host, r.Header.Get("Proxy-Authorization"), r.Header.Get("X-Download-Fixture"), r.Close})
					mu.Unlock()
					w.Header().Set("Content-Type", "text/plain")
					_, _ = io.WriteString(w, name+"-response")
				}))
				s.Config.SetKeepAlivesEnabled(false)
				t.Cleanup(s.Close)
				return s
			}
			origin, gProxy, dProxy := newEp("origin"), newEp("global"), newEp("download")
			cfg := config.DefaultConfig(nil, nil)
			cfg.Database.DSN, cfg.System.TempDir = filepath.Join(t.TempDir(), "fp.db"), t.TempDir()
			cfg.Scrapers.Proxy = models.ProxyConfig{
				Enabled: true, DefaultProfile: "global",
				Profiles: map[string]models.ProxyProfile{
					"global":   {URL: gProxy.URL, Username: "g-user", Password: "g-pass"},
					"download": {URL: dProxy.URL, Username: "d-user", Password: "d-pass"},
				},
			}
			cfg.Output.Download.DownloadProxy = models.ProxyConfig{Enabled: tc.override, Profile: "download"}
			g4ExtOk(config.Prepare(cfg))
			orig := cfg.Clone()
			db := g4ExtOk(database.New(database.ConfigFromAppConfig(cfg)))
			t.Cleanup(func() { require.NoError(t, db.Close()) })
			require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
			fc := g4ExtOk(workflow.NewFactoryConfigFromRepos(cfg, scraperutil.NewScraperRegistry(), db.Repositories()))
			require.True(t, fc.Scraper != nil && fc.HTTPClient != nil)
			require.Equal(t, orig, cfg)

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			dest := origin.URL + "/media/poster.jpg?fixture=named-proxy"
			req := g4ExtOk(http.NewRequestWithContext(ctx, http.MethodGet, dest, nil))
			req.Header.Set("X-Download-Fixture", "marker")
			req.Close = true
			resp := g4ExtOk(fc.HTTPClient.Do(req))
			body := string(g4ExtOk(io.ReadAll(resp.Body)))
			require.NoError(t, resp.Body.Close())
			require.True(t, resp.StatusCode == http.StatusOK && body == tc.want+"-response" && resp.Request.Context() == ctx && req.Header.Get("Proxy-Authorization") == "")
			require.Equal(t, orig, cfg)
			p := orig.Scrapers.Proxy.Profiles[tc.want]
			wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(p.Username+":"+p.Password))
			mu.Lock()
			require.Equal(t, []obs{{tc.want, http.MethodGet, dest, req.URL.Host, wantAuth, "marker", true}}, observed)
			mu.Unlock()
		})
	}
}

type g4StagedPlanFailure struct {
	*organizer.Organizer
	root, stage   string
	failure       error
	failedCommand organizer.OrganizeCmd
	delegated     int
}

func (p *g4StagedPlanFailure) PlanOrganize(ctx context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizePlan, error) {
	if p.stage == "" {
		_ = filepath.WalkDir(p.root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() && strings.HasPrefix(entry.Name(), ".javinizer-apply-") {
				p.stage = path
				return filepath.SkipAll
			}
			return err
		})
		if p.stage != "" {
			p.failedCommand = cmd
			return nil, p.failure
		}
	}
	plan, err := p.Organizer.PlanOrganize(ctx, cmd)
	if err == nil {
		p.delegated++
	}
	return plan, err
}

type g4DisappearingStageGen struct {
	nfo.GeneratorInterface
	fixtureRoot, removed string
	calls                int
}

func (g *g4DisappearingStageGen) ResolveAndGenerate(ctx context.Context, mv *models.Movie, dest string, names nfo.NFONameConfig, video string, tags []string) (string, error) {
	path, err := g.GeneratorInterface.ResolveAndGenerate(ctx, mv, dest, names, video, tags)
	if err != nil || path == "" {
		return path, err
	}
	g.calls++
	if g.removed != "" {
		return path, nil
	}
	for dir := filepath.Dir(path); dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if strings.HasPrefix(filepath.Base(dir), ".javinizer-apply-") {
			if err := os.RemoveAll(dir); err != nil {
				return "", err
			}
			g.removed = dir
			return path, nil
		}
	}
	return "", fmt.Errorf("no stage ancestor: %s", path)
}

func TestExternalContract_ApplyRecoveryPreservesSourceAndAllowsRetry(t *testing.T) {
	for _, kind := range []string{"planner-failure", "stage-disappearance"} {
		for _, move := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/move=%t", kind, move), func(t *testing.T) {
				root := t.TempDir()
				incoming, library := filepath.Join(root, "incoming"), filepath.Join(root, "library")
				id := map[string]string{"planner-failure": "PLAN-001", "stage-disappearance": "STAGE-001"}[kind]
				src, foreign := filepath.Join(incoming, id+" original.mp4"), filepath.Join(incoming, "unrelated.txt")
				for _, d := range []string{incoming, library} {
					require.NoError(t, os.MkdirAll(d, 0o700))
				}
				for p, b := range map[string]string{src: "owned primary bytes", foreign: "foreign bytes"} {
					require.NoError(t, os.WriteFile(p, []byte(b), 0o600))
				}
				srcInfo, foreignInfo := g4ExtOk(os.Stat(src)), g4ExtOk(os.Stat(foreign))
				cfg := config.DefaultConfig(nil, nil)
				cfg.Database.DSN, cfg.System.TempDir = filepath.Join(root, "h.sqlite"), filepath.Join(root, "temp")
				cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat, cfg.Output.Operation.AllowRevert = "<ID>", "<ID>", true
				g4ExtOk(config.Prepare(cfg))
				db := g4ExtOk(database.New(database.ConfigFromAppConfig(cfg)))
				t.Cleanup(func() { require.NoError(t, db.Close()) })
				require.NoError(t, db.RunMigrationsOnStartup(t.Context()))
				movie := models.Movie{ContentID: kind, ID: id, Title: kind, RenderGeneration: 1, RenderDirty: true}
				require.NoError(t, db.Create(&movie).Error)
				repos, reg := db.Repositories(), scraperutil.NewScraperRegistry()
				t.Cleanup(func() { require.NoError(t, reg.Close()) })
				fc := g4ExtOk(workflow.NewFactoryConfigFromRepos(cfg, reg, repos))
				cmd := workflow.ApplyCmd{Movie: &movie, PersistedMovie: true, PublicationFence: repos.MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: movie.ID}, DestPath: library, Organize: workflow.OrganizeOptions{MoveFiles: move}, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
				var planner *g4StagedPlanFailure
				var gen *g4DisappearingStageGen
				failure := errors.New("planner unavailable")
				if kind == "planner-failure" {
					planner = &g4StagedPlanFailure{Organizer: fc.Organizer.(*organizer.Organizer), failure: failure, root: root}
					fc.Organizer = planner
				} else {
					gen = &g4DisappearingStageGen{GeneratorInterface: fc.NFOGenerator, fixtureRoot: root}
					fc.NFOGenerator = gen
				}
				factory := g4ExtOk(workflow.NewWorkflowFactory(fc))
				res, err := g4ExtOk(factory.NewWorkflow(kind)).Apply(t.Context(), cmd)
				require.True(t, err != nil && res != nil && res.PrePublication)
				if kind == "planner-failure" {
					require.True(t, errors.Is(err, failure) && res.FailedStep == "organize" && res.OrganizeResult == nil && res.NFOPath == "" && planner.delegated >= 1 && planner.stage != "" && planner.failedCommand.Match.Path == src && planner.failedCommand.DestDir == library && planner.failedCommand.MoveFiles == move)
					require.NoDirExists(t, planner.stage)
				} else {
					require.True(t, errors.Is(err, os.ErrNotExist) && res.FailedStep == "artifact_publication" && gen.calls == 1 && gen.removed != "")
					require.NoDirExists(t, gen.removed)
				}
				require.True(t, os.SameFile(srcInfo, g4ExtOk(os.Stat(src))) && os.SameFile(foreignInfo, g4ExtOk(os.Stat(foreign))) && g4ExtRead(t, src) == "owned primary bytes" && g4ExtRead(t, foreign) == "foreign bytes")
				require.NoError(t, filepath.WalkDir(root, func(p string, e fs.DirEntry, we error) error {
					require.True(t, we == nil && !strings.HasPrefix(e.Name(), ".javinizer-apply-") && (e.IsDir() || !strings.HasPrefix(p, library+string(filepath.Separator))))
					return nil
				}))
				rows := g4ExtOk(repos.BatchFileOpRepo.FindByBatchJobID(t.Context(), kind))
				ledger := g4ExtOk(models.ParseGeneratedFiles(rows[0].GeneratedFiles))
				require.True(t, len(rows) == 1 && rows[0].RevertStatus == models.RevertStatusNoOp && rows[0].NewPath == "" && !ledger.PublicationPending && len(ledger.Delete)+len(ledger.PlannedDeletes)+len(ledger.Replacements) == 0)
				if kind == "stage-disappearance" && move {
					require.True(t, len(ledger.MoveBack) == 1 && ledger.MoveBack[0].OriginalPath == src)
					require.NoFileExists(t, ledger.MoveBack[0].NewPath)
				} else {
					require.Empty(t, ledger.MoveBack)
				}
				cmd.Movie = g4ExtOk(repos.MovieRepo.FindByContentID(t.Context(), movie.ContentID))
				pub := g4ExtOk(g4ExtOk(factory.NewWorkflow(kind+"-retry")).Apply(t.Context(), cmd))
				require.True(t, pub.FailedStep == "" && pub.OrganizeResult != nil && g4ExtRead(t, pub.OrganizeResult.NewPath) == "owned primary bytes" && (gen == nil || gen.calls == 2))
				require.FileExists(t, pub.NFOPath)
				winner := g4ExtOk(os.Stat(pub.OrganizeResult.NewPath))
				undo := g4ExtOk(history.NewReverter(afero.NewOsFs(), repos.BatchFileOpRepo).RevertBatch(t.Context(), kind))
				require.True(t, undo.Total+undo.Failed+undo.Skipped == 0 && os.SameFile(winner, g4ExtOk(os.Stat(pub.OrganizeResult.NewPath))) && g4ExtRead(t, foreign) == "foreign bytes")
				require.Equal(t, rows, g4ExtOk(repos.BatchFileOpRepo.FindByBatchJobID(t.Context(), kind)))
				if move {
					require.NoFileExists(t, src)
				} else {
					require.FileExists(t, src)
				}
			})
		}
	}
}
