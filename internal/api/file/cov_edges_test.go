package file

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

func TestAPIFile_CoverageEdges(t *testing.T) {
	t.Run("deleted cwd fails autocomplete Abs", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not allow removing active working directory")
		}
		root := t.TempDir()
		t.Chdir(root)
		require.NoError(t, os.Remove(root))
		_, _, err := resolveAutocompleteBasePath("relative", &core.SecurityNarrowConfig{}, "configure")
		require.True(t, errors.Is(err, apperrors.ErrPathInvalid) || errors.Is(err, apperrors.ErrPathNotExist))
	})

	t.Run("lookupFFmpeg finds binary on PATH", func(t *testing.T) {
		binDir := t.TempDir()
		name := "ffmpeg"
		if runtime.GOOS == "windows" {
			name = "ffmpeg.exe"
		}
		binPath := filepath.Join(binDir, name)
		require.NoError(t, os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o755))
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		got, err := lookupFFmpeg(nil)()
		require.NoError(t, err)
		assert.Equal(t, binPath, got)
	})
}
