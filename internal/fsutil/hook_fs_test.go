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

func (h *hookFS) Open(name string) (afero.File, error) {
	if h.open != nil {
		return h.open(name)
	}
	return h.Fs.Open(name)
}
func (h *hookFS) OpenFile(name string, flag int, perm os.FileMode) (afero.File, error) {
	if h.openFile != nil {
		return h.openFile(name, flag, perm)
	}
	return h.Fs.OpenFile(name, flag, perm)
}
func (h *hookFS) Stat(name string) (os.FileInfo, error) {
	if h.stat != nil {
		return h.stat(name)
	}
	return h.Fs.Stat(name)
}
func (h *hookFS) Rename(oldname, newname string) error {
	if h.rename != nil {
		return h.rename(oldname, newname)
	}
	return h.Fs.Rename(oldname, newname)
}
func (h *hookFS) Remove(name string) error {
	if h.remove != nil {
		return h.remove(name)
	}
	return h.Fs.Remove(name)
}
func (h *hookFS) MkdirAll(path string, perm os.FileMode) error {
	if h.mkdirAll != nil {
		return h.mkdirAll(path, perm)
	}
	return h.Fs.MkdirAll(path, perm)
}
func (h *hookFS) Chmod(name string, mode os.FileMode) error {
	if h.chmod != nil {
		return h.chmod(name, mode)
	}
	return h.Fs.Chmod(name, mode)
}
func (h *hookFS) Chtimes(name string, atime, mtime time.Time) error {
	if h.chtimes != nil {
		return h.chtimes(name, atime, mtime)
	}
	return h.Fs.Chtimes(name, atime, mtime)
}

type hookLstaterFS struct {
	hookFS
	lstat func(name string) (os.FileInfo, bool, error)
}

func (h *hookLstaterFS) LstatIfPossible(name string) (os.FileInfo, bool, error) {
	if h.lstat != nil {
		return h.lstat(name)
	}
	if ls, ok := h.Fs.(afero.Lstater); ok {
		return ls.LstatIfPossible(name)
	}
	info, err := h.Fs.Stat(name)
	return info, false, err
}

type hookLinkFS struct {
	hookLstaterFS
	readlink func(name string) (string, error)
}

func (h *hookLinkFS) ReadlinkIfPossible(name string) (string, error) {
	if h.readlink != nil {
		return h.readlink(name)
	}
	return h.Fs.(afero.LinkReader).ReadlinkIfPossible(name)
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
func (f *hookFile) ReadAt(p []byte, off int64) (int, error) {
	if f.readAt != nil {
		return f.readAt(p, off)
	}
	return f.File.ReadAt(p, off)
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
func (f *hookFile) Seek(offset int64, whence int) (int64, error) {
	if f.seek != nil {
		return f.seek(offset, whence)
	}
	return f.File.Seek(offset, whence)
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

func newSyslessInfo(info os.FileInfo) os.FileInfo {
	return stubFileInfo{FileInfo: info, useSys: true}
}

func newStatFailFile(base afero.File, err error) *hookFile {
	return &hookFile{File: base, stat: func() (os.FileInfo, error) { return nil, err }}
}

func mustReadBytes(t *testing.T, fs afero.Fs, path string) []byte {
	t.Helper()
	b, err := afero.ReadFile(fs, path)
	require.NoError(t, err)
	return b
}

func mustReadOS(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func stubOSStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err)
	return info
}

func writeFileOS(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), mode))
}

func w30Stage(t *testing.T, fs afero.Fs, dest, suffix string, mode os.FileMode) (string, afero.File) {
	t.Helper()
	staged, fh, err := CreateExclusiveStagingFile(fs, dest, suffix, 3, mode)
	require.NoError(t, err)
	_, err = fh.Write([]byte("genuine staged bytes"))
	require.NoError(t, err)
	return staged, fh
}

func w30Ordinal(at uint64) func() uint64 {
	return func() uint64 { at++; return at }
}
