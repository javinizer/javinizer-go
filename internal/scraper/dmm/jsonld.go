package dmm

import (
	"encoding/json"
	"strconv"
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
		jsonText := sel.Text()

		var p jsonldProduct
		if err := json.Unmarshal([]byte(jsonText), &p); err != nil {
			logging.Debugf("DMM JSON-LD: Failed to parse JSON-LD #%d: %v", i+1, err)
			return true
		}

		if p.Type == "Product" {
			product = &p
			logging.Debugf("DMM JSON-LD: Successfully parsed Product JSON-LD (length: %d)", len(jsonText))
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
		images := getImagesFromJSONLD(product.Image)
		if len(images) > 0 {
			metadata["cover_url"] = imageutil.UpgradeDMMCoverCDN(imageutil.UpgradeCoverResolution(images[0]))

			if len(images) > 1 {
				screenshots := append([]string{}, images[1:]...)
				metadata["screenshots"] = screenshots
				logging.Debugf("DMM JSON-LD: Extracted %d screenshots from image array", len(screenshots))
			}
		}
	}

	if product.SubjectOf != nil {
		if product.SubjectOf.ContentURL != "" {
			metadata["trailer_url"] = normalizeTrailerURL(product.SubjectOf.ContentURL)
			logging.Debugf("DMM JSON-LD: Found trailer URL: %s", metadata["trailer_url"])
		}

		if product.SubjectOf.UploadDate != "" {
			if releaseDate := parseReleaseDateFromJSONLD(product.SubjectOf.UploadDate); releaseDate != nil {
				metadata["release_date"] = releaseDate
			}
		}

		if len(product.SubjectOf.Genre) > 0 {
			metadata["genres"] = product.SubjectOf.Genre
		}
	}

	if product.AggregateRating != nil {
		ratingValue := product.AggregateRating.RatingValue * 2
		ratingCount := product.AggregateRating.RatingCount

		metadata["rating_value"] = ratingValue
		metadata["rating_count"] = ratingCount
		logging.Debugf("DMM JSON-LD: Found rating: %.1f/10 (%d votes)", ratingValue, ratingCount)
	}

	fieldCount := len(metadata)
	if fieldCount > 0 {
		fields := make([]string, 0, fieldCount)
		for k := range metadata {
			fields = append(fields, k)
		}
		logging.Debugf("DMM JSON-LD: Extracted %d metadata fields: %v", fieldCount, fields)
	}

	return metadata
}

func getStringFromMetadata(metadata map[string]any, key string) string {
	if val, ok := metadata[key]; ok {
		if strVal, ok := val.(string); ok {
			return strVal
		}
	}
	return ""
}

func getStringSliceFromMetadata(metadata map[string]any, key string) []string {
	if val, ok := metadata[key]; ok {
		if sliceVal, ok := val.([]string); ok {
			return sliceVal
		}
	}
	return nil
}

func getTimeFromMetadata(metadata map[string]any, key string) *time.Time {
	if val, ok := metadata[key]; ok {
		if timeVal, ok := val.(*time.Time); ok {
			return timeVal
		}
	}
	return nil
}

func getFloat64FromMetadata(metadata map[string]any, key string) float64 {
	if val, ok := metadata[key]; ok {
		switch v := val.(type) {
		case float64:
			return v
		case int:
			return float64(v)
		case string:
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return f
			}
		}
	}
	return 0
}

func getIntFromMetadata(metadata map[string]any, key string) int {
	if val, ok := metadata[key]; ok {
		switch v := val.(type) {
		case int:
			return v
		case float64:
			return int(v)
		case string:
			if i, err := strconv.Atoi(v); err == nil {
				return i
			}
		}
	}
	return 0
}
