package models

import (
	"context"
	"errors"
	"fmt"
)

// ErrDumpMiss is returned by R18DevDumpLookup lookups when the queried ID is genuinely absent from the cached dump — as opposed to a real database error (corrupt file, schema drift, I/O failure), which is returned as a wrapped non-sentinel error.
var ErrDumpMiss = errors.New("r18.dev dump: id not found")

// ErrDumpNoDVDID is returned when the queried ID exists in the dump but the row carries no dvd_id, so dvd_id-keyed lookups can never match it.
var ErrDumpNoDVDID = fmt.Errorf("%w: row present but dvd_id is NULL", ErrDumpMiss)

// DumpMatch is one dump row matched by a display-ID query, in candidate priority order (canonical content_id first).
type DumpMatch struct {
	ContentID   string
	DVDID       string
	ReleaseDate string
	ServiceCode string
}

// DumpStats describes a locally cached r18.dev database dump.
type DumpStats struct {
	RowCount   int64  `json:"row_count"`
	SourceURL  string `json:"source_url"`
	SourceDate string `json:"source_date"`
	ImportedAt string `json:"imported_at"`
	Path       string `json:"path"`
}

// DumpNamedEntity is a maker, label, series, or category with bilingual names.
type DumpNamedEntity struct {
	NameEn string
	NameJa string
}

// DumpDirector is a director with kanji/kana/romaji names.
type DumpDirector struct {
	NameKanji  string
	NameKana   string
	NameRomaji string
}

// DumpActress is an actress record from the dump.
type DumpActress struct {
	ID         string
	NameRomaji string
	ImageURL   string
	NameKanji  string
	NameKana   string
}

// DumpMovie is a fully-resolved movie record from the local r18.dev dump.
type DumpMovie struct {
	ContentID      string
	DVDID          string
	TitleEn        string
	TitleJa        string
	CommentEn      string
	CommentJa      string
	Runtime        int
	ReleaseDate    string
	SampleURL      string
	JacketFullURL  string
	JacketThumbURL string
	GalleryFirst   string
	GalleryLast    string
	SiteID         string
	ServiceCode    string

	Maker      *DumpNamedEntity
	Label      *DumpNamedEntity
	Series     *DumpNamedEntity
	Director   *DumpDirector
	Actresses  []DumpActress
	Categories []DumpNamedEntity
	TrailerURL string
}

// R18DevDumpLookup provides local content_id <-> dvd_id resolution and full movie metadata from a cached r18.dev database dump.
type R18DevDumpLookup interface {
	LookupByDVDID(ctx context.Context, dvdID string) (contentID string, err error)

	LookupByContentID(ctx context.Context, contentID string) (dvdID string, err error)

	MatchByDisplayID(ctx context.Context, id string) ([]DumpMatch, error)

	LookupMovie(ctx context.Context, dvdID string) (*DumpMovie, error)

	Stats(ctx context.Context) (DumpStats, error)
}
