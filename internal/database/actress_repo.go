package database

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/models"
)

// ActressRepository persists and queries actress records, providing CRUD, lookup, search, and merge operations on top of BaseRepository.
type ActressRepository struct {
	*BaseRepository[models.Actress, uint]
	merger *actressMerger
}

// NewActressRepository constructs an ActressRepository backed by the given DB with the default sort order for listing actresses.
func NewActressRepository(db *DB) *ActressRepository {
	repo := &ActressRepository{
		BaseRepository: NewBaseRepository[models.Actress, uint](
			db, "actress",
			func(a models.Actress) string { return fmt.Sprintf("%d", a.ID) },
			withDefaultOrder[models.Actress, uint]("japanese_name ASC, last_name ASC, first_name ASC, id ASC"),
			WithNewEntity[models.Actress, uint](func() models.Actress { return models.Actress{} }),
		),
	}
	repo.merger = &actressMerger{repo: repo}
	return repo
}

func actressCanonicalNameChanged(previous *models.Actress, firstName, lastName, japaneseName string) bool {
	return previous == nil || previous.FirstName != firstName || previous.LastName != lastName || previous.JapaneseName != japaneseName
}

// Create inserts a new actress record.
func (r *ActressRepository) Create(ctx context.Context, actress *models.Actress) error {
	if actress.Origin == "" {
		actress.Verified = true
		actress.Origin = ActressOriginUser
	}
	return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(actress).Error; err != nil {
			return wrapDBErr("create", fmt.Sprintf("actress %s", actress.FullName()), err)
		}
		return recomputeActressCandidateQuarantineTx(tx)
	})
}

func (r *ActressRepository) mutateActressTx(ctx context.Context, id uint, fn func(*gorm.DB) error) error {
	return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return mutateActressRenderInputsTx(tx, []uint{id}, func() error {
			return fn(tx)
		})
	})
}

// Update saves all fields of the given actress record.
func (r *ActressRepository) Update(ctx context.Context, actress *models.Actress) error {
	if actress == nil {
		return wrapDBErr("update", "nil actress", ErrInvalidLookup)
	}
	if actress.ID == 0 {
		return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Save(actress).Error; err != nil {
				return wrapDBErr("update", fmt.Sprintf("actress %s", actress.JapaneseName), err)
			}
			return recomputeActressCandidateQuarantineTx(tx)
		})
	}
	return r.mutateActressTx(ctx, actress.ID, func(tx *gorm.DB) error {
		var current models.Actress
		if err := tx.First(&current, actress.ID).Error; err != nil {
			return wrapDBErr("update", fmt.Sprintf("actress %d", actress.ID), err)
		}
		if err := revokeActressSyncNameTx(tx, actress.ID); err != nil {
			return err
		}
		canonicalChanged := actressCanonicalNameChanged(&current, actress.FirstName, actress.LastName, actress.JapaneseName)
		if canonicalChanged && current.Origin == ActressOriginImport || current.Origin == ActressOriginUser && actress.Origin == ActressOriginImport {
			actress.Origin = ActressOriginUser
		}
		identityChanged := canonicalChanged || current.ThumbURL != actress.ThumbURL
		catalogChanged := identityChanged || current.DMMID != actress.DMMID ||
			current.Aliases != actress.Aliases || current.Verified != actress.Verified ||
			current.Origin != actress.Origin || current.NameKey != actress.NameKey
		if !catalogChanged {
			*actress = current
			return nil
		}
		actress.AmbiguityQuarantined = current.AmbiguityQuarantined
		if err := tx.Save(actress).Error; err != nil {
			return wrapDBErr("update", fmt.Sprintf("actress %s", actress.JapaneseName), err)
		}
		return finalizeActressIdentityTx(tx, actress.ID, &current, actress.FirstName, actress.LastName, actress.JapaneseName, actressFinalizeOpts{
			refreshSnapshot:     true,
			runTransition:       identityChanged,
			reconcileCollision:  identityChanged,
			recomputeQuarantine: true,
		})
	})
}

// RenameNameFields updates only the editable name columns (first_name, last_name, japanese_name) of the actress identified by id.
func (r *ActressRepository) RenameNameFields(ctx context.Context, id uint, firstName, lastName, japaneseName string) error {
	return r.renameIdentityFields(ctx, id, firstName, lastName, japaneseName, nil)
}

// RenameIdentityFields applies an explicit identity edit: canonical name fields plus the thumbnail.
func (r *ActressRepository) RenameIdentityFields(ctx context.Context, id uint, firstName, lastName, japaneseName, thumbURL string) error {
	return r.renameIdentityFields(ctx, id, firstName, lastName, japaneseName, &thumbURL)
}

func (r *ActressRepository) updateActressColumnsTx(
	ctx context.Context,
	id uint,
	op string,
	firstName, lastName, japaneseName string,
	updates map[string]any,
	promoteImportOrigin bool,
	opts actressFinalizeOpts,
) error {
	return r.mutateActressTx(ctx, id, func(tx *gorm.DB) error {
		var current models.Actress
		if err := tx.First(&current, id).Error; err != nil {
			return wrapDBErr(op, fmt.Sprintf("actress %d", id), err)
		}
		if err := revokeActressSyncNameTx(tx, id); err != nil {
			return err
		}
		if promoteImportOrigin && actressCanonicalNameChanged(&current, firstName, lastName, japaneseName) && current.Origin == ActressOriginImport {
			updates["origin"] = ActressOriginUser
		}
		if err := tx.Model(&models.Actress{}).Where("id = ?", id).Updates(updates).Error; err != nil {
			return wrapDBErr(op, fmt.Sprintf("actress %d", id), err)
		}
		return finalizeActressIdentityTx(tx, id, &current, firstName, lastName, japaneseName, opts)
	})
}

func (r *ActressRepository) renameIdentityFields(ctx context.Context, id uint, firstName, lastName, japaneseName string, thumbURL *string) error {
	if id == 0 {
		return wrapDBErr("rename", "actress id 0", ErrInvalidLookup)
	}
	updates := map[string]any{
		colFirstName:    firstName,
		colLastName:     lastName,
		colJapaneseName: japaneseName,
	}
	if thumbURL != nil {
		updates[colThumbURL] = *thumbURL
	}
	return r.updateActressColumnsTx(ctx, id, "rename", firstName, lastName, japaneseName, updates, true, actressFinalizeOpts{
		refreshSnapshot:     true,
		runTransition:       true,
		reconcileCollision:  true,
		recomputeQuarantine: true,
	})
}

func refreshIdentitySnapshotCreditsTx(tx *gorm.DB, actressID uint, previous *models.Actress, firstName, lastName, japaneseName string) error {
	if previous == nil {
		return nil
	}
	previousName := strings.TrimSpace(previous.FullName())
	if previousName == "" {
		return nil
	}
	updated := models.Actress{FirstName: firstName, LastName: lastName, JapaneseName: japaneseName}
	name := updated.FullName()
	if strings.TrimSpace(name) == "" {
		return nil
	}
	matchingName := tx.Where("credited_name = ?", previousName)
	if (previous.FirstName == "") != (previous.LastName == "") {
		matchingName = matchingName.Or(`
			credited_name = ? AND source = 'legacy' AND legacy_inferred = ?
			AND override_name = '' AND display_force_canonical = ?
			AND NOT EXISTS (
				SELECT 1 FROM credit_collisions cc
				WHERE cc.credit_id = movie_credits.id AND cc.field IN (?, ?)
			)
			AND NOT EXISTS (
				SELECT 1 FROM movie_credit_reassignments mr
				WHERE mr.movie_content_id = movie_credits.movie_content_id
				AND mr.target_actress_id = movie_credits.actress_id
			)`, previous.LastName+" "+previous.FirstName, true, false,
			models.CreditFieldCreditedName, models.CreditFieldIdentityLink)
	}
	if err := tx.Model(&models.MovieCredit{}).
		Where("actress_id = ? AND user_override = ? AND origin = ? AND source IN (?, ?)", actressID, false, string(models.CreditOriginUser), "", "legacy").
		Where(matchingName).
		Updates(map[string]interface{}{
			"credited_name": name,
			"credited_japanese_name": gorm.Expr(
				"CASE WHEN TRIM(credited_japanese_name) = ? THEN ? ELSE credited_japanese_name END",
				strings.TrimSpace(previous.JapaneseName), strings.TrimSpace(japaneseName),
			),
		}).Error; err != nil {
		return wrapDBErr("refresh", fmt.Sprintf("identity snapshot credits for actress %d", actressID), err)
	}
	return nil
}

// FindByID loads an actress by its primary key.
func (r *ActressRepository) FindByID(ctx context.Context, id uint) (*models.Actress, error) {
	return r.BaseRepository.FindByID(ctx, id)
}

// Delete removes the actress with the given primary key.
func (r *ActressRepository) Delete(ctx context.Context, id uint) error {
	return r.mutateActressTx(ctx, id, func(tx *gorm.DB) error {
		if err := deleteCreditReassignmentsTx(tx, "source_actress_id = ? OR target_actress_id = ?", fmt.Sprintf("actress %d", id), id, id); err != nil {
			return err
		}
		if err := deleteCreditRecordsDeferredTx(tx, "credit_id IN (SELECT id FROM movie_credits WHERE actress_id = ?)", "actress_id = ?", id, fmt.Sprintf("actress %d", id)); err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM movie_actresses WHERE actress_id = ?", id).Error; err != nil {
			return wrapDBErr("delete", fmt.Sprintf("legacy actress associations for %d", id), err)
		}
		if err := deleteActressTranslationsTx(tx, id); err != nil {
			return err
		}
		if err := deleteCandidateDismissalTx(tx, id); err != nil {
			return err
		}
		if err := tx.Delete(&models.Actress{}, id).Error; err != nil {
			return wrapDBErr("delete", fmt.Sprintf("actress %d", id), err)
		}
		return recomputeActressCandidateQuarantineTx(tx)
	})
}

// Count returns the total number of actress records.
func (r *ActressRepository) Count(ctx context.Context) (int64, error) {
	return countRows(r.catalogQuery(ctx).Model(&models.Actress{}), "actresses")
}

// FindByDMMID loads the actress with the given DMM identifier, returning ErrNotFound when the id is zero and ErrInvalidLookup when negative.
func (r *ActressRepository) FindByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	if dmmID < 0 {
		return nil, wrapDBErr("find", fmt.Sprintf("actress by dmm_id %d", dmmID), ErrInvalidLookup)
	}
	if dmmID == 0 {
		return nil, wrapDBErr("find", fmt.Sprintf("actress by dmm_id %d", dmmID), ErrNotFound)
	}
	return findFirst[models.Actress](r.GetDB().WithContext(ctx), "find", fmt.Sprintf("actress by dmm_id %d", dmmID), "dmm_id = ?", dmmID)
}

// FindByJapaneseName loads the first actress matching the given Japanese name, preferring higher DMM ids when duplicates exist.
func (r *ActressRepository) FindByJapaneseName(ctx context.Context, name string) (*models.Actress, error) {
	return findFirst[models.Actress](r.GetDB().WithContext(ctx).Order("dmm_id DESC, id ASC"), "find", fmt.Sprintf("actress %s", name), "japanese_name = ?", name)
}

// FindByFirstNameLastName loads the first actress matching the given first and last name, preferring higher DMM ids when duplicates exist.
func (r *ActressRepository) FindByFirstNameLastName(ctx context.Context, firstName, lastName string) (*models.Actress, error) {
	return findFirst[models.Actress](r.GetDB().WithContext(ctx).Order("dmm_id DESC, id ASC"), "find", fmt.Sprintf("actress %s %s", lastName, firstName), "first_name = ? AND last_name = ?", firstName, lastName)
}

// FindByJapaneseNameAndDMMID loads an actress by Japanese name and DMM id, falling back to whichever identifier is provided when only one is set.
func (r *ActressRepository) FindByJapaneseNameAndDMMID(ctx context.Context, name string, dmmID int) (*models.Actress, error) {
	if name != "" && dmmID > 0 {
		return findFirst[models.Actress](r.GetDB().WithContext(ctx), "find", fmt.Sprintf("actress %s dmm_id %d", name, dmmID), "japanese_name = ? AND dmm_id = ?", name, dmmID)
	} else if name != "" {
		return r.FindByJapaneseName(ctx, name)
	} else if dmmID > 0 {
		return r.FindByDMMID(ctx, dmmID)
	}
	return nil, wrapDBErr("find", "actress by japanese_name and dmm_id", ErrInvalidLookup)
}

// ListAll returns every actress record in the default sort order.
func (r *ActressRepository) ListAll(ctx context.Context) ([]models.Actress, error) {
	return findAll[models.Actress](r.catalogQuery(ctx).Order(r.defaultOrder), "list", "actresses")
}

// FindOrCreate returns the existing actress with the given Japanese name, or creates a new record when none is found.
func (r *ActressRepository) FindOrCreate(ctx context.Context, actress *models.Actress) error {
	if actress.JapaneseName != "" {
		existing, err := r.FindByJapaneseName(ctx, actress.JapaneseName)
		if err == nil {
			*actress = *existing
			return nil
		}
	}

	return r.Create(ctx, actress)
}

// List returns a page of actresses limited by limit and offset.
func (r *ActressRepository) List(ctx context.Context, limit, offset int) ([]models.Actress, error) {
	query := r.catalogQuery(ctx).Order(r.defaultOrder)
	if limit > 0 {
		query = query.Limit(limit)
	}
	if offset > 0 {
		query = query.Offset(offset)
	}
	return findAll[models.Actress](query, "list", "actresses")
}

// Search returns up to 50 actresses matching the query, or up to 100 when the query is empty.
func (r *ActressRepository) Search(ctx context.Context, query string) ([]models.Actress, error) {
	if query == "" {
		return findAll[models.Actress](r.catalogQuery(ctx).Limit(100).Order("japanese_name ASC, last_name ASC, first_name ASC"), "find", "actresses")
	}

	searchPattern := "%" + query + "%"
	return findAll[models.Actress](
		r.catalogQuery(ctx).Where(actressSearchCondition, searchPattern, searchPattern, searchPattern, searchPattern).
			Order("japanese_name ASC, last_name ASC, first_name ASC").Limit(50),
		"search", "actresses",
	)
}

// PreviewMerge computes a non-persistent preview of merging the source actress into the target actress.
func (r *ActressRepository) PreviewMerge(ctx context.Context, targetID, sourceID uint) (*ActressMergePreview, error) {
	return r.merger.PreviewMerge(ctx, targetID, sourceID)
}

// Merge computes a merge plan for the source actress into the target and executes it within a transaction.
func (r *ActressRepository) Merge(ctx context.Context, targetID, sourceID uint, resolutions map[string]string) (*ActressMergeResult, error) {
	return r.merger.Merge(ctx, targetID, sourceID, resolutions, r.GetDB())
}

// Actress origin values mark who owns an identity row.
const (
	ActressOriginUser   = "user"
	ActressOriginImport = "import"
	ActressOriginScrape = "scrape"
)

// FindVerifiedByDMMID loads a verified identity by its DMM ID.
func (r *ActressRepository) FindVerifiedByDMMID(ctx context.Context, dmmID int) (*models.Actress, error) {
	if dmmID <= 0 {
		return nil, fmt.Errorf("find verified actress by dmm %d: %w", dmmID, ErrNotFound)
	}
	return findFirstNotFound[models.Actress](r.GetDB().WithContext(ctx), fmt.Sprintf("verified actress by dmm %d", dmmID), "dmm_id = ? AND verified = ?", dmmID, true)
}

// FindVerifiedByAlias resolves an alias to its verified identity via the alias table and canonical-name matching.
func (r *ActressRepository) FindVerifiedByAlias(ctx context.Context, aliasName string) (*models.Actress, error) {
	aliases, err := normalizedActressAliasesTx(r.GetDB().WithContext(ctx), aliasName)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("find alias %s: %w", aliasName, ErrNotFound)
		}
		return nil, wrapDBErr("find", fmt.Sprintf("alias %s", aliasName), err)
	}
	found, err := r.FindVerifiedByExactName(ctx, aliases[0].CanonicalName, "", "")
	if err != nil {
		return nil, err
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("find verified actress for alias %s: %w", aliasName, ErrNotFound)
	}
	if len(found) > 1 {
		return nil, fmt.Errorf("find verified actress for alias %s: %w", aliasName, ErrActressAliasAmbiguous)
	}
	return &found[0], nil
}

// FindVerifiedByExactName returns verified identities matching the given name exactly (normalized).
func (r *ActressRepository) FindVerifiedByExactName(ctx context.Context, japaneseName, firstName, lastName string) ([]models.Actress, error) {
	keys := canonicalActressRepresentationKeys(&models.Actress{JapaneseName: japaneseName, FirstName: firstName, LastName: lastName})
	if len(keys) == 0 {
		return nil, nil
	}
	verified, err := findAll[models.Actress](r.GetDB().WithContext(ctx).Where("verified = ?", true).Order("id ASC"), "find", "verified actresses by canonical name")
	if err != nil {
		return nil, err
	}
	found := make([]models.Actress, 0)
	for i := range verified {
		if keySetsOverlap(keys, canonicalActressRepresentationKeys(&verified[i])) {
			found = append(found, verified[i])
		}
	}
	return found, nil
}

// ListCandidates returns pending, unverified identities, newest first.
func (r *ActressRepository) ListCandidates(ctx context.Context, limit, offset int) ([]models.Actress, error) {
	return r.listCandidates(ctx, false, limit, offset, "candidate actresses")
}

// CountCandidates returns the number of pending candidate identities.
func (r *ActressRepository) CountCandidates(ctx context.Context) (int64, error) {
	return r.countCandidates(ctx, false, "candidate actresses")
}

// PromoteCandidate marks a quarantined candidate as a verified user-owned identity with the user-confirmed canonical fields.
func (r *ActressRepository) PromoteCandidate(ctx context.Context, id uint, firstName, lastName, japaneseName, thumbURL string) error {
	firstName = strings.TrimSpace(firstName)
	lastName = strings.TrimSpace(lastName)
	japaneseName = strings.TrimSpace(japaneseName)
	thumbURL = strings.TrimSpace(thumbURL)
	if firstName == "" && japaneseName == "" {
		return wrapDBErr("promote", fmt.Sprintf("candidate %d: either first_name or japanese_name is required", id), ErrInvalidLookup)
	}
	return retryTx(r.GetDB(), ctx, func(tx *gorm.DB) error {
		return mutateActressRenderInputsTx(tx, []uint{id}, func() error {
			return promoteCandidateTx(tx, id, firstName, lastName, japaneseName, thumbURL)
		})
	})
}

func promoteCandidateTx(tx *gorm.DB, id uint, firstName, lastName, japaneseName, thumbURL string) error {
	updates := map[string]any{
		"verified":              true,
		"origin":                ActressOriginUser,
		colAmbiguityQuarantined: false,
		colFirstName:            firstName,
		colLastName:             lastName,
		colJapaneseName:         japaneseName,
		"thumb_url":             thumbURL,
	}
	var candidate models.Actress
	if err := tx.First(&candidate, id).Error; err != nil {
		return wrapDBErr("promote", fmt.Sprintf("candidate %d", id), err)
	}
	if candidate.Verified {
		return ErrCandidateAlreadyVerified
	}
	dismissed, err := candidateDismissedTx(tx, id)
	if err != nil {
		return err
	}
	if dismissed {
		return ErrCandidateDismissed
	}
	result := tx.Model(&models.Actress{}).Where("id = ? AND verified = ?", id, false).Updates(updates)
	if result.Error != nil {
		return wrapDBErr("promote", fmt.Sprintf("candidate %d", id), result.Error)
	}
	if result.RowsAffected != 1 {
		return ErrCandidateAlreadyVerified
	}
	return finalizeActressIdentityTx(tx, id, &candidate, firstName, lastName, japaneseName, actressFinalizeOpts{
		runTransition:       true,
		transitionOp:        "promote",
		resolveCandidate:    true,
		restoreProjection:   true,
		recomputeQuarantine: true,
	})
}

// SetUserOwned marks an identity as user-owned so curated imports cannot overwrite user corrections.
func (r *ActressRepository) SetUserOwned(ctx context.Context, id uint) error {
	err := r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := revokeActressSyncNameTx(tx, id); err != nil {
			return err
		}
		return tx.Model(&models.Actress{}).Where("id = ?", id).Update("origin", ActressOriginUser).Error
	})
	if err != nil {
		return wrapDBErr("set user owned", fmt.Sprintf("actress %d", id), err)
	}
	return nil
}

// UpdateCanonicalFields applies a user edit to the identity canonical fields, marks the row user-owned, and dirties crediting movies.
func (r *ActressRepository) UpdateCanonicalFields(ctx context.Context, id uint, firstName, lastName, japaneseName, thumbURL string) error {
	updates := map[string]any{
		colFirstName: firstName, colLastName: lastName, colJapaneseName: japaneseName,
		"thumb_url": thumbURL, "origin": ActressOriginUser, "verified": true, colAmbiguityQuarantined: false,
	}
	return r.updateActressColumnsTx(ctx, id, "update canonical", firstName, lastName, japaneseName, updates, false, actressFinalizeOpts{
		refreshSnapshot:     true,
		runTransition:       true,
		reconcileCollision:  true,
		restoreProjection:   true,
		recomputeQuarantine: true,
	})
}

// ActressImportOptions controls explicitly requested import behavior.
type ActressImportOptions struct {
	OverwriteNames       bool
	OverwriteLegacyNames bool
}

// ActressImportResult reports the committed identity outcome, not preflight guesses.
type ActressImportResult struct {
	Outcome string `json:"outcome"`
}

// ActressImportSummary tallies outcomes from ImportUpsertWithOptions calls.
type ActressImportSummary struct {
	Imported   int `json:"imported"`
	Skipped    int `json:"skipped"`
	Errors     int `json:"errors"`
	Created    int `json:"created"`
	Updated    int `json:"updated"`
	Unchanged  int `json:"unchanged"`
	Protected  int `json:"protected"`
	Conflicted int `json:"conflicted"`
}

const actressImportOutcomeUnchanged = "unchanged"

// Record updates s for a single ImportUpsertWithOptions result and error.
func (s *ActressImportSummary) Record(result *ActressImportResult, err error) {
	if err != nil {
		s.Errors++
		if result != nil && result.Outcome == "conflicted" {
			s.Conflicted++
		}
		return
	}
	switch result.Outcome {
	case "created":
		s.Created++
		s.Imported++
	case "updated":
		s.Updated++
		s.Imported++
	case actressImportOutcomeUnchanged:
		s.Unchanged++
		s.Skipped++
	case "protected":
		s.Protected++
		s.Skipped++
	}
}

// ErrActressImportIdentityConflict reports contradictory or ambiguous import references.
var ErrActressImportIdentityConflict = errors.New("conflicting import identity")

// ImportUpsert preserves the default canonical-field protection policy.
func (r *ActressRepository) ImportUpsert(ctx context.Context, incoming *models.Actress) error {
	_, err := r.ImportUpsertWithOptions(ctx, incoming, ActressImportOptions{})
	return err
}

// ImportUpsertWithOptions changes supplied nonempty names only when explicitly requested and the selected identity remains import-owned in the transaction.
func (r *ActressRepository) ImportUpsertWithOptions(ctx context.Context, incoming *models.Actress, options ActressImportOptions) (*ActressImportResult, error) {
	if incoming == nil {
		return nil, fmt.Errorf("import upsert: incoming actress must not be nil")
	}
	if options.OverwriteLegacyNames && !options.OverwriteNames {
		return nil, fmt.Errorf("import upsert: overwrite_legacy_names requires overwrite_names")
	}
	requested := *incoming
	if options.OverwriteNames {
		requested.FirstName = strings.TrimSpace(requested.FirstName)
		requested.LastName = strings.TrimSpace(requested.LastName)
		requested.JapaneseName = strings.TrimSpace(requested.JapaneseName)
		if requested.DMMID < 0 {
			return nil, fmt.Errorf("import upsert: negative DMM ID")
		}
	}
	var committed models.Actress
	var selectedID uint
	outcome := &ActressImportResult{}
	err := retryOnLocked(func() error {
		return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			working := requested
			incoming := &working
			transactionRepo := NewActressRepository(&DB{DB: tx})
			existing, err := transactionRepo.findImportMatch(ctx, incoming, options.OverwriteNames)
			if err != nil {
				return err
			}
			if selectedID != 0 && (existing == nil || existing.ID != selectedID) {
				return fmt.Errorf("load imported actress %d: identity changed during retry: %w", selectedID, ErrActressImportIdentityConflict)
			}
			if existing != nil {
				selectedID = existing.ID
			}
			if existing == nil {
				if options.OverwriteNames && incoming.FirstName == "" && incoming.JapaneseName == "" {
					return fmt.Errorf("import upsert: a new identity requires a name")
				}
				incoming.Verified = true
				incoming.Origin = ActressOriginImport
				if err := tx.Create(incoming).Error; err != nil {
					return wrapDBErr("create", "imported actress", err)
				}
				if err := recomputeActressCandidateQuarantineTx(tx); err != nil {
					return err
				}
				if err := restoreImportNameProvenanceTx(tx, incoming.ID, importNamesManaged, ActressOriginImport); err != nil {
					return err
				}
				outcome.Outcome = "created"
				committed = *incoming
				return nil
			}
			incoming.ID = existing.ID
			provenance, err := importNameProvenanceTx(tx, existing.ID)
			if err != nil {
				return err
			}
			protected := existing.Origin == ActressOriginUser || provenance == importNamesRevoked || (existing.Origin == ActressOriginImport && provenance == importNamesLegacy && !options.OverwriteLegacyNames)
			if options.OverwriteNames && protected {
				outcome.Outcome = actressImportOutcomeUnchanged
				if importNamesDiffer(existing, incoming) {
					outcome.Outcome = "protected"
				}
				if existing.Aliases != requested.Aliases {
					if err := tx.Model(existing).Update("aliases", requested.Aliases).Error; err != nil {
						return wrapDBErr("save", "imported actress aliases", err)
					}
					existing.Aliases = requested.Aliases
					outcome.Outcome = "updated"
				}
				committed = *existing
				return nil
			}
			previousIdentity := *existing
			incoming.CreatedAt = previousIdentity.CreatedAt
			incoming.Verified = true
			incoming.Origin = ActressOriginImport
			if incoming.DMMID == 0 && previousIdentity.DMMID > 0 {
				incoming.DMMID = previousIdentity.DMMID
			}
			promotingCandidate := !previousIdentity.Verified
			if promotingCandidate {
				incoming.AmbiguityQuarantined = false
			}
			if options.OverwriteNames {
				fillEmptyActressFields(incoming, &previousIdentity)
			}
			if previousIdentity.Verified && (previousIdentity.Origin == ActressOriginUser || previousIdentity.Origin == ActressOriginImport) {
				incoming.Verified, incoming.Origin, incoming.DMMID = previousIdentity.Verified, previousIdentity.Origin, previousIdentity.DMMID
				protectedIdentity := previousIdentity
				fillEmptyActressFields(&protectedIdentity, incoming)
				copyActressProfileFields(incoming, &protectedIdentity)
			}
			if options.OverwriteNames && previousIdentity.Origin == ActressOriginImport {
				copyActressProfileFields(incoming, &previousIdentity)
				incoming.DMMID = previousIdentity.DMMID
				overwriteNonEmpty(&incoming.FirstName, requested.FirstName)
				overwriteNonEmpty(&incoming.LastName, requested.LastName)
				overwriteNonEmpty(&incoming.JapaneseName, requested.JapaneseName)
			}
			outcome.Outcome = actressImportOutcomeUnchanged
			if !sameImportIdentity(&previousIdentity, incoming) {
				outcome.Outcome = "updated"
			} else if importNamesDiffer(&previousIdentity, &requested) {
				outcome.Outcome = "protected"
			}
			if err := mutateActressRenderInputsTx(tx, []uint{incoming.ID}, func() error {
				if err := tx.Save(incoming).Error; err != nil {
					return wrapDBErr("save", fmt.Sprintf("imported actress %s", incoming.FullName()), err)
				}
				return finalizeActressIdentityTx(tx, incoming.ID, &previousIdentity, incoming.FirstName, incoming.LastName, incoming.JapaneseName, actressFinalizeOpts{
					refreshSnapshot:     true,
					runTransition:       true,
					resolveCandidate:    promotingCandidate,
					reconcileCollision:  true,
					restoreProjection:   promotingCandidate,
					recomputeQuarantine: true,
				})
			}); err != nil {
				return err
			}
			if err := restoreImportNameProvenanceTx(tx, incoming.ID, provenance, previousIdentity.Origin); err != nil {
				return err
			}
			committed = *incoming
			return nil
		})
	})
	if err != nil {
		if errors.Is(err, ErrActressImportIdentityConflict) || errors.Is(err, ErrActressAliasOwnershipConflict) || errors.Is(err, ErrActressAliasAmbiguous) {
			return &ActressImportResult{Outcome: "conflicted"}, err
		}
		return nil, err
	}
	*incoming = committed
	return outcome, nil
}

func importNamesDiffer(existing, incoming *models.Actress) bool {
	return incoming.FirstName != "" && incoming.FirstName != existing.FirstName || incoming.LastName != "" && incoming.LastName != existing.LastName || incoming.JapaneseName != "" && incoming.JapaneseName != existing.JapaneseName
}

func sameImportIdentity(a, b *models.Actress) bool {
	return a.DMMID == b.DMMID && a.FirstName == b.FirstName && a.LastName == b.LastName && a.JapaneseName == b.JapaneseName && a.ThumbURL == b.ThumbURL && a.Aliases == b.Aliases && a.Origin == b.Origin && a.Verified == b.Verified && a.AmbiguityQuarantined == b.AmbiguityQuarantined
}

func (r *ActressRepository) findImportMatch(ctx context.Context, incoming *models.Actress, strictOptions ...bool) (*models.Actress, error) {
	strict := len(strictOptions) > 0 && strictOptions[0]
	db := r.GetDB().WithContext(ctx)
	if incoming.ID > 0 {
		found, ok, err := findFirstOptional[models.Actress](db, "id = ?", incoming.ID)
		if err != nil {
			return nil, wrapDBErr("find", fmt.Sprintf("import match id %d", incoming.ID), err)
		}
		if ok {
			if strict && incoming.DMMID > 0 && found.DMMID > 0 && incoming.DMMID != found.DMMID {
				return nil, fmt.Errorf("local ID %d and DMM ID %d disagree: %w", incoming.ID, incoming.DMMID, ErrActressImportIdentityConflict)
			}
			if strict && incoming.DMMID > 0 && found.DMMID <= 0 {
				_, otherFound, err := findFirstOptional[models.Actress](db, "dmm_id = ?", incoming.DMMID)
				if err != nil {
					return nil, err
				}
				if otherFound {
					return nil, fmt.Errorf("DMM ID %d belongs to another local identity: %w", incoming.DMMID, ErrActressImportIdentityConflict)
				}
			}
			return &found, nil
		}
		if strict {
			return nil, fmt.Errorf("unknown local ID %d: %w", incoming.ID, ErrActressImportIdentityConflict)
		}
	}
	if incoming.DMMID > 0 {
		found, ok, err := findFirstOptional[models.Actress](db, "dmm_id = ?", incoming.DMMID)
		if err != nil {
			return nil, wrapDBErr("find", fmt.Sprintf("import match dmm %d", incoming.DMMID), err)
		}
		if ok {
			return &found, nil
		}
	}
	matches, err := r.findImportMatchesByCanonicalUnion(ctx, incoming)
	if err != nil {
		return nil, err
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("ambiguous import match for %s: %d identities share a canonical representation: %w", incoming.FullName(), len(matches), ErrActressImportIdentityConflict)
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	return nil, nil
}

func (r *ActressRepository) findImportMatchesByCanonicalUnion(ctx context.Context, incoming *models.Actress) ([]models.Actress, error) {
	keys := sortedCanonicalActressKeys(incoming)
	if len(keys) == 0 {
		return nil, nil
	}
	predicate := ""
	if incoming.DMMID > 0 {
		var eligible bool
		if err := r.GetDB().WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 FROM actresses WHERE dmm_id = 0)").Scan(&eligible).Error; err != nil {
			return nil, wrapDBErr("find", "import zero-DMM eligibility", err)
		}
		if !eligible {
			return nil, nil
		}
		predicate = "dmm_id = 0"
	}
	matches, err := canonicalActressesByKeysTx(r.GetDB().WithContext(ctx), keys, predicate)
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("import canonical union %s", incoming.FullName()), err)
	}
	return matches, nil
}

func canonicalActressRepresentationKeys(actress *models.Actress) map[string]struct{} {
	keys := make(map[string]struct{})
	for _, representation := range canonicalActressRepresentations(actress) {
		if key := models.NormalizeActressNameKey(representation); key != "" {
			keys[key] = struct{}{}
		}
	}
	return keys
}

func copyActressProfileFields(dst, src *models.Actress) {
	dst.FirstName, dst.LastName, dst.JapaneseName, dst.ThumbURL = src.FirstName, src.LastName, src.JapaneseName, src.ThumbURL
}

func overwriteNonEmpty(dst *string, val string) {
	if val != "" {
		*dst = val
	}
}

func fillEmptyActressFields(dst, src *models.Actress) bool {
	u1 := fillIfEmpty(&dst.ThumbURL, src.ThumbURL)
	u2 := fillIfEmpty(&dst.FirstName, src.FirstName)
	u3 := fillIfEmpty(&dst.LastName, src.LastName)
	u4 := fillIfEmpty(&dst.JapaneseName, src.JapaneseName)
	return u1 || u2 || u3 || u4
}

// DeleteStaleCandidates prunes unverified candidates older than the given time that hold no credits and no aliases.
func (r *ActressRepository) DeleteStaleCandidates(ctx context.Context, olderThan time.Time) (int64, error) {
	var pruned int64
	cutoff := olderThan.UTC().Format(sqliteTimeFormat)
	err := r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		candidates, err := findAll[models.Actress](tx.Where("verified = ? AND datetime(updated_at) < datetime(?)", false, cutoff).Where("NOT "+candidateDismissalExists).Order("id"), "list", "stale candidates")
		if err != nil {
			return err
		}
		for i := range candidates {
			if err := pruneOrphanedLegacyActressAssociationsTx(tx, candidates[i].ID); err != nil {
				return wrapDBErr("delete", fmt.Sprintf("non-projectable legacy associations for stale candidate %d", candidates[i].ID), err)
			}
			keys := sortedCanonicalActressKeys(&candidates[i])
			query := `DELETE FROM actresses
WHERE id = ? AND verified = 0 AND datetime(updated_at) < datetime(?)
  AND NOT EXISTS (SELECT 1 FROM actress_candidate_dismissals d WHERE d.actress_id = actresses.id)
  AND id NOT IN (SELECT DISTINCT actress_id FROM movie_credits)
  AND NOT EXISTS (SELECT 1 FROM movie_actresses ma JOIN movies m ON m.content_id = ma.movie_content_id WHERE ma.actress_id = actresses.id)
  AND NOT EXISTS (SELECT 1 FROM movie_credit_reassignments mr WHERE mr.source_actress_id = actresses.id OR mr.target_actress_id = actresses.id)`
			args := []any{candidates[i].ID, cutoff}
			if len(keys) > 0 {
				query += ` AND NOT EXISTS (SELECT 1 FROM actress_aliases al WHERE al.canonical_name_key IN ?)`
				args = append(args, keys)
			}
			res := tx.Exec(query, args...)
			if res.Error != nil {
				return wrapDBErr("delete", fmt.Sprintf("stale candidate %d", candidates[i].ID), res.Error)
			}
			if res.RowsAffected == 0 {
				continue
			}
			if err := tx.Delete(&models.ActressTranslation{}, "actress_id = ?", candidates[i].ID).Error; err != nil {
				return wrapDBErr("delete", fmt.Sprintf("translations for stale candidate %d", candidates[i].ID), err)
			}
			pruned += res.RowsAffected
		}
		return recomputeActressCandidateQuarantineTx(tx)
	})
	if err != nil {
		return 0, err
	}
	return pruned, nil
}

func resolveCandidateIdentityCollisionsTx(tx *gorm.DB, actressID uint) error {
	if err := tx.Model(&models.CreditCollision{}).
		Where("credit_id IN (SELECT id FROM movie_credits WHERE actress_id = ?) AND field = ? AND status = ?", actressID, models.CreditFieldIdentityLink, models.CollisionStatusOpen).
		Updates(collisionResolutionUpdates(models.CollisionStatusResolved, models.CollisionResolutionKeepIdentity)).Error; err != nil {
		return wrapDBErr("resolve", fmt.Sprintf("identity collisions for actress %d", actressID), err)
	}
	return nil
}

func restoreActressProjectionTx(tx *gorm.DB, actressID uint) error {
	if err := tx.Exec(`
		INSERT OR IGNORE INTO movie_actresses (movie_content_id, actress_id)
		SELECT movie_content_id, actress_id
		FROM movie_credits
		WHERE actress_id = ? AND suppressed = ?`, actressID, false).Error; err != nil {
		return wrapDBErr("restore", fmt.Sprintf("legacy actress associations for %d", actressID), err)
	}
	return nil
}

func (r *ActressRepository) catalogQuery(ctx context.Context) *gorm.DB {
	return r.GetDB().WithContext(ctx).Where("verified = ?", true)
}

// FreshTranslationsByActress returns translations whose source name still matches the current canonical name, omitting stale rows.
func (r *ActressRepository) FreshTranslationsByActress(ctx context.Context, actressID uint) ([]models.ActressTranslation, error) {
	return newActressTranslationRepository(r.GetDB()).FindAllByActress(ctx, actressID)
}
