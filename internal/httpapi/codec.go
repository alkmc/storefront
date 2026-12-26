package httpapi

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
)

const (
	MediaTypeJSON = "application/json"

	msgEncodeFailed     = "error encoding data"
	msgBodyTooLarge     = "request body too large"
	msgEmptyBody        = "request body must not be empty"
	msgMalformedJSON    = "request body contains malformed JSON"
	msgBodyTimeout      = "request body read timed out"
	msgInvalidBody      = "invalid request body"
	msgInternalError    = "internal server error"
	msgUnavailable      = "service temporarily unavailable"
	msgTimedOut         = "request timed out"
	msgCanceled         = "request canceled"
	msgUnknownRoute     = "unknown route"
	msgMethodNotAllowed = "method not allowed"
	msgInvalidQuantity  = "quantity must be between 1 and 10000"

	// statusClientClosedRequest is the nginx convention for a client disconnect, absent from net/http.
	statusClientClosedRequest = 499

	headerIdempotencyKey      = "Idempotency-Key"
	headerIdempotencyReplayed = "Idempotency-Replayed"
	msgIdempotencyMismatch    = "idempotency key reused with different payload"
	msgIdempotencyRequired    = "exactly one Idempotency-Key header is required"
)

var (
	// errBodyTimeout marks a body read cut off by ReadTimeout.
	errBodyTimeout = errors.New("request body read timed out")
	// errBodyAborted marks a body the client broke off.
	errBodyAborted = errors.New("request body aborted")
)

type messageResponse struct {
	Message string `json:"message"`
}

// respond replies with the payload and HTTP code.
func respond(w http.ResponseWriter, httpCode int, payload any) {
	body, err := json.Marshal(payload)
	if err != nil {
		slog.Default().Error("encode response failed", slog.Any("error", err))
		respondError(w, http.StatusInternalServerError, msgEncodeFailed)
		return
	}
	w.Header().Set("Content-Type", MediaTypeJSON)
	w.WriteHeader(httpCode)
	_, _ = w.Write(body)
}

// respondError replies with an error message and HTTP code.
func respondError(w http.ResponseWriter, code int, msg string) {
	respond(w, code, messageResponse{Message: msg})
}

// decodeBody reads the whole body before decoding it, so a failed read can't pass for malformed JSON.
func decodeBody(body io.Reader, v any) error {
	raw, err := io.ReadAll(body)
	if err != nil {
		return tagReadError(err)
	}
	return json.Unmarshal(raw, v, json.RejectUnknownMembers(true))
}

// tagReadError marks a failed body read as timed out or aborted, leaving size errors untagged.
func tagReadError(err error) error {
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return err
	}
	if netErr, ok := errors.AsType[net.Error](err); ok && netErr.Timeout() {
		return fmt.Errorf("%w: %w", errBodyTimeout, err)
	}
	return fmt.Errorf("%w: %w", errBodyAborted, err)
}

// mapDecodeError returns the client-facing message and HTTP status for a decoder error.
func mapDecodeError(err error) (msg string, status int) {
	if mbe, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return fmt.Sprintf("%s: max %d bytes", msgBodyTooLarge, mbe.Limit), http.StatusRequestEntityTooLarge
	}
	switch {
	case errors.Is(err, errBodyTimeout):
		return msgBodyTimeout, http.StatusRequestTimeout
	case errors.Is(err, errBodyAborted):
		return msgCanceled, statusClientClosedRequest
	}
	return describeDecodeError(err), http.StatusBadRequest
}

// describeDecodeError describes a decoder error in terms the client can act on.
func describeDecodeError(err error) string {
	if _, ok := errors.AsType[*jsontext.SyntacticError](err); ok {
		return msgMalformedJSON
	}
	if se, ok := errors.AsType[*json.SemanticError](err); ok {
		switch field := se.JSONPointer.LastToken(); {
		case errors.Is(se.Err, json.ErrUnknownName):
			return fmt.Sprintf("unknown field %q", field)
		case field != "":
			return fmt.Sprintf("invalid value for the %q field", field)
		}
	}
	return msgInvalidBody
}
