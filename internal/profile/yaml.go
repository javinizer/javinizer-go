package profile

import (
	"bytes"
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/javinizer/javinizer-go/internal/applyplan"
	"github.com/javinizer/javinizer-go/internal/videocollision"
)

type mergePolicyYAML struct {
	ScalarStrategy applyplan.ScalarStrategy `yaml:"scalar_strategy"`
	ArrayStrategy  applyplan.ArrayStrategy  `yaml:"array_strategy"`
	SourcePreset   applyplan.Preset         `yaml:"source_preset,omitempty"`
}

type applyPlanYAML struct {
	VideoCollisionPolicy videocollision.Policy    `yaml:"video_collision_policy,omitempty"`
	Version              int                      `yaml:"version"`
	VideoOperation       applyplan.VideoOperation `yaml:"video_operation"`
	Destination          string                   `yaml:"destination,omitempty"`
	NFOOutput            applyplan.NFOOutput      `yaml:"nfo_output"`
	MediaPolicy          applyplan.MediaPolicy    `yaml:"media_policy"`
	Merge                *mergePolicyYAML         `yaml:"merge,omitempty"`
}

type profileYAML struct {
	Slug             string            `yaml:"slug"`
	Name             string            `yaml:"name"`
	Description      string            `yaml:"description,omitempty"`
	SourceDir        string            `yaml:"source_dir,omitempty"`
	DestinationDir   string            `yaml:"destination_dir,omitempty"`
	DefaultApplyPlan *applyPlanYAML    `yaml:"default_apply_plan,omitempty"`
	SelectedScrapers []string          `yaml:"selected_scrapers,omitempty"`
	Overrides        *ProfileOverrides `yaml:"overrides,omitempty"`
}

// MarshalYAML serializes a profile to YAML.
func MarshalYAML(p *Profile) ([]byte, error) {
	if p == nil {
		return nil, fmt.Errorf("profile is required")
	}

	doc := profileYAML{
		Slug:             p.Slug,
		Name:             p.Name,
		Description:      p.Description,
		SourceDir:        p.SourceDir,
		DestinationDir:   p.DestinationDir,
		SelectedScrapers: slices.Clone(p.SelectedScrapers),
	}

	if p.DefaultApplyPlan != nil {
		plan := applyplan.Clone(p.DefaultApplyPlan)
		doc.DefaultApplyPlan = &applyPlanYAML{
			VideoCollisionPolicy: plan.VideoCollisionPolicy,
			Version:              plan.Version,
			VideoOperation:       plan.VideoOperation,
			Destination:          plan.Destination,
			NFOOutput:            plan.NFOOutput,
			MediaPolicy:          plan.MediaPolicy,
		}
		if plan.Merge != nil {
			doc.DefaultApplyPlan.Merge = &mergePolicyYAML{
				ScalarStrategy: plan.Merge.ScalarStrategy,
				ArrayStrategy:  plan.Merge.ArrayStrategy,
				SourcePreset:   plan.Merge.SourcePreset,
			}
		}
	}

	if len(OverriddenSections(p.Overrides)) > 0 {
		ov := p.Overrides
		doc.Overrides = &ov
	}

	return yaml.Marshal(&doc)
}

// UnmarshalYAML parses a profile from YAML.
func UnmarshalYAML(data []byte) (*Profile, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("profile YAML is empty")
	}

	var doc profileYAML
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("unmarshal profile YAML: %w", err)
	}

	if doc.Slug == "" && doc.Name == "" && doc.Description == "" &&
		doc.SourceDir == "" && doc.DestinationDir == "" &&
		doc.DefaultApplyPlan == nil && len(doc.SelectedScrapers) == 0 && doc.Overrides == nil {
		return nil, fmt.Errorf("profile YAML is empty")
	}

	var plan *applyplan.Plan
	if doc.DefaultApplyPlan != nil {
		raw := &applyplan.Plan{
			VideoCollisionPolicy: doc.DefaultApplyPlan.VideoCollisionPolicy,
			Version:              doc.DefaultApplyPlan.Version,
			VideoOperation:       doc.DefaultApplyPlan.VideoOperation,
			Destination:          doc.DefaultApplyPlan.Destination,
			NFOOutput:            doc.DefaultApplyPlan.NFOOutput,
			MediaPolicy:          doc.DefaultApplyPlan.MediaPolicy,
		}
		if doc.DefaultApplyPlan.Merge != nil {
			raw.Merge = &applyplan.MergePolicy{
				ScalarStrategy: doc.DefaultApplyPlan.Merge.ScalarStrategy,
				ArrayStrategy:  doc.DefaultApplyPlan.Merge.ArrayStrategy,
				SourcePreset:   doc.DefaultApplyPlan.Merge.SourcePreset,
			}
		}
		normalized, err := applyplan.Normalize(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid default apply plan: %w", err)
		}
		plan = normalized
	}

	var overrides ProfileOverrides
	if doc.Overrides != nil {
		overrides = *doc.Overrides
	}

	return &Profile{
		Slug:             doc.Slug,
		Name:             doc.Name,
		Description:      doc.Description,
		SourceDir:        doc.SourceDir,
		DestinationDir:   doc.DestinationDir,
		DefaultApplyPlan: plan,
		SelectedScrapers: doc.SelectedScrapers,
		Overrides:        overrides,
	}, nil
}
