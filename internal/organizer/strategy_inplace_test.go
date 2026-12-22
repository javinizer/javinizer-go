package organizer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/operationmode"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInPlaceStrategy_isDedicatedFolder_NoVideos(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	m, err := matcher.NewMatcher(&matcher.Config{})
	require.NoError(t, err)
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	_ = fs.MkdirAll("/source/empty", 0777)
	_ = afero.WriteFile(fs, "/source/empty/readme.txt", []byte("text"), 0644)

	dedicated, err := strategy.isDedicatedFolder("/source/empty", "ABC-123", m)
	require.NoError(t, err)
	assert.False(t, dedicated, "Folder with no videos should not be dedicated")
}

func TestInPlaceStrategy_Execute_NoRenameNeeded(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	_ = fs.MkdirAll("/source/old-folder", 0777)
	_ = afero.WriteFile(fs, "/source/old-folder/ABC-123.mp4", []byte("video"), 0644)

	plan := &OrganizePlan{
		SourcePath: "/source/old-folder/ABC-123.mp4",
		TargetDir:  "/source/new-folder",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/new-folder/ABC-123.mp4",
		WillMove:   true,
		InPlace:    true,
		OldDir:     "/source/old-folder",
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
	assert.True(t, result.InPlaceRenamed)
}

func TestInPlaceStrategy_Plan_ForceUpdate(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat: "<ID>",
		FileFormat:   "<ID>",
		RenameFile:   true,
	}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	_ = fs.MkdirAll("/source/ABC-123", 0777)
	_ = afero.WriteFile(fs, "/source/ABC-123/ABC-123.mp4", []byte("video"), 0644)

	match := models.FileMatchInfo{
		MovieID: "ABC-123",
		Path:    "/source/ABC-123/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4",
	}
	movie := &models.Movie{
		ID: "ABC-123",
	}

	planForce, err := strategy.Plan(match, movie, "/dest", true)
	require.NoError(t, err)
	assert.Empty(t, planForce.Conflicts, "With ForceUpdate, should skip conflict detection")
}

func TestInPlaceStrategy_Execute_DirRenameError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	plan := &OrganizePlan{
		SourcePath: "/source/nonexistent-dir/ABC-123.mp4",
		TargetDir:  "/source/new-folder",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/new-folder/ABC-123.mp4",
		WillMove:   true,
		InPlace:    true,
		OldDir:     "/source/nonexistent-dir",
		Conflicts:  []PlanConflict{},
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err, "Should fail when directory rename source doesn't exist")
	assert.Contains(t, err.Error(), "failed to stat old directory")
	assert.False(t, result.Moved)
}

func TestInPlaceStrategy_Execute_OldDirNotADir(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{FileFormat: "<ID>", RenameFile: true}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	_ = afero.WriteFile(fs, "/old", []byte("not a dir"), 0644)

	plan := &OrganizePlan{
		SourcePath: "/old/ABC-123.mp4",
		TargetDir:  "/new/ABC-123",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/new/ABC-123/ABC-123.mp4",
		InPlace:    true,
		OldDir:     "/old",
		Match:      models.FileMatchInfo{Path: "/old/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4"},
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	require.NotNil(t, result)
	assert.Contains(t, result.Error.Error(), "not a directory")
}

func TestFinishInPlaceInnerRename_Completed_PublishesNoRollback(t *testing.T) {
	fs := afero.NewMemMapFs()
	require.NoError(t, fs.MkdirAll(filepath.FromSlash("/new"), 0o755))
	require.NoError(t, afero.WriteFile(fs, filepath.FromSlash("/new/x.mp4"), []byte("v"), 0o644))

	strategy := &inPlaceStrategy{fs: fs}
	plan := &OrganizePlan{TargetDir: "/new", OldDir: "/old", TargetPath: "/new/x.mp4"}
	result := &OrganizeResult{
		NewPath:          "/new/x.mp4",
		InPlaceRenamed:   true,
		OldDirectoryPath: "/old",
		NewDirectoryPath: "/new",
	}

	refusal := fmt.Errorf("publish link worked, cleanup refused: %w", fsutil.ErrPublishCompleted)
	err := strategy.finishInPlaceInnerRename(plan, result, refusal)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "directory left at /new")
	assert.Contains(t, err.Error(), "ambiguous")

	exists, _ := afero.Exists(fs, filepath.FromSlash("/new/x.mp4"))
	assert.True(t, exists)
	assert.True(t, result.InPlaceRenamed)
	assert.Equal(t, "/new", filepath.ToSlash(result.NewDirectoryPath))
}

func newRollbackRefusedFS(base afero.Fs, oldPath, newPath string) (*hookFS, *atomic.Bool) {
	var fired atomic.Bool
	return &hookFS{
		Fs: base,
		rename: func(b afero.Fs, oldname, newname string) error {
			if filepath.Clean(oldname) == filepath.Clean(oldPath) && filepath.Clean(newname) == filepath.Clean(newPath) && fired.CompareAndSwap(false, true) {
				return &os.PathError{Op: "rename", Path: oldname, Err: syscall.EACCES}
			}
			return b.Rename(oldname, newname)
		},
	}, &fired
}

func TestFinishInPlaceInnerRename_RollbackRefused_EmptyMatchName_UsesSourceBase(t *testing.T) {
	base := afero.NewMemMapFs()
	require.NoError(t, base.MkdirAll(filepath.FromSlash("/new"), 0o755))
	require.NoError(t, afero.WriteFile(base, filepath.FromSlash("/new/original.mkv"), []byte("v"), 0o644))
	poison, fired := newRollbackRefusedFS(base, "/new", "/old")

	strategy := &inPlaceStrategy{fs: poison}
	src := filepath.FromSlash("/old/original.mkv")
	plan := &OrganizePlan{
		SourcePath: src,
		TargetDir:  filepath.FromSlash("/new"),
		OldDir:     filepath.FromSlash("/old"),
		TargetPath: filepath.FromSlash("/new/x.mp4"),
		TargetFile: "x.mp4",
	}
	result := &OrganizeResult{
		NewPath:          filepath.FromSlash("/new/x.mp4"),
		FileName:         "x.mp4",
		InPlaceRenamed:   true,
		OldDirectoryPath: filepath.FromSlash("/old"),
		NewDirectoryPath: filepath.FromSlash("/new"),
	}

	collision := fmt.Errorf("%w", fsutil.ErrPublishCollision)
	err := strategy.finishInPlaceInnerRename(plan, result, collision)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "survived")
	assert.True(t, fired.Load(), "the rollback rename was attempted and refused")

	assert.Equal(t, "/new/original.mkv", filepath.ToSlash(result.NewPath))
	assert.Equal(t, "original.mkv", result.FileName)
	assert.True(t, result.InPlaceRenamed, "the surviving rename marker stands")

	exists, _ := afero.Exists(base, filepath.FromSlash("/new/original.mkv"))
	assert.True(t, exists)
}

var _ = errors.New

func TestInPlaceMiss2_Plan_ExecuteWithMaxBytesError(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{
		FolderFormat:  "<ID>",
		FileFormat:    "<ID>",
		RenameFile:    true,
		OperationMode: operationmode.OperationModeInPlace,
		MaxPathLength: 80,
	}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, &hookEngine{
		execFn:         func(string, *template.Context) (string, error) { return "FOLDER", nil },
		execMaxBytesFn: func(string, *template.Context, int) (string, error) { return "", errors.New("max bytes error") },
	})

	_ = fs.MkdirAll("/source/ABC-123", 0777)
	_ = afero.WriteFile(fs, "/source/ABC-123/ABC-123.mp4", []byte("video"), 0644)

	match := models.FileMatchInfo{
		MovieID: "ABC-123",
		Path:    "/source/ABC-123/ABC-123.mp4", Name: "ABC-123.mp4", Extension: ".mp4",
	}
	movie := &models.Movie{ID: "ABC-123", Title: "Some Title"}

	_, err := strategy.Plan(match, movie, "/dest", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to generate folder name")
}

func TestInPlaceMiss_Execute_DirRenameError(t *testing.T) {
	fs := afero.NewMemMapFs()
	roFs := afero.NewReadOnlyFs(fs)
	cfg := &Config{}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(roFs, cfg, m, nil)

	_ = fs.MkdirAll("/source/old-dir", 0777)
	_ = afero.WriteFile(fs, "/source/old-dir/ABC-123.mp4", []byte("video"), 0644)

	plan := &OrganizePlan{
		SourcePath: "/source/old-dir/ABC-123.mp4",
		TargetDir:  "/source/new-dir",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/new-dir/ABC-123.mp4",
		WillMove:   true,
		InPlace:    true,
		OldDir:     "/source/old-dir",
		Match:      models.FileMatchInfo{Path: "/source/old-dir/ABC-123.mp4", Name: "ABC-123.mp4"},
	}

	result, err := strategy.Execute(plan)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to rename directory")
	assert.False(t, result.Moved)
}

func TestResidentPrimaryExecutionProof(t *testing.T) {
	for _, willMove := range []bool{false, true} {
		for _, kind := range []string{"resident", "no lstat", "following lookup", "missing", "directory", "proof refusal"} {
			t.Run(kind, func(t *testing.T) {
				base := afero.NewOsFs()
				root := t.TempDir()
				source, target := filepath.Join(root, "source.mp4"), filepath.Join(root, "target.mp4")
				require.NoError(t, afero.WriteFile(base, source, []byte("video"), 0600))
				if kind == "directory" {
					require.NoError(t, base.Mkdir(target, 0700))
				} else if kind != "missing" {
					require.NoError(t, afero.WriteFile(base, target, []byte("video"), 0600))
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
				org := &Organizer{fs: fs, config: &Config{}}
				plan := &OrganizePlan{SourcePath: source, TargetPath: target, TargetDir: root, WillMove: willMove, strategy: strategyOrganize}
				calls := 0
				refused := errors.New("admission changed")
				plan.BindResidentSource(fsutil.VerifiedSourceProof(func(path string, info os.FileInfo) error {
					calls++
					if kind == "proof refusal" {
						return refused
					}
					return nil
				}))
				result, err := org.execute(plan)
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
				body, err := afero.ReadFile(base, source)
				require.NoError(t, err)
				require.Equal(t, "video", string(body))
			})
		}
	}
}

func TestInPlaceStrategy_isDedicatedFolder_SubdirectoriesIgnored(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	_ = fs.MkdirAll("/source/subdir", 0777)
	_ = fs.MkdirAll("/source/subdir/nested", 0777)
	_ = afero.WriteFile(fs, "/source/subdir/ABC-123.mp4", []byte("video"), 0644)

	dedicated, err := strategy.isDedicatedFolder("/source/subdir", "ABC-123", m)
	require.NoError(t, err)
	assert.True(t, dedicated, "Should ignore subdirectories and count only video files")
}

func TestInPlaceStrategy_Execute_NonInPlaceSamePathNoMove(t *testing.T) {
	fs := afero.NewMemMapFs()
	cfg := &Config{}
	m, _ := matcher.NewMatcher(&matcher.Config{})
	strategy := newInPlaceStrategy(fs, cfg, m, nil)

	_ = fs.MkdirAll("/source/dir", 0777)
	_ = afero.WriteFile(fs, "/source/dir/ABC-123.mp4", []byte("video"), 0644)

	plan := &OrganizePlan{
		SourcePath: "/source/dir/ABC-123.mp4",
		TargetDir:  "/source/dir",
		TargetFile: "ABC-123.mp4",
		TargetPath: "/source/dir/ABC-123.mp4",
		WillMove:   false,
		InPlace:    false,
		Match:      models.FileMatchInfo{Path: "/source/dir/ABC-123.mp4", Name: "ABC-123.mp4"},
	}

	result, err := strategy.Execute(plan)
	require.NoError(t, err)
	assert.True(t, result.Moved)
}
