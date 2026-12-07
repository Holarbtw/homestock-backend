package services

import (
	"context"
	"time"

	"github.com/Holarbtw/homestock-backend/inventory-service/internal/core/domain"
	"github.com/Holarbtw/homestock-backend/inventory-service/internal/core/ports"
	"github.com/Holarbtw/homestock-backend/pkg/apperrors"
	"github.com/Holarbtw/homestock-backend/pkg/quantity"
	"github.com/google/uuid"
)

type StockService struct {
	txManager       ports.TxManager
	itemRepo        ports.ItemRepository
	spaceRepo       ports.SpaceRepository
	batchRepo       ports.BatchRepository
	idempotencyRepo ports.IdempotencyRepository
	stockRepo       ports.StockOperationRepository
}

func NewStockService(
	txManager ports.TxManager,
	itemRepo ports.ItemRepository,
	spaceRepo ports.SpaceRepository,
	batchRepo ports.BatchRepository,
	idempotencyRepo ports.IdempotencyRepository,
	stockRepo ports.StockOperationRepository,
) *StockService {
	return &StockService{
		txManager:       txManager,
		itemRepo:        itemRepo,
		spaceRepo:       spaceRepo,
		batchRepo:       batchRepo,
		idempotencyRepo: idempotencyRepo,
		stockRepo:       stockRepo,
	}
}

func (s *StockService) UpdateBatchPurchaseDate(
	ctx context.Context,
	userID uuid.UUID,
	input *ports.UpdateBatchPurchaseDateInput,
) (*domain.Batch, error) {
	if input == nil || !input.PurchasedOn.Set {
		return nil, apperrors.ErrInvalidRequest
	}
	purchasedOn := input.PurchasedOn.Value
	if err := validatePurchaseDate(purchasedOn, time.Now()); err != nil {
		return nil, err
	}

	space, err := s.spaceRepo.GetByOwnerUserID(ctx, userID)
	if err != nil {
		return nil, err
	}

	var batch *domain.Batch
	err = s.txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		if _, err := s.itemRepo.GetByIDForUpdate(txCtx, space.ID, input.ItemID); err != nil {
			return err
		}

		updated, err := s.batchRepo.UpdatePurchaseDate(txCtx, space.ID, input.ItemID, input.BatchID, purchasedOn)
		if err != nil {
			return err
		}
		batch = updated
		return nil
	})
	if err != nil {
		return nil, err
	}
	return batch, nil
}

func (s *StockService) Replenish(
	ctx context.Context,
	idempotencyKey string,
	input *ports.AddBatchInput,
	userID uuid.UUID,
) (stock *domain.ItemStock, batches []domain.Batch, operation *domain.StockOperation, err error) {
	err = validateAddBatchInput(input)
	if err != nil {
		return nil, nil, nil, err
	}

	err = validateIdempotencyKey(idempotencyKey)
	if err != nil {
		return nil, nil, nil, err
	}

	space, err := s.spaceRepo.GetByOwnerUserID(ctx, userID)
	if err != nil {
		return nil, nil, nil, err
	}

	txErr := s.txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		fingerprint, err := buildFingerprint(input)
		if err != nil {
			return err
		}

		result, err := reserveOrLoadResult(s.idempotencyRepo, txCtx, space.ID, idempotencyKey, fingerprint)
		if err != nil {
			return err
		}

		if result != nil {
			decodedItem, decodedBatches, decodedStockOperation, err := decodeItemResult(result.Data)
			if err != nil {
				return err
			}

			stock = decodedItem
			batches = decodedBatches
			operation = decodedStockOperation

			return nil
		}

		item, err := s.itemRepo.GetByIDForUpdate(txCtx, space.ID, input.ItemID)
		if err != nil {
			return err
		}

		stock = &domain.ItemStock{Item: *item}

		batches = make([]domain.Batch, 0, 1)

		batch, err := s.batchRepo.Create(txCtx, domain.Batch{
			SpaceID:           space.ID,
			ItemID:            input.ItemID,
			RemainingQuantity: input.Quantity,
			PurchasedOn:       input.PurchasedOn,
			ExpiresOn:         input.ExpiresOn,
		})

		if err != nil {
			return err
		}

		op, err := s.stockRepo.CreateReplenishment(txCtx, batch, userID)
		if err != nil {
			return err
		}

		batches = append(batches, *batch)
		operation = op
		total, err := s.batchRepo.GetTotalQuantity(txCtx, space.ID, input.ItemID)
		if err != nil {
			return err
		}

		stock.TotalQuantity = total

		data, err := encodeItemResult(stock, batches, operation)
		if err != nil {
			return err
		}

		return s.idempotencyRepo.SaveResult(
			txCtx, space.ID, idempotencyKey, ports.IdempotencyResult{Data: data})
	})

	if txErr != nil {
		return nil, nil, nil, txErr
	}

	return stock, batches, operation, nil
}

func (s *StockService) Decrease(ctx context.Context, idempotencyKey string, input *ports.DecreaseBatchInput, userID uuid.UUID) (stock *domain.ItemStock, batches []domain.Batch, operation *domain.StockOperation, err error) {
	err = validateDecreaseItemInput(input)
	if err != nil {
		return nil, nil, nil, err
	}

	err = validateIdempotencyKey(idempotencyKey)
	if err != nil {
		return nil, nil, nil, err
	}

	space, err := s.spaceRepo.GetByOwnerUserID(ctx, userID)
	if err != nil {
		return nil, nil, nil, err
	}

	txErr := s.txManager.WithinTransaction(ctx, func(txCtx context.Context) error {
		fingerprint, err := buildFingerprint(input)
		if err != nil {
			return err
		}

		result, err := reserveOrLoadResult(s.idempotencyRepo, txCtx, space.ID, idempotencyKey, fingerprint)
		if err != nil {
			return err
		}

		if result != nil {
			decodedItem, decodedBatches, decodedStockOperation, err := decodeItemResult(result.Data)
			if err != nil {
				return err
			}

			stock = decodedItem
			batches = decodedBatches
			operation = decodedStockOperation

			return nil
		}

		item, err := s.itemRepo.GetByIDForUpdate(txCtx, space.ID, input.ItemID)
		if err != nil {
			return err
		}

		stock = &domain.ItemStock{Item: *item}
		batches = make([]domain.Batch, 0, 1)

		batch, err := s.batchRepo.GetByID(txCtx, space.ID, item.ID, input.BatchID)
		if err != nil {
			return err
		}

		if batch.RemainingQuantity.Thousandths() < input.Quantity.Thousandths() {
			return domain.ErrInsufficientStock
		}

		thousands := batch.RemainingQuantity.Thousandths()
		thousands -= input.Quantity.Thousandths()

		remainingQuantity, err := quantity.NewQuantity(thousands)
		if err != nil {
			return err
		}

		batch.RemainingQuantity = *remainingQuantity

		batch, err = s.batchRepo.Decrease(txCtx, *batch)
		if err != nil {
			return err
		}

		batches = append(batches, *batch)

		op, err := s.stockRepo.Create(txCtx, &domain.StockOperation{
			SpaceID:     space.ID,
			ItemID:      item.ID,
			ActorUserID: userID,
			Type:        input.Type,
			Quantity:    input.Quantity,
			Lines: []domain.StockOperationLine{
				{
					BatchID:  batch.ID,
					Quantity: input.Quantity,
				},
			},
		})
		if err != nil {
			return err
		}

		operation = op
		total, err := s.batchRepo.GetTotalQuantity(txCtx, space.ID, input.ItemID)
		if err != nil {
			return err
		}

		stock.TotalQuantity = total

		data, err := encodeItemResult(stock, batches, operation)
		if err != nil {
			return err
		}

		return s.idempotencyRepo.SaveResult(
			txCtx, space.ID, idempotencyKey, ports.IdempotencyResult{Data: data})

	})

	if txErr != nil {
		return nil, nil, nil, txErr
	}

	return stock, batches, operation, nil
}
