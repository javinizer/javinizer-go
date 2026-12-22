package bridge_test

import (
	"testing"

	"github.com/javinizer/javinizer-go/internal/aggregator"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/downloader"
	"github.com/javinizer/javinizer-go/internal/matcher"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/scanner"
	"github.com/javinizer/javinizer-go/internal/scrape"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigBridgeRoundTrips(t *testing.T) {
	cfg := config.DefaultConfig(nil, nil)
	_, err := config.Prepare(cfg)
	require.NoError(t, err)

	cfg.Matching.RegexEnabled, cfg.Matching.RegexPattern = true, `^[A-Z]+-\d+`
	cfg.Matching.Extensions, cfg.Matching.MinSizeMB, cfg.Matching.ExcludePatterns = []string{".mp4", ".mkv"}, 100, []string{"*.tmp"}
	cfg.Output.Template.FolderFormat, cfg.Output.Template.FileFormat, cfg.Output.Operation.AllowRevert = "{id}", "{id}-{title}", true
	cfg.Metadata.NFO.Feature.Enabled, cfg.Metadata.NFO.Feature.PerFile = true, true
	cfg.Output.Download.DownloadPoster, cfg.Output.Download.DownloadCover, cfg.Output.Download.DownloadTimeout = true, false, 120
	cfg.Scrapers.UserAgent, cfg.Scrapers.Priority = "test-agent", []string{"r18dev", "dmm"}

	nn := nfo.NFONameConfigFromAppConfig(cfg)
	mc, sc, oc := matcher.ConfigFromAppConfig(cfg), scanner.ConfigFromAppConfig(cfg), organizer.ConfigFromAppConfig(cfg, nn)
	nc, dc, spc, ac := nfo.ConfigFromAppConfig(cfg, nn), downloader.ConfigFromAppConfig(cfg, nn), scrape.ConfigFromAppConfig(cfg), aggregator.ConfigFromAppConfig(cfg)

	assert.Equal(t, []any{true, `^[A-Z]+-\d+`}, []any{mc.RegexEnabled, mc.RegexPattern})
	assert.Equal(t, []any{[]string{".mp4", ".mkv"}, 100, []string{"*.tmp"}}, []any{sc.Extensions, sc.MinSizeMB, sc.ExcludePatterns})
	assert.Equal(t, []any{"{id}", "{id}-{title}", true}, []any{oc.FolderFormat, oc.FileFormat, oc.AllowRevert})
	assert.True(t, nc.PerFile)
	assert.Equal(t, []any{true, false, 120}, []any{dc.DownloadPoster, dc.DownloadCover, dc.DownloadTimeout})
	assert.Equal(t, []any{"test-agent", []string{"r18dev", "dmm"}, []string{"r18dev", "dmm"}}, []any{spc.UserAgent, spc.ScrapersPriority, ac.ScrapersPriority})
}

func TestConfigBridgeNilConfig(t *testing.T) {
	assert.Nil(t, matcher.ConfigFromAppConfig(nil))
	assert.Nil(t, scanner.ConfigFromAppConfig(nil))
	assert.Nil(t, organizer.ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	assert.Nil(t, nfo.ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	assert.Nil(t, downloader.ConfigFromAppConfig(nil, nfo.NFONameConfig{}))
	assert.Nil(t, scrape.ConfigFromAppConfig(nil))
	assert.Nil(t, aggregator.ConfigFromAppConfig(nil))
}
