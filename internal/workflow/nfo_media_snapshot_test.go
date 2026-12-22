package workflow

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/template"
)

type capturingDownloader struct {
	cmd     downloader.DownloadCmd
	outcome *downloader.DownloadOutcome
}

func (d *capturingDownloader) Download(_ context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	d.cmd = cmd
	return d.outcome, nil
}

type g4CastGateOrganizer struct {
	noopPlanOrganizer
	calls int
	fs    afero.Fs
}

func (o *g4CastGateOrganizer) Organize(_ context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	o.calls++
	return nil, o.fs.Rename(cmd.Match.Path, "/mutated.mp4")
}

type stubBatchOpRepo struct {
	hookJournalRepo
	onFindByBatchJobID func(context.Context, string) ([]models.BatchFileOperation, error)
}

func (r *stubBatchOpRepo) FindByBatchJobID(ctx context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
	return r.onFindByBatchJobID(ctx, batchJobID)
}

func TestScrapedMediaSnapshotAndUpdateRevert(t *testing.T) {
	assert.Nil(t, snapshotScrapedMedia(nil))
	var nilSnap *scrapedMediaSnapshot
	m0 := &models.Movie{ID: "T-4", Title: "Existing"}
	assert.True(t, nilSnap.overlay(nil) == nil && assert.Equal(t, m0, nilSnap.overlay(m0)))

	mv := &models.Movie{
		Poster: models.PosterState{CoverURL: "cover", PosterURL: "poster", CroppedPosterURL: "cropped", ShouldCropPoster: true}, TrailerURL: "trailer",
		Screenshots: []string{"shot-1"}, Actresses: []models.Actress{{JapaneseName: "女優", ThumbURL: "thumb", Translations: []models.ActressTranslation{{DisplayName: "name"}}}},
	}
	snap := snapshotScrapedMedia(mv)
	mv.Screenshots[0], mv.Actresses[0].ThumbURL, mv.Actresses[0].Translations[0].DisplayName = "x", "x", "x"
	require.True(t, snap != nil && snap.Screenshots[0] == "shot-1" && snap.Actresses[0].ThumbURL == "thumb" && snap.Actresses[0].Translations[0].DisplayName == "name" && snap.CoverURL == "cover" && snap.ShouldCropPoster)

	dl := (&scrapedMediaSnapshot{
		CoverURL: "nc", PosterURL: "np", CroppedPosterURL: "ncr", ShouldCropPoster: true, TrailerURL: "nt", Screenshots: []string{"ns"},
		Actresses: []models.Actress{{JapaneseName: "桜花", FirstName: "Scraped", LastName: "Name", ThumbURL: "nt"}, {JapaneseName: "新規", FirstName: "Fresh", LastName: "Only", ThumbURL: "ft"}},
	}).overlay(&models.Movie{
		ID: "T-1", Title: "Merged", Poster: models.PosterState{CoverURL: "oc", PosterURL: "op", CroppedPosterURL: "ocr"}, TrailerURL: "ot", Screenshots: []string{"os"},
		Actresses: []models.Actress{{JapaneseName: "桜花", FirstName: "Merged", LastName: "Name", ThumbURL: "ot"}, {JapaneseName: "NFOのみ", ThumbURL: "ont"}},
	})
	require.True(t, dl.Title == "Merged" && dl.Poster.CoverURL == "nc" && dl.Poster.ShouldCropPoster && dl.TrailerURL == "nt" && len(dl.Actresses) == 3 && dl.Actresses[0].FirstName == "Merged" && dl.Actresses[0].ThumbURL == "nt" && dl.Actresses[1].ThumbURL == "" && dl.Actresses[2].ThumbURL == "ft")

	scraped := []models.Actress{{JapaneseName: "同名", DMMID: 1, ThumbURL: "wrong"}, {JapaneseName: "同名", DMMID: 2, ThumbURL: "right"}}
	res := overlayActressThumbs([]models.Actress{{JapaneseName: "同名", DMMID: 2}}, scraped)
	res[1].ThumbURL = "mut"
	assert.True(t, len(res) == 2 && res[0].ThumbURL == "right" && res[1].DMMID == 1 && scraped[0].ThumbURL == "wrong")
	unres := &models.Movie{Credits: []models.MovieCredit{{CreditedName: "Unresolved"}}}
	credits, ok := snapshotScrapedMedia(unres).overlay(unres).RenderingCredits()
	require.True(t, ok && credits[0].Actress == nil)

	anchor, replaced, created := "/source/T-16.mp4", "/source/T-16-fanart.jpg", "/source/T-16-trailer.mp4"
	fs := wfMemFS(t, map[string]string{anchor: "video", replaced: "old cover", created: "new trailer"})
	gen := g4Ok(json.Marshal(models.GeneratedFilesJSON{Delete: []string{created}}))
	op := models.BatchFileOperation{ID: 1600, BatchJobID: "job-016", MovieID: "T-16", OriginalPath: anchor, OperationType: models.OperationTypeUpdate, RevertStatus: models.RevertStatusApplied, GeneratedFiles: string(gen)}
	var txCalls int
	repo := &stubBatchOpRepo{
		onFindByBatchJobID: func(_ context.Context, batchJobID string) ([]models.BatchFileOperation, error) {
			require.Equal(t, "job-016", batchJobID)
			return []models.BatchFileOperation{op}, nil
		},
		hookJournalRepo: hookJournalRepo{
			onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
				require.Equal(t, uint(1600), id)
				return &op, nil
			},
			onUpdateJournalInTx: func(_ context.Context, id uint, fn database.JournalUpdateFn) error {
				txCalls++
				require.Equal(t, op.ID, id)
				next, p, err := fn(&models.BatchFileOperation{ID: op.ID, GeneratedFiles: op.GeneratedFiles, RevertStatus: op.RevertStatus})
				if err == nil {
					require.True(t, p && next.UndoStarted)
					op.GeneratedFiles = models.MarshalLedgerJSON(next)
				}
				return err
			},
			onUpdateRevertStatus: func(_ context.Context, id uint, status models.RevertStatusEnum) error {
				require.Equal(t, uint(1600), id)
				require.Equal(t, models.RevertStatusReverted, status)
				return nil
			},
		},
	}
	require.Equal(t, 1, g4Ok(history.NewReverter(fs, repo).RevertScrape(context.Background(), "job-016", "T-16")).Succeeded)
	require.Equal(t, 1, txCalls)
	wfNoExist(t, fs, created)
	assert.Equal(t, "old cover", wfRead(t, fs, replaced))

	var req atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { req.Add(1); _, _ = w.Write([]byte("rep")) }))
	defer srv.Close()
	failedPath := "/output/T-17-fanart.jpg"
	baseFS := wfMemFS(t, map[string]string{failedPath: "critical old"})
	_, err := downloader.NewDownloader(srv.Client(), &hookFS{Fs: baseFS, onRename: func(o, n string) error {
		if _, e := baseFS.Stat(n); e == nil {
			return errors.New("blocked")
		}
		return baseFS.Rename(o, n)
	}}, &downloader.Config{DownloadCover: true, MediaFormatConfig: organizer.MediaFormatConfig{FanartFormat: "<ID>-fanart.jpg"}}, nil).Download(context.Background(), downloader.DownloadCmd{Movie: &models.Movie{ID: "T-17", Poster: models.PosterState{CoverURL: srv.URL + "/c.jpg"}}, DestDir: "/output", OverwriteExistingMedia: true, Dedup: &sync.Map{}})
	require.True(t, err != nil && req.Load() == 1 && wfRead(t, baseFS, failedPath) == "critical old")
}

func TestNFOCastAmbiguityAndCreditProjection(t *testing.T) {
	for _, fenced := range []bool{false, true} {
		db, _ := pr260ArtifactDB(t)
		a := models.Actress{FirstName: "Canonical", Verified: true}
		mv := models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Title", RenderGeneration: 7, RenderDirty: true}
		g4NoErr(t, db.Create(&a).Error, db.Create(&mv).Error, db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: a.ID, Origin: "user", OverrideName: "Current Alias", UserOverride: true}).Error, db.Model(&mv).Association("Actresses").Replace([]models.Actress{a}))
		snap := g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID))
		files := map[string]string{"/in/CAST-001.mp4": "vid", "/in/CAST-001.nfo": `<movie><id>CAST-001</id><title>Keep</title><actor><name>Prior Alias</name></actor></movie>`, "/in/poster.jpg": "art"}
		fs, eng := wfMemFS(t, files), template.NewEngine()
		org := &g4CastGateOrganizer{fs: fs}
		log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "amb", fs, eng, nil)
		cmd := ApplyCmd{Movie: snap, PersistedMovie: true, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4", MovieID: mv.ID}, DestPath: "/in", Organize: OrganizeOptions{Skip: fenced, MoveFiles: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeInPlace}
		if fenced {
			cmd.PublicationFence = db.Repositories().MovieRepo.(database.ApplyPublicationFencer)
		}
		res, err := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true}), ApplyConfig{}, eng, log, nil, nil).Execute(t.Context(), cmd)
		var amb *nfo.CastAmbiguityError
		require.True(t, errors.As(err, &amb) && res.PrePublication && res.FailedStep == "merge" && !res.Steps.Merged && org.calls == 0)
		for p, b := range files {
			require.Equal(t, b, wfRead(t, fs, p))
		}
		wfNoExist(t, fs, "/mutated.mp4")
		var rows []models.BatchFileOperation
		require.NoError(t, db.Find(&rows).Error)
		if fenced {
			require.True(t, len(rows) == 1 && rows[0].NewPath == "" && rows[0].RevertStatus != models.RevertStatusFailed)
		} else {
			require.Empty(t, rows)
		}
		require.Equal(t, snap.Credits, g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID)).Credits)
	}

	orig := `<movie><id>CAST-001</id><title>Keep</title><actor><name>Prior Alias</name><javinizer-credit version="1" selection="override" movie="cast001" credit="1"/></actor></movie>`
	fs := wfMemFS(t, map[string]string{"/in/CAST-001.mp4": "v", "/in/CAST-001.nfo": orig})
	org := &g4CastGateOrganizer{fs: fs}
	res, err := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "<ID>.nfo"}), ApplyConfig{}, nil, nil, nil, nil).Execute(t.Context(), ApplyCmd{Movie: &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "T"}, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4"}, DestPath: "/out", Organize: OrganizeOptions{MoveFiles: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}})
	var amb *nfo.CastAmbiguityError
	require.True(t, errors.As(err, &amb) && res.PrePublication && org.calls == 0 && wfRead(t, fs, "/in/CAST-001.nfo") == orig)

	nfoBody := `<movie><id>CAST-001</id><title>Keep</title><actor><name>Unclassified Alias</name></actor></movie>`
	fsD := wfMemFS(t, map[string]string{"/in/CAST-001.nfo": nfoBody, "/in/CAST-001.mp4": "v"})
	gen, dl, ledger := &dupGateCountingNFOGen{stubNFOGen: stubNFOGen{merger: nfo.NewGenerator(fsD, &nfo.Config{FilenameTemplate: "<ID>.nfo"})}}, &dupGateCountingDownloader{}, &dupGateCapturingRevertLog{}
	orchD := newApplyOrchestrator(fsD, &stubOrganizer{result: dupGateSkippedResult()}, dl, gen, ApplyConfig{}, nil, ledger, nil, nil)
	mvD := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "T", Credits: []models.MovieCredit{{Origin: "user", CreditedName: "Current"}}}
	cmdD := ApplyCmd{Movie: mvD, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4"}, DestPath: "/dest", Organize: OrganizeOptions{ForceUpdate: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, Download: true}
	blocked, err := orchD.Execute(t.Context(), cmdD)
	require.True(t, errors.As(err, &amb) && blocked.PrePublication && len(ledger.completed) == 0 && len(ledger.failed) == 0)
	cmdD.Movie = mvD.Clone()
	cmdD.Movie.Credits = nil
	ctrl := g4Ok(orchD.Execute(t.Context(), cmdD))
	require.True(t, ctrl.OrganizeResult.DuplicateSkipped && ctrl.NFOPath == "" && gen.calls.Load() == 0 && dl.calls.Load() == 0 && len(ledger.completed) == 1 && wfRead(t, fsD, "/in/CAST-001.nfo") == nfoBody)

	linked := `<movie><id>CAST-001</id><title>Old</title><actor><name>Old Alias</name><javinizer-credit version="1" selection="override" movie="cast001" credit="42"/></actor></movie>`
	fsC := wfMemFS(t, map[string]string{"/movie.nfo": linked})
	raw := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Fresh", Credits: []models.MovieCredit{{CreditedName: "Reported"}}}
	cres := g4Ok(newCompareOrchestrator(fsC, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: raw}}, nil).Execute(t.Context(), CompareCmd{MovieID: raw.ID, NFOPath: "/movie.nfo", ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}))
	links, ok := cres.NFOData.NFOActorLinks()
	require.True(t, ok && len(links[0]) == 1 && cres.Movie.Actresses[0].FirstName == "Old" && wfRead(t, fsC, "/movie.nfo") == linked)
	require.ErrorAs(t, nfo.NewGenerator(fsC, &nfo.Config{FilenameTemplate: "movie.nfo"}).MergeWithExistingNFO(raw, nfo.MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/movie.mp4"}, ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}).Err, &amb)
	fsC2 := wfMemFS(t, map[string]string{"/movie.nfo": `<movie><id>CAST-001</id><title>Old</title><actor><name>Prior Alias</name></actor></movie>`})
	_, err = newCompareOrchestrator(fsC2, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: &models.Movie{ID: "CAST-001", ContentID: "cast001", Credits: []models.MovieCredit{{CreditedName: "R", Origin: "user"}}}}}, nil).Execute(t.Context(), CompareCmd{MovieID: "CAST-001", NFOPath: "/movie.nfo", ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true})
	require.True(t, errors.Is(err, ErrMergeFailed) && errors.As(err, &amb))

	for _, overwrite := range []bool{false, true} {
		for _, sel := range []string{"override", "credited", "unedited"} {
			useCred, edited := sel == "credited", sel != "unedited"
			var mu sync.Mutex
			var reqs []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				reqs = append(reqs, r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "image/jpeg")
				_, _ = w.Write([]byte("img"))
			}))
			db, _ := pr260ArtifactDB(t)
			ident := models.Actress{FirstName: "Canonical", LastName: "Person", JapaneseName: "正名", ThumbURL: srv.URL + "/fresh.jpg", Verified: true, Origin: "user"}
			hid, ext := models.Actress{FirstName: "Hidden", LastName: "Person", Verified: true, Origin: "user"}, models.Actress{FirstName: "New", LastName: "Face", Verified: true, Origin: "user"}
			mv := models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Syn", RenderGeneration: 7, RenderDirty: true}
			g4NoErr(t, db.Create(&ident).Error, db.Create(&mv).Error)
			wantName := "Selected Alias"
			cr := models.MovieCredit{MovieContentID: mv.ContentID, ActressID: ident.ID, CreditedName: "Reported Alias", OverrideName: wantName, UserOverride: true, Origin: "user", OrderPinned: true}
			if useCred {
				cr.UserOverride, cr.OverrideName, wantName = false, "", "Reported Alias"
			} else if !edited {
				cr.UserOverride, cr.OverrideName, cr.Origin, cr.OrderPinned, wantName = false, "", "", false, "Canonical Person"
			}
			require.NoError(t, db.Create(&cr).Error)
			cast := []models.Actress{ident}
			if edited {
				g4NoErr(t, db.Create(&hid).Error, db.Create(&ext).Error,
					db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: hid.ID, CreditedName: "Hidden Person", Suppressed: true, Origin: "user", OrderIndex: 1}).Error,
					db.Create(&models.MovieCredit{MovieContentID: mv.ContentID, ActressID: ext.ID, CreditedName: "New Face", OrderIndex: 2}).Error)
				cast = append(cast, ext)
			}
			require.NoError(t, db.Model(&mv).Association("Actresses").Replace(cast))
			snap := g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID))
			exNFO := fmt.Sprintf(`<movie><title>Existing</title><id>CAST-001</id><actor><name>Canonical Person</name><thumb>%s/stale.jpg</thumb></actor><actor><name>Hidden Person</name></actor><actor><name>New Face</name><thumb>%s/new.jpg</thumb></actor></movie>`, srv.URL, srv.URL)
			if !edited {
				exNFO = strings.ReplaceAll(exNFO, `<actor><name>Hidden Person</name></actor>`, "")
			}
			pfs := wfMemFS(t, map[string]string{"/in/CAST-001.mp4": "v", "/in/CAST-001.nfo": exNFO})
			app := config.DefaultConfig(nil, nil)
			app.Metadata.NFO.Feature.UseCreditedName, app.Metadata.NFO.Format.FirstNameOrder, app.Metadata.NFO.Format.FilenameTemplate, app.Metadata.NFO.Feature.IncludeActressImages = useCred, true, "<ID>.nfo", true
			app.Output.Download.DownloadActress, app.Output.Download.DownloadPoster, app.Output.Download.DownloadCover = true, false, false
			app.Output.MediaFormat.ActressFolder, app.Output.MediaFormat.ActressFormat = ".actors", "<ACTRESS>.jpg"
			nc, eng := nfo.NFONameConfigFromAppConfig(app), template.NewEngine()
			log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "cc", pfs, eng, nil)
			orch := newApplyOrchestrator(pfs, nil, downloader.NewDownloader(srv.Client(), pfs, downloader.ConfigFromAppConfig(app, nc), eng), nfo.NewGenerator(pfs, nfo.ConfigFromAppConfig(app, nc)), ApplyConfig{DisplayTitle: "<ID> <ACTORS>", NFONameCfg: nc}, eng, log, nil, nil)
			r := g4Ok(orch.Execute(t.Context(), ApplyCmd{Movie: snap, PersistedMovie: true, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4", Extension: ".mp4", MovieID: mv.ID}, DestPath: "/in", Organize: OrganizeOptions{Skip: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, Download: true, OverwriteExistingMedia: overwrite, OperationMode: operationmode.OperationModeInPlace}))
			srv.Close()
			body := wfRead(t, pfs, r.NFOPath)
			var rendered nfo.Movie
			require.NoError(t, xml.Unmarshal([]byte(body), &rendered))
			require.True(t, len(rendered.Actors) == 2 && rendered.Actors[0].Name == wantName && rendered.Actors[1].Name == "New Face" && !strings.Contains(body, "Hidden Person") && wfRead(t, pfs, filepath.Join("/in/.actors", wantName+".jpg")) == "img")
			require.Equal(t, !overwrite, g4Ok(afero.Exists(pfs, "/in/.actors/New Face.jpg")))
			wantReqs := map[bool][]string{false: {"/fresh.jpg", "/new.jpg"}, true: {"/fresh.jpg"}}[overwrite]
			require.ElementsMatch(t, wantReqs, reqs)
			require.Len(t, g4Ok(db.Repositories().MovieRepo.FindByID(t.Context(), mv.ID)).Credits, map[bool]int{false: 1, true: 3}[edited])
		}
	}
}

func g4NFOSnapshotReadProbe(t *testing.T, expected string) (afero.Fs, afero.Fs, string, *[]string) {
	t.Helper()
	correct, foreign := filepath.Join(string(filepath.Separator), "correct.nfo"), filepath.Join(string(filepath.Separator), "foreign.nfo")
	base := wfMemFS(t, map[string]string{correct: "intended snapshot", foreign: "wrong volume"})
	var reads []string
	return base, &hookFS{Fs: base, onOpen: func(p string) (afero.File, error) {
		reads = append(reads, p)
		if p == expected {
			return base.Open(correct)
		}
		return base.Open(foreign)
	}}, foreign, &reads
}

func checkNFONativeSnapshotPath(t *testing.T, input, expected string) {
	t.Helper()
	base, fs, foreign, reads := g4NFOSnapshotReadProbe(t, expected)
	got := readNFOSnapshot(logging.GlobalLogger(), fs, input)
	require.True(t, assert.Equal(t, []string{expected}, *reads) && got.FoundPath == expected && got.Content == "intended snapshot" && wfRead(t, base, foreign) == "wrong volume")
}

func TestNFONativeSnapshotPathCompatibility(t *testing.T) {
	for _, p := range []string{filepath.Join(t.TempDir(), "movie.nfo"), filepath.Join("relative", "movie.nfo"), filepath.Join(string(filepath.Separator), "virtual", "movie.nfo")} {
		expected := g4Ok(fsutil.CanonicalizePath(p))
		if filepath.IsAbs(p) {
			expected = filepath.Clean(p)
		}
		checkNFONativeSnapshotPath(t, p, expected)
	}
}

func checkNFONativeCapturePersistence(t *testing.T, source, path string) {
	t.Helper()
	_, fs, _, _ := g4NFOSnapshotReadProbe(t, filepath.Clean(path))
	rec := &models.BatchFileOperation{ID: 55, OriginalPath: source, RevertStatus: models.RevertStatusApplied}
	var findCalls, updateCalls int
	repo := &hookJournalRepo{
		onFindByID: func(_ context.Context, id uint) (*models.BatchFileOperation, error) {
			findCalls++
			require.Equal(t, uint(55), id)
			return rec, nil
		},
		onUpdateNonJournalFields: func(_ context.Context, g *models.BatchFileOperation) error {
			updateCalls++
			require.Equal(t, filepath.Clean(path), g.NFOPath)
			require.Equal(t, "intended snapshot", g.NFOSnapshot)
			require.Equal(t, source, g.OriginalPath)
			return nil
		},
	}
	log := NewDBRevertLog(repo, nil, "native-snapshot", fs, nil, nil)
	log.(*dbRevertLog).resolveNFOPath = func(string, *models.Movie, nfo.NFONameConfig, string, template.EngineInterface) (string, []string) {
		return path, nil
	}
	log.CaptureSnapshot(t.Context(), "55", ApplyCmd{Movie: &models.Movie{ID: "MOVIE"}, Match: models.FileMatchInfo{Path: source}})
	require.True(t, findCalls == 1 && updateCalls == 1 && rec.NFOPath == filepath.Clean(path) && rec.NFOSnapshot == "intended snapshot")
}

func TestNFONativeSnapshotCapturePersistsPath(t *testing.T) {
	root := t.TempDir()
	checkNFONativeCapturePersistence(t, filepath.Join(root, "movie.mp4"), filepath.Join(root, "movie.nfo"))
}

func TestCaptureSnapshotFallsBackAfterPreferredNFOReadFailure(t *testing.T) {
	ctx := context.Background()
	db, _ := pr260ArtifactDB(t)
	realRepo, jWrites := database.NewBatchFileOperationRepository(db), 0
	repo := &hookJournalRepo{BatchFileOperationRepositoryInterface: realRepo, onUpdateJournalInTx: func(c context.Context, id uint, fn database.JournalUpdateFn) error {
		jWrites++
		return realRepo.UpdateJournalInTx(c, id, fn)
	}}
	dir := filepath.Join(t.TempDir(), "source")
	pref, leg := filepath.Join(dir, "Preferred.nfo"), filepath.Join(dir, "SNAP-001.nfo")
	prefBody, legBody := "<movie><title>Preferred</title></movie>", "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n<movie>\r\n  <title>Legacy &amp; original</title>\r\n</movie>\r\n"
	base, reads := wfMemFS(t, map[string]string{pref: prefBody, leg: legBody}), []string(nil)
	fs := &hookFS{Fs: base, onOpen: func(n string) (afero.File, error) {
		reads = append(reads, n)
		if filepath.Clean(n) == pref {
			return nil, &os.PathError{Op: "open", Path: n, Err: os.ErrPermission}
		}
		return base.Open(n)
	}}
	log := NewDBRevertLog(repo, &RevertLogConfig{AllowRevert: true, NFOCfg: &nfo.Config{FilenameTemplate: "<TITLE>.nfo"}}, "snap-fb", fs, template.NewEngine(), nil)
	cmd := ApplyCmd{Movie: &models.Movie{ID: "SNAP-001", Title: "Preferred"}, Match: models.FileMatchInfo{Path: filepath.Join(dir, "SNAP-001.mp4"), MovieID: "SNAP-001"}, Organize: OrganizeOptions{Skip: true}, DestPath: dir}
	opID := g4Ok(log.Begin(ctx, cmd))
	before := g4OpRow(t, repo, opID)
	log.CaptureSnapshot(ctx, opID, cmd)
	after := g4OpRow(t, repo, opID)
	require.True(t, assert.Equal(t, []string{pref, leg}, reads) && after.NFOSnapshot == legBody && after.NFOPath == leg && after.GeneratedFiles == before.GeneratedFiles && jWrites == 0 && after.RevertStatus == before.RevertStatus && wfRead(t, base, pref) == prefBody && wfRead(t, base, leg) == legBody)
}
