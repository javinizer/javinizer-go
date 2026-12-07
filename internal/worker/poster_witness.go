package worker

import (
	"strings"

	"github.com/javinizer/javinizer-go/internal/poster"
)

// Poster witness filename prefixes shared between API staging handlers and
// worker reconciliation/fences.
const (
	PromoteWitnessPrefix = poster.PromoteWitnessPrefix
	CropWitnessPrefix    = poster.CropWitnessPrefix
	RekeyWitnessPrefix   = poster.RekeyWitnessPrefix
	EvictWitnessPrefix   = poster.EvictWitnessPrefix

	rekeyWitnessPrefix   = RekeyWitnessPrefix
	promoteWitnessPrefix = PromoteWitnessPrefix
	cropWitnessPrefix    = CropWitnessPrefix
	evictWitnessPrefix   = EvictWitnessPrefix

	witnessJSONExt = ".json"
)

// PromoteWitness aliases poster.PromoteWitness.
type PromoteWitness = poster.PromoteWitness

// CropWitness aliases poster.CropWitness.
type CropWitness = poster.CropWitness

// RekeyWitness aliases poster.RekeyWitness.
type RekeyWitness = poster.RekeyWitness

// EvictWitness aliases poster.EvictWitness.
type EvictWitness = poster.EvictWitness

type (
	promoteWitness = poster.PromoteWitness
	cropWitness    = poster.CropWitness
	rekeyWitness   = poster.RekeyWitness
	evictWitness   = poster.EvictWitness
)

func markerAnchored(name string) bool {
	return strings.HasPrefix(name, ".inflight-") && poster.HexLowerHexTail(name)
}
