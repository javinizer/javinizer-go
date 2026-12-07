package poster

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type vanishingOpenFS struct {
	afero.Fs
	vanishSuffix string
}

func (f vanishingOpenFS) Open(name string) (afero.File, error) {
	if strings.HasSuffix(name, f.vanishSuffix) {
		return nil, os.ErrNotExist
	}
	return f.Fs.Open(name)
}

func TestPosterWitnessHelpers(t *testing.T) {
	assert.Equal(t, ".promote-A%2FB.json", PromoteWitnessName("A/B"))
	assert.Equal(t, ".crop-S%2F1.json", CropWitnessName("S/1"))
	assert.True(t, isHexLowerRun("09abcef"))
	assert.False(t, isHexLowerRun(""))
	assert.False(t, isHexLowerRun("09Ab"))
	assert.True(t, IsBackupNonce("a1.b2"))
	assert.False(t, IsBackupNonce("a1"))
	assert.False(t, IsBackupNonce(".b2"))
	assert.False(t, IsBackupNonce("a1."))
	assert.False(t, IsBackupNonce("a1.b2.c3"))
	assert.False(t, IsBackupNonce("ZZ.b2"))
	assert.False(t, HexLowerHexTail("abc"))
	assert.False(t, HexLowerHexTail("x.a1."))
	assert.False(t, HexLowerHexTail("ab.cd"))
	assert.True(t, HexLowerHexTail("x.a1.b2"))
	assert.True(t, IsSafePosterFileID("IPX-123"))
	assert.False(t, IsSafePosterFileID("../evil"))
	assert.Equal(t, 64, len(SHA256Hex([]byte("abc"))))

	fs := afero.NewMemMapFs()
	dir := "/tmp/posters/JOB-CW"
	require.NoError(t, fs.MkdirAll(dir, 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-bad.json"), []byte("{not-json"), 0o644))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(dir, ".crop-other.json"), []byte(`{"poster_id":"OTHER-9"}`), 0o644))
	name, err := FindPendingCropWitness(fs, dir, "IPX-123")
	require.NoError(t, err)
	assert.Empty(t, name)

	name, err = FindPendingCropWitness(vanishingOpenFS{Fs: fs, vanishSuffix: ".json"}, dir, "IPX-123")
	require.NoError(t, err)
	assert.Empty(t, name)

	validJobID := "12345678-1234-1234-1234-123456789012"
	require.NoError(t, CleanJobTempDir(nil, "/tmp", validJobID))
	require.NoError(t, fs.MkdirAll(TempPosterDir("/tmp", validJobID), 0o755))
	require.NoError(t, CleanJobTempDir(fs, "/tmp", validJobID))
	require.Error(t, CleanJobTempDir(fs, "/tmp", "../bad"))
	assert.Equal(t, "", RewriteTempPosterURL("", "j1", "old", "new"))
	assert.Equal(t, "/other/path.jpg", RewriteTempPosterURL("/other/path.jpg", "j1", "old", "new"))
	assert.Equal(t, "/api/v1/temp/posters/j1/new.jpg?v=1", RewriteTempPosterURL("/api/v1/temp/posters/j1/old.jpg?v=1", "j1", "old", "new"))
}

func TestPairOpsHashesStageAndRollbackUnparkWarn(t *testing.T) {
	mem := afero.NewMemMapFs()
	dir := TempPosterDir("/tmp", "JOB-OPS")
	seedPosterPair(t, mem, dir, "PID-1")

	b := BackupPair(mem, "/tmp", "JOB-OPS", "PID-1")
	hashes := b.Hashes()
	assert.Equal(t, SHA256Hex([]byte("full-bytes")), hashes["full"])
	assert.Equal(t, SHA256Hex([]byte("crop-bytes")), hashes["crop"])

	require.NoError(t, StagePairForCrop(mem, "/tmp", "JOB-OPS", "PID-1", "ST-1"))
	got, err := afero.ReadFile(mem, filepath.Join(dir, "ST-1-full.jpg"))
	require.NoError(t, err)
	assert.Equal(t, "full-bytes", string(got))

	require.NoError(t, StagePairForCrop(mem, "/tmp", "JOB-OPS", "MISSING", "ST-2"))

	readErrFS := &brokenFS{Fs: mem, failOpen: func(n string) bool { return strings.HasSuffix(n, "PID-1-full.jpg") }}
	require.ErrorContains(t, StagePairForCrop(readErrFS, "/tmp", "JOB-OPS", "PID-1", "ST-3"), "staging source")

	writeErrFS := &brokenFS{Fs: mem, failOpenFile: func(n string) bool { return strings.HasSuffix(n, "ST-4-full.jpg") }}
	require.ErrorContains(t, StagePairForCrop(writeErrFS, "/tmp", "JOB-OPS", "PID-1", "ST-4"), "poster crop staging")

	mem2 := afero.NewMemMapFs()
	dir2 := TempPosterDir("/tmp", "JOB-RB")
	seedPosterPair(t, mem2, dir2, "PID-R")
	seedPosterPair(t, mem2, dir2, "ST-R")
	rbFS := &brokenFS{Fs: mem2, failRenameAt: map[int]bool{2: true, 3: true}}
	_, err = PromoteStagedPair(rbFS, "/tmp", "JOB-RB", "ST-R", "PID-R")
	require.Error(t, err)
}
