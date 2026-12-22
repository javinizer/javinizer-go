package dmm

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestExtractMP4FromSnippetEdgeCases(t *testing.T) {
	assert.Equal(t, "", extractMP4FromSnippet("no url here", `"'`))
	assert.Equal(t, "", extractMP4FromSnippet("https://example.com/no-stop-char.mp4", `"'`))
	assert.Equal(t, "", extractMP4FromSnippet(`"https://example.com/not-video.jpg"`, `"`))
	assert.Equal(t, "https://example.com/sample.mp4", extractMP4FromSnippet(`"https:\/\/example.com\/sample.mp4"`, `"`))
}
