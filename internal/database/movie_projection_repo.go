package database

import (
	"context"
	"sort"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
)

const projectionQueryVariableLimit = 30000

func projectionIDs(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	sort.Strings(result)
	return result
}

// FindAuthoritativeProjections loads movie cast projections in bounded query phases.
func (r *MovieRepository) FindAuthoritativeProjections(ctx context.Context, contentIDs, canonicalIDs []string) (*AuthoritativeMovieProjection, error) {
	projection := &AuthoritativeMovieProjection{
		ByContentID:           make(map[string]*models.Movie),
		ByCanonicalID:         make(map[string]*models.Movie),
		AmbiguousCanonicalIDs: make(map[string]struct{}),
	}
	contentIDs = projectionIDs(contentIDs)
	canonicalIDs = projectionIDs(canonicalIDs)
	if len(contentIDs) == 0 && len(canonicalIDs) == 0 {
		return projection, ctx.Err()
	}

	type lookup struct {
		value     string
		canonical bool
	}
	lookups := make([]lookup, 0, len(contentIDs)+len(canonicalIDs))
	for _, id := range contentIDs {
		lookups = append(lookups, lookup{value: id})
	}
	for _, id := range canonicalIDs {
		lookups = append(lookups, lookup{value: id, canonical: true})
	}
	canonicalIDSet := make(map[string]struct{}, len(canonicalIDs))
	for _, id := range canonicalIDs {
		canonicalIDSet[id] = struct{}{}
	}
	moviesByContentID := make(map[string]models.Movie)
	if err := forEachChunk(lookups, projectionQueryVariableLimit, func(chunk []lookup) error {
		contentChunk, canonicalChunk := make([]string, 0), make([]string, 0)
		for _, item := range chunk {
			if item.canonical {
				canonicalChunk = append(canonicalChunk, item.value)
			} else {
				contentChunk = append(contentChunk, item.value)
			}
		}
		query := r.GetDB().WithContext(ctx).Order("content_id ASC")
		switch {
		case len(contentChunk) > 0 && len(canonicalChunk) > 0:
			query = query.Where("content_id IN ? OR id IN ?", contentChunk, canonicalChunk)
		case len(contentChunk) > 0:
			query = query.Where("content_id IN ?", contentChunk)
		case len(canonicalChunk) > 0:
			query = query.Where("id IN ?", canonicalChunk)
		}
		movies, err := findAll[models.Movie](query, "find", "authoritative movie projections")
		if err != nil {
			return err
		}
		for i := range movies {
			moviesByContentID[movies[i].ContentID] = movies[i]
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	foundContentIDs := make([]string, 0, len(moviesByContentID))
	for contentID := range moviesByContentID {
		foundContentIDs = append(foundContentIDs, contentID)
	}
	sort.Strings(foundContentIDs)
	creditsByMovie := make(map[string][]models.MovieCredit)
	actressIDs := make(map[uint]struct{})
	if err := forEachChunk(foundContentIDs, projectionQueryVariableLimit, func(chunk []string) error {
		credits, err := findAll[models.MovieCredit](
			r.GetDB().WithContext(ctx).Where("movie_content_id IN ? AND suppressed = ?", chunk, false).Order("movie_content_id ASC, order_index ASC, id ASC"),
			"list", "authoritative movie projection credits",
		)
		if err != nil {
			return err
		}
		for i := range credits {
			creditsByMovie[credits[i].MovieContentID] = append(creditsByMovie[credits[i].MovieContentID], credits[i])
			actressIDs[credits[i].ActressID] = struct{}{}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	orderedActressIDs := make([]uint, 0, len(actressIDs))
	for id := range actressIDs {
		orderedActressIDs = append(orderedActressIDs, id)
	}
	sort.Slice(orderedActressIDs, func(i, j int) bool { return orderedActressIDs[i] < orderedActressIDs[j] })
	actressesByID := make(map[uint]models.Actress, len(orderedActressIDs))
	if err := forEachChunk(orderedActressIDs, projectionQueryVariableLimit, func(chunk []uint) error {
		actresses, err := findAll[models.Actress](r.GetDB().WithContext(ctx).Where("id IN ?", chunk).Order("id ASC"), "list", "authoritative movie projection actresses")
		if err != nil {
			return err
		}
		for i := range actresses {
			actressesByID[actresses[i].ID] = actresses[i]
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	canonicalOwners := make(map[string][]string, len(canonicalIDs))
	for _, contentID := range foundContentIDs {
		movie := moviesByContentID[contentID]
		if _, requested := canonicalIDSet[movie.ID]; requested && movie.ID != "" {
			canonicalOwners[movie.ID] = append(canonicalOwners[movie.ID], contentID)
		}
		credits := creditsByMovie[contentID]
		movie.Credits = make([]models.MovieCredit, len(credits))
		movie.Actresses = make([]models.Actress, 0, len(credits))
		for i := range credits {
			movie.Credits[i] = credits[i]
			if actress, ok := actressesByID[credits[i].ActressID]; ok {
				identity := actress
				movie.Credits[i].Actress = &identity
				if identity.Verified || !identity.AmbiguityQuarantined {
					movie.Actresses = append(movie.Actresses, identity)
				}
			}
		}
		movieCopy := movie
		projection.ByContentID[movie.ContentID] = &movieCopy
	}
	for canonicalID, owners := range canonicalOwners {
		if len(owners) == 1 {
			projection.ByCanonicalID[canonicalID] = projection.ByContentID[owners[0]]
		} else {
			projection.AmbiguousCanonicalIDs[canonicalID] = struct{}{}
		}
	}
	return projection, nil
}

var _ MovieProjectionRepositoryInterface = (*MovieRepository)(nil)
