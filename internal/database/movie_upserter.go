package database

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// MovieUpserter handles the complex upsert pipeline for movies, including
// association resolution, genre/actress deduplication, and translation persistence.
// Extracted from MovieRepository to keep the repository focused on simple CRUD.
type MovieUpserter struct {
	repo *MovieRepository
}

// NewMovieUpserter creates a MovieUpserter that delegates database access
// through the given MovieRepository.
func NewMovieUpserter(repo *MovieRepository) *MovieUpserter {
	return &MovieUpserter{repo: repo}
}

type movieRenderInputs struct {
	ID, DisplayTitle, Title, OriginalTitle, Description string
	ReleaseDate                                         *time.Time
	ReleaseYear, Runtime                                int
	Director, Maker, Label, Series                      string
	RatingScore                                         float64
	RatingVotes                                         int
	Poster                                              models.PosterState
	TrailerURL, OriginalFileName                        string
	Genres                                              []string
	Screenshots                                         []string
	Translations                                        []movieTranslationRenderInput
	Credits                                             []movieCreditRenderInput
	LegacyActresses                                     []actressRenderInput
}

type movieTranslationRenderInput struct {
	Language, Title, OriginalTitle, Description, Director, Maker, Label, Series string
}

type actressRenderInput struct {
	ID                                          uint
	FirstName, LastName, JapaneseName, ThumbURL string
	Verified                                    bool
}

type movieCreditRenderInput struct {
	ActressID                                                       uint
	CreditedName, CreditedJapaneseName, OverrideName                string
	OrderIndex, ManualOrder                                         int
	HasManualOrder                                                  bool
	UserOverride, Suppressed, LegacyInferred, DisplayForceCanonical bool
	Actress                                                         *actressRenderInput
}

func artifactRenderProjection(movie *models.Movie) movieRenderInputs {
	out := movieRenderInputs{
		ID: movie.ID, DisplayTitle: movie.DisplayTitle, Title: movie.Title, OriginalTitle: movie.OriginalTitle,
		Description: movie.Description, ReleaseYear: movie.ReleaseYear, Runtime: movie.Runtime, Director: movie.Director,
		Maker: movie.Maker, Label: movie.Label, Series: movie.Series, RatingScore: movie.RatingScore, RatingVotes: movie.RatingVotes,
		Poster: movie.Poster.Clone(), TrailerURL: movie.TrailerURL, OriginalFileName: movie.OriginalFileName,
		Screenshots: append([]string(nil), movie.Screenshots...),
	}
	if movie.ReleaseDate != nil {
		value := *movie.ReleaseDate
		out.ReleaseDate = &value
	}
	for _, genre := range movie.Genres {
		out.Genres = append(out.Genres, genre.Name)
	}
	for _, translation := range movie.Translations {
		out.Translations = append(out.Translations, movieTranslationRenderInput{
			Language: translation.Language, Title: translation.Title, OriginalTitle: translation.OriginalTitle,
			Description: translation.Description, Director: translation.Director, Maker: translation.Maker,
			Label: translation.Label, Series: translation.Series,
		})
	}
	for _, credit := range movie.Credits {
		input := movieCreditRenderInput{
			ActressID: credit.ActressID, CreditedName: credit.CreditedName, CreditedJapaneseName: credit.CreditedJapaneseName,
			OverrideName: credit.OverrideName, OrderIndex: credit.OrderIndex, UserOverride: credit.UserOverride,
			Suppressed: credit.Suppressed, LegacyInferred: credit.LegacyInferred, DisplayForceCanonical: credit.DisplayForceCanonical,
		}
		if credit.ManualOrder != nil {
			input.ManualOrder = *credit.ManualOrder
			input.HasManualOrder = true
		}
		if credit.Actress != nil {
			actress := actressRenderInput{ID: credit.Actress.ID, FirstName: credit.Actress.FirstName, LastName: credit.Actress.LastName, JapaneseName: credit.Actress.JapaneseName, ThumbURL: credit.Actress.ThumbURL, Verified: credit.Actress.Verified}
			input.Actress = &actress
		}
		out.Credits = append(out.Credits, input)
	}
	if len(movie.Credits) == 0 {
		for _, actress := range movie.Actresses {
			out.LegacyActresses = append(out.LegacyActresses, actressRenderInput{ID: actress.ID, FirstName: actress.FirstName, LastName: actress.LastName, JapaneseName: actress.JapaneseName, ThumbURL: actress.ThumbURL, Verified: actress.Verified})
		}
	}
	return out
}

func loadPersistedMovieForRenderComparison(tx *gorm.DB, contentID string) (*models.Movie, error) {
	var movie models.Movie
	if err := tx.Preload("Actresses").Preload("Genres").Preload("Translations", func(db *gorm.DB) *gorm.DB { return db.Order("language ASC") }).First(&movie, "content_id = ?", contentID).Error; err != nil {
		return nil, err
	}
	var credits []models.MovieCredit
	if err := tx.Preload("Actress").Where("movie_content_id = ?", movie.ContentID).Order("order_index ASC, id ASC").Find(&credits).Error; err != nil {
		return nil, wrapDBErr("snapshot render credits", fmt.Sprintf("movie %s", contentID), err)
	}
	movie.Credits = credits
	return movie.Clone(), nil
}

func invalidateMovieRenderGenerationTx(tx *gorm.DB, before, after *models.Movie) error {
	if before == nil || after == nil || after.RenderGeneration != before.RenderGeneration {
		return nil
	}
	updated := tx.Model(&models.Movie{}).Where("content_id = ? AND render_generation = ?", after.ContentID, before.RenderGeneration).
		Updates(map[string]any{"render_dirty": true, "render_generation": gorm.Expr("render_generation + 1")})
	if updated.Error != nil {
		return wrapDBErr("invalidate render", fmt.Sprintf("movie %s", after.ContentID), updated.Error)
	}
	if updated.RowsAffected != 1 {
		return fmt.Errorf("invalidate render movie %s: %w", after.ContentID, ErrApplyPublicationStale)
	}
	after.RenderDirty = true
	after.RenderGeneration = before.RenderGeneration + 1
	return nil
}

// Upsert inserts or updates a movie and all its associations.
func (u *MovieUpserter) Upsert(ctx context.Context, movie *models.Movie) (*models.Movie, error) {
	return u.UpsertWithTranslations(ctx, movie, nil, nil)
}

// UpsertWithTranslations inserts or updates a movie along with genre and actress translations.
func (u *MovieUpserter) UpsertWithTranslations(ctx context.Context, movie *models.Movie, genreTranslations []models.GenreTranslationData, actressTranslations []models.ActressTranslationData) (*models.Movie, error) {
	return u.upsertWithDisplayTitle(ctx, movie, genreTranslations, actressTranslations, nil)
}

func (u *MovieUpserter) upsertWithDisplayTitle(ctx context.Context, movie *models.Movie, genreTranslations []models.GenreTranslationData, actressTranslations []models.ActressTranslationData, render DisplayTitleRenderer) (*models.Movie, error) {
	// Consume the operation-only identity constraint before retries or returning
	// the caller's input; persisted and later ordinary saves must not inherit it.
	requireExactContentID := movie.RequireExactContentID
	movie.RequireExactContentID = false
	refreshMovieID := movie.RefreshMovieID
	movie.RefreshMovieID = ""
	expectedContentID := movie.RefreshExpectedContentID
	movie.RefreshExpectedContentID = ""
	order := movie.ActressOrder
	movie.ActressOrder = ""
	caller := movie
	if order != "" {
		if (order != "manual" && order != "reset") || movie.Credits != nil || movie.Actresses == nil || (order == "manual" && len(movie.Actresses) == 0) {
			return nil, ErrInvalidActressOrder
		}
		movie = movie.Clone()
	}
	var result *models.Movie
	callerActresses := make([]models.Actress, len(movie.Actresses))
	copy(callerActresses, movie.Actresses)
	savedActresses := filterIdentifiableActresses(callerActresses)
	if order != "" && len(savedActresses) != len(callerActresses) {
		return nil, ErrInvalidActressOrder
	}
	movie.Actresses = make([]models.Actress, len(savedActresses))
	copy(movie.Actresses, savedActresses)
	savedTranslations := make([]models.MovieTranslation, len(movie.Translations))
	copy(savedTranslations, movie.Translations)
	savedGenres := make([]models.Genre, len(movie.Genres))
	copy(savedGenres, movie.Genres)
	savedContentID := movie.ContentID
	savedCreatedAt := movie.CreatedAt
	var savedCredits []models.MovieCredit
	if movie.Credits != nil {
		savedCredits = make([]models.MovieCredit, len(movie.Credits))
		copy(savedCredits, movie.Credits)
	}
	err := retryOnLocked(func() error {
		movie.Translations = make([]models.MovieTranslation, len(savedTranslations))
		copy(movie.Translations, savedTranslations)
		movie.Actresses = make([]models.Actress, len(savedActresses))
		copy(movie.Actresses, savedActresses)
		movie.Genres = make([]models.Genre, len(savedGenres))
		copy(movie.Genres, savedGenres)
		movie.ContentID = savedContentID
		movie.CreatedAt = savedCreatedAt
		if savedCredits != nil {
			movie.Credits = make([]models.MovieCredit, len(savedCredits))
			copy(movie.Credits, savedCredits)
			for i := range movie.Credits {
				movie.Credits[i].ID = 0
			}
		} else {
			movie.Credits = nil
		}
		return u.repo.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// Step 1: Resolve ContentID
			if err := u.resolveContentID(tx, movie); err != nil {
				return err
			}

			// Step 2: Find existing movie or create new
			existingFound, err := u.findExistingMovieTx(tx, movie, requireExactContentID, refreshMovieID, expectedContentID)
			if err != nil {
				return err
			}
			var beforeRender movieRenderSnapshot
			if existingFound {
				beforeRender, err = captureMovieRenderSnapshotsTx(tx, []string{movie.ContentID})
				if err != nil {
					return err
				}
			} else {
				movie.RenderDirty = false
				movie.RenderGeneration = 0
				if err := u.insertOrHandleDuplicateTx(tx, movie, &result); err != nil {
					return err
				}
			}

			// Step 3: Upsert genres (ensure genre records exist before association)
			if err := u.upsertGenresTx(tx, movie); err != nil {
				return err
			}

			// Step 4: Upsert actresses — credit pipeline when credits are present,
			// legacy ensure-exist path otherwise.
			if movie.Credits != nil {
				if err := u.persistCreditsTx(tx, movie); err != nil {
					return err
				}
			} else if err := u.upsertActressesTx(tx, movie); err != nil {
				return err
			}

			// Step 5: Upsert translations (core movie record + translations)
			var actressTranslationIDs map[int]uint
			if movie.Credits != nil && !movie.SkipCreditReconcile {
				actressTranslationIDs, err = actressTranslationIDsByIdentityTx(tx, callerActresses, movie.Credits)
				if err != nil {
					return err
				}
				if actressTranslationIDs == nil {
					actressTranslationIDs = make(map[int]uint)
				}
			} else {
				actressTranslationIDs = actressTranslationIDsByPersistenceOrder(callerActresses, movie.Actresses)
			}
			if err := u.upsertTranslationsTx(tx, movie, savedTranslations, genreTranslations, actressTranslations, actressTranslationIDs); err != nil {
				return err
			}
			if movie.Credits == nil {
				if err := u.reconcileLegacyActressEditsTx(tx, movie); err != nil {
					return err
				}
			}

			if err := recomputeActressCandidateQuarantineTx(tx); err != nil {
				return err
			}
			if err := u.reconcileFinalCandidateCollisionsTx(tx, movie.ContentID); err != nil {
				return err
			}

			var loaded models.Movie
			if err := tx.Preload("Actresses").Preload("Genres").Preload("Translations", func(db *gorm.DB) *gorm.DB { return db.Order("language ASC") }).First(&loaded, "content_id = ?", movie.ContentID).Error; err != nil {
				return wrapDBErr("reload", fmt.Sprintf("movie %s", movie.ContentID), err)
			}
			credits, err := NewMovieCreditRepository(u.repo.GetDB()).ListByMovieTx(tx, loaded.ContentID)
			if err != nil {
				return err
			}
			loaded.Credits = credits
			if order != "" {
				if err := applyActressOrderTx(tx, order, callerActresses, movie.Actresses, credits); err != nil {
					return err
				}
			}
			if render != nil {
				loaded.DisplayTitle = render(ctx, &loaded)
				if err := tx.Model(&models.Movie{}).Where("content_id = ?", loaded.ContentID).UpdateColumn("display_title", loaded.DisplayTitle).Error; err != nil {
					return wrapDBErr("update display title", fmt.Sprintf("movie %s", loaded.ContentID), err)
				}
			}
			if err := invalidateChangedMovieRenderInputsTx(tx, beforeRender, []string{loaded.ContentID}); err != nil {
				return err
			}
			if err := tx.Model(&models.Movie{}).Select("render_dirty", "render_generation").Where("content_id = ?", loaded.ContentID).First(&loaded).Error; err != nil {
				return wrapDBErr("reload render state", fmt.Sprintf("movie %s", loaded.ContentID), err)
			}
			result = &loaded
			return nil
		})
	})
	if order != "" && err != nil {
		return nil, err
	}
	if err == nil {
		// Callers publish this operation-owned input into review results and
		// envelopes. Use the same unique, resolved cast as the transaction's
		// returned snapshot, after translation mapping and reconciliation.
		// Keep a detached projection; never re-read after releasing the lock.
		movie.Actresses = result.Clone().Actresses
	}
	if err == nil && render != nil {
		movie.DisplayTitle = result.DisplayTitle
		movie.RenderDirty = result.RenderDirty
		movie.RenderGeneration = result.RenderGeneration
	}
	if order != "" {
		*caller = *movie
	}
	return result, err
}

func applyActressOrderTx(tx *gorm.DB, order string, submitted, resolved []models.Actress, credits []models.MovieCredit) error {
	if len(submitted) != len(resolved) {
		return ErrInvalidActressOrder
	}
	ranks := make(map[uint]int, len(resolved))
	for i, actress := range resolved {
		_, duplicate := ranks[actress.ID]
		if actress.ID == 0 || duplicate || (submitted[i].ID != 0 && submitted[i].ID != actress.ID) {
			return ErrInvalidActressOrder
		}
		ranks[actress.ID] = i
	}
	for i := range credits {
		credit := &credits[i]
		rank, included := ranks[credit.ActressID]
		if included != credit.RenderVisible() {
			return ErrInvalidActressOrder
		}
		delete(ranks, credit.ActressID)
		var next *int
		if order == "manual" && included {
			if credit.ManualOrder != nil && *credit.ManualOrder == rank {
				continue
			}
			next = &rank
		}
		if next == nil && credit.ManualOrder == nil {
			continue
		}
		if err := tx.Model(credit).UpdateColumn("manual_order", next).Error; err != nil {
			return wrapDBErr("update", "manual actress order", err)
		}
		credit.ManualOrder = next
	}
	if len(ranks) != 0 {
		return ErrInvalidActressOrder
	}
	return nil
}

// resolveContentID ensures the movie has a ContentID set. If empty, it derives
// one from the movie ID. Returns an error if neither ContentID nor ID is set.

func (u *MovieUpserter) resolveContentID(_ *gorm.DB, movie *models.Movie) error {
	if strings.TrimSpace(movie.ContentID) == "" {
		if strings.TrimSpace(movie.ID) == "" {
			return fmt.Errorf("content_id is required when using ContentID as primary key")
		}
		movie.ContentID = strings.ToLower(strings.ReplaceAll(movie.ID, "-", ""))
	}
	return nil
}

// ErrMovieContentIDConflict prevents a forced refresh from adopting an unrelated
// movie through its display/search ID or creating an ambiguous duplicate.
var ErrMovieContentIDConflict = errors.New("scraped content ID conflicts with existing movie")

var dmmPaddedContentIDRe = regexp.MustCompile(`^((?:[hn]_\d+|\d*))(t28|[a-z]+)0*(\d+)([a-z]*)$`)

func sameDMMContentIDIgnoringPadding(a, b string) bool {
	ma := dmmPaddedContentIDRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(a)))
	if ma == nil {
		return false
	}
	mb := dmmPaddedContentIDRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(b)))
	if mb == nil {
		return false
	}
	return ma[1] == mb[1] && ma[2] == mb[2] && ma[3] == mb[3] && ma[4] == mb[4]
}

var legacyDMMAVKeyPattern = regexp.MustCompile(`^(?:\d+|[hn]_\d+)([a-z]+\d{5})$`)

func legacyDMMAVKey(movie *models.Movie) string {
	parts := legacyDMMAVKeyPattern.FindStringSubmatch(movie.ContentID)
	if parts == nil || movie.ID == "" || !matchesDMMAVSource(movie, movie.ContentID) {
		return ""
	}
	return parts[1]
}

func matchesDMMAVSource(movie *models.Movie, contentID string) bool {
	u, err := url.Parse(movie.SourceURL)
	if movie.SourceName != "dmm" || err != nil || u.Scheme != "https" || u.Host != "video.dmm.co.jp" || u.User != nil || u.Path != "/av/content/" {
		return false
	}
	query, err := url.ParseQuery(u.RawQuery)
	return err == nil && len(query["id"]) == 1 && query.Get("id") == contentID
}

// findExistingMovieTx looks up an existing movie by ContentID or ID.
// A forced refresh with an explicit content identity rejects a mismatched fallback.
// If found, it sets movie.ContentID and movie.CreatedAt from the existing record.
// Returns whether an existing movie was found.
func (u *MovieUpserter) findExistingMovieTx(tx *gorm.DB, movie *models.Movie, requireExactContentID bool, refreshMovieID, expectedContentID string) (bool, error) {
	var existing models.Movie
	var existingFound bool

	incomingContentID := movie.ContentID
	lookupID := incomingContentID
	if expectedContentID != "" {
		lookupID = expectedContentID
	}
	legacyKey := ""
	if requireExactContentID && incomingContentID != expectedContentID {
		legacyKey = legacyDMMAVKey(movie)
	}
	if lookupID != "" {
		lookup := tx.Select("content_id", "id", "created_at").Where("content_id = ?", lookupID)
		if legacyKey != "" {
			lookup = lookup.Select("content_id", "id", "created_at", "source_name", "source_url")
			if expectedContentID == "" {
				lookup = lookup.Or("(content_id = ? AND id = ?)", legacyKey, movie.ID)
			}
		}
		err := lookup.First(&existing).Error
		if err == nil {
			existingFound = true
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return false, wrapDBErr("find", fmt.Sprintf("movie %s", movie.ContentID), err)
		}
	}
	if existingFound && legacyKey != "" && existing.ContentID == legacyKey &&
		existing.ID == movie.ID && matchesDMMAVSource(&existing, incomingContentID) {
		movie.ContentID = existing.ContentID
	} else if expectedContentID != "" {
		samePaddedContentID := existingFound &&
			existing.ID != "" &&
			movie.ID == existing.ID &&
			sameDMMContentIDIgnoringPadding(incomingContentID, expectedContentID)
		if !existingFound || (requireExactContentID && incomingContentID != expectedContentID && !samePaddedContentID) || (!requireExactContentID && movie.ID != existing.ID) {
			return false, fmt.Errorf("%w: request %s expected %s, received %s/%s", ErrMovieContentIDConflict, refreshMovieID, expectedContentID, movie.ContentID, movie.ID)
		}
		movie.ContentID = expectedContentID
	}

	// Check the requested identity as well as the returned display ID, even
	// when the incoming content exists. Without an explicit content ID, only
	// the established same-display fallback is safe for a known request.
	if (requireExactContentID && movie.ID != "") || refreshMovieID != "" {
		var conflicting models.Movie
		query := tx.Select("content_id", "id")
		if requireExactContentID || expectedContentID != "" {
			contentIDs := []string{refreshMovieID}
			if incomingContentID != "" && incomingContentID != refreshMovieID {
				contentIDs = append(contentIDs, incomingContentID)
			}
			query = query.Where("((id <> '' AND id IN ?) OR content_id IN ?) AND content_id <> ?", []string{movie.ID, refreshMovieID}, contentIDs, movie.ContentID)
		} else {
			query = query.Where("(id = ? OR content_id = ?) AND id <> ?", refreshMovieID, refreshMovieID, movie.ID)
		}
		err := query.First(&conflicting).Error
		if err == nil {
			return false, fmt.Errorf("%w: %s is %s, received %s", ErrMovieContentIDConflict, conflicting.ID, conflicting.ContentID, movie.ContentID)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return false, wrapDBErr("check refresh identity", fmt.Sprintf("movie %s", movie.ID), err)
		}
	}

	if !existingFound && movie.ID != "" {
		err := tx.Select("content_id", "id", "created_at").First(&existing, "id = ?", movie.ID).Error
		if err == nil {
			existingFound = true
			movie.ContentID = existing.ContentID
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return false, wrapDBErr("find", fmt.Sprintf("movie %s", movie.ID), err)
		}
	}

	if existingFound {
		movie.CreatedAt = existing.CreatedAt
	}

	return existingFound, nil
}

// insertOrHandleDuplicateTx attempts to create a new movie record. If the insert
// hits a duplicate-key error (concurrent create), it falls back to
// saveMovieWithAssociations and loads the result. Sets result if the
// duplicate-key path was taken; leaves result nil for the normal create path.
func (u *MovieUpserter) insertOrHandleDuplicateTx(tx *gorm.DB, movie *models.Movie, result **models.Movie) error {
	if err := tx.Omit("Actresses", "Genres", "Translations").Create(movie).Error; err != nil {
		if !IsDuplicateKey(err) {
			return wrapDBErr("create", fmt.Sprintf("movie %s", movie.ContentID), err)
		}

		// Duplicate-key: another transaction created the movie first.
		var existingMovie models.Movie
		loadErr := tx.Select("created_at").First(&existingMovie, "content_id = ?", movie.ContentID).Error
		if loadErr != nil {
			if !errors.Is(loadErr, gorm.ErrRecordNotFound) {
				return wrapDBErr("find duplicate", fmt.Sprintf("movie %s", movie.ContentID), loadErr)
			}
		} else {
			movie.CreatedAt = existingMovie.CreatedAt
		}
		if err := u.saveMovieWithAssociations(tx, movie); err != nil {
			return wrapDBErr("save duplicate", fmt.Sprintf("movie %s", movie.ContentID), err)
		}
		var loaded models.Movie
		if err := tx.Preload("Actresses").Preload("Genres").Preload("Translations", func(db *gorm.DB) *gorm.DB { return db.Order("language ASC") }).First(&loaded, "content_id = ?", movie.ContentID).Error; err != nil {
			return wrapDBErr("reload", fmt.Sprintf("movie %s", movie.ContentID), err)
		}
		*result = &loaded
	}
	return nil
}

// upsertGenresTx ensures all genre records exist in the database before
// the movie's genre associations are persisted.
func (u *MovieUpserter) upsertGenresTx(tx *gorm.DB, movie *models.Movie) error {
	if err := u.ensureGenresExistTx(tx, movie.Genres); err != nil {
		return wrapDBErr("ensure genres", fmt.Sprintf("for movie %s", movie.ContentID), err)
	}
	return nil
}

// upsertActressesTx ensures all actress records exist in the database before
// the movie's actress associations are persisted.
func (u *MovieUpserter) upsertActressesTx(tx *gorm.DB, movie *models.Movie) error {
	if err := u.ensureActressesExistTx(tx, movie.Actresses); err != nil {
		return wrapDBErr("ensure actresses", fmt.Sprintf("for movie %s", movie.ContentID), err)
	}
	return nil
}

func (u *MovieUpserter) reconcileLegacyActressEditsTx(tx *gorm.DB, movie *models.Movie) error {
	creditRepo := NewMovieCreditRepository(u.repo.GetDB())
	existing, err := creditRepo.ListByMovieTx(tx, movie.ContentID)
	if err != nil {
		return err
	}
	existingByActress := make(map[uint]models.MovieCredit, len(existing))
	for _, credit := range existing {
		existingByActress[credit.ActressID] = credit
	}
	incoming := make(map[uint]bool, len(movie.Actresses))
	for i := range movie.Actresses {
		actress := &movie.Actresses[i]
		incoming[actress.ID] = true
		if credit, ok := existingByActress[actress.ID]; ok {
			if credit.Suppressed {
				if err := setCreditSuppressedDeferredTx(tx, credit.ID, false); err != nil {
					return err
				}
			}
			continue
		}
		credit := &models.MovieCredit{
			MovieContentID:       movie.ContentID,
			ActressID:            actress.ID,
			CreditedName:         actress.FullName(),
			CreditedJapaneseName: actress.JapaneseName,
			ReportedThumbURL:     actress.ThumbURL,
			Origin:               string(models.CreditOriginUser),
			OrderIndex:           i,
			OrderPinned:          true,
		}
		if err := creditRepo.upsertDeferredTx(tx, credit); err != nil {
			return err
		}
	}
	for _, credit := range existing {
		if !incoming[credit.ActressID] && credit.RenderVisible() {
			if err := setCreditSuppressedDeferredTx(tx, credit.ID, true); err != nil {
				return err
			}
		}
	}
	return nil
}

// upsertTranslationsTx saves the core movie record (without translation slice)
// and persists all translations (movie, genre, actress).
func (u *MovieUpserter) upsertTranslationsTx(tx *gorm.DB, movie *models.Movie, translations []models.MovieTranslation, genreTranslations []models.GenreTranslationData, actressTranslations []models.ActressTranslationData, actressTranslationIDs map[int]uint) error {
	movie.Translations = nil
	if err := upsertMovieCoreWithActressTranslationIDs(tx, u.repo.GetDB(), movie, translations, genreTranslations, actressTranslations, actressTranslationIDs); err != nil {
		return wrapDBErr("save", fmt.Sprintf("movie %s", movie.ContentID), err)
	}
	return nil
}

func actressTranslationIDsByPersistenceOrder(caller, persisted []models.Actress) map[int]uint {
	mapped := make(map[int]uint)
	persistedIndex := 0
	for callerIndex := range caller {
		if !actressHasPersistableIdentity(caller[callerIndex]) {
			continue
		}
		if persistedIndex < len(persisted) && persisted[persistedIndex].ID != 0 {
			mapped[callerIndex] = persisted[persistedIndex].ID
		}
		persistedIndex++
	}
	return mapped
}

type actressTranslationEvidence struct {
	authority int
	ids       map[uint]struct{}
	dmmIDs    map[int]struct{}
	names     map[string]struct{}
}

func actressTranslationIDsByIdentityTx(tx *gorm.DB, actresses []models.Actress, credits []models.MovieCredit) (map[int]uint, error) {
	if len(actresses) == 0 || len(credits) == 0 {
		return nil, nil
	}
	ids := make([]uint, 0, len(credits))
	seenIDs := make(map[uint]struct{}, len(credits))
	for _, credit := range credits {
		if credit.ActressID == 0 {
			continue
		}
		if _, ok := seenIDs[credit.ActressID]; !ok {
			seenIDs[credit.ActressID] = struct{}{}
			ids = append(ids, credit.ActressID)
		}
	}
	var resolved []models.Actress
	if len(ids) > 0 {
		if err := tx.Where("id IN ?", ids).Find(&resolved).Error; err != nil {
			return nil, wrapDBErr("reload", "resolved credit actresses for translations", err)
		}
	}
	resolvedByID := make(map[uint]models.Actress, len(resolved))
	for _, actress := range resolved {
		resolvedByID[actress.ID] = actress
	}
	evidence := make([]actressTranslationEvidence, len(credits))
	for i := range credits {
		evidence[i] = authoritativeActressTranslationEvidence(credits[i], resolvedByID)
	}
	topCredits := make([][]int, len(actresses))
	for i := range actresses {
		best := 0
		for j := range evidence {
			score := actressTranslationEvidenceScore(actresses[i], evidence[j])
			if score > best {
				best, topCredits[i] = score, []int{j}
			} else if score > 0 && score == best {
				topCredits[i] = append(topCredits[i], j)
			}
		}
	}
	creditOwners := make(map[int][]int)
	for actressIndex, candidates := range topCredits {
		if len(candidates) == 1 {
			creditOwners[candidates[0]] = append(creditOwners[candidates[0]], actressIndex)
		}
	}
	resolvedOwners := make(map[uint][]int)
	for creditIndex, owners := range creditOwners {
		if len(owners) == 1 && credits[creditIndex].ActressID != 0 {
			resolvedOwners[credits[creditIndex].ActressID] = append(resolvedOwners[credits[creditIndex].ActressID], owners[0])
		}
	}
	mapped := make(map[int]uint)
	for actressID, owners := range resolvedOwners {
		if len(owners) == 1 {
			mapped[owners[0]] = actressID
		}
	}
	if len(mapped) == 0 {
		return nil, nil
	}
	return mapped, nil
}

func authoritativeActressTranslationEvidence(credit models.MovieCredit, resolvedByID map[uint]models.Actress) actressTranslationEvidence {
	if actressHasIdentityEvidence(credit.Scraped) {
		return actressTranslationEvidenceFromActress(4, credit.Scraped)
	}
	creditedNames := keySetFromNames(credit.CreditedName, credit.CreditedJapaneseName)
	if len(creditedNames) > 0 {
		return actressTranslationEvidence{authority: 3, names: creditedNames}
	}
	if credit.Actress != nil && actressHasIdentityEvidence(*credit.Actress) {
		return actressTranslationEvidenceFromActress(2, *credit.Actress)
	}
	if resolved, ok := resolvedByID[credit.ActressID]; ok {
		return actressTranslationEvidenceFromActress(1, resolved)
	}
	return actressTranslationEvidence{}
}

func actressTranslationEvidenceFromActress(authority int, actress models.Actress) actressTranslationEvidence {
	evidence := actressTranslationEvidence{authority: authority, names: actressIdentityNameKeys(actress)}
	if actress.ID != 0 {
		evidence.ids = map[uint]struct{}{actress.ID: {}}
	}
	if actress.DMMID != 0 {
		evidence.dmmIDs = map[int]struct{}{actress.DMMID: {}}
	}
	return evidence
}

func actressHasIdentityEvidence(actress models.Actress) bool {
	return actress.ID != 0 || actress.DMMID != 0 || len(actressIdentityNameKeys(actress)) > 0
}

func actressTranslationEvidenceScore(aggregate models.Actress, evidence actressTranslationEvidence) int {
	if evidence.authority == 0 || len(evidence.ids) > 1 || len(evidence.dmmIDs) > 1 {
		return 0
	}
	if aggregate.ID != 0 && len(evidence.ids) > 0 {
		if _, ok := evidence.ids[aggregate.ID]; !ok {
			return 0
		}
	}
	if aggregate.DMMID != 0 && len(evidence.dmmIDs) > 0 {
		if _, ok := evidence.dmmIDs[aggregate.DMMID]; !ok {
			return 0
		}
	}
	strength := 0
	if aggregate.ID != 0 {
		if _, ok := evidence.ids[aggregate.ID]; ok {
			strength = 3
		}
	}
	if strength < 2 && aggregate.DMMID != 0 {
		if _, ok := evidence.dmmIDs[aggregate.DMMID]; ok {
			strength = 2
		}
	}
	if strength < 1 && keySetsOverlap(actressIdentityNameKeys(aggregate), evidence.names) {
		strength = 1
	}
	if strength == 0 {
		return 0
	}
	return strength
}

func keySetFromNames(names ...string) map[string]struct{} {
	keys := make(map[string]struct{}, len(names))
	for _, name := range names {
		if normalized := models.NormalizeActressNameKey(name); normalized != "" {
			keys[normalized] = struct{}{}
		}
	}
	return keys
}

func keySetsOverlap(a, b map[string]struct{}) bool {
	for key := range a {
		if _, ok := b[key]; ok {
			return true
		}
	}
	return false
}

func actressIdentityNameKeys(actress models.Actress) map[string]struct{} {
	return keySetFromNames(
		actress.JapaneseName,
		strings.TrimSpace(actress.FirstName+" "+actress.LastName),
		strings.TrimSpace(actress.LastName+" "+actress.FirstName),
	)
}

func (u *MovieUpserter) saveMovieWithAssociations(tx *gorm.DB, movie *models.Movie) error {
	if err := u.ensureGenresExistTx(tx, movie.Genres); err != nil {
		return fmt.Errorf("save associations for movie %s: ensure genres: %w", movie.ContentID, err)
	}
	if err := u.ensureActressesExistTx(tx, movie.Actresses); err != nil {
		return fmt.Errorf("save associations for movie %s: ensure actresses: %w", movie.ContentID, err)
	}

	translations := movie.Translations
	movie.Translations = nil
	if err := upsertMovieCore(tx, u.repo.GetDB(), movie, translations, nil, nil); err != nil {
		return fmt.Errorf("save associations for movie %s: upsert core: %w", movie.ContentID, err)
	}
	return nil
}

func (u *MovieUpserter) ensureGenresExistTx(tx *gorm.DB, genres []models.Genre) error {
	if len(genres) == 0 {
		return nil
	}

	names := make([]string, len(genres))
	for i, g := range genres {
		names[i] = g.Name
	}

	var existingGenres []models.Genre
	if err := tx.Where("name IN ?", names).Find(&existingGenres).Error; err != nil {
		return err
	}

	existingByName := make(map[string]models.Genre, len(existingGenres))
	for _, g := range existingGenres {
		existingByName[g.Name] = g
	}

	for i := range genres {
		name := genres[i].Name
		if found, ok := existingByName[name]; ok {
			genres[i] = found
			continue
		}

		resolved := &genres[i]
		if err := raceRetryCreate(tx, resolved, func(tx *gorm.DB) error {
			// Reload into a fresh destination so GORM does not also query the
			// incoming primary key, which may be the conflicting value.
			resolved = new(models.Genre)
			return tx.Where("name = ?", name).First(resolved).Error
		}); err != nil {
			return err
		}

		genres[i] = *resolved
		// Later entries can resolve to the same genre name after metadata replacement.
		existingByName[name] = *resolved
	}

	return nil
}

func (u *MovieUpserter) mergeActressData(existing *models.Actress, new models.Actress) bool {
	needsUpdate := false

	if new.ThumbURL != "" && existing.ThumbURL == "" {
		existing.ThumbURL = new.ThumbURL
		needsUpdate = true
	}

	if new.FirstName != "" && existing.FirstName == "" {
		existing.FirstName = new.FirstName
		needsUpdate = true
	}
	if new.LastName != "" && existing.LastName == "" {
		existing.LastName = new.LastName
		needsUpdate = true
	}
	if new.JapaneseName != "" && existing.JapaneseName == "" {
		existing.JapaneseName = new.JapaneseName
		needsUpdate = true
	}

	return needsUpdate
}

// actressGroupEntry pairs an actress pointer with its original slice index
// so that resolved actresses can be written back to the correct position.
type actressGroupEntry struct {
	index int
	act   *models.Actress
}

// actressLookupFunc finds an existing actress by the group's primary key field.
// It returns the found actress and whether a match was found.
type actressLookupFunc func(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error)

func saveMergedActressTx(tx *gorm.DB, previous, merged *models.Actress) error {
	if err := tx.Save(merged).Error; err != nil {
		return err
	}
	if actressCanonicalNameChanged(previous, merged.FirstName, merged.LastName, merged.JapaneseName) {
		return deleteActressTranslationsTx(tx, merged.ID)
	}
	return nil
}

// resolveActressGroup resolves a group of actresses that share the same primary lookup
// strategy. For each actress in the group, it checks if an existing record is found
// via the lookup function. If found, it merges data and saves; if not, it creates a new
// record with race-retry semantics for concurrent create conflicts.
func (u *MovieUpserter) resolveActressGroup(tx *gorm.DB, actresses []models.Actress, group []actressGroupEntry, lookupFn actressLookupFunc) error {
	for _, g := range group {
		existing, found, err := lookupFn(tx, g.act)
		if err != nil {
			return err
		}
		if found {
			previous := existing
			if u.mergeActressData(&existing, *g.act) {
				if err := saveMergedActressTx(tx, &previous, &existing); err != nil {
					return err
				}
			}
			actresses[g.index] = existing
		} else {
			if g.act.Origin == "" {
				g.act.Verified = true
				g.act.Origin = ActressOriginUser
			}
			// A missing ID-keyed entry (idGroup) references a stale/deleted primary
			// key; create a genuinely new record with an auto-assigned id instead of
			// re-inserting with the stale PK (which could resurrect the row or merge
			// onto a reused id). For DMM/JP/Name groups the id is already 0.
			hadID := g.act.ID != 0
			g.act.ID = 0
			if err := raceRetryCreate(tx, g.act, func(tx *gorm.DB) error {
				var (
					found   models.Actress
					ok      bool
					findErr error
				)
				if hadID {
					found, ok, findErr = lookupActressByName(tx, g.act)
				} else {
					found, ok, findErr = lookupFn(tx, g.act)
				}
				if findErr != nil {
					return findErr
				}
				if !ok {
					return gorm.ErrRecordNotFound
				}
				previous := found
				if u.mergeActressData(&found, *g.act) {
					if err := saveMergedActressTx(tx, &previous, &found); err != nil {
						return err
					}
				}
				actresses[g.index] = found
				return nil
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

// lookupActressByID finds an actress by its primary key. It is used for the
// review-page edit path (actresses carrying a DB id) so a rename that produces
// a name collision resolves to the renamed record by id rather than to the
// colliding record by name.
func lookupActressByID(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	var found models.Actress
	if err := tx.First(&found, act.ID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return found, false, nil
		}
		return found, false, err
	}
	return found, true, nil
}

// lookupActressByDMMID finds an actress by DMM ID.
func lookupActressByDMMID(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	var found models.Actress
	if err := tx.Where("dmm_id = ?", act.DMMID).First(&found).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return found, false, nil
		}
		return found, false, err
	}
	return found, true, nil
}

// lookupActressByJapaneseName finds an actress by Japanese name.
func lookupActressByJapaneseName(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	var found models.Actress
	if err := tx.Where("japanese_name = ?", act.JapaneseName).First(&found).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return found, false, nil
		}
		return found, false, err
	}
	return found, true, nil
}

// lookupActressByName finds an actress by first/last name combination.
// It tries DMM ID and Japanese name first (in case the actress has those set),
// then falls back to first_name/last_name matching.
func lookupActressByName(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	var found models.Actress
	var err error

	if act.DMMID != 0 {
		err = tx.Where("dmm_id = ?", act.DMMID).First(&found).Error
	} else if act.JapaneseName != "" {
		err = tx.Where("japanese_name = ?", act.JapaneseName).First(&found).Error
	} else if act.FirstName != "" && act.LastName != "" {
		err = tx.Where("first_name = ? AND last_name = ?", act.FirstName, act.LastName).First(&found).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			// Scrapers and mirrors disagree on romanized name order; a reversed
			// presentation of the same two parts is still the same identity.
			err = tx.Where("first_name = ? AND last_name = ?", act.LastName, act.FirstName).First(&found).Error
		}
	} else if act.FirstName != "" {
		err = tx.Where("first_name = ?", act.FirstName).First(&found).Error
	} else {
		err = tx.Where("last_name = ?", act.LastName).First(&found).Error
	}

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return found, false, nil
		}
		return found, false, err
	}
	return found, true, nil
}

func (u *MovieUpserter) ensureActressesExistTx(tx *gorm.DB, actresses []models.Actress) error {
	if len(actresses) == 0 {
		return nil
	}

	var idGroup []actressGroupEntry
	var dmmGroup []actressGroupEntry
	var jpGroup []actressGroupEntry
	var nameGroup []actressGroupEntry

	for i := range actresses {
		a := &actresses[i]
		if a.ID != 0 {
			idGroup = append(idGroup, actressGroupEntry{index: i, act: a})
		} else if a.DMMID != 0 {
			dmmGroup = append(dmmGroup, actressGroupEntry{index: i, act: a})
		} else if a.JapaneseName != "" {
			jpGroup = append(jpGroup, actressGroupEntry{index: i, act: a})
		} else if a.FirstName != "" || a.LastName != "" {
			nameGroup = append(nameGroup, actressGroupEntry{index: i, act: a})
		}
	}

	if len(idGroup) > 0 {
		if err := u.resolveActressGroup(tx, actresses, idGroup, lookupActressByID); err != nil {
			return err
		}
	}

	if len(dmmGroup) > 0 {
		if err := u.resolveActressGroup(tx, actresses, dmmGroup, lookupActressByDMMID); err != nil {
			return err
		}
	}

	if len(jpGroup) > 0 {
		if err := u.resolveActressGroup(tx, actresses, jpGroup, lookupActressByJapaneseName); err != nil {
			return err
		}
	}

	if len(nameGroup) > 0 {
		if err := u.resolveActressGroup(tx, actresses, nameGroup, lookupActressByName); err != nil {
			return err
		}
	}

	return nil
}

// sameCreditedName reports whether two credits carry the same non-empty
// credited name (romanized or Japanese), compared as normalized name keys so
// case, spacing and character width do not matter.
func sameCreditedName(a, b models.MovieCredit) bool {
	same := func(x, y string) bool {
		key := models.NormalizeActressNameKey(x)
		return key != "" && key == models.NormalizeActressNameKey(y)
	}
	return same(a.CreditedName, b.CreditedName) || same(a.CreditedJapaneseName, b.CreditedJapaneseName)
}

func (u *MovieUpserter) persistCreditsTx(tx *gorm.DB, movie *models.Movie) error {
	if movie.SkipCreditReconcile {
		// Cache/no-cast refreshes retain the association from the transaction's
		// current movie, never an empty or stale incoming actor projection.
		return tx.Model(movie).Association("Actresses").Find(&movie.Actresses)
	}
	policy := NormalizeCollisionPolicy(movie.CreditPolicy)
	trusted := make(map[string]bool, len(movie.TrustedCollisionSources))
	for _, s := range movie.TrustedCollisionSources {
		trusted[strings.TrimSpace(s)] = true
	}
	creditRepo := &MovieCreditRepository{BaseRepository: NewBaseRepository[models.MovieCredit, uint](
		u.repo.GetDB(), "movie credit",
		movieCreditLabel,
	)}
	collisionRepo := &CreditCollisionRepository{BaseRepository: NewBaseRepository[models.CreditCollision, uint](
		u.repo.GetDB(), "credit collision",
		creditCollisionLabel,
	)}

	existing, err := creditRepo.ListByMovieTx(tx, movie.ContentID)
	if err != nil {
		return err
	}
	openCollisions, err := collisionRepo.ListOpenByMovieTx(tx, movie.ContentID)
	if err != nil {
		return err
	}
	reassignments, err := loadCreditReassignmentsTx(tx, movie.ContentID)
	if err != nil {
		return err
	}
	existingByActress := make(map[uint]models.MovieCredit, len(existing))
	for _, ex := range existing {
		existingByActress[ex.ActressID] = ex
	}

	seen := make(map[uint]bool, len(movie.Credits))
	order := 0
	for i := range movie.Credits {
		credit := &movie.Credits[i]
		credit.MovieContentID = movie.ContentID
		credit.ManualOrder = nil
		if !creditHasIdentityEvidence(credit) {
			// A credit with no name evidence would resolve to no identity and
			// would otherwise create a nameless ghost actress row.
			continue
		}
		if ex, ok := existingByActress[credit.ActressID]; ok && ex.OrderPinned {
			credit.OrderIndex = ex.OrderIndex
		} else {
			credit.OrderIndex = order
		}
		order++

		scraped := credit.Scraped
		if scraped.JapaneseName == "" && scraped.FirstName == "" && scraped.LastName == "" && scraped.DMMID == 0 {
			if credit.Actress != nil {
				scraped = *credit.Actress
			} else {
				scraped = models.Actress{
					DMMID:        resolvedDMMIDFromCredit(credit),
					FirstName:    scrapedFirstName(credit),
					LastName:     scrapedLastName(credit),
					JapaneseName: credit.CreditedJapaneseName,
				}
			}
		}

		var resolved *models.Actress
		var outcome ResolutionOutcome
		if credit.ActressID != 0 && !actressHasResolutionInputs(scraped) {
			// An explicit ActressID is an explicit link, not a resolution
			// hint. When the credit carries no name evidence the deferred
			// resolver could consume, resolving would fabricate a nameless
			// candidate identity and replace the supplied link with that blank
			// row, so resolve the referenced identity directly.
			linked, linkErr := resolveLinkedCreditActressTx(tx, credit.ActressID)
			if linkErr != nil {
				return linkErr
			}
			resolved, outcome = linked, ResolutionMatched
		} else {
			resolved, outcome, err = resolveActressIdentityDeferredTx(tx, &scraped, nil)
			// One performer whose name matches several preserved identities
			// must not drop the whole movie, nor be pinned onto one of those
			// identities: skip this credit and keep any credit the movie
			// already has under the same credited name.
			if errors.Is(err, ErrActressCandidateAmbiguous) {
				logging.Warnf("[database] Skipping credit %q on %s: %v", scraped.FullName(), movie.ContentID, err)
				for _, ex := range existing {
					if sameCreditedName(ex, *credit) {
						seen[ex.ActressID] = true
					}
				}
				continue
			}
			if err != nil {
				return err
			}
		}
		sourceActressID := resolved.ID
		if targetActressID, ok := reassignments[sourceActressID]; ok && targetActressID != sourceActressID {
			var target models.Actress
			if err := tx.Where("id = ? AND verified = ?", targetActressID, true).First(&target).Error; err != nil {
				return err
			}
			resolved = &target
			outcome = ResolutionMatched
		}
		credit.ActressID = resolved.ID
		if ex, ok := existingByActress[credit.ActressID]; ok && ex.OrderPinned {
			credit.OrderIndex = ex.OrderIndex
		}
		if err := creditRepo.upsertDeferredTx(tx, credit); err != nil {
			return err
		}
		seen[resolved.ID] = true

		if credit.Suppressed {
			continue
		}

		identityReported := ""
		if outcome == ResolutionAmbiguous {
			identityReported = scraped.FullName()
		}
		if err := collisionRepo.resolveSupersededOpenDeferredTx(tx, credit.ID, models.CreditFieldIdentityLink, identityReported); err != nil {
			return err
		}
		if outcome == ResolutionAmbiguous {
			collision := &models.CreditCollision{
				CreditID:       credit.ID,
				MovieContentID: movie.ContentID,
				Field:          models.CreditFieldIdentityLink,
				ReportedValue:  scraped.FullName(),
				CanonicalValue: resolved.FullName(),
			}
			if err := collisionRepo.recordDeferredTx(tx, collision, credit.Source); err != nil {
				return err
			}
			continue
		}

		if resolved.Verified {
			if err := u.recordFieldCollisionsTx(tx, collisionRepo, credit, resolved, policy, trusted); err != nil {
				return err
			}
		}
	}

	for _, ex := range existing {
		if seen[ex.ActressID] {
			continue
		}
		if ex.EffectiveOrigin() == string(models.CreditOriginUser) || ex.UserOverride || ex.Suppressed || ex.LegacyInferred {
			continue
		}
		pinned := false
		for _, oc := range openCollisions {
			if oc.CreditID == ex.ID {
				pinned = true
				break
			}
		}
		if pinned {
			continue
		}
		if err := collisionRepo.closeByCreditDeferredTx(tx, ex.ID, models.CollisionResolutionByRemoval); err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM credit_collisions WHERE credit_id = ?", ex.ID).Error; err != nil {
			return wrapDBErr("delete collisions", fmt.Sprintf("credit %d", ex.ID), err)
		}
		if err := creditRepo.deleteDeferredTx(tx, movie.ContentID, ex.ActressID); err != nil {
			return err
		}
	}

	if err := recomputeActressCandidateQuarantineTx(tx); err != nil {
		return err
	}
	surviving, err := creditRepo.ListByMovieTx(tx, movie.ContentID)
	if err != nil {
		return err
	}
	projections := make([]models.Actress, 0, len(surviving))
	for _, credit := range surviving {
		if credit.Suppressed || credit.Actress == nil || (!credit.Actress.Verified && credit.Actress.AmbiguityQuarantined) {
			continue
		}
		projections = append(projections, *credit.Actress)
	}
	movie.Actresses = projections
	if len(projections) > 0 {
		if err := u.ensureActressesExistTx(tx, projections); err != nil {
			return err
		}
	}
	if err := tx.Model(movie).Association("Actresses").Replace(movie.Actresses); err != nil {
		return err
	}
	return nil
}

// creditHasIdentityEvidence reports whether a credit carries enough name or
// identity information to resolve an actress; entries with none are dropped
// instead of creating a nameless identity row. Override names are display
// labels, not identity evidence: a credit carrying only an override name
// cannot be linked to an identity and is dropped as well.
func creditHasIdentityEvidence(credit *models.MovieCredit) bool {
	if credit == nil {
		return false
	}
	if strings.TrimSpace(credit.CreditedName) != "" || strings.TrimSpace(credit.CreditedJapaneseName) != "" {
		return true
	}
	if credit.ActressID != 0 {
		return true
	}
	if actor := credit.Actress; actor != nil &&
		(actor.ID != 0 || actor.DMMID != 0 || strings.TrimSpace(actor.FirstName) != "" ||
			strings.TrimSpace(actor.LastName) != "" || strings.TrimSpace(actor.JapaneseName) != "") {
		return true
	}
	scraped := credit.Scraped
	return strings.TrimSpace(scraped.FirstName) != "" || strings.TrimSpace(scraped.LastName) != "" ||
		strings.TrimSpace(scraped.JapaneseName) != "" || scraped.DMMID != 0
}

// actressHasResolutionInputs reports whether the scraped model carries name or
// DMM evidence the deferred identity resolver can consume.
func actressHasResolutionInputs(actress models.Actress) bool {
	return actress.DMMID != 0 || len(actressIdentityNameKeys(actress)) > 0
}

// resolveLinkedCreditActressTx loads the identity an explicit credit link
// references. A dangling reference fails the upsert rather than silently
// dropping the caller's explicit link.
func resolveLinkedCreditActressTx(tx *gorm.DB, actressID uint) (*models.Actress, error) {
	var linked models.Actress
	if err := tx.First(&linked, actressID).Error; err != nil {
		return nil, wrapDBErr("resolve", fmt.Sprintf("linked actress %d", actressID), err)
	}
	return &linked, nil
}

func scrapedFirstName(credit *models.MovieCredit) string {
	parts := strings.SplitN(strings.TrimSpace(credit.CreditedName), " ", 2)
	if len(parts) == 2 {
		return strings.TrimSpace(parts[1])
	}
	return strings.TrimSpace(credit.CreditedName)
}

func scrapedLastName(credit *models.MovieCredit) string {
	parts := strings.SplitN(strings.TrimSpace(credit.CreditedName), " ", 2)
	if len(parts) == 2 {
		return strings.TrimSpace(parts[0])
	}
	return ""
}

func resolvedDMMIDFromCredit(credit *models.MovieCredit) int {
	return credit.Scraped.DMMID
}

func aliasMatchesCanonicalTx(tx *gorm.DB, aliasName string, resolved *models.Actress) (bool, error) {
	if models.NormalizeActressNameKey(aliasName) == "" {
		return false, nil
	}
	aliases, err := normalizedActressAliasesTx(tx, aliasName)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, wrapDBErr("find", fmt.Sprintf("actress alias %s", aliasName), err)
	}
	canonicalNames := []string{
		resolved.FullName(),
		resolved.JapaneseName,
		resolved.LastName + " " + resolved.FirstName,
		resolved.FirstName + " " + resolved.LastName,
	}
	matched := len(aliases) > 0
	for _, alias := range aliases {
		ownedByResolved := false
		aliasKey := models.NormalizeActressNameKey(alias.CanonicalName)
		for _, canonical := range canonicalNames {
			canonicalKey := models.NormalizeActressNameKey(canonical)
			if aliasKey != "" && canonicalKey != "" && aliasKey == canonicalKey {
				ownedByResolved = true
				break
			}
		}
		if !ownedByResolved {
			return false, nil
		}
	}
	return matched, nil
}

// reconcileFinalCandidateCollisionsTx reloads only this movie's durable active
// credits and their linked candidates after all alias mutations. It closes the
// late-ambiguity gap without scanning the actress catalog or recomputing global
// quarantine per credit.
func (u *MovieUpserter) reconcileFinalCandidateCollisionsTx(tx *gorm.DB, movieContentID string) error {
	var credits []models.MovieCredit
	if err := tx.Model(&models.MovieCredit{}).
		Select("movie_credits.*").
		Joins("JOIN actresses ON actresses.id = movie_credits.actress_id").
		Where("movie_credits.movie_content_id = ? AND movie_credits.suppressed = ? AND actresses.verified = ? AND actresses.ambiguity_quarantined = ?", movieContentID, false, false, true).
		Order("movie_credits.id ASC").
		Find(&credits).Error; err != nil {
		return wrapDBErr("list", fmt.Sprintf("quarantined candidate credits for movie %s", movieContentID), err)
	}
	if len(credits) == 0 {
		return nil
	}

	candidateIDs := make([]uint, 0, len(credits))
	seen := make(map[uint]struct{}, len(credits))
	for i := range credits {
		if _, ok := seen[credits[i].ActressID]; !ok {
			seen[credits[i].ActressID] = struct{}{}
			candidateIDs = append(candidateIDs, credits[i].ActressID)
		}
	}
	var candidates []models.Actress
	if err := tx.Where("id IN ? AND verified = ? AND ambiguity_quarantined = ?", candidateIDs, false, true).Find(&candidates).Error; err != nil {
		return wrapDBErr("list", fmt.Sprintf("quarantined candidates for movie %s", movieContentID), err)
	}
	candidateByID := make(map[uint]models.Actress, len(candidates))
	for i := range candidates {
		candidateByID[candidates[i].ID] = candidates[i]
	}

	collisionRepo := NewCreditCollisionRepository(u.repo.GetDB())
	for i := range credits {
		candidate := candidateByID[credits[i].ActressID]
		// Identity-link evidence describes the exact-DMM candidate chosen by
		// resolution, not a potentially different display credit. This also
		// reuses evidence recorded earlier when the candidate was already
		// quarantined at resolution time.
		reported := candidate.FullName()
		if strings.TrimSpace(reported) == "" {
			reported = strings.TrimSpace(credits[i].CreditedName)
			if reported == "" {
				reported = strings.TrimSpace(credits[i].CreditedJapaneseName)
			}
		}
		collision := &models.CreditCollision{
			CreditID:       credits[i].ID,
			MovieContentID: movieContentID,
			Field:          models.CreditFieldIdentityLink,
			ReportedValue:  reported,
			CanonicalValue: candidate.FullName(),
		}
		if err := collisionRepo.recordDeferredTx(tx, collision, credits[i].Source); err != nil {
			return err
		}
	}
	return nil
}

func (u *MovieUpserter) recordFieldCollisionsTx(tx *gorm.DB, collisionRepo *CreditCollisionRepository, credit *models.MovieCredit, resolved *models.Actress, policy CollisionPolicy, trusted map[string]bool) error {
	type fieldConflict struct {
		field     string
		reported  string
		canonical string
	}
	conflicts := make([]fieldConflict, 0, 2)
	reportedName := credit.CreditedName
	if reportedName == "" {
		reportedName = credit.CreditedJapaneseName
	}
	if reportedName == "" {
		reportedName = credit.Scraped.FullName()
	}
	reportedNameKey := models.NormalizeActressNameKey(reportedName)
	canonicalName := resolved.FullName()
	canonicalNameMatches := actressNameMatchesCanonicalRepresentations(reportedName, resolved)
	aliasNameMatches := false
	if reportedNameKey != "" && !canonicalNameMatches {
		var err error
		aliasNameMatches, err = aliasMatchesCanonicalTx(tx, reportedName, resolved)
		if err != nil {
			return err
		}
	}
	if reportedNameKey != "" && !canonicalNameMatches && !aliasNameMatches {
		conflicts = append(conflicts, fieldConflict{field: models.CreditFieldCreditedName, reported: reportedName, canonical: canonicalName})
	}
	reportedThumb := credit.ReportedThumbURL
	if reportedThumb == "" {
		reportedThumb = credit.Scraped.ThumbURL
	}
	if strings.TrimSpace(reportedThumb) != "" && strings.TrimSpace(resolved.ThumbURL) != "" &&
		reportedThumb != resolved.ThumbURL {
		conflicts = append(conflicts, fieldConflict{field: models.CreditFieldReportedThumb, reported: reportedThumb, canonical: resolved.ThumbURL})
	}

	active := make(map[string]string, len(conflicts))
	for _, conflict := range conflicts {
		active[conflict.field] = conflict.reported
	}
	for _, field := range []string{models.CreditFieldCreditedName, models.CreditFieldReportedThumb} {
		if err := collisionRepo.resolveSupersededOpenDeferredTx(tx, credit.ID, field, active[field]); err != nil {
			return err
		}
	}

	for _, c := range conflicts {
		collision := &models.CreditCollision{
			CreditID:       credit.ID,
			MovieContentID: credit.MovieContentID,
			Field:          c.field,
			ReportedValue:  c.reported,
			CanonicalValue: c.canonical,
		}
		if err := collisionRepo.recordDeferredTx(tx, collision, credit.Source); err != nil {
			return err
		}
		if collision.Status != models.CollisionStatusOpen && collision.Resolution != models.CollisionResolutionAutoKeep {
			continue
		}
		decision := ApplyFieldCollisionPolicy(policy, collision, credit.Source, trusted)
		if !decision.AutoResolved {
			continue
		}
		if err := collisionRepo.resolveWithResolutionDeferredTx(tx, collision.ID, decision.Resolution); err != nil {
			return err
		}
		if err := applyCollisionFieldEffectTx(tx, credit.ID, c.field, decision.Resolution); err != nil {
			return err
		}
		if decision.CreateAlias && c.field == models.CreditFieldCreditedName {
			alias := &models.ActressAlias{AliasName: c.reported, CanonicalName: c.canonical}
			if err := claimNormalizedActressAliasTx(tx, alias); err != nil {
				return err
			}
		}
	}
	return nil
}
