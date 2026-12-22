package aggregator

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
)

type genreLookup interface {
	GetReplacementMap(ctx context.Context) (map[string]string, error)

	Create(ctx context.Context, replacement *models.GenreReplacement) error
}

type wordLookup interface {
	GetReplacementMap(ctx context.Context) (map[string]string, error)
	GetReplacementEntries(ctx context.Context) ([]models.WordReplacement, error)
}

type aliasLookup interface {
	GetAliasMap(ctx context.Context) (map[string]string, error)
}
