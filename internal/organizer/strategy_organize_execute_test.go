package organizer

import (
	"errors"
	"os"
	"syscall"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mockLinker tracks link calls for testing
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

func TestOrganizeStrategy_Execute_MoveFiles(t *testing.T) {
	fx := newOrganizeFixture(t)

	t.Run("moves file to target", func(t *testing.T) {
		fx.seedFile(t, "/source/ABC-123.mp4")
		result, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeNone, true))
		require.NoError(t, err)
		assert.True(t, result.Moved)
		assert.Equal(t, "/dest/ABC-123/ABC-123.mp4", result.NewPath)
	})

	t.Run("no-op when WillMove is false", func(t *testing.T) {
		plan := &OrganizePlan{
			SourcePath: "/source/ABC-123.mp4",
			TargetPath: "/source/ABC-123.mp4",
			TargetFile: "ABC-123.mp4",
			WillMove:   false,
			moveFiles:  true,
		}
		result, err := fx.strategy.Execute(plan)
		require.NoError(t, err)
		assert.False(t, result.Moved)
	})
}

func TestOrganizeStrategy_Execute_LinkModes(t *testing.T) {
	t.Run("hard link mode", func(t *testing.T) {
		fx := newOrganizeFixture(t)
		fx.seedFile(t, "/source/ABC-123.mp4")
		result, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeHard, false))
		require.NoError(t, err)
		assert.True(t, result.Moved)
		assert.True(t, fx.linker.hardlinkCalled)
	})

	t.Run("soft link mode", func(t *testing.T) {
		fx := newOrganizeFixture(t)
		fx.seedFile(t, "/source/ABC-123.mp4")
		result, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeSoft, false))
		require.NoError(t, err)
		assert.True(t, result.Moved)
		assert.True(t, fx.linker.symlinkCalled)
	})

	t.Run("copy mode (LinkModeNone)", func(t *testing.T) {
		fx := newOrganizeFixture(t)
		fx.seedFile(t, "/source/ABC-123.mp4")
		result, err := fx.strategy.Execute(defaultOrganizePlan(LinkModeNone, false))
		require.NoError(t, err)
		assert.True(t, result.Moved)
		assert.False(t, fx.linker.copyCalled)
		content, rerr := afero.ReadFile(fx.fs, "/dest/ABC-123/ABC-123.mp4")
		require.NoError(t, rerr)
		assert.Equal(t, "video", string(content))
	})

	t.Run("invalid link mode returns error", func(t *testing.T) {
		fx := newOrganizeFixture(t)
		_, err := fx.strategy.Execute(defaultOrganizePlan(LinkMode("invalid"), false))
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported link mode")
	})

	t.Run("conflicts detected returns error", func(t *testing.T) {
		fx := newOrganizeFixture(t)
		plan := defaultOrganizePlan(LinkModeSoft, false)
		plan.Conflicts = []PlanConflict{{Path: "target already exists", Kind: ConflictFile}}
		_, err := fx.strategy.Execute(plan)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "conflicts detected")
	})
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

	t.Run("missing source move error", func(t *testing.T) {
		fx := newOrganizeFixture(t)
		plan := defaultOrganizePlan(LinkModeNone, true)
		plan.SourcePath = "/nonexistent/ABC-123.mp4"
		_, err := fx.strategy.Execute(plan)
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
