package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"uuid"

	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/domain"
)

type (
	processor interface {
		Create(context.Context, domain.Product) (domain.Product, error)
		FindByID(context.Context, domain.ProductID) (domain.Product, error)
		FindAll(context.Context, domain.Cursor, int) (domain.ProductPage, error)
		Update(context.Context, domain.Product) (domain.Product, error)
		Delete(context.Context, domain.ProductID) error
		Restock(context.Context, domain.RestockRequest) (domain.Product, bool, error)
		CreateOrder(context.Context, domain.OrderRequest) (domain.Order, bool, error)
		FindOrder(context.Context, domain.UserID, domain.OrderID) (domain.Order, error)
		FindOrders(context.Context, domain.UserID, domain.Cursor, int) (domain.OrderPage, error)
	}
	Handler struct {
		logger    *slog.Logger
		processor processor
	}
	moneyInput struct {
		MinorAmount int64           `json:"minorAmount"`
		Currency    domain.Currency `json:"currency"`
	}
	addInput struct {
		Name  string     `json:"name"`
		Stock int64      `json:"stock"`
		Price moneyInput `json:"price"`
	}
	updateInput struct {
		Name  string     `json:"name"`
		Price moneyInput `json:"price"`
	}
	restockInput struct {
		Quantity int64 `json:"quantity"`
	}
	createOrderInput struct {
		ProductID string `json:"productId"`
		Quantity  int64  `json:"quantity"`
	}
)

// NewHandler returns a product API handler.
func NewHandler(p processor, l *slog.Logger) *Handler {
	return new(Handler{
		logger:    l,
		processor: p,
	})
}

func (h *Handler) GetByID(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	p, err := h.processor.FindByID(r.Context(), domain.ProductID(id))
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			respondError(w, http.StatusNotFound, "product not found")
			return
		}
		h.respondServerError(
			w, err, "failed to find product by id",
			slog.Any("error", err), slog.String("id", id.String()),
		)
		return
	}
	respond(w, http.StatusOK, toProductResponse(p))
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := parseLimit(q.Get("limit"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	cursor, err := domain.ParseCursor(q.Get("cursor"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	page, err := h.processor.FindAll(r.Context(), cursor, limit)
	if err != nil {
		h.respondServerError(w, err, "failed to find all products", slog.Any("error", err))
		return
	}
	respond(w, http.StatusOK, toProductsPage(page))
}

func (h *Handler) Add(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength == 0 {
		respondError(w, http.StatusBadRequest, msgEmptyBody)
		return
	}

	var in addInput
	if err := decodeBody(r.Body, &in); err != nil {
		h.respondDecodeError(w, err)
		return
	}

	p := domain.Product{Name: in.Name, Price: toMoney(in.Price), Stock: in.Stock}
	if err := p.Validate(); err != nil {
		respondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	result, err := h.processor.Create(r.Context(), p)
	if err != nil {
		h.respondServerError(w, err, "failed to create product", slog.Any("error", err))
		return
	}
	respond(w, http.StatusCreated, toProductResponse(result))
}

func (h *Handler) Delete(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := h.processor.Delete(r.Context(), domain.ProductID(id)); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			respondError(w, http.StatusNotFound, "unable to delete product, which does not exist")
			return
		}
		if errors.Is(err, domain.ErrProductInUse) {
			respondError(w, http.StatusConflict, "product has existing orders")
			return
		}
		h.respondServerError(
			w, err, "failed to delete product",
			slog.Any("error", err), slog.String("id", id.String()),
		)
		return
	}
	respond(w, http.StatusOK, messageResponse{Message: "product deleted"})
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if r.ContentLength == 0 {
		respondError(w, http.StatusBadRequest, msgEmptyBody)
		return
	}

	var in updateInput
	if err := decodeBody(r.Body, &in); err != nil {
		h.respondDecodeError(w, err)
		return
	}

	p := domain.Product{ID: domain.ProductID(id), Name: in.Name, Price: toMoney(in.Price)}
	if err := p.Validate(); err != nil {
		respondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	updated, err := h.processor.Update(r.Context(), p)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			respondError(w, http.StatusNotFound, "unable to update product, which does not exist")
			return
		}
		h.respondServerError(
			w, err, "failed to update product",
			slog.Any("error", err), slog.String("id", id.String()),
		)
		return
	}
	respond(w, http.StatusOK, toProductResponse(updated))
}

func (h *Handler) Restock(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.callerID(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	if r.ContentLength == 0 {
		respondError(w, http.StatusBadRequest, msgEmptyBody)
		return
	}

	var in restockInput
	if err := decodeBody(r.Body, &in); err != nil {
		h.respondDecodeError(w, err)
		return
	}

	idem, err := idempotencyFromHeader(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := domain.ValidateRestockQuantity(in.Quantity); err != nil {
		respondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	p, replayed, err := h.processor.Restock(r.Context(),
		domain.RestockRequest{
			UserID:         userID,
			ProductID:      domain.ProductID(id),
			Quantity:       in.Quantity,
			IdempotencyKey: idem,
		},
	)
	if err != nil {
		h.respondRestockError(w, err, id)
		return
	}
	if replayed {
		w.Header().Set(headerIdempotencyReplayed, "true")
	}
	respond(w, http.StatusOK, toProductResponse(p))
}

func (h *Handler) CreateOrder(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.callerID(w, r)
	if !ok {
		return
	}

	if r.ContentLength == 0 {
		respondError(w, http.StatusBadRequest, msgEmptyBody)
		return
	}

	var in createOrderInput
	if err := decodeBody(r.Body, &in); err != nil {
		h.respondDecodeError(w, err)
		return
	}

	productID, err := uuid.Parse(in.ProductID)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	idem, err := idempotencyFromHeader(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := domain.ValidatePurchaseQuantity(in.Quantity); err != nil {
		respondError(w, http.StatusUnprocessableEntity, err.Error())
		return
	}

	order, replayed, err := h.processor.CreateOrder(r.Context(),
		domain.OrderRequest{
			UserID:         userID,
			ProductID:      domain.ProductID(productID),
			Quantity:       in.Quantity,
			IdempotencyKey: idem,
		},
	)
	if err != nil {
		h.respondOrderError(w, err, productID)
		return
	}
	w.Header().Set("Location", "/v1/orders/"+order.ID.String())
	if replayed {
		w.Header().Set(headerIdempotencyReplayed, "true")
	}
	respond(w, http.StatusCreated, toOrderResponse(order))
}

func (h *Handler) GetOrder(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.callerID(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	o, err := h.processor.FindOrder(r.Context(), userID, domain.OrderID(id))
	if err != nil {
		// a foreign order takes the same path, the caller cannot tell it from a missing one
		if errors.Is(err, domain.ErrNotFound) {
			respondError(w, http.StatusNotFound, "order not found")
			return
		}
		h.respondServerError(
			w, err, "failed to find order",
			slog.Any("error", err), slog.String("id", id.String()),
		)
		return
	}
	respond(w, http.StatusOK, toOrderResponse(o))
}

func (h *Handler) ListOrders(w http.ResponseWriter, r *http.Request) {
	userID, ok := h.callerID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit, err := parseLimit(q.Get("limit"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}
	cursor, err := domain.ParseCursor(q.Get("cursor"))
	if err != nil {
		respondError(w, http.StatusBadRequest, err.Error())
		return
	}

	page, err := h.processor.FindOrders(r.Context(), userID, cursor, limit)
	if err != nil {
		h.respondServerError(w, err, "failed to find orders", slog.Any("error", err))
		return
	}
	respond(w, http.StatusOK, toOrdersPage(page))
}

// respondRestockError maps a failed restock to its HTTP status and logs unexpected errors.
func (h *Handler) respondRestockError(w http.ResponseWriter, err error, productID uuid.UUID) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		respondError(w, http.StatusNotFound, "product not found")
	case errors.Is(err, domain.ErrIdempotencyMismatch):
		respondError(w, http.StatusUnprocessableEntity, msgIdempotencyMismatch)
	default:
		h.respondServerError(
			w, err, "failed to restock product",
			slog.Any("error", err), slog.String("product_id", productID.String()),
		)
	}
}

// respondOrderError maps a failed order creation to its HTTP status and logs unexpected errors.
func (h *Handler) respondOrderError(w http.ResponseWriter, err error, productID uuid.UUID) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		respondError(w, http.StatusNotFound, "product not found")
	case errors.Is(err, domain.ErrInsufficientStock):
		respondError(w, http.StatusConflict, "insufficient stock")
	case errors.Is(err, domain.ErrIdempotencyMismatch):
		respondError(w, http.StatusUnprocessableEntity, msgIdempotencyMismatch)
	default:
		h.respondServerError(
			w, err, "failed to create order",
			slog.Any("error", err), slog.String("product_id", productID.String()),
		)
	}
}

// respondServerError maps outages, timeouts and client disconnects to their status and logs them.
func (h *Handler) respondServerError(w http.ResponseWriter, err error, logMsg string, attrs ...any) {
	switch {
	case errors.Is(err, domain.ErrUnavailable):
		h.logger.Warn(logMsg, attrs...)
		respondError(w, http.StatusServiceUnavailable, msgUnavailable)
	case errors.Is(err, context.DeadlineExceeded):
		h.logger.Warn(logMsg, attrs...)
		respondError(w, http.StatusServiceUnavailable, msgTimedOut)
	case errors.Is(err, context.Canceled):
		h.logger.Debug(logMsg, attrs...)
		respondError(w, statusClientClosedRequest, msgCanceled)
	default:
		h.internalError(w, logMsg, attrs...)
	}
}

// respondDecodeError answers a decoder error, logging client stalls and disconnects at debug level.
func (h *Handler) respondDecodeError(w http.ResponseWriter, err error) {
	if errors.Is(err, errBodyTimeout) || errors.Is(err, errBodyAborted) {
		h.logger.Debug("decode body failed", slog.Any("error", err))
	} else {
		h.logger.Warn("decode body failed", slog.Any("error", err))
	}
	msg, status := mapDecodeError(err)
	respondError(w, status, msg)
}

// internalError logs the failure with attrs and replies with a generic 500.
func (h *Handler) internalError(w http.ResponseWriter, msg string, attrs ...any) {
	h.logger.Error(msg, attrs...)
	respondError(w, http.StatusInternalServerError, msgInternalError)
}

// callerID reads the authenticated user, its absence on a protected route is a mux wiring bug.
func (h *Handler) callerID(w http.ResponseWriter, r *http.Request) (domain.UserID, bool) {
	userID, ok := auth.UserID(r.Context())
	if !ok {
		h.internalError(w, "user id missing on protected route")
	}
	return domain.UserID(userID), ok
}

// idempotencyFromHeader rejects a repeated header, since a proxy may join the values into a new key.
func idempotencyFromHeader(r *http.Request) (domain.IdempotencyKey, error) {
	vals := r.Header.Values(headerIdempotencyKey)
	if len(vals) != 1 {
		return "", errors.New(msgIdempotencyRequired)
	}
	key := domain.IdempotencyKey(vals[0])
	if err := key.Validate(); err != nil {
		return "", err
	}
	return key, nil
}

func parseLimit(raw string) (int, error) {
	if raw == "" {
		return domain.DefaultPageSize, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid limit: %q", raw)
	}
	return domain.NormalizePageSize(n), nil
}
