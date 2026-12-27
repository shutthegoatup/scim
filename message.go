package scim

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
)

func readJSON(r *http.Request) (any, error) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		t, _, err := mime.ParseMediaType(ct)
		if err != nil || t != "application/json" && t != "application/scim+json" {
			return nil, &Error{
				Status: http.StatusUnsupportedMediaType,
				Detail: "The Content-Type must be application/scim+json or application/json",
			}
		}
	}
	b, err := io.ReadAll(r.Body)
	if e, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return nil, &Error{
			Status: http.StatusRequestEntityTooLarge,
			Detail: fmt.Sprintf("The request is larger than %d bytes", e.Limit),
		}
	}
	if err != nil {
		return nil, badRequest(TypeInvalidSyntax, "The request could not be read")
	}
	v, err := decodeJSON(b)
	if err != nil {
		return nil, badRequest(TypeInvalidSyntax, "The request is not valid JSON: %v", err)
	}
	return v, nil
}

// writeJSON writes a response, with headers given as names and values. It fails, before it
// has written anything, if v has what JSON cannot, such as a string that is not UTF-8.
func writeJSON(w http.ResponseWriter, status int, v any, header ...string) error {
	b, err := json.Marshal(v, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("encoding the response: %w", err)
	}
	for i := 0; i+1 < len(header); i += 2 {
		if header[i+1] != "" {
			w.Header().Set(header[i], header[i+1])
		}
	}
	write(w, status, b)
	return nil
}

func write(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Cache-Control", "no-store")
	if body != nil {
		w.Header().Set("Content-Type", "application/scim+json")
	}
	w.WriteHeader(status)
	// The client may have gone.
	_, _ = w.Write(body) //nolint:gosec // JSON, and sent as such.
}

func listResponse(resources []any, total, startIndex int) map[string]any {
	return map[string]any{
		"schemas":      []any{"urn:ietf:params:scim:api:messages:2.0:ListResponse"},
		"totalResults": total,
		"startIndex":   startIndex,
		"itemsPerPage": len(resources),
		"Resources":    resources,
	}
}

// memberOr returns a member of a search request, or def if it is not there.
func memberOr[T any](m map[string]any, name string, def T) (T, error) {
	v, _ := member(m, name)
	if v == nil {
		return def, nil
	}
	t, ok := v.(T)
	if !ok {
		return def, badRequest(TypeInvalidValue, "%s is not of the right type", name)
	}
	return t, nil
}

// member returns a member of a message, whose name is matched without regard to case.
func member(m map[string]any, name string) (value any, ok bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	found := ""
	for k := range m {
		if strings.EqualFold(k, name) && (!ok || k < found) {
			found, ok = k, true
		}
	}
	return m[found], ok
}
