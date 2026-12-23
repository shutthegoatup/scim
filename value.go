package scim

import (
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"maps"
	"math"
	"slices"
	"strings"
	"time"
)

// read checks the resource in the body of a POST or PUT and returns it with the schemas'
// names and types. ReadOnly and unknown attributes are left out.
func (t *ResourceType) read(body any) (Resource, error) {
	in, err := object(body, "The resource")
	if err != nil {
		return nil, err
	}
	r := Resource{}
	seen := map[string]bool{}
	for _, key := range sortedKeys(in) {
		if ext, ok := t.schema(key); ok && ext.urn != "" {
			if in[key] == nil {
				continue
			}
			obj, err := object(in[key], ext.urn)
			if err != nil {
				return nil, err
			}
			values, err := readAttributes(obj, ext.urn+":", ext.all)
			if err != nil {
				return nil, err
			}
			if err := once(seen, ext.urn); err != nil {
				return nil, err
			}
			if len(values) > 0 {
				r[ext.urn] = values
			}
		}
	}
	own, err := readAttributes(in, "", t.Schema.Attributes)
	if err != nil {
		return nil, err
	}
	common, err := readAttributes(in, "", commonAttributes)
	if err != nil {
		return nil, err
	}
	maps.Copy(r, common)
	maps.Copy(r, own)
	if missing := t.missing(r); len(missing) > 0 {
		return nil, required(missing[0])
	}
	return r, nil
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

// once refuses a name that differs from an earlier one only in letter case.
func once(seen map[string]bool, name string) error {
	if seen[name] {
		return badRequest(TypeInvalidSyntax, "The attribute %s is there twice", name)
	}
	seen[name] = true
	return nil
}

func readAttributes(in map[string]any, prefix string, attrs []Attribute) (map[string]any, error) {
	out := map[string]any{}
	seen := map[string]bool{}
	for _, key := range sortedKeys(in) {
		a := find(attrs, key)
		if a == nil || a.Mutability == ReadOnly {
			continue
		}
		if err := once(seen, prefix+a.Name); err != nil {
			return nil, err
		}
		v, err := a.read(prefix+a.Name, in[key])
		if err != nil {
			return nil, err
		}
		if v != nil {
			out[a.Name] = v
		}
	}
	return out, nil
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
		if v == nil {
			continue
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
	if s, ok := v.(string); ok && a.sub("value") != nil {
		if s == "" {
			return nil, nil
		}
		v = map[string]any{"value": s}
	}
	in, ok := v.(map[string]any)
	if !ok {
		return nil, badRequest(TypeInvalidValue, "The attribute %s is of type %s", name, a.kind())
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

// subKeys returns the keys of a complex value that name sub-attributes clients may set.
func (a *Attribute) subKeys(name string, in map[string]any) ([]string, error) {
	var keys []string
	seen := map[string]bool{}
	for _, key := range sortedKeys(in) {
		sub := a.sub(key)
		if sub == nil || sub.Mutability == ReadOnly {
			continue
		}
		if !strings.EqualFold(key, sub.Name) {
			if _, ok := member(in, sub.Name); ok {
				continue
			}
		}
		if err := once(seen, name+"."+sub.Name); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// missing returns the names of required attributes that a resource has no value for.
func (t *ResourceType) missing(r Resource) []string {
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
		if a.kind() != Complex {
			continue
		}
		elems, ok := v.([]any)
		if !ok {
			elems = []any{v}
		}
		for _, e := range elems {
			if m, ok := e.(map[string]any); ok {
				names = append(names, missing(m, prefix+a.Name+".", a.SubAttributes)...)
			}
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

// addValues adds values to those a multi-valued attribute has. One that is there already is
// not added again: it only gains the sub-attributes it lacked. Two complex values are the same
// if their "value" is, unless they have different types, as RFC 7643 §2.4 has it. It returns
// the positions of the values added or found.
func (a *Attribute) addValues(have, add []any) (all []any, at []int) {
	// A value without a "value" is its JSON, with raw set.
	type key struct {
		value, typ string
		raw        bool
	}
	exact := make(map[key]int, len(have)+len(add))
	// byValue has the first value with each "value", whatever its type.
	byValue := make(map[string]int, len(have)+len(add))
	keyOf := func(v any) (k key, hasValue bool) {
		m, _ := v.(map[string]any)
		if s, isString := m["value"].(string); isString {
			typ, _ := m["type"].(string)
			return key{value: a.sub("value").fold(s), typ: strings.ToLower(typ)}, true
		}
		if s, isString := v.(string); isString {
			v = a.fold(s)
		}
		b, _ := json.Marshal(v, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
		return key{value: string(b), raw: true}, false
	}
	index := func(i int, v any) {
		k, hasValue := keyOf(v)
		if _, ok := exact[k]; !ok {
			exact[k] = i
		}
		if _, ok := byValue[k.value]; !ok && hasValue {
			byValue[k.value] = i
		}
	}

	all = slices.Clone(have)
	for i, v := range have {
		index(i, v)
	}
	for _, v := range add {
		k, hasValue := keyOf(v)
		i, found := exact[k]
		if !found && hasValue && k.typ != "" {
			i, found = exact[key{value: k.value}]
		} else if !found && hasValue {
			i, found = byValue[k.value]
		}
		if !found {
			i = len(all)
			all = append(all, v)
		} else if new, ok := v.(map[string]any); ok {
			merged := map[string]any{}
			if old, ok := all[i].(map[string]any); ok {
				maps.Copy(merged, old)
			}
			maps.Copy(merged, new)
			all[i] = merged
		}
		index(i, all[i])
		at = append(at, i)
	}
	return all, at
}

// fold returns a string that is the same for all strings the attribute holds equal.
func (a *Attribute) fold(s string) string {
	if a != nil && a.caseExact() {
		return s
	}
	return strings.ToLower(s)
}
