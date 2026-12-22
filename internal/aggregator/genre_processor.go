package aggregator

import (
	"context"
	"errors"
	"regexp"
	"sync"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

type genreProcessor struct {
	cfg                *MetadataConfig
	repo               genreLookup
	cache              map[string]string
	mu                 sync.RWMutex
	ignoreGenreRegexes []*regexp.Regexp
}

// NewGenreProcessor creates a genreProcessor from config and an optional repository.
func NewGenreProcessor(cfg *MetadataConfig, repo genreLookup) *genreProcessor {
	if cfg == nil {
		return nil
	}
	gp := &genreProcessor{
		cfg:   cfg,
		repo:  repo,
		cache: make(map[string]string),
	}
	gp.mu.Lock()
	if cfg.GenreReplacement.Enabled && repo != nil {
		replacementMap, err := gp.repo.GetReplacementMap(context.Background())
		if err == nil {
			gp.cache = replacementMap
		}
	}
	gp.compileRegexes()
	gp.mu.Unlock()
	return gp
}

func (gp *genreProcessor) applyReplacement(original string) string {
	if gp == nil || gp.cfg == nil || !gp.cfg.GenreReplacement.Enabled {
		return original
	}

	gp.mu.RLock()
	replacement, exists := gp.cache[original]
	gp.mu.RUnlock()

	if exists {
		return replacement
	}

	if gp.cfg.GenreReplacement.AutoAdd && gp.repo != nil {
		genreReplacement := &models.GenreReplacement{
			Original:    original,
			Replacement: original,
		}

		gp.mu.Lock()
		var shouldCreate bool
		if _, alreadyExists := gp.cache[original]; !alreadyExists {
			gp.cache[original] = original
			shouldCreate = true
		}
		gp.mu.Unlock()

		if shouldCreate {
			if err := gp.repo.Create(context.Background(), genreReplacement); err != nil {
				if !errors.Is(err, database.ErrDuplicateKey) {
					logging.Warnf("genre auto-add failed for %q: %v", original, err)
				}
			}
		}
	}

	return original
}

func (gp *genreProcessor) isIgnored(genre string) bool {
	if gp == nil {
		return false
	}
	gp.mu.RLock()
	regexes := gp.ignoreGenreRegexes
	gp.mu.RUnlock()

	for _, re := range regexes {
		if re.MatchString(genre) {
			return true
		}
	}

	if gp.cfg != nil {
		for _, ignored := range gp.cfg.IgnoreGenres {
			if genre == ignored {
				return true
			}
		}
	}

	return false
}

func (gp *genreProcessor) Reload(ctx context.Context) {
	if gp == nil {
		return
	}
	gp.loadCache(ctx)
}

func (gp *genreProcessor) loadCache(ctx context.Context) {
	if gp.repo == nil {
		return
	}

	replacementMap, err := gp.repo.GetReplacementMap(ctx)
	if err == nil {
		gp.mu.Lock()
		gp.cache = replacementMap
		gp.compileRegexes()
		gp.mu.Unlock()
	}
}

func (gp *genreProcessor) compileRegexes() {
	regexes := make([]*regexp.Regexp, 0)

	if gp.cfg != nil {
		for _, pattern := range gp.cfg.IgnoreGenres {
			if isRegexPattern(pattern) {
				compiled, err := regexp.Compile(pattern)
				if err == nil {
					regexes = append(regexes, compiled)
				} else {
					logging.Warnf("invalid ignore_genres regex %q: %v", pattern, err)
				}
			}
		}
	}

	gp.ignoreGenreRegexes = regexes
}
