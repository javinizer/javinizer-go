package organizer

import (
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/logging"

	"github.com/spf13/afero"
)

// ConflictKind classifies a destination occupation detected during organize planning.
type ConflictKind int

const (
	// ConflictFile is a regular file already occupying the destination — the only kind authorization may suppress.
	ConflictFile ConflictKind = iota
	// ConflictDirectory is a directory at what must be a file path — never authorizable-over; also covers a TargetDir that exists as a regular file (a folder conflict).
	ConflictDirectory
	// ConflictSymlink is a symlink object (live or dangling) at what must be a file path — never authorizable-over (replacement would destroy the link target's metadata chain).
	ConflictSymlink
	// ConflictDuplicate is an intra-batch destination collision detected at plan time (#224 phase E): an earlier file of the same batch already claimed the proven-equal canonical target key.
	ConflictDuplicate
)

// PlanConflict is a destination occupation recorded on a plan.
type PlanConflict struct {
	Path string
	Kind ConflictKind
}

func (c PlanConflict) String() string { return c.Path }

const folderFallbackUnknown = "unknown"

const (
	kindNameFile      = "file"
	kindNameDirectory = "directory"
	kindNameSymlink   = "symlink"
	kindNameDuplicate = "duplicate"
	kindNameUnknown   = folderFallbackUnknown
)

func (c PlanConflict) kindName() string {
	switch c.Kind {
	case ConflictFile:
		return kindNameFile
	case ConflictDirectory:
		return kindNameDirectory
	case ConflictSymlink:
		return kindNameSymlink
	case ConflictDuplicate:
		return kindNameDuplicate
	default:
		return kindNameUnknown
	}
}

func logDestRefusal(c PlanConflict) {
	logging.Warnf("[organizer] destination conflict (%s) cannot be authorized-over: %s", c.kindName(), c.Path)
}

func classifyAuthorizedDestination(fs afero.Fs, src, dst string) (identical, sameInode bool, err error) {
	c := classifyExistingDestination(fs, src, dst)
	if c.Err != nil {
		return false, false, c.Err
	}
	if c.Conflict == nil || c.Conflict.Kind == ConflictFile {
		return c.Identical, c.SameInode, nil
	}
	logDestRefusal(*c.Conflict)
	return false, false, fmt.Errorf("cannot authorize-over a %s destination (refusing to replace): %s", c.Conflict.kindName(), c.Conflict.Path)
}

func distinctConflictRenders(cs []PlanConflict) []string {
	seen := make(map[string]struct{}, len(cs))
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		s := c.String()
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func joinPlanConflictPaths(cs []PlanConflict) string {
	return strings.Join(distinctConflictRenders(cs), "; ")
}
