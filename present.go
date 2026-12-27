package scim

import (
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// fromStore normalizes a resource that a store returned, but for the empty lists that the
// store wants shown, such as a group's members.
func fromStore(stored Resource) (Resource, error) {
	r, err := normalize(stored)
	if err != nil {
		return nil, err
	}
	if r.ID() == "" {
		return nil, errors.New("the store returned a resource without an id")
	}
	for name, v := range stored {
		if list := reflect.ValueOf(v); r[name] == nil && list.Kind() == reflect.Slice && !list.IsNil() && list.Len() == 0 {
			r[name] = []any{}
		}
	}
	return r, nil
}

type presenter struct {
	h         *handler
	base      string
	selection Selection
}

// present shapes a normalized resource for a client: what the selection includes, in the
// schemas' terms, with what the handler supplies itself.
func (h *handler) present(base string, t *ResourceType, r Resource, sel Selection) Resource {
	p := presenter{h: h, base: base, selection: sel}
	meta := map[string]any{}
	if m, ok := r["meta"].(map[string]any); ok {
		meta = maps.Clone(m)
	}
	meta["resourceType"], meta["location"] = t.Name, location(base, t, r.ID())
	delete(meta, "version")
	if v := etag(r.version()); v != "" {
		meta["version"] = v
	}
	common := map[string]any{"id": r["id"], "externalId": r["externalId"], "meta": meta}

	out := Resource(p.pick("", commonAttributes, common))
	maps.Copy(out, p.pick("", t.Schema.Attributes, r))
	for _, e := range t.Extensions {
		values, _ := r[e.Schema.ID].(map[string]any)
		if picked := p.pick(e.Schema.ID, e.Schema.Attributes, values); len(picked) > 0 {
			out[e.Schema.ID] = picked
		}
	}
	out["schemas"] = t.schemas(out)
	return out
}

// schemas lists the schemas whose attributes a resource has.
func (t *ResourceType) schemas(r Resource) []any {
	ids := []any{t.Schema.ID}
	for _, e := range t.Extensions {
		if ext, _ := r[e.Schema.ID].(map[string]any); len(ext) > 0 || e.Required {
			ids = append(ids, e.Schema.ID)
		}
	}
	return ids
}

func (p presenter) pick(urn string, attrs []Attribute, values map[string]any) map[string]any {
	out := map[string]any{}
	for i := range attrs {
		a := &attrs[i]
		v := values[a.Name]
		if v == nil || !p.selection.includes(urn, a, nil) {
			continue
		}
		pickSubs := p.subPicker(urn, a)
		list, ok := v.([]any)
		if !ok {
			if v = pickSubs(v); v != nil {
				out[a.Name] = v
			}
			continue
		}
		passes := p.selection.valueFilter(urn, a)
		picked := make([]any, 0, len(list))
		for _, v := range list {
			if passes == nil || passes(v) {
				if v = pickSubs(v); v != nil {
					picked = append(picked, v)
				}
			}
		}
		if len(picked) > 0 || len(list) == 0 {
			out[a.Name] = picked
		}
	}
	return out
}

// subPicker returns a function that leaves out the sub-attributes of a complex value that are
// not included, and fills in its $ref. The function returns nil if none are left.
func (p presenter) subPicker(urn string, a *Attribute) func(v any) any {
	if a.kind() != Complex {
		return func(v any) any { return v }
	}
	var names []string
	reference := func(map[string]any) any { return nil }
	for i := range a.SubAttributes {
		sub := &a.SubAttributes[i]
		if !p.selection.includes(urn, a, sub) {
			continue
		}
		names = append(names, sub.Name)
		if sub.Name == "$ref" && sub.Mutability == ReadOnly {
			reference = p.reference(sub.ReferenceTypes)
		}
	}
	return func(v any) any {
		m, ok := v.(map[string]any)
		if !ok {
			return v
		}
		out := make(map[string]any, len(names))
		for _, name := range names {
			v := m[name]
			if v == nil && name == "$ref" {
				v = reference(m)
			}
			if v != nil {
				out[name] = v
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
}

// reference returns a function that makes the $ref for a complex value which refers to one of
// the types by its "value", or nil if it cannot tell which. It believes a "type" only where
// there is a choice: that of a user's group says something else.
func (p presenter) reference(types []string) func(m map[string]any) any {
	var served []*ResourceType
	for i := range p.h.ResourceTypes {
		if t := &p.h.ResourceTypes[i]; slices.Contains(types, t.Name) {
			served = append(served, t)
		}
	}
	return func(m map[string]any) any {
		id, _ := m["value"].(string)
		typ, _ := m["type"].(string)
		if id == "" {
			return nil
		}
		for _, t := range served {
			if len(types) == 1 || strings.EqualFold(t.Name, typ) || typ == "" && len(served) == 1 {
				return location(p.base, t, id)
			}
		}
		return nil
	}
}
