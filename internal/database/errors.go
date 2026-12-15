package database

import (
	"errors"
	"fmt"

	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"
)

// Sentinel errors returned by the database repository layer.
var (
	ErrNotFound                  = errors.New("record not found")
	ErrInvalidLookup             = errors.New("invalid lookup key")
	ErrInvalidActressOrder       = errors.New("invalid actress order")
	ErrDuplicateKey              = errors.New("duplicate key")
	ErrCollisionNotOpen          = errors.New("collision is not open")
	ErrActressCandidateAmbiguous = errors.New("normalized actress candidate has conflicting identities")
	ErrCandidateAlreadyVerified  = errors.New("identity is already verified")
	ErrCandidateDismissed        = errors.New("candidate is dismissed; restore it before promotion")
)

// IsNotFound reports whether err indicates a record-not-found condition.
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrNotFound) {
		return true
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true
	}
	return false
}

// IsDuplicateKey reports whether err indicates a unique/primary-key constraint violation.
func IsDuplicateKey(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrDuplicateKey) || errors.Is(err, gorm.ErrDuplicatedKey) {
		return true
	}
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
		return sqliteErr.ExtendedCode == 0 ||
			sqliteErr.ExtendedCode == sqlite3.ErrConstraintUnique ||
			sqliteErr.ExtendedCode == sqlite3.ErrConstraintPrimaryKey
	}
	return false
}

// WrapDuplicateKey wraps duplicate-key errors with ErrDuplicateKey while
// preserving original context, otherwise returns err unchanged.
func WrapDuplicateKey(err error) error {
	if !IsDuplicateKey(err) {
		return err
	}
	if errors.Is(err, ErrDuplicateKey) {
		return err
	}
	return fmt.Errorf("%w: %w", ErrDuplicateKey, err)
}
