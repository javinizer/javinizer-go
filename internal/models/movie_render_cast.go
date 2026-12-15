package models

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// actorRenderState adapts presentation-only actors to the common credit
// renderers without putting them in Movie.Credits or an identity repository.
type actorRenderState struct {
	source     *Movie
	credits    []MovieCredit
	generation int64
}

func cloneRenderCredits(credits []MovieCredit) []MovieCredit {
	return (&Movie{Credits: credits}).Clone().Credits
}

// SetRenderCredits installs a detached, transient cast projection. Imported
// rows must carry no identity IDs or verification status. An empty projection
// intentionally renders no cast; it is distinct from having no projection.
func (m *Movie) SetRenderCredits(credits []MovieCredit) {
	m.actorRenderState = &actorRenderState{
		source:     (&Movie{ID: m.ID, ContentID: m.ContentID, Credits: m.Credits, Actresses: m.Actresses}).Clone(),
		credits:    cloneRenderCredits(credits),
		generation: m.RenderGeneration,
	}
}

// RenderingCredits returns a detached cast, discarding a stale transient NFO projection when the movie changes.
func (m *Movie) RenderingCredits() ([]MovieCredit, bool) {
	if m == nil {
		return nil, false
	}
	state := m.actorRenderState
	if state != nil && state.generation == m.RenderGeneration && state.source.ID == m.ID && state.source.ContentID == m.ContentID &&
		reflect.DeepEqual(state.source.Credits, m.Credits) &&
		reflect.DeepEqual(state.source.Actresses, m.Actresses) {
		return cloneRenderCredits(state.credits), true
	}
	return cloneRenderCredits(m.Credits), len(m.Credits) > 0
}

// OrderedRenderingCredits applies the movie's manual order before considering the output setting.
func (m *Movie) OrderedRenderingCredits(order string) ([]MovieCredit, bool) {
	credits, present := m.RenderingCredits()
	if slices.ContainsFunc(credits, func(c MovieCredit) bool { return c.ManualOrder != nil && c.RenderVisible() }) {
		slices.SortStableFunc(credits, func(a, b MovieCredit) int {
			if a.ManualOrder == nil || b.ManualOrder == nil {
				return compareMissing(a.ManualOrder == nil, b.ManualOrder == nil)
			}
			return cmp.Compare(*a.ManualOrder, *b.ManualOrder)
		})
	} else if order == "alphabetical_asc" || order == "alphabetical_desc" {
		slices.SortStableFunc(credits, func(a, b MovieCredit) int {
			return compareActresses(a.Actress, b.Actress, order)
		})
	}
	return credits, present
}

// OrderedActresses orders a copy of a legacy cast without changing its source order.
func OrderedActresses(actresses []Actress, order string) []Actress {
	result := slices.Clone(actresses)
	if order == "alphabetical_asc" || order == "alphabetical_desc" {
		slices.SortStableFunc(result, func(a, b Actress) int {
			return compareActresses(&a, &b, order)
		})
	}
	return result
}

// ActressOrderVersion guards order changes across jobs that share a movie but not result revisions.
func ActressOrderVersion(credits []MovieCredit) string {
	h := sha256.New()
	for _, c := range credits {
		if c.Suppressed {
			continue
		}
		manual := -1
		if c.ManualOrder != nil {
			manual = *c.ManualOrder
		}
		_, _ = fmt.Fprintf(h, "%d:%d:%d:%d\n", c.ID, c.ActressID, c.OrderIndex, manual)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func compareMissing(a, b bool) int {
	if a == b {
		return 0
	}
	if a {
		return 1
	}
	return -1
}

func compareActresses(a, b *Actress, order string) int {
	familyA, givenA := englishNameParts(a)
	familyB, givenB := englishNameParts(b)
	if familyA == "" || familyB == "" {
		return compareMissing(familyA == "", familyB == "")
	}
	result := cmp.Or(cmp.Compare(familyA, familyB), cmp.Compare(givenA, givenB))
	if order == "alphabetical_desc" {
		return -result
	}
	return result
}

func englishNameParts(a *Actress) (string, string) {
	if a == nil {
		return "", ""
	}
	family := strings.ToLower(strings.TrimSpace(a.LastName))
	given := strings.ToLower(strings.TrimSpace(a.FirstName))
	if family == "" {
		return given, ""
	}
	return family, given
}
