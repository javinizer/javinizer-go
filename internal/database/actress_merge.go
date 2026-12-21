package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

// MergeResolution values select which side of an actress merge a field conflict resolves to.
const (
	MergeResolutionTarget = "target"
	MergeResolutionSource = colSource
)

// Errors returned by actress merge operations for invalid or conflicting inputs.
var (
	ErrActressMergeSameID           = errors.New("target_id and source_id must be different")
	ErrActressMergeInvalidID        = errors.New("target_id and source_id must be greater than 0")
	ErrActressMergeUniqueConstraint = errors.New("merge would violate unique constraints")
)

// ActressMergeConflict describes a single field conflict between two actresses being merged.
type ActressMergeConflict struct {
	Field             string `json:"field"`
	TargetValue       any    `json:"target_value,omitempty"`
	SourceValue       any    `json:"source_value,omitempty"`
	DefaultResolution string `json:"default_resolution"`
}

// ActressMergePreview holds the preview of a merge operation before execution.
type ActressMergePreview struct {
	Policy             string                          `json:"policy"`
	Fields             []ActressMergeField             `json:"fields"`
	Target             models.Actress                  `json:"target"`
	Source             models.Actress                  `json:"source"`
	ProposedMerged     models.Actress                  `json:"proposed_merged"`
	Conflicts          []ActressMergeConflict          `json:"conflicts"`
	DefaultResolutions map[string]string               `json:"default_resolutions"`
	ConflictByField    map[string]ActressMergeConflict `json:"-"`
}

// ActressMergeResult holds the result of a completed merge operation.
type ActressMergeResult struct {
	MergedActress     models.Actress `json:"merged_actress"`
	MergedFromID      uint           `json:"merged_from_id"`
	UpdatedMovies     int            `json:"updated_movies"`
	ConflictsResolved int            `json:"conflicts_resolved"`
	AliasesAdded      int            `json:"aliases_added"`
}

// MergePlan captures immutable merge identity and normalized field decisions.
type MergePlan struct {
	TargetID  uint
	SourceID  uint
	decisions mergeDecisions
}

// actressMerger handles actress merge operations, extracted from ActressRepository
// to keep the repository focused on CRUD and the merge logic independently testable.
type actressMerger struct {
	repo ActressRepositoryInterface
}

// moveMovieAssociations moves movie associations from source actress to target actress.
// Returns count of updated movies. Uses the provided transaction.
func moveMovieAssociations(tx *gorm.DB, sourceID, targetID uint) (int, error) {
	// A legacy row whose movie key is NULL or missing cannot project onto a
	// movie, and the inner join below cannot transfer it. Remove it
	// transactionally before deleting the source identity.
	if err := tx.Exec(`
DELETE FROM movie_actresses
WHERE actress_id = ?
  AND (
      movie_content_id IS NULL
      OR NOT EXISTS (
          SELECT 1 FROM movies m
          WHERE m.content_id = movie_actresses.movie_content_id
      )
  )`, sourceID).Error; err != nil {
		return 0, err
	}

	// Use the join table to find only movies that reference the source actress,
	// avoiding a full-table scan that loads every movie into memory.
	var movieContentIDs []string
	if err := tx.Model(&models.Movie{}).
		Select("movies.content_id").
		Joins("JOIN movie_actresses ON movie_actresses.movie_content_id = movies.content_id").
		Where("movie_actresses.actress_id = ?", sourceID).
		Pluck("content_id", &movieContentIDs).Error; err != nil {
		return 0, err
	}
	if len(movieContentIDs) == 0 {
		return 0, nil
	}

	var movies []models.Movie
	if err := tx.Preload("Actresses").Where("content_id IN ?", movieContentIDs).Find(&movies).Error; err != nil {
		return 0, err
	}

	updatedMovies := 0
	for _, movie := range movies {
		hasSource := false
		hasTarget := false
		nextActresses := make([]models.Actress, 0, len(movie.Actresses)+1)

		for _, actress := range movie.Actresses {
			switch actress.ID {
			case sourceID:
				hasSource = true
				if !hasTarget {
					nextActresses = append(nextActresses, models.Actress{ID: targetID})
					hasTarget = true
				}
			case targetID:
				if !hasTarget {
					nextActresses = append(nextActresses, actress)
					hasTarget = true
				}
			default:
				nextActresses = append(nextActresses, actress)
			}
		}

		if !hasSource {
			continue
		}

		stub := models.Movie{ContentID: movie.ContentID}
		if err := tx.Model(&stub).Association("Actresses").Replace(nextActresses); err != nil {
			return updatedMovies, err
		}
		updatedMovies++
	}

	return updatedMovies, nil
}

func removeLegacyActressAssociationTx(tx *gorm.DB, movieContentID string, actressID uint) error {
	return tx.Exec(
		"DELETE FROM movie_actresses WHERE movie_content_id = ? AND actress_id = ?",
		movieContentID, actressID,
	).Error
}

func actressCanonicalTranslationKey(actress *models.Actress) string {
	if actress == nil {
		return ""
	}
	parts := []string{
		models.NormalizeActressNameKey(actress.FirstName),
		models.NormalizeActressNameKey(actress.LastName),
		models.NormalizeActressNameKey(actress.JapaneseName),
	}
	if parts[0] == "" && parts[1] == "" && parts[2] == "" {
		return ""
	}
	return strings.Join(parts, "\x00")
}

func mergeMovieCreditTx(tx *gorm.DB, source, target *models.MovieCredit, beforeTransfer func() error) error {
	updates := map[string]interface{}{colUpdatedAt: time.Now().UTC()}
	if source.UserOverride && !target.UserOverride {
		updates["override_name"] = source.OverrideName
		updates["user_override"] = true
	}
	if source.Suppressed && !target.Suppressed {
		updates["suppressed"] = true
	}
	if source.Origin == string(models.CreditOriginUser) && target.Origin != string(models.CreditOriginUser) {
		updates["origin"] = string(models.CreditOriginUser)
	}
	if source.DisplayForceCanonical && !target.DisplayForceCanonical {
		updates[colForceCanonical] = true
	}
	if source.ManualOrder != nil && target.ManualOrder == nil {
		updates["manual_order"] = *source.ManualOrder
	}
	if source.OrderPinned && !target.OrderPinned {
		updates["order_index"] = source.OrderIndex
		updates["order_pinned"] = true
	}
	if len(updates) > 1 {
		if err := tx.Model(&models.MovieCredit{}).Where("id = ?", target.ID).Updates(updates).Error; err != nil {
			return err
		}
	}
	if beforeTransfer != nil {
		if err := beforeTransfer(); err != nil {
			return err
		}
	}
	if err := transferCollisionsTx(tx, source.ID, target.ID); err != nil {
		return err
	}
	return tx.Where("id = ?", source.ID).Delete(&models.MovieCredit{}).Error
}

func moveCredits(tx *gorm.DB, sourceID, targetID uint, targetCanonicalName, sourceCanonicalName, mergedCanonicalName string) error {
	var sourceCredits []models.MovieCredit
	if err := tx.Where("actress_id = ?", sourceID).Find(&sourceCredits).Error; err != nil {
		return err
	}
	for i := range sourceCredits {
		sc := &sourceCredits[i]
		var targetCredit models.MovieCredit
		err := tx.Model(&models.MovieCredit{}).
			Where("movie_content_id = ? AND actress_id = ?", sc.MovieContentID, targetID).
			First(&targetCredit).Error
		if err == nil {
			var beforeTransfer func() error
			if sc.Suppressed || targetCredit.Suppressed {
				beforeTransfer = func() error {
					return removeLegacyActressAssociationTx(tx, sc.MovieContentID, targetID)
				}
			}
			if err := mergeMovieCreditTx(tx, sc, &targetCredit, beforeTransfer); err != nil {
				return err
			}
		} else if errors.Is(err, gorm.ErrRecordNotFound) {
			if err := tx.Model(&models.MovieCredit{}).Where("id = ?", sc.ID).Updates(map[string]interface{}{
				"actress_id": targetID,
				colUpdatedAt: time.Now().UTC(),
			}).Error; err != nil {
				return err
			}
			if sc.Suppressed {
				if err := removeLegacyActressAssociationTx(tx, sc.MovieContentID, targetID); err != nil {
					return err
				}
			}
		} else {
			return err
		}
	}

	return reconcileMergedActressTranslationsTx(tx, targetID, sourceID, targetCanonicalName, sourceCanonicalName, mergedCanonicalName)
}

func deleteActressTranslationsTx(tx *gorm.DB, actressID uint) error {
	if err := tx.Where("actress_id = ?", actressID).Delete(&models.ActressTranslation{}).Error; err != nil {
		return wrapDBErr("delete", fmt.Sprintf("translations for actress %d", actressID), err)
	}
	return nil
}

func reconcileMergedActressTranslationsTx(tx *gorm.DB, targetID, sourceID uint, targetCanonicalName, sourceCanonicalName, mergedCanonicalName string) error {
	targetKey := targetCanonicalName
	sourceKey := sourceCanonicalName
	mergedKey := mergedCanonicalName
	keepTarget := mergedKey != "" && mergedKey == targetKey
	keepSource := mergedKey != "" && mergedKey == sourceKey

	if !keepTarget && !keepSource {
		if err := deleteActressTranslationsTx(tx, targetID); err != nil {
			return err
		}
		return deleteActressTranslationsTx(tx, sourceID)
	}
	if !keepTarget {
		if err := deleteActressTranslationsTx(tx, targetID); err != nil {
			return err
		}
	}
	if !keepSource {
		return deleteActressTranslationsTx(tx, sourceID)
	}

	var targetTranslations []models.ActressTranslation
	if keepTarget {
		if err := tx.Where("actress_id = ?", targetID).Find(&targetTranslations).Error; err != nil {
			return wrapDBErr("find", fmt.Sprintf("translation languages for actress %d", targetID), err)
		}
	}
	targetLanguages := make(map[string]struct{}, len(targetTranslations))
	for i := range targetTranslations {
		normalized := normalizeTranslationLanguage(targetTranslations[i].Language)
		targetLanguages[normalized] = struct{}{}
		if targetTranslations[i].Language != normalized {
			if err := tx.Model(&targetTranslations[i]).Update("language", normalized).Error; err != nil {
				return wrapDBErr("update", fmt.Sprintf("actress translation %d/%s", targetID, normalized), err)
			}
		}
	}
	var sourceTranslations []models.ActressTranslation
	if err := tx.Where("actress_id = ?", sourceID).Find(&sourceTranslations).Error; err != nil {
		return wrapDBErr("find", fmt.Sprintf("translation languages for actress %d", sourceID), err)
	}
	for i := range sourceTranslations {
		normalized := normalizeTranslationLanguage(sourceTranslations[i].Language)
		if _, overlaps := targetLanguages[normalized]; overlaps {
			if err := tx.Delete(&sourceTranslations[i]).Error; err != nil {
				return wrapDBErr("delete", fmt.Sprintf("overlapping translations for actress %d", sourceID), err)
			}
			continue
		}
		if sourceTranslations[i].Language != normalized {
			if err := tx.Model(&sourceTranslations[i]).Update("language", normalized).Error; err != nil {
				return wrapDBErr("update", fmt.Sprintf("actress translation %d/%s", sourceID, normalized), err)
			}
		}
	}
	if err := tx.Model(&models.ActressTranslation{}).Where("actress_id = ?", sourceID).Update("actress_id", targetID).Error; err != nil {
		return wrapDBErr("move", fmt.Sprintf("translations from actress %d to %d", sourceID, targetID), err)
	}
	return nil
}

// upsertActressAliases creates or updates actress alias records through the
// normalized ownership guard. Uses the provided transaction.
func upsertActressAliases(tx *gorm.DB, aliases []string, canonicalName string) error {
	canonicalName = strings.TrimSpace(canonicalName)
	canonicalKey := models.NormalizeActressNameKey(canonicalName)
	if canonicalName == "" {
		return nil
	}

	seen := make(map[string]bool)
	for _, alias := range aliases {
		alias = strings.TrimSpace(alias)
		key := models.NormalizeActressNameKey(alias)
		if alias == "" || key == canonicalKey || seen[key] {
			continue
		}
		seen[key] = true

		entry := models.ActressAlias{
			AliasName:     alias,
			CanonicalName: canonicalName,
		}
		if err := claimNormalizedActressAliasTx(tx, &entry); err != nil {
			return err
		}
	}

	return nil
}

// loadPair loads and validates a pair of actresses for merge operations.
func (m *actressMerger) loadPair(ctx context.Context, targetID, sourceID uint) (*models.Actress, *models.Actress, error) {
	if targetID == 0 || sourceID == 0 {
		return nil, nil, ErrActressMergeInvalidID
	}
	if targetID == sourceID {
		return nil, nil, ErrActressMergeSameID
	}

	target, err := m.repo.FindByID(ctx, targetID)
	if err != nil {
		return nil, nil, err
	}
	source, err := m.repo.FindByID(ctx, sourceID)
	if err != nil {
		return nil, nil, err
	}
	return target, source, nil
}

// PreviewMerge previews a merge between two actresses without modifying the database.
func (m *actressMerger) PreviewMerge(ctx context.Context, targetID, sourceID uint) (*ActressMergePreview, error) {
	return m.previewWithOptions(ctx, targetID, sourceID, ActressMergeOptions{})
}

func (m *actressMerger) previewWithOptions(ctx context.Context, targetID, sourceID uint, options ActressMergeOptions) (*ActressMergePreview, error) {
	decisions, err := normalizeActressMergeOptions(options)
	if err != nil {
		return nil, err
	}
	target, source, err := m.loadPair(ctx, targetID, sourceID)
	if err != nil {
		return nil, err
	}

	conflicts := buildActressMergeConflicts(target, source)
	defaultResolutions := defaultResolutionsFromConflicts(conflicts)
	merged := mergeActressValuesResolved(target, source, decisions)

	canonicalName := canonicalActressName(&merged)
	merged.Aliases, _, _ = mergeAliasValues(target.Aliases, collectActressAliasCandidates(source), canonicalName) // 3rd return (added aliases) not needed at call site

	byField := make(map[string]ActressMergeConflict, len(conflicts))
	for _, conflict := range conflicts {
		byField[conflict.Field] = conflict
	}

	return &ActressMergePreview{
		Policy:             decisions.policy,
		Fields:             actressMergeFields(target, source, &merged, decisions.policy),
		Target:             *target,
		Source:             *source,
		ProposedMerged:     merged,
		Conflicts:          conflicts,
		DefaultResolutions: defaultResolutions,
		ConflictByField:    byField,
	}, nil
}

// PlanMerge validates and normalizes field decisions without modifying the database.
func (m *actressMerger) PlanMerge(ctx context.Context, targetID, sourceID uint, resolutions map[string]string) (*MergePlan, error) {
	return m.planWithOptions(ctx, targetID, sourceID, ActressMergeOptions{Resolutions: resolutions})
}

func (m *actressMerger) planWithOptions(ctx context.Context, targetID, sourceID uint, options ActressMergeOptions) (*MergePlan, error) {
	decisions, err := normalizeActressMergeOptions(options)
	if err != nil {
		return nil, err
	}

	if _, _, err := m.loadPair(ctx, targetID, sourceID); err != nil {
		return nil, err
	}
	return &MergePlan{
		TargetID:  targetID,
		SourceID:  sourceID,
		decisions: decisions,
	}, nil
}

// ExecuteMerge applies a MergePlan to transaction-current actress rows.
// It performs the row updates, association moves, alias upserts, and source deletion.
// The db parameter provides the database connection for the transaction boundary.
func (m *actressMerger) ExecuteMerge(ctx context.Context, plan *MergePlan, db *DB) (*ActressMergeResult, error) {
	targetID := plan.TargetID
	sourceID := plan.SourceID

	var mergedRecord models.Actress
	updatedMovies := 0
	aliasesAdded := 0
	conflictsResolved := 0
	err := retryOnLocked(func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		var attemptMergedRecord models.Actress
		attemptUpdatedMovies := 0
		attemptAliasesAdded := 0
		attemptConflictsResolved := 0
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			contentIDs, err := movieContentIDsForActressesTx(tx, targetID, sourceID)
			if err != nil {
				return err
			}
			before, err := captureMovieRenderSnapshotsTx(tx, contentIDs)
			if err != nil {
				return err
			}
			var source, previousTarget models.Actress
			if err := tx.First(&source, sourceID).Error; err != nil {
				return wrapDBErr("load", fmt.Sprintf("merge source actress %d", sourceID), err)
			}
			if err := tx.First(&previousTarget, targetID).Error; err != nil {
				return wrapDBErr("load", fmt.Sprintf("merge target actress %d", targetID), err)
			}

			if err := revokeActressSyncNameTx(tx, targetID); err != nil {
				return err
			}
			if err := revokeActressSyncNameTx(tx, sourceID); err != nil {
				return err
			}
			merged := mergeActressValuesResolved(&previousTarget, &source, plan.decisions)
			canonicalName := canonicalActressName(&merged)
			sourceCandidates := collectActressAliasCandidates(&source)
			merged.Aliases, attemptAliasesAdded, _ = mergeAliasValues(previousTarget.Aliases, sourceCandidates, canonicalName)
			sourceAliasUpserts := sourceAliasesForUpsert(splitAliasList(source.Aliases), canonicalName)
			attemptConflictsResolved = len(buildActressMergeConflicts(&previousTarget, &source))

			if merged.DMMID > 0 {
				var existing models.Actress
				checkErr := tx.Where("dmm_id = ? AND id NOT IN ?", merged.DMMID, []uint{targetID, sourceID}).First(&existing).Error
				if checkErr == nil {
					return fmt.Errorf("%w: dmm_id %d is already used by actress #%d", ErrActressMergeUniqueConstraint, merged.DMMID, existing.ID)
				}
				if checkErr != nil && !errors.Is(checkErr, gorm.ErrRecordNotFound) {
					return wrapDBErr("find", fmt.Sprintf("actress by dmm_id %d for merge", merged.DMMID), checkErr)
				}
			}
			if merged.DMMID > 0 && merged.DMMID == source.DMMID {
				if previousTarget.DMMID != source.DMMID {
					tempDMMID := -int(sourceID)
					if err := tx.Model(&models.Actress{}).Where("id = ?", sourceID).Update(colDMMID, tempDMMID).Error; err != nil {
						return wrapDBErr("update", fmt.Sprintf("merge actress %d temp dmm_id", sourceID), err)
					}
				}
			}

			if err := tx.Model(&models.Actress{}).Where("id = ?", targetID).Updates(map[string]any{
				colDMMID:                merged.DMMID,
				colFirstName:            merged.FirstName,
				colLastName:             merged.LastName,
				colJapaneseName:         merged.JapaneseName,
				"thumb_url":             merged.ThumbURL,
				"aliases":               merged.Aliases,
				colVerified:             merged.Verified,
				colOrigin:               merged.Origin,
				colAmbiguityQuarantined: merged.AmbiguityQuarantined,
				colUpdatedAt:            time.Now().UTC(),
			}).Error; err != nil {
				if IsDuplicateKey(err) {
					return ErrActressMergeUniqueConstraint
				}
				return wrapDBErr("update", fmt.Sprintf("merge actress %d", targetID), err)
			}
			// A manually merged identity must not inherit import-name eligibility,
			// even when its canonical names happen to remain unchanged.
			if err := revokeImportNameManagementTx(tx, targetID); err != nil {
				return err
			}
			if err := transitionActressCanonicalNamesForMergeTx(tx, targetID, sourceID, &previousTarget); err != nil {
				return wrapDBErr("merge", fmt.Sprintf("stored aliases from actress %d", targetID), err)
			}
			if err := transitionActressCanonicalNamesForMergeTx(tx, targetID, sourceID, &source); err != nil {
				return wrapDBErr("merge", fmt.Sprintf("stored aliases from actress %d", sourceID), err)
			}

			var moveErr error
			attemptUpdatedMovies, moveErr = moveMovieAssociations(tx, sourceID, targetID)
			if moveErr != nil {
				return wrapDBErr("merge", fmt.Sprintf("actress movie associations from %d to %d", sourceID, targetID), moveErr)
			}

			if err := moveCredits(tx, sourceID, targetID, actressCanonicalTranslationKey(&previousTarget), actressCanonicalTranslationKey(&source), actressCanonicalTranslationKey(&merged)); err != nil {
				return wrapDBErr("merge", fmt.Sprintf("movie credits from %d to %d", sourceID, targetID), err)
			}

			if merged.Verified {
				if err := resolveCandidateIdentityCollisionsTx(tx, targetID); err != nil {
					return err
				}
			}
			if err := reconcileActressCollisionsTx(tx, targetID); err != nil {
				return err
			}
			if merged.Verified {
				if err := restoreActressProjectionTx(tx, targetID); err != nil {
					return err
				}
			}

			if err := moveCreditReassignmentsTx(tx, sourceID, targetID); err != nil {
				return wrapDBErr("merge", fmt.Sprintf("credit reassignments from %d to %d", sourceID, targetID), err)
			}

			if err := upsertActressAliases(tx, sourceAliasUpserts, canonicalName); err != nil {
				return wrapDBErr("merge", fmt.Sprintf("actress aliases for %s", canonicalName), err)
			}

			if err := deleteCandidateDismissalTx(tx, sourceID); err != nil {
				return err
			}
			if err := tx.Delete(&models.Actress{}, sourceID).Error; err != nil {
				return wrapDBErr("delete", fmt.Sprintf("merge source actress %d", sourceID), err)
			}
			if err := recomputeActressCandidateQuarantineTx(tx); err != nil {
				return err
			}
			if err := invalidateChangedMovieRenderInputsTx(tx, before, contentIDs); err != nil {
				return err
			}
			if err := tx.First(&attemptMergedRecord, targetID).Error; err != nil {
				return wrapDBErr("load", fmt.Sprintf("merged target actress %d", targetID), err)
			}
			return nil
		})
		if err != nil {
			return err
		}
		mergedRecord = attemptMergedRecord
		updatedMovies = attemptUpdatedMovies
		aliasesAdded = attemptAliasesAdded
		conflictsResolved = attemptConflictsResolved
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &ActressMergeResult{
		MergedActress:     mergedRecord,
		MergedFromID:      sourceID,
		UpdatedMovies:     updatedMovies,
		ConflictsResolved: conflictsResolved,
		AliasesAdded:      aliasesAdded,
	}, nil
}

// Merge computes a merge plan and executes it in one call.
// For finer control, use PlanMerge + ExecuteMerge separately.
func (m *actressMerger) Merge(ctx context.Context, targetID, sourceID uint, resolutions map[string]string, db *DB) (*ActressMergeResult, error) {
	plan, err := m.PlanMerge(ctx, targetID, sourceID, resolutions)
	if err != nil {
		return nil, err
	}
	return m.ExecuteMerge(ctx, plan, db)
}
