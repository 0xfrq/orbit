// Package httpx contains transport helpers shared by every Orbit HTTP handler:
// JSON envelopes, error mapping, bounded body decoding and pagination cursors.
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/orbit-platform/orbit/internal/platform/apperr"
	"github.com/orbit-platform/orbit/internal/platform/observability"
)

// ErrorBody is the machine-readable error envelope returned by every endpoint.
type ErrorBody struct {
	Code      string            `json:"code"`
	Message   string            `json:"message"`
	RequestID string            `json:"request_id"`
	Details   map[string]string `json:"details,omitempty"`
}

// ErrorResponse wraps ErrorBody under "error".
type ErrorResponse struct {
	Error ErrorBody `json:"error"`
}

// JSON writes a JSON response with the given status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	if v == nil || status == http.StatusNoContent {
		return
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(true)
	_ = enc.Encode(v)
}

// Error writes a classified error using the standard envelope. Internal errors
// are logged with their cause and never expose it to the client.
func Error(w http.ResponseWriter, r *http.Request, err error) {
	reqID := observability.RequestID(r.Context())
	var appErr *apperr.Error
	if !errors.As(err, &appErr) {
		slog.ErrorContext(r.Context(), "unhandled request error", "error", err, "request_id", reqID, "path", r.URL.Path)
		appErr = apperr.Internal(err)
	}
	status := http.StatusInternalServerError
	switch appErr.Kind {
	case apperr.KindNotFound:
		status = http.StatusNotFound
	case apperr.KindConflict:
		status = http.StatusConflict
	case apperr.KindValidation:
		status = http.StatusUnprocessableEntity
	case apperr.KindForbidden:
		status = http.StatusForbidden
	case apperr.KindUnauthorized:
		status = http.StatusUnauthorized
	case apperr.KindTooMany:
		status = http.StatusTooManyRequests
	case apperr.KindUnavailable:
		status = http.StatusServiceUnavailable
	case apperr.KindInternal:
		if appErr.Err != nil {
			slog.ErrorContext(r.Context(), "internal error", "code", appErr.Code, "error", appErr.Err, "request_id", reqID, "path", r.URL.Path)
		}
	}
	JSON(w, status, ErrorResponse{Error: ErrorBody{
		Code:      appErr.Code,
		Message:   appErr.Message,
		RequestID: reqID,
		Details:   appErr.Fields,
	}})
}

// DecodeJSON strictly decodes a single JSON object from the request body.
// Unknown fields and trailing data are rejected. The body must already be
// bounded by MaxBytes middleware.
func DecodeJSON(r *http.Request, dst any) error {
	if r.Body == nil {
		return apperr.Validation(map[string]string{"body": "request body is required"})
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return &apperr.Error{Kind: apperr.KindValidation, Code: "PAYLOAD_TOO_LARGE", Message: "request body is too large"}
		}
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		switch {
		case errors.As(err, &syntaxErr):
			return apperr.Validation(map[string]string{"body": "malformed JSON"})
		case errors.As(err, &typeErr):
			return apperr.Validation(map[string]string{typeErr.Field: "has an invalid type"})
		case errors.Is(err, io.EOF):
			return apperr.Validation(map[string]string{"body": "request body must not be empty"})
		default:
			return apperr.Validation(map[string]string{"body": "request body is not valid for this endpoint"})
		}
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return apperr.Validation(map[string]string{"body": "request body must contain a single JSON object"})
	}
	return nil
}
