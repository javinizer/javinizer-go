package core

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
)

func isDirAllowed(dir string, allow, deny []string) bool {
	return NewPathValidatorWithUNC(afero.NewOsFs(), allow, deny, false, nil).IsDirAllowed(dir)
}

func canonicalizePath(absPath string) (string, error) {
	return NewPathValidatorWithUNC(afero.NewOsFs(), nil, nil, false, nil).canonicalizePath(absPath)
}

func withEvalSymlinksFunc(t *testing.T, fn func(string) (string, error)) {
	t.Helper()
	orig := evalSymlinksFunc
	evalSymlinksFunc = fn
	t.Cleanup(func() { evalSymlinksFunc = orig })
}

func setWindowsOSForTest(t *testing.T) {
	t.Helper()
	orig := currentOS
	currentOS = "windows"
	t.Cleanup(func() { currentOS = orig })
}

func dirUnderCWD(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	require.NoError(t, err)
	dir, err := os.MkdirTemp(wd, "javinizer-blank-deny-*")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	abs, err := filepath.Abs(dir)
	require.NoError(t, err)
	return abs
}

type allStatErrorFs struct {
	afero.Fs
	err error
}

func (f *allStatErrorFs) Stat(string) (os.FileInfo, error) { return nil, f.err }
func (f *allStatErrorFs) Name() string                     { return "allStatErrorFs" }

type pathInfoWithoutIdentity struct{ os.FileInfo }

func (pathInfoWithoutIdentity) Sys() any { return nil }

func TestValidateScanPath_CoreAndTypedErrors(t *testing.T) {
	tempDir := t.TempDir()
	allowed := filepath.Join(tempDir, "allowed")
	require.NoError(t, os.Mkdir(allowed, 0755))
	filePath := filepath.Join(tempDir, "testfile.txt")
	require.NoError(t, os.WriteFile(filePath, []byte("test"), 0644))

	for _, tc := range []struct {
		name, path string
		allow      []string
		wantErr    error
		contains   string
	}{
		{"valid nested", allowed, []string{tempDir}, nil, ""},
		{"valid trailing slash", tempDir + "/", []string{tempDir}, nil, ""},
		{"valid dot suffix", filepath.Join(tempDir, "."), []string{tempDir}, nil, ""},
		{"blank entry ignored", tempDir, []string{"", "  ", tempDir}, nil, ""},
		{"only blank entries", tempDir, []string{"", "  ", "\t"}, apperrors.ErrAllowedDirsEmpty, ""},
		{"empty allowlist", tempDir, []string{}, apperrors.ErrAllowedDirsEmpty, ""},
		{"traversal escapes", filepath.Join(allowed, "../etc/passwd"), []string{allowed}, apperrors.ErrPathOutsideAllowed, "outside allowed directories"},
		{"outside allowlist", tempDir, []string{allowed}, apperrors.ErrPathOutsideAllowed, "outside allowed directories"},
		{"nonexistent inside", filepath.Join(tempDir, "missing/123"), []string{tempDir}, apperrors.ErrPathNotExist, "does not exist"},
		{"nonexistent outside", "/nonexistent/path/12345", []string{"/tmp"}, apperrors.ErrPathOutsideAllowed, ""},
		{"file rejected", filePath, []string{tempDir}, apperrors.ErrPathNotDir, "not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateScanPath(tc.path, &SecurityNarrowConfig{AllowedDirectories: tc.allow})
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				if tc.contains != "" {
					assert.Contains(t, err.Error(), tc.contains)
				}
			} else {
				require.NoError(t, err)
				assert.True(t, filepath.IsAbs(got))
			}
		})
	}

	_, err := ValidateScanPath("/some/path", nil)
	require.ErrorContains(t, err, "security config is required")
	_, _, err = ValidateAndOpenPath("/some/path", nil)
	require.ErrorContains(t, err, "security config is required")
	_, err = ValidateBrowsePath(tempDir, nil)
	require.Error(t, err)
	_, _, err = ValidateAndOpenBrowsePath(tempDir, nil)
	require.Error(t, err)

	t.Chdir(tempDir)
	gotCWD, err := ValidateScanPath("", &SecurityNarrowConfig{AllowedDirectories: []string{"."}})
	require.NoError(t, err)
	assert.NotEmpty(t, gotCWD)

	denied := getDeniedDirectories()
	for _, d := range []string{"/proc", "/sys", "/dev"} {
		assert.Contains(t, denied, d)
	}
	assert.NotContains(t, denied, "/etc")
	if runtime.GOOS != "windows" {
		for _, d := range []string{"/proc", "/sys", "/dev"} {
			if _, err := os.Stat(d); err == nil {
				_, err = validateScanPath(d, &SecurityNarrowConfig{AllowedDirectories: []string{d}})
				require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
				assert.False(t, isDirAllowed(d, []string{d}, nil))
			}
		}
		devmedia := filepath.Join(tempDir, "devmedia")
		require.NoError(t, os.Mkdir(devmedia, 0755))
		_, err = validateScanPath(devmedia, &SecurityNarrowConfig{AllowedDirectories: []string{tempDir}})
		require.NoError(t, err)
		if _, err := os.Stat("/dev/null"); err == nil {
			_, err = validateScanPath("/dev/null", &SecurityNarrowConfig{AllowedDirectories: []string{"/dev"}})
			require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
		}
		if _, err := os.Stat("/proc"); err == nil {
			_, err = ValidateBrowsePath("/proc", &SecurityNarrowConfig{})
			require.Error(t, err)
			_, _, err = ValidateAndOpenPath("/proc", &SecurityNarrowConfig{AllowedDirectories: []string{"/proc"}})
			require.ErrorIs(t, err, apperrors.ErrPathInDenylist)
		}
	}
}

func TestPathValidator_SymlinksAndCanonicalize(t *testing.T) {
	tempDir := t.TempDir()
	allowed := filepath.Join(tempDir, "allowed")
	target := filepath.Join(allowed, "target")
	forbidden := filepath.Join(tempDir, "forbidden")
	require.NoError(t, os.MkdirAll(target, 0755))
	require.NoError(t, os.MkdirAll(forbidden, 0755))
	targetFile := filepath.Join(allowed, "file.txt")
	require.NoError(t, os.WriteFile(targetFile, []byte("x"), 0644))

	if runtime.GOOS != "windows" {
		linkOk := filepath.Join(tempDir, "link_ok")
		linkBad := filepath.Join(tempDir, "link_bad")
		linkFile := filepath.Join(tempDir, "link_file")
		require.NoError(t, os.Symlink(target, linkOk))
		require.NoError(t, os.Symlink(forbidden, linkBad))
		require.NoError(t, os.Symlink(targetFile, linkFile))
		cfg := &SecurityNarrowConfig{AllowedDirectories: []string{allowed}}
		got, err := validateScanPath(linkOk, cfg)
		require.NoError(t, err)
		canonTarget, _ := filepath.EvalSymlinks(target)
		assert.Equal(t, canonTarget, got)
		_, err = validateScanPath(linkBad, cfg)
		require.ErrorIs(t, err, apperrors.ErrPathOutsideAllowed)
		_, err = validateScanPath(linkFile, cfg)
		require.ErrorIs(t, err, apperrors.ErrPathNotDir)
		assert.True(t, isDirAllowed(linkOk, []string{target}, nil))
		assert.True(t, isDirAllowed(target, []string{linkOk}, nil))

		f, openedPath, err := ValidateAndOpenPath(linkOk, cfg)
		require.NoError(t, err)
		assert.Equal(t, canonTarget, openedPath)
		_ = f.Close()

		broken := filepath.Join(tempDir, "broken")
		require.NoError(t, os.Symlink("/nonexistent/target", broken))
		_, err = canonicalizePath(filepath.Join(broken, "child"))
		require.ErrorContains(t, err, "cannot resolve path")

		loopA, loopB := filepath.Join(tempDir, "loopA"), filepath.Join(tempDir, "loopB")
		require.NoError(t, os.Symlink(loopB, loopA))
		require.NoError(t, os.Symlink(loopA, loopB))
		_, err = canonicalizePath(filepath.Join(loopA, "child"))
		require.ErrorContains(t, err, "cannot resolve path")

		loop := filepath.Join(tempDir, "selfloop")
		require.NoError(t, os.Symlink("selfloop", loop))
		v := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, []string{loop}, false, nil)
		require.False(t, v.IsDirAllowed(loop))
		_, err = v.ValidateDir(loop)
		require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
		require.True(t, v.IsDirAllowed(target))
	}

	missing, err := canonicalizePath(filepath.Join(tempDir, "nested", "child"))
	require.NoError(t, err)
	assert.Equal(t, "child", filepath.Base(missing))
	assert.True(t, isDirAllowed(filepath.Join(allowed, "newsub"), []string{allowed}, nil))
	assert.False(t, isDirAllowed(filepath.Join(forbidden, "newsub"), []string{allowed}, []string{forbidden}))
	assert.False(t, isDirAllowed(tempDir, nil, nil))
	assert.Equal(t, ExpandHomeDir("~/test"), expandHomeDir("~/test"))
	assert.Contains(t, ExpandHomeDir("~/Documents"), "Documents")
	assert.Equal(t, "/absolute/path", ExpandHomeDir("/absolute/path"))
	assert.Equal(t, "", ExpandHomeDir(""))
	if home, err := os.UserHomeDir(); err == nil {
		assert.Equal(t, home, ExpandHomeDir("~"))
	}

	for _, tc := range []struct {
		path, parent string
		want         bool
	}{
		{"/dev", "/dev", true},
		{"/dev/null", "/dev", true},
		{"/devmedia", "/dev", false},
		{"/sysinfo", "/sys", false},
		{"/usr/local", "/usr", true},
		{"/usr/../etc", "/usr", false},
		{"../etc", "/usr", false},
	} {
		assert.Equal(t, tc.want, isPathWithinCanonical(tc.path, tc.parent), tc.path)
	}
}

func TestOpenValidatedDirectory_AndBrowse(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "subdir")
	require.NoError(t, os.Mkdir(sub, 0755))
	fp := filepath.Join(dir, "f.txt")
	require.NoError(t, os.WriteFile(fp, []byte("x"), 0644))
	cfg := &SecurityNarrowConfig{AllowedDirectories: []string{dir}}

	f, p, err := ValidateAndOpenPath(sub, cfg)
	require.NoError(t, err)
	assert.True(t, filepath.IsAbs(p))
	entries, err := f.ReadDir(0)
	require.NoError(t, err)
	assert.Empty(t, entries)
	_ = f.Close()

	_, _, err = ValidateAndOpenPath("/nonexistent", cfg)
	require.Error(t, err)
	_, _, err = ValidateAndOpenPath(fp, cfg)
	require.ErrorIs(t, err, apperrors.ErrPathNotDir)
	_, _, err = ValidateAndOpenPath(dir, &SecurityNarrowConfig{})
	require.ErrorIs(t, err, apperrors.ErrAllowedDirsEmpty)
	_, err = NewPathValidatorWithUNC(afero.NewOsFs(), []string{dir}, nil, false, nil).ValidateFile(sub)
	require.ErrorIs(t, err, apperrors.ErrPathNotFile)

	_, err = NewPathValidatorWithUNC(&allStatErrorFs{Fs: afero.NewOsFs(), err: os.ErrPermission}, []string{dir}, nil, false, nil).ValidateDir(dir)
	require.ErrorIs(t, err, apperrors.ErrPathInvalid)
	_, err = NewPathValidatorWithUNC(&allStatErrorFs{Fs: afero.NewOsFs(), err: os.ErrNotExist}, []string{dir}, nil, false, nil).ValidateDir(dir)
	require.Error(t, err)

	origEval, origAbs := evalSymlinksFunc, filepathAbs
	evalSymlinksFunc = func(path string) (string, error) {
		if path == dir {
			return "relative/canonical", nil
		}
		return origEval(path)
	}
	filepathAbs = func(path string) (string, error) {
		if path == "relative/canonical" {
			return "", errors.New("abs fail")
		}
		return origAbs(path)
	}
	_, err = NewPathValidatorWithUNC(afero.NewOsFs(), []string{dir}, nil, false, nil).ValidateDir(dir)
	evalSymlinksFunc, filepathAbs = origEval, origAbs
	require.ErrorIs(t, err, apperrors.ErrPathInvalid)

	for _, stage := range []string{"stat", "open"} {
		for _, tc := range []struct {
			err  error
			want *apperrors.PathError
		}{{os.ErrNotExist, apperrors.ErrPathNotExist}, {os.ErrPermission, apperrors.ErrPathInvalid}} {
			stat := func(path string) (os.FileInfo, error) {
				if stage == "stat" {
					return nil, &os.PathError{Op: stage, Path: path, Err: tc.err}
				}
				return os.Stat(path)
			}
			open := func(path string) (*os.File, error) { return nil, &os.PathError{Op: stage, Path: path, Err: tc.err} }
			hf, hp, err := openValidatedDirectory(dir, stat, open)
			require.Nil(t, hf)
			require.Empty(t, hp)
			require.ErrorIs(t, err, tc.want)
		}
	}

	for _, regFile := range []bool{false, true} {
		d := t.TempDir()
		info, _ := os.Stat(d)
		var opened *os.File
		f, _, err := openValidatedDirectory(d, func(string) (os.FileInfo, error) { return pathInfoWithoutIdentity{info}, nil }, func(path string) (*os.File, error) {
			if regFile {
				require.NoError(t, os.Remove(d))
				require.NoError(t, os.WriteFile(d, []byte("r"), 0600))
			}
			var e error
			opened, e = os.Open(path)
			if opened != nil {
				t.Cleanup(func() { _ = opened.Close() })
			}
			return opened, e
		})
		if regFile {
			require.Nil(t, f)
			require.ErrorIs(t, err, apperrors.ErrPathNotDir)
			require.ErrorIs(t, opened.Close(), os.ErrClosed)
		} else {
			require.NoError(t, err)
			_ = f.Close()
		}
	}
	fClosed, _, err := openValidatedDirectory(dir, os.Stat, func(path string) (*os.File, error) {
		f, e := os.Open(path)
		require.NoError(t, e)
		require.NoError(t, f.Close())
		return f, nil
	})
	require.Nil(t, fClosed)
	require.Same(t, apperrors.ErrPathInvalid, err)

	canon, _ := filepath.EvalSymlinks(dir)
	gotB, err := ValidateBrowsePath(dir, &SecurityNarrowConfig{})
	require.NoError(t, err)
	assert.Equal(t, canon, gotB)
	bf, bp, err := ValidateAndOpenBrowsePath(dir, &SecurityNarrowConfig{})
	require.NoError(t, err)
	assert.Equal(t, canon, bp)
	_ = bf.Close()
	_, err = ValidateBrowsePath(dir, &SecurityNarrowConfig{DeniedDirectories: []string{dir}})
	require.Error(t, err)
	_, err = ValidateBrowsePath(filepath.Join(dir, "missing"), &SecurityNarrowConfig{})
	require.Error(t, err)
	vb := NewPathValidatorBrowse(afero.NewOsFs(), []string{"/denied"}, true, []string{"srv"})
	assert.False(t, vb.enforceAllowlist)
	assert.True(t, vb.allowUNC)
	assert.Equal(t, []string{"/denied"}, vb.deny)
}

func TestCanonicalizeReparseAndBlankDeny(t *testing.T) {
	t.Run("reparse fallback", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		withEvalSymlinksFunc(t, func(string) (string, error) { return "", errors.New("reparse point not resolvable") })
		v := NewPathValidatorWithUNC(fs, nil, nil, false, nil)
		_, err := v.canonicalizePath("/mnt/does/not/exist")
		require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)

		require.NoError(t, fs.MkdirAll("/mnt/ExtDrive", 0o755))
		if runtime.GOOS == "windows" {
			got, err := v.canonicalizePath("/mnt/ExtDrive")
			require.NoError(t, err)
			assert.Equal(t, filepath.Clean("/mnt/ExtDrive"), got)
			withEvalSymlinksFunc(t, func(p string) (string, error) {
				if p == "/mnt/ExtDrive" {
					return "", errors.New("reparse point not resolvable")
				}
				return "", os.ErrNotExist
			})
			leaf := filepath.Join("/mnt/ExtDrive", "new", "child")
			got, err = v.canonicalizePath(leaf)
			require.NoError(t, err)
			assert.Equal(t, filepath.Clean(leaf), got)
		} else {
			_, err = v.canonicalizePath("/mnt/ExtDrive")
			require.ErrorIs(t, err, apperrors.ErrPathUnresolvable)
		}
	})

	cwdDir := dirUnderCWD(t)
	assert.True(t, NewPathValidatorWithUNC(afero.NewOsFs(), []string{cwdDir}, []string{"", "/nonexistent"}, false, nil).IsDirAllowed(cwdDir))
	_, err := ValidateScanPath(cwdDir, &SecurityNarrowConfig{AllowedDirectories: []string{cwdDir}, DeniedDirectories: []string{"", "/nonexistent"}})
	require.NoError(t, err)
	require.ErrorContains(t, NewAPIRuntime(&APIDeps{}).ReloadConfig(nil), "config is nil")
}

func TestFilesystemRootAndEffectiveAllowedBase(t *testing.T) {
	for p, want := range map[string]bool{"/": true, `C:\`: true, "C:/": true, `D:\`: true, "D:/": true, "/home": false, "": false, ".": false, "/proc": false} {
		assert.Equal(t, want, isFilesystemRoot(p), p)
	}
	assert.True(t, IsFilesystemRoot("/"))
	assert.True(t, IsFilesystemRoot(`C:\`))
	assert.False(t, IsFilesystemRoot("/home"))

	tempDir := t.TempDir()
	_, usable := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil).effectiveAllowedBase("/")
	assert.False(t, usable)
	_, err := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil).ValidateDir(tempDir)
	require.True(t, apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty))
	assert.False(t, NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/"}, nil, false, nil).IsDirAllowed(tempDir))

	t.Chdir(tempDir)
	vReal := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)
	base, usable := vReal.effectiveAllowedBase(".")
	assert.True(t, usable)
	assert.NotEmpty(t, base)
	_, err = vReal.ValidateDir(tempDir)
	require.NoError(t, err)
	assert.True(t, vReal.IsDirAllowed(tempDir))

	if runtime.GOOS != "windows" {
		t.Chdir("/")
		outside := t.TempDir()
		vRoot := NewPathValidatorWithUNC(afero.NewOsFs(), []string{"."}, nil, false, nil)
		_, usable = vRoot.effectiveAllowedBase(".")
		assert.False(t, usable)
		_, err = vRoot.ValidateDir(outside)
		require.True(t, apperrors.IsPathError(err, apperrors.ErrAllowedDirsEmpty))
		assert.False(t, vRoot.IsDirAllowed(outside))

		valid := t.TempDir()
		vMix := NewPathValidatorWithUNC(afero.NewOsFs(), []string{".", valid}, nil, false, nil)
		_, err = vMix.ValidateDir(valid)
		require.NoError(t, err)
		assert.True(t, vMix.IsDirAllowed(valid))
		assert.False(t, vMix.IsDirAllowed(outside))
	}

	missing := filepath.Join(tempDir, "missing")
	withEvalSymlinksFunc(t, func(string) (string, error) { return "", assert.AnError })
	_, usable = NewPathValidatorWithUNC(afero.NewOsFs(), []string{missing}, nil, false, nil).effectiveAllowedBase(missing)
	assert.False(t, usable)

	origAbs := filepathAbs
	filepathAbs = func(string) (string, error) { return "", assert.AnError }
	_, usable = NewPathValidatorWithUNC(afero.NewOsFs(), []string{"/tmp"}, nil, false, nil).effectiveAllowedBase("/tmp")
	filepathAbs = origAbs
	assert.False(t, usable)
}

func TestUNCPolicyAndSimWin(t *testing.T) {
	for _, tc := range []struct {
		p    string
		want bool
	}{
		{"", false}, {"a", false}, {"/path", false}, {`\\server\share`, true},
		{`\\?\unc\server\share`, true}, {`\??\UnC\s\sh`, true}, {`\\.\UNC\s\sh`, true}, {`C:\Windows`, false},
	} {
		assert.Equal(t, tc.want, isUNCPath(tc.p), tc.p)
	}
	if runtime.GOOS != "windows" {
		assert.Equal(t, "/some/path", stripTrailingChars("/some/path"))
		assert.False(t, isReservedDeviceName("CON"))
		out, err := normalizeUNCPath(`\\server\share`, false, nil)
		assert.NoError(t, err)
		assert.Equal(t, `\\server\share`, out)
		assert.Equal(t, "/some/path", normalizePathForPlatform("/some/path"))
		assert.Equal(t, `\\?\C:\Windows`, normalizeWindowsPath(`\\?\C:\Windows`))
	}

	setWindowsOSForTest(t)
	for _, tc := range []struct {
		path    string
		allow   bool
		servers []string
		want    bool
	}{
		{`\\NAS\media`, false, []string{"NAS"}, false},
		{`\\nAs\media\movies`, true, []string{"other", "NAS"}, true},
		{`\\untrusted\media`, true, []string{"NAS"}, false},
		{`\\NAS-extra\media`, true, []string{"NAS"}, false},
		{`\\NAS\media`, true, nil, false},
		{`\\NAS`, true, []string{"NAS"}, false},
		{`\\`, true, []string{"NAS"}, false},
		{`\\?\uNc\nAs\media`, true, []string{"NAS"}, true},
		{`\??\UnC\nAs\media`, true, []string{"NAS"}, true},
		{`\\.\unC\nAs\media`, true, []string{"NAS"}, true},
		{`\\?\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{`\??\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{`\\.\UNC\untrusted\media`, true, []string{"NAS"}, false},
		{`C:\media`, false, nil, true},
		{`media\movies`, false, nil, true},
	} {
		require.Equal(t, tc.want, NewPathValidatorWithUNC(nil, nil, nil, tc.allow, tc.servers).IsUNCAllowed(tc.path), tc.path)
	}
	assert.False(t, isReservedDeviceName("C"))
	assert.False(t, isReservedDeviceName("AB"))
	assert.False(t, isReservedDeviceName(":CON"))
	assert.True(t, isReservedDeviceName("a:CON"))
	assert.True(t, isReservedDeviceName("C:CON.txt"))
	assert.Equal(t, "", stripTrailingChars(""))
	assert.Equal(t, `C:\Windows`, normalizeWindowsPath(`\??\C:\Windows`))
	assert.Equal(t, `C:\Windows`, normalizeWindowsPath(`\\.\C:\Windows`))
	assert.Equal(t, `C:\Windows`, normalizePathForPlatform(`\\?\C:\Windows`))
	assert.Equal(t, "", normalizeWindowsPath(`\??\`))
	assert.Equal(t, "", normalizeWindowsPath(`\\.\`))
	got, err := normalizeUNCPath(`C:\Videos`, true, nil)
	assert.NoError(t, err)
	assert.Equal(t, `C:\Videos`, got)
	_, err = normalizeUNCPath(`\\server\share`, false, nil)
	require.ErrorIs(t, err, apperrors.ErrUNCPathBlocked)

	tempDir := t.TempDir()
	vRes := NewPathValidatorWithUNC(afero.NewOsFs(), []string{tempDir}, nil, false, nil)
	for _, dev := range []string{"CON", "NUL", "COM1"} {
		_, err = vRes.ValidateDir(filepath.Join(tempDir, dev))
		require.ErrorIs(t, err, apperrors.ErrReservedDeviceName)
	}
}

func TestPathValidation_SimWin_UNCAllowedButPathMissing(t *testing.T) {
	setWindowsOSForTest(t)
	fs := afero.NewMemMapFs()
	origShortPath := resolveShortPathNameFunc
	resolveShortPathNameFunc = func(path string) string { return path }
	t.Cleanup(func() { resolveShortPathNameFunc = origShortPath })
	withEvalSymlinksFunc(t, func(path string) (string, error) {
		_, err := fs.Stat(path)
		return filepath.Clean(path), err
	})
	v := NewPathValidatorWithUNC(fs, []string{`\\server\share`}, nil, true, []string{"server"})
	_, err := v.ValidateDir(`\\server\share`)
	require.ErrorIs(t, err, apperrors.ErrPathNotExist)
}

func BenchmarkValidateScanPath(b *testing.B) {
	d := b.TempDir()
	cfg := &SecurityNarrowConfig{AllowedDirectories: []string{d}}
	b.ResetTimer()
	for range b.N {
		_, _ = validateScanPath(d, cfg)
	}
}
