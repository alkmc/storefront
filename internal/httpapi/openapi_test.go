package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/alkmc/storefront/internal/auth"
	"github.com/alkmc/storefront/internal/domain"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers"
)

// TestSpec_OperationsAreListed keeps validAPIRequests complete, so tests ranging over it cover the whole API.
func TestSpec_OperationsAreListed(t *testing.T) {
	got := len(validAPIRequests())
	want := len(specRoutes(loadSpec(t)))
	if got != want {
		t.Errorf("validAPIRequests lists %d operations, the spec has %d", got, want)
	}
}

func TestSpec_SecurityMatchesMux(t *testing.T) {
	mux, proc := setupTest(t)
	proc.failWith(errors.New("no token needed"))

	for pattern, route := range specRoutes(loadSpec(t)) {
		roles, secured := bearerRoles(route.Operation)
		adminOnly := slices.Contains(roles, auth.RoleAdmin)

		req := httptest.NewRequestWithContext(t.Context(), route.Method, route.Path, nil)
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		rejected := resp.Code == http.StatusUnauthorized
		if rejected != secured {
			t.Errorf("%s: spec asks for a token: %t, handler: %t", pattern, secured, rejected)
		}

		req.Header.Set("Authorization", bearer(t, uuid.NewV7()))
		resp = httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		forbidden := resp.Code == http.StatusForbidden
		if forbidden != adminOnly {
			t.Errorf("%s: spec asks for the admin role: %t, handler: %t", pattern, adminOnly, forbidden)
		}
	}
}

// bearerRoles reports whether op needs a token and which roles it must carry.
func bearerRoles(op *openapi3.Operation) (roles []string, ok bool) {
	if op.Security == nil {
		return nil, false
	}
	for _, requirement := range *op.Security {
		if roles, ok = requirement["bearer"]; ok {
			return roles, true
		}
	}
	return nil, false
}

func TestSpec_CrossOriginMatchesMiddleware(t *testing.T) {
	mw, err := NewMiddleware(MiddlewareCfg{RequestTimeout: time.Second})
	if err != nil {
		t.Fatalf("NewMiddleware: %v", err)
	}
	h := mw(okHandler())

	for pattern, route := range specRoutes(loadSpec(t)) {
		req := httptest.NewRequestWithContext(t.Context(), route.Method, route.Path, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)

		documented := route.Operation.Responses.Value("403") != nil
		rejected := resp.Code == http.StatusForbidden
		if rejected != documented {
			t.Errorf("%s: spec has 403: %t, middleware rejects it: %t", pattern, documented, rejected)
		}
	}
}

// TestSpec_BodiesMatchHandler makes the processor fail, so a 500 means the handler let the body through.
func TestSpec_BodiesMatchHandler(t *testing.T) {
	doc := loadSpec(t)
	mux, proc := setupTest(t)
	proc.failWith(errors.New("body accepted"))

	longestName := strings.Repeat("ż", domain.MaxProductNameLen)
	tooLongName := longestName + "ż"
	tests := []struct {
		method string
		path   string
		bodies []string
	}{
		{
			method: http.MethodPost,
			path:   "/v1/products",
			bodies: []string{
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"` + longestName + `","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"` + tooLongName + `","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"},"stock":0}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"},"stock":-1}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"},"stock":1000000000}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"},"stock":1000000001}`,
				`{"name":"a"}`,
				`{"name":"a","price":{"currency":"PLN"}}`,
				`{"name":"a","price":{"minorAmount":0,"currency":"PLN"}}`,
				`{"name":"a","price":{"minorAmount":1}}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"XXX"}}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN","tax":1}}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"},"sku":"b"}`,
			},
		},
		{
			method: http.MethodPut,
			path:   "/v1/products/{id}",
			bodies: []string{
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"` + longestName + `","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"` + tooLongName + `","price":{"minorAmount":1,"currency":"PLN"}}`,
				`{"name":"a"}`,
				`{"name":"a","price":{"minorAmount":0,"currency":"PLN"}}`,
				`{"name":"a","price":{"minorAmount":1,"currency":"PLN"},"stock":1}`,
			},
		},
		{
			method: http.MethodPost,
			path:   "/v1/products/{id}/restock",
			bodies: []string{
				`{"quantity":1}`,
				`{}`,
				`{"quantity":0}`,
				`{"quantity":1000000}`,
				`{"quantity":1000001}`,
				`{"quantity":1,"stock":1}`,
			},
		},
		{
			method: http.MethodPost,
			path:   "/v1/orders",
			bodies: []string{
				`{"productId":"0190a5a4-0000-7000-8000-000000000000","quantity":1}`,
				`{"quantity":1}`,
				`{"productId":"nope","quantity":1}`,
				`{"productId":"0190a5a4-0000-7000-8000-000000000000"}`,
				`{"productId":"0190a5a4-0000-7000-8000-000000000000","quantity":0}`,
				`{"productId":"0190a5a4-0000-7000-8000-000000000000","quantity":10000}`,
				`{"productId":"0190a5a4-0000-7000-8000-000000000000","quantity":10001}`,
				`{"productId":"0190a5a4-0000-7000-8000-000000000000","quantity":1,"note":"a"}`,
			},
		},
	}

	for _, tt := range tests {
		operation := doc.Paths.Value(tt.path).GetOperation(tt.method)
		schema := operation.RequestBody.Value.Content[MediaTypeJSON].Schema
		url := strings.ReplaceAll(tt.path, "{id}", uuid.NewV7().String())
		for _, body := range tt.bodies {
			resp := httptest.NewRecorder()
			mux.ServeHTTP(resp, newAuthorizedRequest(t, tt.method, url, strings.NewReader(body)))

			value := decodeJSON[any](t, strings.NewReader(body))
			got := accepts(schema, value)
			want := resp.Code == http.StatusInternalServerError
			if got != want {
				t.Errorf("%s %s %s: spec accepts it: %t, handler: %t", tt.method, tt.path, body, got, want)
			}
		}
	}
}

func TestSpec_IdempotencyKeyMatchesHandler(t *testing.T) {
	doc := loadSpec(t)
	shared := doc.Components.Parameters["IdempotencyKey"]
	if shared == nil || !shared.Value.Required {
		t.Fatalf("%s must be a shared, required parameter", headerIdempotencyKey)
	}
	key := shared.Value
	for _, path := range []string{"/v1/orders", "/v1/products/{id}/restock"} {
		params := doc.Paths.Value(path).Post.Parameters
		if params.GetByInAndName(openapi3.ParameterInHeader, headerIdempotencyKey) != key {
			t.Errorf("%s: must take the shared %s parameter", path, headerIdempotencyKey)
		}
	}

	longest := strings.Repeat("k", domain.MaxIdempotencyKeyLen)
	values := []string{"", "k", " ", "~", longest, longest + "k", "a\tb", "zażółć", "\xff\xfe"}
	for _, value := range values {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/orders", nil)
		req.Header.Set(headerIdempotencyKey, value)
		_, err := idempotencyFromHeader(req)
		got := accepts(key.Schema, value)
		want := err == nil
		if got != want {
			t.Errorf("key %q: spec accepts it: %t, handler: %t", value, got, want)
		}
	}
}

func TestSpec_CurrenciesMatchDomain(t *testing.T) {
	documented := loadSpec(t).Components.Schemas["Currency"].Value.Enum
	for _, code := range currencyCodes() {
		got := slices.Contains(documented, any(code))
		want := domain.Currency(code).Valid()
		if got != want {
			t.Errorf("currency %s: spec has it: %t, domain: %t", code, got, want)
		}
	}
}

// currencyCodes returns every three-letter code, so a currency missing from the spec can't go unnoticed.
func currencyCodes() []string {
	const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	codes := make([]string, 0, len(letters)*len(letters)*len(letters))
	for _, a := range letters {
		for _, b := range letters {
			for _, c := range letters {
				codes = append(codes, string([]rune{a, b, c}))
			}
		}
	}
	return codes
}

// loadSpec reads the OpenAPI description and rejects an invalid one.
func loadSpec(t *testing.T) *openapi3.T {
	t.Helper()
	doc, err := openapi3.NewLoader().LoadFromFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatalf("load spec: %v", err)
	}
	if err := doc.Validate(t.Context()); err != nil {
		t.Fatalf("invalid spec: %v", err)
	}
	return doc
}

// closeObjects rejects undocumented fields, so a new one can't slip into a response unnoticed.
func closeObjects(doc *openapi3.T) {
	for _, s := range doc.Components.Schemas {
		if s.Value.Type.Is(openapi3.TypeObject) {
			s.Value.AdditionalProperties.Has = new(false)
		}
	}
}

// accepts reports whether a decoded JSON value satisfies the schema.
func accepts(schema *openapi3.SchemaRef, value any) bool {
	return schema.Value.VisitJSON(value, schemaOptions()...) == nil
}

// withSpec fails the test when an exchange with next strays from the OpenAPI description.
func withSpec(t *testing.T, next http.Handler) http.Handler {
	t.Helper()
	doc := loadSpec(t)
	closeObjects(doc)
	routes := specRoutes(doc)
	mux := specMux(routes)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body bytes.Buffer
		sent := r.Clone(r.Context())
		sent.Body = io.NopCloser(&body)
		r.Body = io.NopCloser(io.TeeReader(r.Body, &body))
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)

		mux.ServeHTTP(httptest.NewRecorder(), sent)
		if err := checkSpec(routes[sent.Pattern], sent, rec); err != nil {
			t.Errorf("%s %s answered %d: %v", r.Method, r.URL.Path, rec.Code, err)
		}
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})
}

// checkSpec compares an exchange with the spec, which must also reject a bad path or query.
func checkSpec(route *routers.Route, req *http.Request, resp *httptest.ResponseRecorder) error {
	if route == nil {
		if resp.Code == http.StatusNotFound || resp.Code == http.StatusMethodNotAllowed {
			return nil
		}
		return errors.New("undocumented endpoint")
	}
	if resp.Code == statusClientClosedRequest {
		return nil
	}

	opts := validatorOptions()
	in := new(openapi3filter.RequestValidationInput{
		Request:    req,
		PathParams: map[string]string{"id": req.PathValue("id")},
		Route:      route,
		Options:    opts,
	})
	out := new(openapi3filter.ResponseValidationInput{
		RequestValidationInput: in,
		Status:                 resp.Code,
		Header:                 resp.Header(),
		Options:                opts,
	})
	out.SetBodyBytes(resp.Body.Bytes())
	if err := openapi3filter.ValidateResponse(req.Context(), out); err != nil {
		return fmt.Errorf("response: %w", err)
	}
	err := openapi3filter.ValidateRequest(req.Context(), in)
	if err != nil && resp.Code < http.StatusMultipleChoices {
		return fmt.Errorf("request: %w", err)
	}
	if err == nil && resp.Code == http.StatusBadRequest && route.Operation.RequestBody == nil {
		return errors.New("the spec accepts a request the handler finds malformed")
	}
	return nil
}

// specRoutes returns the documented operations by their ServeMux pattern.
func specRoutes(doc *openapi3.T) map[string]*routers.Route {
	routes := make(map[string]*routers.Route)
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			routes[method+" "+path] = new(routers.Route{
				Spec:      doc,
				Path:      path,
				PathItem:  item,
				Method:    method,
				Operation: op,
			})
		}
	}
	return routes
}

// specMux matches requests to the documented operations, leaving the pattern on the request.
func specMux(routes map[string]*routers.Route) http.Handler {
	mux := http.NewServeMux()
	for pattern := range routes {
		mux.Handle(pattern, okHandler())
	}
	return mux
}

func validatorOptions() *openapi3filter.Options {
	return new(openapi3filter.Options{
		IncludeResponseStatus:   true,
		AuthenticationFunc:      openapi3filter.NoopAuthenticationFunc,
		SchemaValidationOptions: schemaOptions(),
	})
}

// schemaOptions turns on the 3.2 schema rules and the uuid format, which the library ignores by default.
func schemaOptions() []openapi3.SchemaValidationOption {
	uuidFormat := openapi3.NewCallbackValidator(func(s string) error {
		_, err := uuid.Parse(s)
		return err
	})
	return []openapi3.SchemaValidationOption{
		openapi3.EnableJSONSchema2020(),
		openapi3.WithStringFormatValidator("uuid", uuidFormat),
	}
}
