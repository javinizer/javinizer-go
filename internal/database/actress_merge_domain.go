package database

import (
	"errors"
	"fmt"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

// Errors returned for invalid actress merge input.
var (
	ErrActressMergeInvalidField    = errors.New("invalid merge field")
	ErrActressMergeInvalidDecision = errors.New("invalid merge resolution")
)

func mergeFieldDecision(decision string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(decision)) {
	case "", "target":
		return "target", nil
	case colSource:
		return colSource, nil
	default:
		return "", fmt.Errorf("%w: %s", ErrActressMergeInvalidDecision, decision)
	}
}

func normalizeMergeResolutions(resolutions map[string]string) (map[string]string, error) {
	normalized := make(map[string]string)
	allowed := map[string]bool{
		colDMMID:        true,
		colFirstName:    true,
		colLastName:     true,
		colJapaneseName: true,
		"thumb_url":     true,
	}

	for field, decision := range resolutions {
		field = strings.ToLower(strings.TrimSpace(field))
		if !allowed[field] {
			return nil, fmt.Errorf("%w: %s", ErrActressMergeInvalidField, field)
		}
		normalizedDecision, err := mergeFieldDecision(decision)
		if err != nil {
			return nil, err
		}
		if previous, exists := normalized[field]; exists && previous != normalizedDecision {
			return nil, fmt.Errorf("%w: contradictory decisions for field %s", ErrActressMergeInvalidDecision, field)
		}
		normalized[field] = normalizedDecision
	}

	return normalized, nil
}

// NormalizeActressMergeResolutions returns validated canonical field decisions.
func NormalizeActressMergeResolutions(resolutions map[string]string) (map[string]string, error) {
	return normalizeMergeResolutions(resolutions)
}

func nonEmptyString(v string) bool {
	return strings.TrimSpace(v) != ""
}

func buildActressMergeConflicts(target, source *models.Actress) []ActressMergeConflict {
	conflicts := make([]ActressMergeConflict, 0)
	if target.DMMID > 0 && source.DMMID > 0 && target.DMMID != source.DMMID {
		conflicts = append(conflicts, ActressMergeConflict{
			Field:             colDMMID,
			TargetValue:       target.DMMID,
			SourceValue:       source.DMMID,
			DefaultResolution: "target",
		})
	}
	for _, pair := range []struct{ field, tv, sv string }{
		{colFirstName, target.FirstName, source.FirstName},
		{colLastName, target.LastName, source.LastName},
		{colJapaneseName, target.JapaneseName, source.JapaneseName},
		{colThumbURL, target.ThumbURL, source.ThumbURL},
	} {
		if nonEmptyString(pair.tv) && nonEmptyString(pair.sv) && pair.tv != pair.sv {
			conflicts = append(conflicts, ActressMergeConflict{
				Field:             pair.field,
				TargetValue:       pair.tv,
				SourceValue:       pair.sv,
				DefaultResolution: "target",
			})
		}
	}
	return conflicts
}

func defaultResolutionsFromConflicts(conflicts []ActressMergeConflict) map[string]string {
	resolutions := make(map[string]string, len(conflicts))
	for _, conflict := range conflicts {
		resolutions[conflict.Field] = "target"
	}
	return resolutions
}

func canonicalActressName(actress *models.Actress) string {
	if nonEmptyString(actress.JapaneseName) {
		return strings.TrimSpace(actress.JapaneseName)
	}
	return strings.TrimSpace(actress.FullName())
}

func splitAliasList(raw string) []string {
	parts := strings.Split(raw, "|")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		out = append(out, part)
	}
	return out
}

func collectActressAliasCandidates(actress *models.Actress) []string {
	candidates := make([]string, 0, 8)
	candidates = append(candidates, splitAliasList(actress.Aliases)...)

	if nonEmptyString(actress.JapaneseName) {
		candidates = append(candidates, strings.TrimSpace(actress.JapaneseName))
	}
	if nonEmptyString(actress.FirstName) && nonEmptyString(actress.LastName) {
		candidates = append(candidates, strings.TrimSpace(actress.LastName+" "+actress.FirstName))
		candidates = append(candidates, strings.TrimSpace(actress.FirstName+" "+actress.LastName))
	} else {
		if nonEmptyString(actress.FirstName) {
			candidates = append(candidates, strings.TrimSpace(actress.FirstName))
		}
		if nonEmptyString(actress.LastName) {
			candidates = append(candidates, strings.TrimSpace(actress.LastName))
		}
	}

	return candidates
}

func appendUniqueAliases(dst, candidates []string, seen map[string]bool, canonicalKey string) ([]string, []string) {
	added := make([]string, 0)
	for _, alias := range candidates {
		alias = strings.TrimSpace(alias)
		key := strings.ToLower(alias)
		if key == "" || key == canonicalKey || seen[key] {
			continue
		}
		seen[key] = true
		dst = append(dst, alias)
		added = append(added, alias)
	}
	return dst, added
}

func mergeAliasValues(targetAliases string, sourceCandidates []string, canonicalName string) (string, int, []string) {
	seen := make(map[string]bool)
	merged, _ := appendUniqueAliases(make([]string, 0), splitAliasList(targetAliases), seen, "")
	canonicalKey := strings.ToLower(strings.TrimSpace(canonicalName))
	merged, addedFromSource := appendUniqueAliases(merged, sourceCandidates, seen, canonicalKey)
	return strings.Join(merged, "|"), len(addedFromSource), addedFromSource
}

func sourceAliasesForUpsert(sourceCandidates []string, canonicalName string) []string {
	canonicalKey := strings.ToLower(strings.TrimSpace(canonicalName))
	upserts, _ := appendUniqueAliases(make([]string, 0, len(sourceCandidates)), sourceCandidates, make(map[string]bool), canonicalKey)
	return upserts
}

type mergeResolution uint8

const (
	mergeResolutionTarget mergeResolution = iota + 1
	mergeResolutionSource
)

type mergeDecisions struct {
	policy string
	fields map[string]mergeResolution
}

func mergeDecisionsFromNormalized(resolutions map[string]string) mergeDecisions {
	decisions := mergeDecisions{fields: make(map[string]mergeResolution, len(resolutions))}
	for field, decision := range resolutions {
		if decision == colSource {
			decisions.fields[field] = mergeResolutionSource
		} else {
			decisions.fields[field] = mergeResolutionTarget
		}
	}
	return decisions
}

func (d mergeDecisions) sourceWins(field string) bool {
	return d.fields[field] == mergeResolutionSource
}

func (d mergeDecisions) targetWins(field string) bool {
	return d.fields[field] == mergeResolutionTarget || (d.fields[field] == 0 && d.policy == MergePolicyPreserveTarget)
}

func mergeActressValuesResolved(target, source *models.Actress, decisions mergeDecisions) models.Actress {
	merged := *target
	if source.Verified && !target.Verified {
		merged.Verified = true
		merged.Origin = source.Origin
	}
	merged.AmbiguityQuarantined = !merged.Verified && (target.AmbiguityQuarantined || source.AmbiguityQuarantined)

	switch {
	case decisions.sourceWins(colDMMID):
		merged.DMMID = source.DMMID
	case decisions.targetWins(colDMMID):
	case target.DMMID == 0 && source.DMMID > 0:
		merged.DMMID = source.DMMID
	}

	for _, f := range []struct {
		name   string
		dst    *string
		tv, sv string
	}{
		{colFirstName, &merged.FirstName, target.FirstName, source.FirstName},
		{colLastName, &merged.LastName, target.LastName, source.LastName},
		{colJapaneseName, &merged.JapaneseName, target.JapaneseName, source.JapaneseName},
		{colThumbURL, &merged.ThumbURL, target.ThumbURL, source.ThumbURL},
	} {
		switch {
		case decisions.sourceWins(f.name):
			*f.dst = strings.TrimSpace(f.sv)
		case decisions.targetWins(f.name):
		case !nonEmptyString(f.tv) && nonEmptyString(f.sv):
			*f.dst = strings.TrimSpace(f.sv)
		}
	}

	return merged
}
