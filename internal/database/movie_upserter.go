package database

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// MovieUpserter handles the complex upsert pipeline for movies, including association resolution, genre/actress deduplication, and translation persistence.
type MovieUpserter struct {
	repo *MovieRepository
}

// NewMovieUpserter creates a MovieUpserter that delegates database access through the given MovieRepository.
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

func toActressRenderInput(a models.Actress) actressRenderInput {
	return actressRenderInput{ID: a.ID, FirstName: a.FirstName, LastName: a.LastName, JapaneseName: a.JapaneseName, ThumbURL: a.ThumbURL, Verified: a.Verified}
}

func artifactRenderProjection(movie *models.Movie) movieRenderInputs {
	out := movieRenderInputs{
		ID: movie.ID, DisplayTitle: movie.DisplayTitle, Title: movie.Title, OriginalTitle: movie.OriginalTitle,
		Description: movie.Description, ReleaseYear: movie.ReleaseYear, Runtime: movie.Runtime, Director: movie.Director,
		Maker: movie.Maker, Label: movie.Label, Series: movie.Series, RatingScore: movie.RatingScore, RatingVotes: movie.RatingVotes,
		Poster: movie.Poster.Clone(), TrailerURL: movie.TrailerURL, OriginalFileName: movie.OriginalFileName,
		Screenshots: slices.Clone(movie.Screenshots),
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
			actress := toActressRenderInput(*credit.Actress)
			input.Actress = &actress
		}
		out.Credits = append(out.Credits, input)
	}
	if len(movie.Credits) == 0 {
		for _, actress := range movie.Actresses {
			out.LegacyActresses = append(out.LegacyActresses, toActressRenderInput(actress))
		}
	}
	return out
}

func loadPersistedMovieForRenderComparison(tx *gorm.DB, contentID string) (*models.Movie, error) {
	var movie models.Movie
	if err := preloadMovie(tx).First(&movie, "content_id = ?", contentID).Error; err != nil {
		return nil, err
	}
	credits, err := findAll[models.MovieCredit](tx.Preload("Actress").Where("movie_content_id = ?", movie.ContentID).Order("order_index ASC, id ASC"), "snapshot render credits", fmt.Sprintf("movie %s", contentID))
	if err != nil {
		return nil, err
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
	callerActresses := slices.Clone(movie.Actresses)
	savedActresses := filterIdentifiableActresses(callerActresses)
	if order != "" && len(savedActresses) != len(callerActresses) {
		return nil, ErrInvalidActressOrder
	}
	movie.Actresses = slices.Clone(savedActresses)
	savedTranslations := slices.Clone(movie.Translations)
	savedGenres := slices.Clone(movie.Genres)
	savedContentID := movie.ContentID
	savedCreatedAt := movie.CreatedAt
	savedCredits := slices.Clone(movie.Credits)
	err := retryTx(u.repo.GetDB(), ctx, func(tx *gorm.DB) error {
		movie.Translations = slices.Clone(savedTranslations)
		movie.Actresses = slices.Clone(savedActresses)
		movie.Genres = slices.Clone(savedGenres)
		movie.ContentID = savedContentID
		movie.CreatedAt = savedCreatedAt
		movie.Credits = slices.Clone(savedCredits)
		for i := range movie.Credits {
			movie.Credits[i].ID = 0
		}
		if err := u.resolveContentID(tx, movie); err != nil {
			return err
		}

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

		if err := u.ensureGenresExistTx(tx, movie.Genres); err != nil {
			return wrapDBErr("ensure genres", fmt.Sprintf("for movie %s", movie.ContentID), err)
		}

		if movie.Credits != nil {
			if err := u.persistCreditsTx(tx, movie); err != nil {
				return err
			}
		} else if err := u.ensureActressesExistTx(tx, movie.Actresses); err != nil {
			return wrapDBErr("ensure actresses", fmt.Sprintf("for movie %s", movie.ContentID), err)
		}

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
		movie.Translations = nil
		if err := upsertMovieCoreWithActressTranslationIDs(tx, u.repo.GetDB(), movie, savedTranslations, genreTranslations, actressTranslations, actressTranslationIDs); err != nil {
			return wrapDBErr("save", fmt.Sprintf("movie %s", movie.ContentID), err)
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

		loaded, err := findFirst[models.Movie](preloadMovie(tx), "reload", fmt.Sprintf("movie %s", movie.ContentID), "content_id = ?", movie.ContentID)
		if err != nil {
			return err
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
			loaded.DisplayTitle = render(ctx, loaded)
			if err := tx.Model(&models.Movie{}).Where("content_id = ?", loaded.ContentID).UpdateColumn("display_title", loaded.DisplayTitle).Error; err != nil {
				return wrapDBErr("update display title", fmt.Sprintf("movie %s", loaded.ContentID), err)
			}
		}
		if err := invalidateChangedMovieRenderInputsTx(tx, beforeRender, []string{loaded.ContentID}); err != nil {
			return err
		}
		if err := tx.Model(&models.Movie{}).Select("render_dirty", "render_generation").Where("content_id = ?", loaded.ContentID).First(loaded).Error; err != nil {
			return wrapDBErr("reload render state", fmt.Sprintf("movie %s", loaded.ContentID), err)
		}
		result = loaded
		return nil
	})
	if err == nil {
		movie.Actresses = result.Clone().Actresses
		if render != nil {
			movie.DisplayTitle = result.DisplayTitle
			movie.RenderDirty = result.RenderDirty
			movie.RenderGeneration = result.RenderGeneration
		}
	}
	if order != "" {
		if err != nil {
			return nil, err
		}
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

func (u *MovieUpserter) resolveContentID(_ *gorm.DB, movie *models.Movie) error {
	if strings.TrimSpace(movie.ContentID) == "" {
		if strings.TrimSpace(movie.ID) == "" {
			return fmt.Errorf("content_id is required when using ContentID as primary key")
		}
		movie.ContentID = strings.ToLower(strings.ReplaceAll(movie.ID, "-", ""))
	}
	return nil
}

// ErrMovieContentIDConflict prevents a forced refresh from adopting an unrelated movie through its display/search ID or creating an ambiguous duplicate.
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
		var err error
		existing, existingFound, err = findFirstOptional[models.Movie](lookup)
		if err != nil {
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

	if (requireExactContentID && movie.ID != "") || refreshMovieID != "" {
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
		conflicting, found, err := findFirstOptional[models.Movie](query)
		if err != nil {
			return false, wrapDBErr("check refresh identity", fmt.Sprintf("movie %s", movie.ID), err)
		}
		if found {
			return false, fmt.Errorf("%w: %s is %s, received %s", ErrMovieContentIDConflict, conflicting.ID, conflicting.ContentID, movie.ContentID)
		}
	}

	if !existingFound && movie.ID != "" {
		var err error
		existing, existingFound, err = findFirstOptional[models.Movie](tx.Select("content_id", "id", "created_at"), "id = ?", movie.ID)
		if err != nil {
			return false, wrapDBErr("find", fmt.Sprintf("movie %s", movie.ID), err)
		}
		if existingFound {
			movie.ContentID = existing.ContentID
		}
	}

	if existingFound {
		movie.CreatedAt = existing.CreatedAt
	}

	return existingFound, nil
}

func (u *MovieUpserter) insertOrHandleDuplicateTx(tx *gorm.DB, movie *models.Movie, result **models.Movie) error {
	if err := tx.Omit("Actresses", "Genres", "Translations").Create(movie).Error; err != nil {
		if !IsDuplicateKey(err) {
			return wrapDBErr("create", fmt.Sprintf("movie %s", movie.ContentID), err)
		}

		existingMovie, found, loadErr := findFirstOptional[models.Movie](tx.Select("created_at"), "content_id = ?", movie.ContentID)
		if loadErr != nil {
			return wrapDBErr("find duplicate", fmt.Sprintf("movie %s", movie.ContentID), loadErr)
		}
		if found {
			movie.CreatedAt = existingMovie.CreatedAt
		}
		if err := u.saveMovieWithAssociations(tx, movie); err != nil {
			return wrapDBErr("save duplicate", fmt.Sprintf("movie %s", movie.ContentID), err)
		}
		loaded, err := findFirst[models.Movie](preloadMovie(tx), "reload", fmt.Sprintf("movie %s", movie.ContentID), "content_id = ?", movie.ContentID)
		if err != nil {
			return err
		}
		*result = loaded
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

func uniqueCreditActressIDs(credits []models.MovieCredit) []uint {
	ids := make([]uint, 0, len(credits))
	seen := make(map[uint]struct{}, len(credits))
	for i := range credits {
		id := credits[i].ActressID
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	return ids
}

func actressTranslationIDsByIdentityTx(tx *gorm.DB, actresses []models.Actress, credits []models.MovieCredit) (map[int]uint, error) {
	if len(actresses) == 0 || len(credits) == 0 {
		return nil, nil
	}
	ids := uniqueCreditActressIDs(credits)
	var resolved []models.Actress
	if len(ids) > 0 {
		var err error
		resolved, err = findAll[models.Actress](tx.Where("id IN ?", ids), "reload", "resolved credit actresses for translations")
		if err != nil {
			return nil, err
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
			resolved = new(models.Genre)
			return tx.Where("name = ?", name).First(resolved).Error
		}); err != nil {
			return err
		}

		genres[i] = *resolved
		existingByName[name] = *resolved
	}

	return nil
}

func fillIfEmpty(dst *string, val string) bool {
	if val != "" && *dst == "" {
		*dst = val
		return true
	}
	return false
}

func (u *MovieUpserter) mergeActressData(existing *models.Actress, new models.Actress) bool {
	u1 := fillIfEmpty(&existing.ThumbURL, new.ThumbURL)
	u2 := fillIfEmpty(&existing.FirstName, new.FirstName)
	u3 := fillIfEmpty(&existing.LastName, new.LastName)
	u4 := fillIfEmpty(&existing.JapaneseName, new.JapaneseName)
	return u1 || u2 || u3 || u4
}

type actressGroupEntry struct {
	index int
	act   *models.Actress
}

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

func (u *MovieUpserter) mergeAndSaveActressTx(tx *gorm.DB, existing models.Actress, incoming models.Actress) (models.Actress, error) {
	previous := existing
	if u.mergeActressData(&existing, incoming) {
		if err := saveMergedActressTx(tx, &previous, &existing); err != nil {
			return existing, err
		}
	}
	return existing, nil
}

func (u *MovieUpserter) resolveActressGroup(tx *gorm.DB, actresses []models.Actress, group []actressGroupEntry, lookupFn actressLookupFunc) error {
	for _, g := range group {
		existing, found, err := lookupFn(tx, g.act)
		if err != nil {
			return err
		}
		if found {
			merged, err := u.mergeAndSaveActressTx(tx, existing, *g.act)
			if err != nil {
				return err
			}
			actresses[g.index] = merged
			continue
		}
		if g.act.Origin == "" {
			g.act.Verified = true
			g.act.Origin = ActressOriginUser
		}
		hadID := g.act.ID != 0
		g.act.ID = 0
		if err := raceRetryCreate(tx, g.act, func(tx *gorm.DB) error {
			retryLookup := lookupFn
			if hadID {
				retryLookup = lookupActressByName
			}
			found, ok, findErr := retryLookup(tx, g.act)
			if findErr != nil {
				return findErr
			}
			if !ok {
				return gorm.ErrRecordNotFound
			}
			merged, err := u.mergeAndSaveActressTx(tx, found, *g.act)
			if err != nil {
				return err
			}
			actresses[g.index] = merged
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

func lookupActressByID(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	return findFirstOptional[models.Actress](tx, act.ID)
}

func lookupActressByDMMID(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	return findFirstOptional[models.Actress](tx.Where("dmm_id = ?", act.DMMID))
}

func lookupActressByJapaneseName(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	return findFirstOptional[models.Actress](tx.Where("japanese_name = ?", act.JapaneseName))
}

func lookupActressByName(tx *gorm.DB, act *models.Actress) (models.Actress, bool, error) {
	switch {
	case act.DMMID != 0:
		return findFirstOptional[models.Actress](tx.Where("dmm_id = ?", act.DMMID))
	case act.JapaneseName != "":
		return findFirstOptional[models.Actress](tx.Where("japanese_name = ?", act.JapaneseName))
	case act.FirstName != "" && act.LastName != "":
		found, ok, err := findFirstOptional[models.Actress](tx.Where("first_name = ? AND last_name = ?", act.FirstName, act.LastName))
		if ok || err != nil {
			return found, ok, err
		}
		return findFirstOptional[models.Actress](tx.Where("first_name = ? AND last_name = ?", act.LastName, act.FirstName))
	case act.FirstName != "":
		return findFirstOptional[models.Actress](tx.Where("first_name = ?", act.FirstName))
	default:
		return findFirstOptional[models.Actress](tx.Where("last_name = ?", act.LastName))
	}
}

func (u *MovieUpserter) ensureActressesExistTx(tx *gorm.DB, actresses []models.Actress) error {
	if len(actresses) == 0 {
		return nil
	}

	var idGroup, dmmGroup, jpGroup, nameGroup []actressGroupEntry
	for i := range actresses {
		a := &actresses[i]
		entry := actressGroupEntry{index: i, act: a}
		switch {
		case a.ID != 0:
			idGroup = append(idGroup, entry)
		case a.DMMID != 0:
			dmmGroup = append(dmmGroup, entry)
		case a.JapaneseName != "":
			jpGroup = append(jpGroup, entry)
		case a.FirstName != "" || a.LastName != "":
			nameGroup = append(nameGroup, entry)
		}
	}

	for _, g := range []struct {
		entries []actressGroupEntry
		lookup  actressLookupFunc
	}{
		{idGroup, lookupActressByID},
		{dmmGroup, lookupActressByDMMID},
		{jpGroup, lookupActressByJapaneseName},
		{nameGroup, lookupActressByName},
	} {
		if len(g.entries) > 0 {
			if err := u.resolveActressGroup(tx, actresses, g.entries, g.lookup); err != nil {
				return err
			}
		}
	}

	return nil
}

func sameCreditedName(a, b models.MovieCredit) bool {
	same := func(x, y string) bool {
		key := models.NormalizeActressNameKey(x)
		return key != "" && key == models.NormalizeActressNameKey(y)
	}
	return same(a.CreditedName, b.CreditedName) || same(a.CreditedJapaneseName, b.CreditedJapaneseName)
}

func (u *MovieUpserter) persistCreditsTx(tx *gorm.DB, movie *models.Movie) error {
	if movie.SkipCreditReconcile {
		return tx.Model(movie).Association("Actresses").Find(&movie.Actresses)
	}
	policy := NormalizeCollisionPolicy(movie.CreditPolicy)
	trusted := make(map[string]bool, len(movie.TrustedCollisionSources))
	for _, s := range movie.TrustedCollisionSources {
		trusted[strings.TrimSpace(s)] = true
	}
	creditRepo := NewMovieCreditRepository(u.repo.GetDB())
	collisionRepo := NewCreditCollisionRepository(u.repo.GetDB())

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
				first, last := splitReportedName(credit.CreditedName)
				scraped = models.Actress{
					DMMID:        credit.Scraped.DMMID,
					FirstName:    first,
					LastName:     last,
					JapaneseName: credit.CreditedJapaneseName,
				}
			}
		}

		var resolved *models.Actress
		var outcome ResolutionOutcome
		if credit.ActressID != 0 && !actressHasResolutionInputs(scraped) {
			linked, linkErr := resolveLinkedCreditActressTx(tx, credit.ActressID)
			if linkErr != nil {
				return linkErr
			}
			resolved, outcome = linked, ResolutionMatched
		} else {
			resolved, outcome, err = resolveActressIdentityDeferredTx(tx, &scraped, nil)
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
			if err := recordIdentityLinkCollisionTx(tx, collisionRepo, credit.ID, movie.ContentID, scraped.FullName(), resolved.FullName(), credit.Source); err != nil {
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

	openCollisionCredits := make(map[uint]bool, len(openCollisions))
	for _, oc := range openCollisions {
		openCollisionCredits[oc.CreditID] = true
	}
	for _, ex := range existing {
		if seen[ex.ActressID] || openCollisionCredits[ex.ID] ||
			ex.EffectiveOrigin() == string(models.CreditOriginUser) || ex.UserOverride || ex.Suppressed || ex.LegacyInferred {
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

func actressHasResolutionInputs(actress models.Actress) bool {
	return actress.DMMID != 0 || len(actressIdentityNameKeys(actress)) > 0
}

func resolveLinkedCreditActressTx(tx *gorm.DB, actressID uint) (*models.Actress, error) {
	return findFirst[models.Actress](tx, "resolve", fmt.Sprintf("linked actress %d", actressID), actressID)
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

func recordIdentityLinkCollisionTx(tx *gorm.DB, collisionRepo *CreditCollisionRepository, creditID uint, movieContentID, reported, canonical, source string) error {
	return collisionRepo.recordDeferredTx(tx, &models.CreditCollision{
		CreditID:       creditID,
		MovieContentID: movieContentID,
		Field:          models.CreditFieldIdentityLink,
		ReportedValue:  reported,
		CanonicalValue: canonical,
	}, source)
}

func (u *MovieUpserter) reconcileFinalCandidateCollisionsTx(tx *gorm.DB, movieContentID string) error {
	credits, err := findAll[models.MovieCredit](
		tx.Model(&models.MovieCredit{}).
			Select("movie_credits.*").
			Joins("JOIN actresses ON actresses.id = movie_credits.actress_id").
			Where("movie_credits.movie_content_id = ? AND movie_credits.suppressed = ? AND actresses.verified = ? AND actresses.ambiguity_quarantined = ?", movieContentID, false, false, true).
			Order("movie_credits.id ASC"),
		"list", fmt.Sprintf("quarantined candidate credits for movie %s", movieContentID),
	)
	if err != nil || len(credits) == 0 {
		return err
	}

	candidates, err := findAll[models.Actress](
		tx.Where("id IN ? AND verified = ? AND ambiguity_quarantined = ?", uniqueCreditActressIDs(credits), false, true),
		"list", fmt.Sprintf("quarantined candidates for movie %s", movieContentID),
	)
	if err != nil {
		return err
	}
	candidateByID := make(map[uint]models.Actress, len(candidates))
	for i := range candidates {
		candidateByID[candidates[i].ID] = candidates[i]
	}

	collisionRepo := NewCreditCollisionRepository(u.repo.GetDB())
	for i := range credits {
		candidate := candidateByID[credits[i].ActressID]
		reported := candidate.FullName()
		if strings.TrimSpace(reported) == "" {
			reported = creditReportedName(&credits[i])
		}
		if err := recordIdentityLinkCollisionTx(tx, collisionRepo, credits[i].ID, movieContentID, reported, candidate.FullName(), credits[i].Source); err != nil {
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
	if reportedNameKey != "" {
		matches, err := creditNameMatchesActressTx(tx, reportedName, resolved)
		if err != nil {
			return err
		}
		if !matches {
			conflicts = append(conflicts, fieldConflict{field: models.CreditFieldCreditedName, reported: reportedName, canonical: canonicalName})
		}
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
