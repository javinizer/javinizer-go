package history

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
)

func TestPrimaryUndoWindowsCleanupRootRequiresNoFilesystemAccess(t *testing.T) {
	root := "X:" + string(filepath.Separator)
	if path := filepath.Clean(root); filepath.Dir(path) != path {
		t.Fatalf("fixture is not a native root: %q", path)
	}
	fs := &hookFS{
		onOpen: func(string) (afero.File, error) {
			t.Fatal("Undo cleanup attempted to read the filesystem root")
			return nil, os.ErrPermission
		},
		onRemove: func(string) error {
			t.Fatal("Undo cleanup attempted to remove the filesystem root")
			return os.ErrPermission
		},
	}
	cleanupEmptyDirFS(fs, root, "")
}
