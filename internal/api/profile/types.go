package profile

import (
	"encoding/json"
	"time"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/profile"
)

// ProfileResponse represents a profile returned by the API.
type ProfileResponse struct {
	ID                 string                   `json:"id"`
	Slug               string                   `json:"slug"`
	Name               string                   `json:"name"`
	Description        string                   `json:"description"`
	SourceDir          string                   `json:"source_dir"`
	DestinationDir     string                   `json:"destination_dir"`
	DefaultApplyPlan   *applyplan.Plan          `json:"default_apply_plan,omitempty"`
	SelectedScrapers   []string                 `json:"selected_scrapers"`
	Overrides          profile.ProfileOverrides `json:"overrides"`
	OverriddenSections []string                 `json:"overridden_sections"`
	Version            uint64                   `json:"version"`
	CreatedAt          time.Time                `json:"created_at"`
	UpdatedAt          time.Time                `json:"updated_at"`
	EffectiveConfig    *config.Config           `json:"effective_config,omitempty"`
}

// ListProfilesResponse represents a list of profiles returned by the API.
type ListProfilesResponse struct {
	Profiles []ProfileResponse `json:"profiles"`
	Total    int               `json:"total"`
}

// CreateProfileRequest represents a request to create a profile.
type CreateProfileRequest struct {
	Name             *string                   `json:"name"`
	Slug             *string                   `json:"slug"`
	Description      *string                   `json:"description"`
	SourceDir        *string                   `json:"source_dir"`
	DestinationDir   *string                   `json:"destination_dir"`
	DefaultApplyPlan *applyplan.Plan           `json:"default_apply_plan"`
	SelectedScrapers *[]string                 `json:"selected_scrapers"`
	Overrides        *profile.ProfileOverrides `json:"overrides"`
	CloneFrom        string                    `json:"clone_from"`
	present          map[string]bool           `json:"-"`
}

// UnmarshalJSON decodes CreateProfileRequest while tracking present fields.
func (r *CreateProfileRequest) UnmarshalJSON(data []byte) error {
	type alias CreateProfileRequest
	var decoded alias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = CreateProfileRequest(decoded)
	var raw map[string]json.RawMessage
	if json.Unmarshal(data, &raw) == nil {
		r.present = make(map[string]bool, len(raw))
		for k := range raw {
			r.present[k] = true
		}
	}
	return nil
}

func (r CreateProfileRequest) has(field string) bool {
	return r.present[field]
}

// UpdateProfileRequest represents a request to update a profile.
type UpdateProfileRequest struct {
	Name             string                   `json:"name"`
	Slug             string                   `json:"slug"`
	Description      string                   `json:"description"`
	SourceDir        string                   `json:"source_dir"`
	DestinationDir   string                   `json:"destination_dir"`
	DefaultApplyPlan *applyplan.Plan          `json:"default_apply_plan"`
	SelectedScrapers []string                 `json:"selected_scrapers"`
	Overrides        profile.ProfileOverrides `json:"overrides"`
}

// ImportProfileRequest represents a request to import a profile from YAML.
type ImportProfileRequest struct {
	YAML string `json:"yaml"`
}
