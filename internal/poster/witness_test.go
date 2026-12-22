package poster

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPosterWitnessHelpersAndPairOps(t *testing.T) {
	assert.Equal(t, []any{".promote-A%2FB.json", ".crop-S%2F1.json", true, false, false}, []any{PromoteWitnessName("A/B"), CropWitnessName("S/1"), isHexLowerRun("09abcef"), isHexLowerRun(""), isHexLowerRun("09Ab")})
	assert.NotEqual(t, PromoteWitnessName("A.B"), PromoteWitnessName("A_B"))
	assert.True(t, IsBackupNonce("a1.b2") && !IsBackupNonce("a1") && !IsBackupNonce(".b2") && !IsBackupNonce("a1.") && !IsBackupNonce("a1.b2.c3") && !IsBackupNonce("ZZ.b2"))
	assert.True(t, !HexLowerHexTail("abc") && !HexLowerHexTail("x.a1.") && !HexLowerHexTail("ab.cd") && HexLowerHexTail("x.a1.b2"))
	assert.True(t, IsSafePosterFileID("IPX-123") && !IsSafePosterFileID("../evil") && len(SHA256Hex([]byte("abc"))) == 64)
	a, b, c := NextStageID("PI-1", "stage"), NextStageID("PI-1", "stage"), NextStageID("PI-1", "crop")
	require.True(t, a != b && strings.Contains(a, ".stage-") && strings.Contains(c, ".crop-"))

	fs, dir := afero.NewMemMapFs(), "/tmp/posters/JOB-CW"
	seedFiles(t, fs, dir, map[string]string{".crop-bad.json": "{not-json", ".crop-other.json": `{"poster_id":"OTHER-9"}`})
	name, err := FindPendingCropWitness(fs, dir, "IPX-123")
	require.True(t, err == nil && name == "")
	name, err = FindPendingCropWitness(&hookFS{Fs: fs, onOpen: func(n string) (afero.File, error) {
		if strings.HasSuffix(n, ".json") {
			return nil, os.ErrNotExist
		}
		return fs.Open(n)
	}}, dir, "IPX-123")
	require.True(t, err == nil && name == "")

	jobID := "12345678-1234-1234-1234-123456789012"
	require.NoError(t, CleanJobTempDir(nil, "/tmp", jobID))
	require.NoError(t, fs.MkdirAll(TempPosterDir("/tmp", jobID), 0o755))
	require.NoError(t, CleanJobTempDir(fs, "/tmp", jobID))
	require.Error(t, CleanJobTempDir(fs, "/tmp", "../bad"))
	assert.Equal(t, []string{"", "/other/path.jpg", "/api/v1/temp/posters/j1/new.jpg?v=1"}, []string{RewriteTempPosterURL("", "j1", "old", "new"), RewriteTempPosterURL("/other/path.jpg", "j1", "old", "new"), RewriteTempPosterURL("/api/v1/temp/posters/j1/old.jpg?v=1", "j1", "old", "new")})

	mem, opsDir := afero.NewMemMapFs(), TempPosterDir("/tmp", "JOB-OPS")
	seedPosterPair(t, mem, opsDir, "PID-1")
	hashes := BackupPair(mem, "/tmp", "JOB-OPS", "PID-1").Hashes()
	assert.Equal(t, []string{SHA256Hex([]byte("full-bytes")), SHA256Hex([]byte("crop-bytes"))}, []string{hashes["full"], hashes["crop"]})
	require.NoError(t, StagePairForCrop(mem, "/tmp", "JOB-OPS", "PID-1", "ST-1"))
	got, err := afero.ReadFile(mem, filepath.Join(opsDir, "ST-1-full.jpg"))
	require.True(t, err == nil && string(got) == "full-bytes")
	require.NoError(t, StagePairForCrop(mem, "/tmp", "JOB-OPS", "MISSING", "ST-2"))
	require.ErrorContains(t, StagePairForCrop(openFailFS(mem, func(n string) bool { return strings.HasSuffix(n, "PID-1-full.jpg") }), "/tmp", "JOB-OPS", "PID-1", "ST-3"), "staging source")
	require.ErrorContains(t, StagePairForCrop(openFileFailFS(mem, func(n string) bool { return strings.HasSuffix(n, "ST-4-full.jpg") }), "/tmp", "JOB-OPS", "PID-1", "ST-4"), "poster crop staging")

	mem2, rbDir := afero.NewMemMapFs(), TempPosterDir("/tmp", "JOB-RB")
	seedPosterPair(t, mem2, rbDir, "PID-R")
	seedPosterPair(t, mem2, rbDir, "ST-R")
	rbFS, _ := renameAtFailFS(mem2, map[int]bool{2: true, 3: true})
	_, err = PromoteStagedPair(rbFS, "/tmp", "JOB-RB", "ST-R", "PID-R")
	require.Error(t, err)
}

func TestPairBackupPromoteAndCleanup(t *testing.T) {
	mem := afero.NewMemMapFs()
	seedPosterPair(t, mem, "posters/JOB-U", "PID-U")
	b := BackupPair(openFailFS(mem, func(string) bool { return true }), "", "JOB-U", "PID-U")
	b2 := BackupPair(openFailFS(mem, func(n string) bool { return filepath.Base(n) == "PID-U-full.jpg" }), "", "JOB-U", "PID-U")
	b2.Restore()
	_, err := mem.Stat("posters/JOB-U/PID-U-full.jpg")
	assert.True(t, b.fullUnreadable && b.croppedUnreadable && b2.fullUnreadable && !b2.croppedUnreadable && err == nil)
	BackupPair(removeFailFS(afero.NewMemMapFs(), func(string) bool { return true }), "", "JOB-R", "PID-R").Restore()
	seedPosterPair(t, mem, "posters/JOB-W", "PID-W")
	healthy := BackupPair(mem, "", "JOB-W", "PID-W")
	healthy.fs = openFileFailFS(mem, func(string) bool { return true })
	healthy.Restore()
	assert.False(t, (&PairBackup{fs: afero.NewMemMapFs(), fullPath: "/no/full.jpg", fullUnreadable: true}).Restore())
	assert.False(t, (&PairBackup{fs: afero.NewMemMapFs(), croppedPath: "/no/crop.jpg", croppedUnreadable: true}).Restore())
	assert.True(t, (&PairBackup{fs: afero.NewMemMapFs(), fullPath: "/tmp/f.jpg", fullExisted: true, fullBytes: []byte("o"), croppedPath: "/tmp/c.jpg", croppedExists: true, croppedBytes: []byte("c")}).Restore())

	fin, err := PromoteStagedPair(nil, t.TempDir(), "JOB-NIL", "ST-1", "PID-N")
	require.NoError(t, err)
	fin()
	setupPair := func() (*hookFS, string) {
		m := afero.NewMemMapFs()
		seedPosterPair(t, m, "posters/JOB-P", "PID-P")
		seedPosterPair(t, m, "posters/JOB-P", "ST-1")
		return &hookFS{Fs: m}, "posters/JOB-P"
	}
	for _, tc := range []struct {
		name string
		cfg  func(*hookFS)
		want string
	}{
		{"stat error", func(fs *hookFS) { fs.onStat = statFailFS(fs.Fs, "posters/JOB-P/ST-1-full.jpg").Stat }, "permission denied"},
		{"park rename fail", func(fs *hookFS) { fs.onRename = func(string, string) error { return errors.New("rename wedged") } }, "park previous poster"},
		{"promote rename fail", func(fs *hookFS) { r, _ := renameAtFailFS(fs.Fs, map[int]bool{2: true}); fs.onRename = r.onRename }, "promote staged poster"},
		{"rollback warn", func(fs *hookFS) {
			r, _ := renameAtFailFS(fs.Fs, map[int]bool{3: true})
			fs.onRename, fs.onRemove = r.onRename, removeFailFS(fs.Fs, func(n string) bool { return strings.HasSuffix(n, "PID-P-full.jpg") }).Remove
		}, "park previous poster"},
	} {
		fs, d := setupPair()
		tc.cfg(fs)
		_, err := PromoteStagedPair(fs, "", "JOB-P", "ST-1", "PID-P")
		require.ErrorContains(t, err, tc.want, tc.name)
		if tc.name == "promote rename fail" {
			bs, _ := afero.ReadFile(fs.Fs, filepath.Join(d, "PID-P-full.jpg"))
			assert.Equal(t, "full-bytes", string(bs))
		}
	}
	fsFin, _ := setupPair()
	fin, err = PromoteStagedPair(fsFin, "", "JOB-P", "ST-1", "PID-P")
	require.NoError(t, err)
	fsFin.onRemove = func(n string) error {
		if strings.HasSuffix(n, ".bak") {
			return errors.New("remove wedged")
		}
		return fsFin.Fs.Remove(n)
	}
	fin()

	baseStat := afero.NewMemMapFs()
	seedFiles(t, baseStat, "/tmp/posters/J9", map[string]string{"M-1-full.jpg": "oldfull", "M-1.stage-x-full.jpg": "newfull"})
	_, err = PromoteStagedPair(statFailFS(baseStat, "/tmp/posters/J9/M-1-full.jpg"), "/tmp", "J9", "M-1.stage-x", "M-1")
	_, bakErr := baseStat.Stat("/tmp/posters/J9/M-1-full.jpg.bak")
	require.True(t, strings.Contains(err.Error(), "promote target stat") && bakErr != nil)
	CleanupStagedPair(nil, t.TempDir(), "JOB-C", "ST-9")
	seedPosterPair(t, mem, "posters/JOB-C", "ST-9")
	CleanupStagedPair(removeFailFS(mem, func(n string) bool { return filepath.Base(n) == "ST-9-full.jpg" }), "", "JOB-C", "ST-9")
	_, eFull := mem.Stat("posters/JOB-C/ST-9-full.jpg")
	_, eCrop := mem.Stat("posters/JOB-C/ST-9.jpg")
	assert.True(t, eFull == nil && eCrop != nil)
}

func TestPromoteCroppedLegAndWitnessIO(t *testing.T) {
	for _, tc := range []struct {
		failAt    map[int]bool
		wantCalls int
		wantErr   string
	}{{nil, 1, ""}, {map[int]bool{1: true, 2: true}, 3, ""}, {map[int]bool{1: true, 2: true, 3: true}, 3, "crop promote"}} {
		mem, dir := afero.NewMemMapFs(), "/tmp/posters/JOB-T"
		seedFiles(t, mem, dir, map[string]string{"stage-1.jpg": "fresh"})
		fs, calls := renameAtFailFS(mem, tc.failAt)
		err := PromoteCroppedLegWithRetry(fs, "/tmp", "JOB-T", "stage-1", "PI-1")
		assert.Equal(t, tc.wantCalls, *calls)
		if tc.wantErr != "" {
			_, serr := mem.Stat(dir + "/stage-1.jpg")
			require.True(t, strings.Contains(err.Error(), tc.wantErr) && serr == nil)
			continue
		}
		got, _ := afero.ReadFile(mem, dir+"/PI-1.jpg")
		_, serr := mem.Stat(dir + "/stage-1.jpg")
		require.True(t, err == nil && string(got) == "fresh" && errors.Is(serr, os.ErrNotExist))
	}

	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/tmp/posters/JX", 0o755))
	require.ErrorContains(t, PromoteCroppedLeg(fs, "/tmp", "JX", "stage-x", "PI-1"), "missing after commit")
	require.Error(t, PromoteCroppedLeg(nil, "/nonexistent-tmp", "JNIL", "stage-nil", "PI-1"))
	seedFiles(t, fs, "/tmp/posters/JY", map[string]string{"stage-x.jpg": "x"})
	require.ErrorContains(t, PromoteCroppedLeg(statFailFS(fs, "/tmp/posters/JY/stage-x.jpg"), "/tmp", "JY", "stage-x", "PI-1"), "source stat")
	require.ErrorContains(t, PromoteCroppedLeg(&hookFS{Fs: fs, onRename: func(string, string) error { return errors.New("blocked") }}, "/tmp", "JY", "stage-x", "PI-1"), "crop promote")

	dir := "/tmp/posters/JOB-1"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	p, err := WritePromoteWitness(fs, "/tmp", "JOB-1", "../evil", "https://x/y.jpg", "res-evil", 0, nil)
	require.True(t, err == nil && p == filepath.Join(dir, ".promote-..%2Fevil.json"))
	got, _ := afero.ReadFile(fs, p)
	var w PromoteWitness
	require.NoError(t, json.Unmarshal(got, &w))
	assert.Equal(t, "../evil", w.PosterID)
	RemovePromoteWitness(fs, p)
	_, serr := fs.Stat(p)
	assert.Error(t, serr)
	RemovePromoteWitness(nil, "/nonexistent/path")
	RemoveCropWitness(nil, "/nonexistent/path")

	noRename := &hookFS{Fs: fs, onRename: func(string, string) error { return errors.New("blocked") }}
	cw := CropWitness{PosterID: "CP-1", ResultID: "r", StageID: "s1", CroppedURL: "https://x"}
	_, err = WriteCropWitness(noRename, "/tmp", "JOB-1", cw)
	require.ErrorContains(t, err, "crop witness rename")
	_, err = WritePromoteWitness(noRename, "/tmp", "JOB-1", "PI-1", "https://x", "r", 0, nil)
	require.ErrorContains(t, err, "promote witness rename")
	_, err = WritePromoteWitness(failWriteTmpFS(fs), "/tmp", "JOB-1", "PI-1", "https://x", "r", 0, nil)
	require.ErrorContains(t, err, "promote witness write")
	_, err = WriteCropWitness(failWriteTmpFS(fs), "/tmp", "JOB-1", cw)
	require.ErrorContains(t, err, "crop witness write")

	seedFiles(t, fs, "/tmp/posters/JRM", map[string]string{".promote-PI-1.json": "{}", ".crop-stage-1.json": "{}"})
	failRm := &hookFS{Fs: fs, onRemove: func(string) error { return errors.New("blocked") }}
	RemovePromoteWitness(failRm, "/tmp/posters/JRM/.promote-PI-1.json")
	RemoveCropWitness(failRm, "/tmp/posters/JRM/.crop-stage-1.json")

	tmpDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(tmpDir, "posters", "JNIL"), 0o755))
	pp, err := WritePromoteWitness(nil, tmpDir, "JNIL", "PI-1", "https://x", "r", 0, nil)
	require.NoError(t, err)
	cp, err := WriteCropWitness(nil, tmpDir, "JNIL", CropWitness{PosterID: "CP-1", ResultID: "r", StageID: "stage-1", CroppedURL: "https://x"})
	require.NoError(t, err)
	pg, err := WritePromoteWitnessGuarded(nil, tmpDir, "JNIL", "PI-2", "https://x", "r", 0, nil)
	require.NoError(t, err)
	assert.FileExists(t, pp)
	assert.FileExists(t, cp)
	assert.FileExists(t, pg)
}

func TestWitnessGuards_Matrix(t *testing.T) {
	nthDirFail := func(target string, after int) func() func(string) bool {
		return func() func(string) bool {
			c := 0
			return func(n string) bool {
				if filepath.ToSlash(n) != target {
					return false
				}
				c++
				return c > after
			}
		}
	}

	fsMissing := afero.NewMemMapFs()
	p, err := WriteCropWitnessGuarded(fsMissing, "/tmp", "JOB-N", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.True(t, err == nil && strings.Contains(filepath.ToSlash(p), ".crop-PI-1.crop-1.json"))
	_, err = WriteCropWitnessGuarded(nil, "/nonexistent-tmp", "JOB-Z", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	assert.Error(t, err)

	for _, tc := range []struct {
		files   map[string]string
		poster  string
		wantErr error
		wantSub string
	}{
		{map[string]string{"note.txt": "x", ".promote-OTHER-2.json": "{}", ".rekey-OTHER-3.json": "{}", ".crop-OTHER-1.crop-1.json": `{"poster_id":"OTHER-1"}`}, "PI-1", nil, ""},
		{map[string]string{".crop-PI-1.crop-x.json": "{nope"}, "PI-1", nil, ""},
		{map[string]string{".crop-PI-1.crop-1.json": `{"poster_id":"PI-1"}`}, "PI-1", ErrCropWitnessPending, ""},
		{map[string]string{".promote-PI-1.json": "{}"}, "PI-1", ErrCropWitnessPending, ""},
		{map[string]string{".promote-abc-4.json": `{"poster_id":"abc-4","url":"https://x"}`}, "ABC-4", ErrCropWitnessPending, ""},
		{map[string]string{".rekey-PI-1.json": `{"old_id":"PI-1"}`}, "PI-1", ErrCropWitnessPending, ""},
		{map[string]string{".evict-ev-c1.json": `{"old_id":"ev-c1"}`}, "EV-C1", ErrCropWitnessPending, "eviction witness"},
		{map[string]string{".inflight-PI-1.abc123.df": "{}"}, "PI-1", ErrCropWitnessPending, "in-flight rescrape"},
		{map[string]string{"PI-1.jpg.rsbak.a1.b2": "litter"}, "PI-1", ErrCropWitnessPending, "in-flight rescrape"},
	} {
		fs := afero.NewMemMapFs()
		seedFiles(t, fs, "/tmp/posters/JG-C", tc.files)
		_, err := WriteCropWitnessGuarded(fs, "/tmp", "JG-C", CropWitness{PosterID: tc.poster, ResultID: "r2", StageID: tc.poster + ".crop-2"})
		if tc.wantErr == nil {
			require.NoError(t, err)
			continue
		}
		require.ErrorIs(t, err, tc.wantErr)
		if tc.wantSub != "" {
			assert.Contains(t, err.Error(), tc.wantSub)
		}
	}

	fsSweep := afero.NewMemMapFs()
	first, err := WriteCropWitnessGuarded(fsSweep, "/tmp", "JOB-F", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.NoError(t, err)
	RemoveCropWitness(fsSweep, first)
	_, err = WriteCropWitnessGuarded(fsSweep, "/tmp", "JOB-F", CropWitness{PosterID: "PI-1", ResultID: "r2", StageID: "PI-1.crop-2"})
	require.NoError(t, err)

	for _, tc := range []struct {
		dir     string
		files   map[string]string
		failFn  func() func(string) bool
		wantSub string
	}{
		{"/tmp/posters/JOB-R", map[string]string{".crop-PI-1.crop-x.json": "{}"}, func() func(string) bool { return func(n string) bool { return strings.HasSuffix(n, ".json") } }, "crop witness scan"},
		{"/tmp/posters/JOB-D", nil, func() func(string) bool {
			return func(n string) bool { return filepath.ToSlash(n) == "/tmp/posters/JOB-D" }
		}, "crop witness scan"},
		{"/tmp/posters/JOB-RS", map[string]string{".rekey-PI-1.json": `{"old_id":"PI-1"}`}, func() func(string) bool {
			return func(n string) bool { return strings.HasSuffix(n, ".rekey-PI-1.json") }
		}, "rekey witness scan"},
		{"/tmp/posters/JG-D2", nil, nthDirFail("/tmp/posters/JG-D2", 4), "crop witness scan"},
	} {
		mem := afero.NewMemMapFs()
		seedFiles(t, mem, tc.dir, tc.files)
		_, err := WriteCropWitnessGuarded(openFailFS(mem, tc.failFn()), "/tmp", filepath.Base(tc.dir), CropWitness{PosterID: "PI-2", ResultID: "r1", StageID: "PI-2.crop-1"})
		require.ErrorContains(t, err, tc.wantSub)
	}
	memCP := afero.NewMemMapFs()
	require.NoError(t, memCP.MkdirAll("/tmp/posters/JG-CP", 0o755))
	_, err = WriteCropWitnessGuarded(openFailFS(memCP, nthDirFail("/tmp/posters/JG-CP", 4)()), "/tmp", "JG-CP", CropWitness{PosterID: "PI-1", ResultID: "r1", StageID: "PI-1.crop-1"})
	require.ErrorContains(t, err, "rescrape backup scan")

	for _, tc := range []struct {
		files   map[string]string
		poster  string
		backup  *PairBackup
		wantErr error
		wantSub string
	}{
		{map[string]string{".promote-PI-1.json": "{}"}, "PI-1", nil, ErrPromoteWitnessPending, ""},
		{map[string]string{".promote-abc-3.json": `{"poster_id":"abc-3","url":"https://x"}`}, "ABC-3", nil, ErrPromoteWitnessPending, ""},
		{map[string]string{".crop-PI-1.crop-old.json": `{"poster_id":"PI-1"}`}, "PI-1", nil, ErrPromoteWitnessPending, "crop witness"},
		{map[string]string{".rekey-PI-1.json": `{"old_id":"PI-1"}`}, "PI-1", nil, ErrPromoteWitnessPending, "rekey witness"},
		{map[string]string{".evict-ev-d1.json": `{"old_id":"ev-d1"}`}, "EV-D1", nil, ErrPromoteWitnessPending, "(eviction witness)"},
		{map[string]string{".inflight-PI-1.abc123.df": "{}"}, "PI-1", nil, ErrPromoteWitnessPending, "in-flight rescrape"},
		{map[string]string{".inflight-abc-1.a1.b2": "{}"}, "ABC-1", nil, ErrPromoteWitnessPending, "in-flight rescrape"},
		{map[string]string{"PI-1-full.jpg.rsbak.a1.b2": "litter"}, "PI-1", nil, ErrPromoteWitnessPending, "in-flight rescrape"},
		{map[string]string{"abc-1.jpg.rsbak.a1.b2": "litter"}, "ABC-1", nil, ErrPromoteWitnessPending, ""},
		{map[string]string{".rekey-x.json": "{bad"}, "PI-1", nil, nil, ""},
		{map[string]string{".inflight-PI-1.jpg": "canon", ".inflight-PI-1.nothex": "x"}, "PI-1", nil, nil, ""},
		{nil, "PI-1", &PairBackup{croppedUnreadable: true}, nil, "unreadable"},
	} {
		fs := afero.NewMemMapFs()
		seedFiles(t, fs, "/tmp/posters/JG-P", tc.files)
		_, err := WritePromoteWitnessGuarded(fs, "/tmp", "JG-P", tc.poster, "https://x", "res-1", 0, tc.backup)
		if tc.wantErr != nil {
			require.ErrorIs(t, err, tc.wantErr)
			if tc.wantSub != "" {
				assert.Contains(t, err.Error(), tc.wantSub)
			}
		} else if tc.wantSub != "" {
			require.ErrorContains(t, err, tc.wantSub)
		} else {
			require.NoError(t, err)
		}
	}

	for _, tc := range []struct {
		dir     string
		files   map[string]string
		failFn  func() func(string) bool
		wantSub string
	}{
		{"/tmp/posters/JG", nil, func() func(string) bool {
			return func(n string) bool { return filepath.ToSlash(n) == "/tmp/posters/JG" }
		}, "promote witness check"},
		{"/tmp/posters/JG-CE", map[string]string{".crop-PI-1.crop-x.json": "{}"}, func() func(string) bool { return func(n string) bool { return strings.HasSuffix(n, ".json") } }, "crop witness scan"},
		{"/tmp/posters/JG-RE", map[string]string{".rekey-PI-1.json": `{"old_id":"PI-1"}`}, func() func(string) bool {
			return func(n string) bool { return strings.HasSuffix(n, ".rekey-PI-1.json") }
		}, "rekey witness scan"},
		{"/tmp/posters/JG-EP", map[string]string{".evict-ep-1.json": `{"old_id":"ep-1"}`}, func() func(string) bool { return func(n string) bool { return strings.Contains(n, ".evict-") } }, "eviction witness check"},
		{"/tmp/posters/JG-PE", nil, nthDirFail("/tmp/posters/JG-PE", 4), "rescrape backup scan"},
	} {
		mem := afero.NewMemMapFs()
		seedFiles(t, mem, tc.dir, tc.files)
		_, err := WritePromoteWitnessGuarded(openFailFS(mem, tc.failFn()), "/tmp", filepath.Base(tc.dir), "PI-1", "https://x", "res-1", 0, nil)
		require.ErrorContains(t, err, tc.wantSub)
	}

	fsRekey := openFailFS(afero.NewMemMapFs(), func(n string) bool { return filepath.ToSlash(n) == "/tmp/posters/JG-KD" })
	require.NoError(t, fsRekey.MkdirAll("/tmp/posters/JG-KD", 0o755))
	_, err = HasPendingRekeyWitness(fsRekey, "/tmp/posters/JG-KD", "PI-1")
	require.ErrorContains(t, err, "rekey witness scan")

	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JF"
	seedFiles(t, fs, dir, map[string]string{".promote-abc-1.json": `{"poster_id":"abc-1","url":"https://x"}`, ".promote-def-2.json": "{}", ".crop-stage-1.json": `{"poster_id":"abc-9","stage_id":"stage-1"}`})
	for _, tc := range []struct {
		id   string
		want bool
	}{{"ABC-1", true}, {"DEF-2", true}, {"OTH-9", false}} {
		hit, err := HasPendingPromoteWitness(fs, dir, tc.id)
		require.True(t, err == nil && hit == tc.want)
	}
	hit, err := HasPendingPromoteWitness(fs, "/tmp/posters/NOPE", "ABC-1")
	require.True(t, err == nil && !hit)
	_, err = HasPendingPromoteWitness(openFailFS(fs, func(n string) bool {
		return strings.HasSuffix(filepath.ToSlash(n), ".json") && strings.Contains(n, ".promote-")
	}), dir, "ABC-1")
	require.True(t, err != nil && !errors.Is(err, ErrPromoteWitnessPending))
	n1, err1 := FindPendingCropWitness(fs, dir, "ABC-9")
	n2, err2 := FindPendingCropWitness(fs, dir, "OTH-9")
	require.True(t, err1 == nil && n1 == ".crop-stage-1.json" && err2 == nil && n2 == "")
}
