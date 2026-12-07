package nfo

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/spf13/afero"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/fsutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/mediainfo"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/template"
)

const defaultNFOFileName = "metadata"

var nfoTempSeq atomic.Uint64

// Generator creates and merges NFO files for movie metadata.
type Generator struct {
	fs               afero.Fs
	templateEngine   template.EngineInterface
	config           *Config
	encodeFunc       func(io.Writer, *Movie) error
	mediaInfoAnalyze func(ctx context.Context, path string) (*mediainfo.VideoInfo, error)
}

// NewGenerator returns an NFO generator that writes to fs using the given config.
func NewGenerator(fs afero.Fs, cfg *Config) *Generator {
	if cfg == nil {
		cfg = defaultConfig()
	}

	cfgCopy := *cfg

	if cfgCopy.UnknownActressText == "" {
		cfgCopy.UnknownActressText = "Unknown"
	}
	if cfgCopy.UnknownActressMode == "" {
		cfgCopy.UnknownActressMode = models.UnknownActressModeSkip
	}
	if cfgCopy.FilenameTemplate == "" {
		cfgCopy.FilenameTemplate = "<ID>.nfo"
	}

	engine := cfgCopy.TemplateEngine
	if engine == nil {
		engine = template.NewEngine()
	}

	return &Generator{
		fs:               fs,
		templateEngine:   engine,
		config:           &cfgCopy,
		encodeFunc:       writeNFOXML,
		mediaInfoAnalyze: mediainfo.Analyze,
	}
}

func defaultConfig() *Config {
	return &Config{
		FirstNameOrder:       true,
		UnknownActressText:   "Unknown",
		UnknownActressMode:   models.UnknownActressModeSkip,
		FilenameTemplate:     "<ID>.nfo",
		IncludeFanart:        true,
		IncludeActressImages: true,
		IncludeTrailer:       true,
		RatingSource:         "themoviedb",
	}
}

// GeneratorInterface describes NFO generation and existing-NFO merge operations.
type GeneratorInterface interface {
	Generate(ctx context.Context, movie *models.Movie, outputPath string, partSuffix string, videoFilePath string, tags []string) error
	GenerateAtPath(ctx context.Context, movie *models.Movie, nfoPath string, videoFilePath string, tags []string) error
	ResolveAndGenerate(ctx context.Context, movie *models.Movie, destDir string, nameCfg NFONameConfig, videoFilePath string, tags []string) (nfoPath string, err error)
	MergeWithExistingNFO(movie *models.Movie, opts MergeWithExistingOptions) MergeWithExistingResult
}

var _ GeneratorInterface = (*Generator)(nil)

// Generate creates an NFO file from a Movie model.
func (g *Generator) Generate(ctx context.Context, movie *models.Movie, outputPath string, partSuffix string, videoFilePath string, tags []string) error {
	isMultiPart := partSuffix != ""
	nameCfg := g.config.ToNFONameConfig(isMultiPart, partSuffix, 0)
	tmplCtx := newNFOFilenameContext(movie, nameCfg)
	filename, err := g.templateEngine.Execute(g.config.FilenameTemplate, tmplCtx)
	if err != nil {
		return fmt.Errorf("failed to generate NFO filename: %w", err)
	}

	fullPath := filepath.Join(outputPath, finalizeNFOFilename(filename, movie.ID, nameCfg))
	contentPartSuffix := ""
	if g.config.PerFile && isMultiPart {
		contentPartSuffix = partSuffix
	}
	nfo, err := g.movieToNFO(ctx, movie, videoFilePath, contentPartSuffix, 0, isMultiPart, tags)
	if err != nil {
		return err
	}
	return g.WriteNFO(nfo, fullPath)
}

// GenerateAtPath creates an NFO file at the specified path without computing the filename.
func (g *Generator) GenerateAtPath(ctx context.Context, movie *models.Movie, nfoPath string, videoFilePath string, tags []string) error {
	return g.generateAtPath(ctx, movie, nfoPath, videoFilePath, "", 0, false, tags)
}

func (g *Generator) generateAtPath(ctx context.Context, movie *models.Movie, nfoPath string, videoFilePath, partSuffix string, partNumber int, isMultiPart bool, tags []string) error {
	nfo, err := g.movieToNFO(ctx, movie, videoFilePath, partSuffix, partNumber, isMultiPart, tags)
	if err != nil {
		return err
	}
	return g.WriteNFO(nfo, nfoPath)
}

// ResolveAndGenerate validates the template, resolves the NFO path, and writes the NFO file.
func (g *Generator) ResolveAndGenerate(ctx context.Context, movie *models.Movie, destDir string, nameCfg NFONameConfig, videoFilePath string, tags []string) (string, error) {
	tmplCtx := newNFOFilenameContext(movie, nameCfg)
	if _, tmplErr := g.templateEngine.Execute(nameCfg.FilenameTemplate, tmplCtx); tmplErr != nil {
		return "", nil //nolint:nilerr // intentional: broken templates skip NFO generation, not an error
	}

	nfoFilename := ResolveNFOFilename(g.templateEngine, movie, nameCfg)
	nfoPath := filepath.ToSlash(filepath.Join(destDir, nfoFilename))

	contentPartSuffix := nameCfg.PartSuffix
	contentPartNumber := nameCfg.PartNumber
	if !nameCfg.PerFile || !nameCfg.IsMultiPart {
		contentPartSuffix = ""
		contentPartNumber = 0
	}
	if genErr := g.generateAtPath(ctx, movie, nfoPath, videoFilePath, contentPartSuffix, contentPartNumber, nameCfg.IsMultiPart, tags); genErr != nil {
		return "", genErr
	}
	return nfoPath, nil
}

func (g *Generator) movieToNFO(ctx context.Context, movie *models.Movie, videoFilePath, partSuffix string, partNumber int, isMultiPart bool, tags []string) (*Movie, error) {
	input, err := g.transformMovieForNFO(ctx, movie, videoFilePath, partSuffix, partNumber, isMultiPart, tags)
	if err != nil {
		return nil, err
	}
	return g.buildNFO(input), nil
}

// WriteNFO encodes the NFO struct to the given path, creating parent directories as needed.
func (g *Generator) WriteNFO(nfo *Movie, path string) error {
	dir := filepath.Dir(path)
	if err := g.fs.MkdirAll(dir, config.DirPerm); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	var buf bytes.Buffer
	if err := g.encodeFunc(&buf, nfo); err != nil {
		return err
	}
	output := unescapeQuotesInText(buf.String())

	tmpPath := filepath.Join(dir, fmt.Sprintf(".javinizer-nfo.%d.%d.tmp", os.Getpid(), nfoTempSeq.Add(1)))
	file, err := g.fs.OpenFile(tmpPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, config.FilePerm)
	if err != nil {
		return fmt.Errorf("failed to create NFO file: %w", err)
	}
	fsutil.SetHiddenAttribute(g.fs, tmpPath)

	if _, err := file.WriteString(output); err != nil {
		_ = file.Close()
		_ = g.fs.Remove(tmpPath)
		return fmt.Errorf("failed to write NFO file: %w", err)
	}

	if err := file.Close(); err != nil {
		_ = g.fs.Remove(tmpPath)
		return fmt.Errorf("failed to close NFO file: %w", err)
	}

	if err := g.fs.Rename(tmpPath, path); err != nil {
		_ = g.fs.Remove(tmpPath)
		return fmt.Errorf("failed to replace NFO file: %w", err)
	}
	fsutil.ClearHiddenForDestination(g.fs, path)

	return nil
}

func writeNFOXML(w io.Writer, nfo *Movie) error {
	if _, err := w.Write([]byte(xml.Header)); err != nil {
		return fmt.Errorf("failed to write XML header: %w", err)
	}
	encoder := xml.NewEncoder(w)
	encoder.Indent("", "  ")
	if err := encoder.Encode(nfo); err != nil {
		return fmt.Errorf("failed to encode NFO: %w", err)
	}
	if _, err := w.Write([]byte("\n")); err != nil {
		return fmt.Errorf("failed to write final newline: %w", err)
	}
	return nil
}

func unescapeQuotesInText(s string) string {
	const (
		stText = iota
		stTag
	)
	const (
		encQuote = "&#34;"
		encApos  = "&#39;"
	)
	state := stText
	var quote byte
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		switch state {
		case stText:
			if c == '<' {
				b.WriteByte(c)
				state = stTag
				quote = 0
				i++
			} else if c == '&' && i+len(encQuote) <= len(s) && s[i:i+len(encQuote)] == encQuote {
				b.WriteByte('"')
				i += len(encQuote)
			} else if c == '&' && i+len(encApos) <= len(s) && s[i:i+len(encApos)] == encApos {
				b.WriteByte('\'')
				i += len(encApos)
			} else {
				b.WriteByte(c)
				i++
			}
		case stTag:
			if quote != 0 {
				b.WriteByte(c)
				if c == quote {
					quote = 0
				}
				i++
			} else if c == '"' || c == '\'' {
				quote = c
				b.WriteByte(c)
				i++
			} else if c == '>' {
				b.WriteByte(c)
				state = stText
				i++
			} else {
				b.WriteByte(c)
				i++
			}
		}
	}
	return b.String()
}

func (g *Generator) analyzeVideo(ctx context.Context, videoFilePath string) (*mediainfo.VideoInfo, *fileInfo) {
	if !g.config.IncludeStreamDetails || videoFilePath == "" {
		return nil, nil
	}
	select {
	case <-ctx.Done():
		return nil, nil
	default:
	}

	info, err := g.mediaInfoAnalyze(ctx, videoFilePath)
	if err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logging.Warnf("failed to extract stream details for %q: %v", filepath.Base(videoFilePath), err)
		}
		return nil, nil
	}
	details := videoInfoToStreamDetails(info)
	if details == nil {
		return info, nil
	}
	return info, &fileInfo{StreamDetails: details}
}

func videoInfoToStreamDetails(info *mediainfo.VideoInfo) *streamDetails {
	if info == nil {
		return nil
	}
	details := &streamDetails{}

	if info.Width > 0 && info.Height > 0 {
		vs := videoStream{
			Codec:  info.VideoCodec,
			Aspect: info.AspectRatio,
			Width:  info.Width,
			Height: info.Height,
		}
		if info.Duration > 0 {
			vs.DurationInSeconds = int(info.Duration)
		}
		details.Video = []videoStream{vs}
	}

	if info.AudioCodec != "" {
		details.Audio = []audioStream{{
			Codec:    info.AudioCodec,
			Channels: info.AudioChannels,
		}}
	}

	if len(details.Video) == 0 && len(details.Audio) == 0 {
		return nil
	}
	return details
}

func newNFOFilenameContext(movie *models.Movie, cfg NFONameConfig) *template.Context {
	return cfg.TemplateRenderOptions().NewContext(movie)
}

func fallbackNFOStem(movieID string) string {
	sanitized := template.SanitizeFilename(movieID)
	if sanitized == "" {
		return defaultNFOFileName
	}
	return sanitized
}

func finalizeNFOFilename(raw string, movieID string, cfg NFONameConfig) string {
	filename := template.SanitizeFilename(raw)
	if filename == "" {
		filename = fallbackNFOStem(movieID)
	}

	if strings.HasSuffix(strings.ToLower(filename), ".nfo") {
		filename = filename[:len(filename)-4]
	} else if strings.EqualFold(filename, "nfo") {
		filename = ""
	}

	if filename == "" {
		filename = fallbackNFOStem(movieID)
	}

	if cfg.PartSuffix != "" && cfg.PerFile {
		filename += cfg.PartSuffix
	}
	return filename + ".nfo"
}

// ResolveNFOFilename computes the NFO filename for a movie without writing the file.
func ResolveNFOFilename(engine template.EngineInterface, movie *models.Movie, cfg NFONameConfig) string {
	if engine == nil {
		engine = template.NewEngine()
	}
	tmplCtx := newNFOFilenameContext(movie, cfg)
	filename, err := engine.Execute(cfg.FilenameTemplate, tmplCtx)
	if err != nil {
		return fallbackNFOStem(movie.ID) + ".nfo"
	}
	return finalizeNFOFilename(filename, movie.ID, cfg)
}
