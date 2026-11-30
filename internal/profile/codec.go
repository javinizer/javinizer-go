package profile

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/models"
)

// EncodeModel converts a domain Profile into a database model.
func EncodeModel(p *Profile) (*models.Profile, error) {
	if p == nil {
		return nil, fmt.Errorf("profile is required")
	}

	var defaultApplyPlan *string
	if p.DefaultApplyPlan != nil {
		normalized, err := applyplan.Normalize(p.DefaultApplyPlan)
		if err != nil {
			return nil, fmt.Errorf("invalid default apply plan: %w", err)
		}
		planBytes, err := json.Marshal(normalized)
		if err != nil {
			return nil, fmt.Errorf("marshal default apply plan: %w", err)
		}
		encoded := string(planBytes)
		defaultApplyPlan = &encoded
	}

	selectedScrapers := ""
	if len(p.SelectedScrapers) > 0 {
		scrapersBytes, err := json.Marshal(p.SelectedScrapers)
		if err != nil {
			return nil, fmt.Errorf("marshal selected scrapers: %w", err)
		}
		selectedScrapers = string(scrapersBytes)
	}

	overridesBytes, err := json.Marshal(p.Overrides)
	if err != nil {
		return nil, fmt.Errorf("marshal profile overrides: %w", err)
	}

	return &models.Profile{
		ID:               p.ID,
		Slug:             p.Slug,
		Name:             p.Name,
		Description:      p.Description,
		SourceDir:        p.SourceDir,
		DestinationDir:   p.DestinationDir,
		DefaultApplyPlan: defaultApplyPlan,
		SelectedScrapers: selectedScrapers,
		Overrides:        string(overridesBytes),
		Version:          p.Version,
		CreatedAt:        p.CreatedAt,
		UpdatedAt:        p.UpdatedAt,
	}, nil
}

// DecodeModel converts a database Profile model into a domain Profile.
func DecodeModel(m *models.Profile) (*Profile, error) {
	if m == nil {
		return nil, fmt.Errorf("profile model is required")
	}

	var defaultApplyPlan *applyplan.Plan
	if m.DefaultApplyPlan != nil && strings.TrimSpace(*m.DefaultApplyPlan) != "" {
		var rawPlan applyplan.Plan
		if err := json.Unmarshal([]byte(*m.DefaultApplyPlan), &rawPlan); err != nil {
			return nil, fmt.Errorf("unmarshal default apply plan: %w", err)
		}
		normalized, err := applyplan.Normalize(&rawPlan)
		if err != nil {
			return nil, fmt.Errorf("invalid default apply plan: %w", err)
		}
		defaultApplyPlan = normalized
	}

	var selectedScrapers []string
	if raw := strings.TrimSpace(m.SelectedScrapers); raw != "" {
		if strings.HasPrefix(raw, "[") {
			if err := json.Unmarshal([]byte(raw), &selectedScrapers); err != nil {
				return nil, fmt.Errorf("unmarshal selected scrapers: %w", err)
			}
		} else {
			for _, part := range strings.Split(raw, ",") {
				if trimmed := strings.TrimSpace(part); trimmed != "" {
					selectedScrapers = append(selectedScrapers, trimmed)
				}
			}
		}
	}

	var overrides ProfileOverrides
	if raw := strings.TrimSpace(m.Overrides); raw != "" {
		if err := json.Unmarshal([]byte(raw), &overrides); err != nil {
			return nil, fmt.Errorf("unmarshal profile overrides: %w", err)
		}
	}

	return &Profile{
		ID:               m.ID,
		Slug:             m.Slug,
		Name:             m.Name,
		Description:      m.Description,
		SourceDir:        m.SourceDir,
		DestinationDir:   m.DestinationDir,
		DefaultApplyPlan: defaultApplyPlan,
		SelectedScrapers: selectedScrapers,
		Overrides:        overrides,
		Version:          m.Version,
		CreatedAt:        m.CreatedAt,
		UpdatedAt:        m.UpdatedAt,
	}, nil
}
