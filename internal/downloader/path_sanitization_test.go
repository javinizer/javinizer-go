package downloader

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
)

func TestGenerateActressFilename_SanitizesTraversalAndInvalidChars(t *testing.T) {
	cfg := &Config{
		MediaFormatConfig: organizer.MediaFormatConfig{
			ActressFormat: "<ACTORNAME>.jpg",
		},
	}
	d := NewDownloader(nil, nil, cfg, nil)
	movie := &models.Movie{ID: "IPX-123"}

	cases := []struct {
		name        string
		actressName string
		want        string
	}{
		{
			name:        "unix path traversal",
			actressName: "../../etc/passwd",
			want:        "-..-etc-passwd.jpg",
		},
		{
			name:        "windows invalid chars",
			actressName: `A:B*C?D"E<F>G|H\I`,
			want:        "A -BCD'E(F)G-H-I.jpg",
		},
		{
			name:        "windows reserved device name",
			actressName: "CON",
			want:        "_CON.jpg",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := d.generateActressFilename(movie, tc.actressName, "<ACTORNAME>.jpg")
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "/")
			assert.NotContains(t, got, "\\")
			assert.NotContains(t, got, "../")
			assert.Equal(t, filepath.Base(got), got)
		})
	}
}

func TestResolveTrailerPath_SanitizesQueryStringsAndInvalidExts(t *testing.T) {
	resolver := NewMediaPathResolver(organizer.MediaFormatConfig{
		TrailerFormat: "<ID>-trailer",
	}, template.NewEngine())
	ctx := &template.Context{ID: "IPX-123"}

	cases := []struct {
		name       string
		trailerURL string
		want       string
	}{
		{
			name:       "signed query string stripped",
			trailerURL: "https://cdn.example.com/videos/ipx123.mp4?Expires=1700000000&Signature=abc/def:ghi",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "webm with query and fragment",
			trailerURL: "https://cdn.example.com/videos/ipx123.webm?token=123#t=5",
			want:       filepath.Join("/out", "IPX-123-trailer.webm"),
		},
		{
			name:       "extension with invalid chars falls back to mp4",
			trailerURL: "https://cdn.example.com/videos/ipx123.mp4:evil",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "overly long extension falls back to mp4",
			trailerURL: "https://cdn.example.com/videos/ipx123.verylongextension",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "no extension falls back to mp4",
			trailerURL: "https://cdn.example.com/videos/stream?id=42",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
		{
			name:       "malformed url falls back to mp4",
			trailerURL: "://bad-url",
			want:       filepath.Join("/out", "IPX-123-trailer.mp4"),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{ID: "IPX-123", TrailerURL: tc.trailerURL}
			got := resolver.ResolveTrailerPath(movie, true, ctx, "/out")
			require.Equal(t, tc.want, got)
			assert.NotContains(t, got, "?")
			assert.NotContains(t, got, ":")
		})
	}
}
