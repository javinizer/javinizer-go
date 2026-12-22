package organizer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInPlaceStrategy_IsDedicatedFolder(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		dirs  []string
		dir   string
		want  bool
	}{
		{"no videos", map[string]string{"/source/empty/readme.txt": "text"}, nil, "/source/empty", false},
		{"subdirs ignored", map[string]string{"/source/subdir/ABC-123.mp4": "video"}, []string{"/source/subdir/nested"}, "/source/subdir", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			seedMem(t, fs, tc.files)
			for _, d := range tc.dirs {
				require.NoError(t, fs.MkdirAll(d, 0o777))
			}
			m := mustMatcher(t)
			dedicated, err := newInPlaceStrategy(fs, &Config{}, m, nil).isDedicatedFolder(tc.dir, "ABC-123", m)
			require.NoError(t, err)
			assert.Equal(t, tc.want, dedicated)
		})
	}
}

func TestInPlaceStrategy_ExecuteCases(t *testing.T) {
	t.Run("no rename needed", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/old-folder/ABC-123.mp4": "video"})
		plan := &OrganizePlan{
			SourcePath: "/source/old-folder/ABC-123.mp4", TargetDir: "/source/new-folder",
			TargetFile: "ABC-123.mp4", TargetPath: "/source/new-folder/ABC-123.mp4",
			WillMove: true, InPlace: true, OldDir: "/source/old-folder", Conflicts: []PlanConflict{},
		}
		res, err := newInPlaceStrategy(fs, &Config{}, mustMatcher(t), nil).Execute(plan)
		require.NoError(t, err)
		assert.True(t, res.Moved)
		assert.True(t, res.InPlaceRenamed)
	})

	t.Run("dir rename stat error", func(t *testing.T) {
		plan := &OrganizePlan{
			SourcePath: "/source/nonexistent-dir/ABC-123.mp4", TargetDir: "/source/new-folder",
			TargetFile: "ABC-123.mp4", TargetPath: "/source/new-folder/ABC-123.mp4",
			WillMove: true, InPlace: true, OldDir: "/source/nonexistent-dir", Conflicts: []PlanConflict{},
		}
		res, err := newInPlaceStrategy(afero.NewMemMapFs(), &Config{}, mustMatcher(t), nil).Execute(plan)
		require.ErrorContains(t, err, "failed to stat old directory")
		assert.False(t, res.Moved)
	})

	t.Run("old dir not a dir", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/old": "not a dir"})
		plan := &OrganizePlan{
			SourcePath: "/old/ABC-123.mp4", TargetDir: "/new/ABC-123", TargetFile: "ABC-123.mp4",
			TargetPath: "/new/ABC-123/ABC-123.mp4", InPlace: true, OldDir: "/old",
			Match: newMatch("", "/old/ABC-123.mp4"),
		}
		res, err := newInPlaceStrategy(fs, &Config{FileFormat: "<ID>", RenameFile: true}, mustMatcher(t), nil).Execute(plan)
		require.Error(t, err)
		require.NotNil(t, res)
		assert.Contains(t, res.Error.Error(), "not a directory")
	})

	t.Run("dir rename read-only error", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/old-dir/ABC-123.mp4": "video"})
		plan := &OrganizePlan{
			SourcePath: "/source/old-dir/ABC-123.mp4", TargetDir: "/source/new-dir",
			TargetFile: "ABC-123.mp4", TargetPath: "/source/new-dir/ABC-123.mp4",
			WillMove: true, InPlace: true, OldDir: "/source/old-dir",
			Match: newMatch("", "/source/old-dir/ABC-123.mp4"),
		}
		res, err := newInPlaceStrategy(afero.NewReadOnlyFs(fs), &Config{}, mustMatcher(t), nil).Execute(plan)
		require.ErrorContains(t, err, "failed to rename directory")
		assert.False(t, res.Moved)
	})

	t.Run("non-in-place same path no move", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/dir/ABC-123.mp4": "video"})
		plan := &OrganizePlan{
			SourcePath: "/source/dir/ABC-123.mp4", TargetDir: "/source/dir",
			TargetFile: "ABC-123.mp4", TargetPath: "/source/dir/ABC-123.mp4",
			Match: newMatch("", "/source/dir/ABC-123.mp4"),
		}
		res, err := newInPlaceStrategy(fs, &Config{}, mustMatcher(t), nil).Execute(plan)
		require.NoError(t, err)
		assert.True(t, res.Moved)
	})
}

func TestInPlaceStrategy_PlanCases(t *testing.T) {
	t.Run("force update skips conflicts", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/ABC-123/ABC-123.mp4": "video"})
		plan, err := newInPlaceStrategy(fs, stdCfg(operationmode.OperationModeInPlace), mustMatcher(t), nil).
			Plan(newMatch("ABC-123", "/source/ABC-123/ABC-123.mp4"), &models.Movie{ID: "ABC-123"}, "/dest", true)
		require.NoError(t, err)
		assert.Empty(t, plan.Conflicts)
	})

	t.Run("ExecuteWithMaxBytes error", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{"/source/ABC-123/ABC-123.mp4": "video"})
		cfg := stdCfg(operationmode.OperationModeInPlace)
		cfg.MaxPathLength = 80
		engine := &hookEngine{
			execFn:         func(string, *template.Context) (string, error) { return "FOLDER", nil },
			execMaxBytesFn: func(string, *template.Context, int) (string, error) { return "", errors.New("max bytes error") },
		}
		_, err := newInPlaceStrategy(fs, cfg, mustMatcher(t), engine).
			Plan(newMatch("ABC-123", "/source/ABC-123/ABC-123.mp4"), &models.Movie{ID: "ABC-123", Title: "Some Title"}, "/dest", false)
		require.ErrorContains(t, err, "failed to generate folder name")
	})
}

func TestFinishInPlaceInnerRename_EdgeCases(t *testing.T) {
	t.Run("completed publishes without rollback", func(t *testing.T) {
		fs := afero.NewMemMapFs()
		seedMem(t, fs, map[string]string{filepath.FromSlash("/new/x.mp4"): "v"})
		result := &OrganizeResult{NewPath: "/new/x.mp4", InPlaceRenamed: true, OldDirectoryPath: "/old", NewDirectoryPath: "/new"}
		err := (&inPlaceStrategy{fs: fs}).finishInPlaceInnerRename(
			&OrganizePlan{TargetDir: "/new", OldDir: "/old", TargetPath: "/new/x.mp4"},
			result,
			fmt.Errorf("publish link worked, cleanup refused: %w", fsutil.ErrPublishCompleted),
		)
		require.ErrorContains(t, err, "directory left at /new")
		assert.Contains(t, err.Error(), "ambiguous")
		assertExists(t, fs, "/new/x.mp4", true)
		assert.True(t, result.InPlaceRenamed)
		assert.Equal(t, "/new", filepath.ToSlash(result.NewDirectoryPath))
	})

	t.Run("rollback refused empty match name uses source base", func(t *testing.T) {
		base := afero.NewMemMapFs()
		seedMem(t, base, map[string]string{filepath.FromSlash("/new/original.mkv"): "v"})
		poison, fired := newRollbackRefusedFS(base, "/new", "/old")
		result := &OrganizeResult{
			NewPath: filepath.FromSlash("/new/x.mp4"), FileName: "x.mp4",
			InPlaceRenamed: true, OldDirectoryPath: filepath.FromSlash("/old"), NewDirectoryPath: filepath.FromSlash("/new"),
		}
		err := (&inPlaceStrategy{fs: poison}).finishInPlaceInnerRename(
			&OrganizePlan{
				SourcePath: filepath.FromSlash("/old/original.mkv"), TargetDir: filepath.FromSlash("/new"),
				OldDir: filepath.FromSlash("/old"), TargetPath: filepath.FromSlash("/new/x.mp4"), TargetFile: "x.mp4",
			},
			result,
			fmt.Errorf("%w", fsutil.ErrPublishCollision),
		)
		require.ErrorContains(t, err, "survived")
		assert.True(t, fired.Load())
		assert.Equal(t, "/new/original.mkv", filepath.ToSlash(result.NewPath))
		assert.Equal(t, "original.mkv", result.FileName)
		assert.True(t, result.InPlaceRenamed)
		assertExists(t, base, "/new/original.mkv", true)
	})
}

func TestResidentPrimaryExecutionProof(t *testing.T) {
	for _, willMove := range []bool{false, true} {
		for _, kind := range []string{"resident", "no lstat", "following lookup", "missing", "directory", "proof refusal"} {
			t.Run(kind, func(t *testing.T) {
				base := afero.NewOsFs()
				root := t.TempDir()
				source, target := filepath.Join(root, "source.mp4"), filepath.Join(root, "target.mp4")
				require.NoError(t, afero.WriteFile(base, source, []byte("video"), 0o600))
				if kind == "directory" {
					require.NoError(t, base.Mkdir(target, 0o700))
				} else if kind != "missing" {
					require.NoError(t, afero.WriteFile(base, target, []byte("video"), 0o600))
				}
				var fs afero.Fs = base
				if kind == "no lstat" {
					fs = struct{ afero.Fs }{base}
				}
				if kind == "following lookup" {
					fs = newHookLstaterFS(base, &hookLstaterFS{
						lstat: func(b afero.Fs, p string) (os.FileInfo, bool, error) {
							i, e := b.Stat(p)
							return i, false, e
						},
					})
				}
				plan := &OrganizePlan{SourcePath: source, TargetPath: target, TargetDir: root, WillMove: willMove, strategy: strategyOrganize}
				calls := 0
				refused := errors.New("admission changed")
				plan.BindResidentSource(fsutil.VerifiedSourceProof(func(string, os.FileInfo) error {
					calls++
					if kind == "proof refusal" {
						return refused
					}
					return nil
				}))
				result, err := (&Organizer{fs: fs, config: &Config{}}).execute(plan)
				if kind == "resident" {
					require.NoError(t, err)
					require.Equal(t, 2, calls)
					require.True(t, result.PrimaryResident)
					require.False(t, result.Moved)
					require.Nil(t, result.InstalledIdentity)
					require.True(t, result.ShouldGenerateMetadata)
				} else {
					require.Error(t, err)
				}
				assertFileContent(t, base, source, "video")
			})
		}
	}
}
