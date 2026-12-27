package scim

import (
	"maps"
	"slices"
)

// replace returns the resource that a PUT makes of current: next, with what clients cannot
// change taken from current.
func (t *resourceType) replace(current, next Resource) (Resource, error) {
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
