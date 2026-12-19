package database

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestActressImportSummaryRecord(t *testing.T) {
	var summary ActressImportSummary

	summary.Record(nil, errors.New("nil result error"))
	summary.Record(&ActressImportResult{Outcome: "other"}, errors.New("non-conflict error"))
	summary.Record(&ActressImportResult{Outcome: "conflicted"}, ErrActressImportIdentityConflict)
	summary.Record(&ActressImportResult{Outcome: "created"}, nil)
	summary.Record(&ActressImportResult{Outcome: "updated"}, nil)
	summary.Record(&ActressImportResult{Outcome: "unchanged"}, nil)
	summary.Record(&ActressImportResult{Outcome: "protected"}, nil)
	summary.Record(&ActressImportResult{Outcome: "ignored"}, nil)

	assert.Equal(t, ActressImportSummary{
		Imported:   2,
		Skipped:    2,
		Errors:     3,
		Created:    1,
		Updated:    1,
		Unchanged:  1,
		Protected:  1,
		Conflicted: 1,
	}, summary)
}
