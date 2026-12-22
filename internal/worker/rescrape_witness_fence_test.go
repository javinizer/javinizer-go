package worker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

func rescrapeLifecycleShim(jobID models.JobID, fs afero.Fs, store resultstore.Store) rescrapeLifecycle {
	return rescrapeLifecycle{
		inputs: rescrapePhaseInputs{Fs: fs, TempDir: "/tmp", JobID: jobID, ResultMap: store},
		lookup: &resultstore.FileLookupResult{FilePath: "/f/a.mp4", OldMovieID: "ORIG-1"},
	}
}

func g2WitnessLifecycle(t *testing.T, movieID string, files map[string]string) (afero.Fs, models.JobID, string, resultstore.Store, rescrapeLifecycle) {
	t.Helper()
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	dir := mkPosterDir(t, fs, "/tmp", jobID.String(), files)
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", movieID, "")
	return fs, jobID, dir, store, rescrapeLifecycleShim(jobID, fs, store)
}

func TestRescrapeWitnessFencing(t *testing.T) {
	var cfe *EditAdmissionConflictError
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	dir := mkPosterDir(t, fs, "/tmp", jobID.String(), map[string]string{".promote-ABC-001.json": "{}", "ABC-001.jpg": "canon"})
	store := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(store, "f1.mp4", "res-1", "ABC-001", "")
	res, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "ABC-001"}, Status: scrape.StatusCompleted}},
		ResultMap: store, JobID: jobID, Fs: fs, TempDir: "/tmp",
	}, RescrapeCmd{MovieID: "ABC-001", FilePath: "f1.mp4"})
	require.ErrorAs(t, err, &cfe)
	assert.Nil(t, res)
	b, _ := afero.ReadFile(fs, filepath.Join(dir, "ABC-001.jpg"))
	assert.Equal(t, "canon", string(b))

	st2 := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(st2, "/f/a.mp4", "res-1", "CAN-1", "")
	mkPosterDir(t, fs, "/tmp", "JOB-RS", map[string]string{".promote-CAN-1.json": "{}"})
	fam := newMovieFamily(st2, newKeyedMutexRegistry(), fs, "/tmp", "JOB-RS")
	cur, _ := st2.GetMovieResult("/f/a.mp4")
	inc := &resultstore.MovieResult{ResultID: "res-1", Movie: &models.Movie{ID: "INC-1"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "INC-1"}}
	_, err = fam.CommitRescrape("/f/a.mp4", inc, cur.Revision, nil, nil, nil)
	require.ErrorAs(t, err, &cfe)
	seedFamilyResult(st2, "/f/b.mp4", "res-2", "CAN-1", "")
	sib, _ := st2.GetMovieResult("/f/b.mp4")
	before := st2.SnapshotData()
	_, err = fam.CommitRescrape("/f/a.mp4", inc, cur.Revision, map[string]uint64{"/f/b.mp4": sib.Revision}, nil, nil)
	require.ErrorAs(t, err, &cfe)
	require.Equal(t, before, st2.SnapshotData())

	fs3, _, dir3, _, lc3 := g2WitnessLifecycle(t, "ORIG-1", map[string]string{"PI-1.jpg": "canon", "FNC-1.jpg": "witness-era"})
	lc3.lookup.OldMovieID = "PI-1"
	fenceErr := &EditAdmissionConflictError{Message: "poster PI-1 promote witness unresolved"}
	_, err = withRescrapeStatus(lc3, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "PI-1"}}, fenceErr
	})
	require.ErrorIs(t, err, fenceErr)
	mustStatOK(t, fs3, filepath.Join(dir3, "PI-1.jpg"))

	parked := parkCanonicalPosterPair(fs3, dir3, "FNC-1", 0)
	mustWriteFile(t, fs3, filepath.Join(dir3, "FNC-1.jpg"), "gen-bytes")
	_, err = withRescrapeStatus(lc3, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = parked
		return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "FNC-1"}}, &EditAdmissionConflictError{Message: "poster FNC-1 promote witness unresolved"}
	})
	require.Error(t, err)
	b, _ = afero.ReadFile(fs3, filepath.Join(dir3, "FNC-1.jpg"))
	assert.Equal(t, "gen-bytes", string(b))
	mustStatOK(t, fs3, parked.cropBak)
}

func TestWithRescrapeStatus_CloseoutArbitration(t *testing.T) {
	t.Run("err-path, orphans, failed-gen, unreadable canon, unusual status", func(t *testing.T) {
		fs, jobID, dir, _, lc := g2WitnessLifecycle(t, "ORIG-1", map[string]string{"NEW-77.jpg": "ours", "REF-1.jpg": "orig-bytes"})
		_, err := withRescrapeStatus(lc, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "NEW-77"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, errors.New("net")
		})
		require.Error(t, err)
		mustNotExist(t, fs, filepath.Join(dir, "NEW-77.jpg"))

		_, err = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.preExistedPair, tx.parked = true, parkCanonicalPosterPair(fs, dir, "REF-1", 0)
			mustWriteFile(t, fs, filepath.Join(dir, "REF-1.jpg"), "loser-bytes")
			tx.genSHA = map[string]string{"REF-1.jpg": poster.SHA256Hex([]byte("loser-bytes"))}
			return nil, &resultstore.MovieResult{Movie: &models.Movie{ID: "REF-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, errors.New("cancel")
		})
		require.Error(t, err)
		b, _ := afero.ReadFile(fs, filepath.Join(dir, "REF-1.jpg"))
		assert.Equal(t, "orig-bytes", string(b))

		fsO, jidO, dirO, _, lcO := g2WitnessLifecycle(t, "NEW-9", map[string]string{"OLD-9-full.jpg": "x", "OLD-9.jpg": "sibling-live", "OLD-9.jpg.rsbak.a1.b2": "parked"})
		lcO.lookup.OldMovieID = "OLD-9"
		out, mr := &RescrapeResult{Status: models.RescrapeStatusSuccess, OrphanedMovieIDs: []string{"OLD-9"}}, &resultstore.MovieResult{Movie: &models.Movie{ID: "NEW-9"}}
		_, _ = withRescrapeStatus(lcO, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustStatOK(t, fsO, filepath.Join(dirO, "OLD-9.jpg"))
		require.NoError(t, fsO.Remove(filepath.Join(dirO, "OLD-9.jpg.rsbak.a1.b2")))
		_, _ = withRescrapeStatus(lcO, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustNotExist(t, fsO, filepath.Join(dirO, "OLD-9.jpg"))

		mustWriteFile(t, fsO, filepath.Join(dirO, "OLD-9-full.jpg"), "x")
		st2 := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
		seedFamilyResult(st2, "/f/a.mp4", "res-a", "NEW-9", "")
		seedFamilyResult(st2, "/f/b.mp4", "res-b", "OLD-9", "")
		lc2 := rescrapeLifecycleShim(jidO, fsO, st2)
		lc2.lookup.OldMovieID = "NEW-9"
		_, _ = withRescrapeStatus(lc2, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustStatOK(t, fsO, filepath.Join(dirO, "OLD-9-full.jpg"))
		lcErr := lcO
		lcErr.inputs.Fs = newOpenFailExactFS(fsO, dirO, errors.New("open wedged"))
		_, _ = withRescrapeStatus(lcErr, func(*posterTx) (*RescrapeResult, *resultstore.MovieResult, error) { return out, mr, nil })
		mustStatOK(t, fsO, filepath.Join(dirO, "OLD-9-full.jpg"))

		fsR, _, dirR, _, lcR := g2WitnessLifecycle(t, "RF-1", map[string]string{"RF-1.jpg": "committed-orig", "UPI-1.jpg": "pre-op", "PEND-1.jpg": "pre-op"})
		p1 := parkCanonicalPosterPair(fsR, dirR, "RF-1", 0)
		genErr := "download wedged"
		_, _ = withRescrapeStatus(lcR, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair = p1, true
			return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "RF-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true, PosterError: &genErr}}, nil
		})
		b, _ = afero.ReadFile(fsR, filepath.Join(dirR, "RF-1.jpg"))
		assert.Equal(t, "committed-orig", string(b))

		p2 := parkCanonicalPosterPair(fsR, dirR, "RF-1", 0)
		mustWriteFile(t, fsR, filepath.Join(dirR, "RF-1.jpg"), "fresh-bytes")
		_, _ = withRescrapeStatus(lcR, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair = p2, true
			return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "RF-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		b, _ = afero.ReadFile(fsR, filepath.Join(dirR, "RF-1.jpg"))
		assert.Equal(t, "fresh-bytes", string(b))

		pUpi := parkCanonicalPosterPair(fsR, dirR, "UPI-1", 0)
		mustWriteFile(t, fsR, filepath.Join(dirR, "UPI-1.jpg"), "ours-gen")
		lcW := lcR
		lcW.inputs.Fs = newOpenFailSuffixFS(fsR, "UPI-1.jpg", "read wedged")
		_, _ = withRescrapeStatus(lcW, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked, tx.preExistedPair, tx.genSHA = pUpi, true, map[string]string{"UPI-1.jpg": poster.SHA256Hex([]byte("ours-gen"))}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "UPI-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		mustStatOK(t, fsR, pUpi.cropBak)

		pPend := parkCanonicalPosterPair(fsR, dirR, "PEND-1", 0)
		mustWriteFile(t, fsR, filepath.Join(dirR, "PEND-1.jpg"), "gen-bytes")
		_, _ = withRescrapeStatus(lcR, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.parked = pPend
			return &RescrapeResult{Status: "pending"}, &resultstore.MovieResult{Movie: &models.Movie{ID: "PEND-1"}}, nil
		})
		b, _ = afero.ReadFile(fsR, filepath.Join(dirR, "PEND-1.jpg"))
		assert.Equal(t, "pre-op", string(b))
		_ = jobID
	})

	t.Run("fingerprint-gated own-leg delete, vanished leg, remove-fail", func(t *testing.T) {
		fs, _, dir, _, lc := g2WitnessLifecycle(t, "ORIG-1", map[string]string{"GATE-1-full.jpg": "our-full", "SWPD-9-full.jpg": "mine-full"})
		mineSHA := poster.SHA256Hex([]byte("our-full"))
		_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"GATE-1-full.jpg": mineSHA}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "GATE-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		mustNotExist(t, fs, filepath.Join(dir, "GATE-1-full.jpg"))

		mustWriteFile(t, fs, filepath.Join(dir, "GATE-1-full.jpg"), "sibling-full")
		_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"GATE-1-full.jpg": mineSHA}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "GATE-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		b, _ := afero.ReadFile(fs, filepath.Join(dir, "GATE-1-full.jpg"))
		assert.Equal(t, "sibling-full", string(b))

		_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"SWPR-9.jpg": "deadbeef"}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "SWPR-9"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})

		lcRm := lc
		lcRm.inputs.Fs = newRemoveFailSuffixFS(fs, "-full.jpg", "remove blocked")
		_, _ = withRescrapeStatus(lcRm, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
			tx.genSHA = map[string]string{"SWPD-9-full.jpg": poster.SHA256Hex([]byte("mine-full"))}
			return &RescrapeResult{Status: models.RescrapeStatusConflict}, &resultstore.MovieResult{Movie: &models.Movie{ID: "SWPD-9"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
		})
		mustStatOK(t, fs, filepath.Join(dir, "SWPD-9-full.jpg"))
	})
}

func TestRescrapeMarkersFencesAndOrphanPaths(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := mkPosterDir(t, fs, "/tmp", "JIF", nil)
	b := parkCanonicalPosterPair(fs, dir, "PI-4", 0)
	hit, err := poster.HasParkedRescrapeConflict(fs, dir, "PI-4")
	require.NoError(t, err)
	assert.True(t, hit)
	b.restore(nil)
	mustNotExist(t, fs, b.markerPath)

	b2 := parkCanonicalPosterPair(fs, dir, "PI-5", 0)
	assert.GreaterOrEqual(t, (&TempDirCleaner{fs: fs, tempDir: "/tmp"}).reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir), 1)
	mustNotExist(t, fs, b2.markerPath)

	wfs, wdir := witnessFixture(t)
	mustWriteFile(t, wfs, filepath.Join(wdir, ".inflight-PI-W.a1.b2"), "{}")
	assert.Equal(t, 0, (&TempDirCleaner{fs: newRemoveFailAllFS(wfs, "rm fail"), tempDir: "/tmp"}).reconcileParkedPosterBackups(context.Background(), "JOB-W1", wdir))

	mkPosterDir(t, fs, "/tmp", "JIF-X", map[string]string{".inflight-PI-1.abc123.df": "{}"})
	mkPosterDir(t, fs, "/tmp", "JOB-PK", map[string]string{"PI-1.jpg.rsbak.a1.b2": "parked"})
	jpf := mkPosterDir(t, fs, "/tmp", "JPF", map[string]string{".promote-abx-1.json": `{"poster_id":"abx-1","url":"https://x","result_id":"res-1"}`, ".promote-abx-2.json": `{}`})
	mkPosterDir(t, fs, "/tmp", "JPA", map[string]string{".promote-abx-8.json": `{"poster_id":"abx-8","url":"https://x","result_id":"res-1"}`})

	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, posterWitnessConflict(fs, "/tmp", "JIF-X", "PI-1"), &cfe)
	require.ErrorAs(t, posterWitnessConflict(fs, "/tmp", "JOB-PK", "PI-1"), &cfe)
	require.NoError(t, posterWitnessConflict(fs, "/tmp", "JOB-PK", "OTHER-1"))
	require.ErrorAs(t, posterWitnessConflictCore(fs, "/tmp", "JPA", "ABX-8"), &cfe)
	for _, tc := range []struct {
		dir, id string
		want    bool
	}{{jpf, "ABX-1", true}, {jpf, "ABX-2", true}, {jpf, "ZZZ-9", false}, {"/tmp/posters/NOPE", "ABX-1", false}} {
		h, e := poster.HasPendingPromoteWitness(fs, tc.dir, tc.id)
		require.NoError(t, e)
		assert.Equal(t, tc.want, h)
	}
	assert.Len(t, OrphanedPosterPaths([]string{"../victim", "safe-1", "with/slash"}, "NEW-1", "/tmp", models.NewJobID(), nil), 2)
	assert.Empty(t, OrphanedPosterPaths([]string{"sAmE"}, "SAME", "/tmp", models.NewJobID(), nil))
}

type g2FlipErrCtx struct {
	context.Context
	errs, when int64
	err        error
}

func (c *g2FlipErrCtx) Err() error {
	if atomic.AddInt64(&c.errs, 1) >= c.when {
		return c.err
	}
	return c.Context.Err()
}

func TestRescrapePosterBackupTeardownAndParkGuards(t *testing.T) {
	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	pdir := mkPosterDir(t, fs, "/tmp", jobID.String(), nil)
	st := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(st, "f1.mp4", "res-1", "GEN-9", "")
	_, err := NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "GEN-9"}, Status: scrape.StatusCompleted}},
		ResultMap: st, JobID: jobID, Fs: fs, TempDir: "/tmp",
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error {
			mustWriteFile(t, fs, filepath.Join(pdir, "GEN-9-full.jpg"), "gen-full")
			mustWriteFile(t, fs, filepath.Join(pdir, "GEN-9.jpg"), "gen-crop")
			return nil
		}},
	}, RescrapeCmd{MovieID: "GEN-9", FilePath: "f1.mp4"})
	require.NoError(t, err)
	mustStatOK(t, fs, filepath.Join(pdir, "GEN-9.jpg"))

	_, err = NewRescrapePhase().Rescrape(&g2FlipErrCtx{Context: context.Background(), when: 2, err: context.Canceled}, rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "CX-9"}, Status: scrape.StatusCompleted}},
		ResultMap: st, JobID: jobID, Fs: fs, TempDir: "/tmp",
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error {
			mustWriteFile(t, fs, filepath.Join(pdir, "CX-9-full.jpg"), "cf")
			return nil
		}},
	}, RescrapeCmd{MovieID: "CX-9", FilePath: "f1.mp4"})
	require.ErrorIs(t, err, context.Canceled)

	mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1-full.jpg"), "committed-full")
	mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1.jpg"), "committed-crop")
	_, err = NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
		WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "FPR-1"}, Status: scrape.StatusCompleted}},
		ResultMap: st, JobID: jobID, Fs: newOpenFailSuffixFS(fs, "FPR-1.jpg", "read wedged"), TempDir: "/tmp",
		PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error {
			mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1-full.jpg"), "gen-full")
			mustWriteFile(t, fs, filepath.Join(pdir, "FPR-1.jpg"), "gen-crop")
			return nil
		}},
	}, RescrapeCmd{MovieID: "FPR-1", FilePath: "f1.mp4"})
	require.ErrorContains(t, err, "poster fingerprint capture")
	c, _ := afero.ReadFile(fs, filepath.Join(pdir, "FPR-1.jpg"))
	assert.Equal(t, "committed-crop", string(c))

	base, jid2, dir2, st2, _ := g2WitnessLifecycle(t, "ORIG-C", map[string]string{"CT-1-full.jpg": "cf", "CT-1.jpg": "cc"})
	b := parkCanonicalPosterPair(base, dir2, "CT-1", 3)
	wedge := newCreateWedgeFS(base, ".commit-")
	b.fs = wedge
	var teardown func()
	lc := rescrapeLifecycleShim(jid2, wedge, st2)
	lc.inputs.onPosterTeardown = func(fn func()) { teardown = fn }
	_, err = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = b
		return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "CT-1"}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}, nil
	})
	require.NoError(t, err)
	teardown()
	mustNotExist(t, base, filepath.Join(dir2, "CT-1.jpg.rsbak."+b.nonce))

	teardown = nil
	_, _ = withRescrapeStatus(lc, func(tx *posterTx) (*RescrapeResult, *resultstore.MovieResult, error) {
		tx.parked = &rescrapePosterBackup{}
		return &RescrapeResult{Status: models.RescrapeStatusSuccess}, &resultstore.MovieResult{Movie: &models.Movie{ID: "LG-1"}}, nil
	})
	assert.Nil(t, teardown)

	reg := newKeyedMutexRegistry()
	pst := resultstore.New(1, []string{"f1.mp4"})
	seedFamilyResult(pst, "f1.mp4", "res-1", "PAN-1", "")
	memFS, jidP := afero.NewMemMapFs(), models.NewJobID()
	assert.Panics(t, func() {
		_, _ = NewRescrapePhase().Rescrape(context.Background(), rescrapePhaseInputs{
			WF:        &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "PAN-1"}, Status: scrape.StatusCompleted}},
			ResultMap: pst, JobID: jidP, Family: newMovieFamily(pst, reg, memFS, "/tmp", jidP.String()), Fs: memFS, TempDir: "/tmp",
			PosterGen: funcPosterGen{fn: func(context.Context, string, *models.Movie) error { panic("boom") }},
		}, RescrapeCmd{MovieID: "PAN-1", FilePath: "f1.mp4"})
	})
	done := make(chan struct{})
	go func() { rel := reg.Acquire("PAN-1"); rel(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("key leaked")
	}

	jdw := mkPosterDir(t, base, "/tmp", "JDW", map[string]string{"CV-9.jpg": "winner", "CV-9.jpg.rsbak.a1.b2": "preop"})
	(&rescrapePosterBackup{fs: newRemoveFailAllFS(base, "rm"), full: filepath.Join(jdw, "CV-9-full.jpg"), crop: filepath.Join(jdw, "CV-9.jpg"), cropBak: filepath.Join(jdw, "CV-9.jpg.rsbak.a1.b2"), hadCrop: true}).restore(func(string) (bool, bool) { return false, false })
	mustStatOK(t, base, filepath.Join(jdw, "CV-9.jpg.rsbak.a1.b2"))

	jsc := mkPosterDir(t, base, "/tmp", "J-SC", nil)
	bSC := parkCanonicalPosterPair(base, jsc, "SC-1", 2)
	mustWriteFile(t, base, bSC.commitPath, `{"poster_id":"SC-1","crop_sha":"x"}`)
	bSC.fs = newOpenFailExactFS(base, jsc, errors.New("wedged"))
	bSC.discard()
	mustStatOK(t, base, bSC.commitPath)

	jret := mkPosterDir(t, base, "/tmp", "J-RET", map[string]string{"RET-1.jpg.rsbak.a9.c9": "rival"})
	bRet := parkCanonicalPosterPair(base, jret, "RET-1", 3)
	mustWriteFile(t, base, bRet.commitPath, `{"poster_id":"RET-1"}`)
	bRet.discard()
	mustStatOK(t, base, bRet.commitPath)
	require.NoError(t, base.Remove(filepath.Join(jret, "RET-1.jpg.rsbak.a9.c9")))
	bRet.discard()
	mustNotExist(t, base, bRet.commitPath)

	jmo := mkPosterDir(t, base, "/tmp", "J-MO", map[string]string{".inflight-MO-1.a1.b2": ""})
	mp := filepath.Join(jmo, ".inflight-MO-1.a1.b2")
	(&rescrapePosterBackup{fs: base, markerPath: mp}).discard()
	(&rescrapePosterBackup{fs: base, commitPath: filepath.Join(jmo, ".commit-MO-1.a1.b2"), markerPath: mp}).discard()
	(&rescrapePosterBackup{fs: base}).discard()
	(&rescrapePosterBackup{fs: base, markerPath: "/t/marker"}).restore(nil)

	jdw2 := mkPosterDir(t, base, "/tmp", "J-DW", nil)
	bDW := parkCanonicalPosterPair(base, jdw2, "DW-1", 2)
	mustWriteFile(t, base, bDW.commitPath, `{"poster_id":"DW-1"}`)
	mustWriteFile(t, base, bDW.fullBak, "f")
	mustWriteFile(t, base, bDW.cropBak, "c")
	bDW.fs = newRemoveFailExactOrSuffixFS(base, filepath.ToSlash(bDW.fullBak), "rm")
	bDW.discard()
	mustStatOK(t, base, bDW.markerPath)

	parkCanonicalPosterPair(nil, "/x", "A-1", 0).restore(nil)
	parkCanonicalPosterPair(nil, "/x", "A-1", 0).discard()
	parkCanonicalPosterPair(base, "", "", 0).restore(nil)
	parkCanonicalPosterPair(base, "", "", 0).discard()
	require.ErrorContains(t, parkCanonicalPosterPair(newCreateWedgeFS(base, ".inflight-"), mkPosterDir(t, base, "/tmp", "JM", nil), "MK-1", 0).parkErr, "in-flight marker write")
	require.ErrorContains(t, parkCanonicalPosterPair(&hookFS{Fs: base, mkdirAll: func(afero.Fs, string, os.FileMode) error { return errors.New("mk") }}, "/tmp/posters/JMD", "MK-2", 0).parkErr, "poster backup dir")
	bStat := parkCanonicalPosterPair(newStatFailSuffixFS(base, "PA-9-full.jpg", os.ErrPermission), mkPosterDir(t, base, "/tmp", "J1", nil), "PA-9", 0)
	assert.True(t, bStat.hadFull && bStat.parkErr != nil)
	j2 := mkPosterDir(t, base, "/tmp", "J2", map[string]string{"PA-9-full.jpg": "f", "PA-9.jpg": "c"})
	bRn := parkCanonicalPosterPair(newSeqRenameFailFS(base, map[int]bool{1: true}), j2, "PA-9", 0)
	assert.True(t, !bRn.hadFull && bRn.hadCrop)
	(&rescrapePosterBackup{fs: base, full: filepath.Join(j2, "ZZ-1-full.jpg"), crop: filepath.Join(j2, "ZZ-1.jpg"), hadFull: true}).restore(nil)
	bPark := parkCanonicalPosterPair(base, mkPosterDir(t, base, "/tmp", "J3", map[string]string{"PA-9-full.jpg": "live"}), "PA-9", 0)
	bPark.fs = newSeqRenameFailFS(base, map[int]bool{1: true})
	bPark.restore(nil)
	mustStatOK(t, base, bPark.fullBak)
	bDisc := parkCanonicalPosterPair(base, mkPosterDir(t, base, "/tmp", "J4", map[string]string{"PA-9.jpg": "c"}), "PA-9", 0)
	bDisc.discard()
	mustNotExist(t, base, bDisc.cropBak)
	j5 := mkPosterDir(t, base, "/tmp", "J5", map[string]string{"PA-9.jpg": "first"})
	b1 := parkCanonicalPosterPair(base, j5, "PA-9", 0)
	mustWriteFile(t, base, filepath.Join(j5, "PA-9.jpg"), "second")
	b2 := parkCanonicalPosterPair(base, j5, "PA-9", 0)
	assert.NotEqual(t, b1.cropBak, b2.cropBak)
	b1.restore(nil)
	g1, _ := afero.ReadFile(base, filepath.Join(j5, "PA-9.jpg"))
	assert.Equal(t, "first", string(g1))
}

type g2NilEntryAccessor struct{ resultstore.Store }

func (n g2NilEntryAccessor) SnapshotData() resultstore.ResultSnapshot {
	sd := n.Store.SnapshotData()
	sd.Results["/f/nil.mp4"] = nil
	return sd
}

func TestOwnershipAndUsagePredicates(t *testing.T) {
	assert.False(t, anyResultUsesMovieID(nil, "X-1") || anyResultUsesMovieID(resultstore.New(0, nil), ""))
	st := resultstore.New(1, []string{"/f/x.mp4"})
	st.UpdateFileResult("/f/x.mp4", &resultstore.MovieResult{ResultID: "res-x", Status: models.JobStatusCompleted, FileMatchInfo: models.FileMatchInfo{Path: "/f/x.mp4", MovieID: "AL-1"}})
	assert.True(t, anyResultUsesMovieID(st, "AL-1") && !anyResultUsesMovieID(st, "UNRELATED-1"))
	st2 := resultstore.New(1, []string{"/f/x.mp4"})
	seedFamilyResult(st2, "/f/x.mp4", "res-x", "PI-1", "")
	assert.True(t, anyResultUsesMovieID(g2NilEntryAccessor{st2}, "PI-1") && !anyResultUsesMovieID(g2NilEntryAccessor{st2}, "OTHER-1"))

	fs, jobID := afero.NewMemMapFs(), models.NewJobID()
	mk := func(ids ...string) rescrapePhaseInputs {
		paths := make([]string, len(ids))
		for i := range ids {
			paths[i] = fmt.Sprintf("/f/%d.mp4", i)
		}
		s := resultstore.New(len(ids), paths)
		for i, id := range ids {
			seedFamilyResult(s, paths[i], fmt.Sprintf("res-%d", i), id, "")
		}
		return rescrapePhaseInputs{Fs: fs, TempDir: "/tmp", JobID: jobID, ResultMap: s}
	}
	mr := func(id string) *resultstore.MovieResult {
		return &resultstore.MovieResult{Movie: &models.Movie{ID: id}, OrchestrationState: models.OrchestrationState{PosterGenerated: true}}
	}
	assert.False(t, newPosterTx(mk("PI-1", "OTHER-9"), nil).ownsPosterLegs(mr("PI-1"), "PI-1"))
	assert.False(t, newPosterTx(mk("ORIG-1", "PI-2"), nil).ownsPosterLegs(mr("PI-2"), "PI-2"))
	free := mk("ORIG-1", "OTHER-9")
	assert.True(t, newPosterTx(free, nil).ownsPosterLegs(mr("NEW-77"), "NEW-77"))
	genErr := "wedged"
	bad := mr("NEW-77")
	bad.PosterError = &genErr
	assert.False(t, newPosterTx(free, nil).ownsPosterLegs(bad, "NEW-77"))
	pre := newPosterTx(free, nil)
	pre.preExistedPair = true
	assert.False(t, pre.ownsPosterLegs(mr("NEW-77"), "NEW-77"))
	assert.False(t, newPosterTx(free, nil).ownsPosterLegs(mr("NEW-77"), "") || (*posterTx)(nil).ownsPosterLegs(mr("NEW-77"), "NEW-77") || newPosterTx(free, nil).ownsPosterLegs(nil, "NEW-77") || newPosterTx(free, nil).ownsPosterLegs(&resultstore.MovieResult{}, "NEW-77"))
}
