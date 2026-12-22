package translation

import "fmt"

type translationErrorKind string

const (
	// TranslationErrorParse indicates the provider response could not be parsed.
	TranslationErrorParse translationErrorKind = "parse_error"

	// TranslationErrorCountMismatch indicates the provider returned a different number of translations than the number of input texts.
	TranslationErrorCountMismatch translationErrorKind = "count_mismatch"

	// TranslationErrorHTTPStatus indicates the provider returned a non-2xx HTTP status code.
	TranslationErrorHTTPStatus translationErrorKind = "http_status"

	// TranslationErrorProvider indicates a generic provider-level failure that does not fit other categories.
	TranslationErrorProvider translationErrorKind = "provider_error"
)

type translationError struct {
	Kind       translationErrorKind
	StatusCode int
	Message    string
	Cause      error
}

func (e *translationError) Error() string {
	if e == nil {
		return ""
	}
	msg := e.Message
	if msg == "" {
		msg = string(e.Kind)
	}
	if e.StatusCode > 0 {
		return fmt.Sprintf("%s (status %d)", msg, e.StatusCode)
	}
	return msg
}

func (e *translationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}
