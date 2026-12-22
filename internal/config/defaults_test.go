package config

import (
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultConfigMatchesExample(t *testing.T) {
	_, testFile, _, _ := runtime.Caller(0)
	examplePath := filepath.Join(filepath.Dir(testFile), "..", "..", "configs", "config.yaml.example")
	ex, err := Load(examplePath)
	require.NoError(t, err, "failed to load %s", examplePath)
	def := DefaultConfig(nil, nil)

	assert.Equal(t, ex.Server.Host, def.Server.Host)
	assert.Equal(t, ex.Server.Port, def.Server.Port)
	assert.Equal(t, ex.Scrapers.UserAgent, def.Scrapers.UserAgent)
	assert.Equal(t, ex.Scrapers.Referer, def.Scrapers.Referer)
	assert.Equal(t, ex.Scrapers.TimeoutSeconds, def.Scrapers.TimeoutSeconds)
	assert.Equal(t, ex.Scrapers.RequestTimeoutSeconds, def.Scrapers.RequestTimeoutSeconds)
	assert.Equal(t, ex.Scrapers.Proxy.Enabled, def.Scrapers.Proxy.Enabled)
	assert.Equal(t, ex.Scrapers.Proxy.DefaultProfile, def.Scrapers.Proxy.DefaultProfile)
	assert.Equal(t, ex.Scrapers.FlareSolverr, def.Scrapers.FlareSolverr)
	assert.Equal(t, ex.System.Umask, def.System.Umask)
	assert.Equal(t, ex.Output.Download.DownloadCover, def.Output.Download.DownloadCover)
	assert.Equal(t, ex.Output.Download.DownloadPoster, def.Output.Download.DownloadPoster)
	assert.Equal(t, ex.Output.Download.DownloadExtrafanart, def.Output.Download.DownloadExtrafanart)
	assert.Equal(t, ex.Output.Download.DownloadTrailer, def.Output.Download.DownloadTrailer)
	assert.Equal(t, ex.Output.Download.DownloadActress, def.Output.Download.DownloadActress)
	assert.Equal(t, ex.Output.Operation.RenameFile, def.Output.Operation.RenameFile)
	assert.Equal(t, ex.Output.Operation.AllowRevert, def.Output.Operation.AllowRevert)
	assert.Equal(t, ex.Output.Template.FolderFormat, def.Output.Template.FolderFormat)
	assert.Equal(t, ex.Output.Template.FileFormat, def.Output.Template.FileFormat)
	assert.Equal(t, ex.Metadata.NFO.Feature, def.Metadata.NFO.Feature)
	assert.Equal(t, ex.Metadata.ActressDatabase, def.Metadata.ActressDatabase)
	assert.Equal(t, ex.Database.Type, def.Database.Type)
	assert.Equal(t, ex.Database.LogLevel, def.Database.LogLevel)
	assert.Equal(t, ex.Logging.Level, def.Logging.Level)
	assert.Equal(t, ex.Logging.Format, def.Logging.Format)
	assert.Equal(t, ex.API.Security.AllowedOrigins, def.API.Security.AllowedOrigins)
	assert.Equal(t, ex.API.Security.MaxFilesPerScan, def.API.Security.MaxFilesPerScan)
	assert.Equal(t, ex.API.Security.ScanTimeoutSeconds, def.API.Security.ScanTimeoutSeconds)
	assert.Equal(t, ex.Matching, def.Matching)
	assert.Equal(t, ex.Metadata.Translation.SourceLanguage, def.Metadata.Translation.SourceLanguage)
	assert.Equal(t, ex.Metadata.Translation.TargetLanguage, def.Metadata.Translation.TargetLanguage)
	assert.Equal(t, ex.Performance.MaxWorkers, def.Performance.MaxWorkers)
	assert.Equal(t, ex.Performance.WorkerTimeout, def.Performance.WorkerTimeout)
}
