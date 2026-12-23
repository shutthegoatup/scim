package scim

import (
	"errors"
	"fmt"
	"net/http"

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
