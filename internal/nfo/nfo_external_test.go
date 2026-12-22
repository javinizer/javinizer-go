package nfo_test

import (
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Legacy/imported movies can contain a name-only cast entry alongside the
// same performer with a provider ID. Default generation must not duplicate
// that actor or discard a different actor following the duplicate.
func TestDefaultNFORoundtripMixedCastIdentity(t *testing.T) {
	for _, tc := range []struct {
		name              string
		firstID, secondID int
	}{
		{"name only before provider identity", 0, 101},
		{"provider identity before name only", 101, 0},
		{"different provider identities with the same name", 101, 202},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{
				ID: "TEST-001", ContentID: "test00001", Title: "Fixture & title",
				Actresses: []models.Actress{
					{DMMID: tc.firstID, FirstName: "Alice", LastName: "Example", ThumbURL: "https://example.test/first.jpg"},
					{DMMID: tc.secondID, FirstName: "ALICE", LastName: "EXAMPLE", ThumbURL: "https://example.test/duplicate.jpg"},
					{DMMID: 303, FirstName: "Betty", LastName: "Example", ThumbURL: "https://example.test/distinct.jpg"},
				},
			}
			before := *movie
			before.Actresses = append([]models.Actress(nil), movie.Actresses...)
			root := t.TempDir()
			nameCfg := nfo.NFONameConfigFromAppConfig(nil)
			require.Equal(t, nfo.NFONameConfig{}, nameCfg)
			generator := nfo.NewGenerator(afero.NewOsFs(), nil)
			var firstXML []byte
			for attempt := 0; attempt < 2; attempt++ {
				path, err := generator.ResolveAndGenerate(context.Background(), movie, root, nameCfg, "", []string{"retained tag"})
				require.NoError(t, err)
				require.Equal(t, filepath.ToSlash(filepath.Join(root, "TEST-001.nfo")), path)
				data, err := os.ReadFile(filepath.FromSlash(path))
				require.NoError(t, err)
				var decoded nfo.Movie
				require.NoError(t, xml.Unmarshal(data, &decoded))
				require.Equal(t, "movie", decoded.XMLName.Local)
				require.Equal(t, movie.ID, decoded.ID)
				require.Equal(t, movie.Title, decoded.Title)
				require.Equal(t, []string{"retained tag"}, decoded.Tags)
				require.Len(t, decoded.Actors, 2)
				require.Equal(t, "Alice Example", decoded.Actors[0].Name)
				require.Equal(t, "https://example.test/first.jpg", decoded.Actors[0].Thumb)
				require.Equal(t, 0, decoded.Actors[0].Order)
				require.Equal(t, "Betty Example", decoded.Actors[1].Name)
				require.Equal(t, "https://example.test/distinct.jpg", decoded.Actors[1].Thumb)
				require.Equal(t, 1, decoded.Actors[1].Order)
				require.Equal(t, before, *movie, "generation must not rewrite caller-owned cast metadata")
				if attempt == 0 {
					firstXML = data
				} else {
					require.Equal(t, firstXML, data, "reusing the generator must produce the same cast and XML")
				}
			}
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Len(t, entries, 1, "only the requested sidecar should remain after repeated generation")
			require.Equal(t, "TEST-001.nfo", entries[0].Name())
		})
	}
}

func TestParseNFO_BoundedXMLDocument(t *testing.T) {
	const limit = 1 << 20 // The public parser contract limits input to 1 MiB.
	const document = `<movie><id>IPX-535</id><title>Bounded title</title><runtime>90</runtime></movie>`
	for _, tt := range []struct {
		name    string
		padding int
		wantErr bool
	}{
		{"document ends below limit", limit - len(document) - 1, false},
		{"document ends at limit", limit - len(document), false},
		{"document starts beyond limit", limit, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			const path = "padded.nfo"
			// Leading XML whitespace is valid. In the oversized case the bounded
			// reader reaches EOF before the root, although the actual file is a
			// complete document. An empty file would not test this size boundary.
			content := strings.Repeat(" ", tt.padding) + document
			require.NoError(t, afero.WriteFile(fs, path, []byte(content), 0600))
			result, err := nfo.ParseNFO(fs, path)
			if tt.wantErr {
				require.EqualError(t, err, "NFO file exceeds maximum size of 1048576 bytes")
				assert.Nil(t, result, "do not return partial metadata for a truncated document")
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)
			require.NotNil(t, result.Movie)
			assert.Empty(t, result.Warnings)
			assert.Equal(t, "IPX-535", result.Movie.ID)
			assert.Equal(t, "Bounded title", result.Movie.Title)
			assert.Equal(t, 90, result.Movie.Runtime)
		})
	}
}

func TestParseNFODateFailureAndFallbackContract(t *testing.T) {
	for _, value := range []string{
		"2024-02-29T12:34:60.1Z", "2024-13-29T12:34:56.1Z",
		"2024-02-30T12:34:56.1Z", "2024-02-29T12:34:56.1+25:00",
		"2024-02-29T12:34:56.Z", "2024-02-29T12:34:56.1Z trailing",
	} {
		t.Run(value, func(t *testing.T) {
			result := parseDateContractNFO(t, value, "1999-01-01", 2001)
			require.Nil(t, result.Movie.ReleaseDate, "invalid preferred releasedate must not silently use premiered")
			require.Equal(t, 2001, result.Movie.ReleaseYear)
			require.Equal(t, []string{fmt.Sprintf("failed to parse date %q: unable to parse date %q with known formats", value, value)}, result.Warnings)
		})
	}
	for _, value := range []string{"2024-02-29", "2024/02/29", "29-02-2024", "02/29/2024"} {
		t.Run(value, func(t *testing.T) {
			result := parseDateContractNFO(t, "", value, 2001)
			require.Empty(t, result.Warnings)
			require.NotNil(t, result.Movie.ReleaseDate)
			require.True(t, time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).Equal(*result.Movie.ReleaseDate))
			require.Equal(t, 2001, result.Movie.ReleaseYear, "explicit year remains authoritative")
		})
	}
}

func parseDateContractNFO(t *testing.T, releasedate, premiered string, year int) *nfo.ParseResult {
	t.Helper()
	fs := afero.NewMemMapFs()
	data, err := xml.Marshal(nfo.Movie{Title: "Date contract", ID: "IPX-535", ReleaseDate: releasedate, Premiered: premiered, Year: year})
	require.NoError(t, err)
	require.NoError(t, afero.WriteFile(fs, "/fixture.nfo", data, 0600))
	result, err := nfo.ParseNFO(fs, "/fixture.nfo")
	require.NoError(t, err)
	require.Equal(t, "/fixture.nfo", result.Source)
	require.Equal(t, "Date contract", result.NFOTitle)
	return result
}
