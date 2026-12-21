package organizer

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
)

// CoverPin* tests exist only for pinned branch surfaces (#224 phase-C). They
// exercise named legs that production flows don't otherwise reach.

func TestCoverPin_KindNameEveryBranch(t *testing.T) {
	assert.Equal(t, "file", PlanConflict{Kind: ConflictFile}.kindName())
	assert.Equal(t, "directory", PlanConflict{Kind: ConflictDirectory}.kindName())
	assert.Equal(t, "symlink", PlanConflict{Kind: ConflictSymlink}.kindName())
	assert.Equal(t, "unknown", PlanConflict{Kind: ConflictKind(255)}.kindName())
}

func TestCoverPin_JoinKeepsBare(t *testing.T) {
	got := joinPlanConflictPaths([]PlanConflict{{Path: "/a"}, {Path: "/b"}})
	assert.Equal(t, "/a; /b", got)
}

// Target-Stat failure must surface as an error rather than a quiet swallow.
func TestCoverPin_RefusalErrPropagation(t *testing.T) {
	fs := afero.NewMemMapFs()
	_ = fs.MkdirAll("/dest", 0o755)
	wrapped := newStatFailBaseFS(fs, "fail-me.mp4")
	_, _, err := classifyAuthorizedDestination(wrapped, "/src/a.mp4", "/dest/fail-me.mp4")
	assert.Error(t, err)
}

func newStatFailBaseFS(base afero.Fs, targetBase string) *hookLstaterFS {
	return newHookLstaterFS(base, &hookLstaterFS{
		hookFS: &hookFS{
			Fs: base,
			stat: func(b afero.Fs, name string) (os.FileInfo, error) {
				if filepath.Base(name) == targetBase {
					return nil, errors.New("simulated stat failure")
				}
				return b.Stat(name)
			},
		},
		lstat: func(b afero.Fs, name string) (os.FileInfo, bool, error) {
			if filepath.Base(name) == targetBase {
				return nil, false, errors.New("simulated lstat failure")
			}
			if lst, ok := b.(afero.Lstater); ok {
				return lst.LstatIfPossible(name)
			}
			info, err := b.Stat(name)
			return info, false, err
		},
	})
}
