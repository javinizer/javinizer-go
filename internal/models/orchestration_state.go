package models

// OrchestrationState groups the orchestration-metadata fields shared across MovieResult consumers.
type OrchestrationState struct {
	DisplayTitleApplied    bool    `json:"display_title_applied,omitempty"`
	PosterGenerated        bool    `json:"poster_generated,omitempty"`
	Persisted              bool    `json:"persisted,omitempty"`
	PosterError            *string `json:"poster_error,omitempty"`
	TranslationWarning     *string `json:"translation_warning,omitempty"`
	TranslationWarningCode string  `json:"translation_warning_code,omitempty"`
}

// Clone returns a deep copy of the OrchestrationState.
func (o *OrchestrationState) Clone() OrchestrationState {
	if o == nil {
		return OrchestrationState{}
	}
	cpy := *o
	if o.PosterError != nil {
		s := *o.PosterError
		cpy.PosterError = &s
	}
	if o.TranslationWarning != nil {
		s := *o.TranslationWarning
		cpy.TranslationWarning = &s
	}
	return cpy
}
