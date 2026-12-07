package batch

import (
	"fmt"

	"github.com/javinizer/javinizer-go/internal/poster"
	"github.com/javinizer/javinizer-go/internal/worker/resultstore"
)

type movieResultFinder interface {
	FindMovieResultForMovieID(movieID string) (*resultstore.MovieResult, error)
}

func resolvePosterID(lookup movieResultFinder, movieID string) (string, error) {
	posterID := movieID
	movieResult, _ := lookup.FindMovieResultForMovieID(movieID)
	if movieResult != nil && movieResult.Movie != nil && movieResult.Movie.ID != "" {
		posterID = movieResult.Movie.ID
	}
	if !poster.IsSafePosterFileID(posterID) {
		return "", fmt.Errorf("invalid movie ID for poster operation")
	}
	return posterID, nil
}
