package workflow

import (
	"encoding/xml"
	"path/filepath"
	"testing"

	"github.com/javinizer/javinizer-go/internal/config"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/nfo"
	"github.com/javinizer/javinizer-go/internal/organizer"
	"github.com/javinizer/javinizer-go/internal/template"
	"github.com/spf13/afero"
	"github.com/stretchr/testify/require"
)

func TestActressOrderOutputPaths(t *testing.T) {
	rio := models.Actress{ID: 1, LastName: "Sakamoto", FirstName: "Rio", JapaneseName: "坂本", ThumbURL: "rio.jpg"}
	kozue := models.Actress{ID: 2, LastName: "Minami", FirstName: "Kozue", JapaneseName: "南", ThumbURL: "kozue.jpg"}
	for _, tc := range []struct {
		name, order             string
		credits                 []models.MovieCredit
		first, second           models.Actress
		firstLabel, secondLabel string
	}{
		{"legacy ascending", "alphabetical_asc", nil, kozue, rio, "Minami Kozue", "Sakamoto Rio"},
		{"original", "original", nil, rio, kozue, "Sakamoto Rio", "Minami Kozue"},
		{"credit ascending", "alphabetical_asc", []models.MovieCredit{{Actress: &rio, CreditedName: "Alpha"}, {Actress: &kozue, UserOverride: true, OverrideName: "Zulu"}}, kozue, rio, "Zulu", "Alpha"},
		{"hidden manual ranks permit automatic order", "alphabetical_asc", []models.MovieCredit{
			{Actress: &models.Actress{LastName: "Hidden"}, Suppressed: true, ManualOrder: new(0)},
			{Actress: &models.Actress{LastName: "Quarantined", AmbiguityQuarantined: true}, ManualOrder: new(1)},
			{Actress: &rio}, {Actress: &kozue},
		}, kozue, rio, "Minami Kozue", "Sakamoto Rio"},
		{"manual beats descending", "alphabetical_desc", []models.MovieCredit{{Actress: &rio, ManualOrder: new(1)}, {Actress: &kozue, ManualOrder: new(0)}}, kozue, rio, "Minami Kozue", "Sakamoto Rio"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie := &models.Movie{ID: "MISM-459", Title: "Sample", Actresses: []models.Actress{rio, kozue}, Credits: tc.credits}
			app := config.DefaultConfig(nil, nil)
			app.Output.Template.ActressSortOrder = tc.order
			app.Output.Template.FolderFormat = "<ACTRESSES>"
			app.Output.Template.SubfolderFormat = nil
			app.Output.Template.FileFormat = "<ID> <ACTRESS>"
			app.Metadata.NFO.Format.FilenameTemplate = "<ACTORS>.nfo"
			app.Metadata.NFO.Format.FirstNameOrder = false
			app.Metadata.NFO.Feature.UseCreditedName = true
			app.Metadata.NFO.Feature.IncludeActressImages = true
			app.Metadata.NFO.Feature.AltNameRole = true
			dcs := extractDomainConfigs(app)
			fs := afero.NewMemMapFs()
			engine := template.NewEngine()
			org := organizer.NewOrganizer(fs, dcs.orgCfg, engine, nil)
			match := models.FileMatchInfo{Path: "/source/MISM-459.mp4", Name: "MISM-459.mp4", Extension: ".mp4", MovieID: movie.ID}
			require.NoError(t, afero.WriteFile(fs, match.Path, []byte("video"), 0644))
			plan, err := org.PlanOrganize(t.Context(), organizer.OrganizeCmd{Match: match, Movie: movie, DestDir: "/library"})
			require.NoError(t, err)
			labels := tc.firstLabel + ", " + tc.secondLabel
			require.Equal(t, filepath.Join("/library", labels, "MISM-459 "+tc.firstLabel+".mp4"), plan.TargetPath)
			ApplyDisplayTitleFromSource(t.Context(), movie, movie, "<ACTORS> [<FIRSTNAME>] [<LASTNAME>]", engine, dcs.nfoNameCfg)
			if tc.firstLabel == "Zulu" {
				require.Equal(t, "Zulu, Alpha [Zulu] []", movie.DisplayTitle)
			} else {
				require.Equal(t, labels+" ["+tc.first.FirstName+"] ["+tc.first.LastName+"]", movie.DisplayTitle)

				ApplyDisplayTitleFromSource(t.Context(), movie, movie, "<ACTORS:JA>", engine, dcs.nfoNameCfg)
				require.Equal(t, tc.first.JapaneseName+", "+tc.second.JapaneseName, movie.DisplayTitle)
			}
			gen := nfo.NewGenerator(fs, dcs.nfoCfg)
			path, err := gen.ResolveAndGenerate(t.Context(), movie, "/library", dcs.nfoNameCfg, "", nil)
			require.NoError(t, err)
			require.Equal(t, filepath.Join("/library", labels+".nfo"), path)
			data, err := afero.ReadFile(fs, path)
			require.NoError(t, err)
			require.NotContains(t, string(data), "<order>0</order>")
			require.Contains(t, string(data), "<order>1</order>")
			var output nfo.Movie
			require.NoError(t, xml.Unmarshal(data, &output))
			require.Len(t, output.Actors, 2)
			for i, a := range []models.Actress{tc.first, tc.second} {
				actor := output.Actors[i]
				require.Equal(t, []string{tc.firstLabel, tc.secondLabel}[i], actor.Name)
				require.Equal(t, i, actor.Order)
				require.Equal(t, a.ThumbURL, actor.Thumb)
				require.Equal(t, a.JapaneseName, actor.Role)
			}
			require.Equal(t, []models.Actress{rio, kozue}, movie.Actresses)
		})
	}
}
