package fsutil

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

type hookFS struct {
	afero.Fs
	open     func(name string) (afero.File, error)
	openFile func(name string, flag int, perm os.FileMode) (afero.File, error)
	stat     func(name string) (os.FileInfo, error)
	rename   func(oldname, newname string) error
	remove   func(name string) error
	mkdirAll func(path string, perm os.FileMode) error
	chmod    func(name string, mode os.FileMode) error
	chtimes  func(name string, atime, mtime time.Time) error
}

func (h *hookFS) Open(n string) (afero.File, error) {
	if h.open != nil {
		return h.open(n)
	}
	return h.Fs.Open(n)
}
func (h *hookFS) OpenFile(n string, f int, p os.FileMode) (afero.File, error) {
	if h.openFile != nil {
		return h.openFile(n, f, p)
	}
	return h.Fs.OpenFile(n, f, p)
}
func (h *hookFS) Stat(n string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(n)
	}
	return h.Fs.Stat(n)
}
func (h *hookFS) Rename(o, n string) error {
	if h.rename != nil {
		return h.rename(o, n)
	}
	return h.Fs.Rename(o, n)
}
func (h *hookFS) Remove(n string) error {
	if h.remove != nil {
		return h.remove(n)
	}
	return h.Fs.Remove(n)
}
func (h *hookFS) MkdirAll(p string, m os.FileMode) error {
	if h.mkdirAll != nil {
		return h.mkdirAll(p, m)
	}
	return h.Fs.MkdirAll(p, m)
}
func (h *hookFS) Chmod(n string, m os.FileMode) error {
	if h.chmod != nil {
		return h.chmod(n, m)
	}
	return h.Fs.Chmod(n, m)
}
func (h *hookFS) Chtimes(n string, a, m time.Time) error {
	if h.chtimes != nil {
		return h.chtimes(n, a, m)
	}
	return h.Fs.Chtimes(n, a, m)
}

type hookLstaterFS struct {
	hookFS
	lstat func(name string) (os.FileInfo, bool, error)
}

func (h *hookLstaterFS) LstatIfPossible(n string) (os.FileInfo, bool, error) {
	if h.lstat != nil {
		return h.lstat(n)
	}
	if ls, ok := h.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(n)
	}
	info, err := h.Fs.Stat(n)
	return info, false, err
}

type hookLinkFS struct {
	hookLstaterFS
	readlink func(name string) (string, error)
}

func (h *hookLinkFS) ReadlinkIfPossible(n string) (string, error) {
	if h.readlink != nil {
		return h.readlink(n)
	}
	return h.Fs.(afero.LinkReader).ReadlinkIfPossible(n)
}

type hookFile struct {
	afero.File
	stat         func() (os.FileInfo, error)
	read         func(p []byte) (int, error)
	readAt       func(p []byte, off int64) (int, error)
	write        func(p []byte) (int, error)
	writeString  func(s string) (int, error)
	seek         func(offset int64, whence int) (int64, error)
	sync         func() error
	close        func() error
	readdirnames func(n int) ([]string, error)
}

func (f *hookFile) Stat() (os.FileInfo, error) {
	if f.stat != nil {
		return f.stat()
	}
	return f.File.Stat()
}
func (f *hookFile) Read(p []byte) (int, error) {
	if f.read != nil {
		return f.read(p)
	}
	return f.File.Read(p)
}
func (f *hookFile) ReadAt(p []byte, o int64) (int, error) {
	if f.readAt != nil {
		return f.readAt(p, o)
	}
	return f.File.ReadAt(p, o)
}
func (f *hookFile) Write(p []byte) (int, error) {
	if f.write != nil {
		return f.write(p)
	}
	return f.File.Write(p)
}
func (f *hookFile) WriteString(s string) (int, error) {
	if f.writeString != nil {
		return f.writeString(s)
	}
	return f.File.WriteString(s)
}
func (f *hookFile) Seek(o int64, w int) (int64, error) {
	if f.seek != nil {
		return f.seek(o, w)
	}
	return f.File.Seek(o, w)
}
func (f *hookFile) Sync() error {
	if f.sync != nil {
		return f.sync()
	}
	return f.File.Sync()
}
func (f *hookFile) Close() error {
	if f.close != nil {
		return f.close()
	}
	return f.File.Close()
}
func (f *hookFile) Readdirnames(n int) ([]string, error) {
	if f.readdirnames != nil {
		return f.readdirnames(n)
	}
	return f.File.Readdirnames(n)
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

type stubFileInfo struct {
	os.FileInfo
	name    string
	size    int64
	mode    os.FileMode
	modTime time.Time
	sys     any
	useSys  bool
}

func (i stubFileInfo) Name() string {
	if i.FileInfo != nil && i.name == "" {
		return i.FileInfo.Name()
	}
	return i.name
}
func (i stubFileInfo) Size() int64 {
	if i.FileInfo != nil && i.size == 0 {
		return i.FileInfo.Size()
	}
	return i.size
}
func (i stubFileInfo) Mode() os.FileMode {
	if i.FileInfo != nil && i.mode == 0 {
		return i.FileInfo.Mode()
	}
	return i.mode
}
func (i stubFileInfo) ModTime() time.Time {
	if i.FileInfo != nil && i.modTime.IsZero() {
		return i.FileInfo.ModTime()
	}
	return i.modTime
}
func (i stubFileInfo) IsDir() bool { return i.Mode().IsDir() }
func (i stubFileInfo) Sys() any {
	if i.useSys || i.FileInfo == nil {
		return i.sys
	}
	return i.FileInfo.Sys()
}

func newSyslessInfo(info os.FileInfo) os.FileInfo { return stubFileInfo{FileInfo: info, useSys: true} }
func newStatFailFile(base afero.File, err error) *hookFile {
	return &hookFile{File: base, stat: func() (os.FileInfo, error) { return nil, err }}
}
func mustReadBytes(t *testing.T, fs afero.Fs, p string) []byte {
	t.Helper()
	b, err := afero.ReadFile(fs, p)
	require.NoError(t, err)
	return b
}
func mustReadOS(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	require.NoError(t, err)
	return string(b)
}
func stubOSStat(t *testing.T, p string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(p)
	require.NoError(t, err)
	return info
}
func writeFileOS(t *testing.T, p, content string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), mode))
}
func w30Stage(t *testing.T, fs afero.Fs, dest, suffix string, mode os.FileMode) (string, afero.File) {
	t.Helper()
	staged, fh, err := CreateExclusiveStagingFile(fs, dest, suffix, 3, mode)
	require.NoError(t, err)
	_, err = fh.Write([]byte("genuine staged bytes"))
	require.NoError(t, err)
	return staged, fh
}
func w30Ordinal(at uint64) func() uint64 { return func() uint64 { at++; return at } }
