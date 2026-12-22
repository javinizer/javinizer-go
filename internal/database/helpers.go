package database

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"
)

func wrapDBErr(op, entity string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s %s: %w", op, entity, err)
}

func isLocked(err error) bool {
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code == sqlite3.ErrBusy || sqliteErr.Code == sqlite3.ErrLocked
	}
	var sqliteErrPtr *sqlite3.Error
	if errors.As(err, &sqliteErrPtr) && sqliteErrPtr != nil {
		return sqliteErrPtr.Code == sqlite3.ErrBusy || sqliteErrPtr.Code == sqlite3.ErrLocked
	}
	return err != nil && (strings.Contains(err.Error(), "database is locked") || strings.Contains(err.Error(), "database table is locked"))
}

const defaultLockRetries = 10

var lockRetryBaseDelay = 100 * time.Millisecond

func retryOnLocked(fn func() error) error {
	var err error
	for i := 0; i < defaultLockRetries; i++ {
		err = fn()
		if err == nil || !isLocked(err) {
			return err
		}
		time.Sleep(lockRetryBaseDelay * time.Duration(i+1))
	}
	return err
}

func raceRetryCreate(tx *gorm.DB, entity any, findExisting func(tx *gorm.DB) error) error {
	if err := tx.Create(entity).Error; err != nil {
		if IsDuplicateKey(err) {
			if findErr := findExisting(tx); findErr != nil {
				return fmt.Errorf("create duplicate key, then reload also failed: create=%w, reload=%w", err, findErr)
			}
			return nil
		}
		return err
	}
	return nil
}

type preparedMovie struct {
	movie                 *models.Movie
	genreTranslations     []models.GenreTranslationData
	actressTranslations   []models.ActressTranslationData
	actressTranslationIDs map[int]uint
}

func prepareMovieForUpsert(tx *gorm.DB, movie *models.Movie, genreTranslations []models.GenreTranslationData, actressTranslations []models.ActressTranslationData) (*preparedMovie, error) {
	if len(genreTranslations) > 0 || len(actressTranslations) > 0 {
		if len(movie.Genres) > 0 {
			var dbGenres []models.Genre
			if err := tx.Model(movie).Association("Genres").Find(&dbGenres); err != nil {
				return nil, wrapDBErr("reload genres", movie.ContentID, err)
			}
			genreByName := make(map[string]uint, len(dbGenres))
			for _, g := range dbGenres {
				genreByName[g.Name] = g.ID
			}
			for i := range movie.Genres {
				if movie.Genres[i].ID == 0 {
					if id, ok := genreByName[movie.Genres[i].Name]; ok {
						movie.Genres[i].ID = id
					}
				}
			}
		}
		if len(movie.Actresses) > 0 {
			var dbActresses []models.Actress
			if err := tx.Model(movie).Association("Actresses").Find(&dbActresses); err != nil {
				return nil, wrapDBErr("reload actresses", movie.ContentID, err)
			}
			actressByDMMID := make(map[int]uint, len(dbActresses))
			actressByComposite := make(map[string]uint, len(dbActresses))
			for _, a := range dbActresses {
				if a.DMMID > 0 {
					actressByDMMID[a.DMMID] = a.ID
				}
				key := a.FirstName + "|" + a.LastName + "|" + a.JapaneseName
				actressByComposite[key] = a.ID
			}
			for i := range movie.Actresses {
				if movie.Actresses[i].ID == 0 {
					if movie.Actresses[i].DMMID > 0 {
						if id, ok := actressByDMMID[movie.Actresses[i].DMMID]; ok {
							movie.Actresses[i].ID = id
						}
					}
					if movie.Actresses[i].ID == 0 {
						key := movie.Actresses[i].FirstName + "|" + movie.Actresses[i].LastName + "|" + movie.Actresses[i].JapaneseName
						if id, ok := actressByComposite[key]; ok {
							movie.Actresses[i].ID = id
						}
					}
				}
			}
		}
	}

	return &preparedMovie{
		movie:               movie,
		genreTranslations:   genreTranslations,
		actressTranslations: actressTranslations,
	}, nil
}

func persistTranslations(tx *gorm.DB, db *DB, pm *preparedMovie, translations []models.MovieTranslation) error {
	movie := pm.movie

	translationRepo := newMovieTranslationRepository(db)
	for i := range translations {
		translations[i].MovieID = movie.ContentID
		if err := translationRepo.UpsertTx(tx, &translations[i]); err != nil {
			return err
		}
	}

	movie.Translations = translations

	if len(pm.genreTranslations) > 0 {
		genreTranslationRepo := newGenreTranslationRepository(db)
		for _, gt := range pm.genreTranslations {
			if gt.GenreIndex < 0 || gt.GenreIndex >= len(movie.Genres) {
				continue
			}
			genreID := movie.Genres[gt.GenreIndex].ID
			if genreID == 0 {
				logging.Debugf("Translation: skipping genre translation for index %d — genre ID not resolved", gt.GenreIndex)
				continue
			}
			record := &models.GenreTranslation{
				GenreID:    genreID,
				Language:   gt.Language,
				Name:       gt.Name,
				SourceName: gt.SourceName,
			}
			if err := genreTranslationRepo.UpsertTx(tx, record); err != nil {
				return wrapDBErr("upsert genre translation", fmt.Sprintf("genre:%d/lang:%s", genreID, gt.Language), err)
			}
		}
	}

	if len(pm.actressTranslations) > 0 {
		actressTranslationRepo := newActressTranslationRepository(db)
		for _, at := range pm.actressTranslations {
			var actressID uint
			var ok bool
			if pm.actressTranslationIDs != nil {
				actressID, ok = pm.actressTranslationIDs[at.ActressIndex]
			} else if at.ActressIndex >= 0 && at.ActressIndex < len(movie.Actresses) {
				actressID = movie.Actresses[at.ActressIndex].ID
				ok = true
			}
			if !ok {
				continue
			}
			if actressID == 0 {
				logging.Debugf("Translation: skipping actress translation for index %d — actress ID not resolved", at.ActressIndex)
				continue
			}
			record := &models.ActressTranslation{
				ActressID:    actressID,
				Language:     at.Language,
				FirstName:    at.FirstName,
				LastName:     at.LastName,
				JapaneseName: at.JapaneseName,
				DisplayName:  at.DisplayName,
				SourceName:   at.SourceName,
			}
			if err := actressTranslationRepo.UpsertTx(tx, record); err != nil {
				return wrapDBErr("upsert actress translation", fmt.Sprintf("actress:%d/lang:%s", actressID, at.Language), err)
			}
		}
	}

	return nil
}

func upsertMovieCore(tx *gorm.DB, db *DB, movie *models.Movie, translations []models.MovieTranslation, genreTranslations []models.GenreTranslationData, actressTranslations []models.ActressTranslationData) error {
	return upsertMovieCoreWithActressTranslationIDs(tx, db, movie, translations, genreTranslations, actressTranslations, nil)
}

func upsertMovieCoreWithActressTranslationIDs(tx *gorm.DB, db *DB, movie *models.Movie, translations []models.MovieTranslation, genreTranslations []models.GenreTranslationData, actressTranslations []models.ActressTranslationData, actressTranslationIDs map[int]uint) error {
	if err := tx.Omit("Actresses", "Genres", "Translations", "RenderDirty", "RenderGeneration").Save(movie).Error; err != nil {
		return err
	}

	if err := tx.Model(movie).Association("Genres").Replace(movie.Genres); err != nil {
		return err
	}
	if err := tx.Model(movie).Association("Actresses").Replace(movie.Actresses); err != nil {
		return err
	}

	pm, err := prepareMovieForUpsert(tx, movie, genreTranslations, actressTranslations)
	if err != nil {
		return err
	}
	pm.actressTranslationIDs = actressTranslationIDs

	return persistTranslations(tx, db, pm, translations)
}
