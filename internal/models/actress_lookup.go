package models

import "context"

// ActressDMMIDLookup finds a stored actress by DMM actress ID.
type ActressDMMIDLookup interface {
	FindByDMMID(ctx context.Context, dmmID int) (*Actress, error)
}
