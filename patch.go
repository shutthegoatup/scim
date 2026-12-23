package scim

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"time"

	"github.com/shutthegoatup/scim/filter"
)

// patch applies operations to a copy of a normalized resource.
func (t *ResourceType) patch(ctx context.Context, b *budget, current Resource, ops []Operation) (Resource, error) {
	next := maps.Clone(current)
	for _, o := range ops {
		values := map[string]any(next)
		if o.target.urn != "" {
			ext, _ := next[o.target.urn].(map[string]any)
			if values = maps.Clone(ext); values == nil {
				values = map[string]any{}
			}
			if o.Op == Remove && len(values) > 0 {
				if err := o.target.removable(); err != nil {
					return nil, err
				}
			}
		}
		if err := o.apply(ctx, b, values); err != nil {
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
	return next, nil
}

// apply changes values, the resource or one of its extensions. It copies the lists and
// objects that it changes.
func (o Operation) apply(ctx context.Context, b *budget, values map[string]any) error {
	attr, sub := o.target.attr, o.target.sub
	old := values[attr.Name]
	var next any
	var err error
	switch {
	case attr.MultiValued:
		list, _ := old.([]any)
		next, err = o.applyToList(ctx, b, list)
	case sub != nil:
		m, _ := old.(map[string]any)
		next, err = o.applyToValue(m)
	default:
		next = o.Value
	}
	if err != nil {
		return err
	}
	if err := checkImmutable(attr, o.Path.Attr.String(), old, next); err != nil {
		return err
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
func checkImmutable(a *Attribute, name string, old, next any) error {
	if a.Mutability == Immutable && filled(old) && !reflect.DeepEqual(old, next) {
		return badRequest(TypeMutability, "The attribute %s is immutable", name)
	}
	return nil
}

// applyToValue returns a complex value with the operation's sub-attribute changed.
func (o Operation) applyToValue(m map[string]any) (any, error) {
	sub := o.target.sub
	if err := checkImmutable(sub, o.Path.Attr.String(), m[sub.Name], o.Value); err != nil {
		return nil, err
	}
	next := maps.Clone(m)
	if next == nil {
		next = map[string]any{}
	}
	if o.Op == Remove {
		delete(next, sub.Name)
	} else {
		next[sub.Name] = o.Value
	}
	o.target.attr.dropStale(m, next)
	if len(next) == 0 {
		return nil, nil
	}
	return next, nil
}

// dropStale removes the ReadOnly sub-attributes of next if its "value" is not that of old,
// which they described: a manager's displayName, or whether an address is verified.
func (a *Attribute) dropStale(old, next map[string]any) {
	if reflect.DeepEqual(old["value"], next["value"]) {
		return
	}
	for _, sub := range a.SubAttributes {
		if sub.Mutability == ReadOnly {
			delete(next, sub.Name)
		}
	}
}

// applyToList applies the operation to the values of a multi-valued attribute, and returns
// them in a new list.
func (o Operation) applyToList(ctx context.Context, b *budget, list []any) (any, error) {
	attr, sub := o.target.attr, o.target.sub
	if o.whole() && o.Op == Remove {
		return nil, nil
	}
	matches, cost := o.matcher()
	if o.whole() && !attr.valueIdentifies() {
		cost = 2 // for a larger index
	}
	if err := b.spend(ctx, cost*size(list)); err != nil {
		return nil, err
	}
	if o.whole() {
		values, _ := o.Value.([]any)
		if o.Op == Replace {
			return attr.keepReadOnly(list, values), nil
		}
		return onePrimary(attr.addValues(list, values)), nil
	}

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
	if len(touched) > 1 && (sub == nil || sub.Name == "primary") && o.setsPrimary() {
		return nil, badRequest(TypeInvalidValue, "More than one of %s would be primary", attr.Name)
	}
	return onePrimary(next, touched), nil
}

// matcher returns the test for the values that the operation's path selects, and what it
// costs for each.
func (o Operation) matcher() (matches func(v any) bool, cost int) {
	first := o.Path.Filter
	if or, ok := first.(filter.Or); ok {
		first = or[0]
	}
	// Removing many members from a large group should not compare each with each.
	if c, ok := first.(filter.Compare); ok {
		if names, ok := filter.AnyOf(o.Path.Filter, c.Attr.Name); ok {
			return o.target.attr.anyOf(c.Attr.Name, names), 1
		}
	}
	return valueMatcher(o.Path.Filter), max(terms(o.Path.Filter), 1)
}

// anyOf returns the test for values whose sub-attribute called name equals one of the given
// strings.
func (a *Attribute) anyOf(name string, strs []string) func(v any) bool {
	leaf := a
	if a.kind() == Complex {
		leaf = a.sub(name)
	}
	set := make(map[string]bool, len(strs))
	for _, s := range strs {
		set[leaf.fold(s)] = true
	}
	return func(v any) bool {
		if m, ok := v.(map[string]any); ok {
			v = m[name]
		}
		s, ok := v.(string)
		return ok && set[leaf.fold(s)]
	}
}

// valueMatcher returns the test for values of a multi-valued attribute that match the filter
// of a value path.
func valueMatcher(e filter.Expr) func(v any) bool {
	match := filter.Matcher(e)
	return func(v any) bool {
		m, ok := v.(map[string]any)
		if !ok {
			m = map[string]any{"value": v}
		}
		return match(m)
	}
}

// applyToMatch returns what becomes of a value that the path selects, nil if it is removed.
func (o Operation) applyToMatch(v any) (any, error) {
	attr := o.target.attr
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
		for _, sub := range attr.SubAttributes {
			if v, ok := old[sub.Name]; ok && sub.Mutability != ReadWrite && sub.Mutability != "" {
				next[sub.Name] = v
			}
		}
	}
	maps.Copy(next, given)
	attr.dropStale(old, next)
	for i := range attr.SubAttributes {
		sub := &attr.SubAttributes[i]
		if err := checkImmutable(sub, o.Path.Attr.String()+"."+sub.Name, old[sub.Name], next[sub.Name]); err != nil {
			return nil, err
		}
		if sub.Required && sub.Mutability != ReadOnly && filled(old[sub.Name]) && !filled(next[sub.Name]) {
			return nil, required(o.Path.Attr.String() + "." + sub.Name)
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
	if !ok {
		return nil, noTarget
	}
	for name := range v {
		// A filter on "value" names a certain value, such as a member, which should exist.
		if s := attr.sub(name); s == nil || s.Name == "value" || s.Mutability == ReadOnly {
			return nil, noTarget
		}
	}
	if sub != nil {
		v[sub.Name] = o.Value
	} else {
		given, ok := o.Value.(map[string]any)
		if !ok {
			return nil, noTarget
		}
		maps.Copy(v, given)
	}
	if missing := missing(v, attr.Name+".", attr.SubAttributes); len(missing) > 0 {
		return nil, required(missing[0])
	}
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
			more, ok := seed(term)
			for name, v := range more {
				if had, twice := values[name]; twice && had != v {
					ok = false
				}
				values[name] = v
			}
			if !ok {
				return values, false
			}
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
	keepBooleans(current, next, t.Schema.Attributes)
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
		if ext = maps.Clone(ext); ext == nil {
			ext = map[string]any{}
		}
		keepBooleans(old, ext, e.Schema.Attributes)
		if err := keep(old, ext, urn+":", e.Schema.Attributes); err != nil {
			return nil, err
		}
		if len(ext) > 0 {
			next[urn] = ext
		}
	}
	return next, nil
}

// keepBooleans copies to next the booleans that a PUT leaves out: see [target.boolean].
func keepBooleans(old, next map[string]any, attrs []Attribute) {
	for i := range attrs {
		name := attrs[i].Name
		if was, ok := old[name]; ok && next[name] == nil && (target{attr: &attrs[i]}).boolean() {
			next[name] = was
		}
	}
}

// keep copies to next what is ReadOnly or Immutable in old. It refuses another value for an
// Immutable attribute that has one: RFC 7644 §3.5.1.
func keep(old, next map[string]any, prefix string, attrs []Attribute) error {
	for i := range attrs {
		a := &attrs[i]
		was, ok := old[a.Name]
		if !ok {
			continue
		}
		now, given := next[a.Name]
		if given {
			if err := checkImmutable(a, prefix+a.Name, was, now); err != nil {
				return err
			}
		}
		if a.Mutability == ReadOnly || a.Mutability == Immutable {
			next[a.Name] = was
			continue
		}
		switch now := now.(type) {
		case []any:
			list, _ := was.([]any)
			next[a.Name] = a.keepReadOnly(list, now)
		case map[string]any:
			m, _ := was.(map[string]any)
			now = maps.Clone(now)
			if err := keep(m, now, prefix+a.Name+".", a.SubAttributes); err != nil {
				return err
			}
			a.dropStale(m, now)
			next[a.Name] = now
		}
	}
	return nil
}

// keepReadOnly returns the values of next, which take the place of old, with the ReadOnly
// sub-attributes that the same values had. A value given another type is not the same.
func (a *Attribute) keepReadOnly(old, next []any) []any {
	readOnly := slices.DeleteFunc(slices.Clone(a.SubAttributes), func(s Attribute) bool { return s.Mutability != ReadOnly })
	if len(readOnly) == 0 {
		return next
	}
	had := make(map[identity]map[string]any, len(old))
	for _, v := range old {
		if m, ok := v.(map[string]any); ok {
			had[a.identity(m)] = m
		}
	}
	out := slices.Clone(next)
	for i, v := range out {
		if was := had[a.identity(v)]; was != nil {
			m := maps.Clone(v.(map[string]any))
			for _, sub := range readOnly {
				if v, ok := was[sub.Name]; ok {
					m[sub.Name] = v
				}
			}
			out[i] = m
		}
	}
	return out
}
