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

func TestLinkerPrimitives(t *testing.T) {
	t.Run("mem symlink", func(t *testing.T) {
		m := &MemLinker{}
		require.NoError(t, m.symlink("/old", "/new"))
		require.Len(t, m.Links, 1)
		assert.Equal(t, "soft", m.Links[0].Kind)
		assert.Equal(t, "/old", m.Links[0].OldName)
		assert.Equal(t, "/new", m.Links[0].NewName)
	})

	t.Run("mem copy file", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/src.txt": "hello"})
		replaced, err := (&MemLinker{}).copyFile(fs, "/src.txt", "/dst.txt")
		require.NoError(t, err)
		assert.False(t, replaced)
		assertFileContent(t, fs, "/dst.txt", "hello")
	})

	t.Run("os linker implements interface", func(t *testing.T) {
		var l linker = OSLinker{}
		assert.NotNil(t, l)
	})

	t.Run("relative symlink target resolves abs", func(t *testing.T) {
		got, err := SymlinkLinkTarget("relative/m.mkv")
		require.NoError(t, err)
		assert.True(t, filepath.IsAbs(got))
	})

	t.Run("default strategy resolved", func(t *testing.T) {
		assert.NotNil(t, ResolveStrategy(afero.NewMemMapFs(), &Config{}, nil, nil))
	})
}

func TestOrganizeStrategy_Execute_Errors(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(*organizeFixture)
		linkMode LinkMode
		move     bool
		wantErr  string
	}{
		{"unsupported link mode", func(*organizeFixture) {}, LinkMode("invalid"), false, "unsupported link mode"},
		{"hardlink cross-device", func(f *organizeFixture) { f.linker = &mockLinker{hardlinkErr: syscall.EXDEV} }, LinkModeHard, false, "same filesystem"},
		{"hardlink permission", func(f *organizeFixture) { f.linker = &mockLinker{hardlinkErr: os.ErrPermission} }, LinkModeHard, false, "permission denied"},
		{"hardlink generic", func(f *organizeFixture) { f.linker = &mockLinker{hardlinkErr: errors.New("link failed")} }, LinkModeHard, false, "failed to create hard link"},
		{"symlink permission", func(f *organizeFixture) { f.linker = &mockLinker{symlinkErr: os.ErrPermission} }, LinkModeSoft, false, "permission denied"},
		{"symlink generic", func(f *organizeFixture) { f.linker = &mockLinker{symlinkErr: errors.New("symlink failed")} }, LinkModeSoft, false, "failed to create soft link"},
		{"copy error", func(f *organizeFixture) { f.linker = &mockLinker{copyErr: errors.New("copy failed")} }, LinkModeNone, false, "failed to copy file"},
		{"read-only mkdir", func(f *organizeFixture) { f.fs = afero.NewReadOnlyFs(afero.NewMemMapFs()) }, LinkModeNone, true, "failed to create directory"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fx := newOrganizeFixture(t, tc.setup)
			res, err := fx.strategy.Execute(defaultOrganizePlan(tc.linkMode, tc.move))
			require.ErrorContains(t, err, tc.wantErr)
			require.NotNil(t, res)
		})
	}
}

func TestSameDirectoryEntry_LinkModeForceUpdatePreservesSource(t *testing.T) {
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
			res, err := newOrganizeStrategy(afero.NewOsFs(), stdCfg(""), nil, nil).
				Execute(forceAuditLinkPlan(linkFile, realFile, mode, true))
			require.NoError(t, err)
			assert.Empty(t, res.Warnings)
			info, statErr := os.Lstat(realFile)
			require.NoError(t, statErr)
			assert.True(t, info.Mode().IsRegular())
			assertFileContent(t, afero.NewOsFs(), realFile, "precious-video")
		})
	}
}

func TestMetadataArtworkStrategy_Execute_NoMove(t *testing.T) {
	plan := &OrganizePlan{
		SourcePath: "/source/ABC-123.mp4", TargetDir: "/source",
		TargetFile: "ABC-123.mp4", TargetPath: "/source/ABC-123.mp4", Conflicts: []PlanConflict{},
	}
	res, err := newMetadataArtworkStrategy(afero.NewMemMapFs(), &Config{}).Execute(plan)
	require.NoError(t, err)
	assert.False(t, res.Moved)
	assert.Equal(t, "/source/ABC-123.mp4", filepath.ToSlash(res.NewPath))
}

func TestOrganizeStrategy_VerifiedCopyDigestCapture(t *testing.T) {
	root := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(root, "in", "m.mp4")
	content := []byte("admitted primary video payload")
	seedOS(t, map[string]string{src: string(content)})
	sum := sha256.Sum256(content)
	want := hex.EncodeToString(sum[:])

	cases := []struct {
		name    string
		capture bool
		refuse  bool
		wantSum string
	}{
		{"bound proof plus capture tees the digest", true, false, want},
		{"bound proof without capture carries no digest", false, false, ""},
		{"a refusing proof publishes nothing and no digest", true, true, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dstDir := filepath.Join(root, tc.name, "m")
			require.NoError(t, os.MkdirAll(dstDir, 0o755))
			plan := &OrganizePlan{
				Match: newMatch("m", src), SourcePath: src, TargetDir: dstDir,
				TargetPath: filepath.Join(dstDir, "m.mp4"), TargetFile: "m.mp4", WillMove: true,
			}
			plan.BindVerifiedSource(func(string, os.FileInfo) error {
				if tc.refuse {
					return errors.New("not the admitted object")
				}
				return nil
			})
			if tc.capture {
				plan.BindCopyDigestCapture()
			}
			res, err := newOrganizeStrategy(fs, stdCfg(""), nil, OSLinker{}).Execute(plan)
			if tc.refuse {
				require.Error(t, err)
				assert.Empty(t, res.PrimaryCopySHA256)
				assertExists(t, fs, plan.TargetPath, false)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantSum, res.PrimaryCopySHA256)
			if tc.capture {
				assertFileContent(t, fs, plan.TargetPath, string(content))
			}
		})
	}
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
			res, err := newOrganizeStrategy(fs, &Config{}, nil, OSLinker{}).
				Execute(&OrganizePlan{SourcePath: src, TargetPath: dst, TargetDir: dir, WillMove: true, LinkMode: LinkModeSoft})
			require.NoError(t, err)
			require.NotNil(t, res.InstalledIdentity)
			require.Equal(t, src, res.InstalledIdentity.LinkTarget())
			require.Nil(t, res.InstalledIdentity.FileInfo())
			_, err = fsutil.ObserveVerifiedInstall(fs, dst, res.InstalledIdentity)
			require.NoError(t, err)
		})
	}
}

func TestOrganizeStrategy_VerifiedHardLinkRefusesSwappedSourceBeforeLink(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedMem(t, fs, map[string]string{"/in/m.mp4": "video"})
	info, err := fs.Stat("/in/m.mp4")
	require.NoError(t, err)
	admittedSize, admittedMod := info.Size(), info.ModTime()
	verdict := errors.New("not the admitted object")
	seedMem(t, fs, map[string]string{"/in/m.mp4": "replacement video — different size"})

	ml := &mockLinker{}
	plan := &OrganizePlan{
		Match: newMatch("m", "/in/m.mp4"), SourcePath: "/in/m.mp4",
		TargetDir: "/out/m", TargetPath: "/out/m/m.mp4", TargetFile: "m.mp4",
		WillMove: true, LinkMode: LinkModeHard, Conflicts: []PlanConflict{},
	}
	plan.BindVerifiedSource(func(_ string, got os.FileInfo) error {
		if got == nil || got.Size() != admittedSize || !got.ModTime().Equal(admittedMod) {
			return verdict
		}
		return nil
	})

	res, err := newOrganizeStrategy(fs, stdCfg(""), nil, ml).Execute(plan)
	require.ErrorIs(t, err, fsutil.ErrTakeAsideForeign)
	require.ErrorIs(t, err, verdict)
	assert.False(t, fsutil.PublishRefusal(err))
	assert.False(t, fsutil.PublishCompleted(err))
	assert.False(t, res.Moved)
	assert.False(t, ml.hardlinkCalled)
	assertExists(t, fs, "/out/m/m.mp4", false)
	assertFileContent(t, fs, "/in/m.mp4", "replacement video — different size")
}

var _ = models.FileMatchInfo{}
