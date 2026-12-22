package organizer

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOrganizeStrategy_Execute_UnsupportedLinkMode(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FileFormat: "<ID>"}
	strategy := newOrganizeStrategy(fs, cfg, nil, &MemLinker{})

	plan := &OrganizePlan{
		SourcePath: "/src/ABC-123.mp4",
		TargetPath: "/dest/ABC-123.mp4",
		TargetDir:  "/dest",
		WillMove:   true,
		Conflicts:  nil,
		moveFiles:  false,
		LinkMode:   LinkMode("invalid"),
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	require.NotNil(t, result)
	assert.Contains(t, result.Error.Error(), "unsupported link mode")
}

func TestMemLinker_Symlink(t *testing.T) {
	m := &MemLinker{}
	err := m.symlink("/old", "/new")
	require.NoError(t, err)
	assert.Len(t, m.Links, 1)
	assert.Equal(t, "soft", m.Links[0].Kind)
	assert.Equal(t, "/old", m.Links[0].OldName)
	assert.Equal(t, "/new", m.Links[0].NewName)
}

func TestMemLinker_CopyFile(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/src.txt", []byte("hello"), 0644))

	m := &MemLinker{}
	replaced, err := m.copyFile(fs, "/src.txt", "/dst.txt")
	require.NoError(t, err)
	assert.False(t, replaced, "a vacant destination publishes into absence — no replacement")

	content, err := afero.ReadFile(fs, "/dst.txt")
	require.NoError(t, err)
	assert.Equal(t, "hello", string(content))
}

func TestOSLinker_Symlink(t *testing.T) {
	var l linker = OSLinker{}
	assert.NotNil(t, l)
}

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

}

func TestMetadataArtworkStrategy_Execute_NoMove(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	strategy := newMetadataArtworkStrategy(fs, cfg)

	plan := &OrganizePlan{
		SourcePath: "/source/ABC-123.mp4",
		TargetDir:  "/source",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/ABC-123.mp4",
		WillMove:   false,
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.False(t, result.Moved, "Metadata-artwork should not move files")
	assert.Equal(t, filepath.ToSlash("/source/ABC-123.mp4"), filepath.ToSlash(result.NewPath))
}

func TestOrganizeStrategy_VerifiedCopyDigestCapture(t *testing.T) {
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "in", "m.mp4")
	dstDir := filepath.Join(root, "out", "m")
	dst := filepath.Join(dstDir, "m.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.MkdirAll(dstDir, 0o755))
	content := []byte("admitted primary video payload")
	require.NoError(t, os.WriteFile(src, content, 0o644))
	sum := sha256.Sum256(content)
	want := hex.EncodeToString(sum[:])

	newPlan := func() *OrganizePlan {
		return &OrganizePlan{
			Match:      models.FileMatchInfo{Path: src, Name: "m.mp4", Extension: ".mp4", MovieID: "m"},
			SourcePath: src, TargetDir: dstDir, TargetPath: dst, TargetFile: "m.mp4",
			WillMove: true, LinkMode: LinkModeNone,
		}
	}
	strategy := func() *organizeStrategy {
		return newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, OSLinker{})
	}
	admit := func(string, os.FileInfo) error { return nil }

	t.Run("bound proof plus capture tees the digest", func(t *testing.T) {
		plan := newPlan()
		plan.BindVerifiedSource(admit)
		plan.BindCopyDigestCapture()
		res, err := strategy().Execute(plan)
		require.NoError(t, err)
		assert.Equal(t, want, res.PrimaryCopySHA256)
		got, readErr := os.ReadFile(dst)
		require.NoError(t, readErr)
		assert.Equal(t, content, got, "the tee counted the admitted bytes that actually landed")
	})

	t.Run("bound proof without capture carries no digest", func(t *testing.T) {
		plan := newPlan()
		plan.TargetDir = filepath.Join(root, "out2", "m")
		plan.TargetPath = filepath.Join(plan.TargetDir, "m.mp4")
		require.NoError(t, os.MkdirAll(plan.TargetDir, 0o755))
		plan.BindVerifiedSource(admit)
		res, err := strategy().Execute(plan)
		require.NoError(t, err)
		assert.Empty(t, res.PrimaryCopySHA256)
	})

	t.Run("a refusing proof publishes nothing and no digest", func(t *testing.T) {
		sentinel := errors.New("not the admitted object")
		plan := newPlan()
		plan.TargetDir = filepath.Join(root, "out4", "m")
		plan.TargetPath = filepath.Join(plan.TargetDir, "m.mp4")
		require.NoError(t, os.MkdirAll(plan.TargetDir, 0o755))
		plan.BindVerifiedSource(func(string, os.FileInfo) error { return sentinel })
		plan.BindCopyDigestCapture()
		res, err := strategy().Execute(plan)
		require.Error(t, err)
		assert.Empty(t, res.PrimaryCopySHA256)
		_, statErr := os.Stat(plan.TargetPath)
		assert.True(t, os.IsNotExist(statErr))
	})

}

func TestSymlinkLinkTarget_Computation(t *testing.T) {
	t.Run("relative resolves through the seam", func(t *testing.T) {
		got, err := SymlinkLinkTarget("relative/m.mkv")
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(got))
	})
}

type mockLinker struct {
	hardlinkErr    error
	symlinkErr     error
	copyErr        error
	hardlinkCalled bool
	symlinkCalled  bool
	copyCalled     bool
	copyReplaced   bool
}

func (m *mockLinker) symlink(oldname, newname string) error {
	m.symlinkCalled = true
	return m.symlinkErr
}

func (m *mockLinker) hardlink(oldname, newname string) error {
	m.hardlinkCalled = true
	return m.hardlinkErr
}

func (m *mockLinker) copyFile(fs afero.Fs, src, dst string) (bool, error) {
	m.copyCalled = true
	return m.copyReplaced, m.copyErr
}

func TestOrganizeStrategy_Execute_HardlinkErrors(t *testing.T) {
	cases := []struct {
		name            string
		err             error
		wantErrContains string
	}{
		{"hardlink cross-device error", syscall.EXDEV, "same filesystem"},
		{"hardlink permission error", os.ErrPermission, "permission denied"},
		{"hardlink generic error", errors.New("link failed"), "failed to create hard link"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newOrganizeFixture(t, func(f *organizeFixture) {
				f.linker = &mockLinker{hardlinkErr: tc.err}
			})
			_, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeHard, false))
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErrContains)
		})
	}
}

func TestOrganizeStrategy_Execute_SymlinkErrors(t *testing.T) {
	cases := []struct {
		name            string
		err             error
		wantErrContains string
	}{
		{"symlink permission error", os.ErrPermission, "permission denied"},
		{"symlink generic error", errors.New("symlink failed"), "failed to create soft link"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newOrganizeFixture(t, func(f *organizeFixture) {
				f.linker = &mockLinker{symlinkErr: tc.err}
			})
			_, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeSoft, false))
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tc.wantErrContains)
		})
	}
}

func TestOrganizeStrategy_Execute_CopyError(t *testing.T) {
	fx := newOrganizeFixture(t, func(f *organizeFixture) {
		f.linker = &mockLinker{copyErr: errors.New("copy failed")}
	})
	_, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeNone, false))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to copy file")
}

func TestOrganizeStrategy_Execute_MkdirAndMoveErrors(t *testing.T) {
	t.Run("read-only mkdir error", func(t *testing.T) {
		fx := newOrganizeFixture(t, func(f *organizeFixture) {
			f.fs = afero.NewReadOnlyFs(afero.NewMemMapFs())
		})
		_, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeNone, true))
		assert.Error(t, err)
	})

}

func TestStrategyFromType(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}

	t.Run("default strategy", func(t *testing.T) {
		s := ResolveStrategy(fs, cfg, nil, nil)
		assert.NotNil(t, s)
	})
}

func TestOrganizeSoftLinkReturnsPublishBoundIdentity(t *testing.T) {
	for _, dangling := range []bool{false, true} {
		t.Run(map[bool]string{false: "regular", true: "dangling"}[dangling], func(t *testing.T) {
			fs := afero.NewOsFs()
			dir := t.TempDir()
			src, dst := filepath.Join(dir, "input.mp4"), filepath.Join(dir, "output.mp4")
			if !dangling {
				require.NoError(t, afero.WriteFile(fs, src, []byte("owned source"), 0o600))
			}
			probe := filepath.Join(dir, "probe")
			if err := os.Symlink(src, probe); err != nil {
				t.Skipf("symlinks unavailable: %v", err)
			}
			require.NoError(t, os.Remove(probe))
			strategy := newOrganizeStrategy(fs, &Config{}, nil, OSLinker{})
			plan := &OrganizePlan{SourcePath: src, TargetPath: dst, TargetDir: dir, WillMove: true, LinkMode: LinkModeSoft}
			result, err := strategy.Execute(plan)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.InstalledIdentity)
			require.Equal(t, src, result.InstalledIdentity.LinkTarget())
			require.Nil(t, result.InstalledIdentity.FileInfo())
			_, err = fsutil.ObserveVerifiedInstall(fs, dst, result.InstalledIdentity)
			require.NoError(t, err)
		})
	}
}

func verifiedLinkPlan(src, dstDir, dst string) *OrganizePlan {
	return &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: filepath.Base(src), Extension: filepath.Ext(src), MovieID: "m"},
		SourcePath: src, TargetDir: dstDir, TargetPath: dst, TargetFile: filepath.Base(dst),
		WillMove: true, moveFiles: false, LinkMode: LinkModeHard,
		Conflicts: []PlanConflict{},
	}
}

func TestOrganizeStrategy_VerifiedHardLinkRefusesSwappedSourceBeforeLink(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(fs, "/in/m.mp4", []byte("video"), 0o644))
	info, err := fs.Stat("/in/m.mp4")
	require.NoError(t, err)
	admittedSize, admittedMod := info.Size(), info.ModTime()
	verdict := errors.New("not the admitted object")
	proof := func(_ string, got os.FileInfo) error {
		if got == nil || got.Size() != admittedSize || !got.ModTime().Equal(admittedMod) {
			return verdict
		}
		return nil
	}
	require.NoError(t, afero.WriteFile(fs, "/in/m.mp4", []byte("replacement video — different size"), 0o644))

	ml := &mockLinker{}
	strategy := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, ml)
	plan := verifiedLinkPlan("/in/m.mp4", "/out/m", "/out/m/m.mp4")
	plan.BindVerifiedSource(proof)

	res, err := strategy.Execute(plan)
	require.Error(t, err)
	assert.True(t, errors.Is(err, fsutil.ErrTakeAsideForeign), "the typed refusal carries: %v", err)
	assert.True(t, errors.Is(err, verdict), "the admission verdict rides the refusal: %v", err)
	assert.False(t, fsutil.PublishRefusal(err), "a pre-publish admission refusal never classifies as a publish refusal")
	assert.False(t, fsutil.PublishCompleted(err), "nothing reached the destination")
	assert.False(t, res.Moved)
	assert.False(t, ml.hardlinkCalled, "the link verb must never run for an unadmitted source")
	exists, _ := afero.Exists(fs, "/out/m/m.mp4")
	assert.False(t, exists)
	got, _ := afero.ReadFile(fs, "/in/m.mp4")
	assert.Equal(t, "replacement video — different size", string(got), "the foreign object stays byte-intact at the source name")
}
