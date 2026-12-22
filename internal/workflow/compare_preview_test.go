package workflow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/template"
)

func writeTestNFO(t *testing.T, fs afero.Fs, path string, movie *models.Movie) {
	t.Helper()
	wfWrite(t, fs, path, "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n  <id>"+movie.ID+"</id>\n  <title>"+movie.Title+"</title>\n</movie>")
}

type mockScraperInterface struct {
	result *scrape.ScrapeResult
	err    error
}

func (m *mockScraperInterface) Scrape(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	return m.result, m.err
}

func TestCompareDifferencesAndHelpers(t *testing.T) {
	fields := func(diffs []FieldDifference) map[string]FieldDifference {
		m := make(map[string]FieldDifference, len(diffs))
		for _, d := range diffs {
			m[d.Field] = d
		}
		return m
	}
	n := &models.Movie{ID: "T-1", Title: "Old", Maker: "OM", Label: "OL", Series: "OS", Description: "ND", Poster: models.PosterState{CoverURL: "oc", PosterURL: "op"}, TrailerURL: "ot", Actresses: []models.Actress{{FirstName: "A1"}}, Genres: []models.Genre{{Name: "G1"}}}
	s := &models.Movie{ID: "T-1", Title: "New", Maker: "NM", Label: "NL", Series: "NS", Description: "SD", Poster: models.PosterState{CoverURL: "nc", PosterURL: "np"}, TrailerURL: "nt", Actresses: []models.Actress{{FirstName: "B1"}, {FirstName: "B2"}}, Genres: []models.Genre{{Name: "H1"}, {Name: "H2"}}}
	m := &models.Movie{ID: "T-1", Title: "Mrg", Maker: "MM", Label: "ML", Series: "MS", Description: "SD", Poster: models.PosterState{CoverURL: "mc", PosterURL: "mp"}, TrailerURL: "mt", Actresses: []models.Actress{{FirstName: "A1"}, {FirstName: "B1"}}, Genres: []models.Genre{{Name: "G1"}, {Name: "H1"}}}
	got := fields(identifyDifferences(n, s, m))
	for _, f := range []string{"title", "maker", "label", "series", "description", "cover_url", "poster_url", "trailer_url", "actresses", "genres"} {
		assert.Contains(t, got, f)
	}
	assert.True(t, got["title"].NFOValue == "Old" && got["title"].ScrapedValue == "New" && got["title"].MergedValue == "Mrg")

	d1, d2 := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC), time.Date(2024, 6, 20, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		a, b *time.Time
		w    bool
	}{{nil, nil, false}, {&d1, &d1, false}, {&d1, &d2, true}, {nil, &d1, true}, {&d1, nil, true}} {
		_, ok := fields(identifyDifferences(&models.Movie{ReleaseDate: tc.a}, &models.Movie{ReleaseDate: tc.b}, &models.Movie{ReleaseDate: tc.a}))["release_date"]
		assert.Equal(t, tc.w, ok)
	}
	for _, tc := range []struct {
		a, b float64
		w    bool
	}{{0, 0, false}, {7.5, 7.5, false}, {7.5, 8.0, true}, {0, 8.0, true}} {
		_, ok := fields(identifyDifferences(&models.Movie{RatingScore: tc.a}, &models.Movie{RatingScore: tc.b}, &models.Movie{RatingScore: tc.b}))["rating"]
		assert.Equal(t, tc.w, ok)
	}
	a := []models.Actress{{FirstName: "Ami", LastName: "Tanaka"}, {FirstName: "Yui", LastName: "Hatano"}}
	assert.True(t, actressSlicesEqual(a, []models.Actress{{FirstName: "Ami", LastName: "Tanaka"}, {FirstName: "Yui", LastName: "Hatano"}}))
	assert.False(t, actressSlicesEqual(a, []models.Actress{{FirstName: "Ami", LastName: "Tanaka"}, {FirstName: "Sora", LastName: "Aoi"}}))
	assert.True(t, actressSlicesEqual([]models.Actress{{DMMID: 1}, {DMMID: 1}}, []models.Actress{{DMMID: 1}, {DMMID: 1}}))
	assert.False(t, genreSlicesEqual([]models.Genre{{Name: "X"}, {Name: "Y"}}, []models.Genre{{Name: "X"}, {Name: "X"}}))
	for _, tc := range []struct {
		in []models.Actress
		w  string
	}{
		{nil, "0 actresses"}, {[]models.Actress{{JapaneseName: "田中麻美"}}, "1 actresses: 田中麻美"},
		{[]models.Actress{{JapaneseName: "田中麻美"}, {JapaneseName: "佐藤花子"}}, "2 actresses: 田中麻美, 佐藤花子"},
		{[]models.Actress{{JapaneseName: "A"}, {JapaneseName: "B"}, {JapaneseName: "C"}, {JapaneseName: "D"}}, "4 actresses: A, B, C, ..."},
	} {
		assert.Equal(t, tc.w, formatActressList(tc.in))
	}
	for _, tc := range []struct {
		k models.ScraperErrorKind
		w error
	}{{models.ScraperErrorKindUnavailable, ErrScrapeUnavailable}, {models.ScraperErrorKindNotFound, ErrScrapeNoResult}} {
		_, err := newCompareOrchestrator(afero.NewMemMapFs(), &mockScraperInterface{result: &scrape.ScrapeResult{Status: scrape.StatusFailed, FailureKind: tc.k}}, nil).Execute(context.Background(), CompareCmd{MovieID: "T-1", NFOPath: "/s/missing.nfo"})
		require.ErrorIs(t, err, tc.w)
	}
}

type g4ReaddirFile struct {
	afero.File
	afterReadDir func()
}

func (f *g4ReaddirFile) Readdir(c int) ([]os.FileInfo, error) {
	e, err := f.File.Readdir(c)
	if f.afterReadDir != nil {
		f.afterReadDir()
	}
	return e, err
}

type g4PreviewCancelProbe struct {
	fs                      afero.Fs
	postCancel              []string
	beforeLstat, beforeOpen func(string) error
	afterReadDir            func()
}

func g4NewPreviewCancelProbe(base afero.Fs, ctx context.Context) *g4PreviewCancelProbe {
	p := &g4PreviewCancelProbe{}
	obs := func(op, path string) {
		if ctx.Err() != nil {
			p.postCancel = append(p.postCancel, op+":"+path)
		}
	}
	p.fs = &hookLstaterFS{
		hookFS: hookFS{
			Fs: base, onStat: func(path string) (os.FileInfo, error) { obs("stat", path); return base.Stat(path) },
			onOpen: func(path string) (afero.File, error) {
				obs("open", path)
				if p.beforeOpen != nil {
					if err := p.beforeOpen(path); err != nil {
						return nil, err
					}
				}
				f, err := base.Open(path)
				if err != nil {
					return nil, err
				}
				return &g4ReaddirFile{File: f, afterReadDir: p.afterReadDir}, nil
			},
		},
		onLstat: func(path string) (os.FileInfo, bool, error) {
			obs("lstat", path)
			if p.beforeLstat != nil {
				if err := p.beforeLstat(path); err != nil {
					return nil, true, err
				}
			}
			return base.(afero.Lstater).LstatIfPossible(path)
		},
	}
	return p
}

type g4PreviewCancelStrategy struct {
	organizer.OperationStrategy
	ctx                                         context.Context
	cancel                                      context.CancelFunc
	cancelAt, calls, postCancelCalls, execCalls int
	inPlan                                      bool
}

func (s *g4PreviewCancelStrategy) Plan(m models.FileMatchInfo, mv *models.Movie, d string, f bool) (*organizer.OrganizePlan, error) {
	s.calls++
	if s.ctx.Err() != nil {
		s.postCancelCalls++
	}
	s.inPlan = true
	plan, err := s.OperationStrategy.Plan(m, mv, d, f)
	s.inPlan = false
	if s.calls == s.cancelAt {
		s.cancel()
	}
	return plan, err
}
func (s *g4PreviewCancelStrategy) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	s.execCalls++
	return nil, errors.New("no exec")
}

type g4LoopCancelCtx struct {
	context.Context
	cancel context.CancelFunc
	obs    int
}

func (c *g4LoopCancelCtx) Done() <-chan struct{} {
	c.obs++
	if c.obs == 2 {
		c.cancel()
	}
	return c.Context.Done()
}

type g4CallbackStrategy struct {
	plan       func(models.FileMatchInfo, *models.Movie, string, bool) (*organizer.OrganizePlan, error)
	executions int
}

func (s *g4CallbackStrategy) Plan(m models.FileMatchInfo, mv *models.Movie, d string, f bool) (*organizer.OrganizePlan, error) {
	return s.plan(m, mv, d, f)
}
func (s *g4CallbackStrategy) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	s.executions++
	return nil, errors.New("no exec")
}

func TestPreviewCancellationBoundaries(t *testing.T) {
	phases := []string{"active", "nil-context", "before-preview", "resolver", "first-plan", "collision-plan", "before-collision-loop", "next-collision", "last-missing-source", "source-stat", "primary-inspection", "primary-inspection-error", "multipart-directory", "multipart-read-error", "multipart-read", "multipart-sibling"}
	for _, mode := range []operationmode.OperationMode{operationmode.OperationModeOrganize, operationmode.OperationModeInPlace, operationmode.OperationModeInPlaceNoRenameFolder} {
		for _, phase := range phases {
			t.Run(string(mode)+"/"+phase, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				base, root := afero.NewOsFs(), t.TempDir()
				probe := g4NewPreviewCancelProbe(base, ctx)
				files, originals := make([]models.FileMatchInfo, 3), map[string]string{}
				for i := range files {
					dir := filepath.Join(root, fmt.Sprintf("in-%d", i))
					for _, n := range []string{"RAW-001.mp4", "RAW-001-cd2.mp4"} {
						p := filepath.Join(dir, n)
						originals[p] = "vid " + n
						wfWrite(t, base, p, originals[p])
					}
					files[i] = models.FileMatchInfo{Path: filepath.Join(dir, "RAW-001.mp4"), Name: "RAW-001.mp4", Extension: ".mp4", MovieID: "TEST-001"}
				}
				strat := &g4PreviewCancelStrategy{OperationStrategy: organizer.ResolveStrategy(probe.fs, &organizer.Config{OperationMode: mode, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, nil), ctx: ctx, cancel: cancel}
				tgtOf := func(n string) string {
					if mode == operationmode.OperationModeOrganize {
						return filepath.Join(root, "output", "TEST-001", n)
					}
					return filepath.Join(filepath.Dir(files[0].Path), n)
				}
				lstatHook := func(at int, match string, needHit int, retErr error) {
					seen := 0
					probe.beforeLstat = func(p string) error {
						if !strat.inPlan && strat.calls == at && p == match {
							seen++
							if seen == needHit {
								cancel()
								return retErr
							}
						}
						return nil
					}
				}
				wantCalls := 4
				switch phase {
				case "before-preview", "resolver":
					wantCalls = 0
					if phase == "before-preview" {
						cancel()
					}
				case "first-plan":
					strat.cancelAt, wantCalls = 1, 1
				case "collision-plan":
					strat.cancelAt = 4
				case "before-collision-loop":
					wantCalls = 3
				case "next-collision", "last-missing-source", "source-stat":
					wantCalls = map[string]int{"next-collision": 3, "source-stat": 3, "last-missing-source": 5}[phase]
					lstatHook(wantCalls, files[map[string]int{"last-missing-source": 2}[phase]].Path, 1, map[string]error{"next-collision": os.ErrNotExist, "last-missing-source": os.ErrNotExist}[phase])
				case "primary-inspection", "primary-inspection-error":
					lstatHook(4, tgtOf("TEST-001.mp4"), 1, map[string]error{"primary-inspection": os.ErrNotExist, "primary-inspection-error": os.ErrPermission}[phase])
				case "multipart-directory", "multipart-read-error":
					ret := map[string]error{"multipart-directory": os.ErrNotExist, "multipart-read-error": os.ErrPermission}[phase]
					probe.beforeOpen = func(p string) error {
						if !strat.inPlan && strat.calls == 4 && p == filepath.Dir(files[0].Path) {
							cancel()
							return ret
						}
						return nil
					}
				case "multipart-read":
					probe.afterReadDir = cancel
				case "multipart-sibling":
					lstatHook(4, tgtOf("TEST-001-cd2.mp4"), 2, os.ErrNotExist)
				case "active", "nil-context":
					wantCalls = 6
				}
				resCalls := 0
				wf := &Workflow{preview: newPreviewOrchestrator(probe.fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
					resCalls++
					if phase == "resolver" {
						cancel()
					}
					return strat
				}}, nfo.NFONameConfig{}, nil, nil)}
				var pCtx context.Context = ctx
				if phase == "before-collision-loop" {
					pCtx = &g4LoopCancelCtx{Context: ctx, cancel: cancel}
				} else if phase == "nil-context" {
					pCtx = nil
				}
				dest := filepath.Join(root, "output")
				res, err := wf.Preview(pCtx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: files, Destination: dest, OperationMode: mode, SkipNFO: true, SkipDownload: true})
				switch phase {
				case "before-preview":
					require.True(t, errors.Is(err, context.Canceled) && res == nil && resCalls == 0)
				case "active", "nil-context":
					require.True(t, err == nil && len(res.VideoFiles) == 3 && len(res.VideoCollisions) == 3)
					for _, col := range res.VideoCollisions {
						require.Equal(t, "new", col.Kind)
					}
				default:
					require.True(t, errors.Is(ctx.Err(), context.Canceled) && err == nil && assert.Equal(t, &PreviewResult{OperationMode: mode}, res))
				}
				require.True(t, strat.calls == wantCalls && strat.postCancelCalls == 0 && strat.execCalls == 0 && len(probe.postCancel) == 0)
				for p, w := range originals {
					require.Equal(t, w, wfRead(t, base, p))
				}
				wfNoExist(t, base, dest)
			})
		}
	}

	for _, phase := range []string{"before-inspection", "directory-read", "between-siblings", "last-sibling"} {
		ctx, cancel := context.WithCancel(t.Context())
		base, root := afero.NewOsFs(), t.TempDir()
		src, tgt := filepath.Join(root, "RAW-001.mp4"), filepath.Join(root, "output", "TEST-001.mp4")
		g4WriteAll(t, base, map[string]string{src: "v", filepath.Join(root, "RAW-001-cd2.mp4"): "v", filepath.Join(root, "RAW-001-cd3.mp4"): "v"})
		probe := g4NewPreviewCancelProbe(base, ctx)
		switch phase {
		case "before-inspection":
			cancel()
		case "directory-read":
			probe.afterReadDir = cancel
		case "between-siblings", "last-sibling":
			n := "TEST-001-cd2.mp4"
			if phase == "last-sibling" {
				require.NoError(t, base.Remove(src))
				n = "TEST-001-cd3.mp4"
			}
			d, seen := filepath.Join(filepath.Dir(tgt), n), 0
			probe.beforeLstat = func(p string) error {
				if p == d {
					seen++
					if seen == 2 {
						cancel()
						return os.ErrNotExist
					}
				}
				return nil
			}
		}
		cols, err := inspectMultipartVideoCollisions(ctx, probe.fs, src, tgt, "cb", nil)
		cancel()
		require.True(t, errors.Is(err, context.Canceled) && cols == nil && len(probe.postCancel) == 0)
	}

	for _, cancelInsp := range []bool{false, true} {
		ctx, cancel := context.WithCancel(t.Context())
		base, root := afero.NewOsFs(), t.TempDir()
		src, dest, ctr := filepath.Join(root, "RAW-001.mp4"), filepath.Join(root, "output"), filepath.Join(root, "output", "TEST-001")
		g4WriteAll(t, base, map[string]string{src: "src", ctr: "blk"})
		probe, mode := g4NewPreviewCancelProbe(base, ctx), operationmode.OperationModeOrganize
		strat := &g4PreviewCancelStrategy{OperationStrategy: organizer.ResolveStrategy(probe.fs, &organizer.Config{OperationMode: mode, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, nil), ctx: ctx, cancel: cancel}
		probe.beforeLstat = func(p string) error {
			if cancelInsp && strat.calls == 2 && !strat.inPlan && p == ctr {
				cancel()
			}
			return nil
		}
		res, err := (&Workflow{preview: newPreviewOrchestrator(probe.fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strat }}, nfo.NFONameConfig{}, nil, nil)}).Preview(ctx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: []models.FileMatchInfo{{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: "TEST-001"}}, Destination: dest, OperationMode: mode, SkipNFO: true, SkipDownload: true})
		cancel()
		require.True(t, err == nil && strat.calls == 2 && strat.execCalls == 0 && len(probe.postCancel) == 0 && ((cancelInsp && assert.Equal(t, &PreviewResult{OperationMode: mode}, res)) || (!cancelInsp && len(res.VideoCollisions) == 1 && res.VideoCollisions[0].Kind == "directory" && res.VideoCollisions[0].Destination == ctr)))
	}

	for _, tc := range []struct {
		inRes        bool
		files, calls int
	}{{true, 1, 0}, {false, 2, 1}, {false, 1, 1}} {
		ctx, cancel := context.WithCancel(t.Context())
		calls := 0
		strat := &g4CallbackStrategy{plan: func(m models.FileMatchInfo, _ *models.Movie, _ string, _ bool) (*organizer.OrganizePlan, error) {
			calls++
			cancel()
			return &organizer.OrganizePlan{SourcePath: m.Path, TargetPath: "/output/TEST-001.mp4", TargetDir: "/output", TargetFile: "TEST-001.mp4"}, nil
		}}
		fs := wfMemFS(t, map[string]string{"/synthetic/first.mp4": "fix"})
		orch := newPreviewOrchestrator(fs, nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
			if tc.inRes {
				cancel()
			}
			return strat
		}}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil)
		files := []models.FileMatchInfo{{Path: "/synthetic/first.mp4"}, {Path: "/synthetic/second.mp4"}}
		got := g4Ok(orch.Execute(ctx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: files[:tc.files], OperationMode: operationmode.OperationModeMetadataArtwork}))
		cancel()
		require.True(t, calls == tc.calls && strat.executions == 0 && assert.Equal(t, &PreviewResult{OperationMode: operationmode.OperationModeMetadataArtwork}, got) && wfRead(t, fs, "/synthetic/first.mp4") == "fix")
	}
}

func TestPreviewPlanningFallbackSyntheticAndForceRename(t *testing.T) {
	const src, dst, tgt = `\\source-server\share\original.mp4`, `\\target-server\library`, `\\target-server\library\FALLBACK-001\FALLBACK-001.mp4`
	calls := 0
	strat := &g4CallbackStrategy{plan: func(m models.FileMatchInfo, mv *models.Movie, d string, f bool) (*organizer.OrganizePlan, error) {
		calls++
		require.True(t, m.Path == "//source-server/share/original.mp4" && d == "//target-server/library" && mv.ID == "FALLBACK-001" && !f)
		if calls == 1 {
			return nil, errors.New("transient")
		}
		return &organizer.OrganizePlan{SourcePath: m.Path, TargetDir: d + "/FALLBACK-001", TargetPath: d + "/FALLBACK-001/FALLBACK-001.mp4", TargetFile: "FALLBACK-001.mp4", FolderName: "FALLBACK-001", BaseFileName: "FALLBACK-001"}, nil
	}}
	got := g4Ok(newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strat }}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil).Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "FALLBACK-001"}, FileResults: []models.FileMatchInfo{{Path: src, Name: "original.mp4", Extension: ".mp4"}}, Destination: dst, OperationMode: operationmode.OperationModeOrganize, SkipDownload: true}))
	require.True(t, calls == 2 && strat.executions == 0 && got.FullPath == tgt && got.NFOPath == `\\target-server\library\FALLBACK-001\movie.nfo`)

	for _, fail := range []bool{false, true} {
		c := 0
		st := &g4CallbackStrategy{plan: func(_ models.FileMatchInfo, _ *models.Movie, d string, _ bool) (*organizer.OrganizePlan, error) {
			c++
			if fail {
				return nil, errors.New("cannot plan")
			}
			return &organizer.OrganizePlan{TargetDir: d, TargetPath: d + "/SYNTH-001.mp4", TargetFile: "SYNTH-001.mp4", BaseFileName: "SYNTH-001"}, nil
		}}
		g := g4Ok(newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return st }}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil).Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "SYNTH-001"}, Destination: "/output", OperationMode: operationmode.OperationModeOrganize, SkipDownload: true}))
		require.True(t, c == 1 && st.executions == 0 && ((fail && assert.Equal(t, &PreviewResult{OperationMode: operationmode.OperationModeOrganize}, g)) || (!fail && g.FullPath == "/output/SYNTH-001.mp4" && g.NFOPath == filepath.Join("/output", "movie.nfo"))))
	}

	for _, forceRename := range []bool{false, true} {
		forced, normal := 0, 0
		st := &mockStrategyPlan{plan: &organizer.OrganizePlan{TargetDir: "/s/ABC-123", TargetPath: "/s/ABC-123/ABC-123.mp4", FolderName: "ABC-123", BaseFileName: "ABC-123"}}
		g4Ok(newPreviewOrchestrator(afero.NewMemMapFs(), &mockMatcherForPreview{}, PreviewConfig{
			PathCfg:                     PreviewPathConfig{MediaFormatConfig: organizer.MediaFormatConfig{PosterFormat: ".jpg", FanartFormat: ".jpg"}},
			ResolveStrategy:             func(operationmode.OperationMode) organizer.OperationStrategy { normal++; return st },
			ResolveForcedRenameStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { forced++; return st },
			OpMode:                      operationmode.OperationModeInPlace,
		}, nfo.NFONameConfig{}, template.NewEngine(), nil).Execute(context.Background(), PreviewCmd{Movie: &models.Movie{ID: "ABC-123"}, FileResults: []models.FileMatchInfo{{Path: "/s/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"}}, OperationMode: operationmode.OperationModeInPlace, ForceRenameFile: forceRename}))
		assert.True(t, (forced > 0) == forceRename && (normal > 0) == !forceRename)
	}

	var nilF *WorkflowFactory
	assert.Empty(t, nilF.RenderDisplayTitle(context.Background(), &models.Movie{ID: "T-1", Title: "Hello"}))
	assert.Equal(t, "[T-1] Hello", (&WorkflowFactory{fc: workflowFactoryConfig{ApplyCfg: ApplyConfig{DisplayTitle: "[<ID>] <TITLE>"}, TemplateEngine: template.NewEngine()}}).RenderDisplayTitle(context.Background(), &models.Movie{ID: "T-1", Title: "Hello"}))
}

type g4RenderPolicyEngine struct {
	template.EngineInterface
	contexts    []*template.Context
	execContext context.Context
	err         error
}

func (e *g4RenderPolicyEngine) Execute(format string, ctx *template.Context) (string, error) {
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.Execute(format, ctx)
}
func (e *g4RenderPolicyEngine) ExecuteWithContext(ec context.Context, format string, ctx *template.Context) (string, error) {
	e.execContext = ec
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.ExecuteWithContext(ec, format, ctx)
}

func TestTemplateRenderOptionsCallers(t *testing.T) {
	first := models.Actress{ID: 1, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", Verified: true}
	second := models.Actress{ID: 2, FirstName: "Ai", LastName: "Uehara", JapaneseName: "上原亜衣", Verified: true}
	legacy := &models.Movie{ID: "POLICY-001", Title: "Scraped title", OriginalTitle: "Scraped original", Actresses: []models.Actress{first, second}}
	credited := legacy.Clone()
	credited.Credits = []models.MovieCredit{
		{ActressID: first.ID, Actress: &first, CreditedName: "Stage Name"},
		{ActressID: second.ID, Actress: &second, UserOverride: true, OverrideName: "Pinned Name"},
		{Actress: &models.Actress{FirstName: "Hidden", Verified: true}, CreditedName: "Hidden", Suppressed: true},
	}
	forced := credited.Clone()
	forced.Credits[0].DisplayForceCanonical = true
	suppressed := legacy.Clone()
	suppressed.Credits = []models.MovieCredit{{Actress: &first, Suppressed: true}}
	last, fOrd := []string{"Hatano Yui", "Uehara Ai"}, []string{"Yui Hatano", "Ai Uehara"}
	cases := []struct {
		movie        *models.Movie
		cfg          nfo.NFONameConfig
		want         string
		dList, mList []string
	}{
		{legacy, nfo.NFONameConfig{}, "Hatano Yui, Uehara Ai", last, last},
		{legacy, nfo.NFONameConfig{FirstNameOrder: true, ActressDelimiter: " + "}, "Yui Hatano + Ai Uehara", last, fOrd},
		{legacy, nfo.NFONameConfig{FirstNameOrder: true, ActressLanguageJA: true, ActressDelimiter: " + "}, "波多野結衣 + 上原亜衣", last, fOrd},
		{legacy, nfo.NFONameConfig{GroupActress: true}, "@Group", last, last},
		{legacy, nfo.NFONameConfig{GroupActress: true, GroupActressMin: 3, GroupActressName: "Cast"}, "Hatano Yui, Uehara Ai", last, last},
		{legacy, nfo.NFONameConfig{GroupActress: true, GroupActressMin: 2, GroupActressName: "Cast"}, "Cast", last, last},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing"}, "", nil, nil},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing", UnknownActressMode: models.UnknownActressModeSkip}, "", nil, nil},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, UnknownActressMode: models.UnknownActressModeFallback}, "@Unknown", nil, nil},
		{&models.Movie{ID: "E-1"}, nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing", UnknownActressMode: models.UnknownActressModeFallback}, "Missing", nil, nil},
		{credited, nfo.NFONameConfig{FirstNameOrder: true}, "Yui Hatano, Pinned Name", []string{"Hatano Yui", "Pinned Name"}, []string{"Yui Hatano", "Pinned Name"}},
		{credited, nfo.NFONameConfig{ActressLanguageJA: true, UseCreditedName: true}, "Stage Name, Pinned Name", []string{"Stage Name", "Pinned Name"}, []string{"Stage Name", "Pinned Name"}},
		{forced, nfo.NFONameConfig{FirstNameOrder: true, UseCreditedName: true}, "Yui Hatano, Pinned Name", []string{"Hatano Yui", "Pinned Name"}, []string{"Yui Hatano", "Pinned Name"}},
		{suppressed, nfo.NFONameConfig{UseCreditedName: true}, "", nil, nil},
	}
	assertPol := func(cfg nfo.NFONameConfig, c *template.Context) {
		require.Equal(t, []any{cfg.FirstNameOrder, cfg.ActressLanguageJA, cfg.ActressDelimiter, cfg.GroupActress, cfg.GroupActressMin, cfg.GroupActressName, cfg.GroupUnknownActressName, cfg.UnknownActressMode},
			[]any{c.FirstNameOrder, c.ActressLanguageJa, c.ActressDelimiter, c.GroupActress, c.GroupActressMin, c.GroupActressName, c.GroupUnknownActressName, c.UnknownActressMode})
	}
	for _, tc := range cases {
		mv := tc.movie.Clone()
		eng := &g4RenderPolicyEngine{EngineInterface: template.NewEngine()}
		ec, cancel := context.WithCancel(context.Background())
		ApplyDisplayTitleFromSource(ec, mv, &models.Movie{ID: "IGN", Title: "Src", OriginalTitle: "Orig", Actresses: []models.Actress{{FirstName: "Ign"}}}, "<ID>--<TITLE>--<ORIGINALTITLE>--<ACTORS>", eng, tc.cfg)
		cancel()
		require.True(t, mv.DisplayTitle == mv.ID+"--Src--Orig--"+tc.want && eng.execContext == ec && len(eng.contexts) == 1 && assert.Equal(t, tc.dList, eng.contexts[0].Actresses))
		assertPol(tc.cfg, eng.contexts[0])

		mv2 := tc.movie.Clone()
		mv2.TrailerURL, mv2.Screenshots = "https://example.invalid/t.mp4", []string{"https://example.invalid/s.jpg"}
		eng2 := &g4RenderPolicyEngine{EngineInterface: template.NewEngine()}
		p := newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{
			PathCfg: PreviewPathConfig{MediaFormatConfig: organizer.MediaFormatConfig{
				PosterFormat: "p-<ACTORS>-<PART:02><PARTSUFFIX>.jpg", FanartFormat: "f-<ACTORS>-<PART:02><PARTSUFFIX>.jpg", TrailerFormat: "t-<ACTORS>.mp4", ScreenshotFormat: "s-<ACTORS>-<INDEX:02>.jpg", ScreenshotFolder: "shots",
				GroupActress: tc.cfg.GroupActress, GroupActressMin: tc.cfg.GroupActressMin, GroupActressName: tc.cfg.GroupActressName, GroupUnknownActressName: tc.cfg.GroupUnknownActressName, UnknownActressMode: tc.cfg.UnknownActressMode, FirstNameOrder: tc.cfg.FirstNameOrder, ActressLanguageJA: tc.cfg.ActressLanguageJA, ActressDelimiter: tc.cfg.ActressDelimiter,
			}}, UseCreditedName: tc.cfg.UseCreditedName, Downloads: downloadToggles{Poster: true, Cover: true, Trailer: true, Extrafanart: true},
		}, nfo.NFONameConfig{FirstNameOrder: !tc.cfg.FirstNameOrder, ActressLanguageJA: !tc.cfg.ActressLanguageJA, UseCreditedName: !tc.cfg.UseCreditedName, GroupActress: !tc.cfg.GroupActress}, eng2, nil).(*previewOrchImpl)
		paths := p.resolveMediaPaths(mv2, []models.FileMatchInfo{{Path: "/s/part-B.mp4", IsMultiPart: true, PartNumber: 2, PartSuffix: "-B"}}, &organizer.OrganizePlan{}, organizer.EncodedPaths{TargetDir: "/lib"}, nil, operationmode.OperationModeOrganize, true, false)
		require.True(t, paths.PosterPath == filepath.Join("/lib", "p-"+tc.want+"-02-B.jpg") && paths.FanartPath == filepath.Join("/lib", "f-"+tc.want+"-02-B.jpg") && paths.TrailerPath == filepath.Join("/lib", "t-"+tc.want+".mp4") && paths.ExtrafanartPath == filepath.Join("/lib", "shots") && assert.Equal(t, []string{"s-" + tc.want + "-01.jpg"}, paths.Screenshots) && len(eng2.contexts) == 4)
		for _, c := range eng2.contexts {
			assertPol(tc.cfg, c)
			require.Equal(t, tc.mList, c.Actresses)
		}
		require.True(t, eng2.contexts[0].IsMultiPart && eng2.contexts[2].Index == 1 && !eng2.contexts[2].IsMultiPart && !eng2.contexts[3].IsMultiPart)
	}
	for _, tc := range []struct {
		fmt, want string
		fail      bool
		src       *models.Movie
		calls     int
	}{
		{"<TITLE>--<ORIGINALTITLE>", "Source--Original", false, &models.Movie{Title: "Source"}, 1},
		{"", "Scraped", false, &models.Movie{}, 0},
		{"<ID>", "Scraped", false, nil, 0},
		{"<ID>", "Scraped", true, &models.Movie{}, 1},
	} {
		eng := &g4RenderPolicyEngine{EngineInterface: template.NewEngine()}
		if tc.fail {
			eng.err = errors.New("render failed")
		}
		mv := &models.Movie{ID: "T-1", Title: "Scraped", OriginalTitle: "Original", DisplayTitle: "Stale"}
		ApplyDisplayTitleFromSource(context.Background(), mv, tc.src, tc.fmt, eng, nfo.NFONameConfig{})
		require.True(t, mv.DisplayTitle == tc.want && len(eng.contexts) == tc.calls)
	}
}
