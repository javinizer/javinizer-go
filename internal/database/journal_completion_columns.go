package database

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/models"
)

// JournalCompletionColumns is the narrow completion-owned part of an operation row.
type JournalCompletionColumns struct {
	NewPath         string
	InPlaceRenamed  bool
	OriginalDirPath string
	RevertStatus    models.RevertStatusEnum
	FoundNFOPath    string
	NFOPath         string
}

type journalCompletionColumnsContextKey struct{}

// WithJournalCompletionColumns opts UpdateJournalInTx into a combined journal and completion-column commit.
func WithJournalCompletionColumns(ctx context.Context, completion func() (*JournalCompletionColumns, error)) context.Context {
	return context.WithValue(ctx, journalCompletionColumnsContextKey{}, completion)
}

// ResolveJournalCompletionColumns evaluates the optional completion payload.
func ResolveJournalCompletionColumns(ctx context.Context) (*JournalCompletionColumns, error) {
	completion, _ := ctx.Value(journalCompletionColumnsContextKey{}).(func() (*JournalCompletionColumns, error))
	if completion == nil {
		return nil, nil
	}
	return completion()
}
