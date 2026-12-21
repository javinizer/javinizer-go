package workflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type pr260FailureArtifactFencer struct{}

func (pr260FailureArtifactFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}

func (pr260FailureArtifactFencer) WithApplyArtifactPublicationFence(_ context.Context, _ string, _ int64, fn func(*models.Movie) error) error {
	return fn(&models.Movie{})
}

func newPR260StatFailureFS(base afero.Fs, path string) afero.Fs {
	cleanTarget := filepath.Clean(path)
	return &hookLstaterFS{
		hookFS: hookFS{
			Fs: base,
			onStat: func(name string) (os.FileInfo, error) {
				if filepath.Clean(name) == cleanTarget {
					return nil, errors.New("pr260: source stat denied")
				}
				return base.Stat(name)
			},
		},
		onLstat: func(name string) (os.FileInfo, bool, error) {
			if filepath.Clean(name) == cleanTarget {
				return nil, false, errors.New("pr260: source stat denied")
			}
			if lst, ok := base.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			info, err := base.Stat(name)
			return info, false, err
		},
	}
}

// Organize mode defers the video, so prepareArtifact never opens the source;
// its pre-staging source gate is the Stat. A denied probe must fail before any
// staging payload lands and must retain every input.
func TestPR260ArtifactStagingSourceOpenFailureRetainsInputs(t *testing.T) {
	baseFS, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "source-open-failure")
	fs := newPR260StatFailureFS(baseFS, source)
	dest := filepath.Join(root, "published")
	cmd := ApplyCmd{
		Movie:            &models.Movie{ContentID: "pr260-source-open-failure"},
		PublicationFence: pr260FailureArtifactFencer{},
		Match:            match,
		DestPath:         dest,
		Organize:         OrganizeOptions{MoveFiles: true},
	}

	orch := &applyOrchImpl{fs: fs}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.ErrorContains(t, err, "artifact staging source")
	assert.Nil(t, stage)
	pr260AssertNoFinals(t, baseFS, dest)
	pr260AssertRetained(t, baseFS, source, subtitle, multipart, unrelated)
	pr260AssertStageGone(t, baseFS, root)
}

func pr260ArtifactFailureCommand(movie *models.Movie, match models.FileMatchInfo, dest string) ApplyCmd {
	return ApplyCmd{
		Movie:            movie,
		PublicationFence: pr260FailureArtifactFencer{},
		Match:            match,
		DestPath:         dest,
		Organize:         OrganizeOptions{Skip: true},
		Download:         true,
	}
}

func TestPR260ArtifactStagingAllocationFailuresPreserveInputs(t *testing.T) {
	tests := []struct {
		name      string
		failMkdir bool
		failTemp  bool
		want      string
	}{
		{name: "parent mkdir", failMkdir: true, want: "create artifact staging parent"},
		{name: "temporary directory mkdir", failTemp: true, want: "create artifact staging area"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseFS, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, tt.name)
			fs := &hookFS{
				Fs: baseFS,
				onMkdirAll: func(name string, perm os.FileMode) error {
					if tt.failMkdir && filepath.Clean(name) == filepath.Clean(root) {
						return errors.New("pr260: staging parent denied")
					}
					return baseFS.MkdirAll(name, perm)
				},
				onMkdir: func(name string, perm os.FileMode) error {
					if tt.failTemp && strings.HasPrefix(filepath.Base(name), ".javinizer-apply-") {
						return errors.New("pr260: staging directory denied")
					}
					return baseFS.Mkdir(name, perm)
				},
			}
			dest := filepath.Join(root, "published")
			cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-" + tt.name}, match, dest)

			stage, _, err := (&applyOrchImpl{fs: fs}).prepareArtifact(context.Background(), cmd)
			require.ErrorContains(t, err, tt.want)
			assert.Nil(t, stage)
			pr260AssertNoFinals(t, baseFS, dest)
			pr260AssertRetained(t, baseFS, source, subtitle, multipart, unrelated)
			pr260AssertStageGone(t, baseFS, root)
		})
	}
}

func TestPR260ArtifactStagingRenameFailureRetainsSourceAfterPartialPublish(t *testing.T) {
	baseFS, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "rename-failure")
	dest := filepath.Join(root, "published")
	fs := &hookFS{
		Fs: baseFS,
		onRename: func(oldname, newname string) error {
			if strings.Contains(oldname, ".dlbusy") || strings.Contains(newname, ".dlbusy") {
				return baseFS.Rename(oldname, newname)
			}
			return errors.New("pr260: artifact install rename denied")
		},
	}
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-rename-failure"}, match, dest)
	orch := &applyOrchImpl{fs: fs}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.NotNil(t, stage)
	staged := filepath.Join(stage.root, "generated.nfo")
	require.NoError(t, afero.WriteFile(fs, staged, []byte("generated"), 0o644))

	state := &applyPipelineState{}
	err = stage.publish(context.Background(), orch, state, nil)
	require.ErrorContains(t, err, "publish staged artifact")
	stage.cleanup()
	pr260AssertNoFinals(t, baseFS, dest)
	pr260AssertRetained(t, baseFS, source, subtitle, multipart, unrelated)
	// With renames wedged the retention-first cleanup cannot carry the proof
	// through a quarantine rename, so the staged tree (completed-marked) is
	// retained for the next organize's sweep rather than partially removed.
	exists, err := afero.Exists(baseFS, root)
	require.NoError(t, err)
	assert.True(t, exists, "failed quarantine must retain the staging root")
}

func TestPR260ArtifactStagingCancelledPublishCleansOwnedStage(t *testing.T) {
	baseFS, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "cancelled-publish")
	dest := filepath.Join(root, "published")
	cmd := pr260ArtifactFailureCommand(&models.Movie{ContentID: "pr260-cancelled-publish"}, match, dest)
	orch := &applyOrchImpl{fs: baseFS}
	stage, _, err := orch.prepareArtifact(context.Background(), cmd)
	require.NoError(t, err)
	require.NotNil(t, stage)
	require.NoError(t, afero.WriteFile(baseFS, filepath.Join(stage.root, "generated.nfo"), []byte("generated"), 0o644))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err = stage.publish(ctx, orch, &applyPipelineState{}, nil)
	require.ErrorIs(t, err, context.Canceled)
	stage.cleanup()
	pr260AssertNoFinals(t, baseFS, dest)
	pr260AssertRetained(t, baseFS, source, subtitle, multipart, unrelated)
	pr260AssertStageGone(t, baseFS, root)
}

type pr260LegacyPublicationFencer struct{}

func (pr260LegacyPublicationFencer) WithApplyPublicationFence(_ context.Context, _ string, _ int64, _ func(*models.Movie) error) error {
	return nil
}

func TestPR260ArtifactStagingRejectsIncompatiblePublicationCapability(t *testing.T) {
	baseFS, root, source, subtitle, multipart, unrelated, match := pr260FencedFiles(t, "legacy-fencer")
	dest := filepath.Join(root, "published")
	cmd := ApplyCmd{
		Movie:            &models.Movie{ContentID: "pr260-legacy-fencer"},
		PublicationFence: pr260LegacyPublicationFencer{},
		Match:            match,
		DestPath:         dest,
		Organize:         OrganizeOptions{Skip: true},
		Download:         true,
	}

	stage, _, err := (&applyOrchImpl{fs: baseFS}).prepareArtifact(context.Background(), cmd)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lacks artifact capability")
	assert.Nil(t, stage)
	pr260AssertNoFinals(t, baseFS, dest)
	pr260AssertRetained(t, baseFS, source, subtitle, multipart, unrelated)
	pr260AssertStageGone(t, baseFS, root)
}
