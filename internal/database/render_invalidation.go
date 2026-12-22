package database

import (
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

type capturedMovieRender struct {
	projection         movieRenderInputs
	renderGeneration   int64
	openCollisionCount int64
}

type movieRenderSnapshot map[string]capturedMovieRender

func sortedUniqueStrings(values []string, trim bool) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if trim {
			value = strings.TrimSpace(value)
		}
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func uniqueContentIDs(contentIDs []string) []string {
	return sortedUniqueStrings(contentIDs, false)
}

func movieContentIDsForActressesTx(tx *gorm.DB, actressIDs ...uint) ([]string, error) {
	if len(actressIDs) == 0 {
		return nil, nil
	}
	var contentIDs []string
	if err := tx.Raw(`
SELECT movie_content_id
FROM movie_credits
WHERE actress_id IN ?
UNION
SELECT movie_content_id
FROM movie_actresses
WHERE actress_id IN ?
  AND movie_content_id IS NOT NULL`, actressIDs, actressIDs).Scan(&contentIDs).Error; err != nil {
		return nil, wrapDBErr("snapshot render", "movies for actresses", err)
	}
	return uniqueContentIDs(contentIDs), nil
}

func movieContentIDForCreditTx(tx *gorm.DB, creditID uint) (string, error) {
	var contentID string
	if err := tx.Model(&models.MovieCredit{}).Where("id = ?", creditID).Pluck("movie_content_id", &contentID).Error; err != nil {
		return "", err
	}
	if contentID == "" {
		return "", fmt.Errorf("movie credit %d: %w", creditID, ErrNotFound)
	}
	return contentID, nil
}

func loadMovieRenderStateTx(tx *gorm.DB, contentID, op string) (*models.Movie, int64, bool, error) {
	movie, err := loadMovieWithCreditsTx(tx, contentID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, 0, false, nil
	}
	if err != nil {
		return nil, 0, false, wrapDBErr(op, fmt.Sprintf("movie %s", contentID), err)
	}
	movie = movie.Clone()
	var openCollisionCount int64
	if err := tx.Model(&models.CreditCollision{}).Where("movie_content_id = ? AND status = ?", contentID, models.CollisionStatusOpen).Count(&openCollisionCount).Error; err != nil {
		return nil, 0, false, wrapDBErr(op+" eligibility", fmt.Sprintf("movie %s", contentID), err)
	}
	return movie, openCollisionCount, true, nil
}

func captureMovieRenderSnapshotsTx(tx *gorm.DB, contentIDs []string) (movieRenderSnapshot, error) {
	snapshots := make(movieRenderSnapshot, len(contentIDs))
	for _, contentID := range uniqueContentIDs(contentIDs) {
		movie, openCollisionCount, found, err := loadMovieRenderStateTx(tx, contentID, "snapshot render")
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		snapshots[contentID] = capturedMovieRender{
			projection: artifactRenderProjection(movie), renderGeneration: movie.RenderGeneration, openCollisionCount: openCollisionCount,
		}
	}
	return snapshots, nil
}

func invalidateChangedMovieRenderInputsTx(tx *gorm.DB, before movieRenderSnapshot, contentIDs []string) error {
	for _, contentID := range uniqueContentIDs(contentIDs) {
		previous, ok := before[contentID]
		if !ok {
			continue
		}
		after, openCollisionCount, found, err := loadMovieRenderStateTx(tx, contentID, "reload render")
		if err != nil {
			return err
		}
		if !found {
			continue
		}
		if !reflect.DeepEqual(previous.projection, artifactRenderProjection(after)) || previous.openCollisionCount != openCollisionCount {
			beforeMovie := &models.Movie{ContentID: contentID, RenderGeneration: previous.renderGeneration}
			if err := invalidateMovieRenderGenerationTx(tx, beforeMovie, after); err != nil {
				return err
			}
		}
	}
	return nil
}

func mutateMovieRenderInputsTx(tx *gorm.DB, contentIDs []string, mutate func() error) error {
	contentIDs = uniqueContentIDs(contentIDs)
	before, err := captureMovieRenderSnapshotsTx(tx, contentIDs)
	if err != nil {
		return err
	}
	if err := mutate(); err != nil {
		return err
	}
	return invalidateChangedMovieRenderInputsTx(tx, before, contentIDs)
}
