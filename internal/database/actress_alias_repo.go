package database

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/javinizer/javinizer-go/internal/logging"
	"github.com/javinizer/javinizer-go/internal/models"
)

// ActressAliasRepository persists and queries actress alias records that map alternate names to their canonical actress name.
type ActressAliasRepository struct {
	*BaseRepository[models.ActressAlias, uint]
}

// ErrActressAliasAmbiguous means one normalized alias key points at different canonical owners.
var (
	ErrActressAliasAmbiguous         = errors.New("normalized actress alias has conflicting canonical owners")
	ErrActressAliasOwnershipConflict = errors.New("normalized actress alias is owned by another canonical identity")
)

func validateNormalizedAliasRows(aliases []models.ActressAlias) error {
	owners := make(map[string]string, len(aliases))
	for i := range aliases {
		aliasKey := models.NormalizeActressNameKey(aliases[i].AliasName)
		ownerKey := models.NormalizeActressNameKey(aliases[i].CanonicalName)
		if existing, ok := owners[aliasKey]; ok && existing != ownerKey {
			return fmt.Errorf("%w: %q", ErrActressAliasAmbiguous, aliases[i].AliasName)
		}
		owners[aliasKey] = ownerKey
	}
	return nil
}

func normalizedActressAliasesTx(tx *gorm.DB, aliasName string) ([]models.ActressAlias, error) {
	key := models.NormalizeActressNameKey(aliasName)
	if key == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var aliases []models.ActressAlias
	if err := tx.Where("alias_name_key = ?", key).Order("id").Find(&aliases).Error; err != nil {
		return nil, err
	}
	if len(aliases) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if err := validateNormalizedAliasRows(aliases); err != nil {
		return nil, err
	}
	return aliases, nil
}

func normalizedAliasesForCanonicalTx(tx *gorm.DB, canonicalName string) ([]models.ActressAlias, error) {
	targetKey := models.NormalizeActressNameKey(canonicalName)
	if targetKey == "" {
		return nil, nil
	}
	var aliases []models.ActressAlias
	if err := tx.Where("canonical_name_key = ?", targetKey).Order("id").Find(&aliases).Error; err != nil {
		return nil, err
	}
	for i := range aliases {
		if models.NormalizeActressNameKey(aliases[i].AliasName) == "" {
			continue
		}
		if _, err := normalizedActressAliasesTx(tx, aliases[i].AliasName); err != nil {
			return nil, err
		}
	}
	return aliases, nil
}

func retargetAliasIDsTx(tx *gorm.DB, ids []uint, newCanonical string) error {
	return tx.Model(&models.ActressAlias{}).Where("id IN ?", ids).Updates(map[string]any{
		colCanonicalName:     newCanonical,
		"canonical_name_key": models.NormalizeActressNameKey(newCanonical),
		colUpdatedAt:         time.Now().UTC(),
	}).Error
}

func retargetProvenCanonicalAliasesDeferredTx(tx *gorm.DB, sourceActressID, targetActressID uint, oldCanonicalName, newCanonicalName string, provenOwnerKeys map[string]struct{}) error {
	oldKey := models.NormalizeActressNameKey(oldCanonicalName)
	if _, proven := provenOwnerKeys[oldKey]; sourceActressID == 0 || targetActressID == 0 || oldKey == "" || !proven {
		return fmt.Errorf("retarget actress aliases from %q: %w", oldCanonicalName, ErrActressAliasOwnershipConflict)
	}
	aliases, err := normalizedAliasesForCanonicalTx(tx, oldCanonicalName)
	if err != nil {
		return err
	}
	if len(aliases) == 0 {
		return nil
	}
	allowedOwnerIDs := map[uint]struct{}{sourceActressID: {}, targetActressID: {}}
	identities, err := canonicalActressesByKeysTx(tx.Unscoped(), []string{oldKey}, "")
	if err != nil {
		return wrapDBErr("verify", fmt.Sprintf("unique actress alias owner %d", sourceActressID), err)
	}
	for i := range identities {
		if _, allowed := allowedOwnerIDs[identities[i].ID]; allowed {
			continue
		}
		for _, representation := range canonicalActressRepresentations(&identities[i]) {
			if models.NormalizeActressNameKey(representation) == oldKey {
				return fmt.Errorf("retarget actress aliases from %q shared by actresses %d and %d: %w", oldCanonicalName, sourceActressID, identities[i].ID, ErrActressAliasOwnershipConflict)
			}
		}
	}
	newKey := models.NormalizeActressNameKey(newCanonicalName)
	var selfIDs []uint
	var updateIDs []uint
	for i := range aliases {
		if newKey != "" && models.NormalizeActressNameKey(aliases[i].AliasName) == newKey {
			selfIDs = append(selfIDs, aliases[i].ID)
		} else {
			updateIDs = append(updateIDs, aliases[i].ID)
		}
	}
	if len(selfIDs) > 0 {
		if err := tx.Delete(&models.ActressAlias{}, selfIDs).Error; err != nil {
			return err
		}
	}
	if len(updateIDs) > 0 {
		if err := retargetAliasIDsTx(tx, updateIDs, newCanonicalName); err != nil {
			return err
		}
	}
	return nil
}

func claimNormalizedActressAliasTx(tx *gorm.DB, alias *models.ActressAlias) error {
	existing, err := normalizedActressAliasesTx(tx, alias.AliasName)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		createErr := tx.Create(alias).Error
		if createErr == nil {
			return nil
		}
		if !IsDuplicateKey(createErr) {
			return wrapDBErr("create", fmt.Sprintf("actress alias %s", alias.AliasName), createErr)
		}
		existing, err = normalizedActressAliasesTx(tx, alias.AliasName)
		if err != nil {
			return wrapDBErr("find", fmt.Sprintf("actress alias %s", alias.AliasName), err)
		}
	} else if err != nil {
		return wrapDBErr("find", fmt.Sprintf("actress alias %s", alias.AliasName), err)
	}
	existingOwner := existing[0].CanonicalName
	if models.NormalizeActressNameKey(existingOwner) != models.NormalizeActressNameKey(alias.CanonicalName) {
		return fmt.Errorf("claim actress alias %q for %q (currently owned by %q): %w", alias.AliasName, alias.CanonicalName, existingOwner, ErrActressAliasOwnershipConflict)
	}
	alias.ID = existing[0].ID
	alias.CreatedAt = existing[0].CreatedAt
	return nil
}

func backfillActressAliasNameKeys(ctx context.Context, db *gorm.DB) error {
	var aliases []models.ActressAlias
	if err := db.WithContext(ctx).Order("id").Find(&aliases).Error; err != nil {
		return wrapDBErr("list", "actress aliases for normalized-key backfill", err)
	}
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for i := range aliases {
			updates := map[string]interface{}{
				"alias_name_key":     models.NormalizeActressNameKey(aliases[i].AliasName),
				"canonical_name_key": models.NormalizeActressNameKey(aliases[i].CanonicalName),
			}
			if err := tx.Model(&models.ActressAlias{}).Where("id = ?", aliases[i].ID).UpdateColumns(updates).Error; err != nil {
				return wrapDBErr("backfill", fmt.Sprintf("actress alias %d normalized keys", aliases[i].ID), err)
			}
		}
		return nil
	})
}

func backfillActressCandidateNameKeys(ctx context.Context, db *gorm.DB) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return reconcileActressQuarantineRevisionTx(tx, true)
	})
}

func recomputeActressCandidateQuarantineUnconditionallyTx(tx *gorm.DB) error {
	candidates, err := findAll[models.Actress](tx.Where("verified = ?", false).Order("id"), "list", "actress candidates for normalized-key backfill")
	if err != nil || len(candidates) == 0 {
		return err
	}

	var collisionCandidateIDs []uint
	if err := tx.Model(&models.CreditCollision{}).
		Distinct("movie_credits.actress_id").
		Joins("JOIN movie_credits ON movie_credits.id = credit_collisions.credit_id AND movie_credits.movie_content_id = credit_collisions.movie_content_id").
		Where("credit_collisions.field = ? AND credit_collisions.status = ? AND movie_credits.suppressed = ?", models.CreditFieldIdentityLink, models.CollisionStatusOpen, false).
		Pluck("movie_credits.actress_id", &collisionCandidateIDs).Error; err != nil {
		return wrapDBErr("list", "live identity-link candidate collisions", err)
	}
	aliases, err := findAll[models.ActressAlias](tx.Order("id"), "list", "actress aliases for candidate backfill")
	if err != nil {
		return err
	}
	relevant := make(map[string]struct{})
	for i := range candidates {
		if candidates[i].DMMID > 0 {
			for key := range candidateEvidenceKeys(&candidates[i]) {
				relevant[key] = struct{}{}
			}
		}
	}
	for i := range aliases {
		if _, ok := relevant[models.NormalizeActressNameKey(aliases[i].AliasName)]; ok {
			if key := models.NormalizeActressNameKey(aliases[i].CanonicalName); key != "" {
				relevant[key] = struct{}{}
			}
		}
	}
	keys := make([]string, 0, len(relevant))
	for key := range relevant {
		keys = append(keys, key)
	}
	verified, err := canonicalActressesByKeysTx(tx, keys, "verified = ? AND (dmm_id <= 0 OR dmm_id IS NULL)", true)
	if err != nil {
		return wrapDBErr("list", "verified actresses for candidate backfill", err)
	}
	groups := make(map[string][]int)
	for i := range candidates {
		for key := range candidateEvidenceKeys(&candidates[i]) {
			groups[key] = append(groups[key], i)
		}
	}
	parent := make([]int, len(candidates))
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra != rb {
			parent[rb] = ra
		}
	}
	for _, group := range groups {
		first := -1
		for _, index := range group {
			if candidates[index].DMMID > 0 {
				continue
			}
			if first < 0 {
				first = index
			} else {
				union(first, index)
			}
		}
	}

	ambiguous := make(map[uint]struct{})
	markAmbiguous := func(indexes []int) {
		for _, index := range indexes {
			ambiguous[candidates[index].ID] = struct{}{}
		}
	}
	zeroMembers := make(map[int][]int)
	adjacentPositive := make(map[int]map[int][]int)
	for i := range candidates {
		if candidates[i].DMMID <= 0 {
			zeroMembers[find(i)] = append(zeroMembers[find(i)], i)
		}
	}
	for _, group := range groups {
		roots := make(map[int]struct{})
		positives := make([]int, 0)
		byDMM := make(map[int][]int)
		for _, index := range group {
			if candidates[index].DMMID <= 0 {
				roots[find(index)] = struct{}{}
			} else {
				positives = append(positives, index)
				byDMM[candidates[index].DMMID] = append(byDMM[candidates[index].DMMID], index)
			}
		}
		for root := range roots {
			if adjacentPositive[root] == nil {
				adjacentPositive[root] = make(map[int][]int)
			}
			for _, index := range positives {
				adjacentPositive[root][candidates[index].DMMID] = append(adjacentPositive[root][candidates[index].DMMID], index)
			}
		}
		for _, indexes := range byDMM {
			if len(indexes) > 1 {
				markAmbiguous(indexes)
			}
		}
	}
	for root, members := range zeroMembers {
		positiveIDs := adjacentPositive[root]
		if len(members) > 1 || len(positiveIDs) > 0 {
			markAmbiguous(members)
		}
		if len(positiveIDs) == 1 {
			for _, indexes := range positiveIDs {
				markAmbiguous(indexes)
			}
		}
	}
	for _, id := range collisionCandidateIDs {
		ambiguous[id] = struct{}{}
	}

	verifiedDMMlessByKey := make(map[string]struct{})
	verifiedCanonicalKeys := make(map[string]struct{})
	for i := range verified {
		for key := range canonicalActressRepresentationKeys(&verified[i]) {
			verifiedDMMlessByKey[key] = struct{}{}
			verifiedCanonicalKeys[key] = struct{}{}
		}
	}
	for i := range aliases {
		if _, owned := verifiedCanonicalKeys[models.NormalizeActressNameKey(aliases[i].CanonicalName)]; owned {
			if key := models.NormalizeActressNameKey(aliases[i].AliasName); key != "" {
				verifiedDMMlessByKey[key] = struct{}{}
			}
		}
	}
	for i := range candidates {
		if candidates[i].DMMID <= 0 {
			continue
		}
		for key := range candidateEvidenceKeys(&candidates[i]) {
			if _, conflict := verifiedDMMlessByKey[key]; conflict {
				ambiguous[candidates[i].ID] = struct{}{}
				break
			}
		}
	}

	quarantine, unquarantine, clearKeys := make([]uint, 0), make([]uint, 0), make([]uint, 0)
	keyUpdates := make(map[uint]string)
	for i := range candidates {
		candidate := &candidates[i]
		_, desiredQuarantine := ambiguous[candidate.ID]
		desiredKey := ""
		if !desiredQuarantine && candidate.DMMID <= 0 {
			desiredKey = actressNameKey(candidate)
		}
		if candidate.AmbiguityQuarantined != desiredQuarantine {
			if desiredQuarantine {
				quarantine = append(quarantine, candidate.ID)
			} else {
				unquarantine = append(unquarantine, candidate.ID)
			}
		}
		if candidate.NameKey == desiredKey {
			continue
		}
		if desiredKey == "" {
			clearKeys = append(clearKeys, candidate.ID)
		} else {
			keyUpdates[candidate.ID] = desiredKey
		}
	}
	updateIDs := func(ids []uint, column string, value any, operation, label string) error {
		return forEachChunk(ids, 300, func(chunk []uint) error {
			if err := tx.Model(&models.Actress{}).Where("id IN ?", chunk).UpdateColumn(column, value).Error; err != nil {
				return wrapDBErr(operation, label, err)
			}
			return nil
		})
	}
	if err := updateIDs(quarantine, colAmbiguityQuarantined, true, "quarantine", "actress candidate derived ambiguity"); err != nil {
		return err
	}
	if err := updateIDs(unquarantine, colAmbiguityQuarantined, false, "unquarantine", "actress candidate derived ambiguity"); err != nil {
		return err
	}
	if err := updateIDs(clearKeys, "name_key", nil, "clear", "legacy actress candidate normalized keys"); err != nil {
		return err
	}
	keyIDs := make([]uint, 0, len(keyUpdates))
	for id := range keyUpdates {
		keyIDs = append(keyIDs, id)
	}
	sort.Slice(keyIDs, func(i, j int) bool { return keyIDs[i] < keyIDs[j] })
	if err := forEachChunk(keyIDs, 300, func(ids []uint) error {
		var statement strings.Builder
		statement.WriteString("UPDATE actresses SET name_key = CASE id")
		args := make([]any, 0, len(ids)*3)
		for _, id := range ids {
			statement.WriteString(" WHEN ? THEN ?")
			args = append(args, id, keyUpdates[id])
		}
		statement.WriteString(" END WHERE id IN (")
		for i, id := range ids {
			if i > 0 {
				statement.WriteByte(',')
			}
			statement.WriteByte('?')
			args = append(args, id)
		}
		statement.WriteByte(')')
		if err := tx.Exec(statement.String(), args...).Error; err != nil {
			return wrapDBErr("backfill", "actress candidate normalized keys", err)
		}
		return nil
	}); err != nil {
		return err
	}
	return propagateQuarantineTransitionsTx(tx, quarantine, unquarantine)
}

func propagateQuarantineTransitionsTx(tx *gorm.DB, quarantined, unquarantined []uint) error {
	if len(quarantined) == 0 && len(unquarantined) == 0 {
		return nil
	}
	markers := make(map[string]struct{})
	applyTransition := func(ids []uint, execChunk func([]uint) error) error {
		return forEachChunk(ids, 300, func(chunk []uint) error {
			contentIDs, err := creditingMovieContentIDsTx(tx, chunk)
			if err != nil {
				return err
			}
			for _, id := range contentIDs {
				markers[id] = struct{}{}
			}
			return execChunk(chunk)
		})
	}
	for _, step := range []struct {
		ids []uint
		fn  func([]uint) error
	}{
		{quarantined, func(chunk []uint) error {
			return wrapDBErr("remove", "quarantined candidate cast projections", tx.Exec(`
DELETE FROM movie_actresses
WHERE actress_id IN ?
  AND movie_content_id IN (SELECT movie_content_id FROM movie_credits WHERE actress_id IN ? AND suppressed = ?)`, chunk, chunk, false).Error)
		}},
		{unquarantined, func(chunk []uint) error {
			return wrapDBErr("restore", "unquarantined candidate cast projections", tx.Exec(`
INSERT OR IGNORE INTO movie_actresses (movie_content_id, actress_id)
SELECT movie_content_id, actress_id
FROM movie_credits
WHERE actress_id IN ? AND suppressed = ?`, chunk, false).Error)
		}},
	} {
		if err := applyTransition(step.ids, step.fn); err != nil {
			return err
		}
	}
	if len(markers) == 0 {
		return nil
	}
	contentIDs := make([]string, 0, len(markers))
	for id := range markers {
		contentIDs = append(contentIDs, id)
	}
	sort.Strings(contentIDs)
	return forEachChunk(contentIDs, 300, func(chunk []string) error {
		if err := tx.Model(&models.Movie{}).
			Where("content_id IN ?", chunk).
			Updates(map[string]any{"render_dirty": true, "render_generation": gorm.Expr("render_generation + 1")}).Error; err != nil {
			return wrapDBErr("invalidate render", "crediting movies for quarantine transitions", err)
		}
		return nil
	})
}

func creditingMovieContentIDsTx(tx *gorm.DB, actressIDs []uint) ([]string, error) {
	var contentIDs []string
	if err := tx.Model(&models.MovieCredit{}).
		Where("actress_id IN ? AND suppressed = ?", actressIDs, false).
		Distinct().Pluck("movie_content_id", &contentIDs).Error; err != nil {
		return nil, wrapDBErr("list", "crediting movies for quarantine transitions", err)
	}
	return contentIDs, nil
}

// NewActressAliasRepository constructs an ActressAliasRepository backed by the given DB.
func NewActressAliasRepository(db *DB) *ActressAliasRepository {
	return &ActressAliasRepository{
		BaseRepository: NewBaseRepository[models.ActressAlias, uint](
			db, "actress alias",
			func(a models.ActressAlias) string { return a.AliasName },
			WithNewEntity[models.ActressAlias, uint](func() models.ActressAlias { return models.ActressAlias{} }),
		),
	}
}

// Create claims a normalized alias without replacing another owner.
func (r *ActressAliasRepository) Create(ctx context.Context, alias *models.ActressAlias) error {
	return r.Upsert(ctx, alias)
}

// Upsert inserts the alias when new or updates the existing alias record keyed by alias name.
func (r *ActressAliasRepository) Upsert(ctx context.Context, alias *models.ActressAlias) error {
	return r.UpsertTx(r.GetDB().WithContext(ctx), alias)
}

// UpsertTx upserts an alias within the given transaction.
func (r *ActressAliasRepository) UpsertTx(tx *gorm.DB, alias *models.ActressAlias) error {
	return runCandidateQuarantineMutationTx(tx, func(scoped *gorm.DB) error {
		return claimNormalizedActressAliasTx(scoped, alias)
	})
}

// FindByAliasName loads the alias record with the given normalized alias name.
func (r *ActressAliasRepository) FindByAliasName(ctx context.Context, aliasName string) (*models.ActressAlias, error) {
	aliases, err := normalizedActressAliasesTx(r.GetDB().WithContext(ctx), aliasName)
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("actress alias %s", aliasName), err)
	}
	return &aliases[0], nil
}

// FindByCanonicalName returns every alias whose canonical owner normalizes to the given name.
func (r *ActressAliasRepository) FindByCanonicalName(ctx context.Context, canonicalName string) ([]models.ActressAlias, error) {
	aliases, err := normalizedAliasesForCanonicalTx(r.GetDB().WithContext(ctx), canonicalName)
	if err != nil {
		return nil, wrapDBErr("find", fmt.Sprintf("actress aliases for %s", canonicalName), err)
	}
	sort.SliceStable(aliases, func(i, j int) bool { return aliases[i].AliasName < aliases[j].AliasName })
	return aliases, nil
}

// List returns all actress alias records.
func (r *ActressAliasRepository) List(ctx context.Context) ([]models.ActressAlias, error) {
	return r.ListAll(ctx)
}

// Delete removes the alias record with the given alias name.
func (r *ActressAliasRepository) Delete(ctx context.Context, aliasName string) error {
	return r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		aliases, err := normalizedActressAliasesTx(tx, aliasName)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return wrapDBErr("find", fmt.Sprintf("actress alias %s", aliasName), err)
		}
		ids := make([]uint, len(aliases))
		for i := range aliases {
			ids[i] = aliases[i].ID
		}
		if err := tx.Delete(&models.ActressAlias{}, ids).Error; err != nil {
			return wrapDBErr("delete", fmt.Sprintf("actress alias %s", aliasName), err)
		}
		return recomputeActressCandidateQuarantineTx(tx)
	})
}

// GetAliasMap returns one deterministic mapping per normalized alias key.
func (r *ActressAliasRepository) GetAliasMap(ctx context.Context) (map[string]string, error) {
	aliases, err := findAll[models.ActressAlias](r.GetDB().WithContext(ctx).Order("id"), "list", "actress aliases")
	if err != nil {
		return nil, err
	}
	if err := validateNormalizedAliasRows(aliases); err != nil {
		return nil, err
	}
	result := make(map[string]string)
	for _, a := range aliases {
		key := models.NormalizeActressNameKey(a.AliasName)
		if key != "" {
			if _, exists := result[key]; !exists {
				result[key] = a.CanonicalName
			}
		}
	}
	return result, nil
}

// AliasGroup is the set of all known names for a single performer: the canonical name plus every alias that resolves to it.
type AliasGroup struct {
	Canonical string
	Names     []string
}

// GetAliasGroup resolves a name to its full known-names group.
func (r *ActressAliasRepository) GetAliasGroup(ctx context.Context, name string) (AliasGroup, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return AliasGroup{}, nil
	}

	var canonical string
	matching, err := r.FindByCanonicalName(ctx, name)
	if err != nil {
		return AliasGroup{}, err
	}
	if len(matching) > 0 {
		best := matching[0]
		for _, m := range matching[1:] {
			if m.ID < best.ID {
				best = m
			}
		}
		canonical = best.CanonicalName
	} else {
		a, ferr := r.FindByAliasName(ctx, name)
		if ferr != nil {
			if IsNotFound(ferr) {
				return AliasGroup{}, nil
			}
			return AliasGroup{}, ferr
		}
		canonical = a.CanonicalName
		matching, err = r.FindByCanonicalName(ctx, canonical)
		if err != nil || len(matching) == 0 {
			return AliasGroup{}, err
		}
	}

	seen := map[string]struct{}{canonical: {}}
	names := make([]string, 0, len(matching)+1)
	if canonical != "" {
		names = append(names, canonical)
	}
	for _, a := range matching {
		if a.AliasName != "" {
			if _, ok := seen[a.AliasName]; !ok {
				seen[a.AliasName] = struct{}{}
				names = append(names, a.AliasName)
			}
		}
	}
	return AliasGroup{Canonical: canonical, Names: names}, nil
}

var defaultActressAliases = []models.ActressAlias{
	{AliasName: "青木桃", CanonicalName: "新セリナ"},
	{AliasName: "朝日芹奈", CanonicalName: "新セリナ"},
	{AliasName: "堤セリナ", CanonicalName: "新セリナ"},
	{AliasName: "与田さくら", CanonicalName: "尾崎えりか"},
	{AliasName: "広瀬みつき", CanonicalName: "日向ゆら"},
}

// SeedDefaultActressAliases inserts the built-in default actress alias mappings into the repository.
func SeedDefaultActressAliases(ctx context.Context, repo ActressAliasRepositoryInterface) {
	for i := range defaultActressAliases {
		a := defaultActressAliases[i]
		_, err := repo.FindByAliasName(ctx, a.AliasName)
		if err == nil {
			continue
		}
		if !IsNotFound(err) {
			logging.Warnf("failed to seed actress alias %q: %v", a.AliasName, err)
			continue
		}
		if err := repo.Create(ctx, &a); err != nil {
			logging.Warnf("failed to seed actress alias %q: %v", a.AliasName, err)
		}
	}
}
