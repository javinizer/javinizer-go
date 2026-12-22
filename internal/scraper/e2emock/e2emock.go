// Package e2emock provides a deterministic scraper module registered under the name "e2emock" for use by full-stack E2E tests.
package e2emock

import (
	"context"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

// Name is the scraper's registration identifier.
const Name = "e2emock"

// Register adds the mock scraper registration metadata to the supplied registrar (mirrors r18dev.Register / dmm.Register).
func Register(reg scraperutil.ScraperRegistrar) {
	reg.Register(scraperutil.ScraperRegistration{
		Name:        Name,
		Description: "Deterministic E2E mock scraper — never hits the network",
		Options:     nil,
		Defaults: models.ScraperSettings{
			Enabled: true,
		},
		ValidateFn: func(_ *models.ScraperSettings) error { return nil },
		Constructor: func(_ scraperutil.ScraperDeps) (models.Scraper, error) {
			return &Scraper{}, nil
		},
		Priority: 1,
	})
}

// ApplyToConfig sets the cfg.Scrapers fields required for the scraper subsystem to query only the mock scraper.
func ApplyToConfig(cfg *config.Config) {
	cfg.Scrapers.Priority = []string{Name}
}

// Scraper implements models.Scraper with deterministic behavior per movie ID.
type Scraper struct{}

// Name returns the scraper's identifier (matches Name constant).
func (s *Scraper) Name() string { return Name }

// IsEnabled reports whether the scraper is enabled.
func (s *Scraper) IsEnabled() bool { return true }

// Config returns the scraper's settings.
func (s *Scraper) Config() *models.ScraperSettings {
	return &models.ScraperSettings{Enabled: true}
}

// Close is a no-op.
func (s *Scraper) Close() error { return nil }

// GetURL returns a fake URL for the given ID — used by scraper.URLHandler callers.
func (s *Scraper) GetURL(_ context.Context, id string) (string, error) {
	return fmt.Sprintf("https://e2e.invalid/%s", id), nil
}

// Search is the main entry point.
func (s *Scraper) Search(_ context.Context, id string) (*models.ScraperResult, error) {
	id = strings.TrimSpace(id)
	upper := strings.ToUpper(id)

	switch {
	case strings.HasPrefix(upper, "GOOD-"):
		return successResult(id), nil
	case strings.HasPrefix(upper, "MULTI-"):
		return successResult(id), nil
	case strings.HasPrefix(upper, "PATH-"):
		return pathLengthResult(id), nil
	case strings.HasPrefix(upper, "NIL-"):
		return nil, nil
	case strings.HasPrefix(upper, "FAIL-"):
		return nil, fmt.Errorf("e2emock: movie %s not found — simulating a 404 from the source", id)
	case strings.HasPrefix(upper, "ALIAS-"):
		return aliasResult(id), nil
	default:
		return nil, fmt.Errorf("e2emock: unrecognized ID %q — use GOOD-* / MULTI-* / PATH-* prefix for success, FAIL-* for verbose failure, ALIAS-* for alias dedup (this guard prevents accidental green results)", id)
	}
}

func successResult(id string) *models.ScraperResult {
	return &models.ScraperResult{
		Source:     Name,
		SourceURL:  fmt.Sprintf("https://e2e.invalid/%s", id),
		Language:   "en",
		ID:         id,
		ContentID:  id,
		Title:      "E2E Movie " + id,
		Maker:      "E2E Test Studio",
		Label:      "E2E Test Label",
		Series:     "E2E Series",
		Director:   "Test Director",
		Runtime:    90,
		Actresses:  []models.ActressInfo{{FirstName: "Test", LastName: "Actor", DMMID: 1}},
		Genres:     []string{"Drama", "Test"},
		PosterURL:  fmt.Sprintf("https://e2e.invalid/poster-%s.jpg", id),
		CoverURL:   fmt.Sprintf("https://e2e.invalid/cover-%s.jpg", id),
		TrailerURL: "",
	}
}

func pathLengthResult(id string) *models.ScraperResult {
	res := successResult(id)
	res.Title = strings.Repeat("Long ", 40) + id
	res.OriginalTitle = "Path length fixture"
	return res
}

func aliasResult(id string) *models.ScraperResult {
	res := successResult(id)
	res.Title = "E2E Alias Movie " + id
	res.Actresses = []models.ActressInfo{{
		FirstName:    "Asahi",
		LastName:     "Serina",
		JapaneseName: "朝日芹奈",
		DMMID:        2,
	}}
	return res
}
