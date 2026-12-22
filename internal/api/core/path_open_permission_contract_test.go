//go:build linux || darwin

package core_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/api/apperrors"
	"github.com/javinizer/javinizer-go/internal/api/core"
)

func TestValidateAndOpenPathUnreadableDirectoryContract(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires unprivileged native directory read permissions")
	}
	for _, tc := range []struct {
		name   string
		browse bool
	}{{"scan", false}, {"browse", true}} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "searchable-not-readable")
			require.NoError(t, os.Mkdir(dir, 0700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "retained.txt"), []byte("unchanged"), 0600))
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			require.NoError(t, os.Chmod(dir, 0111))
			if probe, err := os.Open(dir); err == nil {
				_ = probe.Close()
				t.Skip("host does not enforce directory read permissions")
			} else if !errors.Is(err, os.ErrPermission) {
				t.Fatalf("expected permission error, got %v", err)
			}
			cfg := &core.SecurityNarrowConfig{AllowedDirectories: []string{root}}
			validate, open := core.ValidateScanPath, core.ValidateAndOpenPath
			if tc.browse {
				cfg.AllowedDirectories = nil
				validate, open = core.ValidateBrowsePath, core.ValidateAndOpenBrowsePath
			}
			canonical, err := validate(dir, cfg)
			require.NoError(t, err)
			require.NotEmpty(t, canonical)
			f, op, err := open(dir, cfg)
			require.Nil(t, f)
			require.Empty(t, op)
			require.ErrorIs(t, err, apperrors.ErrPathInvalid)
			require.NoError(t, os.Chmod(dir, 0700))
			f, op, err = open(dir, cfg)
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			require.Equal(t, canonical, op)
			entries, err := f.ReadDir(-1)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			require.Equal(t, "retained.txt", entries[0].Name())
		})
	}
}
