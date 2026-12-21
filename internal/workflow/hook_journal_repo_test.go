package workflow

import (
	"context"

	"github.com/javinizer/javinizer-go/internal/database"
	"github.com/javinizer/javinizer-go/internal/models"
)

type hookJournalRepo struct {
	database.BatchFileOperationRepositoryInterface
	onCreate                      func(ctx context.Context, op *models.BatchFileOperation) error
	onFindByID                    func(ctx context.Context, id uint) (*models.BatchFileOperation, error)
	onUpdate                      func(ctx context.Context, op *models.BatchFileOperation) error
	onUpdateNonJournalFields      func(ctx context.Context, op *models.BatchFileOperation) error
	onUpdateJournalInTx           func(ctx context.Context, id uint, fn database.JournalUpdateFn) error
	onUpdateRevertStatus          func(ctx context.Context, id uint, status models.RevertStatusEnum) error
	onFindOperationsByDestination func(ctx context.Context, destination string) ([]models.BatchFileOperation, error)
}

func (r *hookJournalRepo) Create(ctx context.Context, op *models.BatchFileOperation) error {
	if r.onCreate != nil {
		return r.onCreate(ctx, op)
	}
	return r.BatchFileOperationRepositoryInterface.Create(ctx, op)
}

func (r *hookJournalRepo) FindByID(ctx context.Context, id uint) (*models.BatchFileOperation, error) {
	if r.onFindByID != nil {
		return r.onFindByID(ctx, id)
	}
	return r.BatchFileOperationRepositoryInterface.FindByID(ctx, id)
}

func (r *hookJournalRepo) Update(ctx context.Context, op *models.BatchFileOperation) error {
	if r.onUpdate != nil {
		return r.onUpdate(ctx, op)
	}
	return r.BatchFileOperationRepositoryInterface.Update(ctx, op)
}

func (r *hookJournalRepo) UpdateNonJournalFields(ctx context.Context, op *models.BatchFileOperation) error {
	if r.onUpdateNonJournalFields != nil {
		return r.onUpdateNonJournalFields(ctx, op)
	}
	return r.BatchFileOperationRepositoryInterface.UpdateNonJournalFields(ctx, op)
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

func (r *hookJournalRepo) FindOperationsByDestination(ctx context.Context, destination string) ([]models.BatchFileOperation, error) {
	if r.onFindOperationsByDestination != nil {
		return r.onFindOperationsByDestination(ctx, destination)
	}
	return r.BatchFileOperationRepositoryInterface.FindOperationsByDestination(ctx, destination)
}
