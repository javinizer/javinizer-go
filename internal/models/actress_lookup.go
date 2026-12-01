package models

import "context"

// ActressDMMIDLookup finds a stored actress by DMM actress ID. Scrapers use it
// to reuse a known actress thumbnail instead of probing for one.
type ActressDMMIDLookup interface {
	FindByDMMID(ctx context.Context, dmmID int) (*Actress, error)
}
