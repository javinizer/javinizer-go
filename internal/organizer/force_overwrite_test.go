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
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	return org, fs
}

func forceAuditCmd(path string, force, move bool) OrganizeCmd {
	return OrganizeCmd{
		Match:       models.FileMatchInfo{MovieID: "ABC-123", Path: path, Name: filepath.Base(path), Extension: filepath.Ext(path)},
		Movie:       &models.Movie{ID: "ABC-123"},
		DestDir:     "/dest",
		MoveFiles:   move,
		LinkMode:    LinkModeNone,
		ForceUpdate: force,
	}
}

func plantOccupiedDest(t *testing.T, fs afero.Fs) string {
	t.Helper()
	const dst = "/dest/ABC-123/ABC-123.mkv"
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("resident-bytes"), 0o644))
	return dst
}

func TestForceOverwriteAudit_SameInodeNoOp_Silent(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "ABC-123.mkv")
	dst := filepath.Join(dir, "dest", "ABC-123", "ABC-123.mkv")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("shared-bytes"), 0o644))
	require.NoError(t, os.Link(src, dst))

	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}
	org := NewOrganizer(fs, cfg, nil, nil)

	result, err := org.Organize(context.Background(), OrganizeCmd{
		Match:       models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: "ABC-123.mkv", Extension: ".mkv"},
		Movie:       &models.Movie{ID: "ABC-123"},
		DestDir:     filepath.Join(dir, "dest"),
		MoveFiles:   true,
		ForceUpdate: true,
	})
	require.NoError(t, err)
	assert.Empty(t, result.Warnings, "a same-inode no-op replaced nothing — no crumb")
	content, readErr := os.ReadFile(dst)
	require.NoError(t, readErr)
	assert.Equal(t, []byte("shared-bytes"), content)
	srcExists, statErr := afero.Exists(fs, src)
	require.NoError(t, statErr)
	assert.True(t, srcExists, "the no-op never removed the source")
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

func forceAuditPlan(t *testing.T, org *Organizer, cmd OrganizeCmd) *OrganizePlan {
	t.Helper()
	plan, err := org.PlanOrganize(context.Background(), cmd)
	require.NoError(t, err)
	require.Empty(t, plan.Conflicts, "force suppresses the file-occupation conflict at plan; other kinds must not appear in these fixtures")
	require.NotNil(t, plan.executeStrategy)
	return plan
}

func forceAuditPlanCopy(t *testing.T, org *Organizer, cmd OrganizeCmd) *OrganizePlan {
	t.Helper()
	plan := forceAuditPlan(t, org, cmd)
	plan.moveFiles = false
	plan.LinkMode = LinkModeNone
	return plan
}

func TestForceOverwriteAudit_TOCTOU_OccupiedOnlyAtExecute(t *testing.T) {
	t.Run("move leg: occupant planted post-plan crumbs", func(t *testing.T) {
		org, fs := forceAuditOrganizer(t)
		require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		plan := forceAuditPlan(t, org, forceAuditCmd("/in/A.mkv", true, true))

		dst := plantOccupiedDest(t, fs)

		result, err := plan.executeStrategy.Execute(plan)
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1,
			"the execute leg replaced resident bytes the plan never saw — the crumb must fire")
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))

		content, readErr := afero.ReadFile(fs, dst)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("winner-bytes"), content, "the late resident's bytes were really replaced")
	})

	t.Run("copy leg: occupant planted post-plan crumbs", func(t *testing.T) {
		org, fs := forceAuditOrganizer(t)
		require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		plan := forceAuditPlanCopy(t, org, forceAuditCmd("/in/A.mkv", true, false))

		dst := plantOccupiedDest(t, fs)

		result, err := plan.executeStrategy.Execute(plan)
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))

		content, readErr := afero.ReadFile(fs, dst)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("winner-bytes"), content)
		srcExists, statErr := afero.Exists(fs, "/in/A.mkv")
		require.NoError(t, statErr)
		assert.True(t, srcExists, "a copy retains its source")
	})
}

func TestForceOverwriteAudit_TOCTOU_VacatedAtExecute(t *testing.T) {

	t.Run("copy leg: occupant removed post-plan stays silent", func(t *testing.T) {
		org, fs := forceAuditOrganizer(t)
		require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		dst := plantOccupiedDest(t, fs)
		plan := forceAuditPlanCopy(t, org, forceAuditCmd("/in/A.mkv", true, false))

		require.NoError(t, fs.Remove(dst))

		result, err := plan.executeStrategy.Execute(plan)
		require.NoError(t, err)
		require.True(t, result.Moved)
		assert.Empty(t, result.Warnings)
		content, readErr := afero.ReadFile(fs, dst)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("winner-bytes"), content)
	})
}

func TestForceOverwriteAudit_TOCTOU_FusedWedge(t *testing.T) {
	fusedCfg := func() *Config {
		return &Config{
			FolderFormat:  "<ID>",
			FileFormat:    "<ID>",
			RenameFile:    true,
			OperationMode: operationmode.OperationModeOrganize,
		}
	}
	const dst = "/dest/ABC-123/ABC-123.mkv"

	t.Run("move: occupant planted inside the plan-execute window crumbs", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/in", 0o755))
		require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		wedge, probes := newToctouWedgeFS(base, dst, func(fs afero.Fs) {
			require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, afero.WriteFile(fs, dst, []byte("late-resident"), 0o644))
		})
		org := NewOrganizer(wedge, fusedCfg(), nil, nil)

		result, err := org.Organize(context.Background(), forceAuditCmd("/in/A.mkv", true, true))
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1, "the execute-time classification saw the wedged-in occupant")
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))
		assert.GreaterOrEqual(t, *probes, 2, "the wedge really fired between plan and execute")
		content, readErr := afero.ReadFile(base, dst)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("winner-bytes"), content)
	})

	t.Run("copy: occupant planted inside the plan-execute window crumbs", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/in", 0o755))
		require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		wedge, _ := newToctouWedgeFS(base, dst, func(fs afero.Fs) {
			require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, afero.WriteFile(fs, dst, []byte("late-resident"), 0o644))
		})
		org := NewOrganizer(wedge, fusedCfg(), nil, nil)

		result, err := org.Organize(context.Background(), forceAuditCmd("/in/A.mkv", true, false))
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))
	})

}

func TestForceOverwriteAudit_BatchDup_TOCTOUInterplay(t *testing.T) {
	const dst = "/dest/ABC-123/ABC-123.mkv"
	batchOrg := func(base afero.Fs) *Organizer {
		require.NoError(t, base.MkdirAll("/in", 0o755))
		require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("a-bytes"), 0o644))
		require.NoError(t, afero.WriteFile(base, "/in/B.mkv", []byte("b-bytes"), 0o644))
		return NewOrganizer(base, &Config{
			FolderFormat:  "<ID>",
			FileFormat:    "<ID>",
			RenameFile:    true,
			OperationMode: operationmode.OperationModeOrganize,
		}, nil, nil)
	}
	batchCmd := func(src string, tracker *DuplicateTracker) OrganizeCmd {
		return OrganizeCmd{
			Match:            models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: filepath.Base(src), Extension: ".mkv"},
			Movie:            &models.Movie{ID: "ABC-123"},
			DestDir:          "/dest",
			MoveFiles:        true,
			ForceUpdate:      true,
			DuplicateTracker: tracker,
		}
	}

	t.Run("winner occupied only at plan: no crumb anywhere — only the loser dup demotion", func(t *testing.T) {
		forceCasePosture(t, true)
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o755))
		require.NoError(t, afero.WriteFile(base, dst, []byte("plan-time-resident"), 0o644))
		wedge, _ := newToctouWedgeFS(base, dst, func(fs afero.Fs) {
			require.NoError(t, fs.Remove(dst))
		})
		org := batchOrg(wedge)
		tracker := NewDuplicateTracker(false)

		winner, err := org.Organize(context.Background(), batchCmd("/in/A.mkv", tracker))
		require.NoError(t, err)
		require.True(t, winner.Moved)
		assert.Empty(t, winner.Warnings,
			"occupied at plan, vacant at execute: the winner replaced NOTHING (false-positive wedge)")

		loser, err := org.Organize(context.Background(), batchCmd("/in/B.mkv", tracker))
		require.NoError(t, err)
		require.True(t, loser.DuplicateSkipped)
		require.Len(t, loser.Warnings, 1, "exactly the dup demotion — no crumb leaked from any plan")
		assert.Contains(t, loser.Warnings[0], "duplicate destination within batch")

		content, readErr := afero.ReadFile(base, dst)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content)
	})
}

func forceAuditStrategy(t *testing.T, l linker) (*organizeStrategy, afero.Fs, string) {
	t.Helper()
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(fs, "/in/A.mkv", []byte("winner-bytes"), 0o644))
	strategy := newOrganizeStrategy(fs, &Config{
		FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
	}, nil, l)
	return strategy, fs, "/in/A.mkv"
}

func forceAuditLinkPlan(src, dst string, mode LinkMode, force bool) *OrganizePlan {
	return &OrganizePlan{
		Match:      models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: "A.mkv", Extension: ".mkv"},
		SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: filepath.Base(dst),
		WillMove: true, moveFiles: false, LinkMode: mode, overwriteAuthorized: force,
	}
}

func TestForceOverwriteAudit_InPlaceLanes(t *testing.T) {
	inPlaceCmd := func(src, name string, force bool) OrganizeCmd {
		return OrganizeCmd{
			Match:       models.FileMatchInfo{MovieID: "ABC-100", Path: src, Name: name, Extension: ".mkv"},
			Movie:       &models.Movie{ID: "ABC-100"},
			DestDir:     "/dest",
			MoveFiles:   true,
			ForceUpdate: force,
		}
	}

	t.Run("in-place non-dedicated move replacing a foreign occupant crumbs", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		cfg := &Config{
			FolderFormat: "<ID>", FileFormat: "<ID> vidfile",
			RenameFile: true, OperationMode: operationmode.OperationModeInPlace,
		}
		require.NoError(t, fs.MkdirAll("/pool/mixed", 0o755))
		require.NoError(t, afero.WriteFile(fs, "/pool/mixed/ABC-100 ownA.mkv", []byte("a-bytes"), 0o644))
		require.NoError(t, afero.WriteFile(fs, "/pool/mixed/DEF-999 other.mkv", []byte("other-tenant"), 0o644),
			"a second-ID tenant keeps the folder mixed (non-dedicated → non-rename move lane)")
		require.NoError(t, afero.WriteFile(fs, "/pool/mixed/ABC-100 vidfile.mkv", []byte("plant-bytes"), 0o644))
		org := NewOrganizer(fs, cfg, nil, ipfMatcher(t))

		result, err := org.Organize(context.Background(), inPlaceCmd("/pool/mixed/ABC-100 ownA.mkv", "ABC-100 ownA.mkv", true))
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning("/pool/mixed/ABC-100 vidfile.mkv"),
			filepath.ToSlash(result.Warnings[0]))
		content, readErr := afero.ReadFile(fs, "/pool/mixed/ABC-100 vidfile.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content)
		srcExists, statErr := afero.Exists(fs, "/pool/mixed/ABC-100 ownA.mkv")
		require.NoError(t, statErr)
		assert.False(t, srcExists, "the move landed")
	})
}

func TestForceOverwriteAudit_InPlaceNoRenameFolderLane(t *testing.T) {
	fixture := func(t *testing.T, plant bool) (*Organizer, afero.Fs) {
		t.Helper()
		fs := afero.NewMemMapFs()
		cfg := &Config{
			FolderFormat: "<ID>", FileFormat: "<ID> vidfile",
			RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder,
		}
		require.NoError(t, fs.MkdirAll("/pool", 0o755))
		require.NoError(t, afero.WriteFile(fs, "/pool/ABC-100 ownA.mkv", []byte("a-bytes"), 0o644))
		if plant {
			require.NoError(t, afero.WriteFile(fs, "/pool/ABC-100 vidfile.mkv", []byte("plant-bytes"), 0o644))
		}
		return NewOrganizer(fs, cfg, nil, nil), fs
	}
	cmd := func(force bool) OrganizeCmd {
		return OrganizeCmd{
			Match:       models.FileMatchInfo{MovieID: "ABC-100", Path: "/pool/ABC-100 ownA.mkv", Name: "ABC-100 ownA.mkv", Extension: ".mkv"},
			Movie:       &models.Movie{ID: "ABC-100"},
			DestDir:     "/dest",
			MoveFiles:   true,
			ForceUpdate: force,
		}
	}

	t.Run("authorized rename replacing a foreign occupant crumbs", func(t *testing.T) {
		org, fs := fixture(t, true)
		result, err := org.Organize(context.Background(), cmd(true))
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1)
		assert.Equal(t, authorizedOverwriteWarning("/pool/ABC-100 vidfile.mkv"), filepath.ToSlash(result.Warnings[0]))
		content, readErr := afero.ReadFile(fs, "/pool/ABC-100 vidfile.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content, "the plant's bytes were replaced")
	})

}

type failingCopyLinker struct {
	MemLinker
	destReplaced bool
	err          error
}

func (f *failingCopyLinker) copyFile(_ afero.Fs, _, _ string) (bool, error) {
	return f.destReplaced, f.err
}

func TestForceOverwriteAudit_CopyLaneFailure_KeepsUnionedDisplacementCrumb(t *testing.T) {
	const dst = "/dest/ABC-123/ABC-123.mkv"
	l := &failingCopyLinker{destReplaced: true, err: errors.New("post-publish identity break")}
	strategy, fs, src := forceAuditStrategy(t, l)
	require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(fs, dst, []byte("resident-bytes"), 0o644))

	result, err := strategy.Execute(forceAuditLinkPlan(src, dst, LinkModeNone, true))
	require.Error(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Moved)
	require.Len(t, result.Warnings, 1,
		"the publish displaced the resident before failing — the unioned evidence rides the FAILED result")
	assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))
}

func TestLinkInstallOccupantIsAlias_GuardBranches(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, afero.WriteFile(base, "/in/src.txt", []byte("winner"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/in/other.txt", []byte("other"), 0o644))

	srcInfo, err := base.Stat("/in/src.txt")
	require.NoError(t, err)
	otherInfo, err := base.Stat("/in/other.txt")
	require.NoError(t, err)

	assert.False(t, linkInstallOccupantIsSnapshotAlias(srcInfo, nil),
		"nil occupant (vacant probe) never excludes")
	assert.False(t, linkInstallOccupantIsSnapshotAlias(nil, srcInfo),
		"nil source snapshot (lookup failed/deferred) never excludes foreign bytes")
	assert.False(t, linkInstallOccupantIsSnapshotAlias(srcInfo, otherInfo))

	symlinkFs := newHookLstaterFS(base, &hookLstaterFS{
		lstat: func(b afero.Fs, path string) (os.FileInfo, bool, error) {
			if path == "/in/src-link.txt" {
				return symlinkModeInfo{srcInfo}, true, nil
			}
			if lst, ok := b.(afero.Lstater); ok {
				return lst.LstatIfPossible(path)
			}
			info, err := b.Stat(path)
			return info, false, err
		},
	})
	symlinkSnapshot, _, err := symlinkFs.LstatIfPossible("/in/src-link.txt")
	require.NoError(t, err)
	require.NotNil(t, symlinkSnapshot)
	assert.False(t, linkInstallOccupantIsSnapshotAlias(symlinkSnapshot, srcInfo),
		"symlink source object never aliases the occupant inode")

}

type symlinkModeInfo struct{ os.FileInfo }

func (s symlinkModeInfo) Mode() os.FileMode { return s.FileInfo.Mode() | os.ModeSymlink }

var errInjectedAbs = errors.New("injected absolute-resolution failure")

func TestForceOverwriteAudit_LinkSoft_AbsolutizationFailureIsClean(t *testing.T) {
	strategy, fs, _ := forceAuditStrategy(t, &MemLinker{})
	plan := forceAuditLinkPlan("uploads/incoming-01.mkv", "/dest/ABC-123/ABC-123.mkv", LinkModeSoft, true)

	orig := filepathAbsFn
	filepathAbsFn = func(string) (string, error) { return "", errInjectedAbs }
	t.Cleanup(func() { filepathAbsFn = orig })

	result, err := strategy.Execute(plan)
	require.Error(t, err, "an injected absolutization failure must surface")
	require.ErrorContains(t, err, "failed to resolve source path for symlink")
	require.ErrorIs(t, err, errInjectedAbs)
	require.NotNil(t, result)
	assert.False(t, result.Moved, "a doomed source path may not settle")
	_, statErr := fs.Stat(plan.TargetPath)
	assert.ErrorIs(t, statErr, os.ErrNotExist, "nothing written at the destination")
}

func identityBreakReplayError(dst string) error {
	return fmt.Errorf("post-publish publish reverify of %s: %w: %w", dst,
		&os.PathError{Op: "lstat", Path: dst, Err: syscall.EIO},
		fsutil.ErrPublishStagedIdentityBreak)
}

func republishExhaustedReplayError(dst string) error {
	return fmt.Errorf("%w after %d attempts for %s: %w",
		fsutil.ErrPublishStagedExhausted, fsutil.PublishStagedBoundAttempts, dst,
		fsutil.ErrPublishStagedIdentityBreak)
}

func replayMovePostPublishFailure(t *testing.T, src, dst string, holds []byte, replaced bool, classError func(dst string) error) *atomic.Bool {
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
			staged, rerr := afero.ReadFile(fs, gotSrc)
			require.NoError(t, rerr, "the replay stages from the source exactly like the real verb")
			landed = staged
		}
		require.NoError(t, afero.WriteFile(fs, gotDst, landed, 0o644),
			"replay the landed publish's byte state over the destination — the resident is displaced")
		return replaced, classError(gotDst)
	}
	t.Cleanup(func() { moveFileDestReplaced = prev })
	return &fired
}

func assertFailedWithDisplacementCrumb(t *testing.T, result *OrganizeResult, err error, dst string, classes ...error) {
	t.Helper()
	require.Error(t, err)
	for _, class := range classes {
		assert.True(t, errors.Is(err, class), "the typed identity class stays unwrap-reachable: %v", class)
	}
	assert.False(t, errors.Is(err, fsutil.ErrPublishCompleted),
		"the identity classes never wrap publish-completed — the pre-fix crumb gate keyed exactly on that class and dropped this crumb")
	require.NotNil(t, result)
	assert.False(t, result.Moved,
		"the source is retained — this failure journals ONCE as the failed-and-retained row, never as a clean move/replace alongside it")
	assert.False(t, result.DuplicateSkipped)
	assert.True(t, result.PrePublication,
		"the compensation axis stays DISTINCT from the evidence axis: without publish-completed typing the destination name is not provably this operation's own object, so the claim does not settle")
	assert.Equal(t, filepath.ToSlash(dst), filepath.ToSlash(result.NewPath),
		"the failed event still names the destination the displacement happened against")
	require.Len(t, result.Warnings, 1,
		"the displaced resident bytes keep their audit crumb on the FAILED result — the regression this wave closes")
	assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))
}

type postPublishMoveLaneFixture struct {
	name  string
	setup func(t *testing.T) (org *Organizer, fs afero.Fs, src, dst string, cmd OrganizeCmd)
}

func postPublishOrganizeMoveLane(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd) {
	t.Helper()
	base := afero.NewMemMapFs()
	const (
		src = "/in/A.mkv"
		dst = "/dest/ABC-123/ABC-123.mkv"
	)
	require.NoError(t, base.MkdirAll("/in", 0o755))
	require.NoError(t, afero.WriteFile(base, src, []byte("winner-bytes"), 0o644))
	require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, afero.WriteFile(base, dst, []byte("resident-bytes"), 0o644))
	org := NewOrganizer(base, &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
	return org, base, src, dst, forceAuditCmd(src, true, true)
}

func postPublishInPlaceMoveLane(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd) {
	t.Helper()
	base := afero.NewMemMapFs()
	const (
		src = "/pool/mixed/ABC-100 ownA.mkv"
		dst = "/pool/mixed/ABC-100 vidfile.mkv"
	)
	require.NoError(t, base.MkdirAll("/pool/mixed", 0o755))
	require.NoError(t, afero.WriteFile(base, src, []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, "/pool/mixed/DEF-999 other.mkv", []byte("other-tenant"), 0o644))
	require.NoError(t, afero.WriteFile(base, dst, []byte("resident-bytes"), 0o644))
	org := NewOrganizer(base, &Config{
		FolderFormat: "<ID>", FileFormat: "<ID> vidfile",
		RenameFile: true, OperationMode: operationmode.OperationModeInPlace,
	}, nil, ipfMatcher(t))
	cmd := OrganizeCmd{
		Match:       models.FileMatchInfo{MovieID: "ABC-100", Path: src, Name: "ABC-100 ownA.mkv", Extension: ".mkv"},
		Movie:       &models.Movie{ID: "ABC-100"},
		DestDir:     "/dest",
		MoveFiles:   true,
		ForceUpdate: true,
	}
	return org, base, src, dst, cmd
}

func postPublishNoRenameFolderLane(t *testing.T) (*Organizer, afero.Fs, string, string, OrganizeCmd) {
	t.Helper()
	base := afero.NewMemMapFs()
	const (
		src = "/pool/ABC-100 ownA.mkv"
		dst = "/pool/ABC-100 vidfile.mkv"
	)
	require.NoError(t, base.MkdirAll("/pool", 0o755))
	require.NoError(t, afero.WriteFile(base, src, []byte("a-bytes"), 0o644))
	require.NoError(t, afero.WriteFile(base, dst, []byte("resident-bytes"), 0o644))
	org := NewOrganizer(base, &Config{
		FolderFormat: "<ID>", FileFormat: "<ID> vidfile",
		RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder,
	}, nil, nil)
	cmd := OrganizeCmd{
		Match:       models.FileMatchInfo{MovieID: "ABC-100", Path: src, Name: "ABC-100 ownA.mkv", Extension: ".mkv"},
		Movie:       &models.Movie{ID: "ABC-100"},
		DestDir:     "/dest",
		MoveFiles:   true,
		ForceUpdate: true,
	}
	return org, base, src, dst, cmd
}

func TestForceOverwriteAudit_PostPublishFailureCrumb_MoveLanes(t *testing.T) {
	lanes := []postPublishMoveLaneFixture{
		{name: "organize move lane", setup: postPublishOrganizeMoveLane},
		{name: "in-place non-rename move lane", setup: postPublishInPlaceMoveLane},
		{name: "in-place-norenamefolder lane", setup: postPublishNoRenameFolderLane},
	}
	for _, lane := range lanes {
		t.Run(lane.name+"/identity-break: FAILED result carries the crumb", func(t *testing.T) {
			org, fs, src, dst, cmd := lane.setup(t)
			fired := replayMovePostPublishFailure(t, src, dst, nil, true, identityBreakReplayError)

			result, err := org.Organize(context.Background(), cmd)
			require.True(t, fired.Load(), "the seam fired at the move publish %s -> %s", src, dst)
			assertFailedWithDisplacementCrumb(t, result, err, dst, fsutil.ErrPublishStagedIdentityBreak)

			content, derr := afero.ReadFile(fs, dst)
			require.NoError(t, derr, "the publish landed — the destination carries this operation's bytes")
			retained, serr := afero.ReadFile(fs, src)
			require.NoError(t, serr, "the source is preserved byte-intact (#224 keep-both)")
			assert.Equal(t, retained, content,
				"the destination now names the SOURCE's bytes — the resident was really displaced by the publish the identity break post-dates")
			assert.NotEqual(t, "resident-bytes", string(content))
		})

		t.Run(lane.name+"/republish exhaustion: FAILED result carries the crumb", func(t *testing.T) {
			org, fs, src, dst, cmd := lane.setup(t)
			const plant = "foreign-plant"
			fired := replayMovePostPublishFailure(t, src, dst, []byte(plant), true, republishExhaustedReplayError)

			result, err := org.Organize(context.Background(), cmd)
			require.True(t, fired.Load(), "the seam fired at the move publish %s -> %s", src, dst)
			assertFailedWithDisplacementCrumb(t, result, err, dst,
				fsutil.ErrPublishStagedExhausted, fsutil.ErrPublishStagedIdentityBreak)

			content, derr := afero.ReadFile(fs, dst)
			require.NoError(t, derr)
			assert.Equal(t, []byte(plant), content,
				"the post-publish occupant is preserved byte-intact (never unverified-deleted); the crumb discloses the RESIDENT's displacement regardless")
			_, serr := afero.ReadFile(fs, src)
			require.NoError(t, serr, "the source is preserved (#224 keep-both — the identity classes consume nothing)")
		})
	}
}

type copyWindowWedgeFs struct {
	afero.Fs
	slowSrc string

	stageStart   chan struct{}
	stageStartAt time.Time
	release      chan struct{}
	stageOnce    sync.Once
	publishAt    time.Time
}

func (w *copyWindowWedgeFs) Open(name string) (afero.File, error) {
	f, err := w.Fs.Open(name)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(name) != filepath.Clean(w.slowSrc) {
		return f, nil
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

func driveCopyWindowWedge(t *testing.T, base afero.Fs, src, dst string, window time.Duration, mutate func(fs afero.Fs)) (*OrganizeResult, time.Duration) {
	t.Helper()
	require.NoError(t, base.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, afero.WriteFile(base, src, []byte("winner-bytes"), 0o644))

	wedge := &copyWindowWedgeFs{
		Fs:         base,
		slowSrc:    src,
		stageStart: make(chan struct{}),
		release:    make(chan struct{}),
	}
	org := NewOrganizer(wedge, &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
	plan, err := org.PlanOrganize(context.Background(), OrganizeCmd{
		Match:       models.FileMatchInfo{MovieID: "ABC-123", Path: src, Name: filepath.Base(src), Extension: filepath.Ext(src)},
		Movie:       &models.Movie{ID: "ABC-123"},
		DestDir:     mustDestinationRoot(t, dst),
		MoveFiles:   false,
		LinkMode:    LinkModeNone,
		ForceUpdate: true,
	})
	require.NoError(t, err)
	require.Empty(t, plan.Conflicts, "force suppresses the file-occupation conflict at plan")
	require.Equal(t, filepath.ToSlash(dst), filepath.ToSlash(plan.TargetPath))
	plan.moveFiles = false
	plan.LinkMode = LinkModeNone

	type outcome struct {
		res *OrganizeResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, execErr := plan.executeStrategy.Execute(plan)
		done <- outcome{res, execErr}
	}()

	<-wedge.stageStart
	wedgeAt := time.Now()
	mutate(base)
	time.Sleep(window)
	close(wedge.release)

	out := <-done
	require.NoError(t, out.err)

	require.False(t, wedge.publishAt.IsZero(), "the staged publish must have run")
	assert.True(t, wedge.stageStartAt.Before(wedgeAt) || wedge.stageStartAt.Equal(wedgeAt))
	assert.True(t, wedge.publishAt.After(wedgeAt),
		"the mutation provably landed INSIDE the classify → publish window")
	measured := wedge.publishAt.Sub(wedge.stageStartAt)
	assert.GreaterOrEqual(t, measured, window,
		"the staging window was held open for real elapsed time — no microsecond-only window")
	return out.res, measured
}

func mustDestinationRoot(t *testing.T, dst string) string {
	t.Helper()
	require.Equal(t, "ABC-123", filepath.Base(filepath.Dir(dst)),
		"fixture layout <root>/ABC-123/ABC-123.mkv")
	return filepath.Dir(filepath.Dir(dst))
}

func TestForceOverwriteAudit_PublishBound_CopyLaneWindow(t *testing.T) {
	run := func(t *testing.T, mkFs func(t *testing.T) (afero.Fs, string, string)) {
		fs, src, dst := mkFs(t)

		t.Run("occupant planted mid-staging crumbs at publish", func(t *testing.T) {
			res, window := driveCopyWindowWedge(t, fs, src, dst, 60*time.Millisecond,
				func(base afero.Fs) {
					require.NoError(t, base.MkdirAll(filepath.Dir(dst), 0o755))
					require.NoError(t, afero.WriteFile(base, dst, []byte("planted-foreign-bytes"), 0o644))
				})
			t.Logf("measured classify→publish staging window: %s", window)
			require.True(t, res.Moved)
			require.Len(t, res.Warnings, 1,
				"the publish displaced bytes a mid-staging plant landed — classify-time silence was the finding's false negative")
			assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(res.Warnings[0]))
			content, err := afero.ReadFile(fs, dst)
			require.NoError(t, err)
			assert.Equal(t, []byte("winner-bytes"), content,
				"the plant's foreign bytes were really displaced by the publish")
		})

		t.Run("occupant vacated mid-staging stays silent", func(t *testing.T) {
			require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, afero.WriteFile(fs, dst, []byte("resident-bytes"), 0o644))

			res, window := driveCopyWindowWedge(t, fs, src, dst, 60*time.Millisecond,
				func(base afero.Fs) {
					require.NoError(t, base.Remove(dst))
				})
			t.Logf("measured classify→publish staging window: %s", window)
			require.True(t, res.Moved)
			assert.Empty(t, res.Warnings,
				"the publish landed on a name vacated mid-staging — nothing was displaced, so no crumb may fire")
			content, err := afero.ReadFile(fs, dst)
			require.NoError(t, err)
			assert.Equal(t, []byte("winner-bytes"), content)
		})
	}

	t.Run("OsFs (bound publish POSIX leg)", func(t *testing.T) {
		if testing.Short() {
			t.Skip("os-level staging fixture")
		}
		run(t, func(t *testing.T) (afero.Fs, string, string) {
			dir := t.TempDir()
			fs := afero.NewOsFs()
			return fs, filepath.Join(dir, "in", "A.mkv"), filepath.Join(dir, "dest", "ABC-123", "ABC-123.mkv")
		})
	})
}

func moveWedgeOrganizer(base afero.Fs, targetDir string, wedge func(fs afero.Fs)) *Organizer {
	var once sync.Once
	wrapped := &hookFS{
		Fs: base,
		mkdirAll: func(b afero.Fs, path string, perm os.FileMode) error {
			err := b.MkdirAll(path, perm)
			if filepath.Clean(path) == filepath.Clean(targetDir) {
				once.Do(func() {
					wedge(b)
				})
			}
			return err
		},
	}
	return NewOrganizer(wrapped, &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)
}

func TestForceOverwriteAudit_PublishBound_MoveLaneWindow(t *testing.T) {
	const dst = "/dest/ABC-123/ABC-123.mkv"

	t.Run("occupant planted post-classification crumbs at publish", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/in", 0o755))
		require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		org := moveWedgeOrganizer(base, "/dest/ABC-123", func(fs afero.Fs) {
			require.NoError(t, afero.WriteFile(fs, dst, []byte("planted-foreign-bytes"), 0o644))
		})

		plan := forceAuditPlan(t, org, forceAuditCmd("/in/A.mkv", true, true))
		result, err := plan.executeStrategy.Execute(plan)
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1,
			"the plant landed between classification and publish — the rename really displaced it")
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))
		content, readErr := afero.ReadFile(base, dst)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("winner-bytes"), content)
		srcGone, statErr := afero.Exists(base, "/in/A.mkv")
		require.NoError(t, statErr)
		assert.False(t, srcGone, "the move consumed the source")
	})

}

func newInnerRenameWedgeFS(base afero.Fs, srcAfterDirRename string, wedge func(fs afero.Fs)) *hookLstaterFS {
	var once sync.Once
	return newHookLstaterFS(base, &hookLstaterFS{
		lstat: func(b afero.Fs, path string) (os.FileInfo, bool, error) {
			if filepath.Clean(path) == filepath.Clean(srcAfterDirRename) {
				once.Do(func() {
					wedge(b)
				})
			}
			return b.(afero.Lstater).LstatIfPossible(path)
		},
	})
}

func newFailTargetRenameFS(base afero.Fs, dst string) *hookFS {
	return &hookFS{
		Fs: base,
		rename: func(b afero.Fs, oldname, newname string) error {
			if filepath.Clean(newname) == filepath.Clean(dst) {
				return errors.New("simulated publish denial")
			}
			return b.Rename(oldname, newname)
		},
	}
}

func TestForceOverwriteAudit_PublishBound_FailedPublishNoCrumb(t *testing.T) {

	t.Run("in-place-norenamefolder lane: refused publish carries no crumb", func(t *testing.T) {
		base := afero.NewMemMapFs()
		cfg := &Config{
			FolderFormat: "<ID>", FileFormat: "<ID> vidfile",
			RenameFile: true, OperationMode: operationmode.OperationModeInPlaceNoRenameFolder,
		}
		require.NoError(t, base.MkdirAll("/pool", 0o755))
		require.NoError(t, afero.WriteFile(base, "/pool/ABC-100 ownA.mkv", []byte("a-bytes"), 0o644))
		org := NewOrganizer(newFailTargetRenameFS(base, "/pool/ABC-100 vidfile.mkv"), cfg, nil, nil)

		_, err := org.Organize(context.Background(), OrganizeCmd{
			Match:       models.FileMatchInfo{MovieID: "ABC-100", Path: "/pool/ABC-100 ownA.mkv", Name: "ABC-100 ownA.mkv", Extension: ".mkv"},
			Movie:       &models.Movie{ID: "ABC-100"},
			DestDir:     "/dest",
			MoveFiles:   true,
			ForceUpdate: true,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "failed to rename file")
		content, readErr := afero.ReadFile(base, "/pool/ABC-100 ownA.mkv")
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content, "a refused publish deleted nothing")
	})
}

func newLinkInstallWedgeFS(base afero.Fs, dst string, wedge func(fs afero.Fs)) *hookLstaterFS {
	probes := 0
	return newHookLstaterFS(base, &hookLstaterFS{
		lstat: func(b afero.Fs, path string) (os.FileInfo, bool, error) {
			info, did, err := b.(afero.Lstater).LstatIfPossible(path)
			if filepath.Clean(path) == filepath.Clean(dst) {
				probes++
				if probes == 2 {
					wedge(b)
				}
			}
			return info, did, err
		},
	})
}

func TestForceOverwriteAudit_PublishBound_LinkLaneWindow(t *testing.T) {
	const dst = "/dest/ABC-123/ABC-123.mkv"

	t.Run("occupant planted between the probe and the Remove crumbs", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/in", 0o755))
		require.NoError(t, afero.WriteFile(base, "/in/A.mkv", []byte("winner-bytes"), 0o644))
		strategy := newOrganizeStrategy(newLinkInstallWedgeFS(base, dst, func(fs afero.Fs) {
			require.NoError(t, fs.MkdirAll(filepath.Dir(dst), 0o755))
			require.NoError(t, afero.WriteFile(fs, dst, []byte("planted-foreign-bytes"), 0o644))
		}), &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
		ml := strategy.linker.(*MemLinker)

		result, err := strategy.Execute(forceAuditLinkPlan("/in/A.mkv", dst, LinkModeHard, true))
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.Len(t, result.Warnings, 1,
			"the Remove physically unlinked the plant's entry — probe-time ('vacant') evidence was the finding's false negative")
		assert.Equal(t, authorizedOverwriteWarning(dst), filepath.ToSlash(result.Warnings[0]))
		require.Len(t, ml.Links, 1, "the install landed on the cleared name")
	})

}

func TestForceOverwriteAudit_PublishBound_InnerRenameWindow(t *testing.T) {
	cfg := func() *Config {
		return &Config{
			FolderFormat: "shared", FileFormat: "<ID> vidfile",
			RenameFile: true, OperationMode: operationmode.OperationModeInPlace,
		}
	}
	cmd := OrganizeCmd{
		Match:       models.FileMatchInfo{MovieID: "ABC-100", Path: "/pool/oldA/ABC-100 ownA.mkv", Name: "ABC-100 ownA.mkv", Extension: ".mkv"},
		Movie:       &models.Movie{ID: "ABC-100"},
		DestDir:     "/dest",
		MoveFiles:   true,
		ForceUpdate: true,
	}
	const target = "/pool/shared/ABC-100 vidfile.mkv"

	t.Run("occupant planted post-classification crumbs at the inline publish", func(t *testing.T) {
		base := afero.NewMemMapFs()
		require.NoError(t, base.MkdirAll("/pool/oldA", 0o755))
		require.NoError(t, afero.WriteFile(base, "/pool/oldA/ABC-100 ownA.mkv", []byte("a-bytes"), 0o644))
		org := NewOrganizer(newInnerRenameWedgeFS(base, "/pool/shared/ABC-100 ownA.mkv", func(fs afero.Fs) {
			require.NoError(t, afero.WriteFile(fs, target, []byte("planted-foreign-bytes"), 0o644))
		}), cfg(), nil, ipfMatcher(t))

		result, err := org.Organize(context.Background(), cmd)
		require.NoError(t, err)
		require.True(t, result.Moved)
		require.True(t, result.InPlaceRenamed)
		require.Len(t, result.Warnings, 1,
			"the classification saw the name VACANT, yet the publish displaced a plant — publish-bound evidence catches it")
		assert.Equal(t, authorizedOverwriteWarning(target), filepath.ToSlash(result.Warnings[0]))
		content, readErr := afero.ReadFile(base, target)
		require.NoError(t, readErr)
		assert.Equal(t, []byte("a-bytes"), content, "the plant's bytes were displaced")
	})

}

func TestOrganizer_ForceRenameFileOverridesDisabledConfig(t *testing.T) {
	fs := afero.NewMemMapFs()
	sourceDir := "/source"
	sourceFile := filepath.Join(sourceDir, "old.mp4")
	require.NoError(t, fs.MkdirAll(sourceDir, 0o755))
	require.NoError(t, afero.WriteFile(fs, sourceFile, []byte("video"), 0o644))
	org := NewOrganizer(fs, &Config{
		FileFormat: "<ID>", RenameFile: false,
		OperationMode: operationmode.OperationModeOrganize,
	}, nil, nil)

	ctx := context.Background()
	cmd := OrganizeCmd{
		Match: models.FileMatchInfo{Path: sourceFile, Name: "old.mp4", Extension: ".mp4", MovieID: "ABC-123"},
		Movie: &models.Movie{ID: "ABC-123"}, MoveFiles: true, ForceUpdate: true,
		OperationMode:   operationmode.OperationModeInPlaceNoRenameFolder,
		ForceRenameFile: true,
	}
	plan, err := org.PlanOrganize(ctx, cmd)
	require.NoError(t, err)
	assert.Equal(t, "/source/ABC-123.mp4", filepath.ToSlash(plan.TargetPath))
	exists, err := afero.Exists(fs, plan.TargetPath)
	require.NoError(t, err)
	assert.False(t, exists, "priming must not install the planned target")

	result, err := org.Organize(ctx, cmd)
	require.NoError(t, err)
	assert.Equal(t, plan.TargetPath, result.NewPath)
	assert.True(t, result.Moved)
	got, err := afero.ReadFile(fs, result.NewPath)
	require.NoError(t, err)
	assert.Equal(t, "video", string(got))
	assert.False(t, org.config.RenameFile)
	assert.Equal(t, operationmode.OperationModeOrganize, org.config.OperationMode)
}
