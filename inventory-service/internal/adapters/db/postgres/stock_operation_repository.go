package postgres

import (
	"context"
	"errors"
	"slices"

	"github.com/Holarbtw/homestock-backend/inventory-service/internal/core/domain"
	"github.com/Holarbtw/homestock-backend/inventory-service/internal/core/ports"
	"github.com/Holarbtw/homestock-backend/pkg/apperrors"
	pkgPostgres "github.com/Holarbtw/homestock-backend/pkg/postgres"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var stockOperationConstraintMap = map[string]*apperrors.CustomError{
	"fk_stock_operations_item": domain.ErrItemNotFound,
}

var _ ports.StockOperationRepository = (*StockOperationRepository)(nil)

type StockOperationRepository struct {
	pool *pgxpool.Pool
}

func NewStockOperationRepository(pool *pgxpool.Pool) *StockOperationRepository {
	return &StockOperationRepository{pool: pool}
}

func (r *StockOperationRepository) Create(ctx context.Context, operation *domain.StockOperation) (*domain.StockOperation, error) {
	if operation == nil {
		return nil, apperrors.ErrInternalServer.WithInternal(
			errors.New("creation requires operation"),
		)
	}

	if len(operation.Lines) == 0 {
		return nil, apperrors.ErrInternalServer.WithInternal(
			errors.New("creation requires lines to insert"),
		)
	}
	tx, ok := pkgPostgres.GetExecutor(ctx, r.pool).(pgx.Tx)
	if !ok {
		return nil, apperrors.ErrInternalServer.WithInternal(
			errors.New("operation creation requires WithinTransaction context"),
		)
	}

	const insertOperation = `
		insert into stock_operations (space_id, item_id, actor_user_id, type, quantity)
		values ($1, $2, $3, $4, $5)
		returning id, space_id, item_id, actor_user_id, type, quantity::text as quantity, occurred_at
	`
	rows, err := tx.Query(ctx, insertOperation,
		operation.SpaceID, operation.ItemID, operation.ActorUserID, operation.Type, operation.Quantity.String(),
	)
	if err != nil {
		return nil, apperrors.MapPgError(err, stockOperationConstraintMap)
	}
	record, err := pgx.CollectOneRow(rows, pgx.RowToStructByName[stockOperationDB])
	if err != nil {
		return nil, apperrors.MapPgError(err, stockOperationConstraintMap)
	}
	created, err := toDomainStockOperation(&record)
	if err != nil {
		return nil, err
	}

	const insertLines = `
		insert into stock_operation_lines (space_id, operation_id, item_id, batch_id, quantity)
		select $1::uuid, $2::uuid, $3::uuid, line.batch_id, line.quantity::numeric
		from unnest($4::uuid[], $5::text[]) as line(batch_id, quantity)
	`
	batchIDs := make([]uuid.UUID, 0, len(operation.Lines))
	quantities := make([]string, 0, len(operation.Lines))

	for _, line := range operation.Lines {
		batchIDs = append(batchIDs, line.BatchID)
		quantities = append(quantities, line.Quantity.String())
	}

	_, err = tx.Exec(ctx, insertLines, created.SpaceID, created.ID, created.ItemID, batchIDs, quantities)
	if err != nil {
		return nil, apperrors.MapPgError(err, nil)
	}
	created.Lines = slices.Clone(operation.Lines)
	for i := range created.Lines {
		created.Lines[i].OperationID = created.ID
		created.Lines[i].SpaceID = created.SpaceID
		created.Lines[i].ItemID = created.ItemID
	}

	return created, nil
}

func (r *StockOperationRepository) CreateReplenishment(ctx context.Context, batch *domain.Batch, actorUserID uuid.UUID) (*domain.StockOperation, error) {
	if batch == nil {
		return nil, apperrors.ErrInternalServer.WithInternal(
			errors.New("replenishment creation requires a batch"),
		)
	}
	operation := domain.StockOperation{
		SpaceID:     batch.SpaceID,
		ItemID:      batch.ItemID,
		ActorUserID: actorUserID,
		Type:        domain.Replenish,
		Quantity:    batch.RemainingQuantity,
		Lines: []domain.StockOperationLine{
			{
				BatchID:  batch.ID,
				Quantity: batch.RemainingQuantity,
			},
		},
	}

	return r.Create(ctx, &operation)
}
