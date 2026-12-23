package scim

import (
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
//   - Value has the attribute's type, as [Resource] documents: see [Operation.Decode]. For a
//     multi-valued attribute as a whole it is a []any without duplicates, never empty.
//   - The removal of an extension has become a Remove of each of its attributes, also of those
//     that are required while the extension is there. If one is WriteOnly or a Boolean, which
//     can only be replaced, a removal by path is refused.
//   - A null value or an empty list has become a Remove. Members removed by listing them in
//     the value have become a filter: remove members[value eq "a" or value eq "b"], for which
//     [filter.AnyOf] gives the ids. Members added in several operations in a row, or removed
//     by id, have become one operation.
//   - Path.Filter is in the form that [Query] documents, for one value of the attribute.
//
// The handler has refused what can be refused without the current resource. The rest is left
// to a [Patcher]. These are the rules that the handler follows when it applies operations
// itself, with the scimType of its answer, a 400, where it refuses one:
//
//   - An Immutable attribute or sub-attribute keeps the value it has: mutability. Values of a
//     multi-valued attribute can still be removed, or replaced all at once.
//   - A Path.Filter must not leave a required attribute without values: mutability. An
//     extension or a value must have what its schema requires, and a required extension must
//     stay: invalidValue.
//   - An Add or Replace whose Path.Filter matches nothing creates a value if the filter only
//     says what sub-attributes equal, other than "value" and ReadOnly ones, and either Op is
//     Add or the path has a sub-attribute: noTarget.
//   - At most one value is primary. One that becomes it takes the place of the one that was,
//     and an operation cannot make several so: invalidValue.
//   - A value to add that is there already gains the sub-attributes it lacked. Members are the
//     same if their value is. Values that are not Immutable, such as email addresses, are the
//     same if their type is too.
//   - The Remove of a WriteOnly or Boolean attribute comes only from a null extension in a value
//     without a path, before those of its other attributes. It is refused if any of the
//     extension is stored, and otherwise changes nothing: mutability.
//   - ReadOnly sub-attributes describe the "value" next to them, and go when it changes.
type Operation struct {
	Op    Op
	Path  filter.Path
	Value any

	target target
}

// Decode stores Value in v, such as a pointer to a []Member for members added to a group.
func (o Operation) Decode(v any) error { return decode(o.Value, v) }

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
	found := ""
	for k := range m {
		if strings.EqualFold(k, name) && (!ok || k < found) {
			found, ok = k, true
		}
	}
	return m[found], ok
}

// operationReader reads the operations of a PATCH request.
type operationReader struct {
	resourceType *ResourceType
	limit        int
	ops          []Operation
}

// operations reads the body of a PATCH request. The limit is on the operations that a client
// sends and on those that they become.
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
	r := &operationReader{resourceType: t, limit: limit}
	if len(list) > limit {
		return nil, r.tooMany()
	}
	for _, v := range list {
		m, err := object(v, "An operation")
		if err != nil {
			return nil, err
		}
		if err := r.read(m); err != nil {
			return nil, err
		}
	}
	return coalesce(r.ops), nil
}

func (r *operationReader) tooMany() error {
	return badRequest(TypeInvalidValue, "A PATCH request can have at most %d operations, counting each attribute in a value", r.limit)
}

func (r *operationReader) append(o Operation) error {
	if len(r.ops) == r.limit {
		return r.tooMany()
	}
	r.ops = append(r.ops, o)
	return nil
}

func (r *operationReader) read(m map[string]any) error {
	v, _ := member(m, "op")
	name, _ := v.(string)
	op := Op(strings.ToLower(name))
	if op != Add && op != Remove && op != Replace {
		return badRequest(TypeInvalidSyntax, "The op of an operation is add, remove or replace, not %q", name)
	}
	value, hasValue := member(m, "value")
	if op != Remove && !hasValue {
		return badRequest(TypeInvalidValue, "The operation %s needs a value", op)
	}
	if op == Remove && hasValue && value == nil {
		// Not the same as no value, which removes them all.
		value = []any{nil}
	}
	v, _ = member(m, "path")
	path, ok := v.(string)
	if !ok && v != nil {
		return badRequest(TypeInvalidPath, "The path of an operation is a string")
	}
	if path != "" {
		return r.readAtPath(op, path, value)
	}
	if op == Remove {
		return badRequest(TypeNoTarget, "The operation remove needs a path")
	}
	attrs, ok := value.(map[string]any)
	if !ok {
		return badRequest(TypeInvalidValue, "The value of an operation without a path is an object")
	}
	return r.readAttributes(op, "", attrs)
}

// readAttributes reads a value without a path, or an extension's object. As in the body of a
// POST, unknown and ReadOnly attributes are left out: Okta repeats the id.
func (r *operationReader) readAttributes(op Op, prefix string, attrs map[string]any) error {
	start := len(r.ops)
	if err := r.readKeys(names{}, op, prefix, attrs); err != nil {
		return err
	}
	// The value of name may have what name.givenName does.
	seen := names{}
	for _, o := range r.ops[start:] {
		if err := seen.add(o.Path.String()); err != nil {
			return err
		}
	}
	return nil
}

func (r *operationReader) readKeys(seen names, op Op, prefix string, attrs map[string]any) error {
	t := r.resourceType
	for _, key := range sortedKeys(attrs) {
		found, path, ok := t.key(prefix, key)
		if !ok {
			continue
		}
		name := filter.Path{Filter: path.Filter}
		if found.attr != nil {
			name.Attr = found.name()
		} else {
			name.Name = t.nameOf(found)
		}
		if err := seen.add(name.String()); err != nil {
			return err
		}
		if found.attr != nil {
			if err := r.readAtPath(op, prefix+key, attrs[key]); err != nil {
				return err
			}
			continue
		}
		if attrs[key] == nil {
			if found.urn != "" {
				if err := r.removeExtension(found); err != nil {
					return err
				}
			}
			continue
		}
		obj, err := object(attrs[key], key)
		if err != nil {
			return err
		}
		if err := r.readKeys(seen, op, key+":", obj); err != nil {
			return err
		}
	}
	return nil
}

func (r *operationReader) readAtPath(op Op, path string, value any) error {
	t := r.resourceType
	if s, ok := t.schema(path); ok && s.urn != "" {
		return r.readExtension(op, s, value)
	}
	p, err := filter.ParsePath(path)
	if err != nil {
		return syntaxError(TypeInvalidPath, "path", err)
	}
	found, ok := t.resolve(p.Attr)
	if !ok || found.attr == nil {
		return badRequest(TypeInvalidPath, "The path has an unknown attribute: %s", p.Attr)
	}
	if found.readOnly() {
		return badRequest(TypeMutability, "The attribute %s is readOnly", found.name())
	}
	if p.Filter != nil {
		if !found.attr.MultiValued {
			return badRequest(TypeInvalidPath, "The attribute %s does not have several values to filter", p.Attr)
		}
		if p.Filter, err = t.checkValueFilter(found.attr, p.Filter); err != nil {
			return err
		}
	}
	return r.readResolved(Operation{op, filter.Path{Attr: found.name(), Filter: p.Filter}, value, found})
}

// readExtension reads an operation whose path is an extension's URN.
func (r *operationReader) readExtension(op Op, ext target, value any) error {
	if op != Remove && value != nil {
		obj, err := object(value, ext.urn)
		if err != nil {
			return err
		}
		return r.readAttributes(op, ext.urn+":", obj)
	}
	if slices.ContainsFunc(r.resourceType.Extensions, func(e Extension) bool { return e.Schema.ID == ext.urn && e.Required }) {
		return badRequest(TypeMutability, "The extension %s is required", ext.urn)
	}
	for i := range ext.all {
		if err := (target{urn: ext.urn, attr: &ext.all[i]}).removable(); err != nil {
			return err
		}
	}
	return r.removeExtension(ext)
}

// removeExtension appends the removal of each of an extension's attributes. With all of them
// gone the extension is too, required attributes or not. Those that cannot be removed come
// first, so that whoever applies them can still tell whether there is anything to remove.
func (r *operationReader) removeExtension(ext target) error {
	var first, rest []Operation
	for i := range ext.all {
		found := target{urn: ext.urn, attr: &ext.all[i]}
		o := Operation{Remove, filter.Path{Attr: found.name()}, nil, found}
		switch {
		case found.attr.Mutability == ReadOnly:
		case found.removable() != nil:
			first = append(first, o)
		default:
			rest = append(rest, o)
		}
	}
	for _, o := range append(first, rest...) {
		if err := r.append(o); err != nil {
			return err
		}
	}
	return nil
}

// readResolved reads an operation with a known target, putting it in the forms that
// Operation documents.
func (r *operationReader) readResolved(o Operation) error {
	attr, sub := o.target.attr, o.target.sub
	switch {
	case o.Op == Remove:
		if attr.MultiValued && o.Path.Filter == nil && o.Value != nil {
			listed, err := o.listed()
			if listed == nil {
				return err
			}
			o.Path.Filter = listed
			if sub != nil && sub.Name == "value" {
				// What is left of an email address without it is of no use.
				o.target.sub = nil
				o.Path.Attr = o.target.name()
			}
		}
		return r.readRemoval(o)
	case !attr.MultiValued && sub == nil && attr.kind() == Complex && o.Value != nil:
		return r.readSubAttributes(o)
	}

	var err error
	if attr.MultiValued && sub == nil && o.Path.Filter != nil {
		o.Value, err = o.readMatch()
	} else {
		o.Value, err = o.target.read(o.Value)
	}
	if err != nil {
		return err
	}
	if o.Value == nil {
		if o.Op == Add && attr.MultiValued {
			return nil // There is nothing to add.
		}
		return r.readRemoval(o)
	}
	if o.target.leaf().Required && !filled(o.Value) {
		return required(o.Path.Attr.String())
	}
	return r.append(o)
}

// readMatch reads what is to become of a value that a filter selects.
func (o Operation) readMatch() (any, error) {
	name := o.Path.Attr.String()
	v, err := one(name, o.Value)
	if v == nil || err != nil {
		return nil, err
	}
	if v, err = o.target.attr.readOne(name, v); v == nil && err == nil {
		return nil, badRequest(TypeInvalidValue, "The value for %s is empty", o.Path)
	}
	return v, err
}

// one unwraps a list of one value.
func one(name string, v any) (any, error) {
	list, ok := v.([]any)
	if !ok {
		return v, nil
	}
	if len(list) != 1 {
		return nil, badRequest(TypeInvalidValue, "The attribute %s takes one value here", name)
	}
	return list[0], nil
}

func (r *operationReader) readRemoval(o Operation) error {
	if o.target.leaf().Required && (o.Path.Filter == nil || o.target.sub != nil) {
		return badRequest(TypeMutability, "The attribute %s is required", o.Path.Attr)
	}
	if err := o.target.removable(); err != nil {
		return err
	}
	o.Op, o.Value = Remove, nil
	return r.append(o)
}

// removable returns an error if the target can only be replaced. One that is ReadOnly passes:
// clients cannot name it.
func (t target) removable() error {
	switch {
	case t.leaf().Mutability == WriteOnly:
		return badRequest(TypeMutability, "The attribute %s is writeOnly and can only be replaced", t.name())
	case t.boolean() && !t.readOnly():
		return badRequest(TypeMutability, "The attribute %s is true or false and can only be replaced", t.name())
	}
	return nil
}

// readSubAttributes splits an operation on a complex attribute that is not multi-valued.
// Sub-attributes that the value does not have keep theirs: RFC 7644 §3.5.2.3.
func (r *operationReader) readSubAttributes(o Operation) error {
	attr, name := o.target.attr, o.Path.Attr.String()
	v, err := one(name, o.Value)
	if err != nil {
		return err
	}
	m, err := attr.object(name, v)
	if err != nil {
		return err
	}
	if m == nil {
		return r.readRemoval(o)
	}
	keys, err := attr.subKeys(name, m)
	if err != nil {
		return err
	}
	for _, key := range keys {
		part := o
		part.target.sub, part.Value = attr.sub(key), m[key]
		part.Path.Attr = part.target.name()
		if err := r.readResolved(part); err != nil {
			return err
		}
	}
	return nil
}

// listed returns a filter for the values that a Remove without one lists in its Value, as
// Entra removes members. It returns nil if the list is empty.
func (o Operation) listed() (filter.Expr, error) {
	list, ok := o.Value.([]any)
	if !ok {
		list = []any{o.Value}
	}
	terms := make(filter.Or, len(list))
	for i, v := range list {
		var err error
		if terms[i], err = o.listedValue(v); err != nil {
			return nil, err
		}
	}
	switch len(terms) {
	case 0:
		return nil, nil
	case 1:
		return terms[0], nil
	}
	return terms, nil
}

// listedValue returns a filter for a listed value: by its "value" if it has one, and otherwise
// by all that it has. What it has that cannot be used would select more than the client
// meant, and is refused.
func (o Operation) listedValue(v any) (filter.Expr, error) {
	attr, name := o.target.attr, o.Path.Attr.String()
	unclear := badRequest(TypeInvalidValue, "One of the values of %s to remove does not say which it is", name)
	equal := func(sub *Attribute, name string, v any) (filter.Expr, error) {
		v, err := sub.read(o.Path.Attr.String(), v)
		if err == nil && (!filled(v) || sub.hidden()) {
			err = unclear
		}
		if err != nil {
			return nil, err
		}
		c := filter.Compare{Attr: filter.Attr{Name: name}, Op: filter.Equal, Value: v}
		if s, ok := v.(string); ok {
			if c.CaseExact = sub.caseExact(); sub.Type == DateTime {
				c.CaseExact = false
				c.Value, err = time.Parse(time.RFC3339, s)
			}
		}
		return c, err
	}
	if o.target.sub != nil {
		return equal(o.target.sub, o.target.sub.Name, v)
	}
	if attr.kind() != Complex {
		single := *attr
		single.MultiValued = false
		return equal(&single, "value", v)
	}

	if v == nil {
		return nil, unclear
	}
	m, err := attr.object(name, v)
	if err != nil {
		return nil, err
	}
	keys, err := attr.subKeys(name, m)
	if err != nil {
		return nil, err
	}
	if i := slices.IndexFunc(keys, func(key string) bool { return attr.sub(key).Name == "value" }); i >= 0 {
		return equal(attr.sub("value"), "value", m[keys[i]])
	}
	var all filter.And
	for _, key := range keys {
		sub := attr.sub(key)
		term, err := equal(sub, sub.Name, m[key])
		if err != nil {
			return nil, err
		}
		all = append(all, term)
	}
	if value := attr.sub("value"); len(all) == 0 || len(all) < len(m) || value != nil && value.Required {
		return nil, unclear
	}
	if len(all) == 1 {
		return all[0], nil
	}
	return all, nil
}

// coalesce joins the operations with which a client adds or removes members one by one, which
// then take no longer than one that has them all.
func coalesce(ops []Operation) []Operation {
	joins := func(a, b Operation) bool {
		if a.Op != b.Op || a.Path.Attr != b.Path.Attr || !a.target.attr.valueIdentifies() || !a.target.attr.MultiValued {
			return false
		}
		if a.Op == Add {
			// One operation makes one value primary at most.
			return a.whole() && b.whole() && !b.setsPrimary()
		}
		_, first := filter.AnyOf(a.Path.Filter, "value")
		_, second := filter.AnyOf(b.Path.Filter, "value")
		return a.Op == Remove && a.target.sub == nil && first && second
	}
	var out []Operation
	for len(ops) > 0 {
		n := 1
		for n < len(ops) && joins(ops[0], ops[n]) {
			n++
		}
		o := ops[0]
		if n > 1 {
			o = join(ops[:n])
		}
		out, ops = append(out, o), ops[n:]
	}
	return out
}

func join(ops []Operation) Operation {
	o := ops[0]
	if o.Op == Add {
		var values []any
		for _, o := range ops {
			values = append(values, o.Value.([]any)...)
		}
		o.Value, _ = o.target.attr.addValues(nil, values)
		return o
	}
	var terms filter.Or
	for _, o := range ops {
		if or, ok := o.Path.Filter.(filter.Or); ok {
			terms = append(terms, or...)
		} else {
			terms = append(terms, o.Path.Filter)
		}
	}
	o.Path.Filter = terms
	return o
}

// whole reports whether the operation is on all the values of a multi-valued attribute.
func (o Operation) whole() bool {
	return o.target.attr.MultiValued && o.target.sub == nil && o.Path.Filter == nil
}

// setsPrimary reports whether the operation makes a value primary.
func (o Operation) setsPrimary() bool {
	if sub := o.target.sub; sub != nil {
		return sub.Name == "primary" && o.Value == true
	}
	list, _ := o.Value.([]any)
	return isPrimary(o.Value) || slices.ContainsFunc(list, isPrimary)
}
