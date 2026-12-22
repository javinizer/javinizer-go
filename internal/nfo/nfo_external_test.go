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

func TestDefaultNFORoundtripMixedCastIdentity(t *testing.T) {
	for _, tc := range []struct {
		name              string
		firstID, secondID int
	}{
		{"name only before provider", 0, 101},
		{"provider before name only", 101, 0},
		{"distinct provider IDs same name", 101, 202},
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
			before, root, nameCfg := movie.Clone(), t.TempDir(), nfo.NFONameConfigFromAppConfig(nil)
			require.Equal(t, nfo.NFONameConfig{}, nameCfg)
			gen := nfo.NewGenerator(afero.NewOsFs(), nil)
			var firstXML []byte
			for i := 0; i < 2; i++ {
				path, err := gen.ResolveAndGenerate(context.Background(), movie, root, nameCfg, "", []string{"retained tag"})
				require.NoError(t, err)
				require.Equal(t, filepath.ToSlash(filepath.Join(root, "TEST-001.nfo")), path)
				data, err := os.ReadFile(filepath.FromSlash(path))
				require.NoError(t, err)
				var d nfo.Movie
				require.NoError(t, xml.Unmarshal(data, &d))
				require.Equal(t, []any{"movie", movie.ID, movie.Title, []string{"retained tag"}}, []any{d.XMLName.Local, d.ID, d.Title, d.Tags})
				require.Len(t, d.Actors, 2)
				assert.Equal(t, []any{"Alice Example", "https://example.test/first.jpg", 0}, []any{d.Actors[0].Name, d.Actors[0].Thumb, d.Actors[0].Order})
				assert.Equal(t, []any{"Betty Example", "https://example.test/distinct.jpg", 1}, []any{d.Actors[1].Name, d.Actors[1].Thumb, d.Actors[1].Order})
				require.Equal(t, before, movie)
				if i == 0 {
					firstXML = data
				} else {
					require.Equal(t, firstXML, data)
				}
			}
			entries, err := os.ReadDir(root)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			require.Equal(t, "TEST-001.nfo", entries[0].Name())
		})
	}
}

func TestParseNFO_BoundedXMLDocument(t *testing.T) {
	const limit, doc = 1 << 20, `<movie><id>IPX-535</id><title>Bounded title</title><runtime>90</runtime></movie>`
	for _, tt := range []struct {
		name    string
		padding int
		wantErr bool
	}{
		{"below limit", limit - len(doc) - 1, false},
		{"at limit", limit - len(doc), false},
		{"beyond limit", limit, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fs := afero.NewMemMapFs()
			require.NoError(t, afero.WriteFile(fs, "padded.nfo", []byte(strings.Repeat(" ", tt.padding)+doc), 0600))
			res, err := nfo.ParseNFO(fs, "padded.nfo")
			if tt.wantErr {
				require.EqualError(t, err, "NFO file exceeds maximum size of 1048576 bytes")
				assert.Nil(t, res)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, res)
			require.NotNil(t, res.Movie)
			assert.Empty(t, res.Warnings)
			assert.Equal(t, []any{"IPX-535", "Bounded title", 90}, []any{res.Movie.ID, res.Movie.Title, res.Movie.Runtime})
		})
	}
}

func TestParseNFODateFailureAndFallbackContract(t *testing.T) {
	parse := func(releasedate, premiered string, year int) *nfo.ParseResult {
		t.Helper()
		fs := afero.NewMemMapFs()
		data, err := xml.Marshal(nfo.Movie{Title: "Date contract", ID: "IPX-535", ReleaseDate: releasedate, Premiered: premiered, Year: year})
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(fs, "/fixture.nfo", data, 0600))
		res, err := nfo.ParseNFO(fs, "/fixture.nfo")
		require.NoError(t, err)
		require.Equal(t, []string{"/fixture.nfo", "Date contract"}, []string{res.Source, res.NFOTitle})
		return res
	}
	for _, v := range []string{"2024-02-29T12:34:60.1Z", "2024-13-29T12:34:56.1Z", "2024-02-30T12:34:56.1Z", "2024-02-29T12:34:56.1+25:00", "2024-02-29T12:34:56.Z", "2024-02-29T12:34:56.1Z trailing"} {
		t.Run(v, func(t *testing.T) {
			res := parse(v, "1999-01-01", 2001)
			require.Nil(t, res.Movie.ReleaseDate)
			require.Equal(t, 2001, res.Movie.ReleaseYear)
			require.Equal(t, []string{fmt.Sprintf("failed to parse date %q: unable to parse date %q with known formats", v, v)}, res.Warnings)
		})
	}
	for _, v := range []string{"2024-02-29", "2024/02/29", "29-02-2024", "02/29/2024"} {
		t.Run(v, func(t *testing.T) {
			res := parse("", v, 2001)
			require.Empty(t, res.Warnings)
			require.NotNil(t, res.Movie.ReleaseDate)
			require.True(t, time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).Equal(*res.Movie.ReleaseDate))
			require.Equal(t, 2001, res.Movie.ReleaseYear)
		})
	}
}
