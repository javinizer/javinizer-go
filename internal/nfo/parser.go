package nfo

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/javinizer/javinizer-go/internal/scraperutil"
	"github.com/spf13/afero"
)

// ParseResult contains the parsed NFO data and any warnings
type ParseResult struct {
	Movie    *models.Movie
	Warnings []string
	Source   string
	NFOTitle string
}

const maxNFOSize = 1 << 20

// ParseNFO parses a Kodi-compatible NFO file into a models.Movie struct Uses streaming XML parsing with a size limit to prevent memory exhaustion.
func ParseNFO(fs afero.Fs, filePath string) (*ParseResult, error) {
	f, err := fs.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read NFO file: %w", err)
	}
	defer func() { _ = f.Close() }()

	limited := &io.LimitedReader{R: f, N: maxNFOSize}

	decoder := xml.NewDecoder(limited)
	var nfoMovie Movie
	if err := decoder.Decode(&nfoMovie); err != nil {
		if (err == io.EOF || err == io.ErrUnexpectedEOF) && limited.N == 0 {
			var extra [1]byte
			if n, _ := f.Read(extra[:]); n > 0 {
				return nil, fmt.Errorf("NFO file exceeds maximum size of %d bytes", maxNFOSize)
			}
		}
		return nil, fmt.Errorf("failed to parse NFO XML: %w", err)
	}

	movie, warnings := nfoToMovie(&nfoMovie)

	return &ParseResult{
		Movie:    movie,
		Warnings: warnings,
		Source:   filePath,
		NFOTitle: nfoMovie.Title,
	}, nil
}

func resolveNFOIDs(nfo *Movie) (id, contentID string) {
	id = nfo.ID

	for _, uid := range nfo.UniqueID {
		if uid.Type == "contentid" && uid.Value != "" {
			contentID = uid.Value
			break
		}
	}

	if contentID == "" && id != "" {
		contentID = id
	}

	return id, contentID
}

func resolveNFORatings(nfo *Movie) (score float64, votes int) {
	if len(nfo.Ratings.Rating) == 0 {
		return 0, 0
	}

	var rating *rating
	for i := range nfo.Ratings.Rating {
		if nfo.Ratings.Rating[i].Default {
			rating = &nfo.Ratings.Rating[i]
			break
		}
	}
	if rating == nil {
		rating = &nfo.Ratings.Rating[0]
	}

	return rating.Value, rating.Votes
}

func resolveNFOMedia(nfo *Movie) (coverURL string, screenshots []string) {
	for _, thumb := range nfo.Thumb {
		if thumb.Aspect == "poster" && thumb.Value != "" {
			coverURL = thumb.Value
			break
		}
	}
	if coverURL == "" {
		for _, thumb := range nfo.Thumb {
			if thumb.Value != "" {
				coverURL = thumb.Value
				break
			}
		}
	}

	if nfo.Fanart != nil && len(nfo.Fanart.Thumbs) > 0 {
		screenshots = make([]string, 0, len(nfo.Fanart.Thumbs))
		for _, thumb := range nfo.Fanart.Thumbs {
			if thumb.Value != "" {
				screenshots = append(screenshots, thumb.Value)
			}
		}
	}

	return coverURL, screenshots
}

func nfoToMovie(nfo *Movie) (*models.Movie, []string) {
	var warnings []string

	movie := &models.Movie{
		Title:         nfo.Title,
		OriginalTitle: nfo.OriginalTitle,
		Description:   nfo.Plot,
		Director:      nfo.Director,
		Maker:         nfo.Maker,
		Label:         nfo.Label,
		Series:        string(nfo.Set),
		Runtime:       nfo.Runtime,
		ReleaseYear:   nfo.Year,
	}

	if movie.Maker == "" && nfo.Studio != "" {
		movie.Maker = nfo.Studio
	}

	movie.ID, movie.ContentID = resolveNFOIDs(nfo)

	dateStr := nfo.ReleaseDate
	if dateStr == "" {
		dateStr = nfo.Premiered
	}
	if dateStr != "" {
		if parsedDate, err := parseDate(dateStr); err == nil {
			movie.ReleaseDate = &parsedDate
			if movie.ReleaseYear == 0 {
				movie.ReleaseYear = parsedDate.Year()
			}
		} else {
			warnings = append(warnings, fmt.Sprintf("failed to parse date %q: %v", dateStr, err))
		}
	}

	movie.RatingScore, movie.RatingVotes = resolveNFORatings(nfo)

	if len(nfo.Actors) > 0 {
		movie.Actresses = make([]models.Actress, 0, len(nfo.Actors))
		for _, actor := range nfo.Actors {
			actress := parseActorToActress(actor)
			movie.Actresses = append(movie.Actresses, actress)
		}
	}

	if len(nfo.Genres) > 0 {
		movie.Genres = make([]models.Genre, 0, len(nfo.Genres))
		genreMap := make(map[string]bool)
		for _, genreName := range nfo.Genres {
			genreName = strings.TrimSpace(genreName)
			if genreName != "" && !genreMap[genreName] {
				movie.Genres = append(movie.Genres, models.Genre{Name: genreName})
				genreMap[genreName] = true
			}
		}
	}

	coverURL, screenshots := resolveNFOMedia(nfo)
	movie.Poster.CoverURL = coverURL
	movie.Screenshots = screenshots

	if nfo.Trailer != "" {
		movie.TrailerURL = nfo.Trailer
	}

	if nfo.OriginalPath != "" {
		movie.OriginalFileName = nfo.OriginalPath
	}

	links := make([][]models.ActorPresentationLink, len(nfo.Actors))
	for i, actor := range nfo.Actors {
		for _, link := range actor.PresentationLinks {
			links[i] = append(links[i], models.ActorPresentationLink{Version: link.Version, Selection: link.Selection, MovieContentID: link.MovieContentID, CreditID: link.CreditID})
		}
	}
	movie.SetNFOActorLinks(links)

	movie.SourceName = "nfo"

	return movie, warnings
}

func parseActorToActress(actor actor) models.Actress {
	actress := models.Actress{
		ThumbURL: actor.Thumb,
	}

	nameHasJapanese := scraperutil.HasJapanese(actor.Name)
	altNameHasJapanese := scraperutil.HasJapanese(actor.AltName)
	roleHasJapanese := actor.Role != "" && scraperutil.HasJapanese(actor.Role)

	if actor.AltName != "" && !altNameHasJapanese {
		firstName, lastName := models.SplitFullName(actor.AltName)
		actress.FirstName = firstName
		actress.LastName = lastName
	} else if actor.Name != "" && !nameHasJapanese {
		firstName, lastName := models.SplitFullName(actor.Name)
		actress.FirstName = firstName
		actress.LastName = lastName
	}

	if roleHasJapanese {
		actress.JapaneseName = actor.Role
	} else if altNameHasJapanese {
		actress.JapaneseName = actor.AltName
	} else if nameHasJapanese {
		actress.JapaneseName = actor.Name
	}

	return actress
}

func parseDate(dateStr string) (time.Time, error) {
	dateStr = strings.TrimSpace(dateStr)
	if dateStr == "" {
		return time.Time{}, fmt.Errorf("empty date string")
	}

	if t, err := time.Parse(time.RFC3339, dateStr); err == nil {
		return t, nil
	}

	formats := []string{
		"2006-01-02",
		"2006/01/02",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05Z",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05-07:00",
		"02-01-2006",
		"01/02/2006",
	}

	for _, format := range formats {
		if t, err := time.Parse(format, dateStr); err == nil {
			return t, nil
		}
	}

	return time.Time{}, fmt.Errorf("unable to parse date %q with known formats", dateStr)
}
