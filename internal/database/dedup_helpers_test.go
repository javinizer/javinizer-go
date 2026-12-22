package database

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDeleteStaleCandidates_ListQueryError(t *testing.T) {
	db, err := New(&Config{Type: "sqlite", DSN: ":memory:", LogLevel: "silent"})
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	repo := NewActressRepository(db)
	require.NoError(t, db.Exec("DROP TABLE actresses").Error)

	_, err = repo.DeleteStaleCandidates(context.Background(), time.Now())
	require.Error(t, err)
}
