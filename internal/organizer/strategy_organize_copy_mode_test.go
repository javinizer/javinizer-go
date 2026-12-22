//go:build !windows

package organizer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrganizeStrategy_CopyPublishesAdmittedSourceMode(t *testing.T) {
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "in", "m.mp4")
	content := []byte("admitted primary video payload")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, content, 0o600))
	require.NoError(t, os.Chmod(src, 0o640))

	admit := func(string, os.FileInfo) error { return nil }
	permOf := func(t *testing.T, path string) os.FileMode {
		t.Helper()
		info, err := os.Lstat(path)
		require.NoError(t, err)
		return info.Mode().Perm()
	}

	cases := []struct {
		name       string
		linkMode   LinkMode
		move       bool
		bindPerm   bool
		capture    bool
		wantPerm   os.FileMode
		wantDigest bool
		wantID     bool
	}{
		{"bound perm plus digest capture publishes the admitted bits", LinkModeNone, false, true, true, 0o640, true, true},
		{"bound perm without capture publishes the admitted bits", LinkModeNone, false, true, false, 0o640, false, true},
		{"an unbound plan keeps the staging default", LinkModeNone, false, false, false, fsutil.StagingFileMode(), false, false},
		{"the hard-link lane hands back the linked entry", LinkModeHard, false, true, false, 0o640, false, true},
		{"the move lane's same-volume rename carries the bits", LinkModeNone, true, true, false, 0o640, false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dstDir := filepath.Join(root, tc.name, "m")
			require.NoError(t, os.MkdirAll(dstDir, 0o755))
			plan := &OrganizePlan{
				Match:      models.FileMatchInfo{Path: src, Name: "m.mp4", Extension: ".mp4", MovieID: "m"},
				SourcePath: src, TargetDir: dstDir, TargetPath: filepath.Join(dstDir, "m.mp4"), TargetFile: "m.mp4",
				WillMove: true, moveFiles: tc.move, LinkMode: tc.linkMode,
			}
			plan.BindVerifiedSource(admit)
			if tc.bindPerm {
				plan.BindCopySourcePerm(0o640)
			}
			if tc.capture {
				plan.BindCopyDigestCapture()
			}
			res, err := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, OSLinker{}).Execute(plan)
			require.NoError(t, err)
			assert.Equal(t, tc.wantPerm, permOf(t, plan.TargetPath))
			assert.Equal(t, tc.wantDigest, res.PrimaryCopySHA256 != "")
			if tc.wantID {
				require.NotNil(t, res.InstalledIdentity)
				info, statErr := os.Lstat(plan.TargetPath)
				require.NoError(t, statErr)
				assert.True(t, os.SameFile(res.InstalledIdentity.FileInfo(), info))
			}
			if tc.capture {
				got, readErr := os.ReadFile(plan.TargetPath)
				require.NoError(t, readErr)
				assert.Equal(t, content, got)
			}
			if tc.move {
				assertExists(t, fs, src, false)
			}
		})
	}
}
