package aggregator

import (
	"slices"

	"github.com/javinizer/javinizer-go/internal/models"
)

func translationFields(t *models.MovieTranslation) [7]*string {
	return [7]*string{&t.Title, &t.OriginalTitle, &t.Description, &t.Director, &t.Maker, &t.Label, &t.Series}
}

var translationPriorityKeys = [7]string{"Title", "OriginalTitle", "Description", "Director", "Maker", "Label", "Series"}

func (a *Aggregator) buildTranslations(results []*models.ScraperResult, scraped *models.Movie, priorityFunc func(string) []string) []models.MovieTranslation {
	translations := make([]models.MovieTranslation, 0, len(results))
	indices := make(map[string]int)
	ranks := make(map[string][7]int)
	primaryFields := make(map[string]int)
	merge := func(trans models.MovieTranslation, source string) {
		for field, value := range translationFields(&trans) {
			rank := slices.Index(priorityFunc(translationPriorityKeys[field]), source)
			if *value == "" || rank < 0 {
				continue
			}
			idx, exists := indices[trans.Language]
			if !exists {
				entry := trans
				for _, value := range translationFields(&entry) {
					*value = ""
				}
				idx = len(translations)
				indices[trans.Language] = idx
				primaryFields[trans.Language] = field
				translations = append(translations, entry)
			}
			target := translationFields(&translations[idx])[field]
			languageRanks := ranks[trans.Language]
			if *target == "" || rank < languageRanks[field] {
				*target = *value
				languageRanks[field] = rank
				ranks[trans.Language] = languageRanks
				if field <= primaryFields[trans.Language] {
					primaryFields[trans.Language] = field
					translations[idx].SourceName = trans.SourceName
					if translations[idx].SourceName == "" {
						translations[idx].SourceName = source
					}
				}
			}
		}
	}

	for _, result := range results {
		for _, trans := range result.Translations {
			merge(trans, result.Source)
		}
		if result.Language == "" {
			continue
		}
		primary := models.MovieTranslation{
			Language:      result.Language,
			Title:         result.Title,
			OriginalTitle: result.OriginalTitle,
			Description:   result.Description,
			Director:      result.Director,
			Maker:         result.Maker,
			Label:         result.Label,
			Series:        result.Series,
			SourceName:    result.Source,
		}
		scrapedVals := [7]string{scraped.Title, scraped.OriginalTitle, scraped.Description, scraped.Director, scraped.Maker, scraped.Label, scraped.Series}
		isWinner := false
		for i, field := range translationFields(&primary) {
			if *field != "" && *field == scrapedVals[i] {
				isWinner = true
				break
			}
		}
		if isWinner {
			merge(primary, result.Source)
		}
	}
	return translations
}
