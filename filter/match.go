package filter

import (
	"cmp"
	"slices"
	"strings"
	"time"
)

// Matcher returns a function that reports whether a resource matches a filter, for stores that
// have no query language of their own. A nil filter matches every resource, as in a query.
//
// The filter must name attributes as the resource does, with an extension's attributes under
// its URN and no URN for the others, as the filters that package scim hands to a store do. The
// resource must hold the types that package scim uses: see scim.Resource.
//
// An attribute without a value matches only "ne", and "eq null". A multi-valued attribute
// matches when any of its values does. Values of another type than the filter's do not match.
func Matcher(e Expr) func(resource map[string]any) bool {
	switch e := e.(type) {
	case nil:
		return func(map[string]any) bool { return true }
	case And:
		terms := matchers(e)
		return func(r map[string]any) bool {
			return !slices.ContainsFunc(terms, func(match func(map[string]any) bool) bool { return !match(r) })
		}
	case Or:
		terms := matchers(e)
		return func(r map[string]any) bool {
			return slices.ContainsFunc(terms, func(match func(map[string]any) bool) bool { return match(r) })
		}
	case Not:
		match := Matcher(e.Expr)
		return func(r map[string]any) bool { return !match(r) }
	case Present:
		return func(r map[string]any) bool { return IsPresent(lookup(e.Attr, r)) }
	case Compare:
		// Once here, and not for each resource.
		switch v := e.Value.(type) {
		case string:
			if !e.CaseExact {
				e.Value = strings.ToLower(v)
			}
		case Number:
			n, err := v.Value()
			if err != nil {
				return func(map[string]any) bool { return false }
			}
			e.Value = n
		}
		return func(r map[string]any) bool { return e.matchAny(lookup(e.Attr, r)) }
	case ValuePath:
		match := ValueMatcher(e.Filter)
		return func(r map[string]any) bool {
			values, _ := lookup(e.Attr, r).([]any)
			return slices.ContainsFunc(values, match)
		}
	}
	return func(map[string]any) bool { return false }
}

// ValueMatcher returns a function that reports whether one value of a multi-valued attribute
// matches the filter of a [ValuePath] or [Path]. In that filter "value" names a value that is
// not complex. A nil filter matches every value.
func ValueMatcher(e Expr) func(value any) bool {
	match := Matcher(e)
	return func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok {
			m = map[string]any{"value": v}
		}
		return match(m)
	}
}

func matchers(terms []Expr) []func(map[string]any) bool {
	out := make([]func(map[string]any) bool, len(terms))
	for i, t := range terms {
		out[i] = Matcher(t)
	}
	return out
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

// IsPresent reports whether an attribute whose value is v has a value, as "pr" asks: nil, and
// an empty string, object or list, are none.
func IsPresent(v any) bool {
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
	switch {
	case !multi:
		return c.match(v)
	case len(values) == 0:
		return c.match(nil)
	case c.Value == nil:
		return c.Op == NotEqual
	}
	return slices.ContainsFunc(values, c.match)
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

func (c Compare) matchString(got, want string) bool {
	if !c.CaseExact {
		got = strings.ToLower(got) // want is in lower case already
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
