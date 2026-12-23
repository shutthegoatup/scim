package scim

import (
	"slices"
	"strings"

	"github.com/shutthegoatup/scim/filter"
)

// Selection is the set of attributes a client asked for. The zero Selection has them all.
type Selection struct {
	resourceType *ResourceType
	// only is nil unless the client named attributes to return, which may be none that exist.
	only    []filter.Path
	exclude []filter.Path
}

// Includes reports whether the response will have the named attribute, or part of it, if
// the resource does. A store may skip loading the others: Includes("members") is false when
// a provider asks for a group with excludedAttributes=members. The name of an extension's
// attribute starts with the extension's URN and a colon.
func (s Selection) Includes(name string) bool {
	if s.resourceType == nil {
		return true
	}
	p, err := filter.ParsePath(name)
	if err != nil {
		return false
	}
	t, ok := s.resourceType.resolve(p.Attr)
	return ok && t.attr != nil && s.includes(t.urn, t.attr, t.sub)
}

// includes reports whether any of an attribute's values, or of a sub-attribute's, are
// returned.
func (s Selection) includes(urn string, a, sub *Attribute) bool {
	at := func(p filter.Path) bool { return p.Schema == urn && p.Name == a.Name }
	if a.hidden() || sub != nil && sub.hidden() {
		return false
	}
	leaf := a
	if sub != nil {
		leaf = sub
	}
	if a.Returned == ReturnedAlways || leaf.Returned == ReturnedAlways && s.includes(urn, a, nil) {
		return true
	}
	for _, p := range s.exclude {
		if at(p) && p.Filter == nil && (p.Sub == "" || p.Sub == leaf.Name && sub != nil) {
			return false
		}
	}
	if s.only == nil {
		return a.Returned != ReturnedRequest && leaf.Returned != ReturnedRequest
	}
	return slices.ContainsFunc(s.only, func(p filter.Path) bool {
		if !at(p) {
			return false
		}
		if sub == nil || p.Sub == sub.Name {
			return true
		}
		return p.Sub == "" && sub.Returned != ReturnedRequest
	})
}

// includesValue reports whether a value of a multi-valued attribute passes the filters that
// the client put in the attribute's name, as in attributes=emails[type eq "work"].
func (s Selection) includesValue(urn string, a *Attribute, v any) bool {
	matches := func(p filter.Path) bool {
		return p.Schema == urn && p.Name == a.Name && (p.Filter == nil || matchValue(p.Filter, v))
	}
	if a.Returned == ReturnedAlways {
		return true
	}
	if slices.ContainsFunc(s.exclude, func(p filter.Path) bool { return p.Sub == "" && matches(p) }) {
		return false
	}
	return s.only == nil || slices.ContainsFunc(s.only, matches)
}

// matchValue reports whether one value of a multi-valued attribute matches the filter of a
// value path.
func matchValue(e filter.Expr, v any) bool {
	return filter.Match(
		filter.ValuePath{Attr: filter.Attr{Name: "values"}, Filter: e},
		map[string]any{"values": []any{v}},
	)
}

// selection resolves the attributes and excludedAttributes of a request. Names that the
// schemas don't have are left out.
func (t *ResourceType) selection(only, exclude []filter.Path) (Selection, error) {
	s := Selection{resourceType: t}
	var err error
	if only != nil {
		s.only = []filter.Path{}
	}
	if s.only, err = t.appendPaths(s.only, only); err != nil {
		return Selection{}, err
	}
	s.exclude, err = t.appendPaths(nil, exclude)
	return s, err
}

func (t *ResourceType) appendPaths(paths, add []filter.Path) ([]filter.Path, error) {
	for _, p := range add {
		found, ok := t.resolve(p.Attr)
		if !ok {
			continue
		}
		if found.attr == nil {
			for _, a := range found.all {
				paths = append(paths, filter.Path{Attr: filter.Attr{Schema: found.urn, Name: a.Name}})
			}
			continue
		}
		checked := filter.Path{Attr: found.name()}
		if p.Filter != nil {
			var err error
			if checked.Filter, err = t.checkValueFilter(found.attr, p.Filter); err != nil {
				return nil, err
			}
		}
		paths = append(paths, checked)
	}
	return paths, nil
}

// present shapes a normalized resource for a client: what the selection includes, in the
// schemas' terms, with the parts of meta and schemas that the handler supplies.
func (t *ResourceType) present(r Resource, location string, sel Selection) Resource {
	meta := map[string]any{}
	if m, ok := r["meta"].(map[string]any); ok {
		for k, v := range m {
			meta[k] = v
		}
	}
	meta["resourceType"], meta["location"] = t.Name, location
	delete(meta, "version")
	if v := etag(r.version()); v != "" {
		meta["version"] = v
	}
	common := map[string]any{"id": r["id"], "externalId": r["externalId"], "meta": meta}

	out := Resource(sel.pick("", commonAttributes, common))
	for k, v := range sel.pick("", t.Schema.Attributes, r) {
		out[k] = v
	}
	for _, e := range t.Extensions {
		values, _ := r[e.Schema.ID].(map[string]any)
		if values = sel.pick(e.Schema.ID, e.Schema.Attributes, values); len(values) > 0 {
			out[e.Schema.ID] = values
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

func (s Selection) pick(urn string, attrs []Attribute, values map[string]any) map[string]any {
	out := map[string]any{}
	for i := range attrs {
		a := &attrs[i]
		v := values[a.Name]
		if v == nil || !s.includes(urn, a, nil) {
			continue
		}
		list, ok := v.([]any)
		if !ok {
			if v = s.pickSubs(urn, a, v); v != nil {
				out[a.Name] = v
			}
			continue
		}
		picked := make([]any, 0, len(list))
		for _, v := range list {
			if s.includesValue(urn, a, v) {
				if v = s.pickSubs(urn, a, v); v != nil {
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

// pickSubs leaves out the sub-attributes of a complex value that are not included. It
// returns nil if none are left.
func (s Selection) pickSubs(urn string, a *Attribute, v any) any {
	m, ok := v.(map[string]any)
	if !ok || a.kind() != Complex {
		return v
	}
	out := map[string]any{}
	for i := range a.SubAttributes {
		sub := &a.SubAttributes[i]
		if v, ok := m[sub.Name]; ok && s.includes(urn, a, sub) {
			out[sub.Name] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// splitNames parses the names in an attributes or excludedAttributes parameter.
func splitNames(param, names string) ([]filter.Path, error) {
	if strings.TrimSpace(names) == "" {
		return nil, nil
	}
	paths, err := filter.ParsePaths(names)
	if err != nil {
		return nil, syntaxError(TypeInvalidValue, param, err)
	}
	return paths, nil
}
