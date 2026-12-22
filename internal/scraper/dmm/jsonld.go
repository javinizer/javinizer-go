package dmm

import (
	"encoding/json"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/javinizer/javinizer-go/internal/imageutil"
	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
)

type jsonldProduct struct {
	Context         string                 `json:"@context"`
	Type            string                 `json:"@type"`
	Name            string                 `json:"name"`
	Description     string                 `json:"description"`
	Image           any                    `json:"image"`
	SKU             string                 `json:"sku"`
	Brand           *jsonldBrand           `json:"brand"`
	SubjectOf       *jsonldVideoObject     `json:"subjectOf"`
	Offers          *jsonldOffer           `json:"offers"`
	AggregateRating *jsonldAggregateRating `json:"aggregateRating"`
}

type jsonldBrand struct {
	Type string `json:"@type"`
	Name string `json:"name"`
}

type jsonldVideoObject struct {
	Type         string   `json:"@type"`
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	ContentURL   string   `json:"contentUrl"`
	ThumbnailURL string   `json:"thumbnailUrl"`
	UploadDate   string   `json:"uploadDate"`
	Genre        []string `json:"genre"`
}

type jsonldOffer struct {
	Type          string  `json:"@type"`
	Availability  string  `json:"availability"`
	PriceCurrency string  `json:"priceCurrency"`
	Price         float64 `json:"price"`
}

type jsonldAggregateRating struct {
	Type        string  `json:"@type"`
	RatingValue float64 `json:"ratingValue"`
	RatingCount int     `json:"ratingCount"`
}

func extractJSONLD(doc *goquery.Document) *jsonldProduct {
	var product *jsonldProduct
	doc.Find(`script[type="application/ld+json"]`).EachWithBreak(func(i int, sel *goquery.Selection) bool {
		var p jsonldProduct
		if err := json.Unmarshal([]byte(sel.Text()), &p); err != nil {
			logging.Debugf("DMM JSON-LD: Failed to parse JSON-LD #%d: %v", i+1, err)
			return true
		}
		if p.Type == "Product" {
			product = &p
			return false
		}
		return true
	})
	return product
}

func getImagesFromJSONLD(imageField any) []string {
	images := make([]string, 0)
	switch v := imageField.(type) {
	case string:
		if v != "" {
			images = append(images, imageutil.NormalizeDMMScreenshotURL(v))
		}
	case []any:
		for _, img := range v {
			if imgStr, ok := img.(string); ok && imgStr != "" {
				images = append(images, imageutil.NormalizeDMMScreenshotURL(imgStr))
			}
		}
	default:
		logging.Debugf("DMM JSON-LD: Unknown image field type: %T", imageField)
	}
	return images
}

func parseReleaseDateFromJSONLD(uploadDate string) *time.Time {
	if uploadDate == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", uploadDate)
	if err != nil {
		logging.Debugf("DMM JSON-LD: Failed to parse uploadDate '%s': %v", uploadDate, err)
		return nil
	}
	return &t
}

func extractMetadataFromJSONLD(doc *goquery.Document) map[string]any {
	metadata := make(map[string]any)
	product := extractJSONLD(doc)
	if product == nil {
		logging.Debug("DMM JSON-LD: No Product JSON-LD found")
		return metadata
	}

	if product.Name != "" {
		metadata["title"] = scraperutil.CleanString(product.Name)
	}
	if product.Description != "" {
		metadata["description"] = scraperutil.CleanString(product.Description)
	}
	if product.SKU != "" {
		metadata["content_id"] = product.SKU
	}
	if product.Brand != nil && product.Brand.Name != "" {
		metadata["maker"] = scraperutil.CleanString(product.Brand.Name)
	}
	if product.Image != nil {
		if images := getImagesFromJSONLD(product.Image); len(images) > 0 {
			metadata["cover_url"] = scraperutil.NormalizeDMMCoverURL(images[0])
			if len(images) > 1 {
				metadata["screenshots"] = append([]string{}, images[1:]...)
			}
		}
	}
	if product.SubjectOf != nil {
		if product.SubjectOf.ContentURL != "" {
			metadata["trailer_url"] = normalizeTrailerURL(product.SubjectOf.ContentURL)
		}
		if releaseDate := parseReleaseDateFromJSONLD(product.SubjectOf.UploadDate); releaseDate != nil {
			metadata["release_date"] = releaseDate
		}
		if len(product.SubjectOf.Genre) > 0 {
			metadata["genres"] = product.SubjectOf.Genre
		}
	}
	if product.AggregateRating != nil {
		metadata["rating_value"] = product.AggregateRating.RatingValue * 2
		metadata["rating_count"] = product.AggregateRating.RatingCount
	}

	return metadata
}

func getMetaValue[T any](metadata map[string]any, key string) T {
	var zero T
	if val, ok := metadata[key].(T); ok {
		return val
	}
	return zero
}

func getStringFromMetadata(metadata map[string]any, key string) string {
	return getMetaValue[string](metadata, key)
}

func getStringSliceFromMetadata(metadata map[string]any, key string) []string {
	return getMetaValue[[]string](metadata, key)
}

func getTimeFromMetadata(metadata map[string]any, key string) *time.Time {
	return getMetaValue[*time.Time](metadata, key)
}

func getFloat64FromMetadata(metadata map[string]any, key string) float64 {
	return scraperutil.AnyToFloat64(metadata[key])
}

func getIntFromMetadata(metadata map[string]any, key string) int {
	return scraperutil.AnyToInt(metadata[key])
}
