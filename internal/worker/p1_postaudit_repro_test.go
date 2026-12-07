package worker

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type rescrapeUpsertStubRepo struct {
	failingPersistRepo
	upsert func(context.Context, *models.Movie) (*models.Movie, error)
}

func (r rescrapeUpsertStubRepo) Upsert(ctx context.Context, m *models.Movie) (*models.Movie, error) {
	return r.upsert(ctx, m)
}

type hookedRescrapeWorkflow struct {
	stubRescrapeWorkflow
	onScrape func()
}

func (h *hookedRescrapeWorkflow) Scrape(ctx context.Context, cmd scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
	if h.onScrape != nil {
		h.onScrape()
	}
	return h.stubRescrapeWorkflow.Scrape(ctx, cmd)
}

func TestReconcileParkedPosterBackups_TimestampedDLBakRestoresSweepsAndRespectsWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	tempDir := t.TempDir()
	jobID := "job-dlbak-repro"
	dir := filepath.Join(tempDir, "posters", jobID)
	require.NoError(t, fs.MkdirAll(dir, 0o755))

	missingBak := filepath.Join(dir, "IPX-123-full.jpg.1733520000000000000-1.dlbak")
	require.NoError(t, afero.WriteFile(fs, missingBak, []byte("restored-full"), 0o644))

	existingCanon := filepath.Join(dir, "IPX-124.jpg")
	existingBak := filepath.Join(dir, "IPX-124.jpg.1733520000000000000-2.dlbak")
	require.NoError(t, afero.WriteFile(fs, existingCanon, []byte("fresh-crop"), 0o644))
	require.NoError(t, afero.WriteFile(fs, existingBak, []byte("stale-crop"), 0o644))

	witnessPath := filepath.Join(dir, ".promote-IPX-125.json")
	witnessedBak := filepath.Join(dir, "IPX-125-full.jpg.1733520000000000000-3.dlbak")
	require.NoError(t, afero.WriteFile(fs, witnessPath, []byte(`{"poster_id":"IPX-125"}`), 0o644))
	require.NoError(t, afero.WriteFile(fs, witnessedBak, []byte("witnessed-full"), 0o644))

	dottedBak := filepath.Join(dir, "ABC.123-full.jpg.1733520000000000000-4.dlbak")
	require.NoError(t, afero.WriteFile(fs, dottedBak, []byte("dotted-full"), 0o644))

	nonJpgBak := filepath.Join(dir, "notes.txt.dlbak")
	badTagNoDash := filepath.Join(dir, "BAD-1.jpg.nodash.dlbak")
	badTagNonDigit := filepath.Join(dir, "BAD-2.jpg.123-abc.dlbak")
	require.NoError(t, afero.WriteFile(fs, nonJpgBak, []byte("ignore"), 0o644))
	require.NoError(t, afero.WriteFile(fs, badTagNoDash, []byte("ignore"), 0o644))
	require.NoError(t, afero.WriteFile(fs, badTagNonDigit, []byte("ignore"), 0o644))

	cleaner := &TempDirCleaner{fs: fs, tempDir: tempDir}
	cleaner.reconcileParkedPosterBackups(context.Background(), jobID, dir)

	gotRestored, err := afero.ReadFile(fs, filepath.Join(dir, "IPX-123-full.jpg"))
	require.NoError(t, err, "timestamped .dlbak must restore missing canonical -full.jpg")
	assert.Equal(t, "restored-full", string(gotRestored))
	_, err = fs.Stat(missingBak)
	assert.Error(t, err)

	gotFresh, err := afero.ReadFile(fs, existingCanon)
	require.NoError(t, err)
	assert.Equal(t, "fresh-crop", string(gotFresh))
	_, err = fs.Stat(existingBak)
	assert.Error(t, err, "timestamped .dlbak must be deleted when canonical exists")
	_, err = fs.Stat(filepath.Join(dir, "IPX-124.jpg.1733520000000000000-2"))
	assert.Error(t, err, "must not rename stale backup into timestamped orphan")

	_, err = fs.Stat(witnessedBak)
	assert.NoError(t, err, "witnessed poster must keep timestamped .dlbak fenced")
	_, err = fs.Stat(filepath.Join(dir, "IPX-125-full.jpg"))
	assert.Error(t, err, "witnessed poster must not be restored outside witness arbitrator")

	gotDotted, err := afero.ReadFile(fs, filepath.Join(dir, "ABC.123-full.jpg"))
	require.NoError(t, err, "dotted poster ID timestamped .dlbak must restore canonical")
	assert.Equal(t, "dotted-full", string(gotDotted))

	for _, ignored := range []string{nonJpgBak, badTagNoDash, badTagNonDigit} {
		_, err = fs.Stat(ignored)
		assert.NoError(t, err, "non-poster or malformed .dlbak %s must be left untouched", ignored)
	}
}

func TestApplyPhase_PreservesManualPosterCropAndRescrapeMergeWithMovieRepo(t *testing.T) {
	ctx := context.Background()

	t.Run("manual poster crop survives DB-backed apply", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		initial := &models.Movie{
			ContentID: "crop-apply-001",
			ID:        "CROP-001",
			Title:     "Crop Title",
			Poster: models.PosterState{
				PosterURL:        "https://example.invalid/full.jpg",
				CoverURL:         "https://example.invalid/full.jpg",
				CroppedPosterURL: "/api/v1/temp/posters/job1/CROP-001.jpg",
				ShouldCropPoster: true,
			},
		}
		saved, err := repos.MovieRepo.Upsert(ctx, initial)
		require.NoError(t, err)

		cropped := saved.Clone()
		cropped.Poster.CroppedPosterURL = "/api/v1/temp/posters/job1/CROP-001.jpg?v=2"
		cropped.Poster.ShouldCropPoster = false
		cropped.Poster.PosterCropSourceFull = true
		cropped.Poster.PosterCropBounds = &models.CropBounds{
			X:      0.1,
			Y:      0.2,
			Width:  0.4,
			Height: 0.7,
		}
		cropped.Poster.OriginalCroppedPosterURL = "/api/v1/temp/posters/job1/CROP-001.jpg"
		origShould := true
		cropped.Poster.OriginalShouldCropPoster = &origShould

		const filePath = "/incoming/CROP-001.mp4"
		wf := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: cropped.Clone()}}
		inputs := makeApplyInputs(wf)
		inputs.MovieRepo = repos.MovieRepo
		row := &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			Movie:         cropped,
			FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "CROP-001.mp4", MovieID: "CROP-001"},
		}
		inputs.Results[filePath] = row
		inputs.Updater.UpdateFileResult(filePath, row)

		NewApplyPhase().Run(ctx, inputs, ApplyPhaseConfig{Destination: t.TempDir()})

		cmd := wf.getLastCmd()
		require.NotNil(t, cmd.Movie)
		assert.False(t, cmd.Movie.Poster.ShouldCropPoster)
		assert.True(t, cmd.Movie.Poster.PosterCropSourceFull)
		require.NotNil(t, cmd.Movie.Poster.PosterCropBounds)
		assert.Equal(t, 0.1, cmd.Movie.Poster.PosterCropBounds.X)
		assert.Equal(t, "/api/v1/temp/posters/job1/CROP-001.jpg?v=2", cmd.Movie.Poster.CroppedPosterURL)
	})

	t.Run("UpdatePosterFromURL clears ShouldCropPoster in DB so apply preserves false", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		initial := &models.Movie{
			ContentID: "url-apply-001",
			ID:        "URL-001",
			Title:     "URL Poster Title",
			Poster: models.PosterState{
				PosterURL:        "https://example.invalid/old.jpg",
				ShouldCropPoster: true,
			},
		}
		saved, err := repos.MovieRepo.Upsert(ctx, initial)
		require.NoError(t, err)

		const filePath = "/incoming/URL-001.mp4"
		store := resultstore.New(1, []string{filePath})
		store.UpdateFileResult(filePath, &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			Movie:         saved.Clone(),
			FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "URL-001.mp4", MovieID: "URL-001"},
		})
		pe := NewPosterEditor(store, store, repos.MovieRepo)
		require.NoError(t, pe.WithMovieEditLock("URL-001", func(m *LockedMovieOps) error {
			return m.UpdatePosterFromURL(ctx, "https://example.invalid/custom.jpg", "/api/v1/temp/posters/job1/URL-001.jpg?v=3")
		}))

		persisted, err := repos.MovieRepo.FindByContentID(ctx, "url-apply-001")
		require.NoError(t, err)
		assert.False(t, persisted.Poster.ShouldCropPoster, "DB row must clear ShouldCropPoster when poster URL is replaced")
	})

	t.Run("merged rescrape survives DB-backed apply", func(t *testing.T) {
		db := newActressEditTestDB(t)
		repos := db.Repositories()

		identity := models.Actress{FirstName: "Canonical", LastName: "Actress", Verified: true, Origin: "user"}
		require.NoError(t, repos.ActressRepo.Create(ctx, &identity))

		scraped := &models.Movie{
			ContentID: "rescrape-merge-001",
			ID:        "RSM-001",
			Title:     "Scraped Title",
			Poster: models.PosterState{
				PosterURL: "https://example.invalid/new-poster.jpg",
				CoverURL:  "https://example.invalid/new-cover.jpg",
			},
			Actresses: []models.Actress{identity},
			Credits:   []models.MovieCredit{{MovieContentID: "rescrape-merge-001", ActressID: identity.ID, CreditedName: "Canonical Actress", Actress: &identity}},
		}
		savedScraped, err := repos.MovieRepo.Upsert(ctx, scraped)
		require.NoError(t, err)

		existing := savedScraped.Clone()
		existing.Title = "Curated Review Title"
		existing.Poster.PosterURL = "https://example.invalid/old-poster.jpg"
		existing.Actresses = []models.Actress{{FirstName: "Imported", LastName: "Display"}}

		const filePath = "/incoming/RSM-001.mp4"
		store := resultstore.New(1, []string{filePath})
		store.UpdateFileResult(filePath, &resultstore.MovieResult{
			Status:        models.JobStatusCompleted,
			Movie:         existing,
			FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "RSM-001.mp4", MovieID: "RSM-001"},
		})

		rescrapeWF := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: savedScraped.Clone(), Status: scrape.StatusCompleted}}
		rescrapeInputs := rescrapePhaseInputs{
			WF:        rescrapeWF,
			ResultMap: store,
			Finder:    store,
			JobID:     models.NewJobID(),
			MovieRepo: repos.MovieRepo,
		}
		outcome, err := NewRescrapePhase().Rescrape(ctx, rescrapeInputs, RescrapeCmd{
			MovieID:      "RSM-001",
			FilePath:     filePath,
			MergeEnabled: true,
			Merge:        workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: false},
		})
		require.NoError(t, err)
		require.Equal(t, models.RescrapeStatusSuccess, outcome.Status)

		afterRescrape, err := store.GetMovieResult(filePath)
		require.NoError(t, err)

		applyWF := &stubApplyWorkflow{applyResult: &workflow.ApplyResult{Movie: afterRescrape.Movie.Clone()}}
		applyInputs := makeApplyInputs(applyWF)
		applyInputs.MovieRepo = repos.MovieRepo
		applyInputs.Updater = store
		applyInputs.Results[filePath] = afterRescrape.Clone()

		NewApplyPhase().Run(ctx, applyInputs, ApplyPhaseConfig{Destination: t.TempDir()})

		cmd := applyWF.getLastCmd()
		require.NotNil(t, cmd.Movie)
		assert.Equal(t, "Curated Review Title", cmd.Movie.Title)
		assert.Equal(t, "https://example.invalid/new-poster.jpg", cmd.Movie.Poster.PosterURL)
		renderCredits, present := cmd.Movie.RenderingCredits()
		assert.True(t, present, "merged rescrape RenderingCredits projection must survive pre-apply DB refresh")
		require.Len(t, renderCredits, 2)
		assert.Equal(t, "Canonical", renderCredits[0].Actress.FirstName)
		assert.Equal(t, "Imported", renderCredits[1].Actress.FirstName)
	})

	t.Run("merged rescrape through familyKeyedResultMap persists only on authorized commit", func(t *testing.T) {
		for _, tc := range []struct {
			name        string
			wrapFamily  bool
			bumpRev     bool
			wantStatus  models.RescrapeStatus
			wantDBTitle string
		}{
			{
				name:        "family-locked authorized commit persists merged title",
				wrapFamily:  true,
				bumpRev:     false,
				wantStatus:  models.RescrapeStatusSuccess,
				wantDBTitle: "Curated Review Title",
			},
			{
				name:        "family-locked stale revision conflict does not overwrite DB",
				wrapFamily:  true,
				bumpRev:     true,
				wantStatus:  models.RescrapeStatusConflict,
				wantDBTitle: "Canonical DB Title",
			},
			{
				name:        "raw store stale revision conflict does not overwrite DB",
				wrapFamily:  false,
				bumpRev:     true,
				wantStatus:  models.RescrapeStatusConflict,
				wantDBTitle: "Canonical DB Title",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				db := newActressEditTestDB(t)
				repos := db.Repositories()

				scraped := &models.Movie{
					ContentID: "rescrape-fence-001",
					ID:        "RSF-001",
					Title:     "Canonical DB Title",
					Poster:    models.PosterState{PosterURL: "https://example.invalid/new.jpg"},
				}
				savedScraped, err := repos.MovieRepo.Upsert(ctx, scraped)
				require.NoError(t, err)

				existing := savedScraped.Clone()
				existing.Title = "Curated Review Title"
				existing.Poster.PosterURL = "https://example.invalid/old.jpg"

				const filePath = "/incoming/RSF-001.mp4"
				store := resultstore.New(1, []string{filePath})
				store.UpdateFileResult(filePath, &resultstore.MovieResult{
					Status:        models.JobStatusCompleted,
					Movie:         existing,
					FileMatchInfo: models.FileMatchInfo{Path: filePath, Name: "RSF-001.mp4", MovieID: "RSF-001"},
				})

				var rm resultstore.ResultMapAccessor = store
				if tc.wrapFamily {
					rm = &familyKeyedResultMap{
						ResultMapAccessor: store,
						updater:           store,
						registry:          newKeyedMutexRegistry(),
					}
				}

				wf := &hookedRescrapeWorkflow{
					stubRescrapeWorkflow: stubRescrapeWorkflow{
						scrapeResult: &scrape.ScrapeResult{Movie: savedScraped.Clone(), Status: scrape.StatusCompleted},
					},
					onScrape: func() {
						if !tc.bumpRev {
							return
						}
						_ = store.AtomicUpdateFileResult(filePath, func(cur *resultstore.MovieResult) (*resultstore.MovieResult, error) {
							cur.Movie.Title = "Concurrent Winner Edit"
							return cur, nil
						})
					},
				}

				outcome, err := NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{
					WF:        wf,
					ResultMap: rm,
					Finder:    store,
					JobID:     models.NewJobID(),
					MovieRepo: repos.MovieRepo,
				}, RescrapeCmd{
					MovieID:      "RSF-001",
					FilePath:     filePath,
					MergeEnabled: true,
					Merge:        workflow.MergeOptions{ScalarStrategy: nfo.PreferNFO, ArrayStrategy: false},
				})
				require.NoError(t, err)
				require.Equal(t, tc.wantStatus, outcome.Status)

				persisted, err := repos.MovieRepo.FindByContentID(ctx, "rescrape-fence-001")
				require.NoError(t, err)
				assert.Equal(t, tc.wantDBTitle, persisted.Title)
			})
		}
	})

	t.Run("persistMergedRescrapeMovie handles upsert error and nil return without panicking", func(t *testing.T) {
		mv := &models.Movie{ContentID: "err-merge-001", ID: "EM-001", Title: "Title", RenderGeneration: 3}
		errRepo := rescrapeUpsertStubRepo{upsert: func(context.Context, *models.Movie) (*models.Movie, error) {
			return nil, errors.New("upsert boom")
		}}
		persistMergedRescrapeMovie(ctx, errRepo, mv, nil, nil)
		assert.Equal(t, int64(3), mv.RenderGeneration)

		nilRepo := rescrapeUpsertStubRepo{upsert: func(context.Context, *models.Movie) (*models.Movie, error) { return nil, nil }}
		persistMergedRescrapeMovie(ctx, nilRepo, mv, nil, nil)
		assert.Equal(t, int64(3), mv.RenderGeneration)
	})
}
