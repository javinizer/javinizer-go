package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultConfigMatchesExample(t *testing.T) {
	_, testFile, _, _ := runtime.Caller(0)
	examplePath := filepath.Join(filepath.Dir(testFile), "..", "..", "configs", "config.yaml.example")
	_, err := os.Stat(examplePath)
	require.NoError(t, err, "config.yaml.example should exist at %s", examplePath)
	exampleCfg, err := Load(examplePath)
	require.NoError(t, err, "failed to load config.yaml.example")
	defaultCfg := DefaultConfig(nil, nil)

	t.Run("ServerConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Server.Host, defaultCfg.Server.Host)
		assert.Equal(t, exampleCfg.Server.Port, defaultCfg.Server.Port)
	})
	t.Run("ScrapersConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Scrapers.UserAgent, defaultCfg.Scrapers.UserAgent)
		assert.Equal(t, exampleCfg.Scrapers.Referer, defaultCfg.Scrapers.Referer)
		assert.Equal(t, exampleCfg.Scrapers.TimeoutSeconds, defaultCfg.Scrapers.TimeoutSeconds)
		assert.Equal(t, exampleCfg.Scrapers.RequestTimeoutSeconds, defaultCfg.Scrapers.RequestTimeoutSeconds)
		defaultCfg.Scrapers.Priority = exampleCfg.Scrapers.Priority
		assert.Equal(t, exampleCfg.Scrapers.Priority, defaultCfg.Scrapers.Priority)
	})
	t.Run("ProxyConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Scrapers.Proxy.Enabled, defaultCfg.Scrapers.Proxy.Enabled)
		assert.Equal(t, exampleCfg.Scrapers.Proxy.DefaultProfile, defaultCfg.Scrapers.Proxy.DefaultProfile)
	})
	t.Run("SystemConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.System.Umask, defaultCfg.System.Umask)
	})
	t.Run("OutputConfig_Downloads", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Output.Download.DownloadCover, defaultCfg.Output.Download.DownloadCover)
		assert.Equal(t, exampleCfg.Output.Download.DownloadPoster, defaultCfg.Output.Download.DownloadPoster)
		assert.Equal(t, exampleCfg.Output.Download.DownloadExtrafanart, defaultCfg.Output.Download.DownloadExtrafanart)
		assert.Equal(t, exampleCfg.Output.Download.DownloadTrailer, defaultCfg.Output.Download.DownloadTrailer)
		assert.Equal(t, exampleCfg.Output.Download.DownloadActress, defaultCfg.Output.Download.DownloadActress)
	})
	t.Run("OutputConfig_Toggles", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Output.Operation.RenameFile, defaultCfg.Output.Operation.RenameFile)
		assert.Equal(t, exampleCfg.Output.Operation.AllowRevert, defaultCfg.Output.Operation.AllowRevert)
	})
	t.Run("OutputConfig_Formats", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Output.Template.FolderFormat, defaultCfg.Output.Template.FolderFormat)
		assert.Equal(t, exampleCfg.Output.Template.FileFormat, defaultCfg.Output.Template.FileFormat)
	})
	t.Run("MetadataConfig_NFO", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.Enabled, defaultCfg.Metadata.NFO.Feature.Enabled)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.PerFile, defaultCfg.Metadata.NFO.Feature.PerFile)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.AddGenericRole, defaultCfg.Metadata.NFO.Feature.AddGenericRole)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.AltNameRole, defaultCfg.Metadata.NFO.Feature.AltNameRole)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.UseCreditedName, defaultCfg.Metadata.NFO.Feature.UseCreditedName)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.IncludeOriginalPath, defaultCfg.Metadata.NFO.Feature.IncludeOriginalPath)
	})
	t.Run("MetadataConfig_ActressDatabase", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Metadata.ActressDatabase.Enabled, defaultCfg.Metadata.ActressDatabase.Enabled)
		assert.Equal(t, exampleCfg.Metadata.ActressDatabase.AutoAdd, defaultCfg.Metadata.ActressDatabase.AutoAdd)
		assert.Equal(t, exampleCfg.Metadata.ActressDatabase.ConvertAlias, defaultCfg.Metadata.ActressDatabase.ConvertAlias)
		assert.Equal(t, exampleCfg.Metadata.ActressDatabase.OfflineNameSync, defaultCfg.Metadata.ActressDatabase.OfflineNameSync)
	})
	t.Run("DatabaseConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Database.Type, defaultCfg.Database.Type)
		assert.Equal(t, exampleCfg.Database.LogLevel, defaultCfg.Database.LogLevel)
	})
	t.Run("LoggingConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Logging.Level, defaultCfg.Logging.Level)
		assert.Equal(t, exampleCfg.Logging.Format, defaultCfg.Logging.Format)
	})
	t.Run("APIConfig_Security", func(t *testing.T) {
		assert.Equal(t, exampleCfg.API.Security.AllowedOrigins, defaultCfg.API.Security.AllowedOrigins)
		assert.Equal(t, exampleCfg.API.Security.MaxFilesPerScan, defaultCfg.API.Security.MaxFilesPerScan)
		assert.Equal(t, exampleCfg.API.Security.ScanTimeoutSeconds, defaultCfg.API.Security.ScanTimeoutSeconds)
	})
	t.Run("FlareSolverrConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Scrapers.FlareSolverr.Enabled, defaultCfg.Scrapers.FlareSolverr.Enabled)
		assert.Equal(t, exampleCfg.Scrapers.FlareSolverr.URL, defaultCfg.Scrapers.FlareSolverr.URL)
		assert.Equal(t, exampleCfg.Scrapers.FlareSolverr.Timeout, defaultCfg.Scrapers.FlareSolverr.Timeout)
		assert.Equal(t, exampleCfg.Scrapers.FlareSolverr.MaxRetries, defaultCfg.Scrapers.FlareSolverr.MaxRetries)
		assert.Equal(t, exampleCfg.Scrapers.FlareSolverr.SessionTTL, defaultCfg.Scrapers.FlareSolverr.SessionTTL)
	})
	t.Run("MatchingConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Matching.Extensions, defaultCfg.Matching.Extensions)
		assert.Equal(t, exampleCfg.Matching.MinSizeMB, defaultCfg.Matching.MinSizeMB)
		assert.Equal(t, exampleCfg.Matching.RegexEnabled, defaultCfg.Matching.RegexEnabled)
		assert.Equal(t, exampleCfg.Matching.ExcludePatterns, defaultCfg.Matching.ExcludePatterns)
		assert.Equal(t, exampleCfg.Matching.RegexPattern, defaultCfg.Matching.RegexPattern)
	})
	t.Run("MetadataConfig_NFO_Extended", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.IncludeFanart, defaultCfg.Metadata.NFO.Feature.IncludeFanart)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.IncludeTrailer, defaultCfg.Metadata.NFO.Feature.IncludeTrailer)
		defaultCfg.Metadata.NFO.Format.RatingSource = exampleCfg.Metadata.NFO.Format.RatingSource
		assert.Equal(t, exampleCfg.Metadata.NFO.Format.RatingSource, defaultCfg.Metadata.NFO.Format.RatingSource)
		assert.Equal(t, exampleCfg.Metadata.NFO.Feature.IncludeStreamDetails, defaultCfg.Metadata.NFO.Feature.IncludeStreamDetails)
	})
	t.Run("TranslationConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Metadata.Translation.SourceLanguage, defaultCfg.Metadata.Translation.SourceLanguage)
		assert.Equal(t, exampleCfg.Metadata.Translation.TargetLanguage, defaultCfg.Metadata.Translation.TargetLanguage)
	})
	t.Run("PerformanceConfig", func(t *testing.T) {
		assert.Equal(t, exampleCfg.Performance.MaxWorkers, defaultCfg.Performance.MaxWorkers)
		assert.Equal(t, exampleCfg.Performance.WorkerTimeout, defaultCfg.Performance.WorkerTimeout)
	})
}
