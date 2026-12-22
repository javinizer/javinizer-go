package organizer

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthScope_MoveOntoSymlinkRefusedEvenAuthorized(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "m.mp4")
	dstDir := filepath.Join(dir, "out", "m")
	dst := filepath.Join(dstDir, "m.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.MkdirAll(dstDir, 0o755))
	require.NoError(t, os.WriteFile(src, []byte("new"), 0o644))
	foreignTarget := filepath.Join(dir, "real target")
	require.NoError(t, os.WriteFile(foreignTarget, []byte("foreign"), 0o644))
	require.NoError(t, os.Symlink(foreignTarget, dst))

	strategy := newOrganizeStrategy(fs, &Config{
		FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true,
	}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "m.mp4", Extension: ".mp4", MovieID: "m"},
		SourcePath: src, TargetDir: dstDir, TargetPath: dst, TargetFile: "m.mp4",
		WillMove: true, moveFiles: true, overwriteAuthorized: true,
	}

	res, err := strategy.Execute(plan)
	require.Error(t, err, "symlink destination must refuse even when authorized")
	require.NotNil(t, res)
	assert.Error(t, res.Error)
	assert.False(t, res.Moved)
	info, lerr := os.Lstat(dst)
	require.NoError(t, lerr)
	require.NotZero(t, info.Mode()&os.ModeSymlink)
	content, _ := os.ReadFile(foreignTarget)
	assert.Equal(t, "foreign", string(content))
}

func TestAuthScope_PlanKindMatrix(t *testing.T) {
	cases := []struct {
		name  string
		plant func(dir string) (destDir string)
		kinds []ConflictKind
	}{
		{"regular file + force", func(dir string) string {
			destDir := filepath.Join(dir, "target1")
			require.NoError(t, os.MkdirAll(filepath.Join(destDir, "m"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(destDir, "m", "m.mp4"), []byte("x"), 0o644))
			return destDir
		}, nil},
		{"dir dest + force", func(dir string) string {
			destDir := filepath.Join(dir, "target2")
			require.NoError(t, os.MkdirAll(destDir, 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(destDir, "m"), []byte("i am a file at folder address"), 0o644))
			return destDir
		}, []ConflictKind{ConflictDirectory}},
		{"symlink + force", func(dir string) string {
			destDir := filepath.Join(dir, "target3")
			require.NoError(t, os.MkdirAll(filepath.Join(destDir, "m"), 0o755))
			require.NoError(t, os.Symlink(filepath.Join(dir, "dangling.mp4"), filepath.Join(destDir, "m", "m.mp4")))
			return destDir
		}, []ConflictKind{ConflictSymlink}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			fs := afero.NewOsFs()
			require.NoError(t, os.MkdirAll(filepath.Join(dir, "in"), 0o755))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "in", "m.mp4"), []byte("v"), 0o644))

			destDir := tc.plant(dir)
			strategy := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
			match := models.FileMatchInfo{Path: filepath.Join(dir, "in", "m.mp4"), Name: "m.mp4", Extension: ".mp4", MovieID: "m"}
			movie := &models.Movie{ID: "m"}
			plan, err := strategy.Plan(match, movie, destDir, true)
			require.NoError(t, err)

			var kinds []ConflictKind
			for _, c := range plan.Conflicts {
				kinds = append(kinds, c.Kind)
			}
			assert.Equal(t, tc.kinds, kinds)
		})
	}
}

func TestAuthScope_AuthorizedInPlaceOntoSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "ABC-123.mp4")
	dstAS := filepath.Join(dir, "in", "ABC-123-renamed.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("mine"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "foreign.mp4"), []byte("foreign"), 0o644))
	require.NoError(t, os.Symlink(filepath.Join(dir, "foreign.mp4"), dstAS))

	cfg := &Config{FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	strategy := newInPlaceNoRenameFolderStrategy(fs, cfg, nil, nil)
	plan := &OrganizePlan{
		SourcePath: src, TargetDir: filepath.Dir(src), TargetPath: dstAS, TargetFile: "ABC-123-renamed.mp4",
		WillMove: true, overwriteAuthorized: true,
	}
	res, err := strategy.Execute(plan)
	_ = res
	require.Error(t, err, "symlink destination refuses even when authorized (leg 4)")
	info, _ := os.Lstat(dstAS)
	assert.NotZero(t, info.Mode()&os.ModeSymlink)
}

func TestAuthScope_AuthorizedLinkOntoEmptyDirRefused(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "ABC-123.mp4")
	dst := filepath.Join(dir, "out", "ABC-123", "ABC-123.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("video"), 0o644))
	require.NoError(t, os.MkdirAll(dst, 0o755))

	strategy := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"},
		SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: "ABC-123.mp4",
		WillMove: true, moveFiles: false, LinkMode: LinkModeHard, overwriteAuthorized: true,
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err, "empty dir destination refuses even under authorized link install")
	assert.Contains(t, err.Error(), "not a regular file")
	info, statErr := os.Stat(dst)
	require.NoError(t, statErr, "dir intact")
	assert.True(t, info.IsDir(), "empty dir preserved")
}

func TestAuthScope_AuthorizedLinkOntoSymlinkRefused(t *testing.T) {
	dir := t.TempDir()
	fs := afero.NewOsFs()
	src := filepath.Join(dir, "in", "ABC-123.mp4")
	dst := filepath.Join(dir, "out", "ABC-123", "ABC-123.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.WriteFile(src, []byte("mine"), 0o644))
	foreign := filepath.Join(dir, "foreign.mp4")
	require.NoError(t, os.WriteFile(foreign, []byte("foreign"), 0o644))
	require.NoError(t, os.Symlink(foreign, dst))

	strategy := newOrganizeStrategy(fs, &Config{FolderFormat: "<ID>", FileFormat: "<ID>", RenameFile: true}, nil, &MemLinker{})
	plan := &OrganizePlan{
		Match:      models.FileMatchInfo{Path: src, Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123"},
		SourcePath: src, TargetDir: filepath.Dir(dst), TargetPath: dst, TargetFile: "ABC-123.mp4",
		WillMove: true, moveFiles: false, LinkMode: LinkModeHard, overwriteAuthorized: true,
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err, "authorized install onto a symlink must refuse")
	assert.Contains(t, err.Error(), "regular file")
	info, lerr := os.Lstat(dst)
	require.NoError(t, lerr)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "the symlink object must remain")
}

func TestPlanCheckTargetConflict_DanglingViaStatFallback(t *testing.T) {
	dir := t.TempDir()
	ofs := afero.NewOsFs()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "src"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "src", "m.mp4"), []byte("mine"), 0o644))
	dst := filepath.Join(dir, "dest", "m", "m.mp4")
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "dangling-target.mp4"), dst))

	wrapped := plainStatFs{Fs: ofs}
	conflicts := checkTargetConflict(wrapped, filepath.Join(dir, "src", "m.mp4"), dst, true, true)
	require.Len(t, conflicts, 1)
	assert.Equal(t, ConflictSymlink, conflicts[0].Kind)
}

func TestAuthScope_AuthorizedInnerRollbackOnSymlink(t *testing.T) {
	dir := t.TempDir()
	oldDir := filepath.Join(dir, "mixed")
	newDir := filepath.Join(dir, "ABC-123")
	require.NoError(t, os.MkdirAll(oldDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "ABC-123.mp4"), []byte("mine"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(oldDir, "foreign.mp4"), []byte("foreign"), 0o644))
	require.NoError(t, os.Symlink(
		filepath.Join(oldDir, "foreign.mp4"),
		filepath.Join(oldDir, "ABC-123-new.mp4"),
	))

	cfg := &Config{FileFormat: "<ID>", FolderFormat: "<ID>", RenameFile: true}
	strategy := newInPlaceStrategy(afero.NewOsFs(), cfg, nil, nil)
	plan := &OrganizePlan{
		SourcePath:  filepath.Join(oldDir, "ABC-123.mp4"),
		OldDir:      oldDir,
		TargetDir:   newDir,
		TargetFile:  "ABC-123-new.mp4",
		WillMove:    true,
		InPlace:     true,
		IsDedicated: true,
		TargetPath:  filepath.Join(newDir, "ABC-123-new.mp4"),
		Match: models.FileMatchInfo{
			Path: filepath.Join(oldDir, "ABC-123.mp4"),
			Name: "ABC-123.mp4", Extension: ".mp4", MovieID: "ABC-123",
		},
		overwriteAuthorized: true,
		Conflicts:           []PlanConflict{},
	}
	_, err := strategy.Execute(plan)
	require.Error(t, err, "the inner leg must refuse the symlink even when authorized")
	assert.Contains(t, err.Error(), "symlink")

	if _, sd := os.Stat(newDir); !os.IsNotExist(sd) {
		assert.FailNow(t, "newDir must have rolled back to OldDir", "")
	}
	content, _ := os.ReadFile(filepath.Join(oldDir, "ABC-123.mp4"))
	assert.Equal(t, "mine", string(content))
	info, stErr := os.Lstat(filepath.Join(oldDir, "ABC-123-new.mp4"))
	require.NoError(t, stErr)
	assert.NotZero(t, info.Mode()&os.ModeSymlink, "planted symlink must survive the rolled-back rename")
}
