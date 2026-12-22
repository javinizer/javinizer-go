package worker

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/scrapeevidence"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
	"github.com/javinizer/javinizer-go/internal/workflow"
)

func workerEvidence(digest string) *scrapeevidence.Report {
	return &scrapeevidence.Report{Outcome: scrapeevidence.Available, SnapshotDigest: digest, AdmittedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), Observations: []scrapeevidence.Observation{{Source: "r18dev:derived_actress", SourceID: "7", Outcome: scrapeevidence.Available, JapaneseName: "Source evidence", Aliases: []string{"Whole alias"}}, {Source: "r18dev:derived_actress", SourceID: "007", Outcome: scrapeevidence.Unmatched}}}
}

type evidencePublicationSpy struct {
	resultstore.Store
	atomicCalls, updateCalls, provenanceCalls int
	fail                                      bool
}

func (s *evidencePublicationSpy) UpdateFileResult(path string, r *resultstore.MovieResult) {
	s.updateCalls++
	s.Store.UpdateFileResult(path, r)
}
func (s *evidencePublicationSpy) SetProvenance(path string, p *resultstore.ProvenanceData) {
	s.provenanceCalls++
	s.Store.SetProvenance(path, p)
}
func (s *evidencePublicationSpy) AtomicUpdateFileResultWithProvenance(path string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	s.atomicCalls++
	if s.fail {
		return errors.New("atomic unavailable")
	}
	return s.Store.AtomicUpdateFileResultWithProvenance(path, fn)
}

func TestEvidenceInitialPublicationAtomicOwnedAndDefaultOffGate(t *testing.T) {
	for _, mode := range []string{"on", "off", "atomic failure"} {
		t.Run(mode, func(t *testing.T) {
			store := resultstore.New(1, []string{"file"})
			store.UpdateFileResult("file", &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusRunning})
			before, _ := store.GetMovieResult("file")
			spy := &evidencePublicationSpy{Store: store, fail: mode == "atomic failure"}
			candidate := &resultstore.MovieResult{ResultID: "candidate", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ID", Title: "canonical"}}
			prov := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}}
			if mode != "off" {
				prov.OfflineEvidence = workerEvidence("A")
			}
			publishInitialScrapeResult(spy, "file", candidate, prov)
			got, _ := store.GetMovieResult("file")
			require.Equal(t, "stable", got.ResultID)
			require.Equal(t, before.Revision+1, got.Revision)
			if mode == "on" {
				require.Equal(t, 1, spy.atomicCalls)
				require.Zero(t, spy.updateCalls)
				require.Zero(t, spy.provenanceCalls)
				candidate.Movie.Title = "mutated"
				prov.OfflineEvidence.SnapshotDigest = "mutated"
				got, _ = store.GetMovieResult("file")
				require.Equal(t, "canonical", got.Movie.Title)
				require.Equal(t, "A", store.GetProvenance("file").OfflineEvidence.SnapshotDigest)
			} else {
				require.Nil(t, store.GetProvenance("file").OfflineEvidence)
				require.Equal(t, 1, spy.updateCalls)
				require.Equal(t, 1, spy.provenanceCalls)
				if mode == "off" {
					require.Zero(t, spy.atomicCalls)
				}
			}
		})
	}
}

func TestEvidenceRescrapeFailureCancelPanicPreserveCommittedReport(t *testing.T) {
	for _, mode := range []string{"error", "cancel", "panic", "success off", "success on"} {
		t.Run(mode, func(t *testing.T) {
			store := resultstore.New(1, []string{"file.mp4"})
			store.UpdateFileResult("file.mp4", &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "file.mp4", MovieID: "ID"}, Movie: &models.Movie{ID: "ID", Title: "old"}})
			store.SetProvenance("file.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "old"}, OfflineEvidence: workerEvidence("A")})
			before := store.SnapshotData()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			scrapeResult := &scrape.ScrapeResult{Movie: &models.Movie{ID: "ID", Title: "new"}}
			var scrapeErr error
			var cancelOnScrape context.CancelFunc
			var panicOnScrape bool
			switch mode {
			case "error":
				scrapeErr = errors.New("fixture error")
			case "cancel":
				cancelOnScrape = cancel
			case "panic":
				panicOnScrape = true
			case "success on":
				scrapeResult.OfflineEvidence = workerEvidence("B")
			}
			wf := &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
				if panicOnScrape {
					panic("fixture panic")
				}
				if cancelOnScrape != nil {
					cancelOnScrape()
				}
				return scrapeResult, nil, scrapeErr
			}}
			inputs := rescrapePhaseInputs{
				WF:        wf,
				ResultMap: store,
				Family:    newMovieFamily(store, newKeyedMutexRegistry(), nil, "", ""),
				JobID:     models.NewJobID(),
			}
			outcome, err := NewRescrapePhase().Rescrape(ctx, inputs, RescrapeCmd{MovieID: "ID", FilePath: "file.mp4"})
			if mode == "success on" || mode == "success off" {
				require.NoError(t, err)
				require.Equal(t, models.RescrapeStatusSuccess, outcome.Status)
				got, _ := store.GetMovieResult("file.mp4")
				require.Equal(t, "stable", got.ResultID)
				if mode == "success off" {
					require.Nil(t, store.GetProvenance("file.mp4").OfflineEvidence)
					require.Equal(t, "old", store.GetProvenance("file.mp4").FieldSources["title"])
					require.Nil(t, outcome.OfflineEvidence)
				} else {
					require.Equal(t, "B", outcome.OfflineEvidence.SnapshotDigest)
					outcome.OfflineEvidence.SnapshotDigest = "response mutation"
					require.Equal(t, "B", store.GetProvenance("file.mp4").OfflineEvidence.SnapshotDigest)
				}
			} else {
				require.Error(t, err)
				require.Equal(t, before.Provenance, store.SnapshotData().Provenance)
				got, _ := store.GetMovieResult("file.mp4")
				require.Equal(t, "old", got.Movie.Title)
			}
		})
	}
}

func TestEvidenceInitialPostPosterCancellationPublishesNeitherSuccessNorReport(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := makeScrapeResult("TEST-001")
	result.OfflineEvidence = workerEvidence("A")
	inputs := makeInputs(&stubWorkflow{scrapeResult: result})
	store := resultstore.New(1, []string{"file.mp4"})
	inputs.Updater = store
	inputs.PosterGen = funcPosterGen{fn: func(ctx context.Context, _ string, _ *models.Movie) error {
		cancel()
		return ctx.Err()
	}}
	NewScrapePhase().Run(ctx, inputs, []string{"file.mp4"}, ScrapePhaseConfig{})
	got, err := store.GetMovieResult("file.mp4")
	require.NoError(t, err)
	require.Equal(t, models.JobStatusCancelled, got.Status)
	require.Nil(t, store.GetProvenance("file.mp4"))
	for _, event := range inputs.Broadcaster.(*stubBroadcaster).events {
		require.NotEqual(t, StepComplete, event.Step)
	}
}

type evidencePersistRepo struct {
	failingPersistRepo
	write func(context.Context, *models.Movie) (*models.Movie, error)
}

func (r evidencePersistRepo) UpsertWithTranslations(ctx context.Context, m *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	return r.write(ctx, m)
}
func TestEvidenceInitialDeferredPersistenceBoundary(t *testing.T) {
	for _, mode := range []string{"success", "panic", "cancel error", "cancel success", "atomic unavailable"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			result := makeScrapeResult("TEST-001")
			result.OfflineEvidence = workerEvidence("A")
			inputs := makeInputs(&stubWorkflow{scrapeResult: result})
			store := resultstore.New(1, []string{"file.mp4"})
			inputs.Updater = store
			if mode == "atomic unavailable" {
				inputs.Updater = &evidencePublicationSpy{Store: store, fail: true}
			}
			writes := 0
			var initialID string
			inputs.MovieRepo = evidencePersistRepo{write: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
				writes++
				before := store.SnapshotData()
				initialID = before.Results["file.mp4"].ResultID
				require.NotEmpty(t, initialID)
				if p := before.Provenance["file.mp4"]; p != nil {
					require.Nil(t, p.OfflineEvidence, "no report before DB acceptance")
				}
				switch mode {
				case "panic":
					panic("DB fixture panic")
				case "cancel error":
					cancel()
					return nil, context.Canceled
				case "cancel success":
					cancel()
				}
				return m, nil
			}}
			NewScrapePhase().Run(ctx, inputs, []string{"file.mp4"}, ScrapePhaseConfig{})
			require.Equal(t, 1, writes, "evidence must not add DB writes")
			got, err := store.GetMovieResult("file.mp4")
			require.NoError(t, err)
			require.Equal(t, initialID, got.ResultID)
			if mode == "success" {
				require.True(t, got.Persisted)
				require.Equal(t, models.JobStatusCompleted, got.Status)
				require.Equal(t, "A", store.GetProvenance("file.mp4").OfflineEvidence.SnapshotDigest)
			} else {
				if p := store.GetProvenance("file.mp4"); p != nil {
					require.Nil(t, p.OfflineEvidence)
				}
				if mode != "atomic unavailable" {
					require.NotEqual(t, models.JobStatusCompleted, got.Status)
				}
			}
		})
	}
}

// The pool has two writers. Holding both after all three successful scrapes
// ensures one outcome is still queued when cancellation reaches persistence.
func TestEvidenceQueuedPersistenceCancellationDoesNotPublishReport(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	files := []string{"first.mp4", "second.mp4", "queued.mp4"}
	result := makeScrapeResult("TEST-001")
	result.OfflineEvidence = workerEvidence("queued")
	inputs := makeInputs(&stubWorkflow{scrapeResult: result})
	store := resultstore.New(len(files), files)
	inputs.Updater = store
	entered, resume := make(chan struct{}, 2), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	var writes atomic.Int32
	inputs.MovieRepo = evidencePersistRepo{write: func(ctx context.Context, _ *models.Movie) (*models.Movie, error) {
		writes.Add(1)
		entered <- struct{}{}
		<-resume
		return nil, ctx.Err()
	}}
	done := make(chan struct{})
	defer func() {
		cancel()
		release()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("scrape phase did not join during cleanup")
		}
	}()
	go func() { NewScrapePhase().Run(ctx, inputs, files, ScrapePhaseConfig{Force: true}); close(done) }()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("both persistence workers did not enter")
		}
	}
	before := store.SnapshotData()
	require.Len(t, before.Results, 3, "every scrape must complete before persistence starts")
	for _, file := range files {
		require.Equal(t, models.JobStatusCompleted, before.Results[file].Status)
		require.False(t, before.Results[file].Persisted)
		require.NotEmpty(t, before.Results[file].ResultID)
		if prov := before.Provenance[file]; prov != nil {
			require.Nil(t, prov.OfflineEvidence)
		}
	}
	cancel()
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cancelled persistence pool did not join")
	}
	require.Equal(t, int32(2), writes.Load(), "queued outcome must never reach the repository")
	for _, file := range files {
		got, err := store.GetMovieResult(file)
		require.NoError(t, err)
		require.Equal(t, before.Results[file].ResultID, got.ResultID)
		require.Equal(t, models.JobStatusCancelled, got.Status)
		require.False(t, got.Persisted)
		require.Nil(t, got.Movie, "cancelled evidence must not become review/save input")
		if prov := store.GetProvenance(file); prov != nil {
			require.Nil(t, prov.OfflineEvidence)
		}
	}
	lifecycle := inputs.Lifecycle.(*stubLifecycle)
	require.True(t, lifecycle.cancelled)
	require.False(t, lifecycle.completed)
	require.False(t, lifecycle.failed)
	require.True(t, inputs.Broadcaster.(*stubBroadcaster).isClosed())
}

type evidenceCancelAtPublication struct {
	resultstore.Store
	cancel          context.CancelFunc
	accepted        *atomic.Bool
	calls           atomic.Int32
	afterAcceptance atomic.Bool
}

func (u *evidenceCancelAtPublication) AtomicUpdateFileResultWithProvenance(path string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	if u.calls.Add(1) == 1 {
		u.afterAcceptance.Store(u.accepted.Load())
		u.cancel()
	}
	return u.Store.AtomicUpdateFileResultWithProvenance(path, fn)
}

func TestEvidenceCancellationAtAtomicPublicationAfterDatabaseAcceptance(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := makeScrapeResult("TEST-001")
	result.OfflineEvidence = workerEvidence("accepted")
	inputs := makeInputs(&stubWorkflow{scrapeResult: result})
	store := resultstore.New(1, []string{"file.mp4"})
	var accepted atomic.Bool
	updater := &evidenceCancelAtPublication{Store: store, cancel: cancel, accepted: &accepted}
	inputs.Updater = updater
	var writes atomic.Int32
	var initial *resultstore.MovieResult
	inputs.MovieRepo = evidencePersistRepo{write: func(_ context.Context, movie *models.Movie) (*models.Movie, error) {
		writes.Add(1)
		initial, _ = store.GetMovieResult("file.mp4")
		saved := movie.Clone()
		saved.Title = "database-accepted candidate"
		accepted.Store(true)
		return saved, nil
	}}
	NewScrapePhase().Run(ctx, inputs, []string{"file.mp4"}, ScrapePhaseConfig{Force: true})
	require.Equal(t, int32(1), writes.Load())
	require.Equal(t, int32(2), updater.calls.Load(), "rejected publication followed by atomic cancellation")
	require.True(t, updater.afterAcceptance.Load(), "cancel only at the deferred publisher, not the initial scrape publication")
	require.NotNil(t, initial)
	got, err := store.GetMovieResult("file.mp4")
	require.NoError(t, err)
	require.Equal(t, initial.ResultID, got.ResultID)
	require.Equal(t, initial.Revision+1, got.Revision, "only cancellation, not half a publication, may advance the revision")
	require.Equal(t, models.JobStatusCancelled, got.Status)
	require.False(t, got.Persisted)
	require.Nil(t, got.Movie)
	if prov := store.GetProvenance("file.mp4"); prov != nil {
		require.Nil(t, prov.OfflineEvidence)
	}
	lifecycle := inputs.Lifecycle.(*stubLifecycle)
	require.True(t, lifecycle.cancelled)
	require.False(t, lifecycle.completed)
}

func TestLateEvidenceCancellationPreservesAlreadyPersistedResult(t *testing.T) {
	const path = "movie.mp4"
	store := resultstore.New(1, []string{path})
	store.UpdateFileResult(path, &resultstore.MovieResult{
		Status:    models.JobStatusCompleted,
		Persisted: true,
		Movie:     &models.Movie{ID: "TEST-001", Title: "Committed title"},
	})
	store.SetProvenance(path, &resultstore.ProvenanceData{
		FieldSources:    map[string]string{"title": "r18dev"},
		OfflineEvidence: workerEvidence("committed-generation"),
	})
	before, err := store.GetMovieResult(path)
	require.NoError(t, err)
	provenance := store.GetProvenance(path)
	// A delayed cancellation must not turn a committed result into a cancelled
	// one, discard its metadata, or detach its coherently published evidence.
	markUnpersistedEvidenceCancelled(store, path, context.Canceled)
	after, err := store.GetMovieResult(path)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Equal(t, provenance, store.GetProvenance(path))
}

// The candidate remains private even when persistence never starts or cannot
// finish. Only an accepted DB result may enter the serializable review store.
func TestForcedRefreshCandidatePublishedOnlyAfterPersistence(t *testing.T) {
	for _, missingContent := range []bool{false, true} {
		t.Run(map[bool]string{false: "explicit_content", true: "missing_content"}[missingContent], func(t *testing.T) {
			for _, mode := range []string{"cancel_before_persist", "cancel_during_persist", "query_error", "persist_panic", "success", "ordinary_failure", "no_repository"} {
				t.Run(mode, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "job.db"), LogLevel: "silent"})
					require.NoError(t, err)
					defer db.Close()
					require.NoError(t, db.RunMigrationsOnStartup(ctx))
					repo := database.NewMovieRepository(db)
					old, err := repo.Upsert(ctx, &models.Movie{ContentID: "old001", ID: "TEST-001", Title: "Saved title"})
					require.NoError(t, err)
					candidate := makeScrapeResult("TEST-001")
					candidate.Movie.ContentID = old.ContentID
					candidate.Movie.Title = "New title"
					candidate.Movie.RequireExactContentID = mode != "ordinary_failure" && !missingContent
					if missingContent {
						candidate.Movie.ContentID = ""
					}
					inputs := makeInputs(&stubWorkflow{scrapeResult: candidate})
					inputs.MovieRepo = repo
					if mode == "no_repository" {
						inputs.MovieRepo = nil
					}
					cfg := ScrapePhaseConfig{Force: mode != "ordinary_failure", OnFileScraped: func(string, string, string) {
						current := inputs.Updater.(*stubUpdater).getResult("fixture.mp4")
						if mode != "ordinary_failure" && mode != "no_repository" {
							assert.Nil(t, current.Movie, "unvalidated candidate cannot enter an active envelope")
							encoded, err := jobpersist.Encode(jobpersist.Snapshot{ID: "active-refresh", Results: map[string]*resultstore.MovieResult{"fixture.mp4": current}})
							require.NoError(t, err)
							decoded, errs := jobpersist.Decode(encoded)
							require.Empty(t, errs)
							assert.Nil(t, decoded.Results["fixture.mp4"].Movie)
						}
						if mode == "cancel_before_persist" {
							cancel()
						}
					}}
					if mode == "query_error" || mode == "persist_panic" || mode == "cancel_during_persist" || mode == "ordinary_failure" {
						require.NoError(t, db.Callback().Query().Before("gorm:query").Register("fail_persist", func(tx *gorm.DB) {
							switch mode {
							case "persist_panic":
								panic("synthetic persist panic")
							case "cancel_during_persist":
								cancel()
								tx.AddError(context.Canceled)
							default:
								tx.AddError(errors.New("synthetic query failure"))
							}
						}))
					}
					NewScrapePhase().Run(ctx, inputs, []string{"fixture.mp4"}, cfg)
					require.NoError(t, db.Callback().Query().Remove("fail_persist"))
					result := inputs.Updater.(*stubUpdater).getResult("fixture.mp4")
					require.NotNil(t, result)
					if mode == "success" {
						require.NotNil(t, result.Movie)
						assert.True(t, result.Persisted)
						assert.False(t, result.Movie.RequireExactContentID)
						assert.Equal(t, "New title", result.Movie.Title)
					} else if mode == "ordinary_failure" || mode == "no_repository" {
						require.NotNil(t, result.Movie, "ordinary failed scrape review semantics are unchanged")
					} else {
						assert.Nil(t, result.Movie)
						assert.False(t, result.Persisted)
						encoded, err := jobpersist.Encode(jobpersist.Snapshot{ID: "refresh", Results: map[string]*resultstore.MovieResult{"fixture.mp4": result}})
						require.NoError(t, err)
						decoded, errs := jobpersist.Decode(encoded)
						require.Empty(t, errs)
						assert.Nil(t, decoded.Results["fixture.mp4"].Movie)
					}
					if mode != "success" {
						after, err := repo.FindByID(context.Background(), old.ID)
						require.NoError(t, err)
						assert.Equal(t, old, after)
					}
				})
			}
		})
	}
}
