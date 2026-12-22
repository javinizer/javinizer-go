package database

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
)

type operationColumnGuardContextKey struct{}

// WithOperationColumnGuard adds optional validation to UpdateNonJournalFields.
func WithOperationColumnGuard(ctx context.Context, guard func(current *models.BatchFileOperation) error) context.Context {
	return context.WithValue(ctx, operationColumnGuardContextKey{}, guard)
}
