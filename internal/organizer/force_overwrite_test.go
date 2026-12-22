package organizer

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func forceAuditOrganizer(t *testing.T) (*Organizer, afero.Fs) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	return newOrg(fs, operationmode.OperationModeOrganize, nil), fs
}

func forceAuditCmd(path string, force, move bool) OrganizeCmd {
	cmd := newCmd("ABC-123", path, "/dest", move)
	cmd.ForceUpdate = force
	return cmd
}

func plantOccupiedDest(t *testing.T, fs afero.Fs) string {
	t.Helper()
	const dst = "/dest/ABC-123/ABC-123.mkv"
	seedMem(t, fs, map[string]string{dst: "resident-bytes"})
	return dst
}

func forceAuditPlan(t *testing.T, org *Organizer, cmd OrganizeCmd) *OrganizePlan {
	t.Helper()
	plan, err := org.PlanOrganize(context.Background(), cmd)
	require.NoError(t, err)
	require.Empty(t, plan.Conflicts)
	require.NotNil(t, plan.executeStrategy)
	return plan
}

func forceAuditLinkPlan(src, dst string, mode LinkMode, force bool) *OrganizePlan {
	return &OrganizePlan{
		Match:      models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: "A.mkv", Extension: ".mkv"},
		SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: filepath.Base(dst),
		WillMove: true, moveFiles: false, LinkMode: mode, overwriteAuthorized: force,
	}
}

func newToctouWedgeFS(base afero.Fs, target string, wedge func(fs afero.Fs)) (*hookLstaterFS, *int) {
	probes := 0
	return newHookLstaterFS(base, &hookLstaterFS{
		lstat: func(b afero.Fs, path string) (os.FileInfo, bool, error) {
			if filepath.Clean(path) == filepath.Clean(target) {
				probes++
				if probes == 2 && wedge != nil {
					wedge(b)
					wedge = nil
				}
			}
			if lst, ok := b.(afero.Lstater); ok {
				return lst.LstatIfPossible(path)
			}
			info, err := b.Stat(path)
			return info, false, err
		},
	}), &probes
}

func TestForceOverwriteAudit_SameInodeNoOp_Silent(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "in", "ABC-123.mkv"), filepath.Join(dir, "dest", "ABC-123", "ABC-123.mkv")
	seedOS(t, map[string]string{src: "shared-bytes"})
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Link(src, dst))
	cmd := newCmd("ABC-123", src, filepath.Join(dir, "dest"), true)
	cmd.ForceUpdate = true
	res, err := newOrg(afero.NewOsFs(), operationmode.OperationModeOrganize, nil).Organize(context.Background(), cmd)
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)
	assertFileContent(t, afero.NewOsFs(), dst, "shared-bytes")
	assertExists(t, afero.NewOsFs(), src, true)
}

func TestForceOverwriteAudit_TOCTOU(t *testing.T) {
	const dst = "/dest/ABC-123/ABC-123.mkv"

	for _, move := range []bool{true, false} {
		label := map[bool]string{true: "move", false: "copy"}[move]
		t.Run("occupied only at execute/"+label, func(t *testing.T) {
			org, fs := forceAuditOrganizer(t)
			seedMem(t, fs, map[string]string{"/in/A.mkv": "winner-bytes"})
			plan := forceAuditPlan(t, org, forceAuditCmd("/in/A.mkv", true, move))
			if !move {
				plan.moveFiles, plan.LinkMode = false, LinkModeNone
			}
			plantOccupiedDest(t, fs)
			res, err := plan.executeStrategy.Execute(plan)
			require.NoError(t, err)
			require.True(t, res.Moved)
			require.Len(t, res.Warnings, 1)
			assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
			assertFileContent(t, fs, dst, "winner-bytes")
			if !move {
				assertExists(t, fs, "/in/A.mkv", true)
			}
		})

		t.Run("fused wedge/"+label, func(t *testing.T) {
			base := afero.NewMemMapFs()
			seedMem(t, base, map[string]string{"/in/A.mkv": "winner-bytes"})
			wedge, probes := newToctouWedgeFS(base, dst, func(fs afero.Fs) { seedMem(t, fs, map[string]string{dst: "late-resident"}) })
			res, err := newOrg(wedge, operationmode.OperationModeOrganize, nil).Organize(context.Background(), forceAuditCmd("/in/A.mkv", true, move))
			require.NoError(t, err)
			require.True(t, res.Moved)
			require.Len(t, res.Warnings, 1)
			assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
			assert.GreaterOrEqual(t, *probes, 2)
			assertFileContent(t, base, dst, "winner-bytes")
		})
	}

	t.Run("vacated at execute copy stays silent", func(t *testing.T) {
		org, fs := forceAuditOrganizer(t)
		seedMem(t, fs, map[string]string{"/in/A.mkv": "winner-bytes"})
		plantOccupiedDest(t, fs)
		plan := forceAuditPlan(t, org, forceAuditCmd("/in/A.mkv", true, false))
		plan.moveFiles, plan.LinkMode = false, LinkModeNone
		require.NoError(t, fs.Remove(dst))
		res, err := plan.executeStrategy.Execute(plan)
		require.NoError(t, err)
		require.True(t, res.Moved)
		assert.Empty(t, res.Warnings)
		assertFileContent(t, fs, dst, "winner-bytes")
	})

	t.Run("batch dup winner occupied only at plan stays silent", func(t *testing.T) {
		forceCasePosture(t, true)
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{"/in/A.mkv": "a-bytes", "/in/B.mkv": "b-bytes", dst: "plan-time-resident"})
		wedge, _ := newToctouWedgeFS(base, dst, func(fs afero.Fs) { require.NoError(t, fs.Remove(dst)) })
		org := newOrg(wedge, operationmode.OperationModeOrganize, nil)
		tracker := NewDuplicateTracker(false)
		cmdFor := func(src string) OrganizeCmd {
			c := forceAuditCmd(src, true, true)
			c.DuplicateTracker = tracker
			return c
		}
		winner, err := org.Organize(context.Background(), cmdFor("/in/A.mkv"))
		require.NoError(t, err)
		assert.True(t, winner.Moved)
		assert.Empty(t, winner.Warnings)
		loser, err := org.Organize(context.Background(), cmdFor("/in/B.mkv"))
		require.NoError(t, err)
		assert.True(t, loser.DuplicateSkipped)
		require.Len(t, loser.Warnings, 1)
		assert.Contains(t, loser.Warnings[0], "duplicate destination within batch")
		assertFileContent(t, base, dst, "a-bytes")
	})
}

func TestForceOverwriteAudit_InPlaceAndCopyFailure(t *testing.T) {
	t.Run("in-place non-dedicated move crumbs", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{
			"/pool/mixed/ABC-100 ownA.mkv":    "a-bytes",
			"/pool/mixed/DEF-999 other.mkv":   "other-tenant",
			"/pool/mixed/ABC-100 vidfile.mkv": "plant-bytes",
		})
		cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}
		cmd := newCmd("ABC-100", "/pool/mixed/ABC-100 ownA.mkv", "/dest", true)
		cmd.ForceUpdate = true
		res, err := NewOrganizer(fs, cfg, nil, ipfMatcher(t)).Organize(context.Background(), cmd)
		require.NoError(t, err)
		require.True(t, res.Moved)
		require.Equal(t, []string{authorizedOverwriteWarning("/pool/mixed/ABC-100 vidfile.mkv")}, []string{filepath.ToSlash(res.Warnings[0])})
		assertFileContent(t, fs, "/pool/mixed/ABC-100 vidfile.mkv", "a-bytes")
		assertExists(t, fs, "/pool/mixed/ABC-100 ownA.mkv", false)
	})

	t.Run("in-place no-rename-folder rename crumbs", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/pool/ABC-100 ownA.mkv": "a-bytes", "/pool/ABC-100 vidfile.mkv": "plant-bytes"})
		cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
		cmd := newCmd("ABC-100", "/pool/ABC-100 ownA.mkv", "/dest", true)
		cmd.ForceUpdate = true
		res, err := NewOrganizer(fs, cfg, nil, nil).Organize(context.Background(), cmd)
		require.NoError(t, err)
		require.True(t, res.Moved)
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning("/pool/ABC-100 vidfile.mkv"), filepath.ToSlash(res.Warnings[0]))
		assertFileContent(t, fs, "/pool/ABC-100 vidfile.mkv", "a-bytes")
	})

	t.Run("copy lane failure keeps displacement crumb", func(t *testing.T) {
		const dst = "/dest/ABC-123/ABC-123.mkv"
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/in/A.mkv": "winner-bytes", dst: "resident-bytes"})
		l := &mockLinker{copyReplaced: true, copyErr: errors.New("post-publish identity break")}
		res, err := newOrganizeStrategy(fs, stdCfg(""), nil, l).Execute(forceAuditLinkPlan("/in/A.mkv", dst, LinkModeNone, true))
		require.Error(t, err)
		require.NotNil(t, res)
		assert.False(t, res.Moved)
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
	})
}

type symlinkModeInfo struct{ os.FileInfo }

func (s symlinkModeInfo) Mode() os.FileMode { return s.FileInfo.Mode() | os.ModeSymlink }

func TestLinkInstallOccupantIsAliasAndSoftLinkAbsFailure(t *testing.T) {
	base := afero.NewMemMapFs()
	seedMem(t, base, map[string]string{"/in/src.txt": "winner", "/in/other.txt": "other"})
	srcInfo, err := base.Stat("/in/src.txt")
	require.NoError(t, err)
	otherInfo, err := base.Stat("/in/other.txt")
	require.NoError(t, err)
	assert.False(t, linkInstallOccupantIsSnapshotAlias(srcInfo, nil))
	assert.False(t, linkInstallOccupantIsSnapshotAlias(nil, srcInfo))
	assert.False(t, linkInstallOccupantIsSnapshotAlias(srcInfo, otherInfo))
	assert.False(t, linkInstallOccupantIsSnapshotAlias(symlinkModeInfo{srcInfo}, srcInfo))

	injected := errors.New("injected absolute-resolution failure")
	orig := filepathAbsFn
	filepathAbsFn = func(string) (string, error) { return "", injected }
	t.Cleanup(func() { filepathAbsFn = orig })
	fs := afero.NewMemMapFs()
	seedMem(t, fs, map[string]string{"/in/A.mkv": "winner-bytes"})
	plan := forceAuditLinkPlan("uploads/incoming-01.mkv", "/dest/ABC-123/ABC-123.mkv", LinkModeSoft, true)
	res, err := newOrganizeStrategy(fs, stdCfg(""), nil, &MemLinker{}).Execute(plan)
	require.ErrorContains(t, err, "failed to resolve source path for symlink")
	require.ErrorIs(t, err, injected)
	assert.False(t, res.Moved)
	assertExists(t, fs, plan.TargetPath, false)
}

func replayMovePostPublishFailure(t *testing.T, src, dst string, holds []byte, classError func(string) error) *atomic.Bool {
	t.Helper()
	prev := moveFileDestReplaced
	var fired atomic.Bool
	moveFileDestReplaced = func(fs afero.Fs, gotSrc, gotDst string) (bool, error) {
		if filepath.Clean(gotSrc) != filepath.Clean(src) || filepath.Clean(gotDst) != filepath.Clean(dst) {
			return prev(fs, gotSrc, gotDst)
		}
		fired.Store(true)
		landed := holds
		if landed == nil {
			var rerr error
			landed, rerr = afero.ReadFile(fs, gotSrc)
			require.NoError(t, rerr)
		}
		require.NoError(t, afero.WriteFile(fs, gotDst, landed, 0o644))
		return true, classError(gotDst)
	}
	t.Cleanup(func() { moveFileDestReplaced = prev })
	return &fired
}

func TestForceOverwriteAudit_PostPublishFailureCrumb_MoveLanes(t *testing.T) {
	idBreak := func(dst string) error {
		return fmt.Errorf("post-publish publish reverify of %s: %w: %w", dst, &os.PathError{Op: "lstat", Path: dst, Err: syscall.EIO}, fsutil.ErrPublishStagedIdentityBreak)
	}
	exhausted := func(dst string) error {
		return fmt.Errorf("%w after %d attempts for %s: %w", fsutil.ErrPublishStagedExhausted, fsutil.PublishStagedBoundAttempts, dst, fsutil.ErrPublishStagedIdentityBreak)
	}
	lanes := []struct {
		name  string
		setup func(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd)
	}{
		{"organize move lane", func(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd) {
			base := afero.NewMemMapFs()
			const src, dst = "/in/A.mkv", "/dest/ABC-123/ABC-123.mkv"
			seedMem(t, base, map[string]string{src: "winner-bytes", dst: "resident-bytes"})
			return newOrg(base, operationmode.OperationModeOrganize, nil), base, src, dst, forceAuditCmd(src, true, true)
		}},
		{"in-place non-rename move lane", func(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd) {
			base := afero.NewMemMapFs()
			const src, dst = "/pool/mixed/ABC-100 ownA.mkv", "/pool/mixed/ABC-100 vidfile.mkv"
			seedMem(t, base, map[string]string{src: "a-bytes", "/pool/mixed/DEF-999 other.mkv": "other-tenant", dst: "resident-bytes"})
			cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}
			cmd := newCmd("ABC-100", src, "/dest", true)
			cmd.ForceUpdate = true
			return NewOrganizer(base, cfg, nil, ipfMatcher(t)), base, src, dst, cmd
		}},
		{"in-place-norenamefolder lane", func(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd) {
			base := afero.NewMemMapFs()
			const src, dst = "/pool/ABC-100 ownA.mkv", "/pool/ABC-100 vidfile.mkv"
			seedMem(t, base, map[string]string{src: "a-bytes", dst: "resident-bytes"})
			cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
			cmd := newCmd("ABC-100", src, "/dest", true)
			cmd.ForceUpdate = true
			return NewOrganizer(base, cfg, nil, nil), base, src, dst, cmd
		}},
	}
	assertCrumb := func(t *testing.T, res *OrganizeResult, err error, dst string, classes ...error) {
		t.Helper()
		require.Error(t, err)
		for _, c := range classes {
			assert.ErrorIs(t, err, c)
		}
		assert.NotErrorIs(t, err, fsutil.ErrPublishCompleted)
		require.NotNil(t, res)
		assert.False(t, res.Moved || res.DuplicateSkipped)
		assert.True(t, res.PrePublication)
		assert.Equal(t, filepath.ToSlash(dst), filepath.ToSlash(res.NewPath))
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
	}
	for _, lane := range lanes {
		t.Run(lane.name+"/identity-break", func(t *testing.T) {
			org, fs, src, dst, cmd := lane.setup(t)
			fired := replayMovePostPublishFailure(t, src, dst, nil, idBreak)
			res, err := org.Organize(context.Background(), cmd)
			require.True(t, fired.Load())
			assertCrumb(t, res, err, dst, fsutil.ErrPublishStagedIdentityBreak)
			got, _ := afero.ReadFile(fs, dst)
			ret, _ := afero.ReadFile(fs, src)
			assert.Equal(t, ret, got)
			assert.NotEqual(t, "resident-bytes", string(got))
		})
		t.Run(lane.name+"/republish-exhaustion", func(t *testing.T) {
			org, fs, src, dst, cmd := lane.setup(t)
			fired := replayMovePostPublishFailure(t, src, dst, []byte("foreign-plant"), exhausted)
			res, err := org.Organize(context.Background(), cmd)
			require.True(t, fired.Load())
			assertCrumb(t, res, err, dst, fsutil.ErrPublishStagedExhausted, fsutil.ErrPublishStagedIdentityBreak)
			assertFileContent(t, fs, dst, "foreign-plant")
			assertExists(t, fs, src, true)
		})
	}
}

type copyWindowWedgeFs struct {
	afero.Fs
	slowSrc      string
	stageStart   chan struct{}
	stageStartAt time.Time
	release      chan struct{}
	stageOnce    sync.Once
	publishAt    time.Time
}

func (w *copyWindowWedgeFs) Open(name string) (afero.File, error) {
	f, err := w.Fs.Open(name)
	if err != nil || filepath.Clean(name) != filepath.Clean(w.slowSrc) {
		return f, err
	}
	return &wedgeSourceFile{File: f, w: w}, nil
}

func (w *copyWindowWedgeFs) Rename(oldname, newname string) error {
	w.publishAt = time.Now()
	return w.Fs.Rename(oldname, newname)
}

type wedgeSourceFile struct {
	afero.File
	w       *copyWindowWedgeFs
	stalled bool
}

func (s *wedgeSourceFile) Read(p []byte) (int, error) {
	if !s.stalled {
		s.stalled = true
		s.w.stageOnce.Do(func() {
			s.w.stageStartAt = time.Now()
			close(s.w.stageStart)
		})
		<-s.w.release
	}
	return s.File.Read(p)
}

func TestForceOverwriteAudit_PublishBound_Windows(t *testing.T) {
	t.Run("copy lane window", func(t *testing.T) {
		if testing.Short() {
			t.Skip("os-level staging fixture")
		}
		drive := func(t *testing.T, preSeed bool, mutate func(afero.Fs, string)) (*OrganizeResult, afero.Fs, string) {
			t.Helper()
			dir := t.TempDir()
			fs := afero.NewOsFs()
			src, dst := filepath.Join(dir, "in", "A.mkv"), filepath.Join(dir, "dest", "ABC-123", "ABC-123.mkv")
			seedOS(t, map[string]string{src: "winner-bytes"})
			if preSeed {
				seedOS(t, map[string]string{dst: "resident-bytes"})
			}
			wedge := &copyWindowWedgeFs{Fs: fs, slowSrc: src, stageStart: make(chan struct{}), release: make(chan struct{})}
			org := newOrg(wedge, operationmode.OperationModeOrganize, nil)
			cmd := newCmd("ABC-123", src, filepath.Dir(filepath.Dir(dst)), false)
			cmd.ForceUpdate = true
			plan := forceAuditPlan(t, org, cmd)
			plan.moveFiles, plan.LinkMode = false, LinkModeNone
			done := make(chan applyOutcome, 1)
			go func() { r, err := plan.executeStrategy.Execute(plan); done <- applyOutcome{r, err} }()
			<-wedge.stageStart
			wedgeAt := time.Now()
			mutate(fs, dst)
			time.Sleep(60 * time.Millisecond)
			close(wedge.release)
			out := <-done
			require.NoError(t, out.err)
			require.False(t, wedge.publishAt.IsZero())
			assert.True(t, wedge.publishAt.After(wedgeAt))
			return out.res, fs, dst
		}

		res, fs, dst := drive(t, false, func(b afero.Fs, d string) { seedMem(t, b, map[string]string{d: "planted-foreign-bytes"}) })
		require.True(t, res.Moved)
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
		assertFileContent(t, fs, dst, "winner-bytes")

		res, fs, dst = drive(t, true, func(b afero.Fs, d string) { require.NoError(t, b.Remove(d)) })
		require.True(t, res.Moved)
		assert.Empty(t, res.Warnings)
		assertFileContent(t, fs, dst, "winner-bytes")
	})

	t.Run("move lane window", func(t *testing.T) {
		const dst = "/dest/ABC-123/ABC-123.mkv"
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{"/in/A.mkv": "winner-bytes"})
		var once sync.Once
		org := newOrg(&hookFS{Fs: base, mkdirAll: func(b afero.Fs, p string, perm os.FileMode) error {
			err := b.MkdirAll(p, perm)
			if filepath.Clean(p) == filepath.Clean("/dest/ABC-123") {
				once.Do(func() { seedMem(t, b, map[string]string{dst: "planted-foreign-bytes"}) })
			}
			return err
		}}, operationmode.OperationModeOrganize, nil)
		plan := forceAuditPlan(t, org, forceAuditCmd("/in/A.mkv", true, true))
		res, err := plan.executeStrategy.Execute(plan)
		require.NoError(t, err)
		require.True(t, res.Moved)
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
		assertFileContent(t, base, dst, "winner-bytes")
		assertExists(t, base, "/in/A.mkv", false)
	})

	t.Run("failed publish no crumb", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{"/pool/ABC-100 ownA.mkv": "a-bytes"})
		cfg := &Config{FolderFormat: "<ID>", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder}
		org := NewOrganizer(&hookFS{Fs: base, rename: func(b afero.Fs, oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean("/pool/ABC-100 vidfile.mkv") {
				return errors.New("simulated publish denial")
			}
			return b.Rename(oldname, newname)
		}}, cfg, nil, nil)
		cmd := newCmd("ABC-100", "/pool/ABC-100 ownA.mkv", "/dest", true)
		cmd.ForceUpdate = true
		_, err := org.Organize(context.Background(), cmd)
		require.ErrorContains(t, err, "failed to rename file")
		assertFileContent(t, base, "/pool/ABC-100 ownA.mkv", "a-bytes")
	})

	t.Run("link lane window", func(t *testing.T) {
		const dst = "/dest/ABC-123/ABC-123.mkv"
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{"/in/A.mkv": "winner-bytes"})
		probes := 0
		fs := newHookLstaterFS(base, &hookLstaterFS{lstat: func(b afero.Fs, p string) (os.FileInfo, bool, error) {
			info, did, err := b.(afero.Lstater).LstatIfPossible(p)
			if filepath.Clean(p) == filepath.Clean(dst) {
				if probes++; probes == 2 {
					seedMem(t, b, map[string]string{dst: "planted-foreign-bytes"})
				}
			}
			return info, did, err
		}})
		ml := &MemLinker{}
		res, err := newOrganizeStrategy(fs, stdCfg(""), nil, ml).Execute(forceAuditLinkPlan("/in/A.mkv", dst, LinkModeHard, true))
		require.NoError(t, err)
		require.True(t, res.Moved)
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
		require.Len(t, ml.Links, 1)
	})

	t.Run("inner rename window", func(t *testing.T) {
		const target = "/pool/shared/ABC-100 vidfile.mkv"
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{"/pool/oldA/ABC-100 ownA.mkv": "a-bytes"})
		var once sync.Once
		fs := newHookLstaterFS(base, &hookLstaterFS{lstat: func(b afero.Fs, p string) (os.FileInfo, bool, error) {
			if filepath.Clean(p) == filepath.Clean("/pool/shared/ABC-100 ownA.mkv") {
				once.Do(func() { seedMem(t, b, map[string]string{target: "planted-foreign-bytes"}) })
			}
			return b.(afero.Lstater).LstatIfPossible(p)
		}})
		cfg := &Config{FolderFormat: "shared", FileFormat: "<ID> vidfile", RenameFile: true, OperationMode: operationmode.OperationModeInPlace}
		cmd := newCmd("ABC-100", "/pool/oldA/ABC-100 ownA.mkv", "/dest", true)
		cmd.ForceUpdate = true
		res, err := NewOrganizer(fs, cfg, nil, ipfMatcher(t)).Organize(context.Background(), cmd)
		require.NoError(t, err)
		require.True(t, res.Moved && res.InPlaceRenamed)
		require.Len(t, res.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(target), filepath.ToSlash(res.Warnings[0]))
		assertFileContent(t, base, target, "a-bytes")
	})
}

func TestOrganizer_ForceRenameFileOverridesDisabledConfig(t *testing.T) {
	fs := afero.NewMemMapFs()
	seedMem(t, fs, map[string]string{"/source/old.mp4": "video"})
	org := NewOrganizer(fs, &Config{FileFormat: "<ID>", RenameFile: false, OperationMode: operationmode.OperationModeOrganize}, nil, nil)
	cmd := OrganizeCmd{
		Match: newMatch("ABC-123", "/source/old.mp4"), Movie: &models.Movie{ID: "ABC-123"},
		MoveFiles: true, ForceUpdate: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder, ForceRenameFile: true,
	}
	plan, err := org.PlanOrganize(context.Background(), cmd)
	require.NoError(t, err)
	assert.Equal(t, "/source/ABC-123.mp4", filepath.ToSlash(plan.TargetPath))
	assertExists(t, fs, plan.TargetPath, false)
	res, err := org.Organize(context.Background(), cmd)
	require.NoError(t, err)
	assert.Equal(t, plan.TargetPath, res.NewPath)
	assert.True(t, res.Moved)
	assertFileContent(t, fs, res.NewPath, "video")
	assert.False(t, org.config.RenameFile)
	assert.Equal(t, operationmode.OperationModeOrganize, org.config.OperationMode)
}
