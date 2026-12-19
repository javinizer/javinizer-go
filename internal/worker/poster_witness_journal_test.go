package worker

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/javinizer/javinizer-go/internal/poster"
)

func TestClassifyWitnessFile(t *testing.T) {
	assert.Equal(t, witnessKindNone, classifyWitnessFile("poster.jpg"))
	assert.Equal(t, witnessKindNone, classifyWitnessFile("other.json"))
	assert.Equal(t, witnessKindRekey, classifyWitnessFile(poster.RekeyWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindPromote, classifyWitnessFile(poster.PromoteWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindCrop, classifyWitnessFile(poster.CropWitnessPrefix+"a.json"))
	assert.Equal(t, witnessKindEvict, classifyWitnessFile(poster.EvictWitnessPrefix+"a.json"))
}
