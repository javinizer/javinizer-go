package organizer

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExtractLanguageCode_NonMatchingPrefix(t *testing.T) {
	sh := &subtitleHandler{}
	assert.Equal(t, "", sh.extractLanguageCode("other.srt", "IPX-123"))
	assert.Equal(t, "", sh.extractLanguageCode("abc.srt", "IPX-123"))
}
