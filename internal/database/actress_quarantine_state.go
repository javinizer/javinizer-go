package database

import "gorm.io/gorm"

func recomputeActressCandidateQuarantineTx(tx *gorm.DB) error {
	return reconcileActressQuarantineRevisionTx(tx, false)
}

func reconcileActressQuarantineRevisionTx(tx *gorm.DB, force bool) error {
	tx = tx.Session(&gorm.Session{})
	var state struct {
		Revision         int64
		ConsumedRevision int64
	}
	if err := tx.Table("actress_quarantine_state").Where("id = 1").Take(&state).Error; err != nil {
		return wrapDBErr("read", "actress quarantine revision", err)
	}
	if !force && state.Revision == state.ConsumedRevision {
		return nil
	}
	if err := recomputeActressCandidateQuarantineUnconditionallyTx(tx); err != nil {
		return err
	}
	if state.ConsumedRevision == state.Revision {
		return nil
	}
	if err := tx.Exec("UPDATE actress_quarantine_state SET consumed_revision = ? WHERE id = 1", state.Revision).Error; err != nil {
		return wrapDBErr("consume", "actress quarantine revision", err)
	}
	return nil
}
