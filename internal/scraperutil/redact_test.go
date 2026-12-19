package scraperutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRedactSourceURL(t *testing.T) {
	assert.Equal(t, "://bad", RedactSourceURL("://bad"))
	assert.Equal(t, "https://example.com/search?id=ABC-123&keyword=test", RedactSourceURL("https://user:pass@example.com/search?id=ABC-123&keyword=test&token=sec&code=123&X-Amz-Signature=sig#frag"))
	assert.Equal(t, "https://example.com/video", RedactSourceURL("https://example.com/video?sid=abc&jwt=xyz"))
}
