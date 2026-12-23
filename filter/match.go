package filter

import (
	"cmp"
	"encoding/json"
	"strings"
	"time"
)

// Match reports whether a resource matches a filter. The filter must name attributes as the
// resource does, with an extension's attributes under its URN and no URN for the others, as
// the filters that package scim hands to a store do. The resource must hold the types that
// package scim uses: see scim.Resource.
//
// An attribute without a value matches only "ne", and "eq null". A multi-valued attribute
// matches when any of its values does. Values of another type than the filter's do not match.
func Match(e Expr, resource map[string]any) bool {
	switch e := e.(type) {
	case And:
		for _, t := range e {
			if !Match(t, resource) {
				return false
			}
		}
		return true
	case Or:
		for _, t := range e {
			if Match(t, resource) {
				return true
			}
		}
		return false
	case Not:
		return !Match(e.Expr, resource)
	case Present:
		return present(lookup(e.Attr, resource))
	case Compare:
		return e.matchAny(lookup(e.Attr, resource))
	case ValuePath:
		values, _ := lookup(e.Attr, resource).([]any)
		for _, v := range values {
			m, ok := v.(map[string]any)
			if !ok {
				m = map[string]any{"value": v}
			}
			if Match(e.Filter, m) {
				return true
			}
		}
	}
	return false
}

func lookup(a Attr, resource map[string]any) any {
	if a.Schema != "" {
		resource, _ = resource[a.Schema].(map[string]any)
	}
	v := resource[a.Name]
	if a.Sub == "" {
		return v
	}
	switch v := v.(type) {
	case map[string]any:
		return v[a.Sub]
	case []any:
		var subs []any
		for _, e := range v {
			if m, ok := e.(map[string]any); ok && m[a.Sub] != nil {
				subs = append(subs, m[a.Sub])
			}
		}
		return subs
	}
	return nil
}

func present(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case map[string]any:
		return len(v) > 0
	case []any:
		return len(v) > 0
	}
	return true
}

func (c Compare) matchAny(v any) bool {
	values, multi := v.([]any)
	if !multi {
		return c.match(v)
	}
	if c.Value == nil {
		return present(v) == (c.Op == NotEqual)
	}
	for _, v := range values {
		if c.match(v) {
			return true
		}
	}
	return false
}

func (c Compare) match(v any) bool {
	if v == nil || c.Value == nil {
		return (v == nil && c.Value == nil) == (c.Op == Equal) && (c.Op == Equal || c.Op == NotEqual)
	}
	switch want := c.Value.(type) {
	case string:
		got, ok := v.(string)
		return ok && c.matchString(got, want)
	case bool:
		got, ok := v.(bool)
		return ok && (c.Op == Equal && got == want || c.Op == NotEqual && got != want)
	case time.Time:
		s, _ := v.(string)
		got, err := time.Parse(time.RFC3339, s)
		return err == nil && c.ordered(got.Compare(want))
	case json.Number:
		n, err := number(want)
		return err == nil && Compare{Op: c.Op, Value: n}.match(v)
	case int64:
		if got, ok := v.(int64); ok {
			return c.ordered(cmp.Compare(got, want))
		}
		got, ok := v.(float64)
		return ok && c.ordered(cmp.Compare(got, float64(want)))
	case float64:
		if got, ok := v.(int64); ok {
			return c.ordered(cmp.Compare(float64(got), want))
		}
		got, ok := v.(float64)
		return ok && c.ordered(cmp.Compare(got, want))
	}
	return false
}

func number(n json.Number) (any, error) {
	if i, err := n.Int64(); err == nil {
		return i, nil
	}
	return n.Float64()
}

func (c Compare) matchString(got, want string) bool {
	if !c.CaseExact {
		got, want = strings.ToLower(got), strings.ToLower(want)
	}
	switch c.Op {
	case Contains:
		return strings.Contains(got, want)
	case StartsWith:
		return strings.HasPrefix(got, want)
	case EndsWith:
		return strings.HasSuffix(got, want)
	}
	return c.ordered(cmp.Compare(got, want))
}

// ordered applies the operator to the result of a three-way comparison.
func (c Compare) ordered(n int) bool {
	switch c.Op {
	case Equal:
		return n == 0
	case NotEqual:
		return n != 0
	case Greater:
		return n > 0
	case GreaterOrEqual:
		return n >= 0
	case Less:
		return n < 0
	case LessOrEqual:
		return n <= 0
	}
	return false
}
