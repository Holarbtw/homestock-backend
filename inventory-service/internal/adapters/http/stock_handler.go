package http

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"

	"github.com/Holarbtw/homestock-backend/inventory-service/internal/core/ports"
	"github.com/Holarbtw/homestock-backend/pkg/apperrors"
	"github.com/Holarbtw/homestock-backend/pkg/httpresponse"
	pkgJWT "github.com/Holarbtw/homestock-backend/pkg/jwt"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
)

type StockHandler struct {
	stockService ports.StockService
}

func NewStockHandler(stockService ports.StockService) *StockHandler {
	return &StockHandler{
		stockService: stockService,
	}
}

// @Summary List operations for an inventory item
// @Description Returns a page of stock operations for an active item, newest first. Each operation includes all its batch lines.
// @Description Use meta.next_offset for the next page. On the last page, meta.has_more is false and meta.next_offset is null.
// @Tags Items
// @Security ApiKeyAuth
// @Produce json
// @Param item_id path string true "Item UUID" format(uuid)
// @Param limit query int false "Page size. Values above 100 are capped at 100" default(20) minimum(1)
// @Param offset query int false "Number of operations to skip" default(0) minimum(0)
// @Success 200 {object} PaginatedResponse[[]StockOperationResponse]
// @Failure 400 {object} apperrors.CustomError "INVALID_REQUEST"
// @Failure 401 {object} apperrors.CustomError "UNAUTHORIZED, INVALID_TOKEN"
// @Failure 404 {object} apperrors.CustomError "ITEM_NOT_FOUND, SPACE_NOT_FOUND"
// @Failure 500 {object} apperrors.CustomError "INTERNAL_SERVER_ERROR"
// @Router /items/{item_id}/operations [get]
func (h *StockHandler) ListItemOperations(w http.ResponseWriter, r *http.Request) {
	userID, ok := pkgJWT.GetUserIDFromContext(r.Context())
	if !ok {
		apperrors.RespondWithError(w, r, apperrors.ErrUnauthorized)
		return
	}

	itemID, err := uuid.Parse(chi.URLParam(r, "item_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	limit, offset, err := parsePagination(r.URL.RawQuery)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	operations, err := h.stockService.ListItemOperations(r.Context(), userID, itemID, limit+1, offset)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	operations, meta := paginate(operations, limit, offset)
	data := make([]StockOperationResponse, len(operations))
	for i, operation := range operations {
		data[i] = toStockOperationResponse(operation)
	}
	httpresponse.WriteJSON(w, http.StatusOK, PaginatedResponse[[]StockOperationResponse]{Data: data, Meta: meta})
}

// @Summary Replenish an inventory item
// @Description Adds a batch to an active item and returns the updated item, the new batch and its REPLENISH operation.
// @Description Send a positive quantity as a decimal string with up to three fractional digits. The optional purchased_on and expires_on fields use YYYY-MM-DD. The purchase date must be today or earlier.
// @Description Retry the same request with the same Idempotency-Key to receive the saved result with status 201. Reusing the key for a different request returns 409.
// @Tags Items
// @Security ApiKeyAuth
// @Accept json
// @Produce json
// @Param item_id path string true "Item UUID" format(uuid)
// @Param Idempotency-Key header string true "Client-generated request key, up to 200 bytes"
// @Param input body AddBatchRequest true "Batch data"
// @Success 201 {object} DataResponse[StockChangeResponse]
// @Failure 400 {object} apperrors.CustomError "INVALID_REQUEST, INVALID_ADD_BATCH, INVALID_BATCH_QUANTITY, PURCHASE_DATE_IN_FUTURE, INVALID_IDEMPOTENCY_KEY"
// @Failure 401 {object} apperrors.CustomError "UNAUTHORIZED, INVALID_TOKEN"
// @Failure 404 {object} apperrors.CustomError "ITEM_NOT_FOUND, SPACE_NOT_FOUND"
// @Failure 409 {object} apperrors.CustomError "IDEMPOTENCY_KEY_CONFLICT"
// @Failure 415 {object} apperrors.CustomError "UNSUPPORTED_MEDIA_TYPE"
// @Failure 500 {object} apperrors.CustomError "INTERNAL_SERVER_ERROR"
// @Router /items/{item_id}/batches [post]
func (h *StockHandler) Replenish(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		apperrors.RespondWithError(w, r, apperrors.ErrUnsupportedMediaType)
		return
	}

	itemID, err := uuid.Parse(chi.URLParam(r, "item_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	userID, ok := pkgJWT.GetUserIDFromContext(r.Context())
	if !ok {
		apperrors.RespondWithError(w, r, apperrors.ErrUnauthorized)
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")

	var addBatchRequest *AddBatchRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&addBatchRequest); err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest.WithInternal(err))
		return
	}

	if addBatchRequest == nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	input, err := toAddBatchInput(*addBatchRequest)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}
	input.ItemID = itemID

	stock, batches, operation, err := h.stockService.Replenish(r.Context(), idempotencyKey, input, userID)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	if operation == nil {
		err := apperrors.ErrInternalServer.WithInternal(errors.New("replenishment result is missing the stock operation"))
		apperrors.RespondWithError(w, r, err)
		return
	}

	httpresponse.WriteJSON(w, http.StatusCreated, DataResponse[StockChangeResponse]{
		Data: toStockChangeResponse(stock, batches, *operation),
	})
}

// @Summary Update a batch purchase date
// @Description Send purchased_on as YYYY-MM-DD using today's date or an earlier date. Send null to clear the date.
// @Tags Items
// @Security ApiKeyAuth
// @Accept json
// @Produce json
// @Param item_id path string true "Item UUID" format(uuid)
// @Param batch_id path string true "Batch UUID" format(uuid)
// @Param input body UpdateBatchPurchaseDateRequest true "Purchase date"
// @Success 200 {object} DataResponse[BatchResponse]
// @Failure 400 {object} apperrors.CustomError "INVALID_REQUEST, INVALID_DATE, PURCHASE_DATE_IN_FUTURE"
// @Failure 401 {object} apperrors.CustomError "UNAUTHORIZED, INVALID_TOKEN"
// @Failure 404 {object} apperrors.CustomError "ITEM_NOT_FOUND, BATCH_NOT_FOUND, SPACE_NOT_FOUND"
// @Failure 415 {object} apperrors.CustomError "UNSUPPORTED_MEDIA_TYPE"
// @Failure 500 {object} apperrors.CustomError "INTERNAL_SERVER_ERROR"
// @Router /items/{item_id}/batches/{batch_id} [patch]
func (h *StockHandler) UpdateBatchPurchaseDate(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		apperrors.RespondWithError(w, r, apperrors.ErrUnsupportedMediaType)
		return
	}

	itemID, err := uuid.Parse(chi.URLParam(r, "item_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	batchID, err := uuid.Parse(chi.URLParam(r, "batch_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	userID, ok := pkgJWT.GetUserIDFromContext(r.Context())
	if !ok {
		apperrors.RespondWithError(w, r, apperrors.ErrUnauthorized)
		return
	}

	var request UpdateBatchPurchaseDateRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&request); err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest.WithInternal(err))
		return
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	input, err := toUpdateBatchPurchaseDateInput(request, itemID, batchID)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	batch, err := h.stockService.UpdateBatchPurchaseDate(r.Context(), userID, input)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	httpresponse.WriteJSON(w, http.StatusOK, DataResponse[BatchResponse]{Data: toBatchResponse(*batch)})
}

// @Summary Consume or write off stock from an item
// @Description Creates a CONSUME or WRITE_OFF operation in earliest-expiry order and returns the updated item, affected batches and operation.
// @Description CONSUME excludes batches that expire today in UTC or earlier. WRITE_OFF includes them. Batches without an expiry date are used last.
// @Description Send a positive quantity as a decimal string with up to three fractional digits. Retry the same request with the same Idempotency-Key to receive the saved result.
// @Tags Items
// @Security ApiKeyAuth
// @Accept json
// @Produce json
// @Param item_id path string true "Item UUID" format(uuid)
// @Param Idempotency-Key header string true "Client-generated request key, up to 200 bytes"
// @Param input body DecreaseItemRequest true "Operation type and quantity"
// @Success 201 {object} DataResponse[StockChangeResponse]
// @Failure 400 {object} apperrors.CustomError "INVALID_REQUEST, INVALID_QUANTITY_FORMAT, QUANTITY_PRECISION_EXCEEDED, QUANTITY_OUT_OF_RANGE, INVALID_DECREASE_TYPE, INVALID_DECREASE_QUANTITY, INVALID_IDEMPOTENCY_KEY"
// @Failure 401 {object} apperrors.CustomError "UNAUTHORIZED, INVALID_TOKEN"
// @Failure 404 {object} apperrors.CustomError "ITEM_NOT_FOUND, SPACE_NOT_FOUND"
// @Failure 409 {object} apperrors.CustomError "INSUFFICIENT_STOCK, INSUFFICIENT_FRESH_STOCK, IDEMPOTENCY_KEY_CONFLICT"
// @Failure 415 {object} apperrors.CustomError "UNSUPPORTED_MEDIA_TYPE"
// @Failure 500 {object} apperrors.CustomError "INTERNAL_SERVER_ERROR"
// @Router /items/{item_id}/operations [post]
func (h *StockHandler) DecreaseItem(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		apperrors.RespondWithError(w, r, apperrors.ErrUnsupportedMediaType)
		return
	}

	itemID, err := uuid.Parse(chi.URLParam(r, "item_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	userID, ok := pkgJWT.GetUserIDFromContext(r.Context())
	if !ok {
		apperrors.RespondWithError(w, r, apperrors.ErrUnauthorized)
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")

	var request *DecreaseItemRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&request); err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest.WithInternal(err))
		return
	}
	if request == nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	input, err := toDecreaseItemInput(*request, itemID)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	stock, batches, operation, err := h.stockService.DecreaseItem(r.Context(), idempotencyKey, userID, input)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}
	if stock == nil || operation == nil {
		err := apperrors.ErrInternalServer.WithInternal(errors.New("item decrease result is missing the item or stock operation"))
		apperrors.RespondWithError(w, r, err)
		return
	}

	httpresponse.WriteJSON(w, http.StatusCreated, DataResponse[StockChangeResponse]{
		Data: toStockChangeResponse(stock, batches, *operation),
	})
}

// @Summary Consume or write off stock from a batch
// @Description Creates a CONSUME or WRITE_OFF operation for the selected batch and returns the updated item, batch and operation.
// @Description Send a positive quantity as a decimal string with up to three fractional digits. Retry the same request with the same Idempotency-Key to receive the saved result.
// @Tags Items
// @Security ApiKeyAuth
// @Accept json
// @Produce json
// @Param item_id path string true "Item UUID" format(uuid)
// @Param batch_id path string true "Batch UUID" format(uuid)
// @Param Idempotency-Key header string true "Client-generated request key, up to 200 bytes"
// @Param input body DecreaseBatchRequest true "Operation type and quantity"
// @Success 201 {object} DataResponse[StockChangeResponse]
// @Failure 400 {object} apperrors.CustomError "INVALID_REQUEST, INVALID_QUANTITY_FORMAT, QUANTITY_PRECISION_EXCEEDED, QUANTITY_OUT_OF_RANGE, INVALID_DECREASE_TYPE, INVALID_DECREASE_QUANTITY, INVALID_IDEMPOTENCY_KEY"
// @Failure 401 {object} apperrors.CustomError "UNAUTHORIZED, INVALID_TOKEN"
// @Failure 404 {object} apperrors.CustomError "ITEM_NOT_FOUND, BATCH_NOT_FOUND, SPACE_NOT_FOUND"
// @Failure 409 {object} apperrors.CustomError "INSUFFICIENT_STOCK, IDEMPOTENCY_KEY_CONFLICT"
// @Failure 415 {object} apperrors.CustomError "UNSUPPORTED_MEDIA_TYPE"
// @Failure 500 {object} apperrors.CustomError "INTERNAL_SERVER_ERROR"
// @Router /items/{item_id}/batches/{batch_id}/operations [post]
func (h *StockHandler) DecreaseBatch(w http.ResponseWriter, r *http.Request) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		apperrors.RespondWithError(w, r, apperrors.ErrUnsupportedMediaType)
		return
	}

	itemID, err := uuid.Parse(chi.URLParam(r, "item_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	batchID, err := uuid.Parse(chi.URLParam(r, "batch_id"))
	if err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}
	userID, ok := pkgJWT.GetUserIDFromContext(r.Context())
	if !ok {
		apperrors.RespondWithError(w, r, apperrors.ErrUnauthorized)
		return
	}
	idempotencyKey := r.Header.Get("Idempotency-Key")

	var request *DecreaseBatchRequest
	decoder := json.NewDecoder(r.Body)
	if err := decoder.Decode(&request); err != nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest.WithInternal(err))
		return
	}
	if request == nil {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		apperrors.RespondWithError(w, r, apperrors.ErrInvalidRequest)
		return
	}

	input, err := toDecreaseBatchInput(*request, itemID, batchID)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}

	stock, batches, operation, err := h.stockService.Decrease(r.Context(), idempotencyKey, input, userID)
	if err != nil {
		apperrors.RespondWithError(w, r, err)
		return
	}
	if stock == nil || operation == nil {
		err := apperrors.ErrInternalServer.WithInternal(errors.New("batch decrease result is missing the item or stock operation"))
		apperrors.RespondWithError(w, r, err)
		return
	}

	httpresponse.WriteJSON(w, http.StatusCreated, DataResponse[StockChangeResponse]{
		Data: toStockChangeResponse(stock, batches, *operation),
	})
}
