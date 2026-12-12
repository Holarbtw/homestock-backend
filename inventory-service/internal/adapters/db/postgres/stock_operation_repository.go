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

func (r *StockOperationRepository) ListByItem(ctx context.Context, spaceID, itemID uuid.UUID, limit, offset int) ([]domain.StockOperation, error) {
	const query = `
		with page as (
			select id, space_id, item_id, actor_user_id, type,
				quantity::text as quantity, occurred_at
			from stock_operations
			where space_id = $1 and item_id = $2
			order by occurred_at desc, id asc
			limit $3 offset $4
		)
		select p.*, l.batch_id, l.quantity::text as line_quantity
		from page p
		left join stock_operation_lines l
			on l.operation_id = p.id and l.space_id = p.space_id and l.item_id = p.item_id
		order by p.occurred_at desc, p.id asc, l.batch_id asc
	`
	rows, err := pkgPostgres.GetExecutor(ctx, r.pool).Query(ctx, query, spaceID, itemID, limit, offset)
	if err != nil {
		return nil, apperrors.MapPgError(err, nil)
	}

	records, err := pgx.CollectRows(rows, pgx.RowToStructByName[stockOperationHistoryRowDB])
	if err != nil {
		return nil, apperrors.MapPgError(err, nil)
	}

	operations := make([]domain.StockOperation, 0)
	for i := range records {
		record := &records[i]
		if len(operations) == 0 || operations[len(operations)-1].ID != record.ID {
			operation, err := toDomainStockOperation(&record.stockOperationDB)
			if err != nil {
				return nil, err
			}
			operations = append(operations, *operation)
		}

		line, err := toDomainStockOperationLine(record)
		if err != nil {
			return nil, err
		}
		if line != nil {
			operation := &operations[len(operations)-1]
			operation.Lines = append(operation.Lines, *line)
		}
	}
	return operations, nil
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
