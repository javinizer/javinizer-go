package worker

import (
	"context"
	"errors"
	"path/filepath"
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
	return &scrapeevidence.Report{
		Outcome: scrapeevidence.Available, SnapshotDigest: digest, AdmittedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		Observations: []scrapeevidence.Observation{
			{Source: "r18dev:derived_actress", SourceID: "7", Outcome: scrapeevidence.Available, JapaneseName: "Source evidence", Aliases: []string{"Whole alias"}},
			{Source: "r18dev:derived_actress", SourceID: "007", Outcome: scrapeevidence.Unmatched},
		},
	}
}

type g1EvidenceSpy struct {
	resultstore.Store
	atomicCalls, updateCalls, provCalls int
	fail                                bool
}

func (s *g1EvidenceSpy) UpdateFileResult(p string, r *resultstore.MovieResult) {
	s.updateCalls++
	s.Store.UpdateFileResult(p, r)
}
func (s *g1EvidenceSpy) SetProvenance(p string, pr *resultstore.ProvenanceData) {
	s.provCalls++
	s.Store.SetProvenance(p, pr)
}
func (s *g1EvidenceSpy) AtomicUpdateFileResultWithProvenance(p string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	s.atomicCalls++
	if s.fail {
		return errors.New("atomic unavailable")
	}
	return s.Store.AtomicUpdateFileResultWithProvenance(p, fn)
}

type g1EvidencePersistRepo struct {
	failingPersistRepo
	write func(context.Context, *models.Movie) (*models.Movie, error)
}

func (r g1EvidencePersistRepo) UpsertWithTranslations(ctx context.Context, m *models.Movie, _ []models.GenreTranslationData, _ []models.ActressTranslationData) (*models.Movie, error) {
	return r.write(ctx, m)
}

type g1EvidenceCancelPub struct {
	resultstore.Store
	cancel          context.CancelFunc
	accepted        *atomic.Bool
	calls           atomic.Int32
	afterAcceptance atomic.Bool
}

func (u *g1EvidenceCancelPub) AtomicUpdateFileResultWithProvenance(p string, fn func(*resultstore.MovieResult, *resultstore.ProvenanceData) (*resultstore.MovieResult, *resultstore.ProvenanceData, error)) error {
	if u.calls.Add(1) == 1 {
		u.afterAcceptance.Store(u.accepted.Load())
		u.cancel()
	}
	return u.Store.AtomicUpdateFileResultWithProvenance(p, fn)
}

func TestEvidencePublicationAndRescrape(t *testing.T) {
	for _, mode := range []string{"on", "off", "atomic failure"} {
		st := resultstore.New(1, []string{"file"})
		st.UpdateFileResult("file", &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusRunning})
		before, _ := st.GetMovieResult("file")
		spy := &g1EvidenceSpy{Store: st, fail: mode == "atomic failure"}
		cand := &resultstore.MovieResult{ResultID: "cand", Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ID", Title: "canonical"}}
		prov := &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}}
		if mode != "off" {
			prov.OfflineEvidence = workerEvidence("A")
		}
		publishInitialScrapeResult(spy, "file", cand, prov)
		got, _ := st.GetMovieResult("file")
		require.True(t, got.ResultID == "stable" && got.Revision == before.Revision+1)
		if mode == "on" {
			cand.Movie.Title, prov.OfflineEvidence.SnapshotDigest = "m", "m"
			got, _ = st.GetMovieResult("file")
			require.True(t, spy.atomicCalls == 1 && spy.updateCalls+spy.provCalls == 0 && got.Movie.Title == "canonical" && st.GetProvenance("file").OfflineEvidence.SnapshotDigest == "A")
		} else {
			require.True(t, st.GetProvenance("file").OfflineEvidence == nil && spy.updateCalls == 1 && spy.provCalls == 1)
		}
	}

	for _, mode := range []string{"error", "cancel", "panic", "success off", "success on"} {
		st := resultstore.New(1, []string{"file.mp4"})
		st.UpdateFileResult("file.mp4", &resultstore.MovieResult{ResultID: "stable", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "file.mp4", MovieID: "ID"}, Movie: &models.Movie{ID: "ID", Title: "old"}})
		st.SetProvenance("file.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "old"}, OfflineEvidence: workerEvidence("A")})
		before := st.SnapshotData()
		ctx, cancel := context.WithCancel(context.Background())
		sr := &scrape.ScrapeResult{Movie: &models.Movie{ID: "ID", Title: "new"}}
		if mode == "success on" {
			sr.OfflineEvidence = workerEvidence("B")
		}
		wf := &funcWorkflow{scrapeFn: func(context.Context, scrape.ScrapeCmd) (*scrape.ScrapeResult, *workflow.OrchestrationMeta, error) {
			switch mode {
			case "panic":
				panic("fixture panic")
			case "cancel":
				cancel()
			case "error":
				return sr, nil, errors.New("fixture error")
			}
			return sr, nil, nil
		}}
		out, err := NewRescrapePhase().Rescrape(ctx, rescrapePhaseInputs{WF: wf, ResultMap: st, Family: newMovieFamily(st, newKeyedMutexRegistry(), nil, "", ""), JobID: models.NewJobID()}, RescrapeCmd{MovieID: "ID", FilePath: "file.mp4"})
		cancel()
		if mode == "success on" || mode == "success off" {
			require.NoError(t, err)
			require.Equal(t, models.RescrapeStatusSuccess, out.Status)
			if mode == "success off" {
				require.True(t, st.GetProvenance("file.mp4").OfflineEvidence == nil && st.GetProvenance("file.mp4").FieldSources["title"] == "old")
			} else {
				out.OfflineEvidence.SnapshotDigest = "mut"
				require.Equal(t, "B", st.GetProvenance("file.mp4").OfflineEvidence.SnapshotDigest)
			}
		} else {
			require.Error(t, err)
			require.Equal(t, before.Provenance, st.SnapshotData().Provenance)
		}
	}
}

func TestEvidenceDeferredPersistenceAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	res := makeScrapeResult("TEST-001")
	res.OfflineEvidence = workerEvidence("A")
	in := makeInputs(&stubWorkflow{scrapeResult: res})
	st := resultstore.New(1, []string{"file.mp4"})
	in.Updater = st
	in.PosterGen = funcPosterGen{fn: func(ctx context.Context, _ string, _ *models.Movie) error { cancel(); return ctx.Err() }}
	NewScrapePhase().Run(ctx, in, []string{"file.mp4"}, ScrapePhaseConfig{})
	got, _ := st.GetMovieResult("file.mp4")
	require.True(t, got.Status == models.JobStatusCancelled && st.GetProvenance("file.mp4") == nil)

	for _, mode := range []string{"success", "panic", "cancel error", "cancel success", "atomic unavailable"} {
		c2, can2 := context.WithCancel(context.Background())
		r2 := makeScrapeResult("TEST-001")
		r2.OfflineEvidence = workerEvidence("A")
		in2 := makeInputs(&stubWorkflow{scrapeResult: r2})
		st2 := resultstore.New(1, []string{"file.mp4"})
		in2.Updater = st2
		if mode == "atomic unavailable" {
			in2.Updater = &g1EvidenceSpy{Store: st2, fail: true}
		}
		writes, initID := 0, ""
		in2.MovieRepo = g1EvidencePersistRepo{write: func(_ context.Context, m *models.Movie) (*models.Movie, error) {
			writes++
			initID = st2.SnapshotData().Results["file.mp4"].ResultID
			switch mode {
			case "panic":
				panic("DB panic")
			case "cancel error":
				can2()
				return nil, context.Canceled
			case "cancel success":
				can2()
			}
			return m, nil
		}}
		NewScrapePhase().Run(c2, in2, []string{"file.mp4"}, ScrapePhaseConfig{})
		can2()
		g2, _ := st2.GetMovieResult("file.mp4")
		require.True(t, writes == 1 && g2.ResultID == initID)
		if mode == "success" {
			require.True(t, g2.Persisted && st2.GetProvenance("file.mp4").OfflineEvidence.SnapshotDigest == "A")
		} else if p := st2.GetProvenance("file.mp4"); p != nil {
			require.Nil(t, p.OfflineEvidence)
		}
	}

	c3, can3 := context.WithCancel(t.Context())
	defer can3()
	files := []string{"first.mp4", "second.mp4", "queued.mp4"}
	r3 := makeScrapeResult("TEST-001")
	r3.OfflineEvidence = workerEvidence("queued")
	in3 := makeInputs(&stubWorkflow{scrapeResult: r3})
	st3 := resultstore.New(len(files), files)
	in3.Updater = st3
	ent, resume := make(chan struct{}, 2), make(chan struct{})
	var writes atomic.Int32
	in3.MovieRepo = g1EvidencePersistRepo{write: func(ctx context.Context, _ *models.Movie) (*models.Movie, error) {
		writes.Add(1)
		ent <- struct{}{}
		<-resume
		return nil, ctx.Err()
	}}
	done := make(chan struct{})
	go func() { NewScrapePhase().Run(c3, in3, files, ScrapePhaseConfig{Force: true}); close(done) }()
	<-ent
	<-ent
	can3()
	close(resume)
	<-done
	require.Equal(t, int32(2), writes.Load())
	for _, f := range files {
		g, _ := st3.GetMovieResult(f)
		require.True(t, g.Status == models.JobStatusCancelled && g.Movie == nil)
	}

	c4, can4 := context.WithCancel(t.Context())
	defer can4()
	r4 := makeScrapeResult("TEST-001")
	r4.OfflineEvidence = workerEvidence("accepted")
	in4 := makeInputs(&stubWorkflow{scrapeResult: r4})
	st4 := resultstore.New(1, []string{"file.mp4"})
	var acc atomic.Bool
	upd := &g1EvidenceCancelPub{Store: st4, cancel: can4, accepted: &acc}
	in4.Updater = upd
	in4.MovieRepo = g1EvidencePersistRepo{write: func(_ context.Context, mv *models.Movie) (*models.Movie, error) {
		acc.Store(true)
		return mv.Clone(), nil
	}}
	NewScrapePhase().Run(c4, in4, []string{"file.mp4"}, ScrapePhaseConfig{Force: true})
	g4, _ := st4.GetMovieResult("file.mp4")
	require.True(t, upd.calls.Load() == 2 && upd.afterAcceptance.Load() && g4.Status == models.JobStatusCancelled && g4.Movie == nil)

	st5 := resultstore.New(1, []string{"m.mp4"})
	st5.UpdateFileResult("m.mp4", &resultstore.MovieResult{Status: models.JobStatusCompleted, Persisted: true, Movie: &models.Movie{ID: "TEST-001", Title: "Committed"}})
	st5.SetProvenance("m.mp4", &resultstore.ProvenanceData{FieldSources: map[string]string{"title": "r18dev"}, OfflineEvidence: workerEvidence("cg")})
	b5, _ := st5.GetMovieResult("m.mp4")
	p5 := st5.GetProvenance("m.mp4")
	markUnpersistedEvidenceCancelled(st5, "m.mp4", context.Canceled)
	a5, _ := st5.GetMovieResult("m.mp4")
	require.Equal(t, b5, a5)
	require.Equal(t, p5, st5.GetProvenance("m.mp4"))
}

func TestForcedRefreshCandidatePublishedOnlyAfterPersistence(t *testing.T) {
	for _, missing := range []bool{false, true} {
		for _, mode := range []string{"cancel_before_persist", "cancel_during_persist", "query_error", "persist_panic", "success", "ordinary_failure", "no_repository"} {
			ctx, cancel := context.WithCancel(context.Background())
			db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "job.db"), LogLevel: "silent"})
			require.NoError(t, err)
			require.NoError(t, db.RunMigrationsOnStartup(ctx))
			repo := database.NewMovieRepository(db)
			old, _ := repo.Upsert(ctx, &models.Movie{ContentID: "old001", ID: "TEST-001", Title: "Saved"})
			cand := makeScrapeResult("TEST-001")
			cand.Movie.ContentID, cand.Movie.Title, cand.Movie.RequireExactContentID = old.ContentID, "New", mode != "ordinary_failure" && !missing
			if missing {
				cand.Movie.ContentID = ""
			}
			in := makeInputs(&stubWorkflow{scrapeResult: cand})
			if mode != "no_repository" {
				in.MovieRepo = repo
			}
			cfg := ScrapePhaseConfig{Force: mode != "ordinary_failure", OnFileScraped: func(string, string, string) {
				cur := in.Updater.(*stubUpdater).getResult("fixture.mp4")
				if mode != "ordinary_failure" && mode != "no_repository" {
					enc, _ := jobpersist.Encode(jobpersist.Snapshot{ID: "r", Results: map[string]*resultstore.MovieResult{"fixture.mp4": cur}})
					dec, errs := jobpersist.Decode(enc)
					assert.True(t, cur.Movie == nil && len(errs) == 0 && dec.Results["fixture.mp4"].Movie == nil)
				}
				if mode == "cancel_before_persist" {
					cancel()
				}
			}}
			if mode == "query_error" || mode == "persist_panic" || mode == "cancel_during_persist" || mode == "ordinary_failure" {
				require.NoError(t, db.Callback().Query().Before("gorm:query").Register("fail_persist", func(tx *gorm.DB) {
					switch mode {
					case "persist_panic":
						panic("synthetic panic")
					case "cancel_during_persist":
						cancel()
						tx.AddError(context.Canceled)
					default:
						tx.AddError(errors.New("synthetic query failure"))
					}
				}))
			}
			NewScrapePhase().Run(ctx, in, []string{"fixture.mp4"}, cfg)
			_ = db.Callback().Query().Remove("fail_persist")
			res := in.Updater.(*stubUpdater).getResult("fixture.mp4")
			switch mode {
			case "success":
				assert.True(t, res.Movie != nil && res.Persisted && !res.Movie.RequireExactContentID && res.Movie.Title == "New")
			case "ordinary_failure", "no_repository":
				assert.NotNil(t, res.Movie)
			default:
				assert.True(t, res.Movie == nil && !res.Persisted)
			}
			if mode != "success" {
				after, _ := repo.FindByID(context.Background(), old.ID)
				assert.Equal(t, old, after)
			}
			cancel()
			_ = db.Close()
		}
	}
}
