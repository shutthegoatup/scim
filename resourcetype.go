package scim

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/scim/filter"
)

// ResourceType is a type of resource that a handler serves.
type ResourceType struct {
	// Name is the type's name and id, such as "User". It is meta.resourceType of each resource.
	Name        string
	Description string
	// Endpoint is the path of the resources below the handler's, such as "/Users". It is a
	// slash and then letters, digits, hyphens and underscores.
	Endpoint string
	// Schema describes the resources' own attributes. The common ones (id, externalId, meta
	// and schemas) are not listed.
	Schema     Schema
	Extensions []Extension
	Store      Store
}

// Extension adds a schema's attributes to a resource type. A resource holds them in an
// object under the schema's URN.
type Extension struct {
	Schema Schema
	// Required says that every resource must have the extension.
	Required bool
}

// target is what an attribute's name refers to in a resource type.
type target struct {
	// urn is the URN of the extension that attr belongs to, "" for the type's own schema.
	urn string
	// attr is nil when the name is a schema's URN, for all of the schema's attributes.
	attr *Attribute
	sub  *Attribute
	// all are the attributes of the schema when attr is nil.
	all []Attribute
}

// name returns the target's name as the schemas spell it.
func (t target) name() filter.Attr {
	a := filter.Attr{Schema: t.urn, Name: t.attr.Name}
	if t.sub != nil {
		a.Sub = t.sub.Name
	}
	return a
}

// leaf returns the attribute or sub-attribute that the target is.
func (t target) leaf() *Attribute {
	if t.sub != nil {
		return t.sub
	}
	return t.attr
}

// readOnly reports whether clients cannot change the target.
func (t target) readOnly() bool {
	return t.attr.Mutability == ReadOnly || t.sub != nil && t.sub.Mutability == ReadOnly
}

// searchable reports whether a store can filter and sort by the target. It does not have
// what the handler adds: each $ref and parts of meta.
func (t target) searchable() bool {
	if t.attr.hidden() || t.sub != nil && (t.sub.hidden() || t.sub.Name == "$ref" && t.sub.Mutability == ReadOnly) {
		return false
	}
	return t.sub == nil || t.urn != "" || t.attr.Name != "meta" || t.sub.Name != "resourceType" && t.sub.Name != "location"
}

// schema returns the target for a schema's URN.
func (t *ResourceType) schema(urn string) (target, bool) {
	if strings.EqualFold(urn, t.Schema.ID) {
		return target{all: t.Schema.Attributes}, true
	}
	for i := range t.Extensions {
		if s := &t.Extensions[i].Schema; strings.EqualFold(urn, s.ID) {
			return target{urn: s.ID, all: s.Attributes}, true
		}
	}
	return target{}, false
}

// resolve finds what a name refers to. The URN may be followed by a dot, as Entra once
// wrote it, which the filter package cannot tell from a sub-attribute's.
func (t *ResourceType) resolve(a filter.Attr) (target, bool) {
	if s, ok := t.schema(a.String()); ok {
		return s, true
	}
	if s, ok := t.schema(a.Schema + ":" + a.Name); ok {
		return s.lookup(a.Sub, "")
	}
	if a.Schema == "" {
		if found, ok := (target{all: t.Schema.Attributes}).lookup(a.Name, a.Sub); ok {
			return found, true
		}
		// The RFC wants the URN before an extension's attribute, but Microsoft's guide has a
		// PATCH of the path "manager".
		for i := range t.Extensions {
			s := &t.Extensions[i].Schema
			if attr := find(s.Attributes, a.Name); attr != nil {
				return target{urn: s.ID, all: s.Attributes}.lookup(a.Name, a.Sub)
			}
		}
		return target{}, false
	}
	if s, ok := t.schema(a.Schema); ok {
		return s.lookup(a.Name, a.Sub)
	}
	return target{}, false
}

func (t target) lookup(name, sub string) (target, bool) {
	t.attr = find(t.all, name)
	if t.attr == nil && t.urn == "" {
		t.attr = find(commonAttributes, name)
	}
	if t.attr == nil {
		return target{}, false
	}
	if sub != "" {
		t.sub = t.attr.sub(sub)
	}
	return t, sub == "" || t.sub != nil
}

// ParseFilter parses a filter and checks it against the schemas, giving the form that
// [Query] documents. It lets a host test how its store translates filters.
func (t *ResourceType) ParseFilter(s string) (filter.Expr, error) {
	e, err := filter.Parse(s)
	if err != nil {
		return nil, syntaxError(TypeInvalidFilter, "filter", err)
	}
	return t.checkFilter(e)
}

func (t *ResourceType) checkFilter(e filter.Expr) (filter.Expr, error) {
	return checkFilter(e, t.resolve, t.checkValueFilter)
}

// checkValueFilter checks the filter in a value path of an attribute.
func (t *ResourceType) checkValueFilter(attr *Attribute, e filter.Expr) (filter.Expr, error) {
	resolve := func(a filter.Attr) (target, bool) {
		if a.Schema != "" || a.Sub != "" {
			return target{}, false
		}
		if attr.kind() != Complex {
			return target{attr: &Attribute{Name: "value", Type: attr.Type, CaseExact: attr.CaseExact}}, strings.EqualFold(a.Name, "value")
		}
		sub := attr.sub(a.Name)
		return target{attr: sub}, sub != nil
	}
	return checkFilter(e, resolve, nil)
}

// checkFilter rewrites a filter to use the schemas' names and types. The filter package has
// limited how deep it is, and refused value paths within value paths.
func checkFilter(
	e filter.Expr,
	resolve func(filter.Attr) (target, bool),
	valueFilter func(*Attribute, filter.Expr) (filter.Expr, error),
) (filter.Expr, error) {
	check := func(e filter.Expr) (filter.Expr, error) { return checkFilter(e, resolve, valueFilter) }
	find := func(a filter.Attr) (target, error) {
		t, ok := resolve(a)
		if !ok || t.attr == nil {
			return t, badRequest(TypeInvalidFilter, "The filter has an unknown attribute: %s", a)
		}
		if !t.searchable() {
			return t, badRequest(TypeInvalidFilter, "The attribute %s cannot be used in a filter", a)
		}
		return t, nil
	}

	switch e := e.(type) {
	case filter.And:
		terms, err := checkAll(e, check)
		return filter.And(terms), err
	case filter.Or:
		terms, err := checkAll(e, check)
		return filter.Or(terms), err
	case filter.Not:
		inner, err := check(e.Expr)
		return filter.Not{Expr: inner}, err

	case filter.ValuePath:
		t, err := find(e.Attr)
		if err != nil {
			return nil, err
		}
		if !t.attr.MultiValued {
			return nil, badRequest(TypeInvalidFilter, "The attribute %s does not have several values to filter", e.Attr)
		}
		inner, err := valueFilter(t.attr, e.Filter)
		return filter.ValuePath{Attr: t.name(), Filter: inner}, err

	case filter.Present:
		t, err := find(e.Attr)
		if err != nil {
			return nil, err
		}
		return presence(t), nil

	case filter.Compare:
		t, err := find(e.Attr)
		if err != nil {
			return nil, err
		}
		return checkCompare(e, t)
	}
	return nil, badRequest(TypeInvalidFilter, "Unsupported filter")
}

func checkAll(terms []filter.Expr, check func(filter.Expr) (filter.Expr, error)) ([]filter.Expr, error) {
	out := make([]filter.Expr, len(terms))
	for i, t := range terms {
		var err error
		if out[i], err = check(t); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func presence(t target) filter.Expr {
	if t.attr.MultiValued && t.sub != nil {
		return filter.ValuePath{
			Attr:   filter.Attr{Schema: t.urn, Name: t.attr.Name},
			Filter: filter.Present{Attr: filter.Attr{Name: t.sub.Name}},
		}
	}
	return filter.Present{Attr: t.name()}
}

func checkCompare(c filter.Compare, t target) (filter.Expr, error) {
	if c.Value == nil {
		switch c.Op {
		case filter.Equal:
			return filter.Not{Expr: presence(t)}, nil
		case filter.NotEqual:
			return presence(t), nil
		}
		return nil, badRequest(TypeInvalidFilter, "The operator %s cannot be used with null", c.Op)
	}

	// A complex attribute stands for its value, as in the RFC's emails co "example.com".
	if t.sub == nil && t.attr.kind() == Complex {
		if t.sub = t.attr.sub("value"); t.sub == nil || t.sub.hidden() {
			return nil, badRequest(TypeInvalidFilter, "The attribute %s is complex: name one of its sub-attributes", c.Attr)
		}
	}
	a := t.leaf()
	value, ok := filterValue(a, c.Value)
	if !ok {
		return nil, badRequest(TypeInvalidFilter, "The attribute %s is of type %s and cannot be compared with that value", c.Attr, a.kind())
	}
	if !supports(a.kind(), c.Op) {
		return nil, badRequest(TypeInvalidFilter, "The operator %s cannot be used with %s, of type %s", c.Op, c.Attr, a.kind())
	}
	c.Attr, c.Value = t.name(), value
	_, text := value.(string)
	c.CaseExact = text && a.caseExact()
	if t.attr.MultiValued && t.sub != nil {
		c.Attr = filter.Attr{Name: t.sub.Name}
		path := filter.ValuePath{Attr: filter.Attr{Schema: t.urn, Name: t.attr.Name}, Filter: c}
		if c.Op == filter.NotEqual {
			// Without any values it is not equal either, as for a single value.
			return filter.Or{filter.Not{Expr: filter.Present{Attr: path.Attr}}, path}, nil
		}
		return path, nil
	}
	return c, nil
}

func supports(t DataType, op filter.Op) bool {
	switch op {
	case filter.Equal, filter.NotEqual:
		return true
	case filter.Contains, filter.StartsWith, filter.EndsWith:
		return t == String || t == Reference
	default:
		return t != Boolean && t != Binary
	}
}

// filterValue converts a value from a filter to an attribute's type. A value without
// quotes is read as a string if the attribute is one, and a boolean may be in quotes, as
// Entra writes it.
func filterValue(a *Attribute, v any) (any, bool) {
	text, quoted := v.(string)
	switch v := v.(type) {
	case bool:
		text = strconv.FormatBool(v)
	case json.Number:
		text = v.String()
	}
	switch a.kind() {
	case Boolean:
		b, err := parseBool(text)
		return b, err == nil
	case DateTime:
		t, err := time.Parse(time.RFC3339, text)
		return t, err == nil
	case Integer, Decimal:
		if quoted {
			return nil, false
		}
		n, err := parseNumber(text)
		if err != nil {
			return nil, false
		}
		n, err = a.readOne(a.Name, n)
		return n, err == nil
	}
	return text, true
}

// parseBool accepts Entra's "True" and "False".
func parseBool(s string) (bool, error) {
	switch {
	case strings.EqualFold(s, "true"):
		return true, nil
	case strings.EqualFold(s, "false"):
		return false, nil
	}
	return false, strconv.ErrSyntax
}
