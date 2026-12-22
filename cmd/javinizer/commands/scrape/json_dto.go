package scrape

import "github.com/javinizer/javinizer-go/internal/models"

type jsonErrorEnvelope struct {
	Kind       string `json:"kind"`
	Message    string `json:"message"`
	StatusCode int    `json:"status_code"`
	Retryable  bool   `json:"retryable"`
	Temporary  bool   `json:"temporary"`
}

type jsonErrorWrapper struct {
	Error jsonErrorEnvelope `json:"error"`
}

func scraperErrorToEnvelope(err *models.ScraperError) jsonErrorEnvelope {
	if err == nil {
		return jsonErrorEnvelope{Kind: string(models.ScraperErrorKindUnknown)}
	}
	msg := err.Message
	if msg == "" {
		msg = err.Error()
	}
	kind := err.Kind
	if kind == "" {
		kind = models.ScraperErrorKindUnknown
	}
	return jsonErrorEnvelope{
		Kind:       string(kind),
		Message:    msg,
		StatusCode: err.StatusCode,
		Retryable:  err.Retryable,
		Temporary:  err.Temporary,
	}
}

func unknownErrorEnvelope(msg string) jsonErrorWrapper {
	return jsonErrorWrapper{
		Error: jsonErrorEnvelope{
			Kind:    string(models.ScraperErrorKindUnknown),
			Message: msg,
		},
	}
}
