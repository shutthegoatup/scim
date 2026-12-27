// Package filter parses the SCIM filter language of RFC 7644 §3.4.2.2, and the PATCH paths
// of §3.5.2 which contain it, into a tree.
//
// A store turns the tree into a query with a type switch on the six kinds of [Expr]: [And],
// [Or], [Not], [Compare], [Present] and [ValuePath]. Values are Go values in the tree, never
// text to splice into a query, so they can be passed as query parameters. The filters that
// package scim hands to a store have also been checked against the resource type's schemas,
// which leaves a store fewer cases: see scim.Query.
//
// [Matcher] evaluates a filter in memory, for stores that have no query language of their own.
package filter

import (
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Limits on what [Parse], [ParsePath] and [ParsePaths] accept.
const (
	// MaxLength is the longest input accepted, in bytes.
	MaxLength = 8192
	// MaxDepth is how deeply groups and value paths may be nested.
	MaxDepth = 32
)

// Expr is a filter expression: an [And], [Or], [Not], [Compare], [Present] or [ValuePath].
// Its String method gives the filter's text, which parses to an equal expression.
type Expr interface {
	fmt.Stringer
	expr()
}

// And matches when all of its expressions do. A parsed And has two or more.
type And []Expr

// Or matches when any of its expressions does. A parsed Or has two or more.
type Or []Expr

// Not matches when its expression does not.
type Not struct {
	Expr Expr
}

// Compare compares an attribute with a value.
type Compare struct {
	Attr Attr
	Op   Op
	// Value is a string, bool, nil or, for a number, a [Number]. In a filter that
	// package scim has checked against a schema, it is a string, bool, int64, float64 or
	// [time.Time], by the attribute's type, and never nil.
	Value any
	// CaseExact says that strings are compared with regard to letter case. Parsing leaves it
	// false, the default for SCIM attributes; package scim sets it from the schema.
	CaseExact bool
}

// Number is a number as a filter has it. Its text is kept, since only a schema tells whether
// an attribute compared with it holds numbers, or strings that a provider sent without quotes.
type Number string

// Value returns an int64 for a number written as a whole one, if it fits, and otherwise a
// float64. These are the types that package scim gives the numbers in a resource.
func (n Number) Value() (any, error) {
	if i, err := strconv.ParseInt(string(n), 10, 64); err == nil {
		return i, nil
	}
	f, err := strconv.ParseFloat(string(n), 64)
	if err != nil {
		return nil, fmt.Errorf("the number %s is out of range", string(n))
	}
	return f, nil
}

// Present matches when an attribute has a value that is not empty: see [IsPresent].
type Present struct {
	Attr Attr
}

// ValuePath matches when one value of a multi-valued attribute matches Filter on its own,
// as in emails[type eq "work" and value co "@example.com"]. Attributes in Filter name the
// value's sub-attributes; for an attribute whose values are not complex, "value" names the
// value itself.
//
// The form that providers send but the RFC's grammar lacks, emails[type eq "work"].value eq
// "a@example.com", parses to emails[type eq "work" and value eq "a@example.com"], which
// means the same.
type ValuePath struct {
	Attr   Attr
	Filter Expr
}

func (And) expr()       {}
func (Or) expr()        {}
func (Not) expr()       {}
func (Compare) expr()   {}
func (Present) expr()   {}
func (ValuePath) expr() {}

// Op is a comparison operator.
type Op string

// The comparison operators.
const (
	Equal          Op = "eq"
	NotEqual       Op = "ne"
	Contains       Op = "co"
	StartsWith     Op = "sw"
	EndsWith       Op = "ew"
	Greater        Op = "gt"
	GreaterOrEqual Op = "ge"
	Less           Op = "lt"
	LessOrEqual    Op = "le"
)

// Attr names an attribute, as name.givenName does, or
// urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:department.
type Attr struct {
	// Schema is the URN before the attribute's name, empty if there was none.
	Schema string
	Name   string
	// Sub is the sub-attribute's name, empty for the whole attribute.
	Sub string
}

// String returns the attribute in SCIM's notation.
func (a Attr) String() string {
	s := a.Name
	if a.Schema != "" {
		s = a.Schema + ":" + s
	}
	if a.Sub != "" {
		s += "." + a.Sub
	}
	return s
}

// Path is the target of a PATCH operation, or an attribute a client asks for: an attribute,
// or with Filter only those of its values that match, as in emails[type eq "work"].value.
type Path struct {
	Attr
	// Filter selects among the values of a multi-valued attribute. Nil selects them all.
	Filter Expr
}

// String returns the path in SCIM's notation.
func (p Path) String() string {
	if p.Filter == nil {
		return p.Attr.String()
	}
	s := Attr{Schema: p.Schema, Name: p.Name}.String() + "[" + p.Filter.String() + "]"
	if p.Sub != "" {
		s += "." + p.Sub
	}
	return s
}

func (e And) String() string {
	return join(e, " and ", func(e Expr) bool {
		switch e.(type) {
		case And, Or:
			return true
		}
		return false
	})
}

func (e Or) String() string {
	return join(e, " or ", func(e Expr) bool {
		_, or := e.(Or)
		return or
	})
}

func join(terms []Expr, sep string, group func(Expr) bool) string {
	var b strings.Builder
	for i, t := range terms {
		if i > 0 {
			b.WriteString(sep)
		}
		if group(t) {
			b.WriteString("(" + t.String() + ")")
		} else {
			b.WriteString(t.String())
		}
	}
	return b.String()
}

func (e Not) String() string { return "not (" + e.Expr.String() + ")" }

func (e Present) String() string { return e.Attr.String() + " pr" }

func (e ValuePath) String() string { return e.Attr.String() + "[" + e.Filter.String() + "]" }

func (e Compare) String() string {
	return e.Attr.String() + " " + string(e.Op) + " " + literal(e.Value)
}

func literal(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case Number:
		return string(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case time.Time:
		return literal(v.Format(time.RFC3339Nano))
	case string:
		// The only error is invalid UTF-8, which the parser refuses and quoting replaces.
		b, _ := jsontext.AppendQuote(nil, v)
		return string(b)
	default:
		return literal(fmt.Sprint(v))
	}
}

// AnyOf reports the strings that the attribute called name must equal one of for e to
// match, when that is all e says: name eq "a", or name eq "a" or name eq "b" and so on.
// Otherwise ok is false. It finds the members that a PATCH operation such as
// remove members[value eq "a" or value eq "b"] names, so that a store can delete them in one
// statement.
func AnyOf(e Expr, name string) (values []string, ok bool) {
	terms, or := e.(Or)
	if !or {
		terms = Or{e}
	}
	for _, t := range terms {
		c, ok := t.(Compare)
		if !ok || c.Op != Equal || c.Attr != (Attr{Name: name}) {
			return nil, false
		}
		s, ok := c.Value.(string)
		if !ok {
			return nil, false
		}
		values = append(values, s)
	}
	return values, true
}
