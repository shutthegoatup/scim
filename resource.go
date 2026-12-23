package scim

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
)

// Resource is a resource such as a user: a JSON object whose keys are attributes, as the
// schemas spell them, with an extension's attributes in an object under its URN.
//
// The handler gives a [Store] resources whose values are string, bool, int64, float64,
// []any and map[string]any, without nil or empty objects and lists. DateTime and Binary
// values are the strings the client sent. A store may return other types too: they are
// converted as encoding/json does.
//
// Hosts that prefer structs, such as [User] and [Group], convert with [Resource.Decode] and
// [NewResource].
type Resource map[string]any

// NewResource converts a struct or other value that encodes to a JSON object.
func NewResource(v any) (Resource, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("scim: encoding %T: %w", v, err)
	}
	x, err := decodeJSON(b)
	if err != nil {
		return nil, fmt.Errorf("scim: encoding %T: %w", v, err)
	}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("scim: %T is not encoded as an object", v)
	}
	return m, nil
}

// Decode stores the resource in v, a pointer to a struct such as [User]. Attributes that v
// has no field for are left out.
func (r Resource) Decode(v any) error { return decode(r, v) }

func decode(from, to any) error {
	b, err := json.Marshal(from)
	if err == nil {
		err = json.Unmarshal(b, to)
	}
	if err != nil {
		return fmt.Errorf("scim: decoding into %T: %w", to, err)
	}
	return nil
}

// ID returns the resource's id, or "" if it has none.
func (r Resource) ID() string {
	id, _ := r["id"].(string)
	return id
}

// Equal reports whether two resources have the same attributes with the same values. An
// attribute that is nil or an empty list or object is the same as one that is not there.
func (r Resource) Equal(other Resource) bool {
	a, errA := normalize(r)
	b, errB := normalize(other)
	return errA == nil && errB == nil && reflect.DeepEqual(a, b)
}

// version returns meta.version of a normalized resource.
func (r Resource) version() string {
	meta, _ := r["meta"].(map[string]any)
	v, _ := meta["version"].(string)
	return v
}

// metaVersion returns meta.version of a resource as a store returned it.
func (r Resource) metaVersion() string {
	meta, err := normalize(Resource{"meta": r["meta"]})
	if err != nil {
		return ""
	}
	return meta.version()
}

// decodeJSON decodes to the types a Resource holds, refusing duplicate names and invalid
// UTF-8.
func decodeJSON(b []byte) (any, error) {
	var v any
	err := json.Unmarshal(b, &v, json.WithUnmarshalers(json.UnmarshalFromFunc(
		func(dec *jsontext.Decoder, v *any) error {
			if dec.PeekKind() != jsontext.KindNumber {
				return errors.ErrUnsupported
			}
			n, err := dec.ReadValue()
			if err != nil {
				return err
			}
			*v, err = parseNumber(string(n))
			return err
		})))
	return v, err
}

func parseNumber(s string) (any, error) {
	if i, err := strconv.ParseInt(s, 10, 64); err == nil {
		return i, nil
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return nil, fmt.Errorf("the number %s is out of range", s)
	}
	return f, nil
}

// normalize returns r with only the types and values that Resource documents. What it returns
// may share objects and lists with r.
func normalize(r Resource) (Resource, error) {
	v, err := normalizeValue(map[string]any(r))
	if err != nil {
		return nil, fmt.Errorf("scim: resource %q: %w", r.ID(), err)
	}
	if m, ok := v.(map[string]any); ok {
		return m, nil
	}
	return Resource{}, nil
}

// isNormal reports whether normalizeValue would return v as it is. Most stores return most of
// a resource so, and a group's members are many to copy.
func isNormal(v any) bool {
	switch v := v.(type) {
	case string, bool, int64, float64:
		return true
	case map[string]any:
		for _, e := range v {
			if !isNormal(e) {
				return false
			}
		}
		return len(v) > 0
	case []any:
		return len(v) > 0 && !slices.ContainsFunc(v, func(e any) bool { return !isNormal(e) })
	}
	return false
}

// normalizeValue returns nil for nil and for an empty object or list.
func normalizeValue(v any) (any, error) {
	if v == nil || isNormal(v) {
		return v, nil
	}
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			n, err := normalizeValue(e)
			if err != nil {
				return nil, err
			}
			if n != nil {
				out[k] = n
			}
		}
		if len(out) == 0 {
			return nil, nil
		}
		return out, nil
	case []any:
		out := make([]any, 0, len(v))
		for _, e := range v {
			n, err := normalizeValue(e)
			if err != nil {
				return nil, err
			}
			if n != nil {
				out = append(out, n)
			}
		}
		if len(out) == 0 {
			return nil, nil
		}
		return out, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	n, err := decodeJSON(b)
	if err != nil {
		return nil, err
	}
	// What json.Marshal made of v holds only the types above, but may hold nulls.
	return normalizeValue(n)
}

// sortedKeys gives a map's keys in an order that does not change from run to run, so that
// which error a request gets does not either.
func sortedKeys(m map[string]any) []string {
	return slices.Sorted(maps.Keys(m))
}
