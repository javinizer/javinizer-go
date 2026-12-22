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

// artifactStageTestSecret pins the package-wide sweep key: sweep tests run
// almost entirely on virtual filesystems and must never create or read a
// key in the developer's real cache dir.
var artifactStageTestSecret = []byte("0123456789abcdef-ARTIFACT-SWEEP-KEY")

func TestMain(m *testing.M) {
	old := artifactSweepSecretKey
	artifactSweepSecretKey = func() ([]byte, error) { return artifactStageTestSecret, nil }
	code := m.Run()
	artifactSweepSecretKey = old
	os.Exit(code)
}

// forgedStageRoot plants the finding's attack shape byte-for-byte: a
// staging-named directory whose manifest restates every publicly observable
// evidence field — the token derived from the directory name, the local
// hostname, a positive PID, and a nonzero completed stamp — without (or with
// an invalid) ownership seal.
func forgedStageRoot(t *testing.T, fs afero.Fs, parent string, mutate func(*artifactStageManifest)) string {
	t.Helper()
	root, err := afero.TempDir(fs, parent, artifactStageDirPrefix)
	require.NoError(t, err)
	host, _ := os.Hostname()
	manifest := artifactStageManifest{
		Version:           artifactStageManifestVer,
		Token:             artifactStageManifestToken(root),
		PID:               os.Getpid(),
		Hostname:          host,
		CreatedAt:         time.Now().UTC(),
		CompletedUnixNano: time.Now().UTC().UnixNano(),
	}
	if mutate != nil {
		mutate(&manifest)
	}
	body, err := json.Marshal(&manifest)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, artifactStageManifestName), body, 0o600))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, "payload.bin"), []byte("never-javinizer-bytes"), 0o644))
	return root
}

// A forged manifest carrying every convincing field — valid token derived
// from the directory name, the local hostname, a positive PID, a nonzero
// completed stamp — must NOT authorize recursive deletion: without the local
// secret the seal cannot be minted, so the tree is retained.
func TestSweepArtifactStaging_ForgedCompleteManifestRetained(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*artifactStageManifest)
	}{
		{name: "no seal at all", mutate: nil},
		{name: "garbage seal", mutate: func(m *artifactStageManifest) { m.Seal = strings.Repeat("ab", 32) }},
		{name: "truncated seal", mutate: func(m *artifactStageManifest) { m.Seal = "abcd" }},
		{name: "non-hex seal", mutate: func(m *artifactStageManifest) { m.Seal = strings.Repeat("zz", 32) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			setSweepSeams(t, fsutil.ProcessDead, nil)
			root := forgedStageRoot(t, fs, "/lib", tc.mutate)

			assert.False(t, artifactStageManifestReclaimable(fs, root), "the forged manifest fails the seal gate")
			sweepArtifactStaging(fs, "/lib")

			exists, err := afero.DirExists(fs, root)
			require.NoError(t, err)
			assert.True(t, exists, "a staged tree Javinizer cannot authenticate is retained, never swept")
			payload, perr := afero.ReadFile(fs, filepath.Join(root, "payload.bin"))
			require.NoError(t, perr)
			assert.Equal(t, "never-javinizer-bytes", string(payload), "foreign payload untouched")
		})
	}
}

// Fail-closed availability: when the secret cannot be loaded, manifests are
// still written (debug evidence) but UNSEALED, and sweeps retain them.
func TestSweepArtifactStaging_UnavailableKeyNeverBlocksApply(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/stage", 0o755))
	old := artifactSweepSecretKey
	artifactSweepSecretKey = func() ([]byte, error) { return nil, errors.New("key store denied") }
	t.Cleanup(func() { artifactSweepSecretKey = old })

	root := "/stage/" + artifactStageDirPrefix + "unsealed"
	require.NoError(t, fs.MkdirAll(root, 0o755))
	assert.NotPanics(t, func() { writeArtifactStageManifest(fs, root) }, "sealing failure never blocks the apply")

	body, err := afero.ReadFile(fs, filepath.Join(root, artifactStageManifestName))
	require.NoError(t, err, "the manifest is still written as debug evidence")
	var manifest artifactStageManifest
	require.NoError(t, json.Unmarshal(body, &manifest))
	assert.Empty(t, manifest.Seal, "no seal without the key")

	// The same unavailable-key verifier then retains the tree.
	assert.False(t, artifactStageManifestReclaimable(fs, root))
}

// The default loader creates the key file with owner-only permissions under
// the redirected cache dir, reuses it across calls, shares it with a
// pre-created sibling (the O_EXCL collision leg), and refuses corrupt files.
func TestArtifactSweepSecretLoader(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("0600 permission assertions are POSIX-specific")
	}
	dir := t.TempDir()
	old := artifactSweepSecretPath
	artifactSweepSecretPath = func() (string, error) { return filepath.Join(dir, "Javinizer", artifactStageSecretName), nil }
	t.Cleanup(func() { artifactSweepSecretPath = old })

	first, err := defaultArtifactSweepSecretKey()
	require.NoError(t, err)
	require.Len(t, first, artifactStageSecretBytes)
	info, err := os.Stat(filepath.Join(dir, "Javinizer", artifactStageSecretName))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "the key file is owner-only")

	second, err := defaultArtifactSweepSecretKey()
	require.NoError(t, err)
	assert.Equal(t, first, second, "the key is durable across processes")

	// Corrupt key: never derive authority from a degraded secret.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Javinizer", artifactStageSecretName), []byte("short"), 0o600))
	_, err = defaultArtifactSweepSecretKey()
	require.Error(t, err, "a corrupt key file is a hard failure, never a seal")
}

func TestArtifactSweepSecretLoader_PathFailure(t *testing.T) {
	old := artifactSweepSecretPath
	artifactSweepSecretPath = func() (string, error) { return "", errors.New("no cache dir") }
	t.Cleanup(func() { artifactSweepSecretPath = old })
	_, err := defaultArtifactSweepSecretKey()
	require.Error(t, err)
}

func writeSweepKeyFixture(t *testing.T, body []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), artifactStageSecretName)
	require.NoError(t, os.WriteFile(path, body, 0o600))
	return path
}

func TestReadArtifactSweepSecret_Validation(t *testing.T) {
	valid := []byte(strings.Repeat("k", artifactStageSecretBytes))

	t.Run("valid key", func(t *testing.T) {
		key, err := readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
		require.NoError(t, err)
		require.Equal(t, valid, key)
	})

	t.Run("missing key keeps not-exist classification", func(t *testing.T) {
		_, err := readArtifactSweepSecret(filepath.Join(t.TempDir(), artifactStageSecretName))
		require.True(t, os.IsNotExist(err))
	})

	t.Run("oversized key is corrupt", func(t *testing.T) {
		_, err := readArtifactSweepSecret(writeSweepKeyFixture(t, append(valid, 'x')))
		require.ErrorContains(t, err, "corrupt")
	})

	t.Run("directory is refused", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), artifactStageSecretName)
		require.NoError(t, os.Mkdir(path, 0o700))
		_, err := readArtifactSweepSecret(path)
		require.ErrorContains(t, err, "not a regular file")
	})

	t.Run("stat failure", func(t *testing.T) {
		old := artifactSweepStatKey
		t.Cleanup(func() { artifactSweepStatKey = old })
		artifactSweepStatKey = func(*os.File) (os.FileInfo, error) { return nil, errors.New("stat denied") }
		_, err := readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
		require.ErrorContains(t, err, "stat artifact sweep key")
	})

	t.Run("read failure", func(t *testing.T) {
		old := artifactSweepReadKey
		t.Cleanup(func() { artifactSweepReadKey = old })
		artifactSweepReadKey = func(io.Reader) ([]byte, error) { return nil, errors.New("read denied") }
		_, err := readArtifactSweepSecret(writeSweepKeyFixture(t, valid))
		require.ErrorContains(t, err, "read artifact sweep key")
	})
}

func TestArtifactSweepSecretCreate_RevalidatePublishedKey(t *testing.T) {
	for _, change := range []string{"replaced", "removed"} {
		t.Run(change, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), artifactStageSecretName)
			oldPath, oldPublish := artifactSweepSecretPath, artifactSweepPublishKey
			t.Cleanup(func() { artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPublish })
			artifactSweepSecretPath = func() (string, error) { return path, nil }
			artifactSweepPublishKey = func(src, dst string) error {
				require.NoError(t, oldPublish(src, dst))
				require.NoError(t, os.Remove(dst))
				if change == "replaced" {
					require.NoError(t, os.WriteFile(dst, make([]byte, artifactStageSecretBytes), 0o600))
				}
				return nil
			}
			key, err := defaultArtifactSweepSecretKey()
			require.Error(t, err)
			require.Nil(t, key)
			if change == "replaced" {
				require.ErrorContains(t, err, "changed during creation")
				body, err := os.ReadFile(path)
				require.NoError(t, err)
				require.Equal(t, make([]byte, artifactStageSecretBytes), body, "never remove replacement")
			}
		})
	}
}

func TestValidateArtifactSweepSecret_UnsetPlatformPolicy(t *testing.T) {
	old := secureArtifactSweepSecret
	t.Cleanup(func() { secureArtifactSweepSecret = old })
	secureArtifactSweepSecret = nil
	path := writeSweepKeyFixture(t, []byte("fixture"))
	require.NoError(t, validateArtifactSweepSecret(path, mustSweepStat(t, path)))
}

func TestDefaultArtifactSweepSecretPath_Legs(t *testing.T) {
	t.Setenv("JAVINIZER_HOME", "")
	// happy path: cache dir answers
	oldCache, oldHome := artifactSweepUserCacheDir, artifactSweepUserHomeDir
	t.Cleanup(func() { artifactSweepUserCacheDir, artifactSweepUserHomeDir = oldCache, oldHome })

	artifactSweepUserCacheDir = func() (string, error) { return "/cache", nil }
	artifactSweepUserHomeDir = func() (string, error) { return "/home", nil }
	got, err := defaultArtifactSweepSecretPath()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/cache", "Javinizer", artifactStageSecretName), got)

	// cache-dir lookup fails -> home fallback
	artifactSweepUserCacheDir = func() (string, error) { return "", errors.New("no cache dir") }
	got, err = defaultArtifactSweepSecretPath()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join("/home", ".javinizer", "Javinizer", artifactStageSecretName), got)

	// cache dir empty -> home fallback also exercised
	artifactSweepUserCacheDir = func() (string, error) { return "", nil }
	got, err = defaultArtifactSweepSecretPath()
	require.NoError(t, err)
	want := filepath.Join("/home", ".javinizer", "Javinizer", artifactStageSecretName)
	assert.Equal(t, want, got, "home fallback joins under the OS-local separator form")

	// both fail -> wrapped composite error
	artifactSweepUserCacheDir = func() (string, error) { return "", errors.New("cache gone") }
	artifactSweepUserHomeDir = func() (string, error) { return "", errors.New("home gone") }
	_, err = defaultArtifactSweepSecretPath()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cache gone")
	assert.Contains(t, err.Error(), "home gone")
}

type fakeKeyFile struct {
	info     os.FileInfo
	statErr  error
	writes   int
	short    bool
	writeErr error
	closeErr error
	closed   bool
}

func (f *fakeKeyFile) Stat() (os.FileInfo, error) { return f.info, f.statErr }

func (f *fakeKeyFile) Write(p []byte) (int, error) {
	f.writes++
	if f.short {
		return 0, nil
	}
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}

func (f *fakeKeyFile) Close() error {
	f.closed = true
	return f.closeErr
}

func TestArtifactSweepSecretLoader_FailureLegs(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "Javinizer", artifactStageSecretName)
	fresh := func() (string, error) { return target, nil }

	oldPath, oldMkdir, oldRand, oldCreate := artifactSweepSecretPath, artifactSweepMkdirAll, artifactSweepRand, artifactSweepCreateKey
	t.Cleanup(func() {
		artifactSweepSecretPath, artifactSweepMkdirAll, artifactSweepRand, artifactSweepCreateKey = oldPath, oldMkdir, oldRand, oldCreate
	})

	// mkdirAll failure
	artifactSweepSecretPath = fresh
	artifactSweepMkdirAll = func(string, os.FileMode) error { return errors.New("mkdir denied") }
	_, err := defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "create artifact sweep key dir")

	// rand draw failure
	artifactSweepMkdirAll = oldMkdir
	require.NoError(t, os.RemoveAll(dir))
	require.NoError(t, os.MkdirAll(dir, 0o755))
	artifactSweepRand = func(b []byte) (int, error) { return 0, errors.New("entropy denied") }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "draw artifact sweep key")

	// generic create failure (not IsExist)
	artifactSweepRand = oldRand
	artifactSweepCreateKey = func(string) (artifactSweepKeyFile, error) { return nil, errors.New("create denied") }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "create artifact sweep key")

	fixture := writeSweepKeyFixture(t, []byte("fixture"))
	info, err := os.Stat(fixture)
	require.NoError(t, err)

	// write failure — handle is closed on the way out
	writeFail := &fakeKeyFile{info: info, writeErr: errors.New("write denied")}
	artifactSweepCreateKey = func(string) (artifactSweepKeyFile, error) { return writeFail, nil }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "write artifact sweep key")
	assert.True(t, writeFail.closed, "failed write still closes the handle")

	// close failure
	closeFail := &fakeKeyFile{info: info, closeErr: errors.New("close denied")}
	artifactSweepCreateKey = func(string) (artifactSweepKeyFile, error) { return closeFail, nil }
	_, err = defaultArtifactSweepSecretKey()
	require.ErrorContains(t, err, "close artifact sweep key")

	for _, test := range []struct {
		name string
		file *fakeKeyFile
		want string
	}{
		{"stat", &fakeKeyFile{statErr: errors.New("stat denied")}, "stat artifact sweep key"},
		{"nonregular", &fakeKeyFile{info: mustSweepStat(t, dir)}, "not a regular file"},
		{"short write", &fakeKeyFile{info: info, short: true}, "short write"},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactSweepCreateKey = func(string) (artifactSweepKeyFile, error) { return test.file, nil }
			key, err := defaultArtifactSweepSecretKey()
			require.ErrorContains(t, err, test.want)
			require.Nil(t, key)
			require.True(t, test.file.closed)
			if test.name != "short write" {
				require.Zero(t, test.file.writes)
			}
		})
	}
}

func TestArtifactSweepSecretLoader_ConcurrentCreateWonKey(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "race", artifactStageSecretName)

	oldPath, oldPublish := artifactSweepSecretPath, artifactSweepPublishKey
	t.Cleanup(func() { artifactSweepSecretPath, artifactSweepPublishKey = oldPath, oldPublish })
	artifactSweepSecretPath = func() (string, error) { return target, nil }
	artifactSweepPublishKey = func(src, dst string) error {
		winner := []byte("0123456789abcdef0123456789abcdef")
		_ = os.WriteFile(dst, winner, 0o600)
		return oldPublish(src, dst)
	}
	got, err := defaultArtifactSweepSecretKey()
	require.NoError(t, err)
	assert.Len(t, got, artifactStageSecretBytes, "the concurrent winner's key is what every process uses")
}

func TestArtifactStageSealed_NegativeLegs(t *testing.T) {
	manifest := &artifactStageManifest{Seal: strings.Repeat("ab", 32)}

	oldKey, oldMarshal := artifactSweepSecretKey, artifactSweepMarshal
	t.Cleanup(func() { artifactSweepSecretKey, artifactSweepMarshal = oldKey, oldMarshal })

	// key load failure -> false
	artifactSweepSecretKey = func() ([]byte, error) { return nil, errors.New("key store denied") }
	assert.False(t, artifactStageSealed(manifest))
	artifactSweepSecretKey = oldKey

	require.NoError(t, sealArtifactStageManifest(manifest), "seal with the pinned test key")
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode denied") }
	assert.False(t, artifactStageSealed(manifest))
}

func mustSweepStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info
}

func newFailRemoveAllFS(base afero.Fs, failures int) (afero.Fs, *int) {
	attempts := 0
	return &hookFS{
		Fs: base,
		onRemoveAll: func(p string) error {
			attempts++
			if attempts <= failures {
				return errors.New("sharing violation")
			}
			return base.RemoveAll(p)
		},
	}, &attempts
}

func setSweepSeams(t *testing.T, liveness fsutil.ProcessLiveness, start *time.Time) {
	t.Helper()
	host, _ := os.Hostname()
	oldHost, oldLive, oldStart, oldSleep := artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep
	artifactSweepHostname = func() (string, error) { return host, nil }
	artifactSweepLiveness = func(int) fsutil.ProcessLiveness { return liveness }
	artifactSweepStartTime = func(int) *time.Time { return start }
	artifactSweepSleep = func(time.Duration) {}
	t.Cleanup(func() {
		artifactSweepHostname, artifactSweepLiveness, artifactSweepStartTime, artifactSweepSleep = oldHost, oldLive, oldStart, oldSleep
	})
}

func seedStagingRoot(t *testing.T, fs afero.Fs, parent string, mutate func(*artifactStageManifest)) string {
	t.Helper()
	root, err := afero.TempDir(fs, parent, artifactStageDirPrefix)
	require.NoError(t, err)
	pid := os.Getpid()
	host, _ := os.Hostname()
	manifest := artifactStageManifest{Version: artifactStageManifestVer, Token: artifactStageManifestToken(root), PID: pid, Hostname: host, CreatedAt: time.Now().UTC(), Directory: artifactStageDirectoryProofFromIdentity(artifactStageDirectoryIdentity(fs, root))}
	if mutate != nil {
		mutate(&manifest)
	}
	// Seeding rides the production seal (finding ntCe1): sweep authority comes
	// from the MAC over exactly these fields, so a legitimately-owned test
	// tree is one sealed with the test key (TestMain pins it), while the
	// forge tests hand-write unsealed manifests to prove retention.
	require.NoError(t, sealArtifactStageManifest(&manifest))
	body, err := json.Marshal(&manifest)
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, artifactStageManifestName), body, 0o600))
	require.NoError(t, fs.MkdirAll(filepath.Join(root, ".source"), 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.Join(root, ".source", "MIRD-281.mp4"), []byte("payload"), 0o644))
	return root
}

func TestSweepArtifactStaging_LiveOwnerRetained(t *testing.T) {
	fs := afero.NewMemMapFs()
	start := time.Now().Add(-time.Minute)
	root := seedStagingRoot(t, fs, "/lib", func(m *artifactStageManifest) { m.ProcessStartUnixNano = start.UnixNano() })
	setSweepSeams(t, fsutil.ProcessAlive, &start)

	sweepArtifactStaging(fs, "/lib")

	exists, _ := afero.DirExists(fs, root)
	assert.True(t, exists, "live owner with matching start time must be retained")
}

func TestSweepArtifactStaging_RetainsUnverifiable(t *testing.T) {
	start := time.Now()
	testCases := []struct {
		name     string
		mutate   func(*artifactStageManifest)
		liveness fsutil.ProcessLiveness
	}{
		{"unprobeable owner", nil, fsutil.ProcessUnknown},
		{"live owner no start time", func(m *artifactStageManifest) { m.ProcessStartUnixNano = 0 }, fsutil.ProcessAlive},
		{"foreign hostname", func(m *artifactStageManifest) { m.Hostname = "other-host" }, fsutil.ProcessDead},
		{"wrong version", func(m *artifactStageManifest) { m.Version = 99 }, fsutil.ProcessDead},
		{"zero pid", func(m *artifactStageManifest) { m.PID = 0 }, fsutil.ProcessDead},
		{"token mismatch", func(m *artifactStageManifest) { m.Token = "different" }, fsutil.ProcessDead},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			root := seedStagingRoot(t, fs, "/lib", tc.mutate)
			setSweepSeams(t, tc.liveness, &start)

			sweepArtifactStaging(fs, "/lib")

			exists, _ := afero.DirExists(fs, root)
			assert.True(t, exists, "unverifiable staging roots are always retained")
		})
	}
}

func TestWriteArtifactStageManifest_Roundtrip(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/stage", 0o755))
	start := time.Now().Add(-time.Minute)
	oldHost, oldStart := artifactSweepHostname, artifactSweepStartTime
	artifactSweepHostname = func() (string, error) { return "test-host", nil }
	artifactSweepStartTime = func(int) *time.Time { return &start }
	t.Cleanup(func() { artifactSweepHostname, artifactSweepStartTime = oldHost, oldStart })

	root := "/stage/" + artifactStageDirPrefix + "tok9"
	require.NoError(t, fs.MkdirAll(root, 0o755))
	writeArtifactStageManifest(fs, root)

	body, err := afero.ReadFile(fs, filepath.Join(root, artifactStageManifestName))
	require.NoError(t, err)
	var manifest artifactStageManifest
	require.NoError(t, json.Unmarshal(body, &manifest))
	assert.Equal(t, "tok9", manifest.Token)
	assert.Equal(t, "test-host", manifest.Hostname)
	assert.Equal(t, os.Getpid(), manifest.PID)
	assert.Equal(t, start.UnixNano(), manifest.ProcessStartUnixNano)
}

func TestWriteArtifactStageManifest_MarshalFailureWarnsOnly(t *testing.T) {
	fs := afero.NewMemMapFs()
	old := artifactSweepMarshal
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode denied") }
	t.Cleanup(func() { artifactSweepMarshal = old })
	require.NoError(t, fs.MkdirAll("/stage", 0o755))
	assert.NotPanics(t, func() { writeArtifactStageManifest(fs, "/stage") })
}

func newFailWriteFileFS(base afero.Fs) afero.Fs {
	return &hookFS{
		Fs: base,
		onOpenFile: func(name string, flag int, perm os.FileMode) (afero.File, error) {
			if flag&(os.O_WRONLY|os.O_CREATE|os.O_APPEND) != 0 {
				return nil, errors.New("write denied")
			}
			return base.OpenFile(name, flag, perm)
		},
	}
}

func TestArtifactStageReclaimable_MalformedManifestRetained(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/stage", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/stage/"+artifactStageManifestName, []byte("{not json"), 0o600))
	assert.False(t, artifactStageReclaimable(fs, "/stage"))
}

func TestSweepArtifactStaging_LiveOwnerNilProbeStartRetained(t *testing.T) {
	fs := afero.NewMemMapFs()
	recorded := time.Now().Add(-time.Hour)
	root := seedStagingRoot(t, fs, "/lib", func(m *artifactStageManifest) { m.ProcessStartUnixNano = recorded.UnixNano() })
	setSweepSeams(t, fsutil.ProcessAlive, nil)

	sweepArtifactStaging(fs, "/lib")

	exists, _ := afero.DirExists(fs, root)
	assert.True(t, exists, "live owner without probeable start time is retained")
}

func TestSweepArtifactStaging_MissingParentIgnored(t *testing.T) {
	fs := afero.NewMemMapFs()
	assert.NotPanics(t, func() { sweepArtifactStaging(fs, "/does/not/exist") })
	assert.NotPanics(t, func() { sweepArtifactStaging(nil, "/lib") })
	assert.NotPanics(t, func() { sweepArtifactStaging(fs, "  ") })
}

func TestArtifactStageQuarantineName_RandFallback(t *testing.T) {
	old := artifactSweepRand
	artifactSweepRand = func([]byte) (int, error) { return 0, errors.New("entropy denied") }
	t.Cleanup(func() { artifactSweepRand = old })
	assert.Equal(t, "/lib/x"+artifactStageQuarantineMark+"0", artifactStageQuarantineName("/lib/x"))
}

func TestSweepArtifactStaging_RetainedWhenDeleteKeepsFailing(t *testing.T) {
	base := afero.NewMemMapFs()
	setSweepSeams(t, fsutil.ProcessDead, nil)
	root := seedStagingRoot(t, base, "/lib", nil)
	fsy, _ := newFailRemoveAllFS(base, 100)

	sweepArtifactStaging(fsy, "/lib")

	entries, rerr := afero.ReadDir(base, "/lib")
	require.NoError(t, rerr)
	remaining := []string{}
	for _, e := range entries {
		if e.IsDir() {
			remaining = append(remaining, e.Name())
		}
	}
	require.Len(t, remaining, 1, "unremovable root is retained (quarantined) for a later sweep")
	assert.Contains(t, remaining[0], artifactStageQuarantineMark)
	exists, _ := afero.DirExists(base, root)
	assert.False(t, exists, "ownership claimed via quarantine rename")
}

func TestSweepArtifactStaging_RetainedWhenClaimRenameFails(t *testing.T) {
	base := afero.NewMemMapFs()
	root := seedStagingRoot(t, base, "/lib", nil)
	setSweepSeams(t, fsutil.ProcessDead, nil)

	fs := &hookFS{
		Fs:       base,
		onRename: func(string, string) error { return errors.New("quarantine claim denied") },
	}
	sweepArtifactStaging(fs, "/lib")

	exists, _ := afero.DirExists(base, root)
	assert.True(t, exists, "a failed claim rename retains the root untouched")
}

// Proof sidecar writer has silent no-op legs: missing manifest or unreadable,
// unwritable sidecar; nothing may panic.
func TestWriteArtifactStageProofSilentLegs(t *testing.T) {
	fs := afero.NewMemMapFs()
	assert.NotPanics(t, func() { writeArtifactStageProof(fs, "/lib/absent") }, "missing manifest no-op")
	require.NoError(t, fs.MkdirAll("/lib/broken", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/lib/broken/"+artifactStageManifestName, []byte("{no"), 0o600))
	assert.NotPanics(t, func() { writeArtifactStageProof(fs, "/lib/broken") }, "broken manifest no-op")
	root := seedStagingRoot(t, fs, "/lib", func(m *artifactStageManifest) { m.CompletedUnixNano = time.Now().UnixNano() })
	writeArtifactStageProof(fs, root)
	ok, _ := afero.Exists(fs, artifactStageProofPath(root))
	require.True(t, ok, "valid manifest mirrors a proof")

	// unwritable sidecar logs but never fails
	fsy := newFailWriteFileFS(fs)
	assert.NotPanics(t, func() { writeArtifactStageProof(fsy, root) })

	old := artifactSweepMarshal
	artifactSweepMarshal = func(any) ([]byte, error) { return nil, errors.New("encode denied") }
	t.Cleanup(func() { artifactSweepMarshal = old })
	assert.NotPanics(t, func() { writeArtifactStageProof(fs, root) })
}

// proofCarryDenyFS refuses renames of the ownership sidecar (Windows/SMB-style
// carry failure) while every other filesystem operation passes through.
func artifactMarkerDestinationForTest(name string) string {
	return strings.SplitN(name, ".jv-stage.", 2)[0]
}

func newProofCarryDenyFS(base afero.Fs) afero.Fs {
	return &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if strings.HasSuffix(oldname, artifactStageProofSuffix) {
				return errors.New("proof carry denied")
			}
			return base.Rename(oldname, newname)
		},
	}
}

type proofWitness struct {
	fs           afero.Fs
	attempts     int
	missingProof []string
}

func newProofWitnessRemoveAllFS(base afero.Fs, manifestThenRefuse bool) *proofWitness {
	w := &proofWitness{}
	w.fs = &hookFS{
		Fs: base,
		onRemoveAll: func(path string) error {
			w.attempts++
			if ok, _ := afero.Exists(base, artifactStageProofPath(path)); !ok {
				w.missingProof = append(w.missingProof, path)
			}
			if manifestThenRefuse {
				_ = base.Remove(filepath.Join(path, artifactStageManifestName))
				return errors.New("locked payload refuses removal")
			}
			return base.RemoveAll(path)
		},
	}
	return w
}

func quarantineResidue(t *testing.T, fs afero.Fs, parent string) string {
	t.Helper()
	entries, err := afero.ReadDir(fs, parent)
	require.NoError(t, err)
	residue := ""
	for _, e := range entries {
		if e.IsDir() && strings.Contains(e.Name(), artifactStageQuarantineMark) {
			require.Empty(t, residue, "at most one quarantined residue")
			residue = filepath.Join(parent, e.Name())
		}
	}
	return residue
}

// End-to-end codex scenario: the carry rename fails after a successful
// quarantine, the restated sidecar rides out a partial RemoveAll that consumes
// the in-tree manifest, and the next sweep still associates the residue with
// this owner through the recreated proof and reclaims it.
func TestArtifactCleanup_RestatedSidecarPreservesSweepAssociation(t *testing.T) {
	base := afero.NewMemMapFs()
	setSweepSeams(t, fsutil.ProcessDead, nil)
	root := seedStagingRoot(t, base, "/lib", nil)
	witness := newProofWitnessRemoveAllFS(base, true)
	stage := &artifactStage{fs: newProofCarryDenyFS(witness.fs), root: root}

	stage.cleanup()

	assert.Equal(t, artifactRemoveAttempts, witness.attempts, "removal retried to exhaustion")
	assert.Empty(t, witness.missingProof, "every refusal still saw the restated sidecar")
	residue := quarantineResidue(t, base, "/lib")
	require.NotEmpty(t, residue, "partially-removed tree retained under its quarantined name")
	manifestHeld, _ := afero.Exists(base, filepath.Join(residue, artifactStageManifestName))
	assert.False(t, manifestHeld, "the partial delete consumed the in-tree manifest")
	require.True(t, readArtifactStageProof(base, residue), "restated sidecar still binds the residue to this owner")

	sweepArtifactStaging(base, "/lib")

	exists, _ := afero.DirExists(base, residue)
	assert.False(t, exists, "the sweep reclaimed the residue through the restated proof")
	proofGone, _ := afero.Exists(base, artifactStageProofPath(residue))
	assert.False(t, proofGone, "sidecar removed with the residue")
}

func TestSweepArtifactStagingRefusesReplantedRootAfterQuarantineRename(t *testing.T) {
	base := afero.NewMemMapFs()
	parent := "/lib"
	require.NoError(t, base.MkdirAll(parent, 0o755))
	root := seedStagingRoot(t, base, parent, nil)
	setSweepSeams(t, fsutil.ProcessDead, nil)

	done := false
	replant := &hookFS{
		Fs: base,
		onRename: func(oldname, newname string) error {
			if err := base.Rename(oldname, newname); err != nil {
				return err
			}
			if !done && filepath.Clean(oldname) == filepath.Clean(root) {
				done = true
				if err := base.MkdirAll(oldname, 0o755); err != nil {
					return err
				}
				return afero.WriteFile(base, filepath.Join(oldname, "foreign.bin"), []byte("foreign"), 0o644)
			}
			return nil
		},
	}
	sweepArtifactStaging(replant, parent)

	rootExists, err := afero.DirExists(base, root)
	require.NoError(t, err)
	assert.True(t, rootExists, "the re-planted root is retained for a later authenticated pass")
	entries, readErr := afero.ReadDir(base, parent)
	require.NoError(t, readErr)
	quarantines := 0
	for _, entry := range entries {
		if entry.IsDir() && strings.Contains(entry.Name(), artifactStageQuarantineMark) {
			quarantines++
		}
	}
	assert.Equal(t, 1, quarantines, "the authenticated original quarantine is retained, not removed")
}

type proofOpenSwapFS struct {
	afero.Fs
	done bool
}

// proofOpenSwap replants a root by rename, never delete+recreate: on
// overlayfs/tmpfs a recreated directory can land on the exact inode the
// delete just freed, which would defeat the identity-gate seam this type
// exists to exercise. Allocating the replacement while the original still
// occupies its inode guarantees a fresh kernel identity on every filesystem.
func proofOpenSwap(under afero.Fs, root string) {
	near := root + ".swapside"
	_ = under.MkdirAll(near, 0o755)
	_ = afero.WriteFile(under, filepath.Join(near, "foreign.bin"), []byte("foreign"), 0o644)
	_ = under.RemoveAll(root)
	_ = under.Rename(near, root)
}

func (fs *proofOpenSwapFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if !fs.done && strings.HasSuffix(artifactMarkerDestinationForTest(name), artifactStageProofSuffix) {
		fs.done = true
		proofOpenSwap(fs.Fs, strings.TrimSuffix(name, artifactStageProofSuffix))
	}
	if l, ok := fs.Fs.(afero.Lstater); ok {
		return l.LstatIfPossible(name)
	}
	info, err := fs.Fs.Stat(name)
	return info, false, err
}

// Open intercepts the proof-read to plant the foreign tree inside the
// authentication window; LstatIfPossible covers the sweep's no-follow probes
// that don't Open at all (the sweep re-checks the tree's identity by lstat),
// which is exactly the window this finding is about. Fires once; whichever
// mechanism reaches the seam first wins.

func (fs *proofOpenSwapFS) Open(name string) (afero.File, error) {
	file, err := fs.Fs.Open(name)
	if err != nil {
		return nil, err
	}
	if !fs.done && strings.HasSuffix(artifactMarkerDestinationForTest(name), artifactStageProofSuffix) {
		fs.done = true
		proofOpenSwap(fs.Fs, strings.TrimSuffix(name, artifactStageProofSuffix))
	}
	return file, nil
}

// codex P1 (PRRT_kwDORn9KaM6qLkJz): on filesystems with a strong directory
// key, a swap after proof restatement still refuses before RemoveAll.

// codex P1 (PRRT_kwDORn9KaM6qLkJz): every identity gate the sweep owns fails
// closed — a root whose ownership cannot be re-captured, re-authenticated, or
// re-derived is retained, never removed by name alone.

func newDriftedLstatFS(base afero.Fs, target string, fireOn int) (afero.Fs, *int) {
	calls := 0
	return &hookLstaterFS{
		hookFS: hookFS{Fs: base},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			l, _ := base.(afero.Lstater)
			probe := func(n string) (os.FileInfo, error) {
				if l != nil {
					info, _, err := l.LstatIfPossible(n)
					return info, err
				}
				return base.Stat(n)
			}
			if filepath.Clean(name) != filepath.Clean(target) {
				info, err := probe(name)
				return info, false, err
			}
			calls++
			info, err := probe(name)
			if err != nil {
				return info, false, err
			}
			if calls == fireOn && info != nil {
				info = sizedFileInfo{FileInfo: info, size: info.Size() + 4096}
			}
			return info, true, err
		},
	}, &calls
}

// sizedFileInfo skews one leg a weak identity compares on, without touching
// the tree.
type sizedFileInfo struct {
	os.FileInfo
	size int64
}

func (i sizedFileInfo) Size() int64 { return i.size }

func TestSweepRefusesSecondAuthenticationWithDriftedCapture(t *testing.T) {
	base := afero.NewMemMapFs()
	parent := "/lib"
	root := seedStagingRoot(t, base, parent, nil)
	quarantined := artifactStageQuarantineName(root)
	require.NoError(t, base.Rename(root, quarantined))
	setSweepSeams(t, fsutil.ProcessDead, nil)
	fs, calls := newDriftedLstatFS(base, quarantined, 4)
	sweepArtifactStaging(fs, parent)
	assert.Equal(t, 6, *calls, "the second authentication refused its drifted capture")
	exists, err := afero.DirExists(base, quarantined)
	require.NoError(t, err)
	assert.True(t, exists)
	body, err := afero.ReadFile(base, filepath.Join(quarantined, ".source", "MIRD-281.mp4"))
	require.NoError(t, err)
	assert.Equal(t, "payload", string(body))
}

func TestSweepArtifactStagingQuarantinedRootRefusesDriftedIdentity(t *testing.T) {
	base := afero.NewMemMapFs()
	parent := "/lib"
	require.NoError(t, base.MkdirAll(parent, 0o755))
	root := seedStagingRoot(t, base, parent, nil)
	quarantined := artifactStageQuarantineName(root)
	require.NoError(t, base.Rename(root, quarantined))
	setSweepSeams(t, fsutil.ProcessDead, nil)

	fs, calls := newDriftedLstatFS(base, quarantined, 7)
	sweepArtifactStaging(fs, parent)
	assert.Equal(t, 7, *calls, "the final quarantine recheck refused before stamping")

	exists, err := afero.DirExists(base, quarantined)
	require.NoError(t, err)
	assert.True(t, exists, "a quarantined root whose identity drifted at the recheck is retained")
}

func TestSweepArtifactStagingRefusesRemovalWhenRootSwappedAtCompletedProof(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the swap-in-open seam relies on POSIX unlink-of-open-file semantics")
	}
	base := afero.NewOsFs()
	parent := t.TempDir()
	root := seedStagingRoot(t, base, parent, nil)
	setSweepSeams(t, fsutil.ProcessDead, nil)

	sweepArtifactStaging(&proofOpenSwapFS{Fs: base}, parent)

	seedToken := artifactStageManifestToken(root)
	var quarantined string
	entries, readErr := afero.ReadDir(base, parent)
	require.NoError(t, readErr)
	for _, entry := range entries {
		if entry.IsDir() && artifactStageManifestToken(filepath.Join(parent, entry.Name())) == seedToken {
			require.Empty(t, quarantined, "one seeded tree, one retained name")
			quarantined = filepath.Join(parent, entry.Name())
		}
	}
	require.NotEmpty(t, quarantined, "the seeded tree is retained, not consumed by RemoveAll")
	assert.Contains(t, filepath.Base(quarantined), artifactStageQuarantineMark, "retained under its quarantine name")
	foreign, err := afero.Exists(base, filepath.Join(quarantined, "foreign.bin"))
	require.NoError(t, err)
	assert.True(t, foreign, "the successor tree swapped in during proof restatement survives byte-intact")
}

type lateSweepIdentityFailureFS struct {
	afero.Fs
	root           string
	proofOpened    bool
	proofProbes    int
	refused        bool
	removeAttempts int
}

func (f *lateSweepIdentityFailureFS) Open(path string) (afero.File, error) {
	if path == artifactStageProofPath(f.root) {
		f.proofOpened = true
	}
	return f.Fs.Open(path)
}

func (f *lateSweepIdentityFailureFS) LstatIfPossible(path string) (os.FileInfo, bool, error) {
	if filepath.Clean(path) == filepath.Clean(f.root) && f.proofOpened {
		f.proofProbes++
		if f.proofProbes == 2 {
			f.refused = true
			return nil, false, errors.New("final directory identity unavailable")
		}
	}
	if l, ok := f.Fs.(afero.Lstater); ok {
		return l.LstatIfPossible(path)
	}
	info, err := f.Fs.Stat(path)
	return info, false, err
}

func (f *lateSweepIdentityFailureFS) RemoveAll(path string) error {
	f.removeAttempts++
	return f.Fs.RemoveAll(path)
}

func TestCleanupRetainsRootWhenQuarantineRenameDenied(t *testing.T) {
	base := afero.NewMemMapFs()
	root := seedStagingRoot(t, base, "/library", nil)
	setSweepSeams(t, fsutil.ProcessDead, nil)
	attempts := 0
	fs := &hookFS{
		Fs: base,
		onRename: func(old, next string) error {
			if old == root {
				attempts++
				return errors.New("quarantine rename denied")
			}
			return base.Rename(old, next)
		},
	}
	stage := &artifactStage{fs: fs, root: root}
	stage.cleanup()
	assert.Equal(t, 1, attempts)
	assert.Equal(t, root, stage.root)
	body, err := afero.ReadFile(base, filepath.Join(root, ".source", "MIRD-281.mp4"))
	require.NoError(t, err)
	assert.Equal(t, "payload", string(body))
	assert.True(t, readArtifactStageProof(base, root))
	sweepArtifactStaging(base, "/library")
	exists, err := afero.DirExists(base, root)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestSweepRetainsNativeRootWhenFinalIdentityLookupFails(t *testing.T) {
	base := afero.NewOsFs()
	parent := t.TempDir()
	root := seedStagingRoot(t, base, parent, nil)
	quarantined := artifactStageQuarantineName(root)
	require.NoError(t, base.Rename(root, quarantined))
	setSweepSeams(t, fsutil.ProcessDead, nil)
	fs := &lateSweepIdentityFailureFS{Fs: base, root: quarantined}
	sweepArtifactStaging(fs, parent)
	require.True(t, fs.refused)
	assert.Equal(t, 2, fs.proofProbes)
	assert.Zero(t, fs.removeAttempts)
	body, err := afero.ReadFile(base, filepath.Join(quarantined, ".source", "MIRD-281.mp4"))
	require.NoError(t, err)
	assert.Equal(t, "payload", string(body))
	assert.True(t, readArtifactStageProof(base, quarantined))
	sweepArtifactStaging(base, parent)
	exists, err := afero.DirExists(base, quarantined)
	require.NoError(t, err)
	assert.False(t, exists)
}
