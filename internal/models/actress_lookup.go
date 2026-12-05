package models

import "context"

// ActressDMMIDLookup finds a stored actress by DMM actress ID. Scrapers use it
// to reuse a known actress thumbnail instead of probing for one. An unknown ID
// returns (nil, nil); an error means the lookup itself failed.
type ActressDMMIDLookup interface {
	FindByDMMID(ctx context.Context, dmmID int) (*Actress, error)
}
