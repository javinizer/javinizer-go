package poster

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// codex P2 fence: with no poster directory at all the guard must not block a
// first crop witness.
func TestWriteCropWitnessGuardedWritesWhenDirMissing(t *testing.T) {
	fs := afero.NewMemMapFs()
	p, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-N", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.NoError(t, err)
	assert.Contains(t, filepath.ToSlash(p), ".crop-PI-1.crop-1.json")
}

// Unrelated neighbors (non-witness files, promote witnesses, crop witnesses
// for OTHER posters) must never fence this poster's crop.
func TestWriteCropWitnessGuardedSkipsUnrelatedEntries(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-U"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "note.txt"), []byte("x"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-OTHER-2.json"), []byte("{}"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-OTHER-3.json"), []byte("{}"), 0o644))
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-U", CropWitness{PosterID: "OTHER-1", ResultID: "r1", StageID: "OTHER-1.crop-1"})
	require.NoError(t, err, "seeding an other-poster crop witness")
	_, err = WriteCropWitnessGuarded(fs, "/tmp", "JOB-U", CropWitness{PosterID: "PI-1", ResultID: "r2", StageID: "PI-1.crop-2"})
	require.NoError(t, err, "unrelated entries must not fence")
	_, statErr := fs.Stat(filepath.Join(dir, ".crop-OTHER-1.crop-1.json"))
	assert.NoError(t, statErr, "foreign witness untouched")
}

// An outstanding witness for the SAME poster fences the new crop with 409
// semantics until the witness is reconciled.
func TestWriteCropWitnessGuardedFencesSamePoster(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-F"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	first, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-F", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.NoError(t, err)
	_, err = WriteCropWitnessGuarded(fs, "/tmp", "JOB-F", CropWitness{PosterID: "PI-1", ResultID: "r2", StageID: "PI-1.crop-2"})
	require.ErrorIs(t, err, ErrCropWitnessPending)
	RemoveCropWitness(fs, first)
	_, err = WriteCropWitnessGuarded(fs, "/tmp", "JOB-F", CropWitness{PosterID: "PI-1", ResultID: "r2", StageID: "PI-1.crop-2"})
	require.NoError(t, err, "sweeping the witness readmits the crop")
}

// Corrupt witness payloads belong to the startup reconciler — the guard
// skips them rather than blocking on bytes it cannot arbitrate.
func TestWriteCropWitnessGuardedSkipsCorruptWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-C"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-PI-1.crop-x.json"), []byte("{nope"), 0o644))
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-C", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-9"})
	require.NoError(t, err)
}

// A transient read error mid-scan fails CLOSED — a half-counted fence is
// worse than a rejected crop.
func TestWriteCropWitnessGuardedScanReadFileFails(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-R"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, ".crop-PI-1.crop-x.json"), []byte("{}"), 0o644))
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool { return strings.HasSuffix(n, ".json") }}
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-R", CropWitness{PosterID: "PI-2", ResultID: "r1", StageID: "PI-2.crop-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness scan")
}

// A transient directory-listing error also fails closed.
func TestWriteCropWitnessGuardedReadDirFails(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-D"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool { return filepath.ToSlash(n) == "/tmp/posters/JOB-D" }}
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-D", CropWitness{PosterID: "PI-2", ResultID: "r1", StageID: "PI-2.crop-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness scan")
}

func TestWriteCropWitnessGuardedNilFs(t *testing.T) {
	_, err := WriteCropWitnessGuarded(nil, "/nonexistent-tmp", "JOB-Z", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	assert.Error(t, err, "osfs with a missing dir fails at the write stage")
}

func TestPromoteCroppedLegWithRetryFirstSuccess(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-P"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "stage-1.jpg"), []byte("fresh"), 0o644))
	require.NoError(t, PromoteCroppedLegWithRetry(fs, "/tmp", "JOB-P", "stage-1", "PI-1"))
	got, rerr := afero.ReadFile(fs, filepath.Join(dir, "PI-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "fresh", string(got))
	_, statErr := fs.Stat(filepath.Join(dir, "stage-1.jpg"))
	assert.True(t, errors.Is(statErr, os.ErrNotExist), "stage consumed")
}

func TestPromoteCroppedLegWithRetryTransientThenSuccess(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-T"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "stage-1.jpg"), []byte("fresh"), 0o644))
	fs := &brokenFS{Fs: mem, failRenameAt: map[int]bool{1: true, 2: true}}
	require.NoError(t, PromoteCroppedLegWithRetry(fs, "/tmp", "JOB-T", "stage-1", "PI-1"), "third attempt promotes")
	assert.Equal(t, 3, fs.renameCalls)
	got, rerr := afero.ReadFile(mem, filepath.Join(dir, "PI-1.jpg"))
	require.NoError(t, rerr)
	assert.Equal(t, "fresh", string(got))
}

func TestPromoteCroppedLegWithRetryPersistentFailure(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-X"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, "stage-1.jpg"), []byte("fresh"), 0o644))
	fs := &brokenFS{Fs: mem, failRenameAt: map[int]bool{1: true, 2: true, 3: true}}
	err := PromoteCroppedLegWithRetry(fs, "/tmp", "JOB-X", "stage-1", "PI-1")
	require.ErrorContains(t, err, "crop promote")
	assert.Equal(t, 3, fs.renameCalls, "bounded at cropPromoteMaxAttempts")
	_, statErr := mem.Stat(filepath.Join(dir, "stage-1.jpg"))
	assert.NoError(t, statErr, "staged bytes survive for the reconciler")
}

// codex P2: an unresolved PROMOTE witness for this poster also fences a new
// crop (recreating bytes beside an in-flight promotion corrupts arbitration).
func TestWriteCropWitnessGuardedFencesPromoteWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-PM"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".promote-PI-1.json"), []byte("{}"), 0o644))
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-PM", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.ErrorIs(t, err, ErrCropWitnessPending)
}

// codex P2: an unresolved REKEY witness (.rekey-OLD.json — the worker writer
// names it with the raw ID) fences a new crop for that poster.
func TestWriteCropWitnessGuardedFencesRekeyWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-RK"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-PI-1.json"), []byte("{\"old_id\":\"PI-1\"}"), 0o644))
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-RK", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.ErrorIs(t, err, ErrCropWitnessPending)
}

// Witness stat probes fail CLOSED: a transient stat error is not absence.
// The batch-side rekey scan's directory-read error arm fails closed.
func TestRekeyScanDirReadError(t *testing.T) {
	fs := &brokenFS{Fs: afero.NewMemMapFs(), failOpen: func(n string) bool { return filepath.ToSlash(n) == "/tmp/posters/JG-KD" }}
	require.NoError(t, fs.MkdirAll("/tmp/posters/JG-KD", 0o755))
	_, err := HasPendingRekeyWitness(fs, "/tmp/posters/JG-KD", "PI-1")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rekey witness scan")
}

func TestWriteCropWitnessGuardedPromoteStatErrorFailsClosed(t *testing.T) {
	// codex cloud P1 reseat: the promote-pending probe is a content scan —
	// wedge the directory enumeration itself; still fail-closed.
	fs := &brokenFS{Fs: afero.NewMemMapFs(), failOpen: func(n string) bool { return filepath.ToSlash(n) == "/tmp/posters/JOB-PS" }}
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-PS", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness scan")
}

func TestWriteCropWitnessGuardedRekeyStatErrorFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/tmp/posters/JOB-RS", 0o755))
	require.NoError(t, afero.WriteFile(mem, "/tmp/posters/JOB-RS/.rekey-PI-1.json", []byte("{\"old_id\":\"PI-1\"}"), 0o644))
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool { return strings.HasSuffix(n, ".rekey-PI-1.json") }}
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JOB-RS", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rekey witness scan")
}

// codex P2: an outstanding CROP witness for the same poster fences the
// from-URL promote — otherwise startup could promote stale staged crop bytes
// over the freshly downloaded poster.
func TestWritePromoteGuardedFencesCropWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-CF"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-PI-1.crop-old.json"), []byte("{\"poster_id\":\"PI-1\"}"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-CF", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending)
	assert.Contains(t, err.Error(), "crop witness")
	// Once reconciled (witness removed) the download is readmitted.
	RemoveCropWitness(fs, filepath.Join(dir, ".crop-PI-1.crop-old.json"))
	_, err = WritePromoteWitnessGuarded(fs, "/tmp", "JG-CF", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.NoError(t, err)
}

// A transient read error inside the promote guard's crop scan fails closed.
func TestWritePromoteGuardedCropScanReadError(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-CE"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(mem, filepath.Join(dir, ".crop-PI-1.crop-x.json"), []byte("{}"), 0o644))
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool { return strings.HasSuffix(n, ".json") }}
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-CE", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness scan")
}

// codex P2: an unresolved REKEY witness (.rekey-<id>.json, worker writer's
// raw name) means one leg may live under another ID — the download must be
// fenced or it can recreate the old-ID leg beside the stranded new one.
func TestWritePromoteGuardedFencesRekeyWitness(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-RK"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-PI-1.json"), []byte("{\"old_id\":\"PI-1\"}"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-RK", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending)
	assert.Contains(t, err.Error(), "rekey witness")
}

// A transient stat error on the rekey probe fails closed (not absence).
func TestWritePromoteGuardedRekeyStatErrorFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/tmp/posters/JG-RE", 0o755))
	require.NoError(t, afero.WriteFile(mem, "/tmp/posters/JG-RE/.rekey-PI-1.json", []byte("{\"old_id\":\"PI-1\"}"), 0o644))
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool { return strings.HasSuffix(n, ".rekey-PI-1.json") }}
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-RE", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rekey witness scan")
}

// audit F2: a backup with an unreadable leg must refuse the witness outright
// — OldSHA would omit the leg and the reconciler would delete a canon the
// promote never touched.
func TestWritePromoteGuardedRefusesUnreadableBackup(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-UB"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg"), []byte("crop"), 0o644))
	backup := &PairBackup{croppedUnreadable: true}
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-UB", "PI-1", "https://x", "res-1", 0, backup)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unreadable")
	backupOK := &PairBackup{}
	p, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-UB", "PI-1", "https://x", "res-1", 0, backupOK)
	require.NoError(t, err)
	assert.Contains(t, p, ".promote-PI-1.json")
}

// Rekey scan edges in the batch-side helpers: corrupt payloads skip to the
// reconciler; the crop scan's own dir-read error still fails closed.
func TestBatchRekeyWitnessCorruptSkips(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-COR"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".rekey-x.json"), []byte("{bad"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-COR", "PI-1", "https://x", "res-1", 0, nil)
	require.NoError(t, err, "corrupt rekey payload must not fence (reconciler owns)")
}

func TestCropGuardedSecondScanDirError(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-D2"
	require.NoError(t, mem.MkdirAll(dir, 0o755))
	count := 0
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool {
		if filepath.ToSlash(n) != dir {
			return false
		}
		count++
		return count > 4 // promote #1, rekey #2, evict #3, parked #4 ok; crop scan (#5) wedges
	}}
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JG-D2", CropWitness{PosterID: "PI-2", ResultID: "r1", StageID: "PI-2.crop-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "crop witness scan")
}

// The crop guard's parked-scan wedge fails closed.
func TestWriteCropGuardedParkedScanErrorFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/tmp/posters/JG-CP", 0o755))
	count := 0
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool {
		if filepath.ToSlash(n) != "/tmp/posters/JG-CP" {
			return false
		}
		count++
		return count > 4
	}}
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JG-CP", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rescrape backup scan")
}

// The promote guard's parked-backup scan wedges are hard errors (fail closed).
func TestWritePromoteGuardedParkedScanErrorFailsClosed(t *testing.T) {
	mem := afero.NewMemMapFs()
	require.NoError(t, mem.MkdirAll("/tmp/posters/JG-PE", 0o755))
	count := 0
	fs := &brokenFS{Fs: mem, failOpen: func(n string) bool {
		if filepath.ToSlash(n) != "/tmp/posters/JG-PE" {
			return false
		}
		count++
		return count > 4
	}}
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-PE", "PI-1", "https://x", "res-1", 0, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rescrape backup scan")
}

// codex P2: a marker created under the scraper's case-variant spelling must
// fence a probe of the canonical spelling on case-insensitive filesystems.
func TestParkedBackupConflictFoldsMarkerCase(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JCV"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-abc-1.a1.b2"), []byte("{}"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JCV", "ABC-1", "https://x/new.jpg", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending)
	assert.Contains(t, err.Error(), "in-flight rescrape")
}

// Batch mirror of F-R20-2 anchoring: plain-canonical ".inflight-" names never
// fence the guards.
func TestBatchInflightSentinelAnchoring(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JIG"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-PI-1.jpg"), []byte("canon"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-PI-1.nothex"), []byte("x"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JIG", "PI-1", "https://x", "res-1", 0, nil)
	require.NoError(t, err, "mis-shaped sentinel-likes must not fence")
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-PI-1.a14.f9"), nil, 0o644))
	_, err = WritePromoteWitnessGuarded(fs, "/tmp", "JIG", "PI-1", "https://x", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending, "well-shaped sentinel fences")
}

// audit F-R19-1: the batch admission guards also respect the worker's
// in-flight sentinel (".inflight-<posterID>.<nonce>").
func TestWriteCropWitnessGuardedFencesInflightSentinel(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JIF-B"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-PI-1.abc123.df"), []byte("{}"), 0o644))
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JIF-B", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.ErrorIs(t, err, ErrCropWitnessPending)
	assert.Contains(t, err.Error(), "in-flight rescrape")
}

func TestWritePromoteGuardedFencesInflightSentinel(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JIF-P"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".inflight-PI-1.abc123.df"), []byte("{}"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JIF-P", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending)
	assert.Contains(t, err.Error(), "in-flight rescrape")
}

// audit F-R9-2: parked rescrape backups fence both write guards — a losing
// rescrape's legacy restore could otherwise clobber freshly committed bytes.
func TestWriteCropWitnessGuardedFencesParkedBackup(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-PK"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1.jpg.rsbak.a1.b2"), []byte("litter"), 0o644))
	_, err := WriteCropWitnessGuarded(fs, "/tmp", "JG-PK", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.ErrorIs(t, err, ErrCropWitnessPending)
	assert.Contains(t, err.Error(), "in-flight rescrape")
	require.NoError(t, fs.Remove(filepath.Join(dir, "PI-1.jpg.rsbak.a1.b2")))
	_, err = WriteCropWitnessGuarded(fs, "/tmp", "JG-PK", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.NoError(t, err, "park cleared ⇒ crop admits")

	// scan wedge fails closed
	fs2 := &brokenFS{Fs: fs, failOpen: func(n string) bool { return filepath.ToSlash(n) == filepath.ToSlash(dir) }}
	_, err = WriteCropWitnessGuarded(fs2, "/tmp", "JG-PK", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.Error(t, err)
}

func TestWritePromoteGuardedFencesParkedBackup(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JG-PB"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "PI-1-full.jpg.rsbak.a1.b2"), []byte("litter"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-PB", "PI-1", "https://x/new.jpg", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending)
	assert.Contains(t, err.Error(), "in-flight rescrape")
}

// codex P2 (case): parked-backup probing folds case — a same-file marker
// parked under a case variant reaches the same bytes on insensitive FSes.
func TestParkedBackupConflictFoldsCaseBatch(t *testing.T) {
	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JCF-B"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, "abc-1.jpg.rsbak.a1.b2"), []byte("litter"), 0o644))
	_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JCF-B", "ABC-1", "https://x", "res-1", 0, nil)
	require.ErrorIs(t, err, ErrPromoteWitnessPending)
}
