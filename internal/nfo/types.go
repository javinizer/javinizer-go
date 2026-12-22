package nfo

import (
	"encoding/xml"
)

// Movie represents a Kodi-compatible NFO movie structure
type Movie struct {
	XMLName xml.Name `xml:"movie"`

	Title         string `xml:"title,omitempty"`
	OriginalTitle string `xml:"originaltitle,omitempty"`
	SortTitle     string `xml:"sorttitle,omitempty"`

	ID       string     `xml:"id,omitempty"`
	UniqueID []uniqueID `xml:"uniqueid,omitempty"`

	Plot    string `xml:"plot,omitempty"`
	Outline string `xml:"outline,omitempty"`
	Tagline string `xml:"tagline,omitempty"`

	Runtime     int    `xml:"runtime,omitempty"`
	Year        int    `xml:"year,omitempty"`
	ReleaseDate string `xml:"releasedate,omitempty"`
	Premiered   string `xml:"premiered,omitempty"`

	Ratings ratings `xml:"ratings,omitempty"`

	Director string  `xml:"director,omitempty"`
	Actors   []actor `xml:"actor,omitempty"`
	Credits  string  `xml:"credits,omitempty"`

	Studio string    `xml:"studio,omitempty"`
	Maker  string    `xml:"maker,omitempty"`
	Label  string    `xml:"label,omitempty"`
	Set    SetString `xml:"set,omitempty"`

	Genres []string `xml:"genre,omitempty"`
	Tags   []string `xml:"tag,omitempty"`

	Thumb   []Thumb `xml:"thumb,omitempty"`
	Fanart  *fanart `xml:"fanart,omitempty"`
	Trailer string  `xml:"trailer,omitempty"`

	FileInfo     *fileInfo `xml:"fileinfo,omitempty"`
	OriginalPath string    `xml:"originalpath,omitempty"`
}

type uniqueID struct {
	Type    string `xml:"type,attr"`
	Default bool   `xml:"default,attr,omitempty"`
	Value   string `xml:",chardata"`
}

type ratings struct {
	Rating []rating `xml:"rating,omitempty"`
}

type rating struct {
	Name    string  `xml:"name,attr,omitempty"`
	Max     int     `xml:"max,attr,omitempty"`
	Default bool    `xml:"default,attr,omitempty"`
	Value   float64 `xml:"value"`
	Votes   int     `xml:"votes,omitempty"`
}

type actor struct {
	PresentationLinks []actorPresentationLink `xml:"javinizer-credit,omitempty"`
	Name              string                  `xml:"name"`
	AltName           string                  `xml:"altname,omitempty"`
	Role              string                  `xml:"role,omitempty"`
	Order             int                     `xml:"order,omitempty"`
	Thumb             string                  `xml:"thumb,omitempty"`
}

type actorPresentationLink struct {
	Version        string `xml:"version,attr"`
	Selection      string `xml:"selection,attr,omitempty"`
	MovieContentID string `xml:"movie,attr"`
	CreditID       string `xml:"credit,attr"`
}

// Thumb represents a thumbnail/poster image
type Thumb struct {
	Aspect  string `xml:"aspect,attr,omitempty"`
	Preview string `xml:"preview,attr,omitempty"`
	Value   string `xml:",chardata"`
}

type fanart struct {
	Thumbs []Thumb `xml:"thumb,omitempty"`
}

type fileInfo struct {
	StreamDetails *streamDetails `xml:"streamdetails,omitempty"`
}

type streamDetails struct {
	Video    []videoStream    `xml:"video,omitempty"`
	Audio    []audioStream    `xml:"audio,omitempty"`
	Subtitle []subtitleStream `xml:"subtitle,omitempty"`
}

type videoStream struct {
	Codec             string  `xml:"codec,omitempty"`
	Aspect            float64 `xml:"aspect,omitempty"`
	Width             int     `xml:"width,omitempty"`
	Height            int     `xml:"height,omitempty"`
	DurationInSeconds int     `xml:"durationinseconds,omitempty"`
	StereoMode        string  `xml:"stereomode,omitempty"`
}

type audioStream struct {
	Codec    string `xml:"codec,omitempty"`
	Language string `xml:"language,omitempty"`
	Channels int    `xml:"channels,omitempty"`
}

type subtitleStream struct {
	Language string `xml:"language,omitempty"`
}
