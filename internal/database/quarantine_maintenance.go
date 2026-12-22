package database

import "gorm.io/gorm"

func runCandidateQuarantineMutationTx(tx *gorm.DB, mutate func(*gorm.DB) error) error {
	return retryOnLocked(func() error {
		return tx.Transaction(func(scoped *gorm.DB) error {
			if err := mutate(scoped); err != nil {
				return err
			}
			return recomputeActressCandidateQuarantineTx(scoped)
		})
	})
}
