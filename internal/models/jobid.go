package models

import (
	"fmt"

	"github.com/google/uuid"
)

// JobID is a domain type for batch job identifiers.
type JobID string

// NewJobID generates a new JobID backed by a UUID.
func NewJobID() JobID {
	return JobID(uuid.New().String())
}

// ParseJobID validates and wraps an existing string as a JobID.
func ParseJobID(s string) (JobID, error) {
	if s == "" || s == "." || s == ".." {
		return "", fmt.Errorf("invalid job ID: %q", s)
	}
	if containsPathSeparator(s) {
		return "", fmt.Errorf("invalid job ID: %q: must not contain path separators", s)
	}
	return JobID(s), nil
}

// MustJobID wraps an existing string as a JobID, panicking on invalid input.
func MustJobID(s string) JobID {
	id, err := ParseJobID(s)
	if err != nil {
		panic(err)
	}
	return id
}

// String returns the underlying string value.
func (id JobID) String() string { return string(id) }

// IsZero reports whether the JobID is the zero value (empty string).
func (id JobID) IsZero() bool { return id == "" }

// Valid reports whether the JobID is non-zero and well-formed.
func (id JobID) Valid() bool {
	_, err := ParseJobID(string(id))
	return err == nil
}

// SentinelJobID returns a JobID suitable for non-batch scrape operations (single-movie API scrape/rescrape).
func SentinelJobID() JobID {
	return JobID("scrape")
}

func containsPathSeparator(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' || s[i] == '\\' {
			return true
		}
	}
	return false
}
