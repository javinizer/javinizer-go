package genre

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

// GenreDeps holds the repositories that genre handlers need.
type GenreDeps struct {
	database.ReplacementRepos
	database.TranslationRepos
	ConfigStore GenreConfigStore
}

// NewGenreDeps creates a GenreDeps from domain-oriented sub-structs.
func NewGenreDeps(
	replacement database.ReplacementRepos,
	translation database.TranslationRepos,
) GenreDeps {
	return GenreDeps{
		ReplacementRepos: replacement,
		TranslationRepos: translation,
		ConfigStore:      noopGenreConfigStore{},
	}
}

func (d GenreDeps) safeFindTranslationsByIDsAndLanguage(ctx context.Context, genreIDs []uint, lang string) (map[uint][]models.GenreTranslation, error) {
	if d.GenreTranslationRepo == nil {
		return nil, nil
	}
	return d.GenreTranslationRepo.FindByGenreIDsAndLanguage(ctx, genreIDs, lang)
}
