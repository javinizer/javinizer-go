package nfo

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// MergeWithExistingOptions configures how MergeWithExistingNFO combines scraped data with an existing NFO.
type MergeWithExistingOptions struct {
	Match           models.FileMatchInfo
	ForceOverwrite  bool
	UseCreditedName bool
	PreserveNFO     bool
	ScalarStrategy  MergeStrategy
	ArrayStrategy   bool
}

// MergeWithExistingResult is the outcome of merging scraped metadata with an existing NFO.
type MergeWithExistingResult struct {
	Err          error
	Movie        *models.Movie
	Merged       bool
	MergeStats   *MergeStats
	FoundNFOPath string
}

// MergeWithExistingNFO merges scraped movie metadata with an existing NFO on disk.
func (g *Generator) MergeWithExistingNFO(movie *models.Movie, opts MergeWithExistingOptions) MergeWithExistingResult {
	result := MergeWithExistingResult{Movie: movie}
	if opts.ForceOverwrite || g == nil || g.fs == nil {
		return result
	}

	fs := g.fs
	nfoConfig := g.config
	templateEngine := g.templateEngine

	isMultiPart := opts.Match.IsMultiPart
	partSuffix := ""
	if isMultiPart {
		partSuffix = opts.Match.PartSuffix
	}

	var nameCfg NFONameConfig
	if nfoConfig != nil {
		nameCfg = nfoConfig.ToNFONameConfig(isMultiPart, partSuffix, opts.Match.PartNumber)
	} else {
		nameCfg = NFONameConfig{
			IsMultiPart: isMultiPart,
			PartSuffix:  partSuffix,
			PartNumber:  opts.Match.PartNumber,
		}
	}
	foundPath := findNFOFile(fs, filepath.Dir(opts.Match.Path), movie, nameCfg, opts.Match.Path, templateEngine)
	if foundPath == "" {
		return result
	}
	result.FoundNFOPath = foundPath
	parseResult, parseErr := ParseNFO(fs, foundPath)
	if parseErr != nil {
		logging.Warnf("[workflow] Failed to parse existing NFO for %s: %v (using scraped data only)", movie.ID, parseErr)
		return result
	}
	RemapParsedNFOTitleForMerge(parseResult.Movie, movie.Title)
	scalarStrategy := opts.ScalarStrategy
	mergeArrays := opts.ArrayStrategy
	if opts.PreserveNFO {
		scalarStrategy = PreserveExisting
	}
	useCreditedName := opts.UseCreditedName || (nfoConfig != nil && nfoConfig.UseCreditedName)
	mergeResult, ambiguity := mergeAvailableMovieMetadata(movie, parseResult.Movie, scalarStrategy, mergeArrays, useCreditedName)
	if ambiguity != nil {
		result.Err = fmt.Errorf("existing NFO %s: %w", foundPath, ambiguity)
		return result
	}
	result.Movie = mergeResult.Merged
	result.Merged = true
	result.MergeStats = &mergeResult.Stats
	return result
}

// RemapParsedNFOTitleForMerge treats a parsed NFO <title> as a display title (javinizer writes DisplayTitle there): when DisplayTitle is empty it moves Title to DisplayTitle and clears Title, so merges never pull a code-prefixed NFO display title into the base Title.
func RemapParsedNFOTitleForMerge(movie *models.Movie, scrapedTitle string) {
	if movie == nil {
		return
	}
	if movie.DisplayTitle != "" || movie.Title == "" {
		return
	}
	if !looksLikeJavinizerDisplayTitle(movie.Title, movie.ID) {
		return
	}
	if strings.TrimSpace(scrapedTitle) == "" {
		movie.Title = stripCodePrefix(movie.Title, movie.ID)
		return
	}
	movie.DisplayTitle = movie.Title
	movie.Title = ""
}

func looksLikeJavinizerDisplayTitle(title, movieID string) bool {
	title = strings.TrimSpace(title)
	if movieID == "" || title == "" {
		return false
	}
	lower := strings.ToLower(title)
	id := strings.ToLower(movieID)
	if strings.HasPrefix(lower, "["+id+"]") {
		return true
	}
	if !strings.HasPrefix(lower, id) {
		return false
	}
	rest := lower[len(id):]
	if rest == "" {
		return false
	}
	return !isAlnum(rune(rest[0]))
}

func stripCodePrefix(title, movieID string) string {
	title = strings.TrimSpace(title)
	if movieID == "" {
		return title
	}
	lower := strings.ToLower(title)
	id := strings.ToLower(movieID)
	var stripped string
	if strings.HasPrefix(lower, "["+id+"]") {
		stripped = title[len(movieID)+2:]
	} else if strings.HasPrefix(lower, id) {
		stripped = title[len(movieID):]
	} else {
		return title
	}
	stripped = strings.TrimSpace(stripped)
	if stripped != "" && stripped[0] < utf8.RuneSelf && !isAlnum(rune(stripped[0])) {
		stripped = strings.TrimSpace(stripped[1:])
	}
	return stripped
}

func isAlnum(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}
