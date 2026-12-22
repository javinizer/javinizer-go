package workflow

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/fsutil"
)

var artifactStageTestSecret = []byte("0123456789abcdef-ARTIFACT-SWEEP-KEY")

func TestMain(m *testing.M) {
	old := artifactSweepSecretKey
	artifactSweepSecretKey = func() ([]byte, error) { return artifactStageTestSecret, nil }
	code := m.Run()
	artifactSweepSecretKey = old
	os.Exit(code)
}

func writeSweepKeyFixture(t *testing.T, body []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), artifactStageSecretName)
	require.NoError(t, os.WriteFile(p, body, 0o600))
	return p
}

func mustSweepStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info
}

func setSweepSeams(t *testing.T, liveness fsutil.ProcessLiveness, start *time.Time) {
	t.Helper()
	host, _ := os.Hostname()
	oldHost, oldLive, oldStart, oldSleep := artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep
	artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep = func() (string, error) { return host, nil }, func(int) fsutil.ProcessLiveness { return liveness }, func(int) *time.Time { return start }, func(time.Duration) {}
	t.Cleanup(func() {
		artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep = oldHost, oldLive, oldStart, oldSleep
	})
}

func seedStagingRoot(t *testing.T, fs afero.Fs, parent string, mutate func(*artifactStageManifest)) string {
	t.Helper()
	root, err := afero.TempDir(fs, parent, artifactStageDirPrefix)
	require.NoError(t, err)
	host, _ := os.Hostname()
	m := artifactStageManifest{Version: artifactStageManifestVer, Token: artifactStageManifestToken(root), PID: os.Getpid(), Hostname: host, CreatedAt: time.Now().UTC(), Directory: artifactStageDirectoryProofFromIdentity(artifactStageDirectoryIdentity(fs, root))}
	if mutate != nil {
		mutate(&m)
	}
	require.NoError(t, sealArtifactStageManifest(&m))
	body, _ := json.Marshal(&m)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, artifactStageManifestName), body, 0o600))
	wfWrite(t, fs, filepath.Join(root, ".source", "MIRD-281.mp4"), "payload")
	return root
}

func g3DirExists(t *testing.T, fs afero.Fs, p string) bool {
	ok, err := afero.DirExists(fs, p)
	require.NoError(t, err)
	return ok
}

type g3FakeKeyFile struct {
	info                        os.FileInfo
	statErr, writeErr, closeErr error
	writes                      int
	short, closed               bool
}

func (f *g3FakeKeyFile) Stat() (os.FileInfo, error) { return f.info, f.statErr }
func (f *g3FakeKeyFile) Write(p []byte) (int, error) {
	f.writes++
	if f.short {
		return 0, nil
	}
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}
func (f *g3FakeKeyFile) Close() error { f.closed = true; return f.closeErr }

type g3SizedInfo struct {
	os.FileInfo
	size int64
}

func (i g3SizedInfo) Size() int64 { return i.size }

func TestArtifactSweepSecretLoader(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX")
	}
	kp, old := filepath.Join(t.TempDir(), "Javinizer", artifactStageSecretName), artifactSweepSecretPath
	artifactSweepSecretPath = func() (string, error) { return kp, nil }
	t.Cleanup(func() { artifactSweepSecretPath = old })
	first, err := defaultArtifactSweepSecretKey()
	second, err2 := defaultArtifactSweepSecretKey()
	require.True(t, err == nil && err2 == nil && len(first) == artifactStageSecretBytes && string(first) == string(second) && mustSweepStat(t, kp).Mode().Perm() == 0o600)
	_ = os.WriteFile(kp, []byte("short"), 0o600)
	_, err = defaultArtifactSweepSecretKey()
	require.Error(t, err)
}

func TestArtifactSweepSecretLoader_PathFailure(t *testing.T) {
	old := artifactSweepSecretPath
	artifactSweepSecretPath = func() (string, error) { return "", errors.New("no cache") }
	t.Cleanup(func() { artifactSweepSecretPath = old })
	_, err := defaultArtifactSweepSecretKey()
	require.Error(t, err)
}

func TestArtifactSweepSecretLoader_FailureLegs(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldMkdir, oldRand, oldCreate := artifactSweepSecretPath, artifactSweepMkdirAll, artifactSweepRand, artifactSweepCreateKey
	t.Cleanup(func() {
		artifactSweepSecretPath, artifactSweepMkdirAll, artifactSweepRand, artifactSweepCreateKey = oldPath, oldMkdir, oldRand, oldCreate
	})
	artifactSweepSecretPath = func() (string, error) { return filepath.Join(dir, "Javinizer", artifactStageSecretName), nil }
	artifactSweepMkdirAll = func(string, os.FileMode) error { return errors.New("mkdir") }
	_, err := defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "create artifact sweep key dir")
	artifactSweepMkdirAll, artifactSweepRand = oldMkdir, func([]byte) (int, error) { return 0, errors.New("rand") }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "draw artifact sweep key")
	artifactSweepRand, artifactSweepCreateKey = oldRand, func(string) (artifactSweepKeyFile, error) { return nil, errors.New("create") }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "create artifact sweep key")
	info := mustSweepStat(t, writeSweepKeyFixture(t, []byte("fixture")))
	for _, tc := range []struct {
		file *g3FakeKeyFile
		want string
	}{
		{&g3FakeKeyFile{info: info, writeErr: errors.New("w")}, "write artifact sweep key"},
		{&g3FakeKeyFile{info: info, closeErr: errors.New("c")}, "close artifact sweep key"},
		{&g3FakeKeyFile{statErr: errors.New("s")}, "stat artifact sweep key"},
		{&g3FakeKeyFile{info: mustSweepStat(t, dir)}, "not a regular file"},
		{&g3FakeKeyFile{info: info, short: true}, "short write"},
	} {
		artifactSweepCreateKey = func(string) (artifactSweepKeyFile, error) { return tc.file, nil }
		_, err = defaultArtifactSweepSecretKey()
		require.True(t, err != nil && strings.Contains(err.Error(), tc.want) && tc.file.closed)
	}
}

func TestArtifactSweepSecretLoader_ConcurrentCreateWonKey(t *testing.T) {
	target := filepath.Join(t.TempDir(), "race", artifactStageSecretName)
	oldPath, oldPub := artifactSweepSecretPath, artifactSweepPublishKey
	t.Cleanup(func() { artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPub })
	artifactSweepSecretPath = func() (string, error) { return target, nil }
	artifactSweepPublishKey = func(src, dst string) error {
		_ = os.WriteFile(dst, []byte("0123456789abcdef0123456789abcdef"), 0o600)
		return oldPub(src, dst)
	}
	got, err := defaultArtifactSweepSecretKey()
	require.True(t, err == nil && len(got) == artifactStageSecretBytes)
}

func TestArtifactStageSealed_NegativeLegs(t *testing.T) {
	m := &artifactStageManifest{Seal: strings.Repeat("ab", 32)}
	oldKey, oldMarshal := artifactSweepSecretKey, artifactSweepMarshal
	t.Cleanup(func() { artifactSweepSecretKey, artifactSweepMarshal = oldKey, oldMarshal })
	artifactSweepSecretKey = func() ([]byte, error) { return nil, errors.New("denied") }
	assert.False(t, artifactStageSealed(m))
	artifactSweepSecretKey = oldKey
	require.NoError(t, sealArtifactStageManifest(m))
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode") }
	assert.False(t, artifactStageSealed(m))
}

func TestArtifactStageReclaimable_MalformedManifestRetained(t *testing.T) {
	assert.False(t, artifactStageReclaimable(wfMemFS(t, map[string]string{"/stage/" + artifactStageManifestName: "{bad"}), "/stage"))
}

func TestArtifactStageQuarantineName_RandFallback(t *testing.T) {
	old := artifactSweepRand
	artifactSweepRand = func([]byte) (int, error) { return 0, errors.New("rand") }
	t.Cleanup(func() { artifactSweepRand = old })
	assert.Equal(t, "/lib/x"+artifactStageQuarantineMark+"0", artifactStageQuarantineName("/lib/x"))
}

func TestArtifactCleanup_RestatedSidecarPreservesSweepAssociation(t *testing.T) {
	base := afero.NewMemMapFs()
	setSweepSeams(t, fsutil.ProcessDead, nil)
	root := seedStagingRoot(t, base, "/lib", nil)
	attempts := 0
	fs := &hookFS{
		Fs: base,
		onRename: func(o, n string) error {
			if strings.HasSuffix(o, artifactStageProofSuffix) {
				return errors.New("denied")
			}
			return base.Rename(o, n)
		},
		onRemoveAll: func(p string) error {
			attempts++
			_ = base.Remove(filepath.Join(p, artifactStageManifestName))
			return errors.New("locked")
		},
	}
	(&artifactStage{fs: fs, root: root}).cleanup()
	assert.Equal(t, artifactRemoveAttempts, attempts)
	entries, _ := afero.ReadDir(base, "/lib")
	residue := ""
	for _, e := range entries {
		if e.IsDir() && strings.Contains(e.Name(), artifactStageQuarantineMark) {
			residue = filepath.Join("/lib", e.Name())
		}
	}
	require.True(t, residue != "" && readArtifactStageProof(base, residue))
	sweepArtifactStaging(base, "/lib")
	assert.False(t, g3DirExists(t, base, residue))
}

func TestSweepSecretReadPathAndCreateValidation(t *testing.T) {
	valid := []byte(strings.Repeat("k", artifactStageSecretBytes))
	key, err := readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.True(t, err == nil && string(key) == string(valid))
	_, err = readArtifactSweepSecret(filepath.Join(t.TempDir(), artifactStageSecretName))
	require.True(t, os.IsNotExist(err))
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, append(valid, 'x')))
	require.ErrorContains(t, err, "corrupt")
	dirPath := filepath.Join(t.TempDir(), artifactStageSecretName)
	_ = os.Mkdir(dirPath, 0o700)
	_, err = readArtifactSweepSecret(dirPath)
	require.ErrorContains(t, err, "not a regular file")
	oldStat, oldRead, oldSec := artifactSweepStatKey, artifactSweepReadKey, secureArtifactSweepSecret
	t.Cleanup(func() {
		artifactSweepStatKey, artifactSweepReadKey, secureArtifactSweepSecret = oldStat, oldRead, oldSec
	})
	artifactSweepStatKey = func(*os.File) (os.FileInfo, error) { return nil, errors.New("s") }
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.ErrorContains(t, err, "stat artifact sweep key")
	artifactSweepStatKey, artifactSweepReadKey = oldStat, func(io.Reader) ([]byte, error) { return nil, errors.New("r") }
	_, err = readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
	require.ErrorContains(t, err, "read artifact sweep key")
	artifactSweepReadKey, secureArtifactSweepSecret = oldRead, nil
	p := writeSweepKeyFixture(t, []byte("fixture"))
	require.NoError(t, validateArtifactSweepSecret(p, mustSweepStat(t, p)))
	secureArtifactSweepSecret = oldSec
	t.Setenv("JAVINIZER_HOME", "")
	oldCache, oldHome := artifactSweepUserCacheDir, artifactSweepUserHomeDir
	t.Cleanup(func() { artifactSweepUserCacheDir, artifactSweepUserHomeDir = oldCache, oldHome })
	artifactSweepUserHomeDir = func() (string, error) { return "/home", nil }
	for _, c := range []struct {
		v string
		e error
	}{{"/cache", nil}, {"", errors.New("no cache")}, {"", nil}} {
		artifactSweepUserCacheDir = func() (string, error) { return c.v, c.e }
		_, err = defaultArtifactSweepSecretPath()
		require.NoError(t, err)
	}
	artifactSweepUserCacheDir, artifactSweepUserHomeDir = func() (string, error) { return "", errors.New("c") }, func() (string, error) { return "", errors.New("h") }
	_, err = defaultArtifactSweepSecretPath()
	require.Error(t, err)
}

func TestArtifactSweepSecretCreate_RevalidatePublishedKey(t *testing.T) {
	for _, replaced := range []bool{true, false} {
		kp, oldPath, oldPub := filepath.Join(t.TempDir(), artifactStageSecretName), artifactSweepSecretPath, artifactSweepPublishKey
		artifactSweepSecretPath = func() (string, error) { return kp, nil }
		artifactSweepPublishKey = func(src, dst string) error {
			_ = oldPub(src, dst)
			_ = os.Remove(dst)
			if replaced {
				_ = os.WriteFile(dst, make([]byte, artifactStageSecretBytes), 0o600)
			}
			return nil
		}
		_, err := defaultArtifactSweepSecretKey()
		artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPub
		require.Error(t, err)
	}
}

func TestSweepArtifactStagingRetentionAndFaults(t *testing.T) {
	setSweepSeams(t, fsutil.ProcessDead, nil)
	for _, seal := range []string{"", strings.Repeat("ab", 32), "abcd", strings.Repeat("zz", 32)} {
		fs := afero.NewMemMapFs()
		root, _ := afero.TempDir(fs, "/lib", artifactStageDirPrefix)
		host, _ := os.Hostname()
		body, _ := json.Marshal(&artifactStageManifest{Version: artifactStageManifestVer, Token: artifactStageManifestToken(root), PID: os.Getpid(), Hostname: host, CreatedAt: time.Now().UTC(), CompletedUnixNano: 1, Seal: seal})
		_ = afero.WriteFile(fs, filepath.Join(root, artifactStageManifestName), body, 0o600)
		sweepArtifactStaging(fs, "/lib")
		assert.True(t, g3DirExists(t, fs, root))
	}
	fs, root := afero.NewMemMapFs(), "/stage/"+artifactStageDirPrefix+"unsealed"
	_ = fs.MkdirAll(root, 0o755)
	oldKey := artifactSweepSecretKey
	artifactSweepSecretKey = func() ([]byte, error) { return nil, errors.New("denied") }
	writeArtifactStageManifest(fs, root)
	artifactSweepSecretKey = oldKey
	assert.False(t, artifactStageManifestReclaimable(fs, root))
	now, past := time.Now(), time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		mut   func(*artifactStageManifest)
		live  fsutil.ProcessLiveness
		probe *time.Time
	}{
		{func(m *artifactStageManifest) { m.ProcessStartUnixNano = past.UnixNano() }, fsutil.ProcessAlive, &past},
		{func(m *artifactStageManifest) { m.ProcessStartUnixNano = past.UnixNano() }, fsutil.ProcessAlive, nil},
		{nil, fsutil.ProcessUnknown, &now},
		{func(m *artifactStageManifest) { m.ProcessStartUnixNano = 0 }, fsutil.ProcessAlive, &now},
		{func(m *artifactStageManifest) { m.Hostname = "other" }, fsutil.ProcessDead, &now},
		{func(m *artifactStageManifest) { m.Version = 99 }, fsutil.ProcessDead, &now},
		{func(m *artifactStageManifest) { m.PID = 0 }, fsutil.ProcessDead, &now},
		{func(m *artifactStageManifest) { m.Token = "diff" }, fsutil.ProcessDead, &now},
	} {
		mfs := afero.NewMemMapFs()
		r := seedStagingRoot(t, mfs, "/lib", tc.mut)
		setSweepSeams(t, tc.live, tc.probe)
		sweepArtifactStaging(mfs, "/lib")
		assert.True(t, g3DirExists(t, mfs, r))
	}
	sweepArtifactStaging(afero.NewMemMapFs(), "/missing")
	sweepArtifactStaging(nil, "/lib")
	sweepArtifactStaging(afero.NewMemMapFs(), " ")
	start := time.Now().Add(-time.Minute)
	oldHost, oldStart, oldMarshal := artifactSweepHostname, artifactSweepStartTime, artifactSweepMarshal
	t.Cleanup(func() {
		artifactSweepHostname, artifactSweepStartTime, artifactSweepMarshal = oldHost, oldStart, oldMarshal
	})
	artifactSweepHostname, artifactSweepStartTime = func() (string, error) { return "test-host", nil }, func(int) *time.Time { return &start }
	wfs, wr := afero.NewMemMapFs(), "/stage/"+artifactStageDirPrefix+"tok9"
	_ = wfs.MkdirAll(wr, 0o755)
	writeArtifactStageManifest(wfs, wr)
	writeArtifactStageProof(wfs, "/lib/absent")
	wfWrite(t, wfs, "/lib/broken/"+artifactStageManifestName, "{no")
	writeArtifactStageProof(wfs, "/lib/broken")
	seeded := seedStagingRoot(t, wfs, "/lib", func(m *artifactStageManifest) { m.CompletedUnixNano = 1 })
	writeArtifactStageProof(wfs, seeded)
	writeArtifactStageProof(&hookFS{Fs: wfs, onOpenFile: func(n string, fl int, perm os.FileMode) (afero.File, error) {
		if fl&(os.O_WRONLY|os.O_CREATE|os.O_APPEND) != 0 {
			return nil, errors.New("denied")
		}
		return wfs.OpenFile(n, fl, perm)
	}}, seeded)
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode") }
	writeArtifactStageManifest(wfs, "/stage")
	writeArtifactStageProof(wfs, seeded)
	artifactSweepMarshal = oldMarshal
	setSweepSeams(t, fsutil.ProcessDead, nil)
	b1, b2, b3, b4 := afero.NewMemMapFs(), afero.NewMemMapFs(), afero.NewMemMapFs(), afero.NewMemMapFs()
	r1, r2, r3, r4 := seedStagingRoot(t, b1, "/lib", nil), seedStagingRoot(t, b2, "/lib", nil), seedStagingRoot(t, b3, "/library", nil), seedStagingRoot(t, b4, "/lib", nil)
	sweepArtifactStaging(&hookFS{Fs: b1, onRemoveAll: func(string) error { return errors.New("sharing") }}, "/lib")
	sweepArtifactStaging(&hookFS{Fs: b2, onRename: func(string, string) error { return errors.New("denied") }}, "/lib")
	(&artifactStage{fs: &hookFS{Fs: b3, onRename: func(o, n string) error {
		if o == r3 {
			return errors.New("denied")
		}
		return b3.Rename(o, n)
	}}, root: r3}).cleanup()
	sweepArtifactStaging(b3, "/library")
	replanted := false
	sweepArtifactStaging(&hookFS{Fs: b4, onRename: func(o, n string) error {
		if err := b4.Rename(o, n); err != nil {
			return err
		}
		if !replanted && filepath.Clean(o) == filepath.Clean(r4) {
			replanted = true
			wfWrite(t, b4, filepath.Join(o, "foreign.bin"), "f")
		}
		return nil
	}}, "/lib")
	assert.True(t, !g3DirExists(t, b1, r1) && g3DirExists(t, b2, r2) && !g3DirExists(t, b3, r3) && g3DirExists(t, b4, r4))
	for _, tc := range []struct{ fireOn, wantCalls int }{{4, 6}, {7, 7}} {
		bm := afero.NewMemMapFs()
		rm := seedStagingRoot(t, bm, "/lib", nil)
		q := artifactStageQuarantineName(rm)
		_ = bm.Rename(rm, q)
		calls := 0
		sweepArtifactStaging(&hookLstaterFS{hookFS: hookFS{Fs: bm}, onLstat: func(name string) (os.FileInfo, bool, error) {
			info, err := bm.Stat(name)
			if filepath.Clean(name) == filepath.Clean(q) {
				if calls++; err == nil && calls == tc.fireOn {
					info = g3SizedInfo{info, info.Size() + 4096}
				}
				return info, true, err
			}
			return info, false, err
		}}, "/lib")
		assert.True(t, calls == tc.wantCalls && g3DirExists(t, bm, q))
	}
	if runtime.GOOS != "windows" {
		bo, parent := afero.NewOsFs(), t.TempDir()
		seedStagingRoot(t, bo, parent, nil)
		done := false
		swap := func(name string) {
			if done || !strings.HasSuffix(strings.SplitN(name, ".jv-stage.", 2)[0], artifactStageProofSuffix) {
				return
			}
			done = true
			r := strings.TrimSuffix(name, artifactStageProofSuffix)
			near := r + ".swapside"
			_ = bo.MkdirAll(near, 0o755)
			_ = afero.WriteFile(bo, filepath.Join(near, "foreign.bin"), []byte("f"), 0o644)
			_ = bo.RemoveAll(r)
			_ = bo.Rename(near, r)
		}
		sweepArtifactStaging(&hookLstaterFS{
			hookFS: hookFS{Fs: bo, onOpen: func(n string) (afero.File, error) {
				f, e := bo.Open(n)
				if e == nil {
					swap(n)
				}
				return f, e
			}},
			onLstat: func(n string) (os.FileInfo, bool, error) { swap(n); return bo.(afero.Lstater).LstatIfPossible(n) },
		}, parent)
	}
	bf, parent := afero.NewOsFs(), t.TempDir()
	rf := seedStagingRoot(t, bf, parent, nil)
	qf := artifactStageQuarantineName(rf)
	_ = bf.Rename(rf, qf)
	opened, probes, removals := false, 0, 0
	sweepArtifactStaging(&hookLstaterFS{
		hookFS: hookFS{
			Fs: bf,
			onOpen: func(p string) (afero.File, error) {
				opened = opened || p == artifactStageProofPath(qf)
				return bf.Open(p)
			},
			onRemoveAll: func(p string) error { removals++; return bf.RemoveAll(p) },
		},
		onLstat: func(p string) (os.FileInfo, bool, error) {
			if filepath.Clean(p) == filepath.Clean(qf) && opened {
				if probes++; probes == 2 {
					return nil, false, errors.New("unavail")
				}
			}
			return bf.(afero.Lstater).LstatIfPossible(p)
		},
	}, parent)
	assert.True(t, probes == 2 && removals == 0)
	sweepArtifactStaging(bf, parent)
	assert.False(t, g3DirExists(t, bf, qf))
}
