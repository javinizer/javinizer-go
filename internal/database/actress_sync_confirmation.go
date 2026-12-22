package database

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"github.com/javinizer/javinizer-go/internal/actresssync"
	"github.com/javinizer/javinizer-go/internal/models"
	"gorm.io/gorm"
)

func syncClockValid(now time.Time) bool {
	return !now.IsZero() && now.Year() >= 1 && now.Year() <= 9999
}
func isLowerHex(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
func validSyncHash(value string) bool {
	return len(value) == 64 && isLowerHex(value)
}
func syncOpaque(value string) bool {
	if len(value) == 0 || len(value) > 128 {
		return false
	}
	_, err := actresscache.SourceKey("request", value)
	return err == nil
}
func syncDigest(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
func syncActorToken(actor *models.Actress) string {
	return syncDigest([]string{strconv.FormatUint(uint64(actor.ID), 10), strconv.Itoa(actor.DMMID),
		actor.FirstName, actor.LastName, actor.JapaneseName, actor.ThumbURL, actor.Aliases,
		strconv.FormatBool(actor.Verified), actor.Origin, actor.NameKey, strconv.FormatBool(actor.AmbiguityQuarantined),
		actor.CreatedAt.UTC().Format(time.RFC3339Nano)})
}

func syncEligibleActorTx(tx *gorm.DB, id uint) (*models.Actress, error) {
	var actor models.Actress
	if err := tx.First(&actor, id).Error; err != nil {
		return nil, err
	}
	if !actor.Verified || actor.AmbiguityQuarantined || actor.Origin != ActressOriginImport {
		return nil, ErrActressSyncProtected
	}
	provenance, err := importNameProvenanceTx(tx, id)
	if err != nil {
		return nil, err
	}
	var protected bool
	if err := tx.Raw("SELECT protected FROM actress_sync_name_guards WHERE actress_id = ?", id).Scan(&protected).Error; err != nil {
		return nil, err
	}
	if provenance != importNamesManaged || protected {
		return nil, ErrActressSyncProtected
	}
	return &actor, nil
}

func syncNameEvidence(snapshot *actresscache.Snapshot, key string, now time.Time, age time.Duration) (actresscache.Evidence, error) {
	if snapshot == nil || snapshot.Digest() == "" || len(key) > 512 || !syncClockValid(now) || age <= 0 {
		return actresscache.Evidence{}, ErrActressSyncStale
	}
	evidence, ok := snapshot.Get(key)
	if !ok || evidence.Source != "r18dev" || strings.TrimSpace(evidence.Metadata.JapaneseName) == "" || len(evidence.Metadata.JapaneseName) > 4096 {
		return actresscache.Evidence{}, ErrActressSyncStale
	}
	if evidence.Provenance.ObservedAt.After(now) || evidence.Provenance.ObservedAt.Before(now.Add(-age)) {
		return actresscache.Evidence{}, ErrActressSyncStale
	}
	return evidence, nil
}

func validateSyncBatchItems[T any](items []T, options actresssync.Options, extract func(T) (uint, string, bool)) error {
	if len(items) > actresssync.MaxSelection {
		return ErrActressSyncConflict
	}
	ids := make([]uint, len(items))
	seen := make(map[string]bool, len(items))
	for i, item := range items {
		id, sourceKey, ok := extract(item)
		ids[i] = id
		if !ok || len(sourceKey) == 0 || len(sourceKey) > 512 || seen[sourceKey] {
			return ErrActressSyncConflict
		}
		seen[sourceKey] = true
	}
	return options.ValidateSelection(ids)
}

func resolveSyncPairTx(tx *gorm.DB, snapshot *actresscache.Snapshot, actressID uint, sourceKey string, now time.Time, maxAge time.Duration) (*models.Actress, actresscache.Evidence, error) {
	actor, err := syncEligibleActorTx(tx, actressID)
	if err != nil {
		return nil, actresscache.Evidence{}, err
	}
	evidence, err := syncNameEvidence(snapshot, sourceKey, now, maxAge)
	if err != nil {
		return nil, actresscache.Evidence{}, err
	}
	return actor, evidence, nil
}

// ReviewOfflineNameSync prepares a bounded explicit actor/source association batch.
func (r *ActressRepository) ReviewOfflineNameSync(ctx context.Context, choices []ActressSyncChoice, snapshot *actresscache.Snapshot, options actresssync.Options) (*ActressSyncReview, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateSyncBatchItems(choices, options, func(c ActressSyncChoice) (uint, string, bool) {
		return c.ActressID, c.SourceKey, true
	}); err != nil {
		return nil, err
	}
	if snapshot == nil || snapshot.Digest() == "" {
		return nil, ErrActressSyncStale
	}
	review := &ActressSyncReview{SnapshotDigest: snapshot.Digest(), MaxAge: options.MaxAge}
	err := r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, c := range choices {
			actor, evidence, err := resolveSyncPairTx(tx, snapshot, c.ActressID, c.SourceKey, options.Now, options.MaxAge)
			if err != nil {
				return err
			}
			review.Proposals = append(review.Proposals, ActressSyncProposal{c.ActressID, c.SourceKey, syncActorToken(actor), actor.JapaneseName, evidence.Metadata.JapaneseName})
		}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return review, nil
}

// SubmitConfirmedOfflineNameSyncWithLimits records one explicitly confirmed batch and its one-shot source bindings atomically, applying global admission only after resolving exact idempotent retries.
func (r *ActressRepository) SubmitConfirmedOfflineNameSyncWithLimits(ctx context.Context, requestKey string, review ActressSyncReview, snapshot *actresscache.Snapshot, now time.Time, limits ActressSyncQueueLimits) (*ActressSyncJob, error) {
	if !syncOpaque(requestKey) || !syncClockValid(now) || !validSyncHash(review.SnapshotDigest) || review.MaxAge <= 0 || len(review.Proposals) == 0 {
		return nil, ErrActressSyncConflict
	}
	if err := validateSyncBatchItems(review.Proposals, actresssync.Options{Now: now, MaxAge: review.MaxAge, MaxActors: actresssync.MaxSelection}, func(p ActressSyncProposal) (uint, string, bool) {
		return p.ActressID, p.SourceKey, validSyncHash(p.ActorToken) && len(p.BeforeName) <= 4096 && len(p.AfterName) <= 4096
	}); err != nil {
		return nil, err
	}
	hash := syncDigest(review)
	jobID := "name-" + syncDigest(requestKey)
	var committed *ActressSyncJob
	err := retryTx(r.GetDB(), ctx, func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE actress_sync_jobs SET cancelled = cancelled WHERE request_key = ?", requestKey).Error; err != nil {
			return err
		}
		var existing ActressSyncJob
		err := tx.Where("request_key = ?", requestKey).Take(&existing).Error
		if err == nil {
			if existing.RequestHash != hash {
				return ErrActressSyncConflict
			}
			committed, err = offlineNameSyncJobTx(tx, existing.ID)
			return err
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err := admitOfflineNameSyncTx(tx, len(review.Proposals), limits); err != nil {
			return err
		}
		if snapshot == nil || snapshot.Digest() != review.SnapshotDigest {
			return ErrActressSyncStale
		}
		job := ActressSyncJob{ID: jobID, RequestKey: requestKey, RequestHash: hash, SnapshotDigest: review.SnapshotDigest, MaxAgeNS: int64(review.MaxAge), CreatedAt: now.UTC().Round(0)}
		if err := tx.Omit("Tasks").Create(&job).Error; err != nil {
			return err
		}
		for _, p := range review.Proposals {
			actor, evidence, err := resolveSyncPairTx(tx, snapshot, p.ActressID, p.SourceKey, now, review.MaxAge)
			if err != nil {
				return err
			}
			if syncActorToken(actor) != p.ActorToken || actor.JapaneseName != p.BeforeName || evidence.Metadata.JapaneseName != p.AfterName {
				return ErrActressSyncStale
			}
			var binding actressSyncBinding
			err = tx.Where("source_key = ?", p.SourceKey).Take(&binding).Error
			if err == nil {
				if binding.ActressID != p.ActressID || binding.Revision == math.MaxInt64 {
					return ErrActressSyncConflict
				}
				if err := tx.Model(&ActressSyncTask{}).Where("binding_id = ? AND status IN ?", binding.ID, []string{syncTaskPending, syncTaskLeased}).Updates(map[string]any{colStatus: "invalidated", syncColReason: "confirmation_replaced"}).Error; err != nil {
					return err
				}
				binding.Revision++
			} else if errors.Is(err, gorm.ErrRecordNotFound) {
				binding = actressSyncBinding{ActressID: p.ActressID, SourceKey: p.SourceKey, Revision: 1}
			} else {
				return err
			}
			binding.SnapshotDigest = review.SnapshotDigest
			binding.ActorToken = p.ActorToken
			binding.JapaneseName = p.AfterName
			binding.Status = "active"
			if err := tx.Save(&binding).Error; err != nil {
				return err
			}
			task := ActressSyncTask{JobID: jobID, ActressID: p.ActressID, BindingID: binding.ID, BindingRevision: binding.Revision, SourceKey: p.SourceKey, SnapshotDigest: review.SnapshotDigest, ActorToken: p.ActorToken, BeforeName: p.BeforeName, AfterName: p.AfterName, Status: syncTaskPending}
			if err := tx.Create(&task).Error; err != nil {
				return fmt.Errorf("submit actress name task: %w", err)
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		committed, err = offlineNameSyncJobTx(tx, jobID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return committed, nil
}

// OfflineNameSyncJob reads one durable job and its bounded ordered task history.
func (r *ActressRepository) OfflineNameSyncJob(ctx context.Context, id string) (*ActressSyncJob, error) {
	var job *ActressSyncJob
	err := r.GetDB().WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		job, err = offlineNameSyncJobTx(tx, id)
		return err
	})
	if err != nil {
		return nil, err
	}
	return job, nil
}

func offlineNameSyncJobTx(tx *gorm.DB, id string) (*ActressSyncJob, error) {
	var job ActressSyncJob
	if err := tx.First(&job, "id = ?", id).Error; err != nil {
		return nil, err
	}
	if err := tx.Where("job_id = ?", id).Order("id").Limit(actresssync.MaxSelection + 1).Find(&job.Tasks).Error; err != nil {
		return nil, err
	}
	if len(job.Tasks) > actresssync.MaxSelection {
		return nil, ErrActressSyncConflict
	}
	if err := readOfflineNameSyncProblemsTx(tx, job.Tasks); err != nil {
		return nil, err
	}
	return &job, nil
}
