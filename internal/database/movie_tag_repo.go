package database

import (
	"context"
	"fmt"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// MovieTagRepository persists movie-to-tag associations in the database.
type MovieTagRepository struct {
	db *DB
}

type movieTagKey struct {
	canonical string
	legacy    string
	found     bool
}

const canonicalMovieTagsSQL = `
SELECT keeper.id, grouped.movie_id, keeper.tag, keeper.created_at
FROM movie_tags keeper
JOIN (
	SELECT MIN(resolved.id) AS id, resolved.movie_id, resolved.tag
	FROM (
		SELECT mt.id,
			CASE
				WHEN EXISTS (SELECT 1 FROM movies exact_movie WHERE exact_movie.content_id = mt.movie_id) THEN mt.movie_id
				WHEN 1 = (
					SELECT COUNT(*)
					FROM movies mapped
					WHERE mapped.id = mt.movie_id
						AND mapped.id IS NOT NULL AND mapped.id <> ''
						AND mapped.content_id IS NOT NULL AND mapped.content_id <> ''
				) THEN (
					SELECT mapped.content_id
					FROM movies mapped
					WHERE mapped.id = mt.movie_id
						AND mapped.id IS NOT NULL AND mapped.id <> ''
						AND mapped.content_id IS NOT NULL AND mapped.content_id <> ''
				)
				ELSE mt.movie_id
			END AS movie_id,
			mt.tag
		FROM movie_tags mt
	) resolved
	GROUP BY resolved.movie_id, resolved.tag
) grouped ON grouped.id = keeper.id`

// NewMovieTagRepository returns a MovieTagRepository backed by db.
func NewMovieTagRepository(db *DB) *MovieTagRepository {
	return &MovieTagRepository{db: db}
}

func resolveMovieTagKey(tx *gorm.DB, supplied string) (movieTagKey, error) {
	if supplied == "" {
		return movieTagKey{canonical: supplied}, nil
	}
	type candidate struct {
		ContentID  string
		Legacy     string
		Precedence int
	}
	var matches []candidate
	err := tx.Raw(`SELECT m.content_id,
		CASE
			WHEN m.id IS NOT NULL AND m.id <> '' AND m.id <> m.content_id
				AND NOT EXISTS (SELECT 1 FROM movies collision WHERE collision.content_id = m.id)
				AND 1 = (
					SELECT COUNT(*) FROM movies owner
					WHERE owner.id = m.id
						AND owner.id IS NOT NULL AND owner.id <> ''
						AND owner.content_id IS NOT NULL AND owner.content_id <> ''
				)
			THEN m.id ELSE ''
		END AS legacy,
		CASE WHEN m.content_id = ? THEN 0 ELSE 1 END AS precedence
		FROM movies m
		WHERE m.content_id = ?
			OR (m.id = ? AND m.id IS NOT NULL AND m.id <> '' AND m.content_id IS NOT NULL AND m.content_id <> '')
		ORDER BY precedence ASC, m.content_id ASC
		LIMIT 2`, supplied, supplied, supplied).Scan(&matches).Error
	if err != nil {
		return movieTagKey{}, err
	}
	if len(matches) == 0 {
		return movieTagKey{canonical: supplied}, nil
	}
	if matches[0].Precedence == 0 {
		return movieTagKey{canonical: matches[0].ContentID, legacy: matches[0].Legacy, found: true}, nil
	}
	if len(matches) > 1 {
		return movieTagKey{}, fmt.Errorf("movie display ID %q is ambiguous", supplied)
	}
	return movieTagKey{canonical: matches[0].ContentID, legacy: matches[0].Legacy, found: true}, nil
}

func normalizeMovieTagKeyTx(tx *gorm.DB, key movieTagKey) error {
	if key.legacy == "" || key.legacy == key.canonical {
		return nil
	}
	if err := tx.Exec(`DELETE FROM movie_tags
		WHERE movie_id = ? AND EXISTS (
			SELECT 1 FROM movie_tags canonical
			WHERE canonical.movie_id = ? AND canonical.tag = movie_tags.tag
		)`, key.legacy, key.canonical).Error; err != nil {
		return err
	}
	return tx.Model(&models.MovieTag{}).Where("movie_id = ?", key.legacy).Update("movie_id", key.canonical).Error
}

func invalidateMovieTagRenderTx(tx *gorm.DB, movieID string) error {
	result := tx.Model(&models.Movie{}).Where("content_id = ?", movieID).Updates(map[string]any{
		"render_dirty": true, "render_generation": gorm.Expr("render_generation + 1"),
	})
	if result.Error != nil {
		return wrapDBErr("invalidate render", fmt.Sprintf("movie %s after tag mutation", movieID), result.Error)
	}
	if result.RowsAffected != 1 {
		return wrapDBErr("invalidate render", fmt.Sprintf("movie %s after tag mutation", movieID), gorm.ErrRecordNotFound)
	}
	return nil
}

func (r *MovieTagRepository) mutateWithKey(ctx context.Context, supplied string, beforeNormalize func(*gorm.DB, movieTagKey) (bool, error), mutation func(*gorm.DB, string) (bool, error)) error {
	return retryTx(r.db, ctx, func(tx *gorm.DB) error {
		key, err := resolveMovieTagKey(tx, supplied)
		if err != nil {
			return wrapDBErr("resolve", fmt.Sprintf("movie tag key %s", supplied), err)
		}
		var skip bool
		if beforeNormalize != nil {
			skip, err = beforeNormalize(tx, key)
			if err != nil {
				return err
			}
		}
		if err := normalizeMovieTagKeyTx(tx, key); err != nil {
			return wrapDBErr("normalize", fmt.Sprintf("movie tag key %s", supplied), err)
		}
		if skip {
			return nil
		}
		changed, err := mutation(tx, key.canonical)
		if err != nil || !changed || !key.found {
			return err
		}
		return invalidateMovieTagRenderTx(tx, key.canonical)
	})
}

func (r *MovieTagRepository) mutate(ctx context.Context, supplied string, mutation func(*gorm.DB, string) (bool, error)) error {
	return r.mutateWithKey(ctx, supplied, nil, mutation)
}

// AddTag associates tag with the movie identified by movieID.
func (r *MovieTagRepository) AddTag(ctx context.Context, movieID, tag string) error {
	return r.mutateWithKey(ctx, movieID, func(tx *gorm.DB, key movieTagKey) (bool, error) {
		if key.legacy == "" {
			return false, nil
		}
		var legacyMatch int64
		if err := tx.Model(&models.MovieTag{}).Where("movie_id = ? AND tag = ?", key.legacy, tag).Count(&legacyMatch).Error; err != nil {
			return false, wrapDBErr("find", fmt.Sprintf("legacy tag %s for movie %s", tag, movieID), err)
		}
		return legacyMatch != 0, nil
	}, func(tx *gorm.DB, canonical string) (bool, error) {
		if err := tx.Create(&models.MovieTag{MovieID: canonical, Tag: tag}).Error; err != nil {
			return false, wrapDBErr("create", fmt.Sprintf("tag %s for movie %s", tag, movieID), err)
		}
		return true, nil
	})
}

// RemoveTag deletes the association between movieID and tag.
func (r *MovieTagRepository) RemoveTag(ctx context.Context, movieID, tag string) error {
	return r.mutate(ctx, movieID, func(tx *gorm.DB, canonical string) (bool, error) {
		result := tx.Where("movie_id = ? AND tag = ?", canonical, tag).Delete(&models.MovieTag{})
		if result.Error != nil {
			return false, wrapDBErr("delete", fmt.Sprintf("tag %s for movie %s", tag, movieID), result.Error)
		}
		return result.RowsAffected != 0, nil
	})
}

// RemoveAllTags deletes every tag associated with the given movieID.
func (r *MovieTagRepository) RemoveAllTags(ctx context.Context, movieID string) error {
	return r.mutate(ctx, movieID, func(tx *gorm.DB, canonical string) (bool, error) {
		result := tx.Where("movie_id = ?", canonical).Delete(&models.MovieTag{})
		if result.Error != nil {
			return false, wrapDBErr("delete", fmt.Sprintf("tags for movie %s", movieID), result.Error)
		}
		return result.RowsAffected != 0, nil
	})
}

func (r *MovieTagRepository) canonicalKey(ctx context.Context, supplied string) (string, error) {
	key, err := resolveMovieTagKey(r.db.WithContext(ctx), supplied)
	if err != nil {
		return "", wrapDBErr("resolve", fmt.Sprintf("movie tag key %s", supplied), err)
	}
	return key.canonical, nil
}

func scanCanonicalMovieTags[T any](db *gorm.DB, selectCols, suffix, entity string, args ...any) ([]T, error) {
	out := make([]T, 0)
	query := "SELECT " + selectCols + " FROM (" + canonicalMovieTagsSQL + ") " + suffix
	if err := db.Raw(query, args...).Scan(&out).Error; err != nil {
		return nil, wrapDBErr("find", entity, err)
	}
	return out, nil
}

func appendMovieTagsByMovie(dst map[string][]string, tags []models.MovieTag) {
	for _, mt := range tags {
		dst[mt.MovieID] = append(dst[mt.MovieID], mt.Tag)
	}
}

// GetTagsForMovie returns the tags associated with movieID, ordered by name.
func (r *MovieTagRepository) GetTagsForMovie(ctx context.Context, movieID string) ([]string, error) {
	canonical, err := r.canonicalKey(ctx, movieID)
	if err != nil {
		return nil, err
	}
	return scanCanonicalMovieTags[string](r.db.WithContext(ctx), "tag", "WHERE movie_id = ? ORDER BY tag ASC", fmt.Sprintf("tags for movie %s", movieID), canonical)
}

// GetMoviesWithTag returns the IDs of movies associated with tag, ordered by movie ID.
func (r *MovieTagRepository) GetMoviesWithTag(ctx context.Context, tag string) ([]string, error) {
	return scanCanonicalMovieTags[string](r.db.WithContext(ctx), "movie_id", "WHERE tag = ? ORDER BY movie_id ASC", fmt.Sprintf("movies with tag %s", tag), tag)
}

// ListTagsPaginated returns a page of movie tags ordered by movie_id.
func (r *MovieTagRepository) ListTagsPaginated(ctx context.Context, limit, offset int) ([]models.MovieTag, error) {
	return scanCanonicalMovieTags[models.MovieTag](r.db.WithContext(ctx), "id, movie_id, tag, created_at", "ORDER BY movie_id ASC, tag ASC LIMIT ? OFFSET ?", "movie tags", limit, offset)
}

// ListAll loads all movie tags into a movie_id→[]tag map.
func (r *MovieTagRepository) ListAll(ctx context.Context) (map[string][]string, error) {
	movieTags, err := scanCanonicalMovieTags[models.MovieTag](r.db.WithContext(ctx), "id, movie_id, tag, created_at", "ORDER BY movie_id ASC, tag ASC", "movie tags")
	if err != nil {
		return nil, err
	}
	result := make(map[string][]string)
	appendMovieTagsByMovie(result, movieTags)
	return result, nil
}

// ListAllChunked loads all movie tags into a movie_id→[]tag map using chunked queries.
func (r *MovieTagRepository) ListAllChunked(ctx context.Context, chunkSize int) (map[string][]string, error) {
	if chunkSize <= 0 {
		chunkSize = 1000
	}
	result := make(map[string][]string)
	for offset := 0; ; offset += chunkSize {
		tags, err := r.ListTagsPaginated(ctx, chunkSize, offset)
		if err != nil {
			return nil, err
		}
		if len(tags) == 0 {
			break
		}
		appendMovieTagsByMovie(result, tags)
	}
	return result, nil
}

// GetUniqueTagsList returns the distinct set of all tags, ordered by name.
func (r *MovieTagRepository) GetUniqueTagsList(ctx context.Context) ([]string, error) {
	var tags []string
	err := r.db.WithContext(ctx).Model(&models.MovieTag{}).Distinct("tag").Order("tag ASC").Pluck("tag", &tags).Error
	if err != nil {
		return nil, wrapDBErr("find", "unique tags", err)
	}
	return tags, nil
}
