package scim

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/shutthegoatup/scim/filter"
)

// ErrorType is the scimType of an error, a keyword from RFC 7644 §3.12.
type ErrorType string

// The error types.
const (
	TypeInvalidFilter ErrorType = "invalidFilter"
	TypeTooMany       ErrorType = "tooMany"
	TypeUniqueness    ErrorType = "uniqueness"
	TypeMutability    ErrorType = "mutability"
	TypeInvalidSyntax ErrorType = "invalidSyntax"
	TypeInvalidPath   ErrorType = "invalidPath"
	TypeNoTarget      ErrorType = "noTarget"
	TypeInvalidValue  ErrorType = "invalidValue"
	TypeInvalidVers   ErrorType = "invalidVers"
	TypeSensitive     ErrorType = "sensitive"
)

// Error is an error that the client is told about. A [Store] returns one, wrapped or not, to
// choose the response; any other error is logged and answered as a 500 that says nothing of
// the cause.
type Error struct {
	// Status is the HTTP status, 400 or above.
	Status int
	// Type is the scimType, empty for none.
	Type ErrorType
	// Detail explains the error to a person.
	Detail string
}

func (e *Error) Error() string {
	s := fmt.Sprintf("scim: %d", e.Status)
	if e.Type != "" {
		s += " " + string(e.Type)
	}
	if e.Detail != "" {
		s += ": " + e.Detail
	}
	return s
}

// NotFound returns the error for a resource that does not exist.
func NotFound(id string) *Error {
	return &Error{Status: http.StatusNotFound, Detail: fmt.Sprintf("Resource %s not found", id)}
}

// NotUnique returns the error for a value that another resource already has, such as
// NotUnique("userName").
func NotUnique(attribute string) *Error {
	return &Error{Status: http.StatusConflict, Type: TypeUniqueness, Detail: attribute + " is already in use"}
}

func badRequest(t ErrorType, format string, args ...any) *Error {
	return &Error{Status: http.StatusBadRequest, Type: t, Detail: fmt.Sprintf(format, args...)}
}

func notImplemented(detail string) *Error {
	return &Error{Status: http.StatusNotImplemented, Detail: detail}
}

// syntaxError is the answer to an input that the filter package could not parse.
func syntaxError(t ErrorType, what string, err error) error {
	if e, ok := errors.AsType[*filter.SyntaxError](err); ok {
		return badRequest(t, "Malformed %s: %v", what, e)
	}
	return err
}

func clientError(ctx context.Context, logger *slog.Logger, err error) *Error {
	if e, ok := errors.AsType[*Error](err); ok && e != nil && e.Status >= 400 && e.Status < 600 {
		return e
	}
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		// Nobody is there to read this.
		return &Error{Status: http.StatusServiceUnavailable, Detail: "The request was cancelled"}
	}
	logger.ErrorContext(ctx, "scim: request failed", "error", err)
	return &Error{Status: http.StatusInternalServerError, Detail: "Internal error"}
}

// WriteError answers a request with an error as the handler does, for the host's middleware to
// refuse requests with. An error that is not an [*Error] is logged to slog.Default() and
// answered as a 500 that says nothing of it. Set headers such as WWW-Authenticate first.
func WriteError(w http.ResponseWriter, err error) {
	writeError(w, clientError(context.Background(), slog.Default(), err))
}

func writeError(w http.ResponseWriter, e *Error) {
	// The detail may quote what is not UTF-8. Nothing else could fail.
	b, _ := json.Marshal(e.message(), json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	write(w, e.Status, b)
}

func (e *Error) message() map[string]any {
	m := map[string]any{
		"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:Error"},
		"status":  strconv.Itoa(e.Status),
	}
	if e.Type != "" {
		m["scimType"] = e.Type
	}
	if e.Detail != "" {
		m["detail"] = e.Detail
	}
	return m
}
