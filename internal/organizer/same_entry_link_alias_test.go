package organizer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSameDirectoryEntry_LinkModeForceUpdatePreservesSource(t *testing.T) {
	t.Run("symlinked ancestor directory", func(t *testing.T) {
		root := t.TempDir()
		realDir := filepath.Join(root, "real", "ABC-123")
		require.NoError(t, os.MkdirAll(realDir, 0o755))
		linkRoot := filepath.Join(root, "link")
		if err := os.Symlink(filepath.Join(root, "real"), linkRoot); err != nil {
			t.Skipf("symlink creation unavailable: %v", err)
		}

		for _, mode := range []LinkMode{LinkModeHard, LinkModeSoft} {
			t.Run(string(mode), func(t *testing.T) {
				fileName := "ABC-123-" + string(mode) + ".mkv"
				realFile := filepath.Join(realDir, fileName)
				linkFile := filepath.Join(linkRoot, "ABC-123", fileName)
				require.NoError(t, os.WriteFile(realFile, []byte("precious-video"), 0o644))

				strategy := newOrganizeStrategy(afero.NewOsFs(), &Config{
					FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
				}, nil, nil)
				result, err := strategy.Execute(forceAuditLinkPlan(linkFile, realFile, mode, true))
				require.NoError(t, err)
				assert.Empty(t, result.Warnings)

				info, statErr := os.Lstat(realFile)
				require.NoError(t, statErr, "source video must not be deleted")
				assert.True(t, info.Mode().IsRegular(), "source video must remain a regular file")
				data, readErr := os.ReadFile(realFile)
				require.NoError(t, readErr)
				assert.Equal(t, []byte("precious-video"), data)
			})
		}
	})

	t.Run("case-only alias on case-insensitive filesystem", func(t *testing.T) {
		root := t.TempDir()
		if fsutil.IsCaseSensitiveRoot(root) {
			t.Skip("filesystem is case-sensitive")
		}
		dir := filepath.Join(root, "ABC-123")
		require.NoError(t, os.MkdirAll(dir, 0o755))

		for _, mode := range []LinkMode{LinkModeHard, LinkModeSoft} {
			t.Run(string(mode), func(t *testing.T) {
				src := filepath.Join(dir, "abc-123-"+string(mode)+".mkv")
				dst := filepath.Join(dir, "ABC-123-"+string(mode)+".mkv")
				require.NoError(t, os.WriteFile(src, []byte("precious-video"), 0o644))

				strategy := newOrganizeStrategy(afero.NewOsFs(), &Config{
					FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
				}, nil, nil)
				result, err := strategy.Execute(forceAuditLinkPlan(src, dst, mode, true))
				require.NoError(t, err)
				assert.Empty(t, result.Warnings)

				info, statErr := os.Lstat(src)
				require.NoError(t, statErr, "source video must not be deleted")
				assert.True(t, info.Mode().IsRegular(), "source video must remain a regular file")
				data, readErr := os.ReadFile(src)
				require.NoError(t, readErr)
				assert.Equal(t, []byte("precious-video"), data)
			})
		}
	})

	t.Run("distinct hardlink in different directory stays SameInode non-Identical", func(t *testing.T) {
		root := t.TempDir()
		srcDir := filepath.Join(root, "in")
		dstDir := filepath.Join(root, "out")
		require.NoError(t, os.MkdirAll(srcDir, 0o755))
		require.NoError(t, os.MkdirAll(dstDir, 0o755))
		src := filepath.Join(srcDir, "ABC-123.mkv")
		dst := filepath.Join(dstDir, "ABC-123.mkv")
		require.NoError(t, os.WriteFile(src, []byte("shared"), 0o644))
		require.NoError(t, os.Link(src, dst))

		c := classifyExistingDestination(afero.NewOsFs(), src, dst)
		assert.False(t, c.Identical)
		assert.True(t, c.SameInode)
		assert.Nil(t, c.Conflict)
		assert.NoError(t, c.Err)
	})

	t.Run("distinct hardlink in same directory stays SameInode non-Identical", func(t *testing.T) {
		root := t.TempDir()
		src := filepath.Join(root, "ABC-123.mkv")
		dst := filepath.Join(root, "XYZ-999.mkv")
		require.NoError(t, os.WriteFile(src, []byte("shared"), 0o644))
		require.NoError(t, os.Link(src, dst))

		c := classifyExistingDestination(afero.NewOsFs(), src, dst)
		assert.False(t, c.Identical)
		assert.True(t, c.SameInode)
		assert.Nil(t, c.Conflict)
		assert.NoError(t, c.Err)
	})
}
