package scim

import (
	"cmp"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shutthegoatup/scim/filter"
)

// read checks the resource in the body of a POST or PUT and returns it with the schemas'
// names and types. ReadOnly and unknown attributes are left out.
func (t *resourceType) read(body any) (Resource, error) {
	in, err := object(body, "The resource")
	if err != nil {
		return nil, err
	}
	r := Resource{}
	if err := t.readObject(r, names{}, "", in); err != nil {
		return nil, err
	}
	if missing := t.missing(r); len(missing) > 0 {
		return nil, required(missing[0])
	}
	return r, nil
}

// readObject reads the members of the body, or of a schema's object in it, for which prefix
// is the schema's URN and a colon.
func (t *resourceType) readObject(r Resource, seen names, prefix string, in map[string]any) error {
	for _, key := range sortedKeys(in) {
		found, path, ok := t.key(prefix, key)
		if !ok || path.Filter != nil || found.sub != nil && found.attr.MultiValued {
			continue
		}
		if err := seen.add(t.nameOf(found)); err != nil {
			return err
		}
		if found.attr != nil {
			if err := found.readInto(r, seen, in[key]); err != nil {
				return err
			}
			continue
		}
		if in[key] == nil {
			continue
		}
		obj, err := object(in[key], key)
		if err != nil {
			return err
		}
		if err := t.readObject(r, seen, key+":", obj); err != nil {
			return err
		}
	}
	return nil
}

// key finds what a member of a resource, or of a PATCH operation's value, refers to: an
// attribute, a schema whose attributes the member holds, or, as Entra has it in a PATCH, a
// path. It reports false for what is to be ignored, unknown and ReadOnly attributes.
func (t *resourceType) key(prefix, key string) (target, filter.Path, bool) {
	if s, ok := t.schema(key); ok && prefix == "" {
		return s, filter.Path{}, true
	}
	p, err := filter.ParsePath(prefix + key)
	if err != nil {
		return target{}, filter.Path{}, false
	}
	found, ok := t.resolve(p.Attr)
	// An extension's attribute needs its URN here, where another's name is no mistake.
	if !ok || found.attr == nil || found.readOnly() || found.urn != "" && p.Schema == "" {
		return target{}, filter.Path{}, false
	}
	return found, p, true
}

// nameOf returns the name of a target that may be a schema.
func (t *resourceType) nameOf(found target) string {
	if found.attr == nil {
		return cmp.Or(found.urn, t.Schema.ID)
	}
	return found.name().String()
}

// readInto reads a value and sets the target to it in r.
func (t target) readInto(r Resource, seen names, value any) error {
	v, err := t.read(value)
	if v == nil || err != nil {
		return err
	}
	values := map[string]any(r)
	if t.urn != "" {
		values = child(values, t.urn)
	}
	if t.sub != nil {
		child(values, t.attr.Name)[t.sub.Name] = v
		return nil
	}
	m, ok := v.(map[string]any)
	if !ok {
		values[t.attr.Name] = v
		return nil
	}
	// The body may have some of the sub-attributes under names such as name.givenName.
	for _, name := range sortedKeys(m) {
		if err := seen.add(t.name().String() + "." + name); err != nil {
			return err
		}
		child(values, t.attr.Name)[name] = m[name]
	}
	return nil
}

// child returns the object under a name, made if it is not there.
func child(m map[string]any, name string) map[string]any {
	c, ok := m[name].(map[string]any)
	if !ok {
		c = map[string]any{}
		m[name] = c
	}
	return c
}

// read converts a value from a client to the target's type, as [Attribute.read] does.
func (t target) read(v any) (any, error) {
	v, err := t.leaf().read(t.name().String(), v)
	if v == nil && err == nil && t.boolean() {
		return nil, badRequest(TypeInvalidValue, "The attribute %s is true or false, and cannot be without a value", t.name())
	}
	return v, err
}

// boolean reports whether the target is a boolean attribute of the resource itself. Once it
// has a value it keeps one: a user whose active is unassigned could be taken for an active one.
func (t target) boolean() bool {
	return t.sub == nil && t.attr.Type == Boolean && !t.attr.MultiValued
}

func object(v any, what string) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, badRequest(TypeInvalidSyntax, "%s is not a JSON object", what)
	}
	return m, nil
}

func required(name string) error {
	return badRequest(TypeInvalidValue, "The attribute %s is required", name)
}

// names has the names of the attributes in an object, by which to refuse one that is there
// twice under different spellings.
type names map[string]bool

func (n names) add(name string) error {
	if n[name] {
		return badRequest(TypeInvalidSyntax, "The attribute %s is there twice", name)
	}
	n[name] = true
	return nil
}

// read converts a value from a client to the attribute's type. It returns nil for one that
// leaves the attribute without a value. Providers' departures are forgiven here: a boolean
// in quotes, a single value in a list or the reverse, and a complex attribute given as its
// value alone.
func (a *Attribute) read(name string, v any) (any, error) {
	list, isList := v.([]any)
	if !a.MultiValued {
		if isList {
			switch len(list) {
			case 0:
				return nil, nil
			case 1:
				v = list[0]
			default:
				return nil, badRequest(TypeInvalidValue, "The attribute %s takes one value", name)
			}
		}
		return a.readOne(name, v)
	}

	if v == nil {
		return nil, nil
	}
	if !isList {
		list = []any{v}
	}
	var values []any
	primary := false
	for _, v := range list {
		v, err := a.readOne(name, v)
		if err != nil {
			return nil, err
		}
		// To skip it would turn a mistake in the last of the values into an empty list.
		if v == nil {
			return nil, badRequest(TypeInvalidValue, "One of %s has no value that is known", name)
		}
		if m, ok := v.(map[string]any); ok {
			if missing := missing(m, name+".", a.SubAttributes); len(missing) > 0 {
				return nil, required(missing[0])
			}
		}
		if isPrimary(v) {
			if primary {
				return nil, badRequest(TypeInvalidValue, "More than one of %s is primary", name)
			}
			primary = true
		}
		values = append(values, v)
	}
	if values, _ = a.addValues(nil, values); len(values) == 0 {
		return nil, nil
	}
	return values, nil
}

func isPrimary(v any) bool {
	m, _ := v.(map[string]any)
	return m["primary"] == true
}

// readOne is read for a single value of the attribute.
func (a *Attribute) readOne(name string, v any) (any, error) {
	wrong := func() (any, error) {
		return nil, badRequest(TypeInvalidValue, "The attribute %s is of type %s", name, a.kind())
	}
	if v == nil {
		return nil, nil
	}
	switch a.kind() {
	case Complex:
		return a.readComplex(name, v)
	case Boolean:
		switch v := v.(type) {
		case bool:
			return v, nil
		case string:
			if b, err := parseBool(v); err == nil {
				return b, nil
			}
		}
		return wrong()
	case Integer:
		switch v := v.(type) {
		case int64:
			return v, nil
		case float64:
			// JSON does not tell 1.0 from 1. Beyond 2⁵³ a float64 may not be what was sent.
			if v == math.Trunc(v) && math.Abs(v) <= 1<<53 {
				return int64(v), nil
			}
		}
		return wrong()
	case Decimal:
		switch v := v.(type) {
		case int64:
			return float64(v), nil
		case float64:
			return v, nil
		}
		return wrong()
	}

	s, ok := v.(string)
	if !ok {
		return wrong()
	}
	if strings.IndexByte(s, 0) >= 0 {
		return nil, badRequest(TypeInvalidValue, "The attribute %s has the character NUL", name)
	}
	switch a.kind() {
	case DateTime:
		if _, err := time.Parse(time.RFC3339, s); err != nil {
			return wrong()
		}
	case Binary:
		std := strings.NewReplacer("-", "+", "_", "/").Replace(strings.TrimRight(s, "="))
		if _, err := base64.RawStdEncoding.DecodeString(std); err != nil {
			return wrong()
		}
	}
	return s, nil
}

func (a *Attribute) readComplex(name string, v any) (any, error) {
	in, err := a.object(name, v)
	if err != nil {
		return nil, err
	}
	keys, err := a.subKeys(name, in)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, key := range keys {
		sub := a.sub(key)
		v, err := sub.read(name+"."+sub.Name, in[key])
		if err != nil {
			return nil, err
		}
		if v != nil {
			out[sub.Name] = v
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// object returns a complex value, for which its "value" alone may stand. That is empty for
// an empty string, which is how Entra clears a manager.
func (a *Attribute) object(name string, v any) (map[string]any, error) {
	switch v := v.(type) {
	case map[string]any:
		return v, nil
	case string:
		if a.sub("value") == nil {
			break
		}
		if v == "" {
			return nil, nil
		}
		return map[string]any{"value": v}, nil
	}
	return nil, badRequest(TypeInvalidValue, "The attribute %s is of type %s", name, a.kind())
}

// subKeys returns the keys of a complex value that name sub-attributes clients may set. An
// alias that [Attribute.sub] allows counts only without the sub-attribute's own name.
func (a *Attribute) subKeys(name string, in map[string]any) ([]string, error) {
	var keys, aliases []string
	seen := names{}
	for _, key := range sortedKeys(in) {
		sub := a.sub(key)
		switch {
		case sub == nil || sub.Mutability == ReadOnly:
		case !strings.EqualFold(key, sub.Name):
			aliases = append(aliases, key)
		default:
			if err := seen.add(name + "." + sub.Name); err != nil {
				return nil, err
			}
			keys = append(keys, key)
		}
	}
	for _, key := range aliases {
		if full := name + "." + a.sub(key).Name; !seen[full] {
			seen[full] = true
			keys = append(keys, key)
		}
	}
	return keys, nil
}

// missing returns the names of required attributes that a resource has no value for. The
// values of multi-valued attributes are checked when they are read or changed.
func (t *resourceType) missing(r Resource) []string {
	names := missing(r, "", t.Schema.Attributes)
	for _, e := range t.Extensions {
		ext, ok := r[e.Schema.ID].(map[string]any)
		if ok || e.Required {
			names = append(names, missing(ext, e.Schema.ID+":", e.Schema.Attributes)...)
			if len(ext) == 0 {
				names = append(names, e.Schema.ID)
			}
		}
	}
	return names
}

func missing(values map[string]any, prefix string, attrs []Attribute) []string {
	var names []string
	for _, a := range attrs {
		v := values[a.Name]
		// Clients cannot set the ReadOnly ones.
		if a.Required && a.Mutability != ReadOnly && !filled(v) {
			names = append(names, prefix+a.Name)
		}
		if m, ok := v.(map[string]any); ok {
			names = append(names, missing(m, prefix+a.Name+".", a.SubAttributes)...)
		}
	}
	return names
}

func filled(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}

// identity tells the values of a multi-valued attribute apart.
type identity struct{ value, typ string }

// anyType is the typ under which to find the first value of any type. No client can send it.
const anyType = "\x00"

// valueIdentifies reports whether "value" alone tells the attribute's values apart, as an id
// does a member, which has one type. RFC 7643 §2.4 lets others, such as email addresses, be
// there once for each type.
func (a *Attribute) valueIdentifies() bool {
	value := a.sub("value")
	return a.kind() != Complex || value != nil && value.Mutability == Immutable
}

func (a *Attribute) identity(v any) identity {
	m, isMap := v.(map[string]any)
	if !isMap {
		if s, ok := v.(string); ok {
			return identity{value: a.fold(s)}
		}
	} else if s, ok := m["value"].(string); ok && a.sub("value") != nil {
		id := identity{value: a.sub("value").fold(s)}
		if !a.valueIdentifies() {
			typ, _ := m["type"].(string)
			id.typ = strings.ToLower(typ)
		}
		return id
	}
	b, _ := json.Marshal(v, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	return identity{value: "\x00" + string(b)}
}

// addValues adds values to those a multi-valued attribute has. One that is there already is
// not added again: it only gains the sub-attributes it lacked. A value without a type is the
// same as one with a type. It returns the positions of the values added or found.
func (a *Attribute) addValues(have, add []any) (all []any, at []int) {
	index := make(map[identity]int, len(have)+len(add))
	note := func(id identity, i int) {
		if _, ok := index[id]; !ok {
			index[id] = i
		}
	}
	enter := func(id identity, i int) {
		note(id, i)
		if !a.valueIdentifies() {
			note(identity{id.value, anyType}, i)
		}
	}
	all = slices.Clone(have)
	for i, v := range have {
		enter(a.identity(v), i)
	}
	for _, v := range add {
		id := a.identity(v)
		i, found := index[id]
		if !found && !a.valueIdentifies() {
			other := identity{value: id.value}
			if id.typ == "" {
				other.typ = anyType
			}
			if i, found = index[other]; found && id.typ != "" {
				// The value without a type is about to get one.
				delete(index, other)
			}
		}
		if found {
			all[i] = a.merge(all[i], v)
			id = a.identity(all[i])
		} else {
			i = len(all)
			all = append(all, v)
		}
		enter(id, i)
		at = append(at, i)
	}
	return all, at
}

// merge returns a value with the sub-attributes of another. It keeps those that are Immutable.
func (a *Attribute) merge(old, new any) any {
	was, ok := old.(map[string]any)
	if !ok {
		return old
	}
	merged := maps.Clone(was)
	for name, v := range new.(map[string]any) {
		if a.sub(name).Mutability != Immutable || !filled(was[name]) {
			merged[name] = v
		}
	}
	return merged
}

// fold returns a string that is the same for all strings the attribute holds equal.
func (a *Attribute) fold(s string) string {
	if a.caseExact() {
		return s
	}
	return strings.ToLower(s)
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
