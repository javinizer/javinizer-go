package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/mocks"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/javinizer/javinizer-go/internal/worker/jobpersist"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

// witnessJobRow encodes a durable job row whose single result carries the
// given movie ID — the arbiter the reconciler reads to decide commit-landed
// vs pre-commit-crash.
func witnessJobRow(t *testing.T, movieID string) *models.Job {
	return witnessJobRowRev(t, movieID, 0)
}

func witnessJobRowRev(t *testing.T, movieID string, rev uint64) *models.Job {
	t.Helper()
	res := map[string]*resultstore.MovieResult{
		"/f/a.mp4": {
			ResultID:      "res-1",
			Revision:      rev,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: movieID},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: movieID},
		},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	return &models.Job{Results: string(payload)}
}

func witnessFixture(t *testing.T) (afero.Fs, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W1"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	return fs, dir
}

// Pre-commit crash: durable row still references the old ID — files stranded
// at the NEW name are renamed BACK so the stored crop URL resolves again.
func TestReconcileRekeyWitnessesPreCommitCrashReverses(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9-full.jpg"), []byte("full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRow(t, "OLD-9"), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, n, "both legs reversed to the old identity")
	for _, name := range []string{"OLD-9-full.jpg", "OLD-9.jpg"} {
		_, statErr := fs.Stat(filepath.Join(dir, name))
		assert.NoError(t, statErr, "reversed file present at %s", name)
	}
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-9.json"))
	assert.Error(t, wErr, "witness swept after reconciliation")
}

// Commit landed (post-commit crash before the witness sweep): the row
// references the new ID — only the witness is removed, files untouched.
func TestReconcileRekeyWitnessesCommittedKeepsNewNames(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowRev(t, "NEW-9", 1), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "nothing reversed — the commit DID land")
	_, statErr := fs.Stat(filepath.Join(dir, "NEW-9.jpg"))
	assert.NoError(t, statErr)
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-9.json"))
	assert.Error(t, wErr, "leftover witness swept")
}

// codex r44 P2: a case-ONLY rekey crash on a case-sensitive fs: the durable
// row carries the OLD spelling; EqualFold arbitration would misread that as
// "committed" and sweep the witness without reversing.
func TestReconcileRekeyWitnessesCaseOnlyCrashReverses(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "ABC-123.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "abc-123", NewID: "ABC-123"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-abc-123.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRow(t, "abc-123"), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "case-only crash reverses on exact-match arbitration")
	_, statErr := fs.Stat(filepath.Join(dir, "abc-123.jpg"))
	assert.NoError(t, statErr)
}

// An orphaned job directory leaves witness arbitration to the staleness
// sweep — ReconcileRekeyWitnesses must not touch it.
func TestReconcileRekeyWitnessesOrphanedJobUntouched(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, database.ErrNotFound)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-9.json"))
	assert.NoError(t, wErr, "witness stays — no DB row to arbitrate")
}

// A corrupt witness is left in place (warn only) rather than mis-arbitrated.
func TestReconcileRekeyWitnessesCorruptWitnessSkipped(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), []byte("{not json"), 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-9.json"))
	assert.NoError(t, wErr)
}

// No fs / no repo → full no-op.
func TestReconcileRekeyWitnessesNilGuards(t *testing.T) {
	assert.Equal(t, 0, func() int { n, _ := (&TempDirCleaner{}).ReconcileRekeyWitnesses(context.Background()); return n }())
	assert.Equal(t, 0, func() int {
		n, _ := (&TempDirCleaner{fs: afero.NewMemMapFs()}).ReconcileRekeyWitnesses(context.Background())
		return n
	}())
}

// codex r50 P2: a rekey MUST refuse to step on an unresolved witness — the
// previous rekey's stranded moves would lose their only recovery record.
func TestUpdateMovieFamilyRekeyRejectsUnresolvedWitness(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "SSNI-R1", NewID: "SSNI-OLD-NEW"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-SSNI-R1.json"), witness, 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	var conflict *EditAdmissionConflictError
	require.ErrorAs(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-NEW2"}), &conflict)
	// audit F5: same-identity saves are ALSO fenced now — a plain PATCH's
	// post-commit eviction could delete old-ID legs while a move is stranded,
	// and the reconciler would then resurrect the stale leg.
	require.ErrorAs(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-R1"}), &conflict, "non-rekey edits fenced while the rekey witness is unresolved")
	data, _ := afero.ReadFile(fs, filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.Contains(t, string(data), "SSNI-OLD-NEW", "the original witness content is untouched")
}

// codex r52 P2: a case-folded multipart sibling already at the new spelling
// must NOT satisfy the committed check -- the old-spelling part still exists,
// so the rekey never landed.
func TestReconcileRekeyWitnessesCaseFoldedSiblingNotCommitted(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "ABC-123.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "ABC-123.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "abc-123", NewID: "ABC-123", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-abc-123.json"), witness, 0o644))

	res := map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-a", Revision: 0, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "abc-123"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "abc-123"}},
		"/f/b.mp4": {ResultID: "res-b", Revision: 5, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ABC-123"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "ABC-123"}},
	}
	payload, merr := json.Marshal(res)
	require.NoError(t, merr)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: string(payload)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "old spelling still present -- rekey did not commit -- reverse")
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "abc-123.jpg"))
	assert.Equal(t, "new", string(content), "original bytes moved back to the old name")
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-abc-123.json"))
	assert.Error(t, wErr, "witness swept after reversal")
}

// The writer side of the contract: a successful rekey always sweeps its
// witness, so a clean save leaves nothing for the reconciler to arbitrate.
func TestUpdateMovieFamilyRekeySweepsWitnessOnSuccess(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	require.NoError(t, m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"}))
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.Error(t, wErr, "witness swept once the commit landed")
}

// codex P2: the promotion writer names witnesses with url.PathEscape
// (.promote-A%20B.json); the rekey fence must probe the SAME encoded name or
// an unresolved promotion on an ID containing spaces slips past the fence.
func TestRekeyBlockedByEscapedPromoteWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "AB 12", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-AB%2012.json"), []byte("{}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "AB 12"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "AB 13"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "promote witness unresolved", "encoded promote witness must fence the rekey")
}

// codex P2 arbitration fence: a same-family WHOLE-MOVIE PATCH (no rekey)
// still advances the result revision; with an unresolved promote witness
// outstanding that revision bump would make the startup reconciler
// misdeclare the pending promotion committed. Refuse until reconciled.
func TestWholeMoviePatchFencedByPromoteWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-SSNI-R1.json"), []byte("{}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-R1", Title: "renamed"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "promote witness unresolved")
}

// Same fence via an outstanding CROP witness naming the poster.
func TestWholeMoviePatchFencedByCropWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-SSNI-R1.crop-1.json"), []byte("{\"poster_id\":\"SSNI-R1\"}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-R1", Title: "renamed"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness unresolved")
}

// Field-level cherry-picks advance the revision too — same fence applies.
func TestApplyFieldOverrideFencedByPromoteWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-SSNI-R1.json"), []byte("{}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	_, _, err := m.ApplyFieldOverride(context.Background(), "res-1", "title", "dmm")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "promote witness unresolved")
}

func TestApplyFieldOverrideFencedByCropWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-SSNI-R1.crop-9.json"), []byte("{\"poster_id\":\"SSNI-R1\"}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	_, _, err := m.ApplyFieldOverride(context.Background(), "res-1", "title", "dmm")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness unresolved")
}

// nil/zero env and empty poster id gracefully pass the fence.
func TestPosterWitnessFenceEnvEdges(t *testing.T) {
	assert.NoError(t, posterWitnessFence(nil, "SSNI-R1"))
	assert.NoError(t, posterWitnessFence(&posterEditEnv{}, "SSNI-R1"))
	assert.NoError(t, posterWitnessFence(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "J"}, ""))
}

// audit F7: the single-save surface (UpdateMovie → updateMovieSingleLocked)
// advances the revision like UpdateMovieFamily — it must be fenced too.
func TestUpdateMovieSingleFencedByPromoteWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-SSNI-R1.json"), []byte("{}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.updateMovieSingleLocked(context.Background(), "/f/a.mp4", &models.Movie{ID: "SSNI-R1", Title: "x"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "promote witness unresolved")
}

// The parked-marker probe inside the full witness fence fails closed.
func TestPosterWitnessConflictParkedScanErrorFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JXP"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	fs := newOpenFailAfterNFS(mem, dir, 4) // promote stat + rekey scan ok; parked scan wedges
	err := posterWitnessConflict(fs, "/tmp", "JXP", "PI-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "backup-scan")
	fresh := newOpenFailAfterNFS(mem, dir, 4) // fresh counter: same gating layout
	require.NoError(t, posterWitnessConflictCore(fresh, "/tmp", "JXP", "PI-1"), "core never reads the parked probe")
}

// audit F-R6-1: inbound fence matches NewID by content — an edit or rescrape
// resolving INTO a pending witness's destination is refused.
func TestFenceMatchesRekeyWitnessNewID(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-N"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-7.json"), []byte("{\"old_id\":\"OLD-7\",\"new_id\":\"NEW-7\"}"), 0o644))
	err := posterWitnessConflict(fs, "/tmp", "JOB-N", "NEW-7")
	require.Error(t, err, "NewID matched by content")
	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, err, &cfe)
	require.NoError(t, posterWitnessConflict(fs, "/tmp", "JOB-N", "UNRELATED-7"), "unrelated passes")
}

// audit F-R6-1: relocation refuses to move bytes into an identity that a
// pending witness names as its destination.
func TestRekeyDestinationFencedByPendingWitness(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	w, _ := json.Marshal(poster.RekeyWitness{OldID: "OTHER-X", NewID: "SSNI-N9"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OTHER-X.json"), w, 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, err, &cfe)
	assert.Contains(t, err.Error(), "destination")
	for _, name := range []string{"SSNI-R1-full.jpg", "SSNI-R1.jpg"} {
		_, statErr := fs.Stat(filepath.Join(dir, name))
		assert.NoError(t, statErr, "originals untouched on destination fence")
	}

	// fail-closed on scan wedges
	base2 := afero.NewMemMapFs()
	dir2 := filepath.Join("/tmp", "posters", "JOB-W")
	require.NoError(t, base2.MkdirAll(dir2, 0o755))
	require.NoError(t, afero.WriteFile(base2, filepath.Join(dir2, ".rekey-x.json"), []byte("{}"), 0o644))
	store2 := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store2, "/f/a.mp4", "res-1", "SSNI-R1", "")
	pe2 := newEditorForStore(store2)
	pe2.attachEnv(&posterEditEnv{fs: newOpenFailSuffixFS(base2, ".rekey-x.json", "open wedged"), tempDir: "/tmp", jobID: "JOB-W"})
	m2 := &LockedMovieOps{pe: pe2, movieID: "SSNI-R1"}
	err2 := m2.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err2)
	assert.Contains(t, err2.Error(), "witness scan", "scan wedge ⇒ hard error")
}

func TestRekeyWitnessIDsEdges(t *testing.T) {
	fs := afero.NewMemMapFs()
	hit, err := poster.HasPendingRekeyWitness(fs, "/no/such/dir", "X-1")
	assert.False(t, hit)
	assert.NoError(t, err, "absent dir is not an error")

	dir := "/tmp/posters/JE"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-x.json"), []byte("{corrupt"), 0o644))
	hit, err = poster.HasPendingRekeyWitness(fs, dir, "X-1")
	assert.False(t, hit)
	assert.NoError(t, err, "corrupt payload skips to reconciler ownership")
}

func TestPosterWitnessFenceCropDirReadError(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JB"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	fs := newOpenFailAfterNFS(mem, dir, 2) // folded promote scan #1, rekey scan #2; the crop scan (#3) wedges now
	err := posterWitnessFence(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JB"}, "PI-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness scan")
}

// audit F5+F-R6-1: the content-based rekey scan fails closed — a wedge on
// EITHER the directory listing or a witness file read must fence.
func TestPosterWitnessFenceRekeyStatErrorFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-9"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, ".rekey-SSNI-R1.json"), []byte("{\"old_id\":\"SSNI-R1\"}"), 0o644))
	fs := newOpenFailSuffixFS(mem, ".rekey-SSNI-R1.json", "open wedged")
	err := posterWitnessFence(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"}, "SSNI-R1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rekey witness check")
}

// codex P2 fail-closed: a directory LISTING error (not mere absence) also
// fails the scan closed.
func TestRekeyCropWitnessScanDirErrorFailsClosed(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	base := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, base.MkdirAll(dir, 0o755))
	fs := newOpenFailSuffixFS(base, "JOB-9", "open wedged")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "witness scan", "listing wedges fail the poster-witness scans closed")
}

// codex r41 P2b: a failed reverse rename must NOT sweep the witness — it is
// the only recovery marker for the stranded new-ID bytes.

func TestReconcileRekeyWitnessesRetainsWitnessOnReversalFailure(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "NEW-9.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9"})
	wpath := filepath.Join(dir, ".rekey-OLD-9.json")
	require.NoError(t, afero.WriteFile(base, wpath, witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRow(t, "OLD-9"), nil)
	fs := newRenameFailAllFS(base, "simulated rename failure")
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "no reversal happened (rename failed)")
	_, wErr := base.Stat(wpath)
	assert.NoError(t, wErr, "witness retained for the next startup retry")
}

// codex r41 P2a: the production bootstrap path never starts the periodic
// stale-cleanup goroutine, so witness reconciliation must run synchronously
// inside NewJobStore BEFORE job reconstruction (which would otherwise let
// ClearMissingTempPosters clear the valid-looking old crop URL).
func TestNewJobStoreReconcilesWitnessesAtStartup(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-W2"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-22.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-22", NewID: "NEW-22"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-22.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().List(mock.Anything).Return([]models.Job{}, nil)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W2").Return(witnessJobRow(t, "OLD-22"), nil)

	s := NewJobStore(repo, nil, nil, "/tmp", nil, fs)
	require.NotNil(t, s)
	_, statErr := fs.Stat(filepath.Join(dir, "OLD-22.jpg"))
	assert.NoError(t, statErr, "startup reconcile reversed the stranded relocation")
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-22.json"))
	assert.Error(t, wErr, "witness swept after startup reconciliation")
}

// The committed-detection scan must glide over nil rows and nil-movie rows
// without flipping either gate — legless cases reverse-and-sweep cleanly.
func TestReconcileRekeySkipsNilRows(t *testing.T) {
	fs, dir := witnessFixture(t)
	w, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-N", NewID: "NEW-N"})
	require.NoError(t, afero.WriteFile(fs, dir+"/.rekey-nil.json", w, 0o644))
	res := map[string]*resultstore.MovieResult{
		"/f/nilrow.mp4": nil,
		"/f/nilmovie.mp4": {
			ResultID:      "res-n",
			Revision:      3,
			Status:        models.JobStatusCompleted,
			Movie:         nil,
			FileMatchInfo: models.FileMatchInfo{Path: "/f/nilmovie.mp4"},
		},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: string(payload)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(dir + "/.rekey-nil.json")
	assert.Error(t, wErr, "nothing to reverse → witness swept")
}

// JobEditor-seam coverage: the WithEcho passthrough delegates to the editor
// inside the section and surfaces the echo.
func TestJobEditorWithEchoDelegates(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "JEDO-1", "")
	ed := &BatchJob{results: store, lifecycle: &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}, posterEditor: NewPosterEditor(store, nil)}
	rev, fam, err := ed.UpdateMovieFamilyWithEcho(context.Background(), "JEDO-1", "res-1", &models.Movie{ID: "JEDO-1", Title: "echo"}, FamilySaveOptions{})
	require.NoError(t, err)
	require.NotNil(t, rev)
	require.Len(t, fam, 1)
	live, lerr := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, lerr)
	assert.Equal(t, live.Revision, *rev, "echo = committed revision")
}

// The destination-scan wedge inside relocation hard-errors (fail closed).
func TestRekeyDestinationScanWedgeFailsClosed(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	mem := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-DW")
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, ".rekey-x.json"), []byte("{\"old_id\":\"UNREL\",\"new_id\":\"UNREL2\"}"), 0o644))
	// probe ledger (codex cloud P1 folded scans): promote ReadDir #1, rekey
	// ReadDir #2 + witness read #3, in-flight ReadDir #4, crop ReadDir #5 —
	// wedge #6 = the relocation's destination content scan.
	fs := newOpenFailAfterNFS(mem, "/tmp/posters/JOB-DW", 5)
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-DW"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "destination check", "destination scan wedge rejects the rekey")
}

// audit F-R8-1: the witness pin, canonical ID and revision all derive from
// ONE result (the first MOVIE-BEARING family part) — a movie-less failed
// sibling part must never supply a divergent pin.
func TestRekeyWitnessPinSkipsMovielessPart(t *testing.T) {
	store3 := resultstore.New(2, []string{"/f/a.mp4", "/f/b.mp4"})
	store3.UpdateFileResult("/f/a.mp4", &resultstore.MovieResult{
		ResultID: "res-bad", Status: models.JobStatusFailed, Revision: 1,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "MIX-9"}, // Movie nil (failed scrape)
	})
	seedFamilyResult(store3, "/f/b.mp4", "res-ok", "MIX-9", "")
	cur, curErr := store3.GetMovieResult("/f/b.mp4")
	require.NoError(t, curErr)
	okRevision := cur.Revision

	base3 := afero.NewMemMapFs()
	dir3 := filepath.Join("/tmp", "posters", "JOB-PN")
	require.NoError(t, base3.MkdirAll(dir3, 0o755))
	require.NoError(t, afero.WriteFile(base3, filepath.Join(dir3, "MIX-9.jpg"), []byte("x"), 0o644))
	committer3 := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-PN", newKeyedMutexRegistry())
	pe3 := newEditorForStore(store3)
	fsWedge := newSeqRenameFailFS(base3, map[int]bool{3: true})
	pe3.attachEnv(&posterEditEnv{fs: fsWedge, tempDir: "/tmp", jobID: "JOB-PN", committer: committer3, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m3 := &LockedMovieOps{pe: pe3, movieID: "MIX-9"}
	require.Error(t, m3.UpdateMovieFamily(context.Background(), &models.Movie{ID: "MIX-N9"}))
	data, rerr := afero.ReadFile(base3, filepath.Join(dir3, ".rekey-MIX-9.json"))
	require.NoError(t, rerr, "witness retained")
	var w poster.RekeyWitness
	require.NoError(t, json.Unmarshal(data, &w))
	assert.Equal(t, "res-ok", w.ResultID, "pin follows the MOVIE-bearing part, not the failed sibling")
	assert.Equal(t, okRevision, w.PrevRevision, "revision matches the pinned part")
}

// audit F-R9-1: relocation refuses when a park backup exists under the NEW
// identity too — a foreign family's rescrape litter its losing closeout
// would otherwise restore over our committed bytes.
func TestRekeyDestinationFencedByParkedBackup(t *testing.T) {
	store, fs, dir := familyRelocationSetup(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "SSNI-N9.jpg.rsbak.a1.b2"), []byte("litter"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, err, &cfe)
	assert.Contains(t, err.Error(), "in-flight rescrape")
	require.NoError(t, fs.Remove(filepath.Join(dir, "SSNI-N9.jpg.rsbak.a1.b2")))

	// destination wedge fails CLOSED: second relocation scan (dest backup) —
	// 5th dir Open: fence rekey(1), fence crop(2), dest witness content(3),
	// source backup(4), dest backup(5 wedged)
	fs2 := newOpenFailAfterNFS(fs, dir, 6)
	pe.attachEnv(&posterEditEnv{fs: fs2, tempDir: "/tmp", jobID: "JOB-9"})
	err = m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "backup-scan", "destination scan wedge fails the relocation")
}

// codex P1: unsafe scraper IDs must never move bytes outside the job dir.
func TestParkCanonicalPosterPairRejectsTraversalID(t *testing.T) {
	fs := afero.NewMemMapFs()
	bad := filepath.Join(t.TempDir(), "..", "escape-full.jpg") // resolution guard test
	_ = bad
	b := parkCanonicalPosterPair(fs, "/tmp/posters/JOB-X", "../escape", 0)
	assert.False(t, b.hadFull, "traversal ID: no parking of outside paths")
	assert.False(t, b.hadCrop)
	assert.Nil(t, b.parkErr) // leg-mark semantics unarmed; generation proceeds only via manager's own safety gates
}

// codex P2: a parked leg that refuses to move aborts BEFORE any generation —
// no recoverable copy, no committed-state loss.
func TestRescrapeParkFailureAbortsGeneration(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "PF-9", "")
	fs := afero.NewMemMapFs()
	jobID := models.NewJobID()
	dir := filepath.Join("/tmp", "posters", jobID.String())
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PF-9.jpg"), []byte("committed"), 0o644))
	wedgedFS := newSeqRenameFailFS(fs, map[int]bool{1: true})
	wf := &stubRescrapeWorkflow{scrapeResult: &scrape.ScrapeResult{Movie: &models.Movie{ID: "PF-9"}, Status: scrape.StatusCompleted}}
	inputs := rescrapePhaseInputs{
		WF: wf, ResultMap: store, JobID: jobID,
		PosterGen: funcPosterGen{},
		Fs:        wedgedFS, TempDir: "/tmp",
		Family: newMovieFamily(store, lockerFunc(func([]string) func() { return func() {} }), wedgedFS, "/tmp", jobID.String()),
	}
	phase := NewRescrapePhase()
	_, err := phase.Rescrape(context.Background(), inputs, RescrapeCmd{MovieID: "PF-9", FilePath: "/f/a.mp4"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "backup park")
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "PF-9.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "committed", string(got), "pre-existing bytes never moved nor overwritten")
}

// codex cloud P1: a target rekeyed to another family between handler
// resolution and key acquisition must 409 — never commit the payload to the
// old family's siblings while the target lives elsewhere.
func TestUpdateMovieFamilyRejectsMovedFamilyInKey(t *testing.T) {
	store := flipStore(t)
	lk := &flipFMLookup{Store: store, byCall: map[int]string{1: "NEWB-1"}, vanish: map[int]bool{}}
	pe := NewPosterEditor(lk, nil)
	pe.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-MV"})
	err := pe.UpdateMovieFamily(context.Background(), "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "moved"}, FamilySaveOptions{})
	require.Error(t, err)
	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, err, &cfe, "moved family surfaces as admission conflict (409 upstream)")
	assert.Contains(t, err.Error(), "moved to family")
	cur, gerr := store.GetMovieResult("/f/a.mp4")
	require.NoError(t, gerr)
	assert.NotEqual(t, "moved", cur.Movie.Title, "payload never committed to the old family's row")
}

// familyGrowLookup simulates a concurrent rescrape joining a new result into
// the family between the client's snapshot and the keyed save.
type familyGrowLookup struct {
	resultstore.Store
	extraPath   string
	extraResult *resultstore.MovieResult
}

func (l *familyGrowLookup) FindFilePathsForMovieID(id string) []string {
	return append(l.Store.FindFilePathsForMovieID(id), l.extraPath)
}

func (l *familyGrowLookup) GetMovieResult(fp string) (*resultstore.MovieResult, error) {
	if fp == l.extraPath {
		return l.extraResult, nil
	}
	return l.Store.GetMovieResult(fp)
}

// codex cloud P1 multipart: the map path ingests every guarded ID and joins
// the target — a grown member conflicts identically to the scalar form.
func TestUpdateMovieFamilyMultipartMapConflictsOnGrownFamily(t *testing.T) {
	base := flipStore(t)
	cur, _, ok := base.GetFileResultByResultID("res-flip")
	require.True(t, ok)
	lk := &familyGrowLookup{
		Store:       base,
		extraPath:   "/f/ghost.mp4",
		extraResult: &resultstore.MovieResult{ResultID: "res-ghost", Revision: 9, Movie: &models.Movie{ID: "PING-1"}},
	}
	pe := NewPosterEditor(lk, nil)
	pe.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-GM"})
	err := pe.UpdateMovieFamily(context.Background(), "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "save"}, FamilySaveOptions{ExpectedResultRevisions: map[string]uint64{"res-flip": cur.Revision}})
	require.Error(t, err)
	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, err, &cfe)
	assert.Contains(t, err.Error(), "result set of family")
}

// codex cloud P1 control: ID-less family rows are not membership evidence —
// the drift check skips them and the guarded save proceeds.
func TestUpdateMovieFamilyMembershipSkipsIDlessRows(t *testing.T) {
	base := flipStore(t)
	cur, _, ok := base.GetFileResultByResultID("res-flip")
	require.True(t, ok)
	rev := cur.Revision
	lk := &familyGrowLookup{
		Store:       base,
		extraPath:   "/f/idlest.mp4",
		extraResult: &resultstore.MovieResult{},
	}
	pe := NewPosterEditor(lk, nil)
	pe.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-IDL"})
	err := pe.UpdateMovieFamily(context.Background(), "PING-1", "res-flip", &models.Movie{ID: "PING-1", Title: "save"}, FamilySaveOptions{ExpectedResultRevision: &rev})
	require.NoError(t, err)
	got, gerr := base.GetMovieResult("/f/a.mp4")
	require.NoError(t, gerr)
	assert.Equal(t, "save", got.Movie.Title, "guarded save committed")
}

// famIDClearedLookup strips FileMatchInfo.MovieID on a single result ID so
// the echo-capture fallback arm is observable — post-commit results normally
// carry a normalized MovieID, making the fallback defensive.
type famIDClearedLookup struct {
	resultstore.Store
	clearID string
}

func (l famIDClearedLookup) GetFileResultByResultID(id string) (*resultstore.MovieResult, string, bool) {
	r, fp, ok := l.Store.GetFileResultByResultID(id)
	if !ok || r == nil || id != l.clearID {
		return r, fp, ok
	}
	c := r.Clone()
	c.FileMatchInfo.MovieID = ""
	return c, fp, ok
}

// F-R15-1 fallback: an empty FileMatchInfo.MovieID falls back to the stored
// Movie.ID for the family key before revision mapping.
func TestUpdateMovieFamilyWithEchoFamIDFallsBackToMovieID(t *testing.T) {
	store := resultstore.New(1, []string{"/f/e.mp4"})
	seedFamilyResult(store, "/f/e.mp4", "res-e2", "FALL-2", "")
	pe := NewPosterEditor(famIDClearedLookup{Store: store, clearID: "res-e2"}, nil)
	pe.attachEnv(&posterEditEnv{fs: afero.NewMemMapFs(), tempDir: "/tmp", jobID: "JOB-F2"})
	rev, fam, err := pe.UpdateMovieFamilyWithEcho(context.Background(), "FALL-2", "res-e2", &models.Movie{ID: "FALL-2", Title: "fallback"}, FamilySaveOptions{})
	require.NoError(t, err)
	require.NotNil(t, rev)
	require.NotEmpty(t, fam)
	require.Contains(t, fam, "res-e2")
}

// audit F-R7-1: relocation pins the initiating ResultID in the witness.
func TestRekeyWitnessPinnedResultID(t *testing.T) {
	store3 := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store3, "/f/a.mp4", "res-3", "SSNI-R7", "")
	base3 := afero.NewMemMapFs()
	dir3 := filepath.Join("/tmp", "posters", "JOB-7")
	require.NoError(t, base3.MkdirAll(dir3, 0o755))
	require.NoError(t, afero.WriteFile(base3, filepath.Join(dir3, "SSNI-R7.jpg"), []byte("x"), 0o644))
	committer3 := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-7", newKeyedMutexRegistry())
	pe3 := newEditorForStore(store3)
	fsWedge := newSeqRenameFailFS(base3, map[int]bool{3: true}) // witness(1), forward(2), reverse-fail(3)
	pe3.attachEnv(&posterEditEnv{fs: fsWedge, tempDir: "/tmp", jobID: "JOB-7", committer: committer3, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m3 := &LockedMovieOps{pe: pe3, movieID: "SSNI-R7"}
	require.Error(t, m3.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N7"}))
	data, rerr := afero.ReadFile(base3, filepath.Join(dir3, ".rekey-SSNI-R7.json"))
	require.NoError(t, rerr, "witness retained on incomplete rollback")
	var w poster.RekeyWitness
	require.NoError(t, json.Unmarshal(data, &w))
	assert.Equal(t, "res-3", w.ResultID, "initiating result pinned")
	assert.Equal(t, "SSNI-R7", w.OldID)
	assert.Equal(t, "SSNI-N7", w.NewID)
}

// audit F-R7-1: arbitration with a pinned ResultID ignores a sibling family
// still on the old spelling.
func TestReconcileRekeyScopedToPinnedResult(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9-full.jpg"), []byte("newfull"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9.jpg"), []byte("newcrop"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "OLD-9.jpg"), []byte("oldcrop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9", PrevRevision: 0, ResultID: "res-a"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(envelopeRow(t, "JOB-W1", map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-a", Revision: 1, Movie: &models.Movie{ID: "NEW-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "NEW-9"}},
		"/f/b.mp4": {ResultID: "res-b", Revision: 0, Movie: &models.Movie{ID: "OLD-9"}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "OLD-9"}},
	}), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "sibling's OLD presence does not flip the pinned result's commit → no reversal")
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-9.json"))
	assert.Error(t, wErr, "witness swept after committed arbitration")
	_, newErr := fs.Stat(filepath.Join(dir, "NEW-9.jpg"))
	assert.NoError(t, newErr, "committed new bytes stay")
}

// audit F-R7-1: relocation refuses when a SIBLING family shares the canonical
// poster ID.
func TestRekeyRefusedWhenSiblingSharesCanonicalID(t *testing.T) {
	store := resultstore.New(5, []string{"/f/a.mp4", "/f/b.mp4", "/f/c.mp4", "/f/d.mp4", "/f/e.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-a", "SHAR-1", "")
	// Sibling family: SAME canonical movie ID under a DIFFERENT matcher alias.
	store.UpdateFileResult("/f/b.mp4", &resultstore.MovieResult{
		ResultID:      "res-b",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "SHAR-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "sibling-alias"},
	})
	store.SetFileMatchInfo("/f/b.mp4", models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "sibling-alias"})
	// Rows the sibling-scan must SKIP: movieless + wrong canonical.
	store.UpdateFileResult("/f/c.mp4", &resultstore.MovieResult{
		ResultID: "res-c", Status: models.JobStatusRunning,
		FileMatchInfo: models.FileMatchInfo{Path: "/f/c.mp4", MovieID: "OTHER-9"},
	})
	store.UpdateFileResult("/f/d.mp4", &resultstore.MovieResult{
		ResultID:      "res-d",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "UNREL-5"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/d.mp4", MovieID: "UNREL-5"},
	})
	// Shares the canonical ID but has NO matcher alias → not a family; the
	// sibling scan skips it without fencing.
	store.UpdateFileResult("/f/e.mp4", &resultstore.MovieResult{
		ResultID:      "res-e",
		Status:        models.JobStatusCompleted,
		Movie:         &models.Movie{ID: "SHAR-1"},
		FileMatchInfo: models.FileMatchInfo{Path: "/f/e.mp4"},
	})
	fs := afero.NewMemMapFs()
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SHAR-1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "TGT-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "shared with family", "sibling co-ownership refuses the relocation")
}

// audit F-R7-3: single-save fences the STORED identity too (rekey via single
// save meets a pending witness at the old ID).
func TestUpdateMovieSingleFencedByStoredIDWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), []byte("{\"old_id\":\"SSNI-R1\",\"new_id\":\"ELSE-9\"}"), 0o644))
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9"})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.updateMovieSingleLocked(context.Background(), "/f/a.mp4", &models.Movie{ID: "SSNI-NEW-9", Title: "x"})
	require.Error(t, err, "witness at the STORED id fences the single-save rekey")
	assert.Contains(t, err.Error(), "rekey witness unresolved")
}

// codex P2 zero-legs: an ID-changing PATCH with NO canonical poster legs
// still writes the rekey witness; when the commit then fails, the witness
// must be swept (nothing was relocated, so the reconciler has nothing to
// arbitrate) — otherwise every retry is rejected as an unresolved rekey
// until restart.
func TestRekeyCommitFailZeroLegsSweepsWitness(t *testing.T) {
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-1", "SSNI-R1", "")
	fs := afero.NewMemMapFs()
	dir := filepath.Join("/tmp", "posters", "JOB-9")
	require.NoError(t, fs.MkdirAll(dir, 0o755)) // dir exists; NO pair legs
	committer := NewEditCommitter(failTransactor{err: errors.New("tx wedged")}, newKeyedMutexRegistry(), "JOB-9", newKeyedMutexRegistry())
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "JOB-9", committer: committer, envelope: func(map[string]*resultstore.MovieResult, map[string]*resultstore.ProvenanceData, map[string]bool) (*models.Job, error) {
		return &models.Job{}, nil
	}})
	m := &LockedMovieOps{pe: pe, movieID: "SSNI-R1"}
	err := m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "tx wedged")
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-SSNI-R1.json"))
	assert.Error(t, wErr, "zero-legs commit failure must sweep the witness")

	err = m.UpdateMovieFamily(context.Background(), &models.Movie{ID: "SSNI-N9"})
	require.ErrorContains(t, err, "tx wedged", "retry must reach the committer again — not be poisoned by the lingered witness")
}

// evictWitnessJobRowsFor returns a job whose single completed row's movie
// carries `sourceURL` as its poster's effective source — arbitration reads
// commit-landed by comparing this against the witness's NewSourceURL.
func evictWitnessJobRowsFor(t *testing.T, id, sourceURL string) *models.Job {
	t.Helper()
	res := map[string]*resultstore.MovieResult{
		"/f/ev.mp4": {
			ResultID:      "res-ev",
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: id, Poster: models.PosterState{PosterURL: sourceURL}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/ev.mp4", MovieID: id},
		},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	return &models.Job{Results: string(payload)}
}

// The live-op sweep of a committed eviction witness is warn-only BUT the
// file survives for startup reconcile — never swept-around the wedged remove.
func TestEvictStalePosterPairWitnessSweepWedgeKeepsWitness(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-ES2"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	wp := filepath.Join(dir, ".evict-ES2-1.json")
	require.NoError(t, afero.WriteFile(base, wp, []byte("{}"), 0o644))
	fs := newRemoveFailExactOrSuffixFS(base, ".evict-ES2-1.json", "remove wedged")
	store := resultstore.New(1, []string{"/f/a.mp4"})
	seedFamilyResult(store, "/f/a.mp4", "res-x", "ES2-1", "")
	pe := newEditorForStore(store)
	pe.attachEnv(&posterEditEnv{fs: fs, tempDir: "/tmp", jobID: "J-ES2"})
	m := &LockedMovieOps{pe: pe, movieID: "ES2-1"}
	m.evictStalePosterPair("ES2-1", wp)
	_, wErr := base.Stat(wp)
	assert.NoError(t, wErr, "witness retained — wedged sweep fired but no orphan")
}

// A wedged witness sweep at reconcile keeps the witness for the next startup.
// The pending-evict probe: matching fenced ids (content + name-fold), never
// by unrelated content, and read errors fail closed (like every other lane).
func TestPendingEvictWitnessCore(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-PE"
	require.NoError(t, fs.MkdirAll(dir, 0o755))

	// miss: empty dir
	hit, err := poster.HasPendingEvictWitness(fs, dir, "PE-1")
	require.NoError(t, err)
	assert.False(t, hit)

	// content match with fold
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "pe-1", NewSourceURL: "https://n/y.jpg"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-pe-1.json"), payload, 0o644))
	hit, err = poster.HasPendingEvictWitness(fs, dir, "PE-1")
	require.NoError(t, err)
	assert.True(t, hit, "content match fences")

	// non-matching → no fence
	hit2, err := poster.HasPendingEvictWitness(fs, dir, "OTH-9")
	require.NoError(t, err)
	assert.False(t, hit2)

	// legacy contentless witness still fences by name
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-LG-9.json"), []byte("{}"), 0o644))
	hit3, err := poster.HasPendingEvictWitness(fs, dir, "LG-9")
	require.NoError(t, err)
	assert.True(t, hit3)

	fs2 := newOpenFailSuffixFS(fs, ".evict-pe-1.json", "open wedged")
	_, err2 := poster.HasPendingEvictWitness(fs2, dir, "PE-1")
	require.Error(t, err2)
}

// codex cloud P2 (@snFs): a pending evict witness fences the whole admission path.
func TestPosterWitnessConflictCoreFencesPendingEviction(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-WP"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "WP-1", NewSourceURL: "https://n/w.jpg"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-WP-1.json"), payload, 0o644))
	err := posterWitnessConflictCore(fs, "/tmp", "J-WP", "WP-1")
	require.Error(t, err)
	var cfe *EditAdmissionConflictError
	require.ErrorAs(t, err, &cfe)
}

func TestSweepEvictionWitnessPermanentWedgeWarns(t *testing.T) {
	base := afero.NewMemMapFs()
	wp := "/tmp/posters/J-XW/.evict-XW-1.json"
	require.NoError(t, base.MkdirAll(filepath.Dir(wp), 0o755))
	require.NoError(t, afero.WriteFile(base, wp, []byte("{}"), 0o644))
	fs := newRemoveFailExactOrSuffixFS(base, ".evict-XW-1.json", "remove wedged")
	sweepEvictionWitness(fs, wp)
	_, err := base.Stat(wp)
	assert.NoError(t, err, "witness stays — it's the reconciler's remaining record")
}

// COMMITTED scenario: durable row carries the witness's NewSourceURL — evict
// the old pair and sweep the witness.
func TestReconcileEvictWitnessCompletes(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EV"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EV-1-full.jpg"), []byte("old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EV-1.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EV-1", NewSourceURL: "https://new-site/x.jpg"})
	wp := filepath.Join(dir, ".evict-EV-1.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(evictWitnessJobRowsFor(t, "EV-1", "https://new-site/x.jpg"), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 1, n)
	_, fErr := fs.Stat(filepath.Join(dir, "EV-1-full.jpg"))
	assert.Error(t, fErr, "old full leg removed")
	_, cErr := fs.Stat(filepath.Join(dir, "EV-1.jpg"))
	assert.Error(t, cErr, "old crop removed")
	_, wErr := fs.Stat(wp)
	assert.Error(t, wErr, "witness swept")
}

// codex cloud P1: witness present but the durable row still carries the OLD
// source — sweep the witness record away WITHOUT touching bytes.
func TestReconcileEvictWitnessUncommittedSweepOnly(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVU2"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EV-9-full.jpg"), []byte("old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EV-9.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EV-9", NewSourceURL: "https://new-site/never-committed.jpg"})
	wp := filepath.Join(dir, ".evict-EV-9.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(evictWitnessJobRowsFor(t, "EV-9", "https://old-site/still.jpg"), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 1, n, "witness swept (it never committed)")
	_, fErr := fs.Stat(filepath.Join(dir, "EV-9-full.jpg"))
	assert.NoError(t, fErr, "old full leg INTACT")
	_, cErr := fs.Stat(filepath.Join(dir, "EV-9.jpg"))
	assert.NoError(t, cErr)
	_, wErr := fs.Stat(wp)
	assert.Error(t, wErr, "witness swept")
}

// A wedged leg removal keeps the witness for retry at next startup.
func TestReconcileEvictWitnessWedgeRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVW"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "EV-2.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EV-2", NewSourceURL: "https://new/y.jpg"})
	wp := filepath.Join(dir, ".evict-EV-2.json")
	require.NoError(t, afero.WriteFile(base, wp, payload, 0o644))
	wedged := newRemoveFailSuffixFS(base, "EV-2.jpg", "remove blocked")
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(evictWitnessJobRowsFor(t, "EV-2", "https://new/y.jpg"), nil)
	cl := &TempDirCleaner{fs: wedged, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 0, n)
	_, wErr := base.Stat(wp)
	assert.NoError(t, wErr, "witness retained for retry")
	got, rerr := afero.ReadFile(base, filepath.Join(dir, "EV-2.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "old-crop", string(got), "wedged leg untouched")
}

// An undecodable results column refuses arbitration — the witness (and the
// poster legs) stay in place until a decodable row can prove the outcome.
func TestReconcileEvictWitnessUndecodableResultsRetained(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVD"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EV-3.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EV-3", NewSourceURL: "https://new/z.jpg"})
	wp := filepath.Join(dir, ".evict-EV-3.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: "{not-json"}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(wp)
	assert.NoError(t, wErr, "witness retained — the outcome is unprovable")
	_, lErr := fs.Stat(filepath.Join(dir, "EV-3.jpg"))
	assert.NoError(t, lErr, "no leg touched without arbitration")
}

// Decoded results can carry non-nil entries whose Movie is nil (e.g. a
// failed row persisted without a movie): the arbitration scan skips them
// instead of dereferencing nil or treating them as commit evidence.
func TestReconcileEvictWitnessNilMovieEntriesSkipped(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVN"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EV-4.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EV-4", NewSourceURL: "https://new/n.jpg"})
	wp := filepath.Join(dir, ".evict-EV-4.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))
	res := map[string]*resultstore.MovieResult{
		// Nil-Movie row: must be skipped by the scan, never a crash or a match.
		"/f/no-movie.mp4": {
			ResultID:      "res-nm",
			Status:        models.JobStatusCompleted,
			FileMatchInfo: models.FileMatchInfo{Path: "/f/no-movie.mp4", MovieID: "EV-M"},
		},
		// Real row carrying the OLD source: proves the commit, so the nil-movie
		// row's skip is exercised deterministically regardless of map order.
		"/f/ev.mp4": {
			ResultID:      "res-ev",
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "EV-4", Poster: models.PosterState{PosterURL: "https://old-site/still.jpg"}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/ev.mp4", MovieID: "EV-4"},
		},
	}
	data, err := json.Marshal(res)
	require.NoError(t, err)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: string(data)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 1, n, "nothing committed — witness swept after skipping the nil-movie row")
	_, wErr := fs.Stat(wp)
	assert.Error(t, wErr, "witness swept")
	_, lErr := fs.Stat(filepath.Join(dir, "EV-4.jpg"))
	assert.NoError(t, lErr, "uncommitted legs untouched")
}

// A wedged witness sweep AFTER committed-leg removal keeps the witness so the
// eviction record retries at the next startup.
func TestReconcileEvictWitnessSweepErrorRetains(t *testing.T) {
	base := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVS"
	require.NoError(t, base.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "EV-5.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EV-5", NewSourceURL: "https://new/s.jpg"})
	wp := filepath.Join(dir, ".evict-EV-5.json")
	require.NoError(t, afero.WriteFile(base, wp, payload, 0o644))
	wedged := newRemoveFailSuffixFS(base, ".evict-EV-5.json", "remove blocked")
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(evictWitnessJobRowsFor(t, "EV-5", "https://new/s.jpg"), nil)
	cl := &TempDirCleaner{fs: wedged, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 0, n, "sweep wedge keeps the witness for retry")
	_, wErr := base.Stat(wp)
	assert.NoError(t, wErr, "witness retained")
	_, lErr := base.Stat(filepath.Join(dir, "EV-5.jpg"))
	assert.Error(t, lErr, "committed leg was removed before the sweep wedge")
}

// An unsafe witness ID never steers any removal outside the job poster dir.
func TestReconcileEvictWitnessUnsafeIDKept(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVU"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, "/tmp/posters/outside.txt", []byte("untouchable"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "../evil", NewSourceURL: "https://x/z.jpg"})
	wp := filepath.Join(dir, ".evict-evil.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: mocks.NewMockJobRepositoryInterface(t)}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(wp)
	assert.NoError(t, wErr, "unsafe witness left in place (not trusted, not acted on)")
	got, oErr := afero.ReadFile(fs, "/tmp/posters/outside.txt")
	require.NoError(t, oErr)
	assert.Equal(t, "untouchable", string(got))
}

// Corrupt payload: nothing to commit-check against — the witness is retained.
func TestReconcileEvictWitnessCorruptKept(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-EVC"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	wp := filepath.Join(dir, ".evict-EV-3.json")
	require.NoError(t, afero.WriteFile(fs, wp, []byte("{not-json"), 0o644))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp))
	_, wErr := fs.Stat(wp)
	assert.NoError(t, wErr)
}

// Without an arbiter (nil repo), an eviction witness simply stays — bytes and
// record alike survive undisturbed for the next startup.
func TestReconcileEvictWitnessNilRepoKeepsEverything(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-ENR"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "ENR-1.jpg"), []byte("x"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "ENR-1", NewSourceURL: "https://n/x.jpg"})
	wp := filepath.Join(dir, ".evict-ENR-1.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp))
	_, wErr := fs.Stat(wp)
	assert.NoError(t, wErr)
	_, lErr := fs.Stat(filepath.Join(dir, "ENR-1.jpg"))
	assert.NoError(t, lErr)
}

// A repo lookup failure is undecidable too — same keep-everything posture.
func TestReconcileEvictWitnessRepoErrorKeepsEverything(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-ERE"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "ERE-1", NewSourceURL: "https://n/x.jpg"})
	wp := filepath.Join(dir, ".evict-ERE-1.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(nil, assert.AnError)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	assert.Equal(t, 0, cl.reconcileEvictWitness(context.Background(), dir, "JOB-W1", wp))
	_, wErr := fs.Stat(wp)
	assert.NoError(t, wErr)
}

// MkdirAll failure on the witness dir surfaces as an error, never hidden.
func TestWriteEvictWitnessMkdirFailureSurfaces(t *testing.T) {
	fs := &hookFS{Fs: afero.NewMemMapFs(), mkdirAll: func(afero.Fs, string, os.FileMode) error { return errors.New("mkdirall wedged") }}
	_, err := writeEvictWitness(fs, "/tmp/posters/J-MW", "MW-1", "https://n/x.jpg", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "evict witness dir")
}

// The eviction witness WRITE wedged// The eviction witness WRITE wedged → deferred (fail-closed; nothing removed).
func TestEvictStalePosterPairWitnessWriteWedgedDefers(t *testing.T) {
	mem := afero.NewMemMapFs()
	jobDir := "/tmp/posters/J-EW"
	require.NoError(t, mem.MkdirAll(jobDir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(jobDir, "EV-8-full.jpg"), []byte("of"), 0o644))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(jobDir, "EV-8.jpg"), []byte("oc"), 0o644))
	fs := newCreateWedgeFS(mem, ".evict-")
	_, err := writeEvictWitness(fs, jobDir, "EV-8", "https://new/q.jpg", "")
	require.Error(t, err)
	_, f1 := mem.Stat(filepath.Join(jobDir, "EV-8-full.jpg"))
	assert.NoError(t, f1, "legs untouched while the record can't persist")
}

// codex cloud P2: spell-variant backups of ONE logical canon collapse into a
// single fold-keyed stack; the newest op restores FIRST and the oldest LAST —
// never split stacks by spelling.
func TestReconcileParkedFoldedGroupUnwindsNewestFirst(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/J-FG"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "fp-1.jpg"), []byte("opB-gen"), 0o644))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "FP-1.jpg.rsbak.1000.1"), []byte("orig"), 0o644))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "fp-1.jpg.rsbak.2000.1"), []byte("opA-gen"), 0o644))
	writeMeta := func(id, nonce string) {
		meta, _ := json.Marshal(inFlightMeta{PosterID: id, PrevRevision: 4})
		require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, ".inflight-"+id+"."+nonce), meta, 0o644))
	}
	writeMeta("FP-1", "1000.1")
	writeMeta("fp-1", "2000.1")
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(arbJobRow(t, "FP-1", 4), nil)

	var order []string
	tracker := &hookFS{
		Fs: mem,
		rename: func(b afero.Fs, old, new string) error {
			order = append(order, filepath.Base(new))
			return b.Rename(old, new)
		},
	}
	cl := &TempDirCleaner{fs: tracker, tempDir: "/tmp", jobRepo: repo}
	cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)

	require.Len(t, order, 2, "both backups restore")
	assert.Equal(t, "fp-1.jpg", order[0], "newest op (2000.1) restores first")
	assert.Equal(t, "FP-1.jpg", order[1], "oldest op (1000.1) restores last")
	gotOlder, err := afero.ReadFile(mem, filepath.Join(dir, "FP-1.jpg"))
	require.NoError(t, err)
	assert.Equal(t, "orig", string(gotOlder))
	gotNewer, err := afero.ReadFile(mem, filepath.Join(dir, "fp-1.jpg"))
	require.NoError(t, err)
	assert.Equal(t, "opA-gen", string(gotNewer))
}

// The router lane: an .evict- witness is routed to reconciler by ReconcileRekeyWitnesses.
func TestRouterRoutesEvictWitnesses(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-RT"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EVT-1-full.jpg"), []byte("of"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "EVT-1.jpg"), []byte("oc"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "EVT-1", NewSourceURL: "https://final/z.jpg"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-EVT-1.json"), payload, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "J-RT").Return(evictWitnessJobRowsFor(t, "EVT-1", "https://final/z.jpg"), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	_, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	_, e1 := fs.Stat(filepath.Join(dir, "EVT-1.jpg"))
	assert.Error(t, e1, "cropped leg evicted via routed reconcile")
	_, e2 := fs.Stat(filepath.Join(dir, ".evict-EVT-1.json"))
	assert.Error(t, e2, "witness swept")
}

// Reading an eviction witness mid-watch fails closed (probe's own error arm).
func TestPendingEvictWitnessCoreReadWedgeFailsClosed(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-PE2"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-pe-2.json"), []byte("{}"), 0o644))
	wedged := newOpenFailSuffixFS(fs, ".evict-pe-2.json", "open wedged")
	_, err := poster.HasPendingEvictWitness(wedged, dir, "PE-2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "eviction witness scan")
}

// Same wedge through the fence entry point: poster's eviction-read failure
// surfaces as the conflict-check error, never silently continues.
func TestPosterWitnessConflictCoreEvictionReadWedgeFails(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-WP2"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".evict-wp-2.json"), []byte("{}"), 0o644))
	wedged := newOpenFailSuffixFS(fs, ".evict-wp-2.json", "open wedged")
	err := posterWitnessConflictCore(wedged, "/tmp", "J-WP2", "WP-2")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "poster eviction witness check")
}

// Dir-level read failure also fails closed.
func TestPendingEvictWitnessCoreDirWedgeFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/J-PE3"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	fs := newOpenFailSuffixFS(mem, dir, "open wedged")
	_, err := poster.HasPendingEvictWitness(fs, dir, "PE-3")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "eviction witness scan")
}

// codex P2 round 8 (PR211): the witness's arbitration is scoped to its OWN
// row — a same-ID sibling that already migrated to the new source must NOT
// mark an interrupted override committed (which would evict the pair while
// the witness's row still references it).
func TestReconcileEvictWitness_ScopedToNamedRow(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-MW9"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "MW-9-full.jpg"), []byte("old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "MW-9.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "MW-9", NewSourceURL: "https://new-site/x.jpg", FilePath: "/f/own-row.mp4"})
	wp := filepath.Join(dir, ".evict-MW-9.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))

	res := map[string]*resultstore.MovieResult{
		// sibling row: already migrated to the new source — under legacy
		// any-row arbitration this would falsely mark the witness committed.
		"/f/sibling.mp4": {
			ResultID:      "res-sib",
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "MW-9", Poster: models.PosterState{PosterURL: "https://new-site/x.jpg"}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/sibling.mp1", MovieID: "MW-9"},
		},
		// the witness's own row: still on the OLD source (commit never ran).
		"/f/own-row.mp4": {
			ResultID:      "res-own",
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "MW-9", Poster: models.PosterState{PosterURL: "https://old-site/s.jpg"}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/own-row.mp4", MovieID: "MW-9"},
		},
	}
	data, err := json.Marshal(res)
	require.NoError(t, err)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-SC").Return(&models.Job{Results: string(data)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-SC", wp)
	assert.Equal(t, 1, n, "uncommitted witness swept")
	_, fErr := fs.Stat(filepath.Join(dir, "MW-9-full.jpg"))
	assert.NoError(t, fErr, "full leg NOT evicted — sibling migration is not the commit of this row")
	_, cErr := fs.Stat(filepath.Join(dir, "MW-9.jpg"))
	assert.NoError(t, cErr, "crop leg NOT evicted")
	_, wErr := fs.Stat(wp)
	assert.Error(t, wErr, "witness swept")
}

// Contrast: when the witness's OWN row carries the new source, eviction
// completes normally.
func TestReconcileEvictWitness_ScopedCompletesWhenOwnRowCommitted(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-MWC"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "MC-2-full.jpg"), []byte("old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "MC-2.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "MC-2", NewSourceURL: "https://new-site/x.jpg", FilePath: "/f/own-row.mp4"})
	wp := filepath.Join(dir, ".evict-MC-2.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))

	res := map[string]*resultstore.MovieResult{
		"/f/own-row.mp4": {
			ResultID:      "res-own",
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "MC-2", Poster: models.PosterState{PosterURL: "https://new-site/x.jpg"}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/own-row.mp4", MovieID: "MC-2"},
		},
	}
	data, err := json.Marshal(res)
	require.NoError(t, err)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-SC").Return(&models.Job{Results: string(data)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-SC", wp)
	assert.Equal(t, 1, n)
	_, fErr := fs.Stat(filepath.Join(dir, "MC-2-full.jpg"))
	assert.Error(t, fErr, "own-row commit ⇒ eviction completed")
	_, wErr := fs.Stat(wp)
	assert.Error(t, wErr, "witness swept")
}

// codex P2 round 9 (PR211): the persisted row carrying an EMPTY canonical ID
// shares its identity through the matcher alias (FileMatchInfo.MovieID).
// "The alias is the persistent identity" — the witness arbitration must
// accept it so a committed override's eviction completes at startup.
func TestReconcileEvictWitness_LegacyEmptyIDAliasArbitrates(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/J-LEG"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "LEG-9-full.jpg"), []byte("old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "LEG-9.jpg"), []byte("old-crop"), 0o644))
	payload, _ := json.Marshal(poster.EvictWitness{OldID: "LEG-9", NewSourceURL: "https://new-site/l.jpg", FilePath: "/f/leg.mp4"})
	wp := filepath.Join(dir, ".evict-LEG-9.json")
	require.NoError(t, afero.WriteFile(fs, wp, payload, 0o644))

	ownRow := map[string]*resultstore.MovieResult{
		"/f/leg.mp4": {
			ResultID:      "res-leg",
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "", Poster: models.PosterState{PosterURL: "https://new-site/l.jpg"}}, // canonical ID empty
			FileMatchInfo: models.FileMatchInfo{Path: "/f/leg.mp4", MovieID: "LEG-9"},
		},
	}
	data, err := json.Marshal(ownRow)
	require.NoError(t, err)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-LEG").Return(&models.Job{Results: string(data)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n := cl.reconcileEvictWitness(context.Background(), dir, "JOB-LEG", wp)
	assert.Equal(t, 1, n)
	_, fErr := fs.Stat(filepath.Join(dir, "LEG-9-full.jpg"))
	assert.Error(t, fErr, "committed override on alias-identified rows still evicts")
	_, wErr := fs.Stat(wp)
	assert.Error(t, wErr, "witness swept")
}

func witnessJobRowPosterRev(t *testing.T, posterURL string, rev uint64) *models.Job {
	t.Helper()
	res := map[string]*resultstore.MovieResult{
		"/f/a.mp4": {
			ResultID:      "res-1",
			Revision:      rev,
			Status:        models.JobStatusCompleted,
			Movie:         &models.Movie{ID: "PI-1", Poster: models.PosterState{PosterURL: posterURL}},
			FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "PI-1"},
		},
	}
	payload, err := json.Marshal(res)
	require.NoError(t, err)
	return &models.Job{Results: string(payload)}
}

// Crash between promote and commit: the uncommitted canonical bytes are
// dropped and the parked .bak pair restored.
func TestReconcilePromoteWitnessRestoresBackup(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new-uncommitted"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old-bytes"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new.example/p.jpg", ResultID: "res-1", PrevRevision: 0, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old-bytes"))}})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old.example/p.jpg", 0), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	assert.Equal(t, "old-bytes", string(content), "canonical restored from .bak")
	_, bakErr := fs.Stat(filepath.Join(dir, "PI-1.jpg.bak"))
	assert.Error(t, bakErr, "bak consumed by restoration")
	_, wErr := fs.Stat(filepath.Join(dir, ".promote-PI-1.json"))
	assert.Error(t, wErr, "witness swept")
}

// Crash AFTER commit: the durable row already moved past the captured
// revision with the new URL — only the witness is swept.
func TestReconcilePromoteWitnessCommittedKeeps(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://new.example/p.jpg", ResultID: "res-1", PrevRevision: 1})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://new.example/p.jpg", 2), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "nothing reversed")
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	assert.Equal(t, "new", string(content))
	_, wErr := fs.Stat(filepath.Join(dir, ".promote-PI-1.json"))
	assert.Error(t, wErr)
}

// r49 the crux: SAME-URL refresh crash. The pre-op row already carried the
// URL — identity+URL alone cannot tell commit-landed apart. The revision
// token is the arbiter: revision unchanged ⇒ reverse.
func TestReconcilePromoteWitnessSameURLRefreshReverses(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new-uncommitted"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old-bytes"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://same.example/p.jpg", ResultID: "res-1", PrevRevision: 5, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old-bytes"))}})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	// Revision STILL 5 and URL ALREADY the same: the commit never landed.
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://same.example/p.jpg", 5), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}

	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "unchanged revision ⇒ reverse despite identical URL")
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	assert.Equal(t, "old-bytes", string(content))
	_, wErr := fs.Stat(filepath.Join(dir, ".promote-PI-1.json"))
	assert.Error(t, wErr)
}

// Target-scope guard: SAME URL on a DIFFERENT row must not read as committed.
func TestReconcilePromoteWitnessSameURLOtherResult(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://shared.example/p.jpg", ResultID: "res-target", PrevRevision: 0, OldSHA: map[string]string{"crop": poster.SHA256Hex([]byte("old"))}})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))

	res := map[string]*resultstore.MovieResult{
		"/f/a.mp4": {ResultID: "res-other", Revision: 9, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "ZZ-9", Poster: models.PosterState{PosterURL: "https://shared.example/p.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/a.mp4", MovieID: "ZZ-9"}},
		"/f/b.mp4": {ResultID: "res-target", Revision: 0, Status: models.JobStatusCompleted, Movie: &models.Movie{ID: "PI-1", Poster: models.PosterState{PosterURL: "https://old.example/p.jpg"}}, FileMatchInfo: models.FileMatchInfo{Path: "/f/b.mp4", MovieID: "PI-1"}},
	}
	payload, merr := json.Marshal(res)
	require.NoError(t, merr)
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(&models.Job{Results: string(payload)}, nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "URL on ANOTHER result must not sweep the witness un-reversed")
	content, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	assert.Equal(t, "old", string(content))
}

// Retry-bearing: an already-restored canon is hash-matched and NEVER dropped
// even though its .bak was consumed by the earlier startup.
func TestReconcilePromoteWitnessRestoredLegsIdempotent(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1-full.jpg"), []byte("restored-old-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new-crop-uncommitted"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg.bak"), []byte("old-crop"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{
		PosterID: "PI-1", URL: "https://new.example/p.jpg", ResultID: "res-1", PrevRevision: 0,
		OldSHA: map[string]string{"full": poster.SHA256Hex([]byte("restored-old-full")), "crop": poster.SHA256Hex([]byte("old-crop"))},
	})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(witnessJobRowPosterRev(t, "https://old.example/p.jpg", 0), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, n, "only the unfinished crop leg reverses")
	full, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1-full.jpg"))
	assert.Equal(t, "restored-old-full", string(full), "hash-matched canon preserved across startups")
	crop, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	assert.Equal(t, "old-crop", string(crop), "crop restored from bak")
	_, wErr := fs.Stat(filepath.Join(dir, ".promote-PI-1.json"))
	assert.Error(t, wErr, "witness swept once every leg reconciled")
}

// Cancel-on-terminal keeps no pinned cancelled flag (codex r48 P2): an apply
// launch is admissible after a /cancel lost the race with MarkCompleted.
func TestCancelTerminalRaceLeavesNoPinnedFlag(t *testing.T) {
	lc := &JobLifecycle{Status: models.JobStatusCompleted, done: make(chan struct{})}
	lc.Cancel()
	assert.False(t, lc.cancelled, "terminal-lost cancel must not pin the flag")
}

// envelopeRow encodes results through the REAL persistence codec (codex P1):
// production rows are jobpersist envelopes, not raw result maps.
func envelopeRow(t *testing.T, jobID string, results map[string]*resultstore.MovieResult) *models.Job {
	t.Helper()
	job, err := jobpersist.Encode(jobpersist.Snapshot{ID: jobID, Status: models.JobStatusCompleted, Files: []string{"/f/a.mp4"}, Results: results})
	require.NoError(t, err)
	return job
}

// corruptResultsRow returns an envelope-shaped row whose Results column is
// deliberately truncated (audit F3: decode must fail → arbitration skips).
func corruptResultsRow(t *testing.T, jobID string, results map[string]*resultstore.MovieResult) *models.Job {
	t.Helper()
	job := envelopeRow(t, jobID, results)
	job.Results = "{\"domain\": {\"/f/a.mp4\": {"
	return job
}

// audit F3: undecodable Results ⇒ witnesses are KEPT and nothing is reversed.
func TestReconcileRekeyDecodeFailureKeepsWitness(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9-full.jpg"), []byte("full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "NEW-9.jpg"), []byte("crop"), 0o644))
	witness, _ := json.Marshal(poster.RekeyWitness{OldID: "OLD-9", NewID: "NEW-9", PrevRevision: 0})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OLD-9.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(corruptResultsRow(t, "JOB-W1", nil), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n, "no reversal on decode failure")
	_, fullErr := fs.Stat(filepath.Join(dir, "NEW-9-full.jpg"))
	assert.NoError(t, fullErr, "new-ID bytes untouched")
	_, wErr := fs.Stat(filepath.Join(dir, ".rekey-OLD-9.json"))
	assert.NoError(t, wErr, "witness kept for repair")
}

func TestReconcilePromoteDecodeFailureKeepsWitness(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("new-bytes"), 0o644))
	witness, _ := json.Marshal(poster.PromoteWitness{PosterID: "PI-1", URL: "https://x/p.jpg", ResultID: "res-1"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(corruptResultsRow(t, "JOB-W1", nil), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	_, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "new-bytes", string(got), "canon untouched on decode failure")
	_, wErr := fs.Stat(filepath.Join(dir, ".promote-PI-1.json"))
	assert.NoError(t, wErr, "witness kept for repair")
}

func TestReconcileCropDecodeFailureKeepsStaged(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.crop-9.jpg"), []byte("staged-crop"), 0o644))
	witness, _ := json.Marshal(poster.CropWitness{PosterID: "PI-1", ResultID: "res-1", StageID: "PI-1.crop-9", CroppedURL: "/x/PI-1.jpg"})
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-PI-1.crop-9.json"), witness, 0o644))
	repo := mocks.NewMockJobRepositoryInterface(t)
	repo.EXPECT().FindByID(mock.Anything, "JOB-W1").Return(corruptResultsRow(t, "JOB-W1", nil), nil)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	_, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	_, sErr := fs.Stat(filepath.Join(dir, "PI-1.crop-9.jpg"))
	assert.NoError(t, sErr, "staged bytes kept — not dropped on decode failure")
	_, wErr := fs.Stat(filepath.Join(dir, ".crop-PI-1.crop-9.json"))
	assert.NoError(t, wErr, "witness kept for repair")
}

// audit F-R4-5: sweep warn arcs — Remove wedge keeps the litter in place;
// restore rename wedge keeps the parked copy for the next startup retry.
func TestReconcileParkedPosterBackupsWarns(t *testing.T) {
	base, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "WP-1.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(base, filepath.Join(dir, "WP-1.jpg.rsbak.a1.b2"), []byte("stale"), 0o644))
	cl := &TempDirCleaner{fs: newRemoveFailAllFS(base, "simulated remove failure"), tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir))
	_, err := base.Stat(filepath.Join(dir, "WP-1.jpg.rsbak.a1.b2"))
	assert.NoError(t, err, "wedged remove keeps the litter")

	base2, dir2 := witnessFixture(t)
	require.NoError(t, afero.WriteFile(base2, filepath.Join(dir2, "WP-2-2-2-full.jpg.rsbak.a1.b2"), []byte("committed"), 0o644))
	cl2 := &TempDirCleaner{fs: newSeqRenameFailFS(base2, map[int]bool{1: true}), tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl2.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir2))
	_, err2 := base2.Stat(filepath.Join(dir2, "WP-2-2-2-full.jpg.rsbak.a1.b2"))
	assert.NoError(t, err2, "wedged restore keeps the parked copy")
}

// codex P2: a transient canonical stat error keeps BOTH copies (never rename
// over the unknown).
func TestReconcileParkedTransientCanonStatKeepsBoth(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "TS-1.jpg"), []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "TS-1.jpg.rsbak.a1.b2"), []byte("parked"), 0o644))
	wedged := newStatFailSuffixFS(fs, "TS-1.jpg", os.ErrPermission)
	cl := &TempDirCleaner{fs: wedged, tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir))
	_, err := fs.Stat(filepath.Join(dir, "TS-1.jpg"))
	assert.NoError(t, err, "canonical kept")
	_, err2 := fs.Stat(filepath.Join(dir, "TS-1.jpg.rsbak.a1.b2"))
	assert.NoError(t, err2, "parked kept")
}

// audit F-R5-2: a poster with ANY unresolved witness is skipped by the sweep
// entirely — the arbitrators own those bytes.
func TestReconcileParkedSkipsWitnessedPosters(t *testing.T) {
	fs, dir := witnessFixture(t)
	// parked stale litter + live canon + unresolved promote witness
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("current"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg.rsbak.a1.b2"), []byte("stale"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), []byte("{}"), 0o644))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 0, healed, "witnessed poster swept neither way")
	_, err := fs.Stat(filepath.Join(dir, "PI-1.jpg.rsbak.a1.b2"))
	assert.NoError(t, err, "parked copy kept until arbitration resolves")
	got, _ := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	assert.Equal(t, "current", string(got))
}

// The crop-witness belt reads poster IDs from witness CONTENT (content
// authority, not filename).
func TestReconcileParkedSkipsCropWitnessedPoster(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-9.jpg.rsbak.a1.b2"), []byte("stale"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-PI-9.crop-x.json"), []byte("{\"poster_id\":\"PI-9\"}"), 0o644))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir))
	_, err := fs.Stat(filepath.Join(dir, "PI-9.jpg.rsbak.a1.b2"))
	assert.NoError(t, err)
	// corrupt crop witness: unreadable content belt skipped (no fence), parked healed
	require.NoError(t, fs.Remove(filepath.Join(dir, ".crop-PI-9.crop-x.json")))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-PI-9.crop-y.json"), []byte("{corrupt"), 0o644))
	assert.Equal(t, 1, cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir), "corrupt witness does not fence")
}

// Belt edge branches: bad-escape promote names fence by raw base; unreadable
// crop witnesses skip their content probe without fencing anything.
func TestReconcileParkedWitnessBeltEdgeBranches(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-%zz.json"), []byte("{}"), 0o644))              // invalid escape
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-x.json"), []byte("not-json"), 0o644))             // unreadable content
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-y.json"), []byte("{\"poster_id\":\"\"}"), 0o644)) // empty id
	// valid parked target for raw-named promote fence: base "%zz" after unescape fails → raw key "%zz"
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "%zz.jpg.rsbak.a1.b2"), []byte("stale"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "OTHER-1.jpg.rsbak.a1.b2"), []byte("restore"), 0o644))
	// unreadable crop witness: belt content-scan errors out → continue, NO fence
	fsFailingRead := newOpenFailSuffixFS(fs, ".crop-y.json", "open wedged")
	clFail := &TempDirCleaner{fs: fsFailingRead, tempDir: "/tmp", jobRepo: nil}
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "RD-1.jpg.rsbak.a1.b2"), []byte("restore"), 0o644))
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 2, healed, "only the unwitnessed parked legs heal")
	clFail.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir) // exercises the read-fail continue arc
	_, err := fs.Stat(filepath.Join(dir, "OTHER-1.jpg"))
	assert.NoError(t, err)
	_, err2 := fs.Stat(filepath.Join(dir, "%zz.jpg.rsbak.a1.b2"))
	assert.NoError(t, err2, "escaped-promote witness (%zz base) fences the sweep")
}

// audit F-R4-5: startup reconciliation re-homes parked backup legs stranded
// by a crash/panic between park and restore.
func TestReconcileParkedPosterBackups(t *testing.T) {
	fs, dir := witnessFixture(t)
	// canonical missing → restore parked bytes
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "RK-1.jpg.rsbak.a1.b2"), []byte("committed-crop"), 0o644))
	// canonical present but zero op provenance → BOTH kept (codex cloud P1:
	// canonical presence alone never justifies deleting committed backup bytes)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "RK-2.jpg"), []byte("live"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "RK-2.jpg.rsbak.a1.b2"), []byte("stale"), 0o644))
	// legacy plain .dlbak (pre-nonce manager parks) handled too
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "RK-3-full.jpg.dlbak"), []byte("committed-full"), 0o644))
	// unrelated files untouched
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "README.txt"), []byte("x"), 0o644))

	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	healed := cl.reconcileParkedPosterBackups(context.Background(), "JOB-W1", dir)
	assert.Equal(t, 2, healed, "restores only — the unprovenanced backup is kept, not deleted")
	got, _ := afero.ReadFile(fs, filepath.Join(dir, "RK-1.jpg"))
	assert.Equal(t, "committed-crop", string(got), "stranded crop restored")
	got, _ = afero.ReadFile(fs, filepath.Join(dir, "RK-3-full.jpg"))
	assert.Equal(t, "committed-full", string(got), "legacy .dlbak restored")
	live, _ := afero.ReadFile(fs, filepath.Join(dir, "RK-2.jpg"))
	assert.Equal(t, "live", string(live), "present canonical untouched")
	_, parkErr := fs.Stat(filepath.Join(dir, "RK-2.jpg.rsbak.a1.b2"))
	assert.NoError(t, parkErr, "unprovenanced backup kept pending arbitration")
	readme, _ := afero.ReadFile(fs, filepath.Join(dir, "README.txt"))
	assert.Equal(t, "x", string(readme), "unrelated files untouched")

	// dir read error → no-op zero
	cl2 := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: nil}
	assert.Equal(t, 0, cl2.reconcileParkedPosterBackups(context.Background(), "JOB-W1", "/nonexistent"))
}

// local codex review P1: witness-carried IDs feed filepath.Join inside the
// reconcilers — a hostile or corrupt witness must never steer Rename/Remove
// outside the job poster dir. The guards trip BEFORE the job lookup, so a
// mock repo with zero expectations doubles as a tripwire for "proceeded
// anyway" (an unexpected FindByID call panics the test).

func TestReconcileRekeyWitnessUnsafeIDsLeftInPlace(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, "/tmp/posters/evil-full.jpg", []byte("outside"), 0o644))
	w, _ := json.Marshal(poster.RekeyWitness{OldID: "../evil", NewID: "NEW-1"})
	require.NoError(t, afero.WriteFile(fs, dir+"/.rekey-x1.json", w, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(dir + "/.rekey-x1.json")
	assert.NoError(t, wErr, "unsafe witness retained (never trusted, never acted on)")
	out, oErr := afero.ReadFile(fs, "/tmp/posters/evil-full.jpg")
	require.NoError(t, oErr)
	assert.Equal(t, "outside", string(out), "traversal target outside the job dir untouched")
}

func TestReconcilePromoteWitnessUnsafePosterIDLeftInPlace(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, "/tmp/posters/evil-full.jpg", []byte("outside-full"), 0o644))
	require.NoError(t, afero.WriteFile(fs, "/tmp/posters/evil.jpg", []byte("outside-crop"), 0o644))
	w, _ := json.Marshal(poster.PromoteWitness{PosterID: "../evil", URL: "https://x/p.jpg", ResultID: "res-1"})
	require.NoError(t, afero.WriteFile(fs, dir+"/.promote-x1.json", w, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(dir + "/.promote-x1.json")
	assert.NoError(t, wErr, "unsafe witness retained")
	out, oErr := afero.ReadFile(fs, "/tmp/posters/evil-full.jpg")
	require.NoError(t, oErr)
	assert.Equal(t, "outside-full", string(out))
	out2, oErr2 := afero.ReadFile(fs, "/tmp/posters/evil.jpg")
	require.NoError(t, oErr2)
	assert.Equal(t, "outside-crop", string(out2))
}

func TestReconcileCropWitnessUnsafeStageIDLeftInPlace(t *testing.T) {
	fs, dir := witnessFixture(t)
	require.NoError(t, afero.WriteFile(fs, "/tmp/posters/evil.jpg", []byte("outside-staged"), 0o644))
	w, _ := json.Marshal(poster.CropWitness{PosterID: "CP-1", ResultID: "res-c1", StageID: "../evil", CroppedURL: "https://x/c.jpg"})
	require.NoError(t, afero.WriteFile(fs, dir+"/.crop-x1.json", w, 0o644))

	repo := mocks.NewMockJobRepositoryInterface(t)
	cl := &TempDirCleaner{fs: fs, tempDir: "/tmp", jobRepo: repo}
	n, err := cl.ReconcileRekeyWitnesses(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 0, n)
	_, wErr := fs.Stat(dir + "/.crop-x1.json")
	assert.NoError(t, wErr, "unsafe witness retained")
	out, oErr := afero.ReadFile(fs, "/tmp/posters/evil.jpg")
	require.NoError(t, oErr)
	assert.Equal(t, "outside-staged", string(out), "traversal remove target untouched")
}
