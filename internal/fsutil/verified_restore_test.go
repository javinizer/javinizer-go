package fsutil

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type restoreStubInfo struct {
	name    string
	size    int64
	mode    os.FileMode
	modTime time.Time
	sys     any
}

func (i restoreStubInfo) Name() string       { return i.name }
func (i restoreStubInfo) Size() int64        { return i.size }
func (i restoreStubInfo) Mode() os.FileMode  { return i.mode }
func (i restoreStubInfo) ModTime() time.Time { return i.modTime }
func (i restoreStubInfo) IsDir() bool        { return i.mode.IsDir() }
func (i restoreStubInfo) Sys() any           { return i.sys }

type restoreStubFile struct {
	afero.File
	statInfo os.FileInfo
	statErr  error
}

func (f restoreStubFile) Stat() (os.FileInfo, error) {
	if f.statErr != nil || f.statInfo != nil {
		return f.statInfo, f.statErr
	}
	return f.File.Stat()
}

type restoreLstatStubFS struct {
	afero.Fs
	lstatFn func(string) (os.FileInfo, error)
}

func (f restoreLstatStubFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if f.lstatFn != nil {
		info, err := f.lstatFn(name)
		return info, true, err
	}
	info, err := f.Fs.Stat(name)
	return info, false, err
}

func TestRestoreSourceRefusedErrorAndLstat(t *testing.T) {
	err := &RestoreSourceRefusedError{Backup: "/b", Reason: "symlink"}
	assert.ErrorIs(t, err, ErrRestoreSourceRefused)
	assert.Equal(t, "restore source /b refused: symlink", err.Error())

	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/f.txt", []byte("hi"), 0o644))
	info, lerr := LstatIfPossible(mem, "/f.txt")
	require.NoError(t, lerr)
	assert.Equal(t, int64(2), info.Size())

	stub := restoreLstatStubFS{Fs: mem}
	info2, lerr2 := LstatIfPossible(stub, "/f.txt")
	require.NoError(t, lerr2)
	assert.Equal(t, int64(2), info2.Size())

	plainFS := struct{ afero.Fs }{Fs: mem}
	info3, lerr3 := LstatIfPossible(plainFS, "/f.txt")
	require.NoError(t, lerr3)
	assert.Equal(t, int64(2), info3.Size())

	refuse := func(p, r string) error { return &RestoreSourceRefusedError{Backup: p, Reason: r} }
	f, oerr := OpenRestoreSourceNoFollow(mem, "/f.txt", refuse)
	require.NoError(t, oerr)
	_ = f.Close()
}

func TestOpenVerifiedRegularFileBranches(t *testing.T) {
	refuse := func(p, r string) error { return &RestoreSourceRefusedError{Backup: p, Reason: r} }
	mem := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(mem, "/ok.txt", []byte("payload"), 0o644))
	require.NoError(t, mem.MkdirAll("/dir", 0o755))

	baseSpec := func(fs afero.Fs, path string) OpenVerifiedRegularFileSpec {
		return OpenVerifiedRegularFileSpec{
			FS:            fs,
			Path:          path,
			OpenFn:        func(f afero.Fs, p string) (afero.File, error) { return f.Open(p) },
			KindLabel:     "backup",
			OpenErrPrefix: "open backup",
			StatErrPrefix: "stat backup",
			Refuse:        refuse,
		}
	}

	t.Run("happy path", func(t *testing.T) {
		f, sInfo, oInfo, err := OpenVerifiedRegularFile(baseSpec(mem, "/ok.txt"))
		require.NoError(t, err)
		defer func() { _ = f.Close() }()
		assert.Equal(t, int64(7), sInfo.Size())
		assert.Equal(t, int64(7), oInfo.Size())
	})

	t.Run("missing file", func(t *testing.T) {
		_, _, _, err := OpenVerifiedRegularFile(baseSpec(mem, "/missing"))
		require.ErrorContains(t, err, "open backup")
	})

	t.Run("nil file info refused", func(t *testing.T) {
		fs := restoreLstatStubFS{Fs: mem, lstatFn: func(string) (os.FileInfo, error) { return nil, nil }}
		_, _, _, err := OpenVerifiedRegularFile(baseSpec(fs, "/ok.txt"))
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
	})

	t.Run("symlink refused", func(t *testing.T) {
		fs := restoreLstatStubFS{Fs: mem, lstatFn: func(string) (os.FileInfo, error) {
			return restoreStubInfo{mode: os.ModeSymlink}, nil
		}}
		_, _, _, err := OpenVerifiedRegularFile(baseSpec(fs, "/ok.txt"))
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		assert.Contains(t, err.Error(), "backup is a symlink")
	})

	t.Run("non-regular refused", func(t *testing.T) {
		_, _, _, err := OpenVerifiedRegularFile(baseSpec(mem, "/dir"))
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
	})

	t.Run("open error with symlink recheck", func(t *testing.T) {
		calls := 0
		fs := restoreLstatStubFS{Fs: mem, lstatFn: func(string) (os.FileInfo, error) {
			calls++
			if calls == 1 {
				return restoreStubInfo{mode: 0o644}, nil
			}
			return restoreStubInfo{mode: os.ModeSymlink}, nil
		}}
		spec := baseSpec(fs, "/ok.txt")
		spec.RecheckSymlinkOnErr = true
		spec.OpenFn = func(afero.Fs, string) (afero.File, error) { return nil, errors.New("eloop") }
		_, _, _, err := OpenVerifiedRegularFile(spec)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		assert.Contains(t, err.Error(), "became a symlink")
	})

	t.Run("open error plain", func(t *testing.T) {
		spec := baseSpec(mem, "/ok.txt")
		spec.OpenFn = func(afero.Fs, string) (afero.File, error) { return nil, errors.New("denied") }
		_, _, _, err := OpenVerifiedRegularFile(spec)
		require.ErrorContains(t, err, "denied")
	})

	t.Run("opened stat error", func(t *testing.T) {
		spec := baseSpec(mem, "/ok.txt")
		spec.OpenFn = func(f afero.Fs, p string) (afero.File, error) {
			raw, oerr := f.Open(p)
			return restoreStubFile{File: raw, statErr: errors.New("fstat boom")}, oerr
		}
		_, _, _, err := OpenVerifiedRegularFile(spec)
		require.ErrorContains(t, err, "fstat boom")
	})

	t.Run("opened non-regular refused", func(t *testing.T) {
		spec := baseSpec(mem, "/ok.txt")
		spec.OpenFn = func(f afero.Fs, p string) (afero.File, error) {
			raw, oerr := f.Open(p)
			return restoreStubFile{File: raw, statInfo: restoreStubInfo{mode: os.ModeDir}}, oerr
		}
		_, _, _, err := OpenVerifiedRegularFile(spec)
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
	})
}

func TestStreamVerifiedStagedBranches(t *testing.T) {
	var seq atomic.Uint64
	nextOrd := func() uint64 { return seq.Add(1) }
	labels := StagedStreamErrorLabels{
		StageOpen: "stage open",
		Copy:      "stage copy",
		Identity:  "stage identity",
		Times:     "stage times",
		Close:     "stage close",
		Swap:      "stage swap",
		LogPrefix: "test: ",
	}

	t.Run("buffered sha256 success with metadata", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		payload := []byte("verified restore bytes")
		wantSum := sha256.Sum256(payload)
		wantHex := hex.EncodeToString(wantSum[:])
		owned := false

		_, gotSum, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS:                 mem,
			Src:                bytes.NewReader(payload),
			Dest:               "/out/target.jpg",
			Suffix:             ".rstr",
			Mode:               0o644,
			NextOrdinal:        nextOrd,
			BufferSize:         1024,
			ComputeSHA256:      true,
			VerifySHA256:       func(h string) error { assert.Equal(t, wantHex, h); return nil },
			ApplyMetadataFrom:  restoreStubInfo{mode: 0o644, modTime: time.Now()},
			RestoreOwnershipFn: func(afero.Fs, afero.File, os.FileInfo) { owned = true },
			Publish:            ReplaceFile,
			Labels:             labels,
		})
		require.NoError(t, err)
		assert.Equal(t, wantSum, gotSum)
		assert.True(t, owned)
		data, rerr := afero.ReadFile(mem, "/out/target.jpg")
		require.NoError(t, rerr)
		assert.Equal(t, payload, data)
	})

	t.Run("unbuffered copy and sha mismatch", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		_, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS:            mem,
			Src:           bytes.NewReader([]byte("abc")),
			Dest:          "/out/target.jpg",
			Suffix:        ".rstr",
			Mode:          0o644,
			NextOrdinal:   nextOrd,
			ComputeSHA256: true,
			VerifySHA256:  func(string) error { return ErrTakeAsideForeign },
			Publish:       ReplaceFile,
			Labels:        labels,
		})
		require.ErrorIs(t, err, ErrTakeAsideForeign)
	})

	t.Run("copy read error", func(t *testing.T) {
		mem := afero.NewMemMapFs()
		require.NoError(t, mem.MkdirAll("/out", 0o755))
		_, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS:          mem,
			Src:         errReader{err: errors.New("read fail")},
			Dest:        "/out/target.jpg",
			Suffix:      ".rstr",
			Mode:        0o644,
			NextOrdinal: nextOrd,
			Publish:     ReplaceFile,
			Labels:      labels,
		})
		require.ErrorContains(t, err, "stage copy")
	})

	t.Run("stage open error on readonly fs", func(t *testing.T) {
		ro := afero.NewReadOnlyFs(afero.NewMemMapFs())
		_, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
			FS:          ro,
			Src:         bytes.NewReader([]byte("x")),
			Dest:        "/out/target.jpg",
			Suffix:      ".rstr",
			Mode:        0o644,
			NextOrdinal: nextOrd,
			Publish:     ReplaceFile,
			Labels:      labels,
		})
		require.ErrorContains(t, err, "stage open")
	})

	t.Run("publish error branches", func(t *testing.T) {
		cases := []struct {
			name       string
			pubInfo    os.FileInfo
			pubErr     error
			acceptComp bool
			wantErrSub string
			wantNoErr  bool
		}{
			{"verify", nil, ErrPublishStagedVerify, false, "stage identity", false},
			{"times", nil, &StagingTimesError{Err: errors.New("utime")}, false, "stage times", false},
			{"close", nil, ErrPublishStagedClose, false, "stage close", false},
			{"completed with info", restoreStubInfo{size: 3}, ErrPublishCompleted, true, "", true},
			{"completed without info", nil, ErrPublishCompleted, true, "stage swap", false},
			{"plain publish error", nil, errors.New("rename fail"), false, "stage swap", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				mem := afero.NewMemMapFs()
				require.NoError(t, mem.MkdirAll("/out", 0o755))
				pub, _, err := StreamVerifiedStaged(StreamVerifiedStagedSpec{
					FS:                      mem,
					Src:                     bytes.NewReader([]byte("xyz")),
					Dest:                    "/out/target.jpg",
					Suffix:                  ".rstr",
					Mode:                    0o644,
					NextOrdinal:             nextOrd,
					AcceptCompletedWithInfo: tc.acceptComp,
					PublishBoundInfoFn: func(sp StagedPublish) (os.FileInfo, error) {
						_ = sp.Handle.Close()
						return tc.pubInfo, tc.pubErr
					},
					Labels: labels,
				})
				if tc.wantNoErr {
					require.NoError(t, err)
					require.NotNil(t, pub)
				} else {
					require.ErrorContains(t, err, tc.wantErrSub)
				}
			})
		}
	})
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestOpenVerifiedRegularFile_OsFsSymlinkAndDevIno(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.txt")
	b := filepath.Join(dir, "b.txt")
	require.NoError(t, os.WriteFile(a, []byte("a"), 0o644))
	require.NoError(t, os.WriteFile(b, []byte("b"), 0o644))
	osfs := afero.NewOsFs()
	refuse := func(p, r string) error { return &RestoreSourceRefusedError{Backup: p, Reason: r} }

	f, _, _, err := OpenVerifiedRegularFile(OpenVerifiedRegularFileSpec{
		FS:            osfs,
		Path:          a,
		OpenFn:        func(f afero.Fs, _ string) (afero.File, error) { return f.Open(b) },
		KindLabel:     "backup",
		OpenErrPrefix: "open backup",
		StatErrPrefix: "stat backup",
		Refuse:        refuse,
	})
	if f != nil {
		defer func() { _ = f.Close() }()
	}
	if _, _, ok := StatIdentity(mustStat(t, a)); ok {
		require.ErrorIs(t, err, ErrRestoreSourceRefused)
		assert.Contains(t, err.Error(), "differs from the Lstat object")
	}

	type symlinkOpenFS struct{ afero.Fs }
	_, oerr := OpenRestoreSourceNoFollow(openNoFollowErrFS{Fs: osfs, err: ErrOpenNoFollowSymlink}, a, refuse)
	require.ErrorIs(t, oerr, ErrRestoreSourceRefused)
	_ = symlinkOpenFS{}
}

type openNoFollowErrFS struct {
	afero.Fs
	err error
}

func (f openNoFollowErrFS) OpenFile(string, int, os.FileMode) (afero.File, error) {
	return nil, f.err
}

func mustStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(p)
	require.NoError(t, err)
	return info
}
