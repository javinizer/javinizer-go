package nfo

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// MergeResult contains the merged movie and metadata about the merge.
type MergeResult struct {
	Merged     *models.Movie
	Provenance map[string]DataSource
	Stats      MergeStats
}

// DataSource indicates where a field's data came from
type DataSource struct {
	Source      string
	Confidence  float64
	LastUpdated *time.Time
}

// MergeStats tracks what happened during the merge
type MergeStats struct {
	TotalFields       int
	FromScraper       int
	FromNFO           int
	MergedArrays      int
	ConflictsResolved int
	EmptyFields       int
}

type fieldMerger struct {
	provenance map[string]DataSource
	stats      *MergeStats
	scrapedTS  time.Time
	nfoTS      time.Time
}

func newFieldMerger(stats *MergeStats, provenance map[string]DataSource, scrapedTS, nfoTS time.Time) *fieldMerger {
	return &fieldMerger{
		provenance: provenance,
		stats:      stats,
		scrapedTS:  scrapedTS,
		nfoTS:      nfoTS,
	}
}

func (fm *fieldMerger) recordScraper(fieldName string) {
	fm.stats.FromScraper++
	ts := fm.scrapedTS
	fm.provenance[fieldName] = DataSource{Source: "scraper", Confidence: 1.0, LastUpdated: &ts}
}

func (fm *fieldMerger) recordNFO(fieldName string) {
	fm.stats.FromNFO++
	ts := fm.nfoTS
	fm.provenance[fieldName] = DataSource{Source: "nfo", Confidence: 1.0, LastUpdated: &ts}
}

func (fm *fieldMerger) recordEmpty(fieldName string) {
	fm.stats.EmptyFields++
	fm.provenance[fieldName] = DataSource{Source: "empty", Confidence: 0}
}

func (fm *fieldMerger) recordMerged(fieldName string, confidence float64) {
	fm.stats.MergedArrays++
	ts := fm.scrapedTS
	if fm.nfoTS.After(fm.scrapedTS) {
		ts = fm.nfoTS
	}
	fm.provenance[fieldName] = DataSource{Source: "merged", Confidence: confidence, LastUpdated: &ts}
}

func (fm *fieldMerger) recordConflict() {
	fm.stats.ConflictsResolved++
}

func (fm *fieldMerger) mergeString(fieldName, scrapedVal, nfoVal string, strategy MergeStrategy) string {
	return mergeStringField(fieldName, scrapedVal, nfoVal, strategy, fm)
}

func mergeScalarFieldViaMerger[T comparable](fm *fieldMerger, fieldName string, scrapedVal, nfoVal T, strategy MergeStrategy, isEmpty func(T) bool) T {
	return mergeScalarField(fieldName, scrapedVal, nfoVal, strategy, fm, isEmpty)
}

type stringMergeSpec struct {
	name string
	get  func(*models.Movie) string
	set  func(*models.Movie, string)
}

type scalarMergeSpec[T comparable] struct {
	name    string
	get     func(*models.Movie) T
	set     func(*models.Movie, T)
	isEmpty func(T) bool
}

func isZeroScalar[T comparable](v T) bool {
	var zero T
	return v == zero
}

var stringMergeSpecs = []stringMergeSpec{
	{contentIDField, func(m *models.Movie) string { return m.ContentID }, func(m *models.Movie, v string) { m.ContentID = v }},
	{"ID", func(m *models.Movie) string { return m.ID }, func(m *models.Movie, v string) { m.ID = v }},
	{"DisplayTitle", func(m *models.Movie) string { return m.DisplayTitle }, func(m *models.Movie, v string) { m.DisplayTitle = v }},
	{"Title", func(m *models.Movie) string { return m.Title }, func(m *models.Movie, v string) { m.Title = v }},
	{"OriginalTitle", func(m *models.Movie) string { return m.OriginalTitle }, func(m *models.Movie, v string) { m.OriginalTitle = v }},
	{"Description", func(m *models.Movie) string { return m.Description }, func(m *models.Movie, v string) { m.Description = v }},
	{"Director", func(m *models.Movie) string { return m.Director }, func(m *models.Movie, v string) { m.Director = v }},
	{"Maker", func(m *models.Movie) string { return m.Maker }, func(m *models.Movie, v string) { m.Maker = v }},
	{"Label", func(m *models.Movie) string { return m.Label }, func(m *models.Movie, v string) { m.Label = v }},
	{"Series", func(m *models.Movie) string { return m.Series }, func(m *models.Movie, v string) { m.Series = v }},
	{"PosterURL", func(m *models.Movie) string { return m.Poster.PosterURL }, func(m *models.Movie, v string) { m.Poster.PosterURL = v }},
	{"CoverURL", func(m *models.Movie) string { return m.Poster.CoverURL }, func(m *models.Movie, v string) { m.Poster.CoverURL = v }},
	{"TrailerURL", func(m *models.Movie) string { return m.TrailerURL }, func(m *models.Movie, v string) { m.TrailerURL = v }},
	{"OriginalFileName", func(m *models.Movie) string { return m.OriginalFileName }, func(m *models.Movie, v string) { m.OriginalFileName = v }},
	{"SourceName", func(m *models.Movie) string { return m.SourceName }, func(m *models.Movie, v string) { m.SourceName = v }},
	{"SourceURL", func(m *models.Movie) string { return m.SourceURL }, func(m *models.Movie, v string) { m.SourceURL = v }},
	{"OriginalPosterURL", func(m *models.Movie) string { return m.Poster.OriginalPosterURL }, func(m *models.Movie, v string) { m.Poster.OriginalPosterURL = v }},
	{"OriginalCroppedPosterURL", func(m *models.Movie) string { return m.Poster.OriginalCroppedPosterURL }, func(m *models.Movie, v string) { m.Poster.OriginalCroppedPosterURL = v }},
	{"OriginalCoverURL", func(m *models.Movie) string { return m.Poster.OriginalCoverURL }, func(m *models.Movie, v string) { m.Poster.OriginalCoverURL = v }},
}

var intMergeSpecs = []scalarMergeSpec[int]{
	{"ReleaseYear", func(m *models.Movie) int { return m.ReleaseYear }, func(m *models.Movie, v int) { m.ReleaseYear = v }, isZeroScalar[int]},
	{"Runtime", func(m *models.Movie) int { return m.Runtime }, func(m *models.Movie, v int) { m.Runtime = v }, isZeroScalar[int]},
	{"RatingVotes", func(m *models.Movie) int { return m.RatingVotes }, func(m *models.Movie, v int) { m.RatingVotes = v }, isZeroScalar[int]},
}

var float64MergeSpecs = []scalarMergeSpec[float64]{
	{"RatingScore", func(m *models.Movie) float64 { return m.RatingScore }, func(m *models.Movie, v float64) { m.RatingScore = v }, isZeroScalar[float64]},
}

var boolMergeSpecs = []scalarMergeSpec[bool]{
	{"ShouldCropPoster", func(m *models.Movie) bool { return m.Poster.ShouldCropPoster }, func(m *models.Movie, v bool) { m.Poster.ShouldCropPoster = v }, isZeroScalar[bool]},
}

var timePtrMergeSpecs = []scalarMergeSpec[*time.Time]{
	{"ReleaseDate", func(m *models.Movie) *time.Time { return m.ReleaseDate }, func(m *models.Movie, v *time.Time) { m.ReleaseDate = v }, func(v *time.Time) bool { return v == nil || v.IsZero() }},
}

func mergeScalarSpecs[T comparable](fm *fieldMerger, merged, scraped, nfo *models.Movie, strategy MergeStrategy, specs []scalarMergeSpec[T]) {
	for _, spec := range specs {
		spec.set(merged, mergeScalarFieldViaMerger(fm, spec.name, spec.get(scraped), spec.get(nfo), strategy, spec.isEmpty))
	}
}

func movieTimestamp(m *models.Movie) time.Time {
	if !m.UpdatedAt.IsZero() {
		return m.UpdatedAt
	}
	if !m.CreatedAt.IsZero() {
		return m.CreatedAt
	}
	return time.Now()
}

// MergeMovieMetadataWithOptions merges scraped and NFO data with granular control
func MergeMovieMetadataWithOptions(scraped, nfo *models.Movie, scalarStrategy MergeStrategy, mergeArrays bool) (*MergeResult, error) {
	return mergeMovieMetadataWithRenderPolicy(scraped, nfo, scalarStrategy, mergeArrays, false)
}

func mergeMovieMetadataWithRenderPolicy(scraped, nfo *models.Movie, scalarStrategy MergeStrategy, mergeArrays, useCreditedName bool) (*MergeResult, error) {
	if scraped == nil && nfo == nil {
		return nil, fmt.Errorf("both scraped and nfo are nil")
	}
	result, ambiguity := mergeAvailableMovieMetadata(scraped, nfo, scalarStrategy, mergeArrays, useCreditedName)
	if ambiguity != nil {
		return nil, ambiguity
	}
	return result, nil
}

func mergeAvailableMovieMetadata(scraped, nfo *models.Movie, scalarStrategy MergeStrategy, mergeArrays, useCreditedName bool) (*MergeResult, *CastAmbiguityError) {
	if scraped == nil {
		links, _ := nfo.NFOActorLinks()
		if err := bindPresentationLinks(&models.Movie{}, nfo.Actresses, links, nfoCastComponents(nfo.Actresses, nil)); err != nil {
			return nil, err
		}
		return &MergeResult{
			Merged:     nfo,
			Provenance: makeProvenanceMap(nfo, "nfo"),
			Stats: MergeStats{
				TotalFields: countNonEmptyFields(nfo),
				FromNFO:     countNonEmptyFields(nfo),
			},
		}, nil
	}
	if nfo == nil {
		return &MergeResult{
			Merged:     scraped,
			Provenance: makeProvenanceMap(scraped, "scraper"),
			Stats: MergeStats{
				TotalFields: countNonEmptyFields(scraped),
				FromScraper: countNonEmptyFields(scraped),
			},
		}, nil
	}

	merged := &models.Movie{}
	provenance := make(map[string]DataSource)
	stats := MergeStats{}

	fm := newFieldMerger(&stats, provenance, movieTimestamp(scraped), movieTimestamp(nfo))

	ownsCredits := scraped.ContentID != "" && slices.ContainsFunc(scraped.Credits, func(c models.MovieCredit) bool { return c.ID != 0 && c.MovieContentID == scraped.ContentID })
	for _, spec := range stringMergeSpecs {
		if spec.name == contentIDField && ownsCredits {
			spec.set(merged, scraped.ContentID)
			fm.recordScraper(spec.name)
			continue
		}
		spec.set(merged, fm.mergeString(spec.name, spec.get(scraped), spec.get(nfo), scalarStrategy))
	}

	merged.Poster.CroppedPosterURL = scraped.Poster.CroppedPosterURL
	if strings.TrimSpace(scraped.Poster.CroppedPosterURL) == "" {
		fm.recordEmpty("CroppedPosterURL")
	} else {
		fm.recordScraper("CroppedPosterURL")
	}

	mergeScalarSpecs(fm, merged, scraped, nfo, scalarStrategy, intMergeSpecs)
	mergeScalarSpecs(fm, merged, scraped, nfo, scalarStrategy, float64MergeSpecs)
	mergeScalarSpecs(fm, merged, scraped, nfo, scalarStrategy, boolMergeSpecs)
	mergeScalarSpecs(fm, merged, scraped, nfo, scalarStrategy, timePtrMergeSpecs)

	arrayStrategy := scalarStrategy
	if mergeArrays {
		arrayStrategy = MergeArrays
	}
	nfoActresses := nfo.Actresses
	if arrayStrategy == PreferScraper && len(scraped.Actresses) == 0 && len(scraped.Credits) > 0 &&
		!slices.ContainsFunc(scraped.Credits, func(c models.MovieCredit) bool { return !c.Suppressed }) {
		nfoActresses = nil
	}
	merged.Actresses = mergeActresses("Actresses", scraped.Actresses, nfoActresses, arrayStrategy, fm)
	if err := mergeCreditPresentation(merged, scraped, nfo, nfoActresses, arrayStrategy, provenance["Actresses"].Source == "scraper", useCreditedName); err != nil {
		return nil, err
	}
	merged.Genres = mergeGenres("Genres", scraped.Genres, nfo.Genres, arrayStrategy, fm)
	merged.Screenshots = mergeStringSlice("Screenshots", scraped.Screenshots, nfo.Screenshots, arrayStrategy, fm)
	merged.Translations = mergeTranslations("Translations", scraped.Translations, nfo.Translations, arrayStrategy, fm)

	merged.CreatedAt = scraped.CreatedAt
	if !nfo.CreatedAt.IsZero() && (scraped.CreatedAt.IsZero() || nfo.CreatedAt.After(scraped.CreatedAt)) {
		merged.CreatedAt = nfo.CreatedAt
	}
	merged.UpdatedAt = time.Now()

	stats.TotalFields = countNonEmptyFields(merged)

	return &MergeResult{
		Merged:     merged,
		Provenance: provenance,
		Stats:      stats,
	}, nil
}

func mergeStringField(fieldName, scrapedVal, nfoVal string, strategy MergeStrategy, fm *fieldMerger) string {
	scrapedEmpty := strings.TrimSpace(scrapedVal) == ""
	nfoEmpty := strings.TrimSpace(nfoVal) == ""

	if criticalFields[fieldName] {
		if scrapedEmpty && nfoEmpty {
			logging.Warnf("Critical field %s is empty in both scraper and NFO - using fallback", fieldName)
			fm.recordEmpty(fieldName)
			return "[Unknown " + fieldName + "]"
		}
		if scrapedEmpty {
			if strategy != PreferNFO {
				logging.Debugf("Critical field %s empty in scraper, using NFO value", fieldName)
			}
			fm.recordNFO(fieldName)
			return nfoVal
		}
		if nfoEmpty {
			if strategy != PreferScraper {
				logging.Debugf("Critical field %s empty in NFO, using scraper value", fieldName)
			}
			fm.recordScraper(fieldName)
			return scrapedVal
		}
	}

	if scrapedEmpty && nfoEmpty {
		fm.recordEmpty(fieldName)
		return ""
	}

	if scrapedEmpty {
		if strategy == PreferScraper {
			logging.Debugf("Using empty scraper value for %s (strategy: PreferScraper, strict mode)", fieldName)
			fm.recordScraper(fieldName)
			return scrapedVal
		}
		fm.recordNFO(fieldName)
		return nfoVal
	}
	if nfoEmpty {
		if strategy == PreferNFO {
			logging.Debugf("Using empty NFO value for %s (strategy: PreferNFO, strict mode)", fieldName)
			fm.recordNFO(fieldName)
			return nfoVal
		}
		fm.recordScraper(fieldName)
		return scrapedVal
	}

	fm.recordConflict()

	switch strategy {
	case PreferScraper:
		logging.Debugf("Using scraper value for %s (strategy: PreferScraper)", fieldName)
		fm.recordScraper(fieldName)
		return scrapedVal

	case PreferNFO:
		logging.Debugf("Using NFO value for %s (strategy: PreferNFO)", fieldName)
		fm.recordNFO(fieldName)
		return nfoVal

	case PreserveExisting, FillMissingOnly:
		fm.recordNFO(fieldName)
		return nfoVal

	case MergeArrays:
		fm.recordScraper(fieldName)
		return scrapedVal

	default:
		logging.Warnf("Unknown merge strategy %v for field %s, using scraper value", strategy, fieldName)
		fm.recordScraper(fieldName)
		return scrapedVal
	}
}

func mergeScalarField[T comparable](fieldName string, scrapedVal, nfoVal T, strategy MergeStrategy, fm *fieldMerger, isEmpty func(T) bool) T {
	scrapedEmpty := isEmpty(scrapedVal)
	nfoEmpty := isEmpty(nfoVal)

	if scrapedEmpty && nfoEmpty {
		fm.recordEmpty(fieldName)
		var zero T
		return zero
	}

	if scrapedEmpty {
		fm.recordNFO(fieldName)
		return nfoVal
	}
	if nfoEmpty {
		fm.recordScraper(fieldName)
		return scrapedVal
	}

	fm.recordConflict()
	switch strategy {
	case PreferNFO, PreserveExisting, FillMissingOnly:
		fm.recordNFO(fieldName)
		return nfoVal
	case PreferScraper, MergeArrays:
		fm.recordScraper(fieldName)
		return scrapedVal
	default:
		fm.recordScraper(fieldName)
		return scrapedVal
	}
}

func mergeSlice[T any](fieldName string, scraped, nfo []T, strategy MergeStrategy, fm *fieldMerger, dedupKey func(T) string) []T {
	scrapedEmpty := len(scraped) == 0
	nfoEmpty := len(nfo) == 0

	if scrapedEmpty && nfoEmpty {
		fm.recordEmpty(fieldName)
		return nil
	}

	if scrapedEmpty {
		fm.recordNFO(fieldName)
		return nfo
	}
	if nfoEmpty {
		fm.recordScraper(fieldName)
		return scraped
	}

	switch strategy {
	case PreferNFO, PreserveExisting, FillMissingOnly:
		fm.recordNFO(fieldName)
		fm.recordConflict()
		return nfo
	case MergeArrays:
		merged := make([]T, 0, len(scraped)+len(nfo))
		seen := make(map[string]bool)

		for _, list := range [2][]T{scraped, nfo} {
			for _, item := range list {
				key := dedupKey(item)
				if key == "" {
					merged = append(merged, item)
				} else if !seen[key] {
					merged = append(merged, item)
					seen[key] = true
				}
			}
		}

		fm.recordMerged(fieldName, 0.9)
		return merged
	default:
		fm.recordScraper(fieldName)
		fm.recordConflict()
		return scraped
	}
}

func mergeGenres(fieldName string, scraped, nfo []models.Genre, strategy MergeStrategy, fm *fieldMerger) []models.Genre {
	return mergeSlice(fieldName, scraped, nfo, strategy, fm, func(g models.Genre) string {
		return strings.ToLower(strings.TrimSpace(g.Name))
	})
}

func mergeStringSlice(fieldName string, scraped, nfo []string, strategy MergeStrategy, fm *fieldMerger) []string {
	return mergeSlice(fieldName, scraped, nfo, strategy, fm, func(s string) string {
		return strings.ToLower(strings.TrimSpace(strings.TrimSuffix(s, "/")))
	})
}

func mergeTranslations(fieldName string, scraped, nfo []models.MovieTranslation, strategy MergeStrategy, fm *fieldMerger) []models.MovieTranslation {
	return mergeSlice(fieldName, scraped, nfo, strategy, fm, func(t models.MovieTranslation) string {
		return strings.ToLower(strings.TrimSpace(t.Language))
	})
}

var metadataFields = []string{
	"ID", contentIDField, "DisplayTitle", "Title", "OriginalTitle",
	"Description", "ReleaseDate", "ReleaseYear", "Runtime",
	"Director", "Maker", "Label", "Series",
	"RatingScore", "RatingVotes",
	"PosterURL", "CoverURL", "CroppedPosterURL",
	"ShouldCropPoster", "OriginalPosterURL", "OriginalCroppedPosterURL", "OriginalShouldCropPoster",
	"TrailerURL", "OriginalFileName",
	"Actresses", "Genres", "Screenshots",
	"Translations",
	"SourceName", "SourceURL",
}

var fieldEmptyCheckers = buildFieldEmptyCheckers()

func addScalarEmptyCheckers[T comparable](m map[string]func(*models.Movie) bool, specs []scalarMergeSpec[T]) {
	for _, spec := range specs {
		s := spec
		m[s.name] = func(movie *models.Movie) bool { return s.isEmpty(s.get(movie)) }
	}
}

func buildFieldEmptyCheckers() map[string]func(*models.Movie) bool {
	m := map[string]func(*models.Movie) bool{
		"CroppedPosterURL": func(m *models.Movie) bool { return strings.TrimSpace(m.Poster.CroppedPosterURL) == "" },
		"OriginalShouldCropPoster": func(m *models.Movie) bool {
			return m.Poster.OriginalShouldCropPoster == nil || !*m.Poster.OriginalShouldCropPoster
		},
		"Actresses":    func(m *models.Movie) bool { return len(m.Actresses) == 0 },
		"Genres":       func(m *models.Movie) bool { return len(m.Genres) == 0 },
		"Screenshots":  func(m *models.Movie) bool { return len(m.Screenshots) == 0 },
		"Translations": func(m *models.Movie) bool { return len(m.Translations) == 0 },
	}
	for _, spec := range stringMergeSpecs {
		s := spec
		m[s.name] = func(movie *models.Movie) bool { return strings.TrimSpace(s.get(movie)) == "" }
	}
	addScalarEmptyCheckers(m, intMergeSpecs)
	addScalarEmptyCheckers(m, float64MergeSpecs)
	addScalarEmptyCheckers(m, boolMergeSpecs)
	addScalarEmptyCheckers(m, timePtrMergeSpecs)
	return m
}

func isFieldEmptySpec(fieldName string, movie *models.Movie) bool {
	if check, ok := fieldEmptyCheckers[fieldName]; ok {
		return check(movie)
	}
	return true
}

func makeProvenanceMap(movie *models.Movie, source string) map[string]DataSource {
	provenance := make(map[string]DataSource)
	if movie == nil {
		return provenance
	}

	var timestamp *time.Time
	if !movie.UpdatedAt.IsZero() {
		timestamp = &movie.UpdatedAt
	} else if !movie.CreatedAt.IsZero() {
		timestamp = &movie.CreatedAt
	}

	for _, fieldName := range metadataFields {
		if !isFieldEmptySpec(fieldName, movie) {
			var fieldTimestamp *time.Time
			if timestamp != nil {
				ts := *timestamp
				fieldTimestamp = &ts
			}
			provenance[fieldName] = DataSource{
				Source:      source,
				Confidence:  1.0,
				LastUpdated: fieldTimestamp,
			}
		}
	}
	return provenance
}

func countNonEmptyFields(movie *models.Movie) int {
	if movie == nil {
		return 0
	}
	count := 0
	for _, fieldName := range metadataFields {
		if !isFieldEmptySpec(fieldName, movie) {
			count++
		}
	}
	return count
}
