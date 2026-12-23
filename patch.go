package scim

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/shutthegoatup/scim/filter"
)

// Operation is one change of a PATCH request, checked against the schemas and put in one of
// few forms, whatever form the client sent:
//
//   - Path is always set, with the schemas' letter case and a URN only if the attribute is an
//     extension's. A value without a path has become an operation for each attribute in it,
//     and a complex attribute that is not multi-valued one for each sub-attribute, so that
//     name arrives as name.givenName and name.familyName, and manager as manager.value.
//   - Value has the attribute's type, as [Resource] documents. For a multi-valued attribute
//     as a whole it is a []any without duplicates.
//   - A null value has become a Remove. Members removed by listing them in the value have
//     become a filter: remove members[value eq "a" or value eq "b"], for which
//     filter.AnyOf gives the ids.
//   - Path.Filter is in the form that [Query] documents, for one value of the attribute.
//
// ReadOnly attributes and the removal of required ones have been refused. What depends on
// the current resource is left to a [Patcher]: that an Immutable attribute is not changed,
// that at most one value is primary, and that a value to add may be there already.
type Operation struct {
	Op    Op
	Path  filter.Path
	Value any

	target target
}

// Op is what a PATCH operation does.
type Op string

// The kinds of PATCH operation.
const (
	// Add sets an attribute, or adds to the values of a multi-valued one.
	Add Op = "add"
	// Remove takes away an attribute's value, or those of its values that Path selects. That
	// there is nothing to remove is not an error.
	Remove Op = "remove"
	// Replace sets an attribute, with all of its values.
	Replace Op = "replace"
)

// member returns a member of a message, whose name is matched without regard to case.
func member(m map[string]any, name string) (value any, ok bool) {
	if v, ok := m[name]; ok {
		return v, true
	}
	for _, k := range sortedKeys(m) {
		if strings.EqualFold(k, name) {
			return m[k], true
		}
	}
	return nil, false
}

// operations reads the body of a PATCH request.
func (t *ResourceType) operations(body any, limit int) ([]Operation, error) {
	m, err := object(body, "The request")
	if err != nil {
		return nil, err
	}
	v, _ := member(m, "Operations")
	list, ok := v.([]any)
	if !ok || len(list) == 0 {
		return nil, badRequest(TypeInvalidSyntax, "A PATCH request needs a list of Operations")
	}
	if len(list) > limit {
		return nil, badRequest(TypeInvalidValue, "A PATCH request can have at most %d operations", limit)
	}
	var ops []Operation
	for _, v := range list {
		m, err := object(v, "An operation")
		if err != nil {
			return nil, err
		}
		if ops, err = t.appendOperation(ops, m); err != nil {
			return nil, err
		}
	}
	return ops, nil
}

func (t *ResourceType) appendOperation(ops []Operation, m map[string]any) ([]Operation, error) {
	v, _ := member(m, "op")
	name, _ := v.(string)
	op := Op(strings.ToLower(name))
	if op != Add && op != Remove && op != Replace {
		return nil, badRequest(TypeInvalidSyntax, "The op of an operation is add, remove or replace, not %q", name)
	}
	value, hasValue := member(m, "value")
	if op != Remove && !hasValue {
		return nil, badRequest(TypeInvalidValue, "The operation %s needs a value", op)
	}
	v, _ = member(m, "path")
	path, ok := v.(string)
	if !ok && v != nil {
		return nil, badRequest(TypeInvalidPath, "The path of an operation is a string")
	}
	if path != "" {
		return t.appendAtPath(ops, op, path, value)
	}
	if op == Remove {
		return nil, badRequest(TypeNoTarget, "The operation remove needs a path")
	}
	attrs, ok := value.(map[string]any)
	if !ok {
		return nil, badRequest(TypeInvalidValue, "The value of an operation without a path is an object")
	}
	return t.appendAttributes(ops, op, "", attrs)
}

// appendAttributes appends the operations for a value without a path, or for an extension's
// object. As in the body of a POST, unknown and ReadOnly attributes are left out: Okta
// repeats the id. Keys may be paths of any kind, as Entra sends them.
func (t *ResourceType) appendAttributes(ops []Operation, op Op, prefix string, attrs map[string]any) ([]Operation, error) {
	seen := map[string]bool{}
	for _, key := range sortedKeys(attrs) {
		path := prefix + key
		if err := once(seen, strings.ToLower(path)); err != nil {
			return nil, err
		}
		if s, ok := t.schema(path); ok {
			if prefix != "" || attrs[key] == nil {
				continue
			}
			obj, err := object(attrs[key], key)
			if err != nil {
				return nil, err
			}
			if s.urn != "" {
				s.urn += ":"
			}
			if ops, err = t.appendAttributes(ops, op, s.urn, obj); err != nil {
				return nil, err
			}
			continue
		}
		p, err := filter.ParsePath(path)
		if err != nil {
			continue
		}
		found, ok := t.resolve(p.Attr)
		if !ok || found.attr == nil || found.readOnly() || found.urn != "" && p.Schema == "" {
			continue
		}
		if ops, err = t.appendAtPath(ops, op, path, attrs[key]); err != nil {
			return nil, err
		}
	}
	return ops, nil
}

func (t *ResourceType) appendAtPath(ops []Operation, op Op, path string, value any) ([]Operation, error) {
	if s, ok := t.schema(path); ok && s.urn != "" {
		return t.appendExtension(ops, op, s, value)
	}
	p, err := filter.ParsePath(path)
	if err != nil {
		return nil, syntaxError(TypeInvalidPath, "path", err)
	}
	found, ok := t.resolve(p.Attr)
	if !ok || found.attr == nil {
		return nil, badRequest(TypeInvalidPath, "The path has an unknown attribute: %s", p.Attr)
	}
	if found.readOnly() {
		return nil, badRequest(TypeMutability, "The attribute %s is readOnly", found.name())
	}
	if p.Filter != nil {
		if !found.attr.MultiValued {
			return nil, badRequest(TypeInvalidPath, "The attribute %s does not have several values to filter", p.Attr)
		}
		if p.Filter, err = t.checkValueFilter(found.attr, p.Filter); err != nil {
			return nil, err
		}
	}
	return appendResolved(ops, Operation{op, filter.Path{Attr: found.name(), Filter: p.Filter}, value, found})
}

// appendExtension appends the operations for a path that is an extension's URN.
func (t *ResourceType) appendExtension(ops []Operation, op Op, ext target, value any) ([]Operation, error) {
	if op != Remove && value != nil {
		obj, err := object(value, ext.urn)
		if err != nil {
			return nil, err
		}
		return t.appendAttributes(ops, op, ext.urn+":", obj)
	}
	for i := range t.Extensions {
		if e := &t.Extensions[i]; e.Schema.ID == ext.urn && e.Required {
			return nil, badRequest(TypeMutability, "The extension %s is required", ext.urn)
		}
	}
	// With all of its attributes gone, the extension is too, required attributes or not.
	for i := range ext.all {
		if a := &ext.all[i]; a.Mutability != ReadOnly {
			ops = append(ops, Operation{
				Op:     Remove,
				Path:   filter.Path{Attr: filter.Attr{Schema: ext.urn, Name: a.Name}},
				target: target{urn: ext.urn, attr: a},
			})
		}
	}
	return ops, nil
}

// appendResolved puts an operation with a known target in the forms that Operation
// documents.
func appendResolved(ops []Operation, o Operation) ([]Operation, error) {
	attr, sub := o.target.attr, o.target.sub
	name := o.Path.Attr.String()

	if o.Op == Remove && attr.MultiValued && sub == nil && o.Path.Filter == nil && o.Value != nil {
		listed, err := removalFilter(attr, name, o.Value)
		if listed == nil {
			return ops, err
		}
		o.Path.Filter = listed
	}
	if o.Op == Remove || o.Value == nil {
		return appendRemoval(ops, o)
	}

	switch {
	case sub != nil:
		v, err := sub.read(name, o.Value)
		if err != nil {
			return nil, err
		}
		o.Value = v

	case attr.MultiValued && o.Path.Filter == nil:
		v, err := attr.read(name, o.Value)
		if err != nil {
			return nil, err
		}
		if v == nil && o.Op == Add {
			return ops, nil
		}
		o.Value = v

	case attr.MultiValued:
		v, err := one(name, o.Value)
		if err == nil {
			v, err = attr.readOne(name, v)
		}
		if err != nil {
			return nil, err
		}
		if v == nil {
			return nil, badRequest(TypeInvalidValue, "The value for %s is empty", o.Path)
		}
		o.Value = v

	case attr.kind() == Complex:
		return appendSubAttributes(ops, o)

	default:
		v, err := attr.read(name, o.Value)
		if err != nil {
			return nil, err
		}
		o.Value = v
	}
	if o.Value == nil {
		return appendRemoval(ops, o)
	}
	if leaf := o.leaf(); leaf.Required && !filled(o.Value) {
		return nil, required(name)
	}
	return append(ops, o), nil
}

// leaf returns the attribute whose value the operation gives.
func (o Operation) leaf() *Attribute {
	if o.target.sub != nil {
		return o.target.sub
	}
	return o.target.attr
}

// one unwraps a list of one value.
func one(name string, v any) (any, error) {
	list, ok := v.([]any)
	if !ok {
		return v, nil
	}
	if len(list) != 1 {
		return nil, badRequest(TypeInvalidValue, "The path to %s with a filter takes one value", name)
	}
	return list[0], nil
}

func appendRemoval(ops []Operation, o Operation) ([]Operation, error) {
	if o.leaf().Required && (o.Path.Filter == nil || o.target.sub != nil) {
		return nil, badRequest(TypeMutability, "The attribute %s is required", o.Path.Attr)
	}
	o.Op, o.Value = Remove, nil
	return append(ops, o), nil
}

// appendSubAttributes splits an operation on a complex attribute that is not multi-valued.
// Sub-attributes that the value does not have keep theirs: RFC 7644 §3.5.2.3.
func appendSubAttributes(ops []Operation, o Operation) ([]Operation, error) {
	attr := o.target.attr
	v, err := one(o.Path.Attr.String(), o.Value)
	if err != nil {
		return nil, err
	}
	if s, ok := v.(string); ok && attr.sub("value") != nil {
		if s == "" {
			return appendRemoval(ops, o)
		}
		v = map[string]any{"value": s}
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, badRequest(TypeInvalidValue, "The attribute %s is of type %s", o.Path.Attr, attr.kind())
	}
	keys, err := attr.subKeys(o.Path.Attr.String(), m)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		part := o
		part.target.sub, part.Value = attr.sub(key), m[key]
		part.Path.Attr = part.target.name()
		if ops, err = appendResolved(ops, part); err != nil {
			return nil, err
		}
	}
	return ops, nil
}

// removalFilter returns a filter for the values that a remove operation lists, by their
// "value" if they have one and otherwise by all that they have. Entra removes members so. It
// returns nil if the list is empty, for which nothing is removed.
func removalFilter(attr *Attribute, name string, value any) (filter.Expr, error) {
	if list, ok := value.([]any); ok && len(list) == 0 {
		return nil, nil
	}
	v, err := attr.read(name, value)
	if err != nil {
		return nil, err
	}
	values, _ := v.([]any)
	if len(values) == 0 {
		return nil, badRequest(TypeInvalidValue, "The values of %s to remove are empty", name)
	}
	equal := func(sub *Attribute, name string, v any) filter.Expr {
		_, text := v.(string)
		return filter.Compare{Attr: filter.Attr{Name: name}, Op: filter.Equal, Value: v, CaseExact: text && sub.caseExact()}
	}
	terms := make(filter.Or, len(values))
	for i, v := range values {
		m, ok := v.(map[string]any)
		if !ok {
			terms[i] = equal(attr, "value", v)
			continue
		}
		if id, ok := m["value"]; ok {
			terms[i] = equal(attr.sub("value"), "value", id)
			continue
		}
		var all filter.And
		for _, k := range sortedKeys(m) {
			all = append(all, equal(attr.sub(k), k, m[k]))
		}
		terms[i] = all
		if len(all) == 1 {
			terms[i] = all[0]
		}
	}
	if len(terms) == 1 {
		return terms[0], nil
	}
	return terms, nil
}

// patch applies operations to a copy of a normalized resource.
func (t *ResourceType) patch(current Resource, ops []Operation) (Resource, error) {
	next := maps.Clone(current)
	for _, o := range ops {
		values := map[string]any(next)
		if o.target.urn != "" {
			ext, _ := next[o.target.urn].(map[string]any)
			values = maps.Clone(ext)
			if values == nil {
				values = map[string]any{}
			}
		}
		if err := o.apply(values); err != nil {
			return nil, err
		}
		if o.target.urn != "" {
			next[o.target.urn] = values
			if len(values) == 0 {
				delete(next, o.target.urn)
			}
		}
	}
	// What the host's resource lacks already is not this request's fault.
	before := t.missing(current)
	for _, name := range t.missing(next) {
		if !slices.Contains(before, name) {
			return nil, required(name)
		}
	}
	next["schemas"] = t.schemas(next)
	return next, nil
}

// apply changes values, the resource or one of its extensions. It copies the lists and
// objects that it changes.
func (o Operation) apply(values map[string]any) error {
	attr, sub := o.target.attr, o.target.sub
	old := values[attr.Name]

	if o.Op == Remove && o.leaf().Mutability == WriteOnly {
		return badRequest(TypeMutability, "The attribute %s is writeOnly and can only be replaced", o.Path.Attr)
	}

	var next any
	var err error
	switch {
	case !attr.MultiValued && sub == nil:
		if err := o.checkImmutable(attr, old, o.Value); err != nil {
			return err
		}
		next = o.Value

	case !attr.MultiValued:
		m, _ := old.(map[string]any)
		next, err = o.applyToValue(m)

	default:
		list, _ := old.([]any)
		next, err = o.applyToList(slices.Clone(list))
	}
	if err != nil {
		return err
	}
	if attr.MultiValued || sub != nil {
		if err := o.checkImmutable(attr, old, next); err != nil {
			return err
		}
	}
	// Removal without a filter was refused already, unless it is of the whole extension.
	if o.Path.Filter != nil && attr.Required && filled(old) && !filled(next) {
		return badRequest(TypeMutability, "The attribute %s is required", o.Path.Attr)
	}
	if !filled(next) && next != "" {
		delete(values, attr.Name)
	} else {
		values[attr.Name] = next
	}
	return nil
}

// checkImmutable refuses to change a value that an Immutable attribute has.
func (o Operation) checkImmutable(a *Attribute, old, next any) error {
	if a.Mutability == Immutable && filled(old) && !reflect.DeepEqual(old, next) {
		return badRequest(TypeMutability, "The attribute %s is immutable", o.Path.Attr)
	}
	return nil
}

// applyToValue returns a complex value with the operation's sub-attribute changed.
func (o Operation) applyToValue(m map[string]any) (any, error) {
	sub := o.target.sub
	if err := o.checkImmutable(sub, m[sub.Name], o.Value); err != nil {
		return nil, err
	}
	m = maps.Clone(m)
	if m == nil {
		m = map[string]any{}
	}
	if o.Op == Remove {
		delete(m, sub.Name)
	} else {
		if sub.Name == "value" && m["value"] != o.Value {
			// It referred to the old value.
			delete(m, "$ref")
		}
		m[sub.Name] = o.Value
	}
	if len(m) == 0 {
		return nil, nil
	}
	return m, nil
}

// applyToList applies the operation to the values of a multi-valued attribute. It may change
// list, but not the values in it.
func (o Operation) applyToList(list []any) (any, error) {
	attr, sub := o.target.attr, o.target.sub
	if o.Path.Filter == nil && sub == nil {
		switch o.Op {
		case Remove:
			return nil, nil
		case Replace:
			return o.Value, nil
		}
		added, _ := o.Value.([]any)
		list, at := attr.addValues(list, added)
		return onePrimary(list, at), nil
	}

	matches := o.matcher()
	var touched []int
	next := make([]any, 0, len(list))
	for _, v := range list {
		if !matches(v) {
			next = append(next, v)
			continue
		}
		v, err := o.applyToMatch(v)
		if err != nil {
			return nil, err
		}
		if v != nil {
			touched = append(touched, len(next))
			next = append(next, v)
		}
	}
	if len(touched) == 0 && o.Op != Remove {
		v, err := o.newValue()
		if err != nil {
			return nil, err
		}
		next, touched = attr.addValues(next, []any{v})
	}
	if len(touched) > 1 && o.setsPrimary() {
		return nil, badRequest(TypeInvalidValue, "More than one of %s would be primary", attr.Name)
	}
	return onePrimary(next, touched), nil
}

func (o Operation) setsPrimary() bool {
	return isPrimary(o.Value) || o.target.sub != nil && o.target.sub.Name == "primary" && o.Value == true
}

// matcher returns the test for the values that the operation's path selects.
func (o Operation) matcher() func(v any) bool {
	if o.Path.Filter == nil {
		return func(any) bool { return true }
	}
	// Removing many members from a large group should not compare each with each.
	if ids, ok := filter.AnyOf(o.Path.Filter, "value"); ok {
		value := o.target.attr.sub("value")
		if o.target.attr.kind() != Complex {
			value = o.target.attr
		}
		set := make(map[string]bool, len(ids))
		for _, id := range ids {
			set[value.fold(id)] = true
		}
		return func(v any) bool {
			if m, ok := v.(map[string]any); ok {
				v = m["value"]
			}
			s, ok := v.(string)
			return ok && set[value.fold(s)]
		}
	}
	return func(v any) bool { return matchValue(o.Path.Filter, v) }
}

// applyToMatch returns what becomes of a value that the path selects, nil if it is removed.
func (o Operation) applyToMatch(v any) (any, error) {
	if o.target.sub != nil {
		m, _ := v.(map[string]any)
		return o.applyToValue(m)
	}
	if o.Op == Remove {
		return nil, nil
	}
	old, ok := v.(map[string]any)
	given, ok2 := o.Value.(map[string]any)
	if !ok || !ok2 {
		return o.Value, nil
	}
	// Add gives the value more sub-attributes. Replace puts another in its place, which still
	// has what the path says it has.
	next := maps.Clone(old)
	if o.Op == Replace {
		next, _ = seed(o.Path.Filter)
		for _, sub := range o.target.attr.SubAttributes {
			if v, ok := old[sub.Name]; ok && sub.Mutability != ReadWrite && sub.Mutability != "" {
				next[sub.Name] = v
			}
		}
	}
	maps.Copy(next, given)
	for i := range o.target.attr.SubAttributes {
		sub := &o.target.attr.SubAttributes[i]
		if err := o.checkImmutable(sub, old[sub.Name], next[sub.Name]); err != nil {
			return nil, err
		}
	}
	return next, nil
}

// newValue returns the value to create when the path selects none. For emails[type eq
// "work"].value it has the type "work", as Entra expects; RFC 7644 would refuse a replace.
func (o Operation) newValue() (any, error) {
	noTarget := badRequest(TypeNoTarget, "No value matches the path %s", o.Path)
	attr, sub := o.target.attr, o.target.sub
	if sub == nil && o.Op == Replace {
		return nil, noTarget
	}
	// members.display alone does not say which member.
	if o.Path.Filter == nil && sub.Name != "value" && attr.sub("value") != nil {
		return nil, noTarget
	}
	v, ok := seed(o.Path.Filter)
	// A filter on "value" names a certain value, such as a member, which should exist.
	if _, named := v["value"]; !ok || named {
		return nil, noTarget
	}
	if sub != nil {
		v[sub.Name] = o.Value
		return v, nil
	}
	given, ok := o.Value.(map[string]any)
	if !ok {
		return nil, noTarget
	}
	maps.Copy(v, given)
	return v, nil
}

// seed returns the sub-attributes that a value must have to match a filter. It reports
// false if the filter says more than which values some of them equal.
func seed(e filter.Expr) (map[string]any, bool) {
	values := map[string]any{}
	switch e := e.(type) {
	case nil:
		return values, true
	case filter.Compare:
		if e.Op == filter.Equal {
			values[e.Attr.Name] = e.Value
			if t, ok := e.Value.(time.Time); ok {
				values[e.Attr.Name] = t.Format(time.RFC3339Nano)
			}
			return values, true
		}
	case filter.And:
		for _, term := range e {
			v, ok := seed(term)
			if !ok {
				return values, false
			}
			maps.Copy(values, v)
		}
		return values, true
	}
	return values, false
}

// onePrimary clears "primary" on the other values if one of those at the given positions
// has it: RFC 7644 §3.5.2.
func onePrimary(list []any, at []int) []any {
	last := -1
	for _, i := range at {
		if isPrimary(list[i]) {
			last = i
		}
	}
	if last < 0 {
		return list
	}
	for i, v := range list {
		if i != last && isPrimary(v) {
			m := maps.Clone(v.(map[string]any))
			m["primary"] = false
			list[i] = m
		}
	}
	return list
}

// replace returns the resource that a PUT makes of current: next, with what clients cannot
// change taken from current.
func (t *ResourceType) replace(current, next Resource) (Resource, error) {
	next = maps.Clone(next)
	if err := keep(current, next, "", commonAttributes); err != nil {
		return nil, err
	}
	if err := keep(current, next, "", t.Schema.Attributes); err != nil {
		return nil, err
	}
	for _, e := range t.Extensions {
		urn := e.Schema.ID
		old, _ := current[urn].(map[string]any)
		ext, _ := next[urn].(map[string]any)
		ext = maps.Clone(ext)
		if ext == nil {
			ext = map[string]any{}
		}
		if err := keep(old, ext, urn+":", e.Schema.Attributes); err != nil {
			return nil, err
		}
		if len(ext) > 0 {
			next[urn] = ext
		}
	}
	next["schemas"] = t.schemas(next)
	return next, nil
}

// keep copies ReadOnly and Immutable attributes from old to next. It refuses another value
// for an Immutable one that has a value: RFC 7644 §3.5.1.
func keep(old, next map[string]any, prefix string, attrs []Attribute) error {
	for i := range attrs {
		a := &attrs[i]
		was, ok := old[a.Name]
		if !ok {
			continue
		}
		switch a.Mutability {
		case ReadOnly:
			next[a.Name] = was
			continue
		case Immutable:
			if v, ok := next[a.Name]; ok && filled(was) && !reflect.DeepEqual(v, was) {
				return badRequest(TypeMutability, "The attribute %s is immutable", prefix+a.Name)
			}
			next[a.Name] = was
			continue
		}
		oldSubs, ok := was.(map[string]any)
		subs, ok2 := next[a.Name].(map[string]any)
		if !ok || !ok2 {
			continue
		}
		subs = maps.Clone(subs)
		if err := keep(oldSubs, subs, prefix+a.Name+".", a.SubAttributes); err != nil {
			return err
		}
		next[a.Name] = subs
	}
	return nil
}
