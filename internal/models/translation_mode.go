package models

// DeepLMode represents the API mode for DeepL translation.
type DeepLMode string

const (
	// DeepLModeFree uses the free DeepL API endpoint.
	DeepLModeFree DeepLMode = "free"
	// DeepLModePro uses the professional DeepL API endpoint.
	DeepLModePro DeepLMode = "pro"
)

// GoogleMode represents the API mode for Google Translate.
type GoogleMode string

const (
	// GoogleModeFree uses the free Google Translate API.
	GoogleModeFree GoogleMode = "free"
	// GoogleModePaid uses the paid Google Cloud Translation API.
	GoogleModePaid GoogleMode = "paid"
)
