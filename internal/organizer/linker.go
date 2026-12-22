package organizer

import (
	"os"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
)

type linker interface {
	symlink(oldname, newname string) error
	hardlink(oldname, newname string) error
	copyFile(fs afero.Fs, src, dst string) (destReplaced bool, err error)
}

// OSLinker wraps real OS link operations for production use.
type OSLinker struct{}

func (OSLinker) symlink(oldname, newname string) error  { return os.Symlink(oldname, newname) }
func (OSLinker) hardlink(oldname, newname string) error { return os.Link(oldname, newname) }
func (OSLinker) copyFile(fs afero.Fs, src, dst string) (bool, error) {
	return fsutil.CopyFileFsDestReplaced(fs, src, dst)
}

type linkRecord struct {
	Kind    string
	OldName string
	NewName string
}

// MemLinker provides in-memory link simulation for testing.
type MemLinker struct {
	Links []linkRecord
}

//nolint:unparam // implements linker interface; always returns nil for test mock
func (m *MemLinker) symlink(oldname, newname string) error {
	m.Links = append(m.Links, linkRecord{Kind: "soft", OldName: oldname, NewName: newname})
	return nil
}

//nolint:unparam // implements linker interface; always returns nil for test mock
func (m *MemLinker) hardlink(oldname, newname string) error {
	m.Links = append(m.Links, linkRecord{Kind: "hard", OldName: oldname, NewName: newname})
	return nil
}

func (m *MemLinker) copyFile(fs afero.Fs, src, dst string) (bool, error) {
	return fsutil.CopyFileFsDestReplaced(fs, src, dst)
}
