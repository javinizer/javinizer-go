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
	for _, tc := range [][2]int{{0, 101}, {101, 0}, {101, 202}} {
		movie := &models.Movie{ID: "TEST-001", ContentID: "test00001", Title: "Fixture & title", Actresses: []models.Actress{
			{DMMID: tc[0], FirstName: "Alice", LastName: "Example", ThumbURL: "https://example.test/first.jpg"},
			{DMMID: tc[1], FirstName: "ALICE", LastName: "EXAMPLE", ThumbURL: "https://example.test/duplicate.jpg"},
			{DMMID: 303, FirstName: "Betty", LastName: "Example", ThumbURL: "https://example.test/distinct.jpg"},
		}}
		before, root, nameCfg := movie.Clone(), t.TempDir(), nfo.NFONameConfigFromAppConfig(nil)
		require.Equal(t, nfo.NFONameConfig{}, nameCfg)
		gen := nfo.NewGenerator(afero.NewOsFs(), nil)
		var firstXML []byte
		for i := range 2 {
			path, err := gen.ResolveAndGenerate(context.Background(), movie, root, nameCfg, "", []string{"retained tag"})
			require.True(t, err == nil && path == filepath.ToSlash(filepath.Join(root, "TEST-001.nfo")))
			data, err := os.ReadFile(filepath.FromSlash(path))
			require.NoError(t, err)
			var d nfo.Movie
			require.NoError(t, xml.Unmarshal(data, &d))
			require.Equal(t, []any{"movie", movie.ID, movie.Title, []string{"retained tag"}, 2}, []any{d.XMLName.Local, d.ID, d.Title, d.Tags, len(d.Actors)})
			assert.Equal(t, []any{"Alice Example", "https://example.test/first.jpg", 0, "Betty Example", "https://example.test/distinct.jpg", 1}, []any{d.Actors[0].Name, d.Actors[0].Thumb, d.Actors[0].Order, d.Actors[1].Name, d.Actors[1].Thumb, d.Actors[1].Order})
			require.Equal(t, before, movie)
			if i == 0 {
				firstXML = data
			} else {
				require.Equal(t, firstXML, data)
			}
		}
		entries, _ := os.ReadDir(root)
		require.True(t, len(entries) == 1 && entries[0].Name() == "TEST-001.nfo")
	}
}

func TestParseNFO_BoundedXMLAndDates(t *testing.T) {
	const limit, doc = 1 << 20, `<movie><id>IPX-535</id><title>Bounded title</title><runtime>90</runtime></movie>`
	for _, tc := range []struct {
		pad     int
		wantErr bool
	}{{limit - len(doc) - 1, false}, {limit - len(doc), false}, {limit, true}} {
		fs := afero.NewMemMapFs()
		require.NoError(t, afero.WriteFile(fs, "padded.nfo", []byte(strings.Repeat(" ", tc.pad)+doc), 0600))
		res, err := nfo.ParseNFO(fs, "padded.nfo")
		if tc.wantErr {
			require.True(t, res == nil && err.Error() == "NFO file exceeds maximum size of 1048576 bytes")
			continue
		}
		require.True(t, err == nil && res != nil && res.Movie != nil && len(res.Warnings) == 0)
		assert.Equal(t, []any{"IPX-535", "Bounded title", 90}, []any{res.Movie.ID, res.Movie.Title, res.Movie.Runtime})
	}

	parse := func(rd, pr string, yr int) *nfo.ParseResult {
		fs := afero.NewMemMapFs()
		data, err := xml.Marshal(nfo.Movie{Title: "Date contract", ID: "IPX-535", ReleaseDate: rd, Premiered: pr, Year: yr})
		require.NoError(t, err)
		require.NoError(t, afero.WriteFile(fs, "/fixture.nfo", data, 0600))
		res, err := nfo.ParseNFO(fs, "/fixture.nfo")
		require.True(t, err == nil && res.Source == "/fixture.nfo" && res.NFOTitle == "Date contract")
		return res
	}
	for _, v := range []string{"2024-02-29T12:34:60.1Z", "2024-13-29T12:34:56.1Z", "2024-02-30T12:34:56.1Z", "2024-02-29T12:34:56.1+25:00", "2024-02-29T12:34:56.Z", "2024-02-29T12:34:56.1Z trailing"} {
		res := parse(v, "1999-01-01", 2001)
		require.True(t, res.Movie.ReleaseDate == nil && res.Movie.ReleaseYear == 2001)
		require.Equal(t, []string{fmt.Sprintf("failed to parse date %q: unable to parse date %q with known formats", v, v)}, res.Warnings)
	}
	for _, v := range []string{"2024-02-29", "2024/02/29", "29-02-2024", "02/29/2024"} {
		res := parse("", v, 2001)
		require.True(t, len(res.Warnings) == 0 && res.Movie.ReleaseDate != nil && time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC).Equal(*res.Movie.ReleaseDate) && res.Movie.ReleaseYear == 2001)
	}
}
