package history

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type hookJournalRepo struct {
	database.BatchFileOperationRepositoryInterface
	onFindByID                       func(ctx context.Context, id uint) (*models.BatchFileOperation, error)
	onFindOperationsByDestination    func(ctx context.Context, destination string) ([]models.BatchFileOperation, error)
	onFindOperationsWithLedger       func(ctx context.Context) ([]models.BatchFileOperation, error)
	onFindOperationsWithReplacements func(ctx context.Context) ([]models.BatchFileOperation, error)
	onUpdateJournalInTx              func(ctx context.Context, id uint, fn database.JournalUpdateFn) error
	onUpdateRevertStatus             func(ctx context.Context, id uint, status models.RevertStatusEnum) error
}

func (r *hookJournalRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	if r.onFindByID != nil {
		return r.onFindByID(ctx, id)
	}
	return r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
}

func (r *hookJournalRepo) FindOperationsByDestination(ctx context.Context, destination string) ([]models.BatchFileOperation, error) {
	if r.onFindOperationsByDestination != nil {
		return r.onFindOperationsByDestination(ctx, destination)
	}
	return r.BatchFileOperationRepositoryInterface.FindOperationsByDestination(ctx, destination)
}

func (r *hookJournalRepo) FindOperationsWithLedger(ctx context.Context) ([]models.BatchFileOperation, error) {
	if r.onFindOperationsWithLedger != nil {
		return r.onFindOperationsWithLedger(ctx)
	}
	return r.BatchFileOperationRepositoryInterface.FindOperationsWithLedger(ctx)
}

func (r *hookJournalRepo) FindOperationsWithReplacements(ctx context.Context) ([]models.BatchFileOperation, error) {
	if r.onFindOperationsWithReplacements != nil {
		return r.onFindOperationsWithReplacements(ctx)
	}
	return r.BatchFileOperationRepositoryInterface.FindOperationsWithReplacements(ctx)
}

func (r *hookJournalRepo) UpdateJournalInTx(ctx context.Context, id uint, fn database.JournalUpdateFn) error {
	if r.onUpdateJournalInTx != nil {
		return r.onUpdateJournalInTx(ctx, id, fn)
	}
	return r.BatchFileOperationRepositoryInterface.UpdateJournalInTx(ctx, id, fn)
}

func (r *hookJournalRepo) UpdateRevertStatus(ctx context.Context, id uint, status models.RevertStatusEnum) error {
	if r.onUpdateRevertStatus != nil {
		return r.onUpdateRevertStatus(ctx, id, status)
	}
	return r.BatchFileOperationRepositoryInterface.UpdateRevertStatus(ctx, id, status)
}
