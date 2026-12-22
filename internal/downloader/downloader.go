package downloader

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/httpclient"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

var restoreOpenReplacementSource = openRestoreSourceNoFollow

func openRestoreSourceNoFollow(fsys afero.Fs, backup string) (afero.File, error) {
	return fsutil.OpenRestoreSourceNoFollow(fsys, backup, refuseRestoreSource)
}

// Downloader handles media file downloads
type Downloader struct {
	fs             afero.Fs
	config         *Config
	httpClient     httpclient.HTTPClient
	templateEngine template.EngineInterface
	pathResolver   *MediaPathResolver

	destLocks *fsutil.KeyedLockRegistry

	actorFirstNameOrder bool
}

// DownloadCmd carries all parameters for the single-method Download seam.
type DownloadCmd struct {
	Movie                  *models.Movie
	DestDir                string
	Multipart              *MultipartInfo
	DownloadExtrafanart    *bool
	OverwriteExistingMedia bool
	Dedup                  *sync.Map
	DedupOwnerKey          string
	DedupLogicalKey        string
	OperationID            string
	Recorder               ReplacementRecorder
}

// DownloadOutcome wraps the results of a Download call.
type DownloadOutcome struct {
	Results         []DownloadResult
	DownloadedPaths []string
	CreatedPaths    []string
}

// DownloaderInterface is the single-method seam for media downloads.
type DownloaderInterface interface {
	Download(ctx context.Context, cmd DownloadCmd) (*DownloadOutcome, error)
}

// DownloadPartialError is surfaced when all critical media (cover/poster) failed to download while non-critical media (actress images, extrafanart) may have succeeded.
type DownloadPartialError struct {
	Attempted int
	Succeeded int
}

func (e *DownloadPartialError) Error() string {
	return fmt.Sprintf("download: %d critical media attempted, %d succeeded", e.Attempted, e.Succeeded)
}

var _ DownloaderInterface = (*Downloader)(nil)

// DownloadResult represents the result of a download operation
type DownloadResult struct {
	URL              string
	LocalPath        string
	Size             int64
	Downloaded       bool
	Replaced         bool
	Skipped          bool
	Error            error
	Type             MediaType
	Duration         time.Duration
	producerIdentity installedDestIdentity
}

// MediaType represents the type of media being downloaded
type MediaType string

// MediaType values are the kinds of media the downloader can fetch.
const (
	MediaTypeCover       MediaType = "cover"
	MediaTypePoster      MediaType = "poster"
	MediaTypeExtrafanart MediaType = "extrafanart"
	MediaTypeTrailer     MediaType = "trailer"
	MediaTypeActress     MediaType = "actress"
)

// MultipartInfo holds multipart file information for template rendering
type MultipartInfo struct {
	IsMultiPart bool
	PartNumber  int
	PartSuffix  string
}

// NewDownloader creates a new media downloader
func NewDownloader(client httpclient.HTTPClient, fs afero.Fs, cfg *Config, engine template.EngineInterface) *Downloader {
	if engine == nil {
		engine = template.NewEngine()
	}
	return &Downloader{
		fs:                  fs,
		config:              cfg,
		httpClient:          client,
		templateEngine:      engine,
		pathResolver:        NewMediaPathResolver(cfg.MediaFormatConfig, engine),
		destLocks:           fsutil.SharedDestLocks(),
		actorFirstNameOrder: cfg.ActorFirstNameOrder,
	}
}

// WithDestLocks returns a copy sharing everything but the destination lock registry — tests use isolated registries.
func (d *Downloader) WithDestLocks(reg *fsutil.KeyedLockRegistry) *Downloader {
	cp := *d
	cp.destLocks = reg
	return &cp
}

func (d *Downloader) templateRenderOptions() template.RenderOptions {
	opts := organizer.RenderOptionsFromMediaFormat(d.config.MediaFormatConfig, d.config.UseCreditedName)
	opts.FirstNameOrder = d.actorFirstNameOrder
	opts.ActressLanguageJa = d.config.ActorJapaneseNames
	opts.ActressDelimiter = d.config.ActressDelimiter
	opts.UnknownActressMode = d.config.UnknownActressMode
	return opts
}

func (d *Downloader) buildTemplateContext(movie *models.Movie, multipart *MultipartInfo) *template.Context {
	ctx := d.templateRenderOptions().NewContext(movie)
	ctx.Index = 0

	if multipart != nil {
		ctx.IsMultiPart = multipart.IsMultiPart
		ctx.PartNumber = multipart.PartNumber
		ctx.PartSuffix = multipart.PartSuffix
	}
	return ctx
}

func (d *Downloader) generateActressFilename(movie *models.Movie, actressName string, templateStr string) string {
	if templateStr == "" {
		return ""
	}

	ctx := d.templateRenderOptions().NewContext(movie)
	ctx.ActressName = actressName

	engine := d.templateEngine
	filename, err := engine.Execute(templateStr, ctx)
	if err != nil {
		name := template.SanitizeFilename(actressName)
		return fmt.Sprintf("%s.jpg", name)
	}

	return template.SanitizeFilename(filename)
}

// Download is the single-method seam that downloads all enabled media types.
func (d *Downloader) Download(ctx context.Context, cmd DownloadCmd) (*DownloadOutcome, error) {
	extrafanartEnabled := d.config.DownloadExtrafanart
	if cmd.DownloadExtrafanart != nil {
		extrafanartEnabled = *cmd.DownloadExtrafanart
	}

	results, err := d.downloadAllWithExtrafanart(ctx, cmd.Movie, cmd.DestDir, cmd.Multipart, extrafanartEnabled, cmd.OverwriteExistingMedia, cmd.Dedup, downloadLedger{opID: cmd.OperationID, recorder: cmd.Recorder}, downloadOwnerOptions{logicalKey: cmd.DedupLogicalKey, ownerKey: cmd.DedupOwnerKey})
	createdPaths := make([]string, 0, len(results))
	downloadedPaths := make([]string, 0, len(results))
	for _, r := range results {
		if r.Downloaded && r.LocalPath != "" {
			downloadedPaths = append(downloadedPaths, r.LocalPath)
			if !r.Replaced {
				createdPaths = append(createdPaths, r.LocalPath)
			}
		}
	}
	return &DownloadOutcome{
		Results:         results,
		DownloadedPaths: downloadedPaths,
		CreatedPaths:    createdPaths,
	}, err
}
