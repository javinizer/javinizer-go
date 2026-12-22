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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/history"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestSnapshotScrapedMedia_DeepCopiesURLCollections(t *testing.T) {
	movie := &models.Movie{
		Poster:      models.PosterState{CoverURL: "cover", PosterURL: "poster", CroppedPosterURL: "cropped", ShouldCropPoster: true},
		TrailerURL:  "trailer",
		Screenshots: []string{"shot-1"},
		Actresses:   []models.Actress{{JapaneseName: "女優", ThumbURL: "thumb", Translations: []models.ActressTranslation{{DisplayName: "name"}}}},
	}
	snapshot := snapshotScrapedMedia(movie)
	movie.Screenshots[0] = "changed"
	movie.Actresses[0].ThumbURL = "changed"
	movie.Actresses[0].Translations[0].DisplayName = "changed"

	require.NotNil(t, snapshot)
	assert.Equal(t, "shot-1", snapshot.Screenshots[0])
	assert.Equal(t, "thumb", snapshot.Actresses[0].ThumbURL)
	assert.Equal(t, "name", snapshot.Actresses[0].Translations[0].DisplayName)
	assert.Equal(t, "cover", snapshot.CoverURL)
	assert.True(t, snapshot.ShouldCropPoster)
}

func TestScrapedMediaSnapshot_OverlayKeepsMergedMetadataAndUsesScrapedURLs(t *testing.T) {
	merged := &models.Movie{
		ID:          "TEST-001",
		Title:       "Merged title",
		Poster:      models.PosterState{CoverURL: "old-cover", PosterURL: "old-poster", CroppedPosterURL: "old-cropped"},
		TrailerURL:  "old-trailer",
		Screenshots: []string{"old-shot"},
		Actresses: []models.Actress{
			{JapaneseName: "桜花", FirstName: "Merged", LastName: "Name", ThumbURL: "old-thumb"},
			{JapaneseName: "NFOのみ", ThumbURL: "old-nfo-thumb"},
		},
	}
	snapshot := &scrapedMediaSnapshot{
		CoverURL:         "new-cover",
		PosterURL:        "new-poster",
		CroppedPosterURL: "new-cropped",
		ShouldCropPoster: true,
		TrailerURL:       "new-trailer",
		Screenshots:      []string{"new-shot"},
		Actresses: []models.Actress{
			{JapaneseName: "桜花", FirstName: "Scraped", LastName: "Name", ThumbURL: "new-thumb"},
			{JapaneseName: "新規", FirstName: "Fresh", LastName: "Only", ThumbURL: "fresh-thumb"},
		},
	}

	downloadMovie := snapshot.overlay(merged)
	require.NotNil(t, downloadMovie)
	assert.Equal(t, "TEST-001", downloadMovie.ID)
	assert.Equal(t, "Merged title", downloadMovie.Title)
	assert.Equal(t, "new-cover", downloadMovie.Poster.CoverURL)
	assert.Equal(t, "new-poster", downloadMovie.Poster.PosterURL)
	assert.Equal(t, "new-cropped", downloadMovie.Poster.CroppedPosterURL)
	assert.True(t, downloadMovie.Poster.ShouldCropPoster)
	assert.Equal(t, "new-trailer", downloadMovie.TrailerURL)
	assert.Equal(t, []string{"new-shot"}, downloadMovie.Screenshots)
	assert.Equal(t, "Merged", downloadMovie.Actresses[0].FirstName)
	assert.Equal(t, "Name", downloadMovie.Actresses[0].LastName)
	assert.Equal(t, "new-thumb", downloadMovie.Actresses[0].ThumbURL)
	assert.Empty(t, downloadMovie.Actresses[1].ThumbURL)
	require.Len(t, downloadMovie.Actresses, 3)
	assert.Equal(t, "Fresh", downloadMovie.Actresses[2].FirstName)
	assert.Equal(t, "Only", downloadMovie.Actresses[2].LastName)
	assert.Equal(t, "fresh-thumb", downloadMovie.Actresses[2].ThumbURL)
}

func TestOverlayActressThumbs_UsesDMMIDForSameNameCandidates(t *testing.T) {
	merged := []models.Actress{{JapaneseName: "同名", DMMID: 2}}
	scraped := []models.Actress{
		{JapaneseName: "同名", DMMID: 1, ThumbURL: "wrong"},
		{JapaneseName: "同名", DMMID: 2, ThumbURL: "right"},
	}
	result := overlayActressThumbs(merged, scraped)
	require.Len(t, result, 2)
	assert.Equal(t, "right", result[0].ThumbURL)
	assert.Equal(t, 1, result[1].DMMID)
	assert.Equal(t, "wrong", result[1].ThumbURL)
	result[1].ThumbURL = "mutated"
	assert.Equal(t, "wrong", scraped[0].ThumbURL)
}

type capturingDownloader struct {
	cmd     downloader.DownloadCmd
	outcome *downloader.DownloadOutcome
}

func (d *capturingDownloader) Download(_ context.Context, cmd downloader.DownloadCmd) (*downloader.DownloadOutcome, error) {
	d.cmd = cmd
	return d.outcome, nil
}

func TestSnapshotOverlayNilInputs(t *testing.T) {
	assert.Nil(t, snapshotScrapedMedia(nil))
	var snapshot *scrapedMediaSnapshot
	assert.Nil(t, snapshot.overlay(nil))
	movie := &models.Movie{ID: "TEST-004", Title: "Existing"}
	assert.Equal(t, movie, snapshot.overlay(movie))
}

func TestUpdateMediaRevertPreservesReplacementsAndDeletesCreated(t *testing.T) {
	fs := afero.NewMemMapFs()
	anchorPath := "/source/TEST-016.mp4"
	replacedPath := "/source/TEST-016-fanart.jpg"
	createdPath := "/source/TEST-016-trailer.mp4"
	require.NoError(t, afero.WriteFile(fs, anchorPath, []byte("video"), 0644))
	require.NoError(t, afero.WriteFile(fs, replacedPath, []byte("old cover"), 0644))
	require.NoError(t, afero.WriteFile(fs, createdPath, []byte("new trailer"), 0644))
	generated, err := json.Marshal(models.GeneratedFilesJSON{Delete: []string{createdPath}})
	require.NoError(t, err)

	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	op := models.BatchFileOperation{
		ID:             1600,
		BatchJobID:     "job-016",
		MovieID:        "TEST-016",
		OriginalPath:   anchorPath,
		OperationType:  models.OperationTypeUpdate,
		RevertStatus:   models.RevertStatusApplied,
		GeneratedFiles: string(generated),
	}
	repo.On("FindByBatchJobID", mock.Anything, "job-016").Return([]models.BatchFileOperation{op}, nil)
	repo.On("FindByID", mock.Anything, uint(1600)).Return(&op, nil)
	repo.On("UpdateJournalInTx", mock.Anything, op.ID, mock.Anything).Return(func(_ context.Context, _ uint, fn database.JournalUpdateFn) error {
		current := &models.BatchFileOperation{ID: op.ID, GeneratedFiles: op.GeneratedFiles, RevertStatus: op.RevertStatus}
		next, persist, err := fn(current)
		if err != nil {
			return err
		}
		require.True(t, persist)
		require.True(t, next.UndoStarted)
		op.GeneratedFiles = models.MarshalLedgerJSON(next)
		return nil
	}).Once()
	repo.On("UpdateRevertStatus", mock.Anything, uint(1600), models.RevertStatusReverted).Return(nil)

	result, err := history.NewReverter(fs, repo).RevertScrape(context.Background(), "job-016", "TEST-016")
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Equal(t, 1, result.Succeeded)
	createdExists, statErr := afero.Exists(fs, createdPath)
	require.NoError(t, statErr)
	assert.False(t, createdExists)
	oldBytes, readErr := afero.ReadFile(fs, replacedPath)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("old cover"), oldBytes)

	var requested atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested.Add(1)
		_, _ = w.Write([]byte("replacement bytes"))
	}))
	defer server.Close()
	baseFS := afero.NewMemMapFs()
	failedPath := "/output/TEST-017-fanart.jpg"
	require.NoError(t, afero.WriteFile(baseFS, failedPath, []byte("critical old"), 0644))
	d := downloader.NewDownloader(server.Client(), &hookFS{
		Fs: baseFS,
		onRename: func(oldPath, newPath string) error {
			if _, err := baseFS.Stat(newPath); err == nil {
				return errors.New("replacement blocked")
			}
			return baseFS.Rename(oldPath, newPath)
		},
	}, &downloader.Config{
		DownloadCover: true,
		MediaFormatConfig: organizer.MediaFormatConfig{
			FanartFormat: "<ID>-fanart.jpg",
		},
	}, nil)
	_, downloadErr := d.Download(context.Background(), downloader.DownloadCmd{
		Movie:                  &models.Movie{ID: "TEST-017", Poster: models.PosterState{CoverURL: server.URL + "/cover.jpg"}},
		DestDir:                "/output",
		OverwriteExistingMedia: true,
		Dedup:                  &sync.Map{},
	})
	require.Error(t, downloadErr)
	assert.Equal(t, int32(1), requested.Load())
	criticalBytes, readErr := afero.ReadFile(baseFS, failedPath)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("critical old"), criticalBytes)
}

type castGateOrganizer struct {
	noopPlanOrganizer
	calls int
	fs    afero.Fs
}

func (o *castGateOrganizer) Organize(_ context.Context, cmd organizer.OrganizeCmd) (*organizer.OrganizeResult, error) {
	o.calls++
	return nil, o.fs.Rename(cmd.Match.Path, "/mutated.mp4")
}

func TestNFOCastAmbiguityStopsApplyBeforePublicationOrUnfencedMove(t *testing.T) {
	for _, fenced := range []bool{false, true} {
		t.Run(map[bool]string{false: "unfenced", true: "fenced"}[fenced], func(t *testing.T) {
			db, _ := pr260ArtifactDB(t)
			a := models.Actress{FirstName: "Canonical", Verified: true}
			require.NoError(t, db.Create(&a).Error)
			movie := models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Title", RenderGeneration: 7, RenderDirty: true}
			require.NoError(t, db.Create(&movie).Error)
			require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: a.ID, Origin: "user", OverrideName: "Current Alias", UserOverride: true}).Error)
			require.NoError(t, db.Model(&movie).Association("Actresses").Replace([]models.Actress{a}))
			snapshot, err := db.Repositories().MovieRepo.FindByID(t.Context(), movie.ID)
			require.NoError(t, err)
			fs := afero.NewMemMapFs()
			require.NoError(t, fs.MkdirAll("/incoming", 0755))
			files := map[string]string{"/incoming/CAST-001.mp4": "synthetic video", "/incoming/CAST-001.nfo": `<movie><id>CAST-001</id><title>Keep</title><actor><name>Prior Alias</name></actor></movie>`, "/incoming/poster.jpg": "existing artwork"}
			for path, body := range files {
				require.NoError(t, afero.WriteFile(fs, path, []byte(body), 0644))
			}
			cfg := &nfo.Config{FilenameTemplate: "<ID>.nfo", FirstNameOrder: true}
			engine := template.NewEngine()
			org := &castGateOrganizer{fs: fs}
			log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "ambiguity", fs, engine, nil)
			orch := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, cfg), ApplyConfig{}, engine, log, nil, nil)
			cmd := ApplyCmd{Movie: snapshot, PersistedMovie: true, Match: models.FileMatchInfo{Path: "/incoming/CAST-001.mp4", Name: "CAST-001.mp4", MovieID: movie.ID}, DestPath: "/incoming", Organize: OrganizeOptions{Skip: fenced, MoveFiles: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, OperationMode: operationmode.OperationModeInPlace}
			if fenced {
				cmd.PublicationFence = db.Repositories().MovieRepo.(database.ApplyPublicationFencer)
			}
			result, err := orch.Execute(t.Context(), cmd)
			var ambiguity *nfo.CastAmbiguityError
			require.ErrorAs(t, err, &ambiguity)
			require.True(t, result.PrePublication)
			require.Equal(t, "merge", result.FailedStep)
			require.False(t, result.Steps.Merged)
			require.Zero(t, org.calls)
			for path, body := range files {
				got, readErr := afero.ReadFile(fs, path)
				require.NoError(t, readErr)
				require.Equal(t, body, string(got))
			}
			exists, err := afero.Exists(fs, "/mutated.mp4")
			require.NoError(t, err)
			require.False(t, exists)
			var rows []models.BatchFileOperation
			require.NoError(t, db.Find(&rows).Error)
			if fenced {
				require.Len(t, rows, 1)
				require.Empty(t, rows[0].NewPath)
				require.NotEqual(t, models.RevertStatusFailed, rows[0].RevertStatus)
			} else {
				require.Empty(t, rows)
			}
			stored, err := db.Repositories().MovieRepo.FindByID(t.Context(), movie.ID)
			require.NoError(t, err)
			require.Equal(t, snapshot.Credits, stored.Credits)
		})
	}
}

func TestUnfencedStaleLinkWithoutSourceCreditsCannotMoveFirst(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/incoming", 0755))
	require.NoError(t, afero.WriteFile(fs, "/incoming/CAST-001.mp4", []byte("video"), 0644))
	original := []byte(`<movie><id>CAST-001</id><title>Keep</title><actor><name>Prior Alias</name><javinizer-credit version="1" selection="override" movie="cast001" credit="1"/></actor></movie>`)
	require.NoError(t, afero.WriteFile(fs, "/incoming/CAST-001.nfo", original, 0644))
	cfg := &nfo.Config{FilenameTemplate: "<ID>.nfo"}
	org := &castGateOrganizer{fs: fs}
	orch := newApplyOrchestrator(fs, org, nil, nfo.NewGenerator(fs, cfg), ApplyConfig{}, nil, nil, nil, nil)
	result, err := orch.Execute(t.Context(), ApplyCmd{Movie: &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Title"}, Match: models.FileMatchInfo{Path: "/incoming/CAST-001.mp4", Name: "CAST-001.mp4"}, DestPath: "/output", Organize: OrganizeOptions{MoveFiles: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}})
	var blocked *nfo.CastAmbiguityError
	require.ErrorAs(t, err, &blocked)
	require.True(t, result.PrePublication)
	require.Zero(t, org.calls)
	body, err := afero.ReadFile(fs, "/incoming/CAST-001.nfo")
	require.NoError(t, err)
	require.Equal(t, original, body)
}

func TestDuplicatePreflightBlocksOnlyAmbiguousFileAndKeepsNoopControl(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/in", 0755))
	nfoBody := []byte(`<movie><id>CAST-001</id><title>Keep</title><actor><name>Unclassified Alias</name></actor></movie>`)
	require.NoError(t, afero.WriteFile(fs, "/in/CAST-001.nfo", nfoBody, 0644))
	require.NoError(t, afero.WriteFile(fs, "/in/CAST-001.mp4", []byte("video"), 0644))
	cfg := &nfo.Config{FilenameTemplate: "<ID>.nfo"}
	gen := &dupGateCountingNFOGen{stubNFOGen: stubNFOGen{merger: nfo.NewGenerator(fs, cfg)}}
	dl := &dupGateCountingDownloader{}
	ledger := &dupGateCapturingRevertLog{}
	orch := newApplyOrchestrator(fs, &stubOrganizer{result: dupGateSkippedResult()}, dl, gen, ApplyConfig{}, nil, ledger, nil, nil)
	movie := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Title", Credits: []models.MovieCredit{{Origin: "user", CreditedName: "Current"}}}
	cmd := ApplyCmd{Movie: movie, Match: models.FileMatchInfo{Path: "/in/CAST-001.mp4", Name: "CAST-001.mp4"}, DestPath: "/dest", Organize: OrganizeOptions{ForceUpdate: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, Download: true}
	blocked, err := orch.Execute(t.Context(), cmd)
	var ambiguity *nfo.CastAmbiguityError
	require.ErrorAs(t, err, &ambiguity)
	require.True(t, blocked.PrePublication)
	require.Empty(t, ledger.completed)
	require.Empty(t, ledger.failed)
	// A following ordinary duplicate remains a successful no-op; the failed
	// preflight has not poisoned shared dependencies or generated output state.
	cmd.Movie = movie.Clone()
	cmd.Movie.Credits = nil
	control, err := orch.Execute(t.Context(), cmd)
	require.NoError(t, err)
	require.True(t, control.OrganizeResult.DuplicateSkipped)
	require.Empty(t, control.NFOPath)
	require.Zero(t, gen.calls.Load())
	require.Zero(t, dl.calls.Load())
	require.Len(t, ledger.completed, 1)
	require.Empty(t, ledger.failed)
	body, err := afero.ReadFile(fs, "/in/CAST-001.nfo")
	require.NoError(t, err)
	require.Equal(t, nfoBody, body)
}

func TestCompareLinkedNFOIsReadOnlyPreviewNotPublicationAuthority(t *testing.T) {
	fs := afero.NewMemMapFs()
	path := "/movie.nfo"
	original := []byte(`<movie><id>CAST-001</id><title>Old</title><actor><name>Old Alias</name><javinizer-credit version="1" selection="override" movie="cast001" credit="42"/></actor></movie>`)
	require.NoError(t, afero.WriteFile(fs, path, original, 0644))
	raw := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Fresh", Credits: []models.MovieCredit{{CreditedName: "Reported"}}}
	orch := newCompareOrchestrator(fs, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: raw}}, nil)
	result, err := orch.Execute(t.Context(), CompareCmd{MovieID: raw.ID, NFOPath: path, ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true})
	require.NoError(t, err)
	require.Len(t, result.Movie.Actresses, 1)
	require.Equal(t, "Old", result.Movie.Actresses[0].FirstName)
	require.Equal(t, raw.Credits, result.Movie.Credits)
	require.Zero(t, result.Movie.Actresses[0].ID)
	require.Zero(t, result.Movie.Credits[0].ID)
	links, present := result.NFOData.NFOActorLinks()
	require.True(t, present)
	require.Len(t, links[0], 1, "preview must not mutate the original parsed input")
	body, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	require.Equal(t, original, body)
	// Actual publication lookup reparses the file and rejects the unknown link.
	impl := nfo.NewGenerator(fs, &nfo.Config{FilenameTemplate: "movie.nfo"})
	apply := impl.MergeWithExistingNFO(raw, nfo.MergeWithExistingOptions{Match: models.FileMatchInfo{Path: "/movie.mp4"}, ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true})
	var blocked *nfo.CastAmbiguityError
	require.ErrorAs(t, apply.Err, &blocked)
}

func TestComparePreservesTypedLegacyCastBlock(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/movie.nfo", []byte(`<movie><id>CAST-001</id><title>Old</title><actor><name>Prior Alias</name></actor></movie>`), 0644))
	raw := &models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Fresh", Credits: []models.MovieCredit{{CreditedName: "Reported", Origin: "user"}}}
	orch := newCompareOrchestrator(fs, &mockScraperInterface{result: &scrape.ScrapeResult{Movie: raw}}, nil)
	_, err := orch.Execute(t.Context(), CompareCmd{MovieID: raw.ID, NFOPath: "/movie.nfo", ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true})
	require.ErrorIs(t, err, ErrMergeFailed)
	var blocked *nfo.CastAmbiguityError
	require.ErrorAs(t, err, &blocked)
}

func TestNFOMediaProjectionHandlesMissingIdentityWithoutFallback(t *testing.T) {
	movie := &models.Movie{Credits: []models.MovieCredit{{CreditedName: "Unresolved"}}}
	snapshot := snapshotScrapedMedia(movie)
	rendered := snapshot.overlay(movie)
	credits, present := rendered.RenderingCredits()
	require.True(t, present)
	require.Nil(t, credits[0].Actress)
	require.Equal(t, movie.Credits, rendered.Credits)
}

func TestNFOMergedCreditProjectionPublishesConsistentActorsAndImages(t *testing.T) {
	for _, overwrite := range []bool{false, true} {
		for _, selection := range []string{"override", "credited", "unedited"} {
			useCredited := selection == "credited"
			edited := selection != "unedited"
			t.Run(fmt.Sprintf("overwrite=%v/selection=%s", overwrite, selection), func(t *testing.T) {
				var mu sync.Mutex
				var requests []string
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					requests = append(requests, r.URL.Path)
					mu.Unlock()
					w.Header().Set("Content-Type", "image/jpeg")
					_, _ = w.Write([]byte("synthetic image payload"))
				}))
				defer server.Close()
				db, _ := pr260ArtifactDB(t)
				identity := models.Actress{FirstName: "Canonical", LastName: "Person", JapaneseName: "正名", ThumbURL: server.URL + "/fresh.jpg", Verified: true, Origin: "user"}
				hidden := models.Actress{FirstName: "Hidden", LastName: "Person", Verified: true, Origin: "user"}
				require.NoError(t, db.Create(&identity).Error)
				if edited {
					require.NoError(t, db.Create(&hidden).Error)
				}
				extra := models.Actress{FirstName: "New", LastName: "Face", Verified: true, Origin: "user"}
				if edited {
					require.NoError(t, db.Create(&extra).Error)
				}
				movie := models.Movie{ID: "CAST-001", ContentID: "cast001", Title: "Synthetic", RenderGeneration: 7, RenderDirty: true}
				require.NoError(t, db.Create(&movie).Error)
				wantName := "Selected Alias"
				credit := models.MovieCredit{MovieContentID: movie.ContentID, ActressID: identity.ID, CreditedName: "Reported Alias", OverrideName: wantName, UserOverride: true, Origin: "user", OrderPinned: true}
				if useCredited {
					credit.UserOverride, credit.OverrideName = false, ""
					wantName = "Reported Alias"
				}
				if !edited {
					credit.UserOverride = false
					credit.OverrideName = ""
					credit.Origin = ""
					credit.OrderPinned = false
					wantName = "Canonical Person"
				}
				require.NoError(t, db.Create(&credit).Error)
				cast := []models.Actress{identity}
				if edited {
					require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: hidden.ID, CreditedName: "Hidden Person", Suppressed: true, Origin: "user", OrderIndex: 1}).Error)
					require.NoError(t, db.Create(&models.MovieCredit{MovieContentID: movie.ContentID, ActressID: extra.ID, CreditedName: "New Face", OrderIndex: 2}).Error)
					cast = append(cast, extra)
				}
				require.NoError(t, db.Model(&movie).Association("Actresses").Replace(cast))
				snapshot, err := db.Repositories().MovieRepo.FindByID(t.Context(), movie.ID)
				require.NoError(t, err)
				fs := afero.NewMemMapFs()
				require.NoError(t, fs.MkdirAll("/incoming", 0755))
				require.NoError(t, afero.WriteFile(fs, "/incoming/CAST-001.mp4", []byte("synthetic video fixture"), 0644))
				existingNFO := fmt.Sprintf(`<movie><title>Existing</title><id>CAST-001</id><actor><name>Canonical Person</name><thumb>%s/stale.jpg</thumb></actor><actor><name>Hidden Person</name></actor><actor><name>New Face</name><thumb>%s/new.jpg</thumb></actor></movie>`, server.URL, server.URL)
				if !edited {
					existingNFO = strings.ReplaceAll(existingNFO, `<actor><name>Hidden Person</name></actor>`, "")
				}
				require.NoError(t, afero.WriteFile(fs, "/incoming/CAST-001.nfo", []byte(existingNFO), 0644))
				app := config.DefaultConfig(nil, nil)
				app.Metadata.NFO.Feature.UseCreditedName = useCredited
				app.Metadata.NFO.Format.FirstNameOrder = true
				app.Metadata.NFO.Format.FilenameTemplate = "<ID>.nfo"
				app.Metadata.NFO.Feature.IncludeActressImages = true
				app.Output.Download.DownloadActress = true
				app.Output.Download.DownloadPoster = false
				app.Output.Download.DownloadCover = false
				app.Output.MediaFormat.ActressFolder = ".actors"
				app.Output.MediaFormat.ActressFormat = "<ACTRESS>.jpg"
				nameCfg := nfo.NFONameConfigFromAppConfig(app)
				genCfg := nfo.ConfigFromAppConfig(app, nameCfg)
				engine := template.NewEngine()
				log := NewDBRevertLog(database.NewBatchFileOperationRepository(db), NewRevertLogConfig(true, nil), "credit-cast", fs, engine, nil)
				orch := newApplyOrchestrator(fs, nil, downloader.NewDownloader(server.Client(), fs, downloader.ConfigFromAppConfig(app, nameCfg), engine), nfo.NewGenerator(fs, genCfg), ApplyConfig{DisplayTitle: "<ID> <ACTORS>", NFONameCfg: nameCfg}, engine, log, nil, nil)
				result, err := orch.Execute(t.Context(), ApplyCmd{Movie: snapshot, PersistedMovie: true, PublicationFence: db.Repositories().MovieRepo.(database.ApplyPublicationFencer), Match: models.FileMatchInfo{Path: "/incoming/CAST-001.mp4", Name: "CAST-001.mp4", Extension: ".mp4", MovieID: movie.ID}, DestPath: "/incoming", Organize: OrganizeOptions{Skip: true}, Merge: MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: true}, GenerateNFO: true, Download: true, OverwriteExistingMedia: overwrite, OperationMode: operationmode.OperationModeInPlace})
				require.NoError(t, err)
				body, err := afero.ReadFile(fs, result.NFOPath)
				require.NoError(t, err)
				var rendered nfo.Movie
				require.NoError(t, xml.Unmarshal(body, &rendered))
				require.Len(t, rendered.Actors, 2)
				require.Equal(t, wantName, rendered.Actors[0].Name)
				require.Equal(t, "New Face", rendered.Actors[1].Name)
				require.Contains(t, rendered.Title, wantName)
				require.Contains(t, rendered.Title, "New Face")
				require.NotContains(t, string(body), "Hidden Person")
				image, err := afero.ReadFile(fs, filepath.Join("/incoming/.actors", wantName+".jpg"))
				require.NoError(t, err)
				require.Equal(t, "synthetic image payload", string(image))
				newExists, err := afero.Exists(fs, "/incoming/.actors/New Face.jpg")
				require.NoError(t, err)
				require.Equal(t, !overwrite, newExists)
				mu.Lock()
				gotRequests := append([]string(nil), requests...)
				mu.Unlock()
				if overwrite {
					require.ElementsMatch(t, []string{"/fresh.jpg"}, gotRequests)
				} else {
					require.ElementsMatch(t, []string{"/fresh.jpg", "/new.jpg"}, gotRequests)
				}
				stored, err := db.Repositories().MovieRepo.FindByID(t.Context(), movie.ID)
				require.NoError(t, err)
				wantCount := 1
				if edited {
					wantCount = 3
				}
				require.Len(t, stored.Credits, wantCount)
				require.Equal(t, snapshot.Credits, stored.Credits)
				var count int64
				require.NoError(t, db.Model(&models.Actress{}).Count(&count).Error)
				require.EqualValues(t, wantCount, count)
			})
		}
	}
}

func newNFOSnapshotReadProbe(base afero.Fs, expected, correct, foreign string) (afero.Fs, *[]string) {
	var reads []string
	return &hookFS{
		Fs: base,
		onOpen: func(p string) (afero.File, error) {
			reads = append(reads, p)
			if p == expected {
				return base.Open(correct)
			}
			return base.Open(foreign)
		},
	}, &reads
}
func checkNFONativeSnapshotPath(t *testing.T, input, expected string) {
	t.Helper()
	base := afero.NewMemMapFs()
	correct := filepath.Join(string(filepath.Separator), "correct.nfo")
	foreign := filepath.Join(string(filepath.Separator), "foreign.nfo")
	require.NoError(t, afero.WriteFile(base, correct, []byte("intended snapshot"), 0644))
	require.NoError(t, afero.WriteFile(base, foreign, []byte("wrong volume"), 0644))
	fs, reads := newNFOSnapshotReadProbe(base, expected, correct, foreign)
	got := readNFOSnapshot(logging.GlobalLogger(), fs, input)
	require.Equal(t, []string{expected}, *reads)
	require.Equal(t, expected, got.FoundPath)
	require.Equal(t, "intended snapshot", got.Content)
	data, err := afero.ReadFile(base, foreign)
	require.NoError(t, err)
	require.Equal(t, "wrong volume", string(data))
}
func TestNFONativeSnapshotPathCompatibility(t *testing.T) {
	for _, p := range []string{filepath.Join(t.TempDir(), "movie.nfo"), filepath.Join("relative", "movie.nfo"), filepath.Join(string(filepath.Separator), "virtual", "movie.nfo")} {
		t.Run(p, func(t *testing.T) {
			expected, err := fsutil.CanonicalizePath(p)
			require.NoError(t, err)
			if filepath.IsAbs(p) {
				expected = filepath.Clean(p)
			}
			checkNFONativeSnapshotPath(t, p, expected)
		})
	}
}

func checkNFONativeCapturePersistence(t *testing.T, source, path string) {
	t.Helper()
	base := afero.NewMemMapFs()
	correct := filepath.Join(string(filepath.Separator), "correct.nfo")
	foreign := filepath.Join(string(filepath.Separator), "foreign.nfo")
	require.NoError(t, afero.WriteFile(base, correct, []byte("intended snapshot"), 0644))
	require.NoError(t, afero.WriteFile(base, foreign, []byte("wrong volume"), 0644))
	fs, _ := newNFOSnapshotReadProbe(base, filepath.Clean(path), correct, foreign)
	repo := mocks.NewMockBatchFileOperationRepositoryInterface(t)
	record := &models.BatchFileOperation{ID: 55, OriginalPath: source, RevertStatus: models.RevertStatusApplied}
	repo.On("FindByID", mock.Anything, uint(55)).Return(record, nil).Once()
	repo.On("UpdateNonJournalFields", mock.Anything, mock.MatchedBy(func(got *models.BatchFileOperation) bool {
		return got.NFOPath == filepath.Clean(path) && got.NFOSnapshot == "intended snapshot" && got.OriginalPath == source
	})).Return(nil).Once()
	log := NewDBRevertLog(repo, nil, "native-snapshot", fs, nil, nil)
	log.(*dbRevertLog).resolveNFOPath = func(string, *models.Movie, nfo.NFONameConfig, string, template.EngineInterface) (string, []string) {
		return path, nil
	}
	log.CaptureSnapshot(t.Context(), "55", ApplyCmd{Movie: &models.Movie{ID: "MOVIE"}, Match: models.FileMatchInfo{Path: source}})
	require.Equal(t, filepath.Clean(path), record.NFOPath)
	require.Equal(t, "intended snapshot", record.NFOSnapshot)
}
func TestNFONativeSnapshotCapturePersistsPath(t *testing.T) {
	root := t.TempDir()
	checkNFONativeCapturePersistence(t, filepath.Join(root, "movie.mp4"), filepath.Join(root, "movie.nfo"))
}

func TestCaptureSnapshotFallsBackAfterPreferredNFOReadFailure(t *testing.T) {
	ctx := context.Background()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: ":memory:", LogLevel: "error"})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(ctx))
	realRepo := database.NewBatchFileOperationRepository(db)
	journalWrites := 0
	repo := &hookJournalRepo{
		BatchFileOperationRepositoryInterface: realRepo,
		onUpdateJournalInTx: func(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
			journalWrites++
			return realRepo.UpdateJournalInTx(ctx, id, fn)
		},
	}
	base := afero.NewMemMapFs()
	dir := filepath.Join(t.TempDir(), "source")
	require.NoError(t, base.MkdirAll(dir, 0755))
	preferred := filepath.Join(dir, "Preferred.nfo")
	legacy := filepath.Join(dir, "SNAP-001.nfo")
	preferredBytes := []byte("<movie><title>Preferred bytes must not be changed</title></movie>")
	legacyBytes := []byte("<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n<movie>\r\n  <title>Legacy &amp; original</title>\r\n</movie>\r\n")
	require.NoError(t, afero.WriteFile(base, preferred, preferredBytes, 0644))
	require.NoError(t, afero.WriteFile(base, legacy, legacyBytes, 0644))
	var reads []string
	fs := &hookFS{
		Fs: base,
		onOpen: func(name string) (afero.File, error) {
			reads = append(reads, name)
			if filepath.Clean(name) == preferred {
				return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrPermission}
			}
			return base.Open(name)
		},
	}
	cfg := &nfo.Config{FilenameTemplate: "<TITLE>.nfo"}
	engine := template.NewEngine()
	log := NewDBRevertLog(repo, &RevertLogConfig{AllowRevert: true, NFOCfg: cfg}, "snapshot-fallback", fs, engine, nil)
	cmd := ApplyCmd{
		Movie:    &models.Movie{ID: "SNAP-001", Title: "Preferred"},
		Match:    models.FileMatchInfo{Path: filepath.Join(dir, "SNAP-001.mp4"), MovieID: "SNAP-001"},
		Organize: OrganizeOptions{Skip: true},
		DestPath: dir,
	}
	opID, err := log.Begin(ctx, cmd)
	require.NoError(t, err)
	id, err := strconv.ParseUint(opID, 10, 64)
	require.NoError(t, err)
	before, err := repo.FindByID(ctx, uint(id))
	require.NoError(t, err)
	require.NotEmpty(t, before.GeneratedFiles, "Begin must seed a real active recovery journal")

	log.CaptureSnapshot(ctx, opID, cmd)

	after, err := repo.FindByID(ctx, uint(id))
	require.NoError(t, err)
	require.Equal(t, []string{preferred, legacy}, reads, "a non-not-found error must not prevent trying the legacy candidate")
	require.Equal(t, string(legacyBytes), after.NFOSnapshot, "snapshot bytes, including XML formatting and line endings, must be preserved")
	require.Equal(t, legacy, after.NFOPath, "Undo must restore the candidate that was actually read")
	require.Equal(t, before.GeneratedFiles, after.GeneratedFiles)
	require.Zero(t, journalWrites, "snapshot capture must not rewrite the operation journal")
	require.Equal(t, before.RevertStatus, after.RevertStatus)
	require.Equal(t, before.OriginalPath, after.OriginalPath)
	require.Equal(t, before.OperationType, after.OperationType)
	for path, want := range map[string][]byte{preferred: preferredBytes, legacy: legacyBytes} {
		got, err := afero.ReadFile(base, path)
		require.NoError(t, err)
		require.Equal(t, want, got, "snapshot capture must be read-only for %s", path)
	}
}

type replacedArtifactFence struct{ movie *models.Movie }

func (f replacedArtifactFence) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
func (f replacedArtifactFence) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(f.movie)
}
