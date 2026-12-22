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

func (f *pr260CountingArtifactFencer) WithApplyArtifactPublicationFence(ctx context.Context, cid string, gen int64, fn func(*models.Movie) error) error {
	atomic.AddInt32(&f.calls, 1)
	return f.MovieRepository.WithApplyArtifactPublicationFence(ctx, cid, gen, func(m *models.Movie) error {
		atomic.AddInt32(&f.callbacks, 1)
		return fn(m)
	})
}

func pr260FencedCounter(t *testing.T, db *database.DB) *pr260CountingArtifactFencer {
	real, ok := db.Repositories().MovieRepo.(*database.MovieRepository)
	require.True(t, ok && real != nil)
	return &pr260CountingArtifactFencer{MovieRepository: real}
}

func pr260FencedMovie(t *testing.T, db *database.DB, slug, posterURL string) models.Movie {
	t.Helper()
	a := models.Actress{FirstName: "Luna", LastName: "Fenced", Verified: true, Origin: "user"}
	m := models.Movie{ContentID: "pr260-fenced-" + slug, ID: "PR260-FENCED-" + strings.ToUpper(slug), Title: "Fenced Matrix Movie", Poster: models.PosterState{PosterURL: posterURL}, RenderDirty: true}
	g4NoErr(t, db.Create(&a).Error, db.Create(&m).Error, db.Model(&m).Association("Actresses").Replace([]models.Actress{a}))
	m.Actresses = []models.Actress{a}
	return m
}

func pr260FencedFiles(t *testing.T, slug string) (afero.Fs, string, string, string, string, string, models.FileMatchInfo) {
	t.Helper()
	fs, root := afero.NewOsFs(), t.TempDir()
	dir, base := filepath.Join(root, "incoming"), "PR260-"+strings.ToUpper(slug)
	src, sub, part, other := filepath.Join(dir, base+".mp4"), filepath.Join(dir, base+".srt"), filepath.Join(dir, base+"-cd2.mp4"), filepath.Join(dir, "do-not-touch.txt")
	g4WriteAll(t, fs, map[string]string{src: "video", sub: "subtitle", part: "part two", other: "unrelated"})
	return fs, root, src, sub, part, other, models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4"}
}

func pr260FencedCommand(movie *models.Movie, match models.FileMatchInfo, dest string, fencer *pr260CountingArtifactFencer, mode operationmode.OperationMode, skip, move bool, link organizer.LinkMode, download, generateNFO bool) ApplyCmd {
	return ApplyCmd{Movie: movie, PublicationFence: fencer, Match: match, DestPath: dest, Organize: OrganizeOptions{Skip: skip, MoveFiles: move, LinkMode: link, ForceUpdate: true}, Download: download, GenerateNFO: generateNFO, OperationMode: mode}
}

func pr260AssertStageGone(t *testing.T, fs afero.Fs, parent string) {
	t.Helper()
	for _, e := range g4Ok(afero.ReadDir(fs, parent)) {
		assert.False(t, strings.HasPrefix(e.Name(), ".javinizer-apply-"))
	}
}

func pr260AssertNoFinals(t *testing.T, fs afero.Fs, dest string) {
	t.Helper()
	if entries, err := afero.ReadDir(fs, dest); !os.IsNotExist(err) {
		require.True(t, err == nil && len(entries) == 0)
	}
}

func pr260AssertRetained(t *testing.T, fs afero.Fs, source, subtitle, multipart, unrelated string) {
	t.Helper()
	for _, p := range []string{source, subtitle, multipart, unrelated} {
		wfExist(t, fs, p)
	}
	assert.Equal(t, "unrelated", wfRead(t, fs, unrelated))
}

func pr260AssertRemoved(t *testing.T, fs afero.Fs, paths ...string) {
	t.Helper()
	for _, p := range paths {
		wfNoExist(t, fs, p)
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
		t.Skipf("%s unsupported: %v", mode, err)
		return false
	}
	require.NoError(t, os.Remove(probe))
	return true
}

func pr260ArtifactDB(t *testing.T) (*database.DB, string) {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "pr260-artifact.sqlite")
	db := g4OpenSQLite(t, dsn)
	t.Cleanup(func() { _ = db.Close() })
	return db, dsn
}

func pr260RealApply(fs afero.Fs, movie *models.Movie, media organizer.MediaFormatConfig, posterClient *http.Client, generateNFO bool) *applyOrchImpl {
	eng := template.NewEngine()
	org := organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, eng, nil)
	nc := nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true}
	gen := nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: nc.FilenameTemplate, FirstNameOrder: true, TemplateEngine: eng})
	var dl downloader.DownloaderInterface
	if posterClient != nil {
		dl = downloader.NewDownloader(posterClient, fs, &downloader.Config{DownloadPoster: true, MediaFormatConfig: media}, eng)
	}
	return newApplyOrchestrator(fs, org, dl, gen, ApplyConfig{NFONameCfg: nc}, eng, noOpRevertLog{}, nil, nil)
}

func pr260PosterBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 20, G: 40, B: 60, A: 255})
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, nil))
	return buf.Bytes()
}

func g4PR260Seed(t *testing.T, db *database.DB) (models.Movie, models.CreditCollision, models.Actress, models.Actress) {
	t.Helper()
	src, tgt := models.Actress{FirstName: "Source", LastName: "Identity", Verified: true, Origin: "scrape"}, models.Actress{FirstName: "Canonical", LastName: "Identity", Verified: true, Origin: "user"}
	mv := models.Movie{ContentID: "pr260-artifact", ID: "PR260-ARTIFACT", Title: "Artifact movie", Poster: models.PosterState{PosterURL: "http://poster.invalid/poster.jpg"}}
	g4NoErr(t, db.Create(&src).Error, db.Create(&tgt).Error, db.Create(&mv).Error)
	cr := models.MovieCredit{MovieContentID: mv.ContentID, ActressID: src.ID, CreditedName: "Source Identity", Origin: "scrape"}
	g4NoErr(t, db.Create(&cr).Error, db.Model(&mv).Association("Actresses").Replace([]models.Actress{src}))
	col := models.CreditCollision{CreditID: cr.ID, MovieContentID: mv.ContentID, Field: models.CreditFieldCreditedName, ReportedValue: "Source Identity", CanonicalValue: "Canonical Identity", Status: models.CollisionStatusOpen, Occurrences: 1}
	require.NoError(t, db.Create(&col).Error)
	mv.Actresses, mv.Credits = []models.Actress{src}, []models.MovieCredit{{MovieContentID: mv.ContentID, ActressID: src.ID, CreditedName: "Source Identity", Actress: &src}}
	return mv, col, src, tgt
}

func TestPR260RealArtifactFencedModes(t *testing.T) {
	poster := pr260PosterBytes(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(poster)
	}))
	defer srv.Close()
	media := organizer.MediaFormatConfig{PosterFormat: "<ACTRESS>-poster.jpg"}
	assertComplete := func(t *testing.T, fs afero.Fs, res *ApplyResult, finalRoot, title string) {
		require.True(t, res != nil && res.NFOPath != "" && len(res.DownloadPaths) > 0)
		for _, p := range append([]string{res.NFOPath}, res.DownloadPaths...) {
			rel := g4Ok(filepath.Rel(finalRoot, p))
			assert.True(t, !strings.Contains(p, ".javinizer-apply-") && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
			wfExist(t, fs, p)
		}
		assert.True(t, strings.Contains(wfRead(t, fs, res.NFOPath), title) && wfRead(t, fs, res.DownloadPaths[0]) == string(poster))
	}

	for _, tt := range []struct {
		name, kind string
		mode       operationmode.OperationMode
		skip, move bool
		link       organizer.LinkMode
	}{
		{"clean_organize_sidecars", "organize", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
		{"metadata_artwork_in_place", "metadata", operationmode.OperationModeMetadataArtwork, true, true, organizer.LinkModeNone},
		{"copy_retains_source", "copy", operationmode.OperationModeOrganize, false, false, organizer.LinkModeNone},
		{"hardlink_retains_source", "link", operationmode.OperationModeOrganize, false, false, organizer.LinkModeHard},
		{"symlink_retains_source", "link", operationmode.OperationModeOrganize, false, false, organizer.LinkModeSoft},
		{"failure_cleans_stage", "failure", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
		{"cancel_cleans_stage", "cancel", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
		{"stale_generation_open_collision", "stale", operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			fs, root, src, sub, part, other, match := pr260FencedFiles(t, tt.name)
			counter := pr260FencedCounter(t, db)
			if tt.kind == "stale" {
				mv, _, _, _ := g4PR260Seed(t, db)
				require.NoError(t, db.Model(&mv).Updates(map[string]any{"render_generation": 1, "render_dirty": true}).Error)
				mv.RenderGeneration, mv.RenderDirty = 0, true
				_, _ = pr260RealApply(fs, &mv, organizer.MediaFormatConfig{}, nil, false).Execute(context.Background(), pr260FencedCommand(&mv, match, filepath.Join(root, "library"), counter, operationmode.OperationModeOrganize, false, true, organizer.LinkModeNone, false, false))
				require.True(t, atomic.LoadInt32(&counter.calls) > 0 && g4Ok(db.Repositories().MovieRepo.FindByID(context.Background(), mv.ID)).RenderDirty)
				pr260AssertRetained(t, fs, src, sub, part, other)
				pr260AssertNoFinals(t, fs, filepath.Join(root, "library"))
				pr260AssertStageGone(t, fs, root)
				return
			}
			mv := pr260FencedMovie(t, db, tt.name, srv.URL+"/poster.jpg")
			finalRoot := filepath.Join(root, "library")
			if tt.kind == "metadata" {
				finalRoot = filepath.Dir(src)
			}
			if tt.kind == "link" && !pr260LinkSupported(t, tt.link, src) {
				return
			}
			if tt.kind == "failure" {
				mv.Poster.PosterURL = ""
				fail := true
				failOnce := func() error { fail = false; return errors.New("injected") }
				failing := &hookFS{
					Fs: fs,
					onCreate: func(n string) (afero.File, error) {
						if fail {
							return nil, failOnce()
						}
						return fs.Create(n)
					},
					onOpenFile: func(n string, fl int, m os.FileMode) (afero.File, error) {
						if fail && fl&os.O_CREATE != 0 && strings.Contains(filepath.Base(n), ".nfo") {
							return nil, failOnce()
						}
						return fs.OpenFile(n, fl, m)
					},
				}
				_, err := pr260RealApply(failing, &mv, media, nil, true).Execute(context.Background(), pr260FencedCommand(&mv, match, finalRoot, counter, tt.mode, tt.skip, tt.move, tt.link, false, true))
				require.True(t, err != nil && atomic.LoadInt32(&counter.calls) > 0)
				pr260AssertRetained(t, failing, src, sub, part, other)
				pr260AssertStageGone(t, failing, root)
				return
			}
			orch := pr260RealApply(fs, &mv, media, srv.Client(), true)
			orch.organizer = organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, MoveSubtitles: true, SubtitleExtensions: []string{".srt"}, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
			cmd := pr260FencedCommand(&mv, match, finalRoot, counter, tt.mode, tt.skip, tt.move, tt.link, true, true)
			if tt.kind == "cancel" {
				ctx, cancel := context.WithCancel(context.Background())
				orch.artifactPrepared = cancel
				_, err := orch.Execute(ctx, cmd)
				cancel()
				require.Error(t, err)
				pr260AssertRetained(t, fs, src, sub, part, other)
				pr260AssertNoFinals(t, fs, finalRoot)
				pr260AssertStageGone(t, fs, root)
				return
			}
			res := g4Ok(orch.Execute(context.Background(), cmd))
			require.True(t, atomic.LoadInt32(&counter.calls) > 0 && atomic.LoadInt32(&counter.callbacks) > 0)
			if tt.kind == "metadata" {
				assert.True(t, !res.Steps.Organized && res.OrganizeResult == nil)
				pr260AssertRetained(t, fs, src, sub, part, other)
				assertComplete(t, fs, res, filepath.Dir(src), mv.Title)
			} else {
				video := res.OrganizeResult.NewPath
				require.True(t, res.Steps.Organized && !strings.Contains(video, ".javinizer-apply-") && filepath.Base(video) == mv.ID+".mp4")
				wfExist(t, fs, video)
				assertComplete(t, fs, res, filepath.Dir(video), mv.Title)
				if tt.kind == "organize" {
					pr260AssertRemoved(t, fs, src, sub, part)
				} else {
					pr260AssertRetained(t, fs, src, sub, part, other)
				}
				if tt.kind == "organize" || tt.kind == "copy" {
					stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
					assert.True(t, wfRead(t, fs, filepath.Join(filepath.Dir(video), stem+".srt")) == "subtitle" && wfRead(t, fs, filepath.Join(filepath.Dir(video), stem+"-cd2.mp4")) == "part two")
				}
				if tt.kind == "link" {
					if tt.link == organizer.LinkModeHard {
						require.True(t, os.SameFile(g4OSStat(t, src), g4OSStat(t, video)))
					} else {
						require.NotZero(t, g4Ok(os.Lstat(video)).Mode()&os.ModeSymlink)
						target := g4Ok(os.Readlink(video))
						if !filepath.IsAbs(target) {
							target = filepath.Join(filepath.Dir(video), target)
						}
						require.Equal(t, filepath.Clean(src), filepath.Clean(target))
					}
				}
			}
			pr260AssertStageGone(t, fs, root)
		})
	}
}

func TestPR260InterleavingDeletionAndStagingEdges(t *testing.T) {
	t.Run("interleaving and deleted persisted movie", func(t *testing.T) {
		db, dsn := pr260ArtifactDB(t)
		mutDB := g4OpenSQLite(t, dsn)
		t.Cleanup(func() { _ = mutDB.Close() })
		mv, col, _, tgt := g4PR260Seed(t, db)
		base := afero.NewMemMapFs()
		var pubOrd, mutOrd int32
		entered, resume := make(chan struct{}), make(chan struct{})
		var once, relOnce sync.Once
		fs := &hookFS{Fs: base, onRename: func(o, n string) error {
			if !strings.Contains(n, string(filepath.Separator)+".javinizer-apply-") {
				once.Do(func() { close(entered) })
				<-resume
			}
			err := base.Rename(o, n)
			if err == nil {
				atomic.AddInt32(&pubOrd, 1)
			}
			return err
		}}
		src := "/incoming/PR260-ARTIFACT.mp4"
		wfWrite(t, fs, src, "video")
		match := models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: ".mp4", MovieID: mv.ID}
		media, poster := organizer.MediaFormatConfig{PosterFormat: "<ACTRESS>-poster.jpg"}, pr260PosterBytes(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(poster)
		}))
		defer srv.Close()
		mv.Poster.PosterURL = srv.URL + "/poster.jpg"
		eng := template.NewEngine()
		oldDir := g4Ok(organizer.NewOrganizer(fs, &organizer.Config{MediaFormatConfig: media, FolderFormat: "<ACTRESS>", FileFormat: "<ID>", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, eng, nil).PlanOrganize(context.Background(), organizer.OrganizeCmd{Match: match, Movie: &mv, DestDir: "/library", MoveFiles: true})).TargetDir
		oldNFO, oldPoster := filepath.Join(oldDir, nfo.ResolveNFOFilename(eng, &mv, nfo.NFONameConfig{FilenameTemplate: "<ACTRESS>.nfo", FirstNameOrder: true})), filepath.Join(oldDir, "Source Identity-poster.jpg")
		orch := pr260RealApply(fs, &mv, media, srv.Client(), true)
		orch.artifactPrepared = func() { once.Do(func() { close(entered) }); <-resume }
		done := make(chan error, 1)
		go func() {
			_, e := orch.Execute(context.Background(), ApplyCmd{Movie: &mv, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: match, DestPath: "/library", Organize: OrganizeOptions{MoveFiles: true}, Download: true, GenerateNFO: true, OperationMode: operationmode.OperationModeOrganize})
			done <- e
		}()
		<-entered
		resolved := make(chan error, 1)
		go func() {
			_, e := database.NewCollisionService(mutDB).Resolve(context.Background(), col.ID, models.CollisionResolutionReassign, tgt.ID)
			if e == nil {
				atomic.AddInt32(&mutOrd, 1)
			}
			resolved <- e
		}()
		release := func() { relOnce.Do(func() { close(resume) }) }
		select {
		case e := <-resolved:
			require.NoError(t, e)
		case <-time.After(3 * time.Second):
			release()
			require.NoError(t, <-resolved)
		}
		release()
		applyErr := <-done
		require.True(t, g4Ok(db.Repositories().MovieRepo.FindByID(context.Background(), mv.ID)).RenderDirty && atomic.LoadInt32(&mutOrd) > 0)
		if errors.Is(applyErr, database.ErrApplyPublicationStale) {
			pr260AssertRemoved(t, fs, oldNFO, oldPoster, oldDir)
		} else {
			require.True(t, applyErr == nil && atomic.LoadInt32(&pubOrd) < atomic.LoadInt32(&mutOrd))
		}

		db2, dsn2 := pr260ArtifactDB(t)
		mut2 := g4OpenSQLite(t, dsn2)
		t.Cleanup(func() { _ = mut2.Close() })
		mv2 := models.Movie{ContentID: "pr260-fca01-deleted", ID: "PR260-FCA01", Title: "Deleted", RenderGeneration: 3}
		require.NoError(t, db2.Create(&mv2).Error)
		fs2 := wfMemFS(t, map[string]string{"/incoming/PR260-FCA01.mp4": "source"})
		orch2 := pr260RealApply(fs2, &mv2, organizer.MediaFormatConfig{}, nil, true)
		ent2, res2 := make(chan struct{}), make(chan struct{})
		orch2.artifactPrepared = func() { close(ent2); <-res2 }
		done2 := make(chan error, 1)
		go func() {
			_, e := orch2.Execute(context.Background(), ApplyCmd{Movie: &mv2, PersistedMovie: true, PublicationFence: db2.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: "/incoming/PR260-FCA01.mp4", Name: "PR260-FCA01.mp4", Extension: ".mp4", MovieID: mv2.ID}, DestPath: "/library/FCA01", Organize: OrganizeOptions{MoveFiles: true}})
			done2 <- e
		}()
		<-ent2
		require.NoError(t, mut2.Where("content_id = ?", mv2.ContentID).Delete(&models.Movie{}).Error)
		close(res2)
		require.ErrorIs(t, <-done2, database.ErrNotFound)
		wfExist(t, fs2, "/incoming/PR260-FCA01.mp4")
		_, err := db2.Repositories().MovieRepo.FindByID(context.Background(), mv2.ID)
		require.ErrorIs(t, err, database.ErrNotFound)
	})

	t.Run("staging helpers move fault preflight and merge escape", func(t *testing.T) {
		for _, tc := range []struct {
			a, b string
			w    bool
		}{{"movie.mp4", "movie.srt", false}, {"movie.mp4", "movie.en.srt", false}, {"movie.mp4", "moviex.srt", false}, {"movie.mp4", "movie-cd2.mp4", true}, {"movie-cd1.mp4", "movie-cd2.mp4", false}, {"movie.mp4", "movie.txt", false}} {
			assert.Equal(t, tc.w, isStagedArtifactVideoSibling(tc.a, tc.b))
		}
		for _, ext := range []string{".mp4", ".mkv", ".avi", ".wmv", ".flv", ".mov", ".m4v", ".webm", ".mpg", ".mpeg", ".m2ts", ".ts"} {
			assert.True(t, isStagedArtifactVideoExtension(ext))
		}
		assert.False(t, isStagedArtifactVideoExtension(".txt"))
		for _, tc := range []struct{ s, w string }{{"movie-cd1", "movie"}, {"movie.cd2", "movie"}, {"movie_disc3", "movie"}, {"movie-part4", "movie"}, {"movie_pt5", "movie"}, {"movie-cd", ""}, {"movie-cdx", ""}, {"movie", ""}} {
			assert.Equal(t, tc.w, stagedArtifactMultipartRoot(tc.s))
		}
		assert.True(t, stagedArtifactSiblingName("movie.mp4", "target.mp4", "movie.srt") == "target.srt" && stagedArtifactSiblingName("movie.mp4", "target.mp4", "movie.en.srt") == "target.en.srt" && stagedArtifactSiblingName("movie.mp4", "target.mp4", "other.txt") == "other.txt")

		stageRoot, finalRoot, inRoot := filepath.Clean("/stage"), filepath.Clean("/final"), filepath.Clean("/incoming")
		assert.True(t, containsPath([]string{filepath.Join(stageRoot, "a"), filepath.Join(stageRoot, "b")}, filepath.Join(stageRoot, "..", "stage", "a")) && !containsPath([]string{filepath.Join(stageRoot, "a")}, filepath.Join(stageRoot, "b")))
		srcP, stgP := filepath.Join(filepath.Clean("/source"), "movie.mp4"), filepath.Join(stageRoot, "movie.mp4")
		fs := wfMemFS(t, map[string]string{srcP: "video"})
		require.NoError(t, copyArtifactFile(fs, srcP, stgP, 0o640))
		require.Error(t, copyArtifactFile(fs, filepath.Join(filepath.Clean("/source"), "missing.mp4"), filepath.Join(stageRoot, "missing.mp4"), 0o644))
		writeArtifactStageManifest(fs, stageRoot)
		stage := &artifactStage{fs: fs, root: stageRoot, finalRoot: finalRoot}
		assert.True(t, wfRead(t, fs, stgP) == "video" && g4Ok(stage.finalPath(stageRoot)) == finalRoot && g4Ok(stage.finalPath(filepath.Join(stageRoot, "sub", "movie.mp4"))) == filepath.Join(finalRoot, "sub", "movie.mp4") && g4Ok((&artifactStage{fs: fs, root: stageRoot, finalRoot: filepath.Join(inRoot, "final"), inPlace: true}).finalPath(filepath.Join(inRoot, "other", "movie.srt"))) == filepath.Join(inRoot, "other", "movie.srt"))
		_, err := stage.finalPath(filepath.Join(filepath.Clean("/outside"), "movie.mp4"))
		require.Error(t, err)
		stage.cleanup()
		wfNoExist(t, fs, stageRoot)

		for _, withLedger := range []bool{false, true} {
			base, root, src, sub, part, other, match := pr260FencedFiles(t, "move-fault")
			dest := filepath.Join(root, "published")
			mfs := &hookFS{Fs: base, onRename: func(o, n string) error {
				if filepath.Clean(o) == filepath.Clean(src) {
					return errors.New("pr260: source move denied")
				}
				return base.Rename(o, n)
			}}
			mv := &models.Movie{ContentID: "move-fault"}
			cmd := pr260ArtifactFailureCommand(mv, match, dest)
			cmd.Organize.Skip, cmd.Organize.MoveFiles = false, true
			orch := &applyOrchImpl{fs: mfs, organizer: organizer.NewOrganizer(mfs, &organizer.Config{FolderFormat: "movie", FileFormat: "movie", RenameFile: true, OperationMode: operationmode.OperationModeOrganize}, template.NewEngine(), nil)}
			var ledger *dupGateCapturingRevertLog
			if withLedger {
				ledger = &dupGateCapturingRevertLog{}
				orch.revertLog = ledger
			}
			res, err := orch.Execute(context.Background(), cmd)
			require.True(t, err != nil && res.FailedStep == "artifact_publication" && res.PrePublication && res.Movie == mv)
			if withLedger {
				require.True(t, len(ledger.failed) == 1 && ledger.failed[0].PrePublication && res.OperationID == "dup-gate-op")
			}
			pr260AssertNoFinals(t, base, dest)
			pr260AssertRetained(t, base, src, sub, part, other)
			pr260AssertStageGone(t, base, root)
		}

		probeFS := func(base afero.Fs, faults map[string]error) (*hookFS, *[]string) {
			var muts []string
			return &hookFS{
				Fs: base, onMkdirAll: func(p string, m os.FileMode) error { muts = append(muts, p); return base.MkdirAll(p, m) },
				onRemove: func(p string) error { muts = append(muts, p); return base.Remove(p) },
				onRename: func(a, b string) error { muts = append(muts, a); return base.Rename(a, b) },
				onStat: func(n string) (os.FileInfo, error) {
					if e, ok := faults[filepath.Clean(n)]; ok {
						return nil, e
					}
					return base.Stat(n)
				},
			}, &muts
		}
		srcNFO, blk, denied := filepath.Join("stage", "owned", "movie.nfo"), filepath.Join("library", "blocked"), filepath.Join("library", "denied")
		nonRegFS := afero.NewMemMapFs()
		require.NoError(t, nonRegFS.MkdirAll(filepath.Join("stage", "owned", "dir.nfo"), 0o755))
		for _, tc := range []struct {
			base    afero.Fs
			faults  map[string]error
			src, fn string
			wantErr string
		}{
			{afero.NewMemMapFs(), nil, filepath.Join("stage", "owned", "missing.nfo"), filepath.Join("library", "movie"), "inspect staged artifact"},
			{nonRegFS, nil, filepath.Join("stage", "owned", "dir.nfo"), filepath.Join("library", "movie"), "not a regular file"},
			{wfMemFS(t, map[string]string{srcNFO: "s", blk: "f"}), map[string]error{filepath.Clean(filepath.Join(blk, "movie", "movie.nfo")): os.ErrNotExist}, srcNFO, filepath.Join(blk, "movie"), "destination parent is not a directory"},
			{wfMemFS(t, map[string]string{srcNFO: "s"}), map[string]error{filepath.Clean(denied): os.ErrPermission}, srcNFO, denied, "inspect artifact destination parent"},
			{wfMemFS(t, map[string]string{srcNFO: "s"}), map[string]error{string(filepath.Separator): os.ErrNotExist}, srcNFO, filepath.Join(string(filepath.Separator), "missing", "movie"), ""},
		} {
			pfs, muts := probeFS(tc.base, tc.faults)
			_, err := (&artifactStage{fs: pfs, root: filepath.Join("stage", "owned"), finalRoot: tc.fn}).installPaths([]string{tc.src}, nil, "", "", nil)
			if tc.wantErr != "" {
				require.True(t, err != nil && strings.Contains(err.Error(), tc.wantErr) && len(*muts) == 0)
			} else {
				require.NoError(t, err)
			}
		}

		mvE := &models.Movie{ID: "MERGE-1", Title: "original"}
		st := &applyPipelineState{movie: mvE, artifact: &artifactStage{fs: afero.NewMemMapFs(), root: "/stage", finalRoot: "/final"}, organizeResult: &organizer.OrganizeResult{NewPath: "/elsewhere/movie.mp4"}}
		steps := &stepCompletion{}
		err = (&applyOrchImpl{nfoGen: nfo.NewGenerator(st.artifact.fs, &nfo.Config{TemplateEngine: template.NewEngine()})}).stepMerge(ApplyCmd{Movie: mvE, Match: models.FileMatchInfo{Path: "/in/m.mp4", Name: "m.mp4"}}, st, steps)
		require.True(t, err != nil && strings.Contains(err.Error(), "escapes staging area") && st.movie == mvE && !steps.Merged)
	})
}
