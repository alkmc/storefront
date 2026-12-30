package httpapi

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/domain"
)

const (
	testMaxBodyBytes = 1 << 20 // 1 MiB
	testJWTSecret    = "test-secret"
)

var noLog = slog.New(slog.DiscardHandler)

// operation is a valid request to one API endpoint.
type operation struct {
	method string
	path   string
	body   string
}

func setupTest(t *testing.T) (http.Handler, *stubProcessor) {
	t.Helper()
	proc := new(stubProcessor{})

	h := NewHandler(proc, noLog)
	mux := NewMux(h, Auth(auth.NewVerifier(testJWTSecret)))
	return withSpec(t, bodyLimit(testMaxBodyBytes)(mux)), proc
}

func TestGetProduct(t *testing.T) {
	mux, proc := setupTest(t)

	tests := []struct {
		name           string
		id             string
		setupMock      func()
		expectedStatus int
		expectedMsg    string // for error cases
	}{
		{
			name: "success",
			id:   uuid.NewV7().String(),
			setupMock: func() {
				proc.findByID = func(_ context.Context, id domain.ProductID) (domain.Product, error) {
					return domain.Product{ID: id, Name: "Car", Price: testMoney()}, nil
				}
			},
			expectedStatus: http.StatusOK,
		},
		{
			name:           "incorrect uuid",
			id:             "incorrect",
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid uuid",
		},
		{
			name: "non-existing product",
			id:   uuid.NewV7().String(),
			setupMock: func() {
				proc.findByID = func(_ context.Context, _ domain.ProductID) (domain.Product, error) {
					return domain.Product{}, domain.ErrNotFound
				}
			},
			expectedStatus: http.StatusNotFound,
			expectedMsg:    "product not found",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/products/"+tt.id, nil)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			if tt.expectedStatus == http.StatusOK {
				p := decodeJSON[productResponse](t, resp.Body)
				if p.ID != uuid.MustParse(tt.id) {
					t.Errorf("got id %v, want %v", p.ID, tt.id)
				}
				if p.Name != "Car" {
					t.Errorf("got name %v, want %v", p.Name, "Car")
				}
				if p.Price.MinorAmount != 123 || p.Price.Currency != domain.CurrencyPLN {
					t.Errorf("got price %+v, want 123 PLN", p.Price)
				}
				return
			}
			e := decodeJSON[messageResponse](t, resp.Body)
			if e.Message != tt.expectedMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
			}
		})
	}
}

func TestListProducts(t *testing.T) {
	mux, proc := setupTest(t)

	cursorID := uuid.NewV7()
	lastID := uuid.NewV7()

	tests := []struct {
		name           string
		url            string
		setupMock      func()
		expectedStatus int
		expectedMsg    string
		expectedNames  []string
		wantNextCursor string
	}{
		{
			name: "success with default pagination",
			setupMock: func() {
				proc.findAll = func(_ context.Context, cursor domain.Cursor, limit int) (domain.ProductPage, error) {
					if _, ok := cursor.After(); limit != 50 || ok {
						t.Errorf("got limit=%d cursor=%v, want 50/first-page", limit, cursor)
					}
					return domain.ProductPage{Items: []domain.Product{{Name: "Car", Price: testMoney()}}}, nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedNames:  []string{"Car"},
		},
		{
			name: "explicit limit and cursor",
			url:  "/v1/products?limit=10&cursor=" + cursorID.String(),
			setupMock: func() {
				proc.findAll = func(_ context.Context, cursor domain.Cursor, limit int) (domain.ProductPage, error) {
					id, ok := cursor.After()
					if limit != 10 || !ok || id != cursorID {
						t.Errorf("got limit=%d cursor=%v, want 10/%s", limit, cursor, cursorID)
					}
					return domain.ProductPage{Items: []domain.Product{{Name: "Car", Price: testMoney()}}}, nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedNames:  []string{"Car"},
		},
		{
			name: "limit clamped to max",
			url:  "/v1/products?limit=500",
			setupMock: func() {
				proc.findAll = func(_ context.Context, _ domain.Cursor, limit int) (domain.ProductPage, error) {
					if limit != 200 {
						t.Errorf("got limit=%d, want 200", limit)
					}
					return domain.ProductPage{}, nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedNames:  []string{},
		},
		{
			name: "negative limit falls back to default",
			url:  "/v1/products?limit=-5",
			setupMock: func() {
				proc.findAll = func(_ context.Context, _ domain.Cursor, limit int) (domain.ProductPage, error) {
					if limit != 50 {
						t.Errorf("got limit=%d, want 50", limit)
					}
					return domain.ProductPage{}, nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedNames:  []string{},
		},
		{
			name: "more pages set next cursor",
			setupMock: func() {
				proc.findAll = func(_ context.Context, _ domain.Cursor, _ int) (domain.ProductPage, error) {
					return domain.ProductPage{
						Items:   []domain.Product{{ID: domain.ProductID(lastID), Name: "Car", Price: testMoney()}},
						HasMore: true,
					}, nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedNames:  []string{"Car"},
			wantNextCursor: lastID.String(),
		},
		{
			name:           "invalid limit",
			url:            "/v1/products?limit=abc",
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid limit: \"abc\"",
		},
		{
			name:           "invalid cursor",
			url:            "/v1/products?cursor=xyz",
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid cursor: \"xyz\"",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			url := tt.url
			if url == "" {
				url = "/v1/products"
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			if tt.expectedMsg != "" {
				e := decodeJSON[messageResponse](t, resp.Body)
				if e.Message != tt.expectedMsg {
					t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
				}
				return
			}
			page := decodeJSON[productsPage](t, resp.Body)
			if len(page.Items) != len(tt.expectedNames) {
				t.Fatalf("got len %d, want %d", len(page.Items), len(tt.expectedNames))
			}
			for i, name := range tt.expectedNames {
				if page.Items[i].Name != name {
					t.Errorf("got name %q, want %q", page.Items[i].Name, name)
				}
			}
			if page.NextCursor != tt.wantNextCursor {
				t.Errorf("got nextCursor %q, want %q", page.NextCursor, tt.wantNextCursor)
			}
		})
	}
}

func TestAddProduct(t *testing.T) {
	mux, proc := setupTest(t)

	tests := []struct {
		name           string
		body           any
		setupMock      func()
		expectedStatus int
		expectedMsg    string
	}{
		{
			name: "success",
			body: addInput{Name: "Car", Stock: 7, Price: testMoneyInput(123)},
			setupMock: func() {
				proc.create = func(_ context.Context, p domain.Product) (domain.Product, error) {
					return p, nil
				}
			},
			expectedStatus: http.StatusCreated,
		},
		{
			name: "client supplied id rejected",
			body: map[string]any{
				"id":    uuid.NewV7().String(),
				"name":  "Car",
				"price": testMoneyJSON(123),
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "unknown field \"id\"",
		},
		{
			name:           "negative price",
			body:           addInput{Name: "Car", Price: testMoneyInput(-1)},
			setupMock:      func() {},
			expectedStatus: http.StatusUnprocessableEntity,
			expectedMsg:    "the product price must be positive",
		},
		{
			name:           "wrong field type",
			body:           map[string]any{"name": 1, "price": testMoneyJSON(123)},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid value for the \"name\" field",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			b, err := json.Marshal(tt.body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			req := newAuthorizedRequest(t, http.MethodPost, "/v1/products", bytes.NewReader(b))
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			if tt.expectedStatus == http.StatusCreated {
				if p := decodeJSON[productResponse](t, resp.Body); p.Stock != 7 {
					t.Errorf("got stock %d, want 7", p.Stock)
				}
				return
			}
			if tt.expectedMsg != "" {
				e := decodeJSON[messageResponse](t, resp.Body)
				if e.Message != tt.expectedMsg {
					t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
				}
			}
		})
	}
}

func TestServiceErrorMapping(t *testing.T) {
	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantMsg    string
	}{
		{
			name:       "unavailable",
			err:        domain.ErrUnavailable,
			wantStatus: http.StatusServiceUnavailable,
			wantMsg:    msgUnavailable,
		},
		{
			name:       "timed out",
			err:        context.DeadlineExceeded,
			wantStatus: http.StatusServiceUnavailable,
			wantMsg:    msgTimedOut,
		},
		{
			name:       "canceled",
			err:        context.Canceled,
			wantStatus: statusClientClosedRequest,
			wantMsg:    msgCanceled,
		},
		{
			name:       "unexpected error stays opaque",
			err:        errors.New(`relation "products" does not exist`),
			wantStatus: http.StatusInternalServerError,
			wantMsg:    msgInternalError,
		},
	}

	for _, tt := range tests {
		for _, op := range validAPIRequests() {
			t.Run(tt.name+" "+op.method+" "+op.path, func(t *testing.T) {
				mux, proc := setupTest(t)
				proc.failWith(fmt.Errorf("query failed: %w", tt.err))

				req := newAuthorizedRequest(t, op.method, op.path, strings.NewReader(op.body))
				resp := httptest.NewRecorder()
				mux.ServeHTTP(resp, req)

				if resp.Code != tt.wantStatus {
					t.Errorf("got status %d, want %d", resp.Code, tt.wantStatus)
				}
				e := decodeJSON[messageResponse](t, resp.Body)
				if e.Message != tt.wantMsg {
					t.Errorf("got msg %q, want %q", e.Message, tt.wantMsg)
				}
			})
		}
	}
}

func TestRouting(t *testing.T) {
	mux, _ := setupTest(t)
	id := uuid.NewV7().String()

	tests := []struct {
		name      string
		method    string
		path      string
		wantCode  int
		wantAllow string
		wantMsg   string
	}{
		{
			name:     "unknown path",
			method:   http.MethodGet,
			path:     "/nope",
			wantCode: http.StatusNotFound,
			wantMsg:  msgUnknownRoute,
		},
		{
			name:      "wrong method on products",
			method:    http.MethodDelete,
			path:      "/v1/products",
			wantCode:  http.StatusMethodNotAllowed,
			wantAllow: "GET, HEAD, POST",
			wantMsg:   msgMethodNotAllowed,
		},
		{
			name:      "wrong method on product",
			method:    http.MethodPatch,
			path:      "/v1/products/" + id,
			wantCode:  http.StatusMethodNotAllowed,
			wantAllow: "GET, HEAD, PUT, DELETE",
			wantMsg:   msgMethodNotAllowed,
		},
		{
			name:      "wrong method on restock",
			method:    http.MethodGet,
			path:      "/v1/products/" + id + "/restock",
			wantCode:  http.StatusMethodNotAllowed,
			wantAllow: "POST",
			wantMsg:   msgMethodNotAllowed,
		},
		{
			name:      "wrong method on orders",
			method:    http.MethodDelete,
			path:      "/v1/orders",
			wantCode:  http.StatusMethodNotAllowed,
			wantAllow: "GET, HEAD, POST",
			wantMsg:   msgMethodNotAllowed,
		},
		{
			name:      "wrong method on order",
			method:    http.MethodPut,
			path:      "/v1/orders/" + id,
			wantCode:  http.StatusMethodNotAllowed,
			wantAllow: "GET, HEAD",
			wantMsg:   msgMethodNotAllowed,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.path, nil)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.wantCode {
				t.Errorf("got status %d, want %d", resp.Code, tt.wantCode)
			}
			if got := resp.Header().Get("Allow"); got != tt.wantAllow {
				t.Errorf("got Allow %q, want %q", got, tt.wantAllow)
			}
			if got := resp.Header().Get("Content-Type"); got != MediaTypeJSON {
				t.Errorf("got Content-Type %q, want %q", got, MediaTypeJSON)
			}
			if e := decodeJSON[messageResponse](t, resp.Body); e.Message != tt.wantMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.wantMsg)
			}
		})
	}
}

func TestBodyTooLarge(t *testing.T) {
	const limit = 16 // bytes
	h := NewHandler(new(stubProcessor{}), noLog)
	routes := NewMux(h, Auth(auth.NewVerifier(testJWTSecret)))
	mux := withSpec(t, bodyLimit(limit)(routes))

	for _, op := range validAPIRequests() {
		if op.body == "" {
			continue
		}
		t.Run(op.method+" "+op.path, func(t *testing.T) {
			req := newAuthorizedRequest(t, op.method, op.path, strings.NewReader(op.body))
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("got status %d, want %d", resp.Code, http.StatusRequestEntityTooLarge)
			}
			e := decodeJSON[messageResponse](t, resp.Body)
			want := "request body too large: max 16 bytes"
			if e.Message != want {
				t.Errorf("got msg %q, want %q", e.Message, want)
			}
		})
	}
}

func TestIncompleteBody(t *testing.T) {
	mux, _ := setupTest(t)

	tests := []struct {
		name     string
		newBody  func() io.Reader
		wantCode int
		wantMsg  string
	}{
		{
			name: "body stalls past the read timeout",
			newBody: func() io.Reader {
				return iotest.ErrReader(&net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded})
			},
			wantCode: http.StatusRequestTimeout,
			wantMsg:  msgBodyTimeout,
		},
		{
			name:     "client aborts the body",
			newBody:  func() io.Reader { return iotest.ErrReader(io.ErrUnexpectedEOF) },
			wantCode: statusClientClosedRequest,
			wantMsg:  msgCanceled,
		},
		{
			name:     "empty body",
			newBody:  func() io.Reader { return strings.NewReader("") },
			wantCode: http.StatusBadRequest,
			wantMsg:  msgEmptyBody,
		},
		{
			name:     "truncated JSON",
			newBody:  func() io.Reader { return strings.NewReader("{") },
			wantCode: http.StatusBadRequest,
			wantMsg:  msgMalformedJSON,
		},
	}

	for _, tt := range tests {
		for _, op := range validAPIRequests() {
			if op.body == "" {
				continue
			}
			t.Run(tt.name+" "+op.method+" "+op.path, func(t *testing.T) {
				req := newAuthorizedRequest(t, op.method, op.path, tt.newBody())
				resp := httptest.NewRecorder()
				mux.ServeHTTP(resp, req)

				if resp.Code != tt.wantCode {
					t.Errorf("got status %d, want %d", resp.Code, tt.wantCode)
				}
				e := decodeJSON[messageResponse](t, resp.Body)
				if e.Message != tt.wantMsg {
					t.Errorf("got msg %q, want %q", e.Message, tt.wantMsg)
				}
			})
		}
	}
}

func TestDeleteProduct(t *testing.T) {
	mux, proc := setupTest(t)
	id := uuid.NewV7()

	tests := []struct {
		name           string
		id             string
		setupMock      func()
		expectedStatus int
		expectedMsg    string
	}{
		{
			name: "not existing",
			id:   uuid.NewV7().String(),
			setupMock: func() {
				proc.delete = func(_ context.Context, _ domain.ProductID) error {
					return domain.ErrNotFound
				}
			},
			expectedStatus: http.StatusNotFound,
			expectedMsg:    "unable to delete product, which does not exist",
		},
		{
			name: "success",
			id:   id.String(),
			setupMock: func() {
				proc.delete = func(_ context.Context, gotID domain.ProductID) error {
					if gotID != domain.ProductID(id) {
						t.Errorf("got id %v, want %v", gotID, id)
					}
					return nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedMsg:    "product deleted",
		},
		{
			name: "product in use",
			id:   uuid.NewV7().String(),
			setupMock: func() {
				proc.delete = func(_ context.Context, _ domain.ProductID) error {
					return domain.ErrProductInUse
				}
			},
			expectedStatus: http.StatusConflict,
			expectedMsg:    "product has existing orders",
		},
		{
			name:           "invalid uuid",
			id:             "nope",
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid uuid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			req := newAuthorizedRequest(t, http.MethodDelete, "/v1/products/"+tt.id, nil)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			e := decodeJSON[messageResponse](t, resp.Body)
			if e.Message != tt.expectedMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
			}
		})
	}
}

func TestUpdateProduct(t *testing.T) {
	mux, proc := setupTest(t)

	tests := []struct {
		name           string
		id             string
		body           any
		setupMock      func()
		expectedStatus int
		expectedName   string
		expectedMsg    string
	}{
		{
			name: "success",
			id:   uuid.NewV7().String(),
			body: updateInput{Name: "Updated", Price: testMoneyInput(9990)},
			setupMock: func() {
				proc.update = func(_ context.Context, p domain.Product) (domain.Product, error) {
					p.Stock = 7 // stock comes from the store, not the request body
					return p, nil
				}
			},
			expectedStatus: http.StatusOK,
			expectedName:   "Updated",
		},
		{
			name:           "invalid uuid",
			id:             "nope",
			body:           updateInput{Name: "Updated", Price: testMoneyInput(9990)},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid uuid",
		},
		{
			name: "client supplied id rejected",
			id:   uuid.NewV7().String(),
			body: map[string]any{
				"id":    uuid.NewV7().String(),
				"name":  "Updated",
				"price": testMoneyJSON(9990),
			},
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "unknown field \"id\"",
		},
		{
			name:           "negative price",
			id:             uuid.NewV7().String(),
			body:           updateInput{Name: "Updated", Price: testMoneyInput(-1)},
			setupMock:      func() {},
			expectedStatus: http.StatusUnprocessableEntity,
			expectedMsg:    "the product price must be positive",
		},
		{
			name: "not existing",
			id:   uuid.NewV7().String(),
			body: updateInput{Name: "Updated", Price: testMoneyInput(9990)},
			setupMock: func() {
				proc.update = func(_ context.Context, _ domain.Product) (domain.Product, error) {
					return domain.Product{}, domain.ErrNotFound
				}
			},
			expectedStatus: http.StatusNotFound,
			expectedMsg:    "unable to update product, which does not exist",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			b, err := json.Marshal(tt.body)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			req := newAuthorizedRequest(t, http.MethodPut, "/v1/products/"+tt.id, bytes.NewReader(b))
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			if tt.expectedStatus == http.StatusOK {
				p := decodeJSON[productResponse](t, resp.Body)
				gotID := p.ID.String()
				if gotID != tt.id {
					t.Errorf("got id %s, want %s", gotID, tt.id)
				}
				if p.Name != tt.expectedName {
					t.Errorf("got name %q, want %q", p.Name, tt.expectedName)
				}
				if p.Stock != 7 {
					t.Errorf("got stock %d, want 7 (from store, not request)", p.Stock)
				}
				return
			}
			e := decodeJSON[messageResponse](t, resp.Body)
			if e.Message != tt.expectedMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
			}
		})
	}
}

func TestRestock(t *testing.T) {
	want := testRestock()
	product := domain.Product{
		ID:    want.ProductID,
		Name:  "Widget",
		Price: testMoney(),
		Stock: 7,
	}
	wantProduct := productResponse{
		ID:    uuid.UUID(want.ProductID),
		Name:  "Widget",
		Price: toMoneyDTO(testMoney()),
		Stock: 7,
	}

	tests := []struct {
		name       string
		replayed   bool
		wantHeader string
	}{
		{name: "first call", replayed: false, wantHeader: ""},
		{name: "replay", replayed: true, wantHeader: "true"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got domain.RestockRequest
			mux, proc := setupTest(t)
			proc.restock = func(_ context.Context, req domain.RestockRequest) (domain.Product, bool, error) {
				got = req
				return product, tt.replayed, nil
			}

			resp := postRestock(t, mux, want)

			if resp.Code != http.StatusOK {
				t.Fatalf("got status %d, want %d: %s", resp.Code, http.StatusOK, resp.Body)
			}
			if got != want {
				t.Errorf("got request %+v, want %+v", got, want)
			}
			gotProduct := decodeJSON[productResponse](t, resp.Body)
			if gotProduct != wantProduct {
				t.Errorf("got product %+v, want %+v", gotProduct, wantProduct)
			}
			header := resp.Header().Get(headerIdempotencyReplayed)
			if header != tt.wantHeader {
				t.Errorf("got %s %q, want %q", headerIdempotencyReplayed, header, tt.wantHeader)
			}
		})
	}
}

func TestRestock_Errors(t *testing.T) {
	tests := []struct {
		name       string
		key        domain.IdempotencyKey
		quantity   int64
		serviceErr error
		wantCode   int
		wantMsg    string
	}{
		{
			name:       "missing key",
			key:        "",
			quantity:   5,
			serviceErr: nil,
			wantCode:   http.StatusBadRequest,
			wantMsg:    msgIdempotencyRequired,
		},
		{
			name:       "quantity out of range",
			key:        "key",
			quantity:   0,
			serviceErr: nil,
			wantCode:   http.StatusUnprocessableEntity,
			wantMsg:    "quantity must be between 1 and 1000000",
		},
		{
			name:       "missing product",
			key:        "key",
			quantity:   5,
			serviceErr: domain.ErrNotFound,
			wantCode:   http.StatusNotFound,
			wantMsg:    "product not found",
		},
		{
			name:       "key used for something else",
			key:        "key",
			quantity:   5,
			serviceErr: domain.ErrIdempotencyMismatch,
			wantCode:   http.StatusUnprocessableEntity,
			wantMsg:    msgIdempotencyMismatch,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux, proc := setupTest(t)
			proc.restock = func(context.Context, domain.RestockRequest) (domain.Product, bool, error) {
				return domain.Product{}, false, tt.serviceErr
			}
			req := testRestock()
			req.IdempotencyKey = tt.key
			req.Quantity = tt.quantity

			resp := postRestock(t, mux, req)

			if resp.Code != tt.wantCode {
				t.Errorf("got status %d, want %d", resp.Code, tt.wantCode)
			}
			if e := decodeJSON[messageResponse](t, resp.Body); e.Message != tt.wantMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.wantMsg)
			}
		})
	}
}

func TestRestock_InvalidProductID(t *testing.T) {
	mux, _ := setupTest(t)
	body := strings.NewReader(`{"quantity":5}`)
	req := newAuthorizedRequest(t, http.MethodPost, "/v1/products/nope/restock", body)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)

	if resp.Code != http.StatusBadRequest {
		t.Errorf("got status %d, want %d", resp.Code, http.StatusBadRequest)
	}
	if e := decodeJSON[messageResponse](t, resp.Body); e.Message != "invalid uuid" {
		t.Errorf("got msg %q, want %q", e.Message, "invalid uuid")
	}
}

func TestCreateOrder(t *testing.T) {
	mux, proc := setupTest(t)

	productID := uuid.NewV7()
	userID := uuid.NewV7()
	orderID := uuid.NewV7()
	createdAt := time.Date(2026, time.December, 24, 18, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		productID      string
		quantity       int64
		setupMock      func()
		expectedStatus int
		expectedMsg    string
	}{
		{
			name:      "success",
			productID: productID.String(),
			quantity:  2,
			setupMock: func() {
				proc.createOrder = func(_ context.Context, req domain.OrderRequest) (domain.Order, bool, error) {
					if req.UserID != domain.UserID(userID) {
						t.Errorf("got user %v, want %v", req.UserID, userID)
					}
					o := domain.Order{
						ID:        domain.OrderID(orderID),
						UserID:    req.UserID,
						ProductID: req.ProductID,
						Quantity:  req.Quantity,
						UnitPrice: testMoney(),
						CreatedAt: createdAt,
					}
					return o, false, nil
				}
			},
			expectedStatus: http.StatusCreated,
		},
		{
			name:           "invalid product id",
			productID:      "nope",
			quantity:       2,
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid uuid",
		},
		{
			name:           "quantity below min",
			productID:      productID.String(),
			quantity:       0,
			setupMock:      func() {},
			expectedStatus: http.StatusUnprocessableEntity,
			expectedMsg:    "quantity must be between 1 and 10000",
		},
		{
			name:      "product not found",
			productID: productID.String(),
			quantity:  2,
			setupMock: func() {
				proc.createOrder = func(context.Context, domain.OrderRequest) (domain.Order, bool, error) {
					return domain.Order{}, false, domain.ErrNotFound
				}
			},
			expectedStatus: http.StatusNotFound,
			expectedMsg:    "product not found",
		},
		{
			name:      "insufficient stock",
			productID: productID.String(),
			quantity:  2,
			setupMock: func() {
				proc.createOrder = func(context.Context, domain.OrderRequest) (domain.Order, bool, error) {
					return domain.Order{}, false, domain.ErrInsufficientStock
				}
			},
			expectedStatus: http.StatusConflict,
			expectedMsg:    "insufficient stock",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			b, err := json.Marshal(createOrderInput{ProductID: tt.productID, Quantity: tt.quantity})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			req := httptest.NewRequestWithContext(
				t.Context(), http.MethodPost, "/v1/orders", bytes.NewReader(b),
			)
			req.Header.Set("Content-Type", MediaTypeJSON)
			req.Header.Set("Authorization", bearer(t, userID))
			req.Header.Set(headerIdempotencyKey, uuid.NewV7().String())
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			if tt.expectedStatus == http.StatusCreated {
				got := decodeJSON[orderResponse](t, resp.Body)
				want := orderResponse{
					ID:        orderID,
					ProductID: productID,
					Quantity:  2,
					UnitPrice: moneyDTO{MinorAmount: 123, Currency: domain.CurrencyPLN},
					CreatedAt: createdAt,
				}
				if got != want {
					t.Errorf("got %+v, want %+v", got, want)
				}
				gotLocation := resp.Header().Get("Location")
				wantLocation := "/v1/orders/" + orderID.String()
				if gotLocation != wantLocation {
					t.Errorf("got Location %q, want %q", gotLocation, wantLocation)
				}
				gotReplayed := resp.Header().Get(headerIdempotencyReplayed)
				if gotReplayed != "" {
					t.Errorf("got %s %q on a new order, want none", headerIdempotencyReplayed, gotReplayed)
				}
				return
			}
			e := decodeJSON[messageResponse](t, resp.Body)
			if e.Message != tt.expectedMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
			}
		})
	}
}

func TestCreateOrder_Idempotency(t *testing.T) {
	id := uuid.NewV7()
	userID := uuid.NewV7()
	orderID := uuid.NewV7()
	idemKey := uuid.NewV7().String()

	send := func(t *testing.T, mux http.Handler, keys ...string) *httptest.ResponseRecorder {
		t.Helper()
		b, err := json.Marshal(createOrderInput{ProductID: id.String(), Quantity: 2})
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/orders", bytes.NewReader(b))
		req.Header.Set("Content-Type", MediaTypeJSON)
		req.Header.Set("Authorization", bearer(t, userID))
		for _, key := range keys {
			req.Header.Add(headerIdempotencyKey, key)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	t.Run("replay sets the replayed header", func(t *testing.T) {
		mux, proc := setupTest(t)
		proc.createOrder = func(_ context.Context, req domain.OrderRequest) (domain.Order, bool, error) {
			if req.IdempotencyKey != domain.IdempotencyKey(idemKey) {
				t.Errorf("got key %q, want %q", req.IdempotencyKey, idemKey)
			}
			o := domain.Order{
				ID:        domain.OrderID(orderID),
				UserID:    req.UserID,
				ProductID: req.ProductID,
				Quantity:  req.Quantity,
				UnitPrice: testMoney(),
			}
			return o, true, nil
		}
		rec := send(t, mux, idemKey)
		if rec.Code != http.StatusCreated {
			t.Fatalf("got %d, want %d: %s", rec.Code, http.StatusCreated, rec.Body)
		}
		if got := rec.Header().Get(headerIdempotencyReplayed); got != "true" {
			t.Errorf("got %s %q, want %q", headerIdempotencyReplayed, got, "true")
		}
	})

	t.Run("mismatch is 422", func(t *testing.T) {
		mux, proc := setupTest(t)
		proc.createOrder = func(context.Context, domain.OrderRequest) (domain.Order, bool, error) {
			return domain.Order{}, false, domain.ErrIdempotencyMismatch
		}
		rec := send(t, mux, idemKey)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want %d", rec.Code, http.StatusUnprocessableEntity)
		}
		if msg := decodeJSON[messageResponse](t, rec.Body); msg.Message != msgIdempotencyMismatch {
			t.Errorf("got msg %q, want %q", msg.Message, msgIdempotencyMismatch)
		}
	})

	overLong := strings.Repeat("k", domain.MaxIdempotencyKeyLen+1)
	rejected := []struct {
		name string
		keys []string
		want string
	}{
		{
			name: "missing key",
			keys: nil,
			want: msgIdempotencyRequired,
		},
		{
			name: "repeated key",
			keys: []string{idemKey, idemKey},
			want: msgIdempotencyRequired,
		},
		{
			name: "over-long key",
			keys: []string{overLong},
			want: "the idempotency key must be at most 255 bytes",
		},
	}
	for _, tt := range rejected {
		t.Run(tt.name+" is 400", func(t *testing.T) {
			mux, _ := setupTest(t)
			rec := send(t, mux, tt.keys...)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("got %d, want %d", rec.Code, http.StatusBadRequest)
			}
			if msg := decodeJSON[messageResponse](t, rec.Body); msg.Message != tt.want {
				t.Errorf("got msg %q, want %q", msg.Message, tt.want)
			}
		})
	}
}

func TestGetOrder(t *testing.T) {
	mux, proc := setupTest(t)

	userID := uuid.NewV7()
	orderID := uuid.NewV7()
	productID := uuid.NewV7()
	createdAt := time.Date(2026, time.December, 24, 18, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		id             string
		setupMock      func()
		expectedStatus int
		expectedMsg    string
	}{
		{
			name: "success",
			id:   orderID.String(),
			setupMock: func() {
				proc.findOrder = func(_ context.Context, gotUser domain.UserID, id domain.OrderID,
				) (domain.Order, error) {
					if gotUser != domain.UserID(userID) {
						t.Errorf("got user %v, want %v", gotUser, userID)
					}
					o := domain.Order{
						ID:        id,
						UserID:    gotUser,
						ProductID: domain.ProductID(productID),
						Quantity:  2,
						UnitPrice: testMoney(),
						CreatedAt: createdAt,
					}
					return o, nil
				}
			},
			expectedStatus: http.StatusOK,
		},
		{
			name: "foreign or missing order",
			id:   orderID.String(),
			setupMock: func() {
				proc.findOrder = func(_ context.Context, _ domain.UserID, _ domain.OrderID) (domain.Order, error) {
					return domain.Order{}, domain.ErrNotFound
				}
			},
			expectedStatus: http.StatusNotFound,
			expectedMsg:    "order not found",
		},
		{
			name:           "invalid uuid",
			id:             "nope",
			setupMock:      func() {},
			expectedStatus: http.StatusBadRequest,
			expectedMsg:    "invalid uuid",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.setupMock()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/orders/"+tt.id, nil)
			req.Header.Set("Authorization", bearer(t, userID))
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != tt.expectedStatus {
				t.Errorf("got status %d, want %d", resp.Code, tt.expectedStatus)
			}

			if tt.expectedStatus == http.StatusOK {
				got := decodeJSON[orderResponse](t, resp.Body)
				want := orderResponse{
					ID:        orderID,
					ProductID: productID,
					Quantity:  2,
					UnitPrice: moneyDTO{MinorAmount: 123, Currency: domain.CurrencyPLN},
					CreatedAt: createdAt,
				}
				if got != want {
					t.Errorf("got %+v, want %+v", got, want)
				}
				return
			}
			e := decodeJSON[messageResponse](t, resp.Body)
			if e.Message != tt.expectedMsg {
				t.Errorf("got msg %q, want %q", e.Message, tt.expectedMsg)
			}
		})
	}
}

func TestListOrders(t *testing.T) {
	mux, proc := setupTest(t)

	userID := uuid.NewV7()
	cursorID := uuid.NewV7()
	lastID := uuid.NewV7()

	proc.findOrders = func(_ context.Context, gotUser domain.UserID, cursor domain.Cursor, limit int,
	) (domain.OrderPage, error) {
		if gotUser != domain.UserID(userID) {
			t.Errorf("got user %v, want %v", gotUser, userID)
		}
		id, ok := cursor.After()
		if limit != 10 || !ok || id != cursorID {
			t.Errorf("got limit %d cursor %v, want 10 %s", limit, cursor, cursorID)
		}
		return domain.OrderPage{
			Items: []domain.Order{
				{
					ID:        domain.OrderID(lastID),
					UserID:    gotUser,
					ProductID: domain.ProductID(uuid.NewV7()),
					Quantity:  1,
					UnitPrice: testMoney(),
				},
			},
			HasMore: true,
		}, nil
	}

	url := "/v1/orders?limit=10&cursor=" + cursorID.String()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	req.Header.Set("Authorization", bearer(t, userID))
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Fatalf("got status %d, want %d", resp.Code, http.StatusOK)
	}
	page := decodeJSON[ordersPage](t, resp.Body)
	if len(page.Items) != 1 || page.Items[0].ID != lastID {
		t.Errorf("got items %+v, want single order %v", page.Items, lastID)
	}
	if page.NextCursor != lastID.String() {
		t.Errorf("got nextCursor %q, want %q", page.NextCursor, lastID.String())
	}
}

func TestListOrders_Empty(t *testing.T) {
	mux, proc := setupTest(t)
	proc.findOrders = func(context.Context, domain.UserID, domain.Cursor, int) (domain.OrderPage, error) {
		return domain.OrderPage{}, nil
	}

	req := newAuthorizedRequest(t, http.MethodGet, "/v1/orders", nil)
	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)

	if resp.Code != http.StatusOK {
		t.Errorf("got status %d, want %d", resp.Code, http.StatusOK)
	}
	got := resp.Body.String()
	want := `{"items":[]}`
	if got != want {
		t.Errorf("got body %s, want %s", got, want)
	}
}

func TestListOrders_InvalidQuery(t *testing.T) {
	mux, _ := setupTest(t)

	for _, query := range []string{"limit=abc", "cursor=xyz"} {
		t.Run(query, func(t *testing.T) {
			req := newAuthorizedRequest(t, http.MethodGet, "/v1/orders?"+query, nil)
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, req)

			if resp.Code != http.StatusBadRequest {
				t.Errorf("got status %d, want %d", resp.Code, http.StatusBadRequest)
			}
		})
	}
}

// validAPIRequests returns one valid request to every endpoint.
func validAPIRequests() []operation {
	const (
		id          = "0190a5a4-0000-7000-8000-000000000000"
		productBody = `{"name":"a long enough name","price":{"minorAmount":100,"currency":"PLN"}}`
		restockBody = `{"quantity":1000000}`
		orderBody   = `{"productId":"` + id + `","quantity":1}`
	)
	return []operation{
		{method: http.MethodGet, path: "/v1/products"},
		{method: http.MethodPost, path: "/v1/products", body: productBody},
		{method: http.MethodGet, path: "/v1/products/" + id},
		{method: http.MethodPut, path: "/v1/products/" + id, body: productBody},
		{method: http.MethodDelete, path: "/v1/products/" + id},
		{method: http.MethodPost, path: "/v1/products/" + id + "/restock", body: restockBody},
		{method: http.MethodGet, path: "/v1/orders"},
		{method: http.MethodPost, path: "/v1/orders", body: orderBody},
		{method: http.MethodGet, path: "/v1/orders/" + id},
	}
}

// newAuthorizedRequest returns an admin request with every header any endpoint asks for.
func newAuthorizedRequest(t *testing.T, method, url string, body io.Reader) *http.Request {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, url, body)
	req.Header.Set("Content-Type", MediaTypeJSON)
	req.Header.Set("Authorization", bearer(t, uuid.NewV7(), auth.RoleAdmin))
	req.Header.Set(headerIdempotencyKey, uuid.NewV7().String())
	return req
}

// testRestock returns a valid restock request.
func testRestock() domain.RestockRequest {
	return domain.RestockRequest{
		UserID:         domain.UserID(uuid.NewV7()),
		ProductID:      domain.ProductID(uuid.NewV7()),
		Quantity:       5,
		IdempotencyKey: "key",
	}
}

// postRestock sends the restock as its admin, an empty key leaves the Idempotency-Key header out.
func postRestock(t *testing.T, mux http.Handler, r domain.RestockRequest) *httptest.ResponseRecorder {
	t.Helper()
	url := "/v1/products/" + r.ProductID.String() + "/restock"
	body := fmt.Sprintf(`{"quantity":%d}`, r.Quantity)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", MediaTypeJSON)
	req.Header.Set("Authorization", bearer(t, uuid.UUID(r.UserID), auth.RoleAdmin))
	if r.IdempotencyKey != "" {
		req.Header.Set(headerIdempotencyKey, string(r.IdempotencyKey))
	}

	resp := httptest.NewRecorder()
	mux.ServeHTTP(resp, req)
	return resp
}

func newToken(t *testing.T, sub uuid.UUID, exp time.Time, roles ...string) string {
	t.Helper()
	token, err := auth.NewToken(testJWTSecret, sub, exp, roles...)
	if err != nil {
		t.Fatalf("new token: %v", err)
	}
	return token
}

func bearer(t *testing.T, sub uuid.UUID, roles ...string) string {
	t.Helper()
	return "Bearer " + newToken(t, sub, time.Now().Add(time.Hour), roles...)
}

func testMoney() domain.Money {
	return domain.Money{MinorAmount: 123, Currency: domain.CurrencyPLN}
}

func testMoneyInput(amount int64) moneyInput {
	return moneyInput{MinorAmount: amount, Currency: domain.CurrencyPLN}
}

func testMoneyJSON(amount int64) map[string]any {
	return map[string]any{"minorAmount": amount, "currency": string(domain.CurrencyPLN)}
}

func decodeJSON[T any](t *testing.T, r io.Reader) T {
	t.Helper()
	var v T
	if err := json.UnmarshalRead(r, &v); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return v
}
