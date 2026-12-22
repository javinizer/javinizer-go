package template

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEngine_SecurityAndValidation(t *testing.T) {
	e := NewEngine()
	now := time.Now()

	t.Run("context and input execution", func(t *testing.T) {
		tests := []struct {
			name    string
			tmpl    string
			ctx     *Context
			wantErr string
			maxLen  int
		}{
			{"valid context", "<TITLE>", &Context{Title: "Test Movie"}, "", 100},
			{"nil context", "<TITLE>", nil, "context cannot be nil", 0},
			{"unknown tag empty", "<UNKNOWN_TAG>", &Context{Title: "test"}, "", 0},
			{"repeated tags", strings.Repeat("<TITLE>", 200), &Context{Title: "Test"}, "", 10000},
			{"nested conditionals within limit", strings.Repeat("<IF:TITLE>", 5) + "deep" + strings.Repeat("</IF>", 5), &Context{Title: "Test", ReleaseDate: &now}, "", 100},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				got, err := e.Execute(tt.tmpl, tt.ctx)
				if tt.wantErr != "" {
					require.ErrorContains(t, err, tt.wantErr)
					return
				}
				require.NoError(t, err)
				assert.LessOrEqual(t, len(got), tt.maxLen)
			})
		}
	})

	t.Run("validate limits and structure", func(t *testing.T) {
		tests := []struct {
			name    string
			eng     *Engine
			tmpl    string
			wantErr string
		}{
			{"length exceeded", newEngineWithOptions(engineOptions{MaxTemplateBytes: 10}), strings.Repeat("A", 11), "template size"},
			{"depth exceeded", newEngineWithOptions(engineOptions{MaxConditionalDepth: 2}), strings.Repeat("<IF:TITLE>", 3) + "x" + strings.Repeat("</IF>", 3), "conditional depth"},
			{"unexpected close", e, "</IF><TITLE>", "unexpected closing"},
			{"unclosed", e, "<IF:TITLE><TITLE>", "unclosed"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				require.ErrorContains(t, tt.eng.Validate(tt.tmpl), tt.wantErr)
			})
		}
	})

	t.Run("cancellation and output limit", func(t *testing.T) {
		execCtx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := e.ExecuteWithContext(execCtx, "<TITLE>", &Context{Title: "Test"})
		require.ErrorContains(t, err, "template execution canceled")

		limited := newEngineWithOptions(engineOptions{MaxOutputBytes: 8})
		_, err = limited.Execute("<TITLE>", &Context{Title: "This output is too long"})
		require.ErrorContains(t, err, "rendered template size")
	})

	t.Run("malicious input requires SanitizeFilename", func(t *testing.T) {
		for _, raw := range []string{"../../../etc/passwd", "file:name*with?chars"} {
			got := mustExec(t, e, "<TITLE>", &Context{Title: raw})
			assert.Equal(t, raw, got)
			sanitized := SanitizeFilename(got)
			assert.NotContains(t, sanitized, "../")
			assert.NotContains(t, sanitized, ":")
			assert.NotContains(t, sanitized, "*")
			assert.NotContains(t, sanitized, "?")
		}
	})
}
