package workflow

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

type pr260CountingArtifactFencer struct {
	*database.MovieRepository
	calls     int32
	callbacks int32
}

func (f *pr260CountingArtifactFencer) WithApplyArtifactPublicationFence(ctx context.Context, contentID string, generation int64, fn func(*models.Movie) error) error {
	atomic.AddInt32(&f.calls, 1)
	return f.MovieRepository.WithApplyArtifactPublicationFence(ctx, contentID, generation, func(movie *models.Movie) error {
		atomic.AddInt32(&f.callbacks, 1)
		return fn(movie)
	})
}

func pr260FencedCounter(t *testing.T, db *database.DB) *pr260CountingArtifactFencer {
	real, ok := db.Repositories().MovieRepo.(*database.MovieRepository)
	require.True(t, ok)
	require.NotNil(t, real)
	return &pr260CountingArtifactFencer{MovieRepository: real}
}

func pr260FencedMovie(t *testing.T, db *database.DB, slug, posterURL string) models.Movie {
	t.Helper()
	actress := models.Actress{FirstName: "Luna", LastName: "Fenced", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&actress).Error)
	movie := models.Movie{ContentID: "pr260-fenced-" + slug, ID: "PR260-FENCED-" + strings.ToUpper(slug), Title: "Fenced Matrix Movie", Poster: models.PosterState{PosterURL: posterURL}, RenderDirty: true}
	require.NoError(t, db.Create(&movie).Error)
	require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{actress}))
	movie.Actresses = []models.Actress{actress}
	return movie
}

func pr260FencedFiles(t *testing.T, slug string) (afero.Fs, string, string, string, string, string, models.FileMatchInfo) {
	t.Helper()
	fs := afero.NewOsFs()
	root := t.TempDir()
	sourceDir := filepath.Join(root, "incoming")
	base := "PR260-" + strings.ToUpper(slug)
	source := filepath.Join(sourceDir, base+".mp4")
	subtitle := filepath.Join(sourceDir, base+".srt")
	multipart := filepath.Join(sourceDir, base+"-cd2.mp4")
	unrelated := filepath.Join(sourceDir, "do-not-touch.txt")
	require.NoError(t, fs.MkdirAll(sourceDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, source, []byte("video"), 0o644))
	require.NoError(t, afero.WriteFile(fs, subtitle, []byte("subtitle"), 0o644))
	require.NoError(t, afero.WriteFile(fs, multipart, []byte("part two"), 0o644))
	require.NoError(t, afero.WriteFile(fs, unrelated, []byte("unrelated"), 0o644))
	match := models.FileMatchInfo{Path: source, Name: filepath.Base(source), Extension: ".mp4"}
	return fs, root, source, subtitle, multipart, unrelated, match
}

func pr260FencedCommand(movie *models.Movie, match models.FileMatchInfo, dest string, fencer *pr260CountingArtifactFencer, mode operationmode.OperationMode, skip, move bool, link organizer.LinkMode, download, generateNFO bool) ApplyCmd {
	return ApplyCmd{Movie: movie, PublicationFence: fencer, Match: match, DestPath: dest, Organize: OrganizeOptions{Skip: skip, MoveFiles: move, LinkMode: link, ForceUpdate: true}, Download: download, GenerateNFO: generateNFO, OperationMode: mode}
}

func pr260AssertStageGone(t *testing.T, fs afero.Fs, parent string) {
	t.Helper()
	entries, err := afero.ReadDir(fs, parent)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.False(t, strings.HasPrefix(entry.Name(), ".javinizer-apply-"))
	}
}

func pr260AssertNoFinals(t *testing.T, fs afero.Fs, dest string) {
	t.Helper()
	entries, err := afero.ReadDir(fs, dest)
	if os.IsNotExist(err) {
		return
	}
	require.NoError(t, err)
	require.Empty(t, entries)
}

func pr260AssertCompleteArtifacts(t *testing.T, fs afero.Fs, result *ApplyResult, finalRoot string, poster []byte, title string) {
	t.Helper()
	require.NotNil(t, result)
	require.NotEmpty(t, result.NFOPath)
	require.NotEmpty(t, result.DownloadPaths)
	for _, path := range append([]string{result.NFOPath}, result.DownloadPaths...) {
		assert.NotContains(t, path, ".javinizer-apply-")
		rel, err := filepath.Rel(finalRoot, path)
		require.NoError(t, err)
		assert.False(t, rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)))
		exists, err := afero.Exists(fs, path)
		require.NoError(t, err)
		require.True(t, exists, path)
	}
	nfoBytes, err := afero.ReadFile(fs, result.NFOPath)
	require.NoError(t, err)
	assert.Contains(t, string(nfoBytes), title)
	posterBytes, err := afero.ReadFile(fs, result.DownloadPaths[0])
	require.NoError(t, err)
	assert.Equal(t, poster, posterBytes)
}

func pr260AssertFinalSidecars(t *testing.T, fs afero.Fs, video string) {
	t.Helper()
	dir := filepath.Dir(video)
	stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	for _, item := range []struct{ name, content string }{
		{name: stem + ".srt", content: "subtitle"},
		{name: stem + "-cd2.mp4", content: "part two"},
	} {
		path := filepath.Join(dir, item.name)
		bytes, err := afero.ReadFile(fs, path)
		require.NoError(t, err, path)
		assert.Equal(t, item.content, string(bytes))
	}
}

func pr260AssertRetained(t *testing.T, fs afero.Fs, source, subtitle, multipart, unrelated string) {
	t.Helper()
	for _, path := range []string{source, subtitle, multipart, unrelated} {
		exists, err := afero.Exists(fs, path)
		require.NoError(t, err)
		require.True(t, exists, path)
	}
	bytes, err := afero.ReadFile(fs, unrelated)
	require.NoError(t, err)
	assert.Equal(t, "unrelated", string(bytes))
}

func pr260AssertRemoved(t *testing.T, fs afero.Fs, paths ...string) {
	t.Helper()
	for _, path := range paths {
		exists, err := afero.Exists(fs, path)
		require.NoError(t, err)
		assert.False(t, exists, path)
	}
}

func pr260LinkSupported(t *testing.T, mode organizer.LinkMode, source string) bool {
	t.Helper()
	probe := source + ".pr260-link-probe"
	var err error
	if mode == organizer.LinkModeHard {
		err = os.Link(source, probe)
	} else {
		err = os.Symlink(source, probe)
	}
	if err != nil {
		t.Skipf("PENDING: %s unsupported by OS filesystem: %v", mode, err)
		return false
	}
	require.NoError(t, os.Remove(probe))
	return true
}

func pr260RunStaleGenerationOpenCollision(t *testing.T) {
	db, _ := pr260ArtifactDB(t)
	movie, _, _, _ := pr260ArtifactSeed(t, db)
	require.NoError(t, db.Model(&movie).Updates(map[string]interface{}{"render_generation": 1, "render_dirty": true}).Error)
	attempt := movie
	attempt.RenderGeneration = 0
	attempt.RenderDirty = true
	fs, root, source, _, _, unrelated, match := pr260FencedFiles(t, "stale")
	counter := pr260FencedCounter(t, db)
	orch := pr260RealApply(fs, &attempt, organizer.MediaFormatConfig{}, nil, false)
	cmd := pr260FencedCommand(&attempt, match, filepath.Join(root, "library"), counter, operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false)
	_, err := orch.Execute(context.Background(), cmd)
	if err != nil {
		t.Logf("stale/open collision rejected: %v", err)
	}
	require.Positive(t, atomic.LoadInt32(&counter.calls))
	persisted, findErr := db.Repositories().MovieRepo.FindByID(context.Background(), attempt.ID)
	require.NoError(t, findErr)
	require.True(t, persisted.RenderDirty)
	pr260AssertRetained(t, fs, source, filepath.Join(filepath.Dir(source), "PR260-STALE.srt"), filepath.Join(filepath.Dir(source), "PR260-STALE-cd2.mp4"), unrelated)
	pr260AssertNoFinals(t, fs, filepath.Join(root, "library"))
	pr260AssertStageGone(t, fs, root)
}

func TestPR260RealArtifactFencedModes(t *testing.T) {
	poster := pr260PosterBytes(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(poster)
	}))
	defer server.Close()
	media := organizer.MediaFormatConfig{PosterFormat: "<ACTRESS>-poster.jpg"}
	tests := []struct {
		name string
		kind string
		mode operationmode.OperationMode
		skip bool
		move bool
		link organizer.LinkMode
	}{
		{name: "clean_organize_sidecars", kind: "organize", mode: operationmode.OperationModeOrganize, move: true, link: organizer.LinkModeNone},
		{name: "metadata_artwork_in_place", kind: "metadata", mode: operationmode.OperationModeMetadataArtwork, skip: true, move: true, link: organizer.LinkModeNone},
		{name: "copy_retains_source", kind: "copy", mode: operationmode.OperationModeOrganize, move: false, link: organizer.LinkModeNone},
		{name: "hardlink_retains_source", kind: "link", mode: operationmode.OperationModeOrganize, move: false, link: organizer.LinkModeHard},
		{name: "symlink_retains_source", kind: "link", mode: operationmode.OperationModeOrganize, move: false, link: organizer.LinkModeSoft},
		{name: "failure_cleans_stage", kind: "failure", mode: operationmode.OperationModeOrganize, move: true, link: organizer.LinkModeNone},
		{name: "cancel_cleans_stage", kind: "cancel", mode: operationmode.OperationModeOrganize, move: true, link: organizer.LinkModeNone},
		{name: "stale_generation_open_collision", kind: "stale", mode: operationmode.OperationModeOrganize, move: true, link: organizer.LinkModeNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.kind == "stale" {
				pr260RunStaleGenerationOpenCollision(t)
				return
			}
			db, _ := pr260ArtifactDB(t)
			movie := pr260FencedMovie(t, db, tt.name, server.URL+"/poster.jpg")
			fs, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, tt.name)
			finalRoot := filepath.Join(root, "library")
			if tt.kind == "metadata" {
				finalRoot = filepath.Dir(source)
			}
			counter := pr260FencedCounter(t, db)
			if tt.kind == "link" && !pr260LinkSupported(t, tt.link, source) {
				return
			}
			if tt.kind == "failure" {
				movie.Poster.PosterURL = ""
				failing := &pr260ArtifactCreateFailureFS{Fs: fs, fail: true}
				orch := pr260RealApply(failing, &movie, media, nil, true)
				cmd := pr260FencedCommand(&movie, match, finalRoot, counter, tt.mode, tt.skip, tt.move, tt.link, false, true)
				_, err := orch.Execute(context.Background(), cmd)
				require.Error(t, err)
				require.Positive(t, atomic.LoadInt32(&counter.calls))
				pr260AssertRetained(t, failing, source, subtitle, multipart, unrelated)
				pr260AssertStageGone(t, failing, root)
				return
			}
			orch := pr260RealApply(fs, &movie, media, server.Client(), true)
			orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
			cmd := pr260FencedCommand(&movie, match, finalRoot, counter, tt.mode, tt.skip, tt.move, tt.link, true, true)
			if tt.kind == "cancel" {
				ctx, cancel := context.WithCancel(context.Background())
				orch.artifactPrepared = cancel
				_, err := orch.Execute(ctx, cmd)
				cancel()
				require.Error(t, err)
				pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
				pr260AssertNoFinals(t, fs, finalRoot)
				pr260AssertStageGone(t, fs, root)
				return
			}
			result, err := orch.Execute(context.Background(), cmd)
			require.NoError(t, err)
			require.Positive(t, atomic.LoadInt32(&counter.calls))
			require.Positive(t, atomic.LoadInt32(&counter.callbacks))
			if tt.kind == "metadata" {
				assert.False(t, result.Steps.Organized)
				assert.Nil(t, result.OrganizeResult)
				pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
				pr260AssertCompleteArtifacts(t, fs, result, filepath.Dir(source), poster, movie.Title)
			} else {
				require.True(t, result.Steps.Organized)
				require.NotNil(t, result.OrganizeResult)
				video := result.OrganizeResult.NewPath
				require.NotContains(t, video, ".javinizer-apply-")
				require.Equal(t, movie.ID+".mp4", filepath.Base(video))
				exists, statErr := afero.Exists(fs, video)
				require.NoError(t, statErr)
				require.True(t, exists)
				pr260AssertCompleteArtifacts(t, fs, result, filepath.Dir(video), poster, movie.Title)
				if tt.kind == "organize" {
					pr260AssertRemoved(t, fs, source, subtitle, multipart)
				} else {
					pr260AssertRetained(t, fs, source, subtitle, multipart, unrelated)
				}
				if tt.kind == "organize" || tt.kind == "copy" {
					pr260AssertFinalSidecars(t, fs, video)
				}
				if tt.kind == "link" {
					sourceInfo, statErr := os.Stat(source)
					require.NoError(t, statErr)
					if tt.link == organizer.LinkModeHard {
						finalInfo, finalErr := os.Stat(video)
						require.NoError(t, finalErr)
						require.True(t, os.SameFile(sourceInfo, finalInfo))
					} else {
						linkInfo, linkErr := os.Lstat(video)
						require.NoError(t, linkErr)
						require.NotZero(t, linkInfo.Mode()&os.ModeSymlink)
						target, readErr := os.Readlink(video)
						require.NoError(t, readErr)
						if !filepath.IsAbs(target) {
							target = filepath.Join(filepath.Dir(video), target)
						}
						require.Equal(t, filepath.Clean(source), filepath.Clean(target))
					}
				}
			}
			pr260AssertStageGone(t, fs, root)
		})
	}
}

type pr260ArtifactBarrierFS struct {
	afero.Fs
	entered chan struct{}
	resume  chan struct{}
	once    sync.Once
	order   *int32
}

func (f *pr260ArtifactBarrierFS) Rename(oldPath, newPath string) error {
	if !strings.Contains(newPath, string(filepath.Separator)+".javinizer-apply-") {
		f.once.Do(func() { close(f.entered) })
		<-f.resume
	}
	err := f.Fs.Rename(oldPath, newPath)
	if err == nil && f.order != nil {
		atomic.AddInt32(f.order, 1)
	}
	return err
}

type pr260ArtifactCreateFailureFS struct {
	afero.Fs
	fail bool
}

func (f *pr260ArtifactCreateFailureFS) Create(name string) (afero.File, error) {
	if f.fail {
		f.fail = false
		return nil, errors.New("pr260 injected artifact create failure")
	}
	return f.Fs.Create(name)
}

func (f *pr260ArtifactCreateFailureFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if f.fail && flag&os.O_CREATE != 0 && strings.Contains(filepath.Base(name), ".nfo") {
		f.fail = false
		return nil, errors.New("pr260 injected artifact create failure")
	}
	return f.Fs.OpenFile(name, flag, perm)
}

func pr260ArtifactDB(t *testing.T) (*database.DB, string) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "pr260-artifact.sqlite")
	db, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	t.Cleanup(func() { _ = db.Close() })
	return db, dsn
}

func pr260ArtifactSeed(t *testing.T, db *database.DB) (models.Movie, models.CreditCollision, models.Actress, models.Actress) {
	t.Helper()
	source := models.Actress{FirstName: "Source", LastName: "Identity", Verified: true, Origin: "scrape"}
	target := models.Actress{FirstName: "Canonical", LastName: "Identity", Verified: true, Origin: "user"}
	require.NoError(t, db.Create(&source).Error)
	require.NoError(t, db.Create(&target).Error)
	movie := models.Movie{ContentID: "pr260-artifact", ID: "PR260-ARTIFACT", Title: "Artifact movie", Poster: models.PosterState{PosterURL: "http://poster.invalid/poster.jpg"}}
	require.NoError(t, db.Create(&movie).Error)
	credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: "Source Identity", Origin: "scrape"}
	require.NoError(t, db.Create(&credit).Error)
	require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{source}))
	collision := models.CreditCollision{CreditID: credit.ID, MovieContentID: movie.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Source Identity", CanonicalValue: "Canonical Identity", Status: models.CollisionStatusOpen, Occurrences: 1}
	require.NoError(t, db.Create(&collision).Error)
	movie.Actresses = []models.Actress{source}
	movie.Credits = []models.MovieCredit{{MovieContentID: movie.ContentID, ActressID: source.ID, CreditedName: "Source Identity", Actress: &source}}
	return movie, collision, source, target
}

func pr260RealApply(fs afero.Fs, movie *models.Movie, media organizer.MediaFormatConfig, posterClient *http.Client, generateNFO bool) *applyOrchImpl {
	engine := template.NewEngine()
	org := organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, engine, nil)
	nameCfg := nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}
	gen := nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: nameCfg.FilenameTemplate, FirstNameOrder: true, TemplateEngine: engine})
	var dl downloader.DownloaderInterface
	if posterClient != nil {
		dl = downloader.NewDownloader(posterClient, fs, &downloader.Config{DownloadPoster: true, MediaFormatConfig: media}, engine)
	}
	return newApplyOrchestrator(fs, org, dl, gen, ApplyConfig{NFONameCfg: nameCfg}, engine, noOpRevertLog{}, nil, nil)
}

func TestPR260RealArtifactInterleavingDoesNotPublishStaleOutputs(t *testing.T) {
	db, dsn := pr260ArtifactDB(t)
	mutationDB, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mutationDB.Close() })
	movie, collision, source, target := pr260ArtifactSeed(t, db)
	base := afero.NewMemMapFs()
	var publicationOrder, mutationOrder int32
	fs := &pr260ArtifactBarrierFS{Fs: base, entered: make(chan struct{}), resume: make(chan struct{}), order: &publicationOrder}
	root := "/library"
	sourcePath := "/incoming/PR260-ARTIFACT.mp4"
	require.NoError(t, fs.MkdirAll(filepath.Dir(sourcePath), 0o755))
	require.NoError(t, afero.WriteFile(fs, sourcePath, []byte("video"), 0o644))
	match := models.FileMatchInfo{Path: sourcePath, Name: filepath.Base(sourcePath), Extension: ".mp4", MovieID: movie.ID}
	media := organizer.MediaFormatConfig{PosterFormat: "<ACTRESS>-poster.jpg"}
	posterBytes := pr260PosterBytes(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(posterBytes)
	}))
	defer server.Close()
	movie.Poster.PosterURL = server.URL + "/poster.jpg"
	engine := template.NewEngine()
	org := organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, engine, nil)
	planOld, err := org.PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: &movie, DestDir: root, MoveFiles: true})
	require.NoError(t, err)
	oldDir := planOld.TargetDir
	oldNFO := filepath.Join(oldDir, nfo.ResolveNFOFilename(engine, &movie, nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}))
	oldPoster := filepath.Join(oldDir, "Source Identity-poster.jpg")
	movie.Poster.PosterURL = server.URL + "/poster.jpg"
	orch := pr260RealApply(fs, &movie, media, server.Client(), true)
	orch.artifactPrepared = func() {
		fs.once.Do(func() { close(fs.entered) })
		<-fs.resume
	}
	cmd := ApplyCmd{Movie: &movie, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: match, DestPath: root, Organize: OrganizeOptions{MoveFiles: true}, Download: true, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize}
	done := make(chan struct{})
	var applyErr error
	go func() { _, applyErr = orch.Execute(context.Background(), cmd); close(done) }()
	select {
	case <-fs.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("real organizer did not reach filesystem publication barrier")
	}
	resolved := make(chan error, 1)
	go func() {
		_, resolveErr := database.NewCollisionService(mutationDB).Resolve(context.Background(), collision.ID, models.CollisionResolutionReassign, target.ID)
		if resolveErr == nil {
			atomic.AddInt32(&mutationOrder, 1)
		}
		resolved <- resolveErr
	}()
	released := false
	release := func() {
		if !released {
			close(fs.resume)
			released = true
		}
	}
	select {
	case resolveErr := <-resolved:
		require.NoError(t, resolveErr)
	case <-time.After(3 * time.Second):
		release()
		require.NoError(t, <-resolved)
	}
	release()
	<-done
	persisted, err := db.Repositories().MovieRepo.FindByID(context.Background(), movie.ID)
	require.NoError(t, err)
	require.True(t, persisted.RenderDirty)
	publication := atomic.LoadInt32(&publicationOrder)
	mutation := atomic.LoadInt32(&mutationOrder)
	t.Logf("orders publication=%d mutation=%d oldDir=%s oldNFO=%s oldPoster=%s", publication, mutation, oldDir, oldNFO, oldPoster)
	require.Positive(t, mutation)
	if errors.Is(applyErr, database.ErrApplyPublicationStale) {
		exists, existsErr := afero.Exists(fs, oldNFO)
		require.NoError(t, existsErr)
		assert.False(t, exists)
		exists, existsErr = afero.Exists(fs, oldPoster)
		require.NoError(t, existsErr)
		assert.False(t, exists)
		_, statErr := fs.Stat(oldDir)
		assert.Error(t, statErr)
	} else {
		require.NoError(t, applyErr)
		require.Positive(t, publication)
		require.Less(t, publication, mutation)
	}
	_ = source
}

func pr260PosterBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	for y := 0; y < 2; y++ {
		for x := 0; x < 2; x++ {
			img.Set(x, y, color.RGBA{R: 20, G: 40, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func TestPR260ArtifactStagingHelpers(t *testing.T) {
	t.Run("sibling classification", func(t *testing.T) {
		cases := []struct {
			name, source, sibling string
			want                  bool
		}{
			{name: "subtitle is not video", source: "movie.mp4", sibling: "movie.srt"},
			{name: "prefixed subtitle is not video", source: "movie.mp4", sibling: "movie.en.srt"},
			{name: "wrong subtitle stem", source: "movie.mp4", sibling: "moviex.srt"},
			{name: "multipart", source: "movie.mp4", sibling: "movie-cd2.mp4", want: true},
			{name: "multipart source", source: "movie-cd1.mp4", sibling: "movie-cd2.mp4"},
			{name: "unrelated extension", source: "movie.mp4", sibling: "movie.txt"},
		}
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				assert.Equal(t, tt.want, isStagedArtifactVideoSibling(tt.source, tt.sibling))
			})
		}
	})

	t.Run("extensions and multipart roots", func(t *testing.T) {
		for _, ext := range []string{".mp4", ".mkv", ".avi", ".wmv", ".flv", ".mov", ".m4v", ".webm", ".mpg", ".mpeg", ".m2ts", ".ts"} {
			assert.True(t, isStagedArtifactVideoExtension(ext), ext)
		}
		assert.False(t, isStagedArtifactVideoExtension(".txt"))
		for _, tt := range []struct{ stem, want string }{
			{"movie-cd1", "movie"}, {"movie.cd2", "movie"}, {"movie_disc3", "movie"}, {"movie-part4", "movie"}, {"movie_pt5", "movie"},
			{"movie-cd", ""}, {"movie-cdx", ""}, {"movie", ""},
		} {
			assert.Equal(t, tt.want, stagedArtifactMultipartRoot(tt.stem), tt.stem)
		}
	})

	t.Run("sibling names and paths", func(t *testing.T) {
		assert.Equal(t, "target.srt", stagedArtifactSiblingName("movie.mp4", "target.mp4", "movie.srt"))
		assert.Equal(t, "target.en.srt", stagedArtifactSiblingName("movie.mp4", "target.mp4", "movie.en.srt"))
		assert.Equal(t, "other.txt", stagedArtifactSiblingName("movie.mp4", "target.mp4", "other.txt"))
		stageRoot := filepath.Clean("/stage")
		finalRoot := filepath.Clean("/final")
		outsideRoot := filepath.Clean("/outside")
		incomingRoot := filepath.Clean("/incoming")
		assert.True(t, containsPath([]string{filepath.Join(stageRoot, "a"), filepath.Join(stageRoot, "b")}, filepath.Join(stageRoot, "..", "stage", "a")))
		assert.False(t, containsPath([]string{filepath.Join(stageRoot, "a")}, filepath.Join(stageRoot, "b")))

		fs := afero.NewMemMapFs()
		sourcePath := filepath.Join(filepath.Clean("/source"), "movie.mp4")
		stagedPath := filepath.Join(stageRoot, "movie.mp4")
		require.NoError(t, afero.WriteFile(fs, sourcePath, []byte("video"), 0o644))
		require.NoError(t, copyArtifactFile(fs, sourcePath, stagedPath, 0o640))
		assert.Equal(t, []byte("video"), func() []byte { b, _ := afero.ReadFile(fs, stagedPath); return b }())
		require.Error(t, copyArtifactFile(fs, filepath.Join(filepath.Clean("/source"), "missing.mp4"), filepath.Join(stageRoot, "missing.mp4"), 0o644))

		writeArtifactStageManifest(fs, stageRoot)
		stage := &artifactStage{fs: fs, root: stageRoot, finalRoot: finalRoot}
		path, err := stage.finalPath(stageRoot)
		require.NoError(t, err)
		assert.Equal(t, finalRoot, path)
		path, err = stage.finalPath(filepath.Join(stageRoot, "sub", "movie.mp4"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(finalRoot, "sub", "movie.mp4"), path)
		_, err = stage.finalPath(filepath.Join(outsideRoot, "movie.mp4"))
		require.Error(t, err)
		inPlace := &artifactStage{fs: fs, root: stageRoot, finalRoot: filepath.Join(incomingRoot, "final"), inPlace: true}
		path, err = inPlace.finalPath(filepath.Join(incomingRoot, "other", "movie.srt"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(incomingRoot, "other", "movie.srt"), path)
		stage.cleanup()
		_, err = fs.Stat(stageRoot)
		assert.Error(t, err)
	})
}

func TestPR260FCA01DeletedPersistedMovieRejectsStagedPublication(t *testing.T) {
	db, dsn := pr260ArtifactDB(t)
	mutation, err := database.New(&database.Config{Type: "sqlite", DSN: dsn, LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = mutation.Close() })
	movie := models.Movie{ContentID: "pr260-fca01-deleted", ID: "PR260-FCA01", Title: "Deleted", RenderGeneration: 3}
	require.NoError(t, db.Create(&movie).Error)
	persisted, err := db.Repositories().MovieRepo.FindByID(context.Background(), movie.ID)
	require.NoError(t, err)
	require.NotNil(t, persisted)
	fs := afero.NewMemMapFs()
	path := "/incoming/PR260-FCA01.mp4"
	require.NoError(t, fs.MkdirAll(filepath.Dir(path), 0755))
	require.NoError(t, afero.WriteFile(fs, path, []byte("source"), 0644))
	root := "/library/FCA01"
	orch := pr260RealApply(fs, &movie, organizer.MediaFormatConfig{}, nil, true)
	entered, resume := make(chan struct{}), make(chan struct{})
	orch.artifactPrepared = func() { close(entered); <-resume }
	cmd := ApplyCmd{Movie: &movie, PersistedMovie: true, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: path, Name: filepath.Base(path), Extension: ".mp4", MovieID: movie.ID}, DestPath: root, Organize: OrganizeOptions{MoveFiles: true}}
	done := make(chan error, 1)
	go func() { _, err := orch.Execute(context.Background(), cmd); done <- err }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("staging did not reach publication")
	}
	require.NoError(t, mutation.Where("content_id = ?", movie.ContentID).Delete(&models.Movie{}).Error)
	close(resume)
	select {
	case err = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("apply hung after deletion")
	}
	require.ErrorIs(t, err, database.ErrNotFound)
	exists, err := afero.Exists(fs, path)
	require.NoError(t, err)
	require.True(t, exists)
	require.NoError(t, afero.Walk(fs, "/library", func(name string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if info.Mode().IsRegular() {
			t.Errorf("unauthorized output at %s", name)
		}
		return nil
	}))
	absent, err := db.Repositories().MovieRepo.FindByID(context.Background(), movie.ID)
	require.ErrorIs(t, err, database.ErrNotFound)
	require.Nil(t, absent)
}

// pr260SourceMoveFaultFs denies the source-consuming rename so the deferred
// organize-mode video publish fails inside the fence.
type pr260SourceMoveFaultFs struct {
	afero.Fs
	path string
}

func (f *pr260SourceMoveFaultFs) Rename(oldname, newname string) error {
	if filepath.Clean(oldname) == filepath.Clean(f.path) {
		return errors.New("pr260: source move denied")
	}
	return f.Fs.Rename(oldname, newname)
}

// Organize mode defers the video: a denied source move now surfaces at the
// fenced publication (not during staging), stays pre-publication, and retains
// every input.
func TestFinalExecuteStageOpenFailureIsPrepublicationAndRetainsSources(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "final-execute-open")
	dest := filepath.Join(root, "published")
	fs := &pr260SourceMoveFaultFs{Fs: base, path: source}
	movie := &models.Movie{ContentID: "final-execute-open"}
	cmd := pr260ArtifactFailureCommand(movie, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	result, err := (&applyOrchImpl{fs: fs, organizer: org}).Execute(context.Background(), cmd)
	require.ErrorContains(t, err, "source move denied")
	require.NotNil(t, result)
	require.Equal(t, "artifact_publication", result.FailedStep)
	require.True(t, result.PrePublication)
	require.Same(t, movie, result.Movie)
	pr260AssertNoFinals(t, base, dest)
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertStageGone(t, base, root)
}

type preflightMutationFS struct {
	afero.Fs
	mutations []string
}

func (f *preflightMutationFS) MkdirAll(path string, perm os.FileMode) error {
	f.mutations = append(f.mutations, "mkdir:"+path)
	return f.Fs.MkdirAll(path, perm)
}

func (f *preflightMutationFS) Remove(path string) error {
	f.mutations = append(f.mutations, "remove:"+path)
	return f.Fs.Remove(path)
}

func (f *preflightMutationFS) Rename(oldpath, newpath string) error {
	f.mutations = append(f.mutations, "rename:"+oldpath+":"+newpath)
	return f.Fs.Rename(oldpath, newpath)
}

type preflightStatFS struct {
	*preflightMutationFS
	faults map[string]error
}

func (f *preflightStatFS) Stat(name string) (os.FileInfo, error) {
	if err, ok := f.faults[filepath.Clean(name)]; ok {
		return nil, err
	}
	return f.preflightMutationFS.Stat(name)
}

func TestPR260InstallPathsPreflightSourceAndParentBoundaries(t *testing.T) {
	t.Run("missing source", func(t *testing.T) {
		base := afero.NewMemMapFs()
		fs := &preflightMutationFS{Fs: base}
		stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: filepath.Join("library", "movie")}
		_, err := stage.installPaths([]string{filepath.Join(stage.root, "missing.nfo")}, nil, "", "", nil)
		require.ErrorContains(t, err, "inspect staged artifact")
		require.Empty(t, fs.mutations)
	})

	t.Run("nonregular source", func(t *testing.T) {
		base := afero.NewMemMapFs()
		source := filepath.Join("stage", "owned", "directory.nfo")
		require.NoError(t, base.MkdirAll(source, 0o755))
		fs := &preflightMutationFS{Fs: base}
		stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: filepath.Join("library", "movie")}
		_, err := stage.installPaths([]string{source}, nil, "", "", nil)
		require.ErrorContains(t, err, "not a regular file")
		require.Empty(t, fs.mutations)
	})

	t.Run("destination parent is a file", func(t *testing.T) {
		base := afero.NewMemMapFs()
		source := filepath.Join("stage", "owned", "movie.nfo")
		blocker := filepath.Join("library", "blocked")
		target := filepath.Join(blocker, "movie", "movie.nfo")
		require.NoError(t, base.MkdirAll(filepath.Dir(source), 0o755))
		require.NoError(t, afero.WriteFile(base, source, []byte("staged"), 0o644))
		require.NoError(t, base.MkdirAll(filepath.Dir(blocker), 0o755))
		require.NoError(t, afero.WriteFile(base, blocker, []byte("not a directory"), 0o644))
		mutations := &preflightMutationFS{Fs: base}
		fs := &preflightStatFS{preflightMutationFS: mutations, faults: map[string]error{filepath.Clean(target): os.ErrNotExist}}
		stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: filepath.Join(blocker, "movie")}
		_, err := stage.installPaths([]string{source}, nil, "", "", nil)
		require.ErrorContains(t, err, "destination parent is not a directory")
		require.Empty(t, mutations.mutations)
	})

	t.Run("destination parent inspection error", func(t *testing.T) {
		base := afero.NewMemMapFs()
		source := filepath.Join("stage", "owned", "movie.nfo")
		parent := filepath.Join("library", "denied")
		require.NoError(t, base.MkdirAll(filepath.Dir(source), 0o755))
		require.NoError(t, afero.WriteFile(base, source, []byte("staged"), 0o644))
		mutations := &preflightMutationFS{Fs: base}
		fs := &preflightStatFS{preflightMutationFS: mutations, faults: map[string]error{filepath.Clean(parent): os.ErrPermission}}
		stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: parent}
		_, err := stage.installPaths([]string{source}, nil, "", "", nil)
		require.ErrorContains(t, err, "inspect artifact destination parent")
		require.Empty(t, mutations.mutations)
	})

	t.Run("missing filesystem root terminates parent walk", func(t *testing.T) {
		base := afero.NewMemMapFs()
		source := filepath.Join("stage", "owned", "movie.nfo")
		require.NoError(t, base.MkdirAll(filepath.Dir(source), 0o755))
		require.NoError(t, afero.WriteFile(base, source, []byte("staged"), 0o644))
		mutations := &preflightMutationFS{Fs: base}
		fs := &preflightStatFS{preflightMutationFS: mutations, faults: map[string]error{string(filepath.Separator): os.ErrNotExist}}
		stage := &artifactStage{fs: fs, root: filepath.Join("stage", "owned"), finalRoot: filepath.Join(string(filepath.Separator), "missing", "movie")}
		_, err := stage.installPaths([]string{source}, nil, "", "", nil)
		require.NoError(t, err)
	})
}

func TestPR260ResidualExecuteStagingFailureDoesNotPublish(t *testing.T) {
	base, root, source, sub, part, other, match := pr260FencedFiles(t, "execute-staging-fault")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "execute-staging-fault"}, match, dest)
	cmd.Organize.Skip = false
	cmd.Organize.MoveFiles = true
	fs := &pr260SourceMoveFaultFs{Fs: base, path: source}
	ledger := &dupGateCapturingRevertLog{}
	org := organizer.NewOrganizer(fs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)
	orch := &applyOrchImpl{fs: fs, revertLog: ledger, organizer: org}
	result, err := orch.Execute(context.Background(), cmd)
	require.ErrorContains(t, err, "source move denied")
	require.NotNil(t, result)
	require.Equal(t, "artifact_publication", result.FailedStep)
	require.True(t, result.PrePublication)
	require.Equal(t, OperationID("dup-gate-op"), result.OperationID)
	require.Len(t, ledger.failed, 1)
	require.True(t, ledger.failed[0].PrePublication)
	require.Equal(t, result.OperationID, ledger.failed[0].OperationID)
	pr260AssertRetained(t, base, source, sub, part, other)
	pr260AssertNoFinals(t, base, dest)
	pr260AssertStageGone(t, base, root)
}

func TestPR260ResidualMergeRejectsEscapedStagedPathWithoutChangingMovie(t *testing.T) {
	fs := afero.NewMemMapFs()
	movie := &models.Movie{ID: "MERGE-1", Title: "original"}
	stage := &artifactStage{fs: fs, root: "/stage", finalRoot: "/final"}
	original := models.FileMatchInfo{Path: "/incoming/movie.mp4", Name: "movie.mp4"}
	state := &applyPipelineState{movie: movie, artifact: stage, organizeResult: nil}
	state.organizeResult = &organizer.OrganizeResult{NewPath: "/elsewhere/movie.mp4"}
	orch := &applyOrchImpl{nfoGen: nfo.NewGenerator(fs, &nfo.Config{TemplateEngine: template.NewEngine()})}
	steps := &stepCompletion{}
	err := orch.stepMerge(ApplyCmd{Movie: movie, Match: original}, state, steps)
	require.ErrorContains(t, err, "escapes staging area")
	require.Same(t, movie, state.movie)
	require.Equal(t, "original", state.movie.Title)
	require.False(t, steps.Merged)
}
