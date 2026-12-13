package profile

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
)

// Profile defines a named set of directory, plan, scraper, and config overrides.
type Profile struct {
	ID               string           `json:"id" yaml:"-"`
	Slug             string           `json:"slug" yaml:"slug"`
	Name             string           `json:"name" yaml:"name"`
	Description      string           `json:"description" yaml:"description,omitempty"`
	SourceDir        string           `json:"source_dir" yaml:"source_dir,omitempty"`
	DestinationDir   string           `json:"destination_dir" yaml:"destination_dir,omitempty"`
	DefaultApplyPlan *applyplan.Plan  `json:"default_apply_plan,omitempty" yaml:"default_apply_plan,omitempty"`
	SelectedScrapers []string         `json:"selected_scrapers" yaml:"selected_scrapers,omitempty"`
	Overrides        ProfileOverrides `json:"overrides" yaml:"overrides,omitempty"`
	Version          uint64           `json:"version" yaml:"-"`
	CreatedAt        time.Time        `json:"created_at" yaml:"-"`
	UpdatedAt        time.Time        `json:"updated_at" yaml:"-"`
}

// ResolveSelectedScrapers returns a copy of the requested scraper list. A nil
// request inherits the profile selection; an empty list clears it.
func (p *Profile) ResolveSelectedScrapers(requested []string) []string {
	if requested == nil && p != nil {
		requested = p.SelectedScrapers
	}
	return slices.Clone(requested)
}

// NormalizeSlug converts input into a URL-safe lowercase slug.
func NormalizeSlug(input string) string {
	lower := strings.ToLower(strings.TrimSpace(input))
	if lower == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(lower))
	lastHyphen := true
	for _, r := range lower {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			lastHyphen = false
			continue
		}
		if !lastHyphen {
			b.WriteByte('-')
			lastHyphen = true
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" || slug == "default" {
		return ""
	}
	return slug
}

// Validate checks that a profile has a valid name and slug.
func Validate(p *Profile) error {
	if p == nil {
		return fmt.Errorf("profile is required")
	}
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("profile name is required")
	}
	if strings.TrimSpace(p.Slug) == "" {
		return fmt.Errorf("profile slug is required")
	}
	if strings.EqualFold(strings.TrimSpace(p.Slug), "default") {
		return fmt.Errorf("profile slug %q is reserved", "default")
	}
	if NormalizeSlug(p.Slug) != p.Slug {
		return fmt.Errorf("profile slug %q must be lowercase alphanumeric and hyphens only", p.Slug)
	}
	if p.DefaultApplyPlan != nil {
		if _, err := applyplan.Normalize(p.DefaultApplyPlan); err != nil {
			return fmt.Errorf("invalid default apply plan: %w", err)
		}
	}
	if p.Overrides.Scrapers != nil {
		for name, ov := range p.Overrides.Scrapers.Overrides {
			if ov == nil {
				continue
			}
			for key := range ov.Extra {
				if isForbiddenScraperExtraKey(key) {
					return fmt.Errorf("scrapers.overrides.%s.extra cannot set %q", name, key)
				}
			}
		}
	}
	return nil
}
