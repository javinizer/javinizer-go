package r18dev

import (
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type localizedMovieFields struct {
	TitleEn          string
	TitleJa          string
	DescriptionEn    string
	DescriptionJa    string
	DirectorEn       string
	DirectorJa       string
	MakerEn          string
	MakerJa          string
	MakerLegacy      string
	LabelEn          string
	LabelJa          string
	LabelLegacy      string
	SeriesEn         string
	SeriesJa         string
	SeriesLegacyObj  string
	SeriesLegacyName string
}

func resolveDirectorPair(romaji, kanji string) (string, string) {
	return scraperutil.CleanString(getPreferredString(romaji, kanji)),
		scraperutil.CleanString(getPreferredString(kanji, romaji))
}

func buildLocalizedTranslations(sourceName string, f localizedMovieFields) []models.MovieTranslation {
	translations := make([]models.MovieTranslation, 0, 2)

	makerEn := scraperutil.CleanString(f.MakerEn)
	labelEn := scraperutil.CleanString(f.LabelEn)
	seriesEn := scraperutil.CleanString(f.SeriesEn)
	if f.TitleEn != "" || makerEn != "" || labelEn != "" || seriesEn != "" || f.DescriptionEn != "" {
		translations = append(translations, models.MovieTranslation{
			Language:      "en",
			Title:         scraperutil.CleanString(f.TitleEn),
			OriginalTitle: scraperutil.CleanString(f.TitleJa),
			Description:   scraperutil.CleanString(f.DescriptionEn),
			Director:      f.DirectorEn,
			Maker:         makerEn,
			Label:         labelEn,
			Series:        seriesEn,
			SourceName:    sourceName,
		})
	}

	makerJa := scraperutil.CleanString(f.MakerJa)
	labelJa := scraperutil.CleanString(f.LabelJa)
	seriesJa := scraperutil.CleanString(f.SeriesJa)
	if f.TitleJa != "" || makerJa != "" || labelJa != "" || seriesJa != "" {
		translations = append(translations, models.MovieTranslation{
			Language:      "ja",
			Title:         scraperutil.CleanString(f.TitleJa),
			OriginalTitle: scraperutil.CleanString(f.TitleJa),
			Description:   scraperutil.CleanString(f.DescriptionJa),
			Director:      f.DirectorJa,
			Maker:         makerJa,
			Label:         labelJa,
			Series:        seriesJa,
			SourceName:    sourceName,
		})
	}

	return translations
}

func applyLocalizedStrings(language string, f localizedMovieFields, result *models.ScraperResult) {
	result.Title = scraperutil.CleanString(selectLocalizedString(language, f.TitleEn, f.TitleJa))
	result.OriginalTitle = scraperutil.CleanString(f.TitleJa)
	result.Description = scraperutil.CleanString(selectLocalizedString(language, f.DescriptionEn, f.DescriptionJa))
	result.Director = selectLocalizedString(language, f.DirectorEn, f.DirectorJa)

	result.Maker = scraperutil.CleanString(selectLocalizedString(language, f.MakerEn, f.MakerJa))
	if result.Maker == "" && f.MakerLegacy != "" {
		result.Maker = scraperutil.CleanString(f.MakerLegacy)
	}

	result.Label = scraperutil.CleanString(selectLocalizedString(language, f.LabelEn, f.LabelJa))
	if result.Label == "" && f.LabelLegacy != "" {
		result.Label = scraperutil.CleanString(f.LabelLegacy)
	}

	if language == "ja" {
		result.Series = scraperutil.CleanString(getPreferredString(f.SeriesJa, getPreferredString(f.SeriesLegacyObj, getPreferredString(f.SeriesLegacyName, f.SeriesEn))))
	} else {
		result.Series = scraperutil.CleanString(getPreferredString(f.SeriesEn, getPreferredString(f.SeriesJa, getPreferredString(f.SeriesLegacyObj, f.SeriesLegacyName))))
	}
}

func parseReleaseDate(raw string) *time.Time {
	if raw == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return nil
	}
	return &t
}

func buildActressInfo(dmmID int, imageURL, nameRomaji, nameKanji string) models.ActressInfo {
	thumbURL := imageURL
	if thumbURL != "" && !strings.HasPrefix(thumbURL, "http") {
		thumbURL = "https://pics.dmm.co.jp/mono/actjpgs/" + thumbURL
	}

	parts := strings.Fields(nameRomaji)
	if thumbURL == "" && len(parts) > 0 {
		var filename string
		if len(parts) >= 2 {
			filename = strings.ToLower(parts[1]) + "_" + strings.ToLower(parts[0])
		} else {
			filename = strings.ToLower(parts[0])
		}
		filename = specialCharsRegex.ReplaceAllString(filename, "")
		if filename != "" {
			thumbURL = "https://pics.dmm.co.jp/mono/actjpgs/" + filename + ".jpg"
		}
	}

	firstName, lastName := "", ""
	if len(parts) > 0 {
		firstName = parts[0]
	}
	if len(parts) > 1 {
		lastName = parts[1]
	}

	return models.ActressInfo{
		DMMID:        dmmID,
		FirstName:    firstName,
		LastName:     lastName,
		JapaneseName: scraperutil.CleanString(nameKanji),
		ThumbURL:     thumbURL,
	}
}

func selectLocalizedGenre(language, nameEn, nameJa, legacy string) string {
	if language == "ja" {
		return scraperutil.CleanString(getPreferredString(nameJa, getPreferredString(nameEn, legacy)))
	}
	return scraperutil.CleanString(getPreferredString(nameEn, getPreferredString(nameJa, legacy)))
}
