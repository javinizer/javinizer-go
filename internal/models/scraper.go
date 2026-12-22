package models

import (
	"context"
	"encoding/json"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// Rating represents rating information from scrapers
type Rating struct {
	Score float64 `json:"score"`
	Votes int     `json:"votes"`
}

// CastNameEvidence preserves source display text for explicitly requested enrichment.
type CastNameEvidence struct {
	SourceID       string
	DisplayName    string
	ManualOverride bool
}

// CastNameProvenance describes source name interpretation, not actor identity.
type CastNameProvenance struct {
	Source      string `json:"source"`
	SourceID    string `json:"source_id"`
	DisplayName string `json:"display_name"`
	State       string `json:"state"`
}

// Cast-name interpretation states never assert canonical actor identity.
const (
	CastNameUnknownOrder  = "unknown_order"
	CastNameUserCorrected = "user_corrected"
	CastNameNativeUnsplit = "native_unsplit"
	CastNameSingleName    = "single_name"
)

// ScraperResult represents the raw data returned by a scraper.
type ScraperResult struct {
	// r18DumpActorReferences is retained only at the reviewed local
	// derived_actress boundary. JSON and legacy numeric DMMID carry no authority.
	r18DumpActorReferences []string

	CastNameProvenance []CastNameProvenance `json:"cast_name_provenance,omitempty"`

	CastNameEvidence []CastNameEvidence `json:"-"`
	Source           string             `json:"source"`
	SourceURL        string             `json:"source_url"`
	Language         string             `json:"language"` // ISO 639-1 code: en, ja, zh, etc.
	ID               string             `json:"id"`
	ContentID        string             `json:"content_id"`
	Title            string             `json:"title"`
	OriginalTitle    string             `json:"original_title"` // Japanese/original language title
	Description      string             `json:"description"`
	ReleaseDate      *time.Time         `json:"release_date"`
	Runtime          int                `json:"runtime"`
	Director         string             `json:"director"`
	Maker            string             `json:"maker"`
	Label            string             `json:"label"`
	Series           string             `json:"series"`
	Rating           *Rating            `json:"rating"`
	Actresses        []ActressInfo      `json:"actresses"`
	Genres           []string           `json:"genres"`
	PosterURL        string             `json:"poster_url"`         // Portrait/box art image
	CoverURL         string             `json:"cover_url"`          // Landscape/fanart image
	ShouldCropPoster bool               `json:"should_crop_poster"` // Whether poster needs cropping from cover
	ScreenshotURL    []string           `json:"screenshot_urls"`
	TrailerURL       string             `json:"trailer_url"`
	Translations     []MovieTranslation `json:"translations,omitempty"` // Additional language translations (optional)
}

// Clone returns a deep copy of the ScraperResult, including all slice and pointer fields.
func (r *ScraperResult) Clone() *ScraperResult {
	if r == nil {
		return nil
	}
	copied := *r
	if r.r18DumpActorReferences != nil {
		copied.r18DumpActorReferences = append([]string{}, r.r18DumpActorReferences...)
	}
	if r.CastNameProvenance != nil {
		copied.CastNameProvenance = append([]CastNameProvenance{}, r.CastNameProvenance...)
	}
	if r.CastNameEvidence != nil {
		copied.CastNameEvidence = append([]CastNameEvidence{}, r.CastNameEvidence...)
	}
	if r.ReleaseDate != nil {
		t := *r.ReleaseDate
		copied.ReleaseDate = &t
	}
	if r.Rating != nil {
		rating := *r.Rating
		copied.Rating = &rating
	}
	if r.Actresses != nil {
		copied.Actresses = make([]ActressInfo, len(r.Actresses))
		copy(copied.Actresses, r.Actresses)
	}
	if r.Genres != nil {
		copied.Genres = make([]string, len(r.Genres))
		copy(copied.Genres, r.Genres)
	}
	if r.ScreenshotURL != nil {
		copied.ScreenshotURL = make([]string, len(r.ScreenshotURL))
		copy(copied.ScreenshotURL, r.ScreenshotURL)
	}
	if r.Translations != nil {
		copied.Translations = make([]MovieTranslation, len(r.Translations))
		copy(copied.Translations, r.Translations)
	}
	return &copied
}

// SetR18DumpActorReferences retains exact server-observed derived_actress keys.
func (r *ScraperResult) SetR18DumpActorReferences(ids []string) {
	if ids == nil {
		r.r18DumpActorReferences = nil
		return
	}
	r.r18DumpActorReferences = append([]string{}, ids[:min(len(ids), 65)]...)
}

// R18DumpActorReferences returns owned exact keys, or nil without source authority.
func (r *ScraperResult) R18DumpActorReferences() []string {
	if r == nil || r.r18DumpActorReferences == nil {
		return nil
	}
	return append([]string{}, r.r18DumpActorReferences...)
}

// UnmarshalJSON never grants or preserves transient source-reference authority, including when a previously trusted result is reused as the decode target.
func (r *ScraperResult) UnmarshalJSON(data []byte) error {
	r.r18DumpActorReferences = nil
	type publicResult ScraperResult
	decoded := publicResult(*r)
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = ScraperResult(decoded)
	return nil
}

// NormalizeMediaURLs applies post-scrape media URL normalization hooks.
func (r *ScraperResult) NormalizeMediaURLs() {
	if r == nil {
		return
	}

	r.CoverURL = normalizeDMMPosterURL(r.CoverURL)
}

func normalizeDMMPosterURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return raw
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}

	host := strings.ToLower(parsed.Hostname())
	if host != "pics.dmm.co.jp" &&
		host != "awsimgsrc.dmm.co.jp" &&
		host != "awsimgsrc.dmm.com" {
		return raw
	}

	base := strings.ToLower(path.Base(parsed.Path))
	if !strings.HasSuffix(base, "ps.jpg") {
		return raw
	}

	parsed.Path = replacePathSuffixIgnoreCase(parsed.Path, "ps.jpg", "pl.jpg")
	parsed.RawPath = ""

	return parsed.String()
}

func replacePathSuffixIgnoreCase(v, suffix, replacement string) string {
	lower := strings.ToLower(v)
	if !strings.HasSuffix(lower, suffix) {
		return v
	}
	return v[:len(v)-len(suffix)] + replacement
}

// ActressInfo represents actress information from a scraper
type ActressInfo struct {
	DMMID        int    `json:"dmm_id"` // DMM actress ID for unique identification
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	JapaneseName string `json:"japanese_name"`
	ThumbURL     string `json:"thumb_url"`
}

// FullName returns the actress's full name
func (a *ActressInfo) FullName() string {
	return formatActressNameSimple(a.LastName, a.FirstName, a.JapaneseName)
}

// ScraperConfigResolverInterface provides scraper registry lookups without importing scraperutil.
type ScraperConfigResolverInterface interface {
	IsRegistered(name string) bool
	GetAllDefaults() map[string]ScraperSettings
	GetValidateFn(name string) func(*ScraperSettings) error
}

// Scraper defines the core interface that all scrapers must implement.
type Scraper interface {
	Name() string

	Search(ctx context.Context, id string) (*ScraperResult, error)

	GetURL(ctx context.Context, id string) (string, error)

	IsEnabled() bool

	Config() *ScraperSettings

	Close() error
}

// ImageOnlyScraper is an optional interface for scrapers that contribute only artwork (cover/poster) and no metadata.
type ImageOnlyScraper interface {
	ImageOnly() bool
}

// URLHandler is an optional interface for scrapers that support URL-based scraping.
type URLHandler interface {
	CanHandleURL(url string) bool

	ExtractIDFromURL(url string) (string, error)

	ScrapeURL(ctx context.Context, url string) (*ScraperResult, error)
}

// DownloadProxyResolver is an optional interface for scrapers that can resolve download proxy configuration for media downloads from scraper-specific CDN hosts.
type DownloadProxyResolver interface {
	ResolveDownloadProxyForHost(host string) (downloadOverride *ProxyConfig, scraperProxy *ProxyConfig, handled bool)
}

// ScraperQueryResolver is an optional hook for scrapers to declare and normalize identifier formats they can handle (e.g., non-standard filename IDs).
type ScraperQueryResolver interface {
	ResolveSearchQuery(input string) (string, bool)
}

// ContentIDResolver is an optional interface for scrapers that can resolve a JAV ID to its DMM content-ID format (e.g., "ipx-123" -> "118BDP-00118").
type ContentIDResolver interface {
	ResolveContentID(id string) (string, error)
}

// ContentIDResolverCtx is the context-aware variant of ContentIDResolver.
type ContentIDResolverCtx interface {
	ResolveContentIDCtx(ctx context.Context, id string) (string, error)
}

// HTMLParser is an optional interface for scrapers that can parse a pre-fetched HTML document into a ScraperResult.
type HTMLParser interface {
	ParseHTML(doc *goquery.Document, sourceURL string) (*ScraperResult, error)
}

// ResolveSearchQueryForScraper resolves an input query using a scraper's optional ScraperQueryResolver hook.
func ResolveSearchQueryForScraper(scraper Scraper, input string) (string, bool) {
	resolver, ok := scraper.(ScraperQueryResolver)
	if !ok {
		return "", false
	}

	query, matched := resolver.ResolveSearchQuery(input)
	query = strings.TrimSpace(query)
	if !matched || query == "" {
		return "", false
	}

	return query, true
}

// ScraperOption represents a configurable option for a scraper
type ScraperOption struct {
	Key         string          `json:"key" example:"scrape_actress"`
	Label       string          `json:"label" example:"Scrape Actress Information"`
	Description string          `json:"description" example:"Enable detailed actress data scraping from DMM (may be slower)"`
	Type        string          `json:"type" example:"boolean"`
	Default     any             `json:"default,omitempty"`
	Min         *int            `json:"min,omitempty" example:"5"`
	Max         *int            `json:"max,omitempty" example:"120"`
	Unit        string          `json:"unit,omitempty" example:"seconds"`
	Choices     []ScraperChoice `json:"choices,omitempty"`
}

// ScraperChoice represents a choice for a select-type scraper option
type ScraperChoice struct {
	Value string `json:"value" example:"en"`
	Label string `json:"label" example:"English"`
}
