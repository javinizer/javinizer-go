package aggregator

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/stretchr/testify/require"
)

func copyMap(src map[string]string) map[string]string {
	dst := make(map[string]string, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func newAliasResolverWithCache(cfg *MetadataConfig, repo aliasLookup, cache map[string]string) *aliasResolver {
	return &aliasResolver{cfg: cfg, repo: repo, cache: copyMap(cache)}
}

func newGenreProcessorWithCache(cfg *MetadataConfig, repo genreLookup, cache map[string]string) *genreProcessor {
	gp := &genreProcessor{cfg: cfg, repo: repo, cache: copyMap(cache)}
	gp.mu.Lock()
	gp.compileRegexes()
	gp.mu.Unlock()
	return gp
}

func newWordProcessorWithCache(cfg *MetadataConfig, repo wordLookup, cache map[string]string) *wordProcessor {
	copied := copyMap(cache)
	entries := make([]wordReplacementEntry, 0, len(copied))
	for orig, repl := range copied {
		entries = append(entries, wordReplacementEntry{orig: orig, repl: repl})
	}
	return &wordProcessor{cfg: cfg, repo: repo, cache: copied, sorted: buildWordReplacementSorted(entries)}
}

func newWordProcessorWithEntries(cfg *MetadataConfig, entries []wordReplacementEntry) *wordProcessor {
	cache := make(map[string]string, len(entries))
	for _, e := range entries {
		cache[e.orig] = e.repl
	}
	return &wordProcessor{cfg: cfg, sorted: buildWordReplacementSorted(entries), cache: cache}
}

func testConfigFromAppConfig(cfg *config.Config) *Config {
	return &Config{
		Metadata:         MetadataConfigFromApp(&cfg.Metadata),
		ScrapersPriority: append([]string(nil), cfg.Scrapers.Priority...),
	}
}

func newAggregatorNoDB(cfg *Config) *Aggregator {
	return New(cfg, NewGenreProcessor(cfg.Metadata, nil), NewWordProcessor(cfg.Metadata, nil), NewAliasResolver(cfg.Metadata, nil))
}

func newSimpleAggregator(priority ...string) *Aggregator {
	return newAggregatorNoDB(&Config{
		Metadata:         &MetadataConfig{Priority: config.PriorityConfig{Priority: priority}},
		ScrapersPriority: priority,
	})
}

func openAggregatorTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.New(&database.Config{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "test.db")})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	require.NoError(t, db.RunMigrationsOnStartup(context.Background()))
	return db
}
