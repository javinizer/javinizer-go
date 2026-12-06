package token

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteTokenListTable_TruncatesUTF8RunesSafely(t *testing.T) {
	var buf bytes.Buffer
	jpName := strings.Repeat("あ", 35)
	err := writeTokenListTable(&buf, []tokenListEntry{
		{
			ID:          "1234567890abcdef",
			Name:        jpName,
			TokenPrefix: "abcd",
			CreatedAt:   time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC),
		},
	})
	require.NoError(t, err)
	out := buf.String()
	assert.True(t, utf8.ValidString(out))
	assert.Contains(t, out, strings.Repeat("あ", 27)+"...")
}
