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

func TestIdentifyDifferencesExtended_ScalarFields(t *testing.T) {
	nfo := &models.Movie{Title: "Old Title", Maker: "Old Maker", Label: "Old Label", Series: "Old Series"}
	scraped := &models.Movie{Title: "New Title", Maker: "New Maker", Label: "New Label", Series: "New Series"}
	merged := &models.Movie{Title: "Merged Title", Maker: "Merged Maker", Label: "Merged Label", Series: "Merged Series"}

	diffs := identifyDifferences(nfo, scraped, merged)

	diffMap := map[string]FieldDifference{}
	for _, d := range diffs {
		diffMap[d.Field] = d
	}

	assert.Contains(t, diffMap, "title")
	assert.Equal(t, "Old Title", diffMap["title"].NFOValue)
	assert.Equal(t, "New Title", diffMap["title"].ScrapedValue)
	assert.Equal(t, "Merged Title", diffMap["title"].MergedValue)

	assert.Contains(t, diffMap, "maker")
	assert.Contains(t, diffMap, "label")
	assert.Contains(t, diffMap, "series")
}

func TestIdentifyDifferencesExtended_ReleaseDate(t *testing.T) {
	date1 := time.Date(2024, 1, 15, 0, 0, 0, 0, time.UTC)
	date2 := time.Date(2024, 6, 20, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name    string
		nfoDate *time.Time
		scrDate *time.Time
		expect  bool
	}{
		{"both nil", nil, nil, false},
		{"both same", &date1, &date1, false},
		{"different dates", &date1, &date2, true},
		{"nil vs non-nil", nil, &date1, true},
		{"non-nil vs nil", &date1, nil, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nfo := &models.Movie{ReleaseDate: tt.nfoDate}
			scraped := &models.Movie{ReleaseDate: tt.scrDate}
			merged := &models.Movie{ReleaseDate: tt.nfoDate}

			diffs := identifyDifferences(nfo, scraped, merged)
			found := false
			for _, d := range diffs {
				if d.Field == "release_date" {
					found = true
					break
				}
			}
			assert.Equal(t, tt.expect, found)
		})
	}
}

func TestIdentifyDifferencesExtended_MediaURLs(t *testing.T) {
	nfo := &models.Movie{
		Poster:     models.PosterState{CoverURL: "old-cover.jpg", PosterURL: "old-poster.jpg"},
		TrailerURL: "old-trailer.mp4",
	}
	scraped := &models.Movie{
		Poster:     models.PosterState{CoverURL: "new-cover.jpg", PosterURL: "new-poster.jpg"},
		TrailerURL: "new-trailer.mp4",
	}
	merged := &models.Movie{
		Poster:     models.PosterState{CoverURL: "merged-cover.jpg", PosterURL: "merged-poster.jpg"},
		TrailerURL: "merged-trailer.mp4",
	}

	diffs := identifyDifferences(nfo, scraped, merged)

	diffMap := map[string]FieldDifference{}
	for _, d := range diffs {
		diffMap[d.Field] = d
	}

	assert.Contains(t, diffMap, "cover_url")
	assert.Contains(t, diffMap, "poster_url")
	assert.Contains(t, diffMap, "trailer_url")
}

func TestIdentifyDifferencesExtended_Rating(t *testing.T) {
	tests := []struct {
		name   string
		nfo    float64
		scr    float64
		expect bool
	}{
		{"both zero", 0, 0, false},
		{"same non-zero", 7.5, 7.5, false},
		{"different", 7.5, 8.0, true},
		{"zero vs non-zero", 0, 8.0, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nfo := &models.Movie{RatingScore: tt.nfo}
			scraped := &models.Movie{RatingScore: tt.scr}
			merged := &models.Movie{RatingScore: tt.scr}

			diffs := identifyDifferences(nfo, scraped, merged)
			found := false
			for _, d := range diffs {
				if d.Field == "rating" {
					found = true
					break
				}
			}
			assert.Equal(t, tt.expect, found)
		})
	}
}

func TestActressSlicesEqual_CompositeKey(t *testing.T) {
	// Western-name-only actresses that previously would false-match under JapaneseName-only comparison
	a := []models.Actress{
		{FirstName: "Ami", LastName: "Tanaka"},
		{FirstName: "Yui", LastName: "Hatano"},
	}
	b := []models.Actress{
		{FirstName: "Ami", LastName: "Tanaka"},
		{FirstName: "Yui", LastName: "Hatano"},
	}
	assert.True(t, actressSlicesEqual(a, b), "Western-named actresses should match by FullName")

	// Different Western-name actresses
	c := []models.Actress{
		{FirstName: "Ami", LastName: "Tanaka"},
		{FirstName: "Sora", LastName: "Aoi"},
	}
	assert.False(t, actressSlicesEqual(a, c), "different Western-named actresses should not match")
}

func TestFormatActressList(t *testing.T) {
	tests := []struct {
		name string
		a    []models.Actress
		want string
	}{
		{"empty", []models.Actress{}, "0 actresses"},
		{"one", []models.Actress{{JapaneseName: "田中麻美"}}, "1 actresses: 田中麻美"},
		{"two", []models.Actress{{JapaneseName: "田中麻美"}, {JapaneseName: "佐藤花子"}}, "2 actresses: 田中麻美, 佐藤花子"},
		{"truncated",
			[]models.Actress{{JapaneseName: "A"}, {JapaneseName: "B"}, {JapaneseName: "C"}, {JapaneseName: "D"}},
			"4 actresses: A, B, C, ..."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, formatActressList(tt.a))
		})
	}
}

func TestActressSlicesEqual_SameDuplicatesEqual(t *testing.T) {
	a := []models.Actress{{DMMID: 1}, {DMMID: 1}}
	b := []models.Actress{{DMMID: 1}, {DMMID: 1}}
	assert.True(t, actressSlicesEqual(a, b))
}

func TestGenreSlicesEqual_DuplicatesNotEqual(t *testing.T) {
	a := []models.Genre{{Name: "X"}, {Name: "Y"}}
	b := []models.Genre{{Name: "X"}, {Name: "X"}}
	assert.False(t, genreSlicesEqual(a, b), "a=[X,Y] != b=[X,X] as multisets")
}

// writeTestNFO writes a minimal NFO file to the in-memory filesystem for
// compare orchestrator tests that call nfo.ParseNFO directly.
func writeTestNFO(t *testing.T, fs afero.Fs, path string, movie *models.Movie) {
	t.Helper()
	nfoContent := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<movie>\n"
	nfoContent += "  <id>" + movie.ID + "</id>\n"
	nfoContent += "  <title>" + movie.Title + "</title>\n"
	nfoContent += "</movie>"
	require.NoError(t, afero.WriteFile(fs, path, []byte(nfoContent), 0644))
}

// mockScraperInterface implements scrape.ScraperInterface for testing.
type mockScraperInterface struct {
	result *scrape.ScrapeResult
	err    error
}

func (m *mockScraperInterface) Scrape(_ context.Context, _ scrape.ScrapeCmd) (*scrape.ScrapeResult, error) {
	return m.result, m.err
}

func TestCompareOrchestrator_UnavailableScrapeIsDistinctFromNoResult(t *testing.T) {
	for _, tc := range []struct {
		kind models.ScraperErrorKind
		want error
	}{
		{models.ScraperErrorKindUnavailable, ErrScrapeUnavailable},
		{models.ScraperErrorKindNotFound, ErrScrapeNoResult},
	} {
		t.Run(string(tc.kind), func(t *testing.T) {
			failed := &scrape.ScrapeResult{Status: scrape.StatusFailed, FailureKind: tc.kind}
			orch := newCompareOrchestrator(afero.NewMemMapFs(), &mockScraperInterface{result: failed}, nil)

			_, err := orch.Execute(context.Background(), CompareCmd{MovieID: "TEST-001", NFOPath: "/source/missing.nfo"})

			require.ErrorIs(t, err, tc.want)
		})
	}
}

func TestIdentifyDifferences_MultipleDifferences(t *testing.T) {
	nfoMovie := &models.Movie{
		ID:          "TEST-001",
		Title:       "NFO Title",
		Maker:       "NFO Maker",
		Description: "NFO Desc",
		Actresses:   []models.Actress{{FirstName: "A1"}},
		Genres:      []models.Genre{{Name: "G1"}},
	}
	scrapedMovie := &models.Movie{
		ID:          "TEST-001",
		Title:       "Scraped Title",
		Maker:       "Scraped Maker",
		Description: "Scraped Desc",
		Actresses:   []models.Actress{{FirstName: "B1"}, {FirstName: "B2"}},
		Genres:      []models.Genre{{Name: "H1"}, {Name: "H2"}},
	}
	mergedMovie := &models.Movie{
		ID:          "TEST-001",
		Title:       "Scraped Title",
		Maker:       "NFO Maker",
		Description: "Scraped Desc",
		Actresses:   []models.Actress{{FirstName: "A1"}, {FirstName: "B1"}, {FirstName: "B2"}},
		Genres:      []models.Genre{{Name: "G1"}, {Name: "H1"}, {Name: "H2"}},
	}

	diffs := identifyDifferences(nfoMovie, scrapedMovie, mergedMovie)
	// title, description, maker differ; actresses and genres differ by count
	assert.Len(t, diffs, 5)

	fields := make(map[string]FieldDifference, len(diffs))
	for _, d := range diffs {
		fields[d.Field] = d
	}
	assert.Contains(t, fields, "title")
	assert.Contains(t, fields, "description")
	assert.Contains(t, fields, "maker")
	assert.Contains(t, fields, "actresses")
	assert.Contains(t, fields, "genres")
}

// These wrappers observe real planning and filesystem inspection. Cancellation
// happens synchronously at a boundary, without sleeps or replacing the planner.
type previewCancellationFS struct {
	afero.Fs
	ctx             context.Context
	postCancelCalls []string
	beforeLstat     func(string) error
	beforeOpen      func(string) error
	afterReadDir    func()
}

func (f *previewCancellationFS) observe(op, path string) {
	if f.ctx.Err() != nil {
		f.postCancelCalls = append(f.postCancelCalls, op+":"+path)
	}
}

func (f *previewCancellationFS) Stat(path string) (os.FileInfo, error) {
	f.observe("stat", path)
	return f.Fs.Stat(path)
}

func (f *previewCancellationFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	f.observe("lstat", path)
	if f.beforeLstat != nil {
		if err := f.beforeLstat(path); err != nil {
			return nil, true, err
		}
	}
	return f.Fs.(afero.Lstater).LstatIfPossible(path)
}

func (f *previewCancellationFS) Open(path string) (afero.File, error) {
	f.observe("open", path)
	if f.beforeOpen != nil {
		if err := f.beforeOpen(path); err != nil {
			return nil, err
		}
	}
	file, err := f.Fs.Open(path)
	if err != nil {
		return nil, err
	}
	return &previewCancellationFile{File: file, afterReadDir: f.afterReadDir}, nil
}

type previewCancellationFile struct {
	afero.File
	afterReadDir func()
}

func (f *previewCancellationFile) Readdir(count int) ([]os.FileInfo, error) {
	entries, err := f.File.Readdir(count)
	if f.afterReadDir != nil {
		f.afterReadDir()
	}
	return entries, err
}

type previewCancellationStrategy struct {
	organizer.OperationStrategy
	ctx             context.Context
	cancel          context.CancelFunc
	cancelAt        int
	calls           int
	postCancelCalls int
	executeCalls    int
	inPlan          bool
}

func (s *previewCancellationStrategy) Plan(match models.FileMatchInfo, movie *models.Movie, dest string, force bool) (*organizer.OrganizePlan, error) {
	s.calls++
	if s.ctx.Err() != nil {
		s.postCancelCalls++
	}
	s.inPlan = true
	plan, err := s.OperationStrategy.Plan(match, movie, dest, force)
	s.inPlan = false
	if s.calls == s.cancelAt {
		s.cancel()
	}
	return plan, err
}

func (s *previewCancellationStrategy) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	s.executeCalls++
	return nil, fmt.Errorf("preview must never execute a plan")
}

// Cancel between the completed planning-phase guard and the collision-loop
// guard. A context wrapper makes this otherwise timing-dependent boundary
// deterministic; Err and Done still come from a real cancelable context.
type previewCollisionLoopCancellation struct {
	context.Context
	cancel       context.CancelFunc
	observations int
}

func (c *previewCollisionLoopCancellation) Done() <-chan struct{} {
	c.observations++
	if c.observations == 2 {
		c.cancel()
	}
	return c.Context.Done()
}

func TestPreviewCancellationStopsCollisionPlanning(t *testing.T) {
	for _, mode := range []operationmode.OperationMode{
		operationmode.OperationModeOrganize,
		operationmode.OperationModeInPlace,
		operationmode.OperationModeInPlaceNoRenameFolder,
	} {
		t.Run(string(mode), func(t *testing.T) {
			for _, phase := range []string{"active", "nil-context", "before-preview", "resolver", "first-plan", "collision-plan", "before-collision-loop", "next-collision", "last-missing-source", "source-stat", "primary-inspection", "primary-inspection-error", "multipart-directory", "multipart-read-error", "multipart-read", "multipart-sibling"} {
				t.Run(phase, func(t *testing.T) {
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					base := afero.NewOsFs()
					root := t.TempDir()
					fs := &previewCancellationFS{Fs: base, ctx: ctx}
					files := make([]models.FileMatchInfo, 3)
					originals := make(map[string]string)
					for i := range files {
						dir := filepath.Join(root, fmt.Sprintf("input-%d", i))
						require.NoError(t, base.MkdirAll(dir, 0700))
						for _, name := range []string{"RAW-001.mp4", "RAW-001-cd2.mp4"} {
							path := filepath.Join(dir, name)
							originals[path] = "synthetic video " + name
							require.NoError(t, afero.WriteFile(base, path, []byte(originals[path]), 0600))
						}
						files[i] = models.FileMatchInfo{Path: filepath.Join(dir, "RAW-001.mp4"), Name: "RAW-001.mp4", Extension: ".mp4", MovieID: "TEST-001"}
					}
					strategy := &previewCancellationStrategy{
						OperationStrategy: organizer.ResolveStrategy(fs, &organizer.Config{OperationMode: mode, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, nil),
						ctx:               ctx, cancel: cancel,
					}
					wantCalls := 0
					switch phase {
					case "before-preview":
						cancel()
					case "first-plan":
						strategy.cancelAt, wantCalls = 1, 1
					case "collision-plan":
						strategy.cancelAt, wantCalls = 4, 4
					case "before-collision-loop":
						wantCalls = 3
					case "next-collision", "last-missing-source", "source-stat":
						wantCalls = 3
						fileIndex := 0
						if phase == "last-missing-source" {
							wantCalls, fileIndex = 5, 2
						}
						fs.beforeLstat = func(path string) error {
							if !strategy.inPlan && strategy.calls == wantCalls && path == files[fileIndex].Path {
								cancel()
								if phase != "source-stat" {
									return os.ErrNotExist
								}
							}
							return nil
						}
					case "primary-inspection", "primary-inspection-error":
						wantCalls = 4
						target := filepath.Join(root, "output", "TEST-001", "TEST-001.mp4")
						if mode != operationmode.OperationModeOrganize {
							target = filepath.Join(filepath.Dir(files[0].Path), "TEST-001.mp4")
						}
						fs.beforeLstat = func(path string) error {
							if !strategy.inPlan && strategy.calls == 4 && path == target {
								cancel()
								if phase == "primary-inspection-error" {
									return os.ErrPermission
								}
								return os.ErrNotExist
							}
							return nil
						}
					case "multipart-directory", "multipart-read-error":
						wantCalls = 4
						fs.beforeOpen = func(path string) error {
							if !strategy.inPlan && strategy.calls == 4 && path == filepath.Dir(files[0].Path) {
								cancel()
								if phase == "multipart-read-error" {
									return os.ErrPermission
								}
								return os.ErrNotExist
							}
							return nil
						}
					case "multipart-read":
						wantCalls = 4
						fs.afterReadDir = cancel
					case "multipart-sibling":
						wantCalls = 4
						target := filepath.Join(root, "output", "TEST-001", "TEST-001-cd2.mp4")
						if mode != operationmode.OperationModeOrganize {
							target = filepath.Join(filepath.Dir(files[0].Path), "TEST-001-cd2.mp4")
						}
						inspections := 0
						fs.beforeLstat = func(path string) error {
							if !strategy.inPlan && strategy.calls == 4 && path == target {
								inspections++
								if inspections == 2 {
									cancel()
									return os.ErrNotExist
								}
							}
							return nil
						}
					case "active", "nil-context":
						wantCalls = 6
					}
					resolverCalls := 0
					wf := &Workflow{preview: newPreviewOrchestrator(fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
						resolverCalls++
						if phase == "resolver" {
							cancel()
						}
						return strategy
					}}, nfo.NFONameConfig{}, nil, nil)}
					var previewCtx context.Context = ctx
					if phase == "before-collision-loop" {
						previewCtx = &previewCollisionLoopCancellation{Context: ctx, cancel: cancel}
					}
					if phase == "nil-context" {
						previewCtx = nil
					}
					destination := filepath.Join(root, "output")
					result, err := wf.Preview(previewCtx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: files, Destination: destination, OperationMode: mode, SkipNFO: true, SkipDownload: true})
					switch phase {
					case "before-preview":
						require.ErrorIs(t, err, context.Canceled)
						require.Nil(t, result)
						require.Zero(t, resolverCalls)
					case "active", "nil-context":
						require.NoError(t, err)
						require.Len(t, result.VideoFiles, 3)
						require.Len(t, result.VideoCollisions, 3, "active control must actually inspect multipart siblings")
						for _, collision := range result.VideoCollisions {
							require.Equal(t, "new", collision.Kind)
						}
					default:
						require.ErrorIs(t, ctx.Err(), context.Canceled)
						require.NoError(t, err, "preserve the mid-planning cancellation contract")
						require.Equal(t, &PreviewResult{OperationMode: mode}, result, "canceled plans must not leak paths or collisions")
					}
					require.Equal(t, wantCalls, strategy.calls)
					require.Zero(t, strategy.postCancelCalls)
					require.Zero(t, strategy.executeCalls)
					require.Empty(t, fs.postCancelCalls, "no new filesystem inspection after the cancellation boundary")
					for path, want := range originals {
						body, readErr := afero.ReadFile(base, path)
						require.NoError(t, readErr)
						require.Equal(t, want, string(body))
					}
					_, err = base.Stat(destination)
					require.ErrorIs(t, err, os.ErrNotExist)
				})
			}
		})
	}
}

func TestMultipartVideoInspectionCancellationBoundaries(t *testing.T) {
	for _, phase := range []string{"before-inspection", "directory-read", "between-siblings", "last-sibling"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := afero.NewOsFs()
			root := t.TempDir()
			source := filepath.Join(root, "RAW-001.mp4")
			target := filepath.Join(root, "output", "TEST-001.mp4")
			for _, name := range []string{"RAW-001.mp4", "RAW-001-cd2.mp4", "RAW-001-cd3.mp4"} {
				require.NoError(t, afero.WriteFile(base, filepath.Join(root, name), []byte("synthetic video"), 0600))
			}
			fs := &previewCancellationFS{Fs: base, ctx: ctx}
			switch phase {
			case "before-inspection":
				cancel()
			case "directory-read":
				fs.afterReadDir = cancel
			case "between-siblings", "last-sibling":
				name := "TEST-001-cd2.mp4"
				if phase == "last-sibling" {
					// Keep the last inspected sibling last in ReadDir's sorted order.
					require.NoError(t, base.Remove(source))
					name = "TEST-001-cd3.mp4"
				}
				destination := filepath.Join(filepath.Dir(target), name)
				inspections := 0
				fs.beforeLstat = func(path string) error {
					if path == destination {
						inspections++
						if inspections == 2 {
							cancel()
							return os.ErrNotExist
						}
					}
					return nil
				}
			}
			collisions, err := inspectMultipartVideoCollisions(ctx, fs, source, target, "cancel-boundary", nil)
			require.ErrorIs(t, err, context.Canceled)
			require.Nil(t, collisions, "do not return partial collision decisions after cancellation")
			require.Empty(t, fs.postCancelCalls)
		})
	}
}

func TestPreviewCancellationDuringFinalContainerInspection(t *testing.T) {
	for _, cancelInspection := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelInspection), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			base := afero.NewOsFs()
			root := t.TempDir()
			source := filepath.Join(root, "RAW-001.mp4")
			destination := filepath.Join(root, "output")
			container := filepath.Join(destination, "TEST-001")
			require.NoError(t, base.MkdirAll(destination, 0700))
			require.NoError(t, afero.WriteFile(base, source, []byte("synthetic source"), 0600))
			require.NoError(t, afero.WriteFile(base, container, []byte("synthetic container blocker"), 0600))
			fs := &previewCancellationFS{Fs: base, ctx: ctx}
			mode := operationmode.OperationModeOrganize
			strategy := &previewCancellationStrategy{OperationStrategy: organizer.ResolveStrategy(fs, &organizer.Config{OperationMode: mode, FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, nil), ctx: ctx, cancel: cancel}
			fs.beforeLstat = func(path string) error {
				if cancelInspection && strategy.calls == 2 && !strategy.inPlan && path == container {
					cancel()
				}
				return nil
			}
			wf := &Workflow{preview: newPreviewOrchestrator(fs, nil, PreviewConfig{ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strategy }}, nfo.NFONameConfig{}, nil, nil)}
			result, err := wf.Preview(ctx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: []models.FileMatchInfo{{Path: source, Name: filepath.Base(source), Extension: ".mp4", MovieID: "TEST-001"}}, Destination: destination, OperationMode: mode, SkipNFO: true, SkipDownload: true})
			require.NoError(t, err)
			if cancelInspection {
				require.ErrorIs(t, ctx.Err(), context.Canceled)
				require.Equal(t, &PreviewResult{OperationMode: mode}, result)
			} else {
				require.Len(t, result.VideoCollisions, 1)
				require.Equal(t, "directory", result.VideoCollisions[0].Kind)
				require.Equal(t, container, result.VideoCollisions[0].Destination)
			}
			require.Equal(t, 2, strategy.calls)
			require.Zero(t, strategy.executeCalls)
			require.Empty(t, fs.postCancelCalls)
			for path, want := range map[string]string{source: "synthetic source", container: "synthetic container blocker"} {
				body, readErr := afero.ReadFile(base, path)
				require.NoError(t, readErr)
				require.Equal(t, want, string(body))
			}
		})
	}
}

type callbackPreviewStrategy struct {
	plan       func(models.FileMatchInfo, *models.Movie, string, bool) (*organizer.OrganizePlan, error)
	executions int
}

func (s *callbackPreviewStrategy) Plan(match models.FileMatchInfo, movie *models.Movie, destination string, force bool) (*organizer.OrganizePlan, error) {
	return s.plan(match, movie, destination, force)
}

func (s *callbackPreviewStrategy) Execute(*organizer.OrganizePlan) (*organizer.OrganizeResult, error) {
	s.executions++
	return nil, errors.New("preview must not execute an operation")
}

func TestPreviewCancellationStopsPlanningAndMediaPaths(t *testing.T) {
	for _, tc := range []struct {
		name              string
		cancelInResolver  bool
		files             int
		wantPlanningCalls int
	}{
		{name: "before planning", cancelInResolver: true, files: 1},
		{name: "between files", files: 2, wantPlanningCalls: 1},
		{name: "after final plan", files: 1, wantPlanningCalls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			calls := 0
			strategy := &callbackPreviewStrategy{plan: func(match models.FileMatchInfo, _ *models.Movie, _ string, _ bool) (*organizer.OrganizePlan, error) {
				calls++
				cancel() // Synchronous boundary: no sleeps or scheduling assumptions.
				return &organizer.OrganizePlan{SourcePath: match.Path, TargetPath: "/output/TEST-001.mp4", TargetDir: "/output", TargetFile: "TEST-001.mp4"}, nil
			}}
			fs := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(fs, "/synthetic/first.mp4", []byte("synthetic fixture"), 0o600))
			orch := newPreviewOrchestrator(fs, nil, PreviewConfig{
				NFOEnabled: true,
				ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy {
					if tc.cancelInResolver {
						cancel()
					}
					return strategy
				},
			}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil)
			files := []models.FileMatchInfo{{Path: "/synthetic/first.mp4"}, {Path: "/synthetic/second.mp4"}}
			got, err := orch.Execute(ctx, PreviewCmd{Movie: &models.Movie{ID: "TEST-001"}, FileResults: files[:tc.files], OperationMode: operationmode.OperationModeMetadataArtwork})
			require.NoError(t, err)
			require.ErrorIs(t, ctx.Err(), context.Canceled)
			require.Equal(t, tc.wantPlanningCalls, calls)
			require.Equal(t, &PreviewResult{OperationMode: operationmode.OperationModeMetadataArtwork}, got, "cancelled plans must not leak partial video or artwork targets")
			require.Empty(t, got.NFOPath, "cancellation blocks downstream NFO planning")
			require.Zero(t, strategy.executions, "preview never performs filesystem operations")
			contents, readErr := afero.ReadFile(fs, "/synthetic/first.mp4")
			require.NoError(t, readErr)
			require.Equal(t, "synthetic fixture", string(contents))
		})
	}
}

func TestPreviewTransientPlanningFailureRetriesExactlyOneEncodedTarget(t *testing.T) {
	const source = `\\source-server\share\original.mp4`
	const destination = `\\target-server\library`
	const target = `\\target-server\library\FALLBACK-001\FALLBACK-001.mp4`
	calls := 0
	strategy := &callbackPreviewStrategy{plan: func(match models.FileMatchInfo, movie *models.Movie, dest string, force bool) (*organizer.OrganizePlan, error) {
		calls++
		require.Equal(t, "//source-server/share/original.mp4", match.Path, "fallback must use the same prepared source as the first attempt")
		require.Equal(t, "//target-server/library", dest)
		require.Equal(t, "FALLBACK-001", movie.ID)
		require.False(t, force)
		if calls == 1 {
			return nil, errors.New("synthetic transient planning failure")
		}
		return &organizer.OrganizePlan{SourcePath: match.Path, TargetDir: dest + "/FALLBACK-001", TargetPath: dest + "/FALLBACK-001/FALLBACK-001.mp4", TargetFile: "FALLBACK-001.mp4", FolderName: "FALLBACK-001", BaseFileName: "FALLBACK-001"}, nil
	}}
	orch := newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strategy }}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil)
	got, err := orch.Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "FALLBACK-001"}, FileResults: []models.FileMatchInfo{{Path: source, Name: "original.mp4", Extension: ".mp4"}}, Destination: destination, OperationMode: operationmode.OperationModeOrganize, SkipDownload: true})
	require.NoError(t, err)
	require.Equal(t, 2, calls, "one initial attempt and one fallback; no extra plan or synthetic target")
	require.Equal(t, []string{target}, got.VideoFiles)
	require.Equal(t, target, got.FullPath)
	require.Equal(t, `\\target-server\library\FALLBACK-001\movie.nfo`, got.NFOPath)
	require.Zero(t, strategy.executions)
}

func TestPreviewSyntheticPlanReachesMediaResolution(t *testing.T) {
	for _, fail := range []bool{false, true} {
		name := "successful synthetic plan"
		if fail {
			name = "failed synthetic plan"
		}
		t.Run(name, func(t *testing.T) {
			calls := 0
			strategy := &callbackPreviewStrategy{plan: func(match models.FileMatchInfo, movie *models.Movie, dest string, force bool) (*organizer.OrganizePlan, error) {
				calls++
				require.Empty(t, match.Path)
				require.Equal(t, "SYNTH-001.mp4", match.Name)
				require.Equal(t, ".mp4", match.Extension)
				require.Equal(t, movie.ID, match.MovieID)
				require.False(t, force)
				if fail {
					return nil, errors.New("cannot plan synthetic target")
				}
				return &organizer.OrganizePlan{TargetDir: dest, TargetPath: dest + "/SYNTH-001.mp4", TargetFile: "SYNTH-001.mp4", BaseFileName: "SYNTH-001"}, nil
			}}
			orch := newPreviewOrchestrator(afero.NewMemMapFs(), nil, PreviewConfig{NFOEnabled: true, ResolveStrategy: func(operationmode.OperationMode) organizer.OperationStrategy { return strategy }}, nfo.NFONameConfig{FilenameTemplate: "movie.nfo"}, nil, nil)
			got, err := orch.Execute(t.Context(), PreviewCmd{Movie: &models.Movie{ID: "SYNTH-001"}, Destination: "/output", OperationMode: operationmode.OperationModeOrganize, SkipDownload: true})
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Zero(t, strategy.executions)
			if fail {
				require.Equal(t, &PreviewResult{OperationMode: operationmode.OperationModeOrganize}, got)
				require.Empty(t, got.NFOPath)
			} else {
				require.Equal(t, []string{"/output/SYNTH-001.mp4"}, got.VideoFiles)
				require.Equal(t, "/output/SYNTH-001.mp4", got.FullPath)
				require.Equal(t, filepath.Join("/output", "movie.nfo"), got.NFOPath)
			}
		})
	}
}

// Issue #226, spec requirement "preview and apply agree": the preview
// orchestrator must engage the forced-rename strategy only when the projected
// ForceRenameFile flag is set. rename-in-place projects false(applyplan), so
// preview must use the normal resolver and reflect the honest rename_file config.
func TestPreview_ForceRenameGate_FollowsProjectedFlag(t *testing.T) {
	cases := []struct {
		name        string
		forceRename bool
		wantForced  bool
	}{
		{"rename-in-place projection applies no force", false, false},
		{"rename-file projection keeps the force", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			forcedUsed := 0
			normalUsed := 0
			fs := afero.NewMemMapFs()
			strategy := &mockStrategyPlan{plan: &organizer.OrganizePlan{
				TargetDir:    "/source/ABC-123",
				TargetPath:   "/source/ABC-123/ABC-123.mp4",
				FolderName:   "ABC-123",
				BaseFileName: "ABC-123",
			}}
			orch := newPreviewOrchestrator(
				fs,
				&mockMatcherForPreview{},
				PreviewConfig{
					PathCfg: PreviewPathConfig{MediaFormatConfig: organizer.MediaFormatConfig{
						PosterFormat: ".jpg", FanartFormat: ".jpg",
					}},
					ResolveStrategy: func(_ operationmode.OperationMode) organizer.OperationStrategy {
						normalUsed++
						return strategy
					},
					ResolveForcedRenameStrategy: func(_ operationmode.OperationMode) organizer.OperationStrategy {
						forcedUsed++
						return strategy
					},
					OpMode: operationmode.OperationModeInPlace,
				},
				nfo.NFONameConfig{},
				template.NewEngine(),
				nil,
			).(*previewOrchImpl)

			result, err := orch.Execute(context.Background(), PreviewCmd{
				Movie:           &models.Movie{ID: "ABC-123", Title: "T"},
				FileResults:     []models.FileMatchInfo{{Path: "/source/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"}},
				OperationMode:   operationmode.OperationModeInPlace,
				ForceRenameFile: tc.forceRename,
			})
			require.NoError(t, err)
			require.NotNil(t, result)
			if tc.wantForced {
				assert.GreaterOrEqual(t, forcedUsed, 1, "forced rename strategy must be used")
				assert.Equal(t, 0, normalUsed)
			} else {
				assert.Equal(t, 0, forcedUsed, "forced rename strategy must NOT be used when projection emits no force")
				assert.GreaterOrEqual(t, normalUsed, 1)
			}
		})
	}
}

func TestWorkflowFactory_RenderDisplayTitle_NilReceiver(t *testing.T) {
	var f *WorkflowFactory
	assert.Equal(t, "", f.RenderDisplayTitle(context.Background(), &models.Movie{ID: "TEST-001", Title: "Hello"}))
}

func TestWorkflowFactory_RenderDisplayTitle_RendersTemplate(t *testing.T) {
	factory := &WorkflowFactory{
		fc: workflowFactoryConfig{
			ApplyCfg: ApplyConfig{
				DisplayTitle: "[<ID>] <TITLE>",
				NFONameCfg:   nfo.NFONameConfig{},
			},
			TemplateEngine: template.NewEngine(),
		},
	}
	rendered := factory.RenderDisplayTitle(context.Background(), &models.Movie{ID: "TEST-001", Title: "Hello"})
	assert.Equal(t, "[TEST-001] Hello", rendered)
}

type renderPolicyRecordingEngine struct {
	template.EngineInterface
	contexts    []*template.Context
	execContext context.Context
	err         error
}

func (e *renderPolicyRecordingEngine) Execute(format string, ctx *template.Context) (string, error) {
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.Execute(format, ctx)
}

func (e *renderPolicyRecordingEngine) ExecuteWithContext(execCtx context.Context, format string, ctx *template.Context) (string, error) {
	e.execContext = execCtx
	e.contexts = append(e.contexts, ctx.Clone())
	if e.err != nil {
		return "", e.err
	}
	return e.EngineInterface.ExecuteWithContext(execCtx, format, ctx)
}

type renderPolicyCase struct {
	name            string
	movie           *models.Movie
	cfg             nfo.NFONameConfig
	wantNames       string
	wantDisplayList []string
	wantMediaList   []string
}

func callerRenderPolicyCases() []renderPolicyCase {
	first := models.Actress{ID: 1, FirstName: "Yui", LastName: "Hatano", JapaneseName: "波多野結衣", Verified: true}
	second := models.Actress{ID: 2, FirstName: "Ai", LastName: "Uehara", JapaneseName: "上原亜衣", Verified: true}
	legacy := &models.Movie{ID: "POLICY-001", Title: "Scraped title", OriginalTitle: "Scraped original", Actresses: []models.Actress{first, second}}
	credited := legacy.Clone()
	credited.Credits = []models.MovieCredit{
		{ActressID: first.ID, Actress: &first, CreditedName: "Stage Name"},
		{ActressID: second.ID, Actress: &second, UserOverride: true, OverrideName: "Pinned Name"},
		{Actress: &models.Actress{FirstName: "Hidden", Verified: true}, CreditedName: "Hidden Credit", Suppressed: true},
	}
	forced := credited.Clone()
	forced.Credits[0].DisplayForceCanonical = true
	suppressed := legacy.Clone()
	suppressed.Credits = []models.MovieCredit{{Actress: &first, Suppressed: true}}
	last := []string{"Hatano Yui", "Uehara Ai"}
	firstOrder := []string{"Yui Hatano", "Ai Uehara"}
	return []renderPolicyCase{
		{name: "zero policy", movie: legacy, wantNames: "Hatano Yui, Uehara Ai", wantDisplayList: last, wantMediaList: last},
		{name: "first order and delimiter", movie: legacy, cfg: nfo.NFONameConfig{FirstNameOrder: true, ActressDelimiter: " + "}, wantNames: "Yui Hatano + Ai Uehara", wantDisplayList: last, wantMediaList: firstOrder},
		{name: "Japanese names", movie: legacy, cfg: nfo.NFONameConfig{FirstNameOrder: true, ActressLanguageJA: true, ActressDelimiter: " + "}, wantNames: "波多野結衣 + 上原亜衣", wantDisplayList: last, wantMediaList: firstOrder},
		{name: "default grouping", movie: legacy, cfg: nfo.NFONameConfig{GroupActress: true}, wantNames: "@Group", wantDisplayList: last, wantMediaList: last},
		{name: "below grouping threshold", movie: legacy, cfg: nfo.NFONameConfig{GroupActress: true, GroupActressMin: 3, GroupActressName: "Cast"}, wantNames: "Hatano Yui, Uehara Ai", wantDisplayList: last, wantMediaList: last},
		{name: "at grouping threshold", movie: legacy, cfg: nfo.NFONameConfig{GroupActress: true, GroupActressMin: 2, GroupActressName: "Cast"}, wantNames: "Cast", wantDisplayList: last, wantMediaList: last},
		{name: "unknown implicit skip", movie: &models.Movie{ID: "EMPTY-001"}, cfg: nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing"}},
		{name: "unknown explicit skip", movie: &models.Movie{ID: "EMPTY-001"}, cfg: nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing", UnknownActressMode: models.UnknownActressModeSkip}},
		{name: "unknown default fallback", movie: &models.Movie{ID: "EMPTY-001"}, cfg: nfo.NFONameConfig{GroupActress: true, UnknownActressMode: models.UnknownActressModeFallback}, wantNames: "@Unknown"},
		{name: "unknown custom fallback", movie: &models.Movie{ID: "EMPTY-001"}, cfg: nfo.NFONameConfig{GroupActress: true, GroupUnknownActressName: "Missing", UnknownActressMode: models.UnknownActressModeFallback}, wantNames: "Missing"},
		{name: "canonical and override", movie: credited, cfg: nfo.NFONameConfig{FirstNameOrder: true}, wantNames: "Yui Hatano, Pinned Name", wantDisplayList: []string{"Hatano Yui", "Pinned Name"}, wantMediaList: []string{"Yui Hatano", "Pinned Name"}},
		{name: "selected credit overrides Japanese", movie: credited, cfg: nfo.NFONameConfig{ActressLanguageJA: true, UseCreditedName: true}, wantNames: "Stage Name, Pinned Name", wantDisplayList: []string{"Stage Name", "Pinned Name"}, wantMediaList: []string{"Stage Name", "Pinned Name"}},
		{name: "forced canonical retains first order distinction", movie: forced, cfg: nfo.NFONameConfig{FirstNameOrder: true, UseCreditedName: true}, wantNames: "Yui Hatano, Pinned Name", wantDisplayList: []string{"Hatano Yui", "Pinned Name"}, wantMediaList: []string{"Yui Hatano", "Pinned Name"}},
		{name: "suppressed credits hide legacy cast", movie: suppressed, cfg: nfo.NFONameConfig{UseCreditedName: true}},
	}
}

func assertCallerRenderPolicy(t *testing.T, cfg nfo.NFONameConfig, ctx *template.Context) {
	t.Helper()
	require.Equal(t, cfg.FirstNameOrder, ctx.FirstNameOrder)
	require.Equal(t, cfg.ActressLanguageJA, ctx.ActressLanguageJa)
	require.Equal(t, cfg.ActressDelimiter, ctx.ActressDelimiter)
	require.Equal(t, cfg.GroupActress, ctx.GroupActress)
	require.Equal(t, cfg.GroupActressMin, ctx.GroupActressMin)
	require.Equal(t, cfg.GroupActressName, ctx.GroupActressName)
	require.Equal(t, cfg.GroupUnknownActressName, ctx.GroupUnknownActressName)
	require.Equal(t, cfg.UnknownActressMode, ctx.UnknownActressMode)
}

func TestTemplateRenderOptionsDisplayTitleCaller(t *testing.T) {
	for _, tc := range callerRenderPolicyCases() {
		t.Run(tc.name, func(t *testing.T) {
			movie := tc.movie.Clone()
			engine := &renderPolicyRecordingEngine{EngineInterface: template.NewEngine()}
			execCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			source := &models.Movie{ID: "IGNORED-ID", Title: "Source title", OriginalTitle: "Source original", Actresses: []models.Actress{{FirstName: "Ignored cast"}}}
			ApplyDisplayTitleFromSource(execCtx, movie, source, "<ID>--<TITLE>--<ORIGINALTITLE>--<ACTORS>", engine, tc.cfg)
			require.Equal(t, movie.ID+"--Source title--Source original--"+tc.wantNames, movie.DisplayTitle)
			require.Same(t, execCtx, engine.execContext)
			require.Len(t, engine.contexts, 1)
			ctx := engine.contexts[0]
			assertCallerRenderPolicy(t, tc.cfg, ctx)
			// Display-title construction intentionally formats canonical Actresses
			// last-name-first before configuring FirstNameOrder for actual tags.
			require.Equal(t, tc.wantDisplayList, ctx.Actresses)
			require.Equal(t, "Source title", ctx.Title)
			require.Equal(t, "Source original", ctx.OriginalTitle)
			require.Equal(t, tc.movie.Actresses, movie.Actresses)
			require.Equal(t, tc.movie.Credits, movie.Credits)
		})
	}
}

func TestTemplateRenderOptionsDisplayTitleFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name   string
		format string
		fail   bool
		source *models.Movie
		want   string
		calls  int
	}{
		{name: "empty source original retains movie original", format: "<TITLE>--<ORIGINALTITLE>", source: &models.Movie{Title: "Source"}, want: "Source--Original", calls: 1},
		{name: "empty format", source: &models.Movie{}, want: "Scraped"},
		{name: "nil source", format: "<ID>", want: "Scraped"},
		{name: "engine error replaces stale display title", format: "<ID>", source: &models.Movie{}, fail: true, want: "Scraped", calls: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			engine := &renderPolicyRecordingEngine{EngineInterface: template.NewEngine()}
			if tc.fail {
				engine.err = errors.New("render failed")
			}
			movie := &models.Movie{ID: "TITLE-001", Title: "Scraped", OriginalTitle: "Original", DisplayTitle: "Stale"}
			ApplyDisplayTitleFromSource(context.Background(), movie, tc.source, tc.format, engine, nfo.NFONameConfig{})
			require.Equal(t, tc.want, movie.DisplayTitle)
			require.Len(t, engine.contexts, tc.calls)
		})
	}
}

func TestTemplateRenderOptionsPreviewMediaCaller(t *testing.T) {
	for _, tc := range callerRenderPolicyCases() {
		t.Run(tc.name, func(t *testing.T) {
			movie := tc.movie.Clone()
			movie.TrailerURL = "https://example.invalid/trailer.mp4"
			movie.Screenshots = []string{"https://example.invalid/shot.jpg"}
			format := organizer.MediaFormatConfig{
				PosterFormat: "poster-<ACTORS>-<PART:02><PARTSUFFIX>.jpg", FanartFormat: "fanart-<ACTORS>-<PART:02><PARTSUFFIX>.jpg",
				TrailerFormat: "trailer-<ACTORS>.mp4", ScreenshotFormat: "shot-<ACTORS>-<INDEX:02>.jpg", ScreenshotFolder: "shots",
				GroupActress: tc.cfg.GroupActress, GroupActressMin: tc.cfg.GroupActressMin, GroupActressName: tc.cfg.GroupActressName,
				GroupUnknownActressName: tc.cfg.GroupUnknownActressName, UnknownActressMode: tc.cfg.UnknownActressMode,
				FirstNameOrder: tc.cfg.FirstNameOrder, ActressLanguageJA: tc.cfg.ActressLanguageJA, ActressDelimiter: tc.cfg.ActressDelimiter,
			}
			cfg := PreviewConfig{PathCfg: PreviewPathConfig{MediaFormatConfig: format}, UseCreditedName: tc.cfg.UseCreditedName, Downloads: downloadToggles{Poster: true, Cover: true, Trailer: true, Extrafanart: true}}
			engine := &renderPolicyRecordingEngine{EngineInterface: template.NewEngine()}
			// Deliberately conflicting NFO settings must not supply preview media policy.
			otherNFO := nfo.NFONameConfig{FirstNameOrder: !tc.cfg.FirstNameOrder, ActressLanguageJA: !tc.cfg.ActressLanguageJA, UseCreditedName: !tc.cfg.UseCreditedName, GroupActress: !tc.cfg.GroupActress, GroupActressName: "Wrong group", ActressDelimiter: " WRONG "}
			preview := newPreviewOrchestrator(afero.NewMemMapFs(), nil, cfg, otherNFO, engine, nil).(*previewOrchImpl)
			files := []models.FileMatchInfo{{Path: "/source/part-B.mp4", IsMultiPart: true, PartNumber: 2, PartSuffix: "-B"}}
			paths := preview.resolveMediaPaths(movie, files, &organizer.OrganizePlan{}, organizer.EncodedPaths{TargetDir: "/library"}, nil, operationmode.OperationModeOrganize, true, false)
			require.Equal(t, filepath.Join("/library", "poster-"+tc.wantNames+"-02-B.jpg"), paths.PosterPath)
			require.Equal(t, filepath.Join("/library", "fanart-"+tc.wantNames+"-02-B.jpg"), paths.FanartPath)
			require.Equal(t, filepath.Join("/library", "trailer-"+tc.wantNames+".mp4"), paths.TrailerPath)
			require.Equal(t, []string{"shot-" + tc.wantNames + "-01.jpg"}, paths.Screenshots)
			require.Equal(t, filepath.Join("/library", "shots"), paths.ExtrafanartPath)
			require.Len(t, engine.contexts, 4)
			for _, ctx := range engine.contexts {
				assertCallerRenderPolicy(t, tc.cfg, ctx)
				require.Equal(t, tc.wantMediaList, ctx.Actresses)
			}
			for _, ctx := range engine.contexts[:2] {
				require.True(t, ctx.IsMultiPart)
				require.Equal(t, 2, ctx.PartNumber)
				require.Equal(t, "-B", ctx.PartSuffix)
			}
			require.Equal(t, 1, engine.contexts[2].Index)
			require.Zero(t, engine.contexts[3].Index)
			require.False(t, engine.contexts[2].IsMultiPart, "preview screenshot context is not seeded with poster multipart data")
			require.False(t, engine.contexts[3].IsMultiPart, "preview trailer context is not seeded with poster multipart data")
		})
	}
}
