package database

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/javinizer/javinizer-go/internal/actresscache"
	"gorm.io/gorm"
)

// ClaimOfflineNameSync grants one bounded lease or replaces an expired lease with a strictly larger fence.
func (r *ActressRepository) ClaimOfflineNameSync(ctx context.Context, jobID, owner string, now time.Time, ttl time.Duration) (*ActressSyncLease, error) {
	if !syncOpaque(owner) || !syncClockValid(now) || ttl < time.Millisecond || ttl > 24*time.Hour {
		return nil, ErrActressSyncLease
	}
	var lease *ActressSyncLease
	err := retryTx(r.GetDB(), ctx, func(tx *gorm.DB) error {
		if err := lockActiveSyncJobTx(tx, jobID); err != nil {
			return err
		}
		var task ActressSyncTask
		if err := claimableOfflineNameSyncTasks(tx, now).Where("job_id = ?", jobID).Order("id").Take(&task).Error; err != nil {
			return err
		}
		if task.LeaseGeneration == math.MaxInt64 {
			return ErrActressSyncLease
		}
		generation := task.LeaseGeneration + 1
		result := tx.Model(&ActressSyncTask{}).Where("id = ? AND lease_generation = ? AND status = ?", task.ID, task.LeaseGeneration, task.Status).Updates(map[string]any{colStatus: syncTaskLeased, "lease_generation": generation, "lease_owner": owner, "lease_until_ms": now.Add(ttl).UnixMilli()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrActressSyncLease
		}
		lease = &ActressSyncLease{task.ID, generation, owner}
		return ctx.Err()
	})
	if err != nil {
		return nil, err
	}
	return lease, nil
}

// CancelOfflineNameSync durably fences pending/leased work.
func (r *ActressRepository) CancelOfflineNameSync(ctx context.Context, jobID string) error {
	return retryTx(r.GetDB(), ctx, func(tx *gorm.DB) error {
		result := tx.Model(&ActressSyncJob{}).Where("id = ?", jobID).Update("cancelled", true)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return gorm.ErrRecordNotFound
		}
		return tx.Model(&ActressSyncTask{}).Where("job_id = ? AND status IN ?", jobID, []string{syncTaskPending, syncTaskLeased}).Updates(map[string]any{colStatus: "cancelled", syncColReason: "job_cancelled"}).Error
	})
}

// ApplyOfflineNameSync atomically fences a lease, revalidates the explicitly confirmed identity/evidence/ownership, performs the canonical name change and records its result.
func (r *ActressRepository) ApplyOfflineNameSync(ctx context.Context, lease ActressSyncLease, snapshot *actresscache.Snapshot, now time.Time) (*ActressSyncTask, error) {
	if !validSyncLease(lease, now) {
		return nil, ErrActressSyncLease
	}
	var receipt ActressSyncTask
	err := retryTx(r.GetDB(), ctx, func(tx *gorm.DB) error {
		result := activeLeasedSyncTaskQuery(tx, lease, now).Update(colStatus, "applying")
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrActressSyncLease
		}
		var task ActressSyncTask
		if err := tx.First(&task, lease.TaskID).Error; err != nil {
			return err
		}
		finish := func(status, reason, bindingStatus string) error {
			if err := finishOfflineNameTaskTx(tx, task, lease, status, reason, bindingStatus, now); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			return tx.First(&receipt, task.ID).Error
		}
		if snapshot == nil || snapshot.Digest() != task.SnapshotDigest {
			return ErrActressSyncStale
		}
		var job ActressSyncJob
		if err := tx.First(&job, "id = ?", task.JobID).Error; err != nil {
			return err
		}
		var binding actressSyncBinding
		if err := tx.First(&binding, task.BindingID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return finish("invalidated", "binding_missing", "revoked")
			}
			return err
		}
		if binding.Status != "active" || binding.Revision != task.BindingRevision || binding.ActressID != task.ActressID || binding.SourceKey != task.SourceKey || binding.SnapshotDigest != task.SnapshotDigest || binding.ActorToken != task.ActorToken || binding.JapaneseName != task.AfterName {
			return finish("invalidated", "binding_changed", "revoked")
		}
		actor, err := syncEligibleActorTx(tx, task.ActressID)
		if err != nil {
			if errors.Is(err, ErrActressSyncProtected) || errors.Is(err, gorm.ErrRecordNotFound) {
				return finish("invalidated", "identity_unavailable", "revoked")
			}
			return err
		}
		if syncActorToken(actor) != task.ActorToken || actor.JapaneseName != task.BeforeName {
			return finish("invalidated", "identity_changed", "revoked")
		}
		evidence, err := syncNameEvidence(snapshot, task.SourceKey, now, time.Duration(job.MaxAgeNS))
		status, reason := "unchanged", ""
		if err != nil {
			status, reason = "skipped", "stale_evidence"
		} else {
			if evidence.Metadata.JapaneseName != task.AfterName {
				return ErrActressSyncStale
			}
			if actor.JapaneseName != task.AfterName {
				if err := applyConfirmedJapaneseNameTx(tx, actor, task.AfterName); err != nil {
					return err
				}
				status = "applied"
			}
		}
		return finish(status, reason, "consumed")
	})
	if err != nil {
		return nil, err
	}
	return &receipt, nil
}

func finishOfflineNameTaskTx(tx *gorm.DB, task ActressSyncTask, lease ActressSyncLease, status, reason, bindingStatus string, now time.Time) error {
	if err := tx.Model(&actressSyncBinding{}).Where("id = ? AND revision = ?", task.BindingID, task.BindingRevision).Update(colStatus, bindingStatus).Error; err != nil {
		return err
	}
	result := tx.Model(&ActressSyncTask{}).Where("id = ? AND status = 'applying' AND lease_generation = ? AND lease_owner = ?", task.ID, lease.Generation, lease.Owner).Updates(map[string]any{colStatus: status, syncColReason: reason, "finished_at": now.UTC().Round(0)})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrActressSyncLease
	}
	return nil
}
