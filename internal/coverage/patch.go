package coverage

import (
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

// PatchSummary models Codecov-style patch coverage: hit/miss/partial counts restricted to the lines added or modified in the current change (the diff against the base ref), excluding ignored paths.
type PatchSummary struct {
	Total   int
	Hit     int
	Partial int
	Miss    int
	Percent float64
	Files   []string
}

// PatchLineSet maps a repo-relative file path to the set of line numbers that were added or modified in the diff.
type PatchLineSet map[string]map[int]bool

// PatchOptions configures patch-coverage analysis.
type PatchOptions struct {
	PatchLines   PatchLineSet
	IgnoreGlobs  []string
	ModulePrefix string
}

// AnalyzeProfilePatch reads a Go cover profile and returns Codecov-style patch coverage for the lines in opts.PatchLines, excluding ignored paths.
func AnalyzeProfilePatch(profilePath string, opts PatchOptions) (PatchSummary, error) {
	file, err := os.Open(profilePath)
	if err != nil {
		return PatchSummary{}, fmt.Errorf("open profile: %w", err)
	}
	defer func() { _ = file.Close() }()

	return analyzePatch(file, opts)
}

func analyzePatch(r io.Reader, opts PatchOptions) (PatchSummary, error) {
	isIgnored := compileIgnoreMatcher(opts.IgnoreGlobs, "")
	merged, err := readMergedBlocks(r)
	if err != nil {
		return PatchSummary{}, err
	}

	fileLines := make(map[string]map[int]*lineState)
	changedFiles := make(map[string]bool)
	profileFiles := make(map[string]bool)
	for _, entry := range merged {
		repoPath := strings.TrimPrefix(entry.file, opts.ModulePrefix)
		if !isIgnored(repoPath) {
			profileFiles[repoPath] = true
		}
	}
	for repoPath, lines := range opts.PatchLines {
		if isIgnored(repoPath) {
			continue
		}
		changedFiles[repoPath] = true
		if profileFiles[repoPath] {
			continue
		}
		state := make(map[int]*lineState, len(lines))
		for line := range lines {
			state[line] = &lineState{}
		}
		fileLines[repoPath] = state
	}

	for _, entry := range merged {
		repoPath := strings.TrimPrefix(entry.file, opts.ModulePrefix)
		if isIgnored(repoPath) {
			continue
		}
		patchLines, hasPatch := opts.PatchLines[repoPath]
		if !hasPatch {
			continue
		}
		changedFiles[repoPath] = true
		recordBlockLines(fileLines, repoPath, entry, patchLines)
	}

	lineSummary := summarizeFileLines(fileLines)
	summary := PatchSummary{
		Total:   lineSummary.Total,
		Hit:     lineSummary.Hit,
		Partial: lineSummary.Partial,
		Miss:    lineSummary.Miss,
		Percent: lineSummary.Percent,
	}
	for f := range changedFiles {
		summary.Files = append(summary.Files, f)
	}

	return summary, nil
}

func compileIgnoreGlob(pattern string) (*regexp.Regexp, error) {
	pattern = strings.TrimPrefix(pattern, "./")
	var b strings.Builder
	b.WriteString("^")
	i := 0
	for i < len(pattern) {
		if i+1 < len(pattern) && pattern[i] == '*' && pattern[i+1] == '*' {
			b.WriteString(".*")
			i += 2
			if i < len(pattern) && pattern[i] == '/' {
				i++
			}
		} else if pattern[i] == '*' {
			b.WriteString("[^/]*")
			i++
		} else if pattern[i] == '?' {
			b.WriteString("[^/]")
			i++
		} else if strings.IndexByte(`\.+()|[]{}^$`, pattern[i]) >= 0 {
			b.WriteByte('\\')
			b.WriteByte(pattern[i])
			i++
		} else {
			b.WriteByte(pattern[i])
			i++
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}
