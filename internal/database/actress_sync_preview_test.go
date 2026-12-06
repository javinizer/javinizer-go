package database

import (
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/stretchr/testify/require"
)

func previewFixture(t *testing.T) (*actresscache.Snapshot, actresssync.Options, actresscache.Limits) {
	t.Helper()
	now := time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC)
	limits := actresscache.Limits{MaxBytes: 1 << 20, MaxRecordBytes: 1 << 16, MaxRecords: 100, MaxStringBytes: 4096, MaxTotalStringBytes: 1 << 18, MaxAliases: 32, MaxExternalIDs: 16, MaxTokensPerRecord: 1024}
	s, err := actresscache.Build(t.Context(), []actresscache.Evidence{{Source: "fixture", SourceID: "independent-7", Provenance: actresscache.Provenance{SourceURL: "https://example.invalid/actors/7", DatasetSHA256: strings.Repeat("a", 64), ParserRevision: "fixture-v1", ObservedAt: now}, Metadata: actresscache.Metadata{JapaneseName: "Incoming", Aliases: []string{"Not trusted"}}, ExternalIDs: []actresscache.ExternalID{{Namespace: "dmm", Value: "7"}}}}, limits)
	require.NoError(t, err)
	return s, actresssync.Options{Now: now, MaxAge: time.Hour, MaxActors: 20}, limits
}

func previewDatabaseState(t *testing.T, db *DB) map[string][]map[string]interface{} {
	t.Helper()
	var names []string
	require.NoError(t, db.Raw("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name").Scan(&names).Error)
	result := make(map[string][]map[string]interface{})
	for _, name := range names {
		var rows []map[string]interface{}
		require.NoError(t, db.Table(name).Order("rowid").Find(&rows).Error)
		result[name] = rows
	}
	return result
}
