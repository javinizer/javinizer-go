package models

// UnknownActressMode determines how to handle unknown actresses during metadata processing.
type UnknownActressMode string

const (
	// UnknownActressModeSkip skips unknown actresses.
	UnknownActressModeSkip UnknownActressMode = "skip"
	// UnknownActressModeFallback uses fallback processing for unknown actresses.
	UnknownActressModeFallback UnknownActressMode = "fallback"
)
