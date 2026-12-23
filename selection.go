package scim

import (
	"maps"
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

// valueFilter returns the test for the values of a multi-valued attribute that pass the filters
// the client put in the attribute's name, as in attributes=emails[type eq "work"]. It is nil if
// they all do.
func (s Selection) valueFilter(urn string, a *Attribute) func(v any) bool {
	if a.Returned == ReturnedAlways {
		return nil
	}
	matchers := func(paths []filter.Path) (tests []func(v any) bool, all bool) {
		for _, p := range paths {
			switch {
			case p.Schema != urn || p.Name != a.Name:
			case p.Filter == nil:
				all = true
			default:
				tests = append(tests, valueMatcher(p.Filter))
			}
		}
		return tests, all
	}
	matches := func(tests []func(v any) bool, v any) bool {
		return slices.ContainsFunc(tests, func(test func(v any) bool) bool { return test(v) })
	}
	only, all := matchers(s.only)
	all = all || s.only == nil
	// A path to a sub-attribute excludes no whole value.
	exclude, _ := matchers(slices.DeleteFunc(slices.Clone(s.exclude), func(p filter.Path) bool { return p.Sub != "" }))
	if all && exclude == nil {
		return nil
	}
	return func(v any) bool { return (all || matches(only, v)) && !matches(exclude, v) }
}

// maxNames limits the names in each of attributes and excludedAttributes. The User and its
// extension have about a hundred, sub-attributes too.
const maxNames = 1000

// maxTerms limits the comparisons in the filters of attributes and excludedAttributes. An
// answer must stay cheap to make, because a change is saved by then and cannot be refused.
const maxTerms = 10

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
	if s.exclude, err = t.appendPaths(nil, exclude); err != nil {
		return Selection{}, err
	}
	if s.terms() > maxTerms {
		return Selection{}, badRequest(TypeTooMany, "The filters in attributes and excludedAttributes can have at most %d comparisons", maxTerms)
	}
	return s, nil
}

// terms counts the comparisons that the selection makes with each value of a list.
func (s Selection) terms() int {
	n := 0
	for _, p := range slices.Concat(s.only, s.exclude) {
		if p.Filter != nil {
			n += terms(p.Filter)
		}
	}
	return n
}

func (t *ResourceType) appendPaths(paths, add []filter.Path) ([]filter.Path, error) {
	seen := map[string]bool{}
	include := func(p filter.Path) {
		if s := p.String(); !seen[s] {
			seen[s] = true
			paths = append(paths, p)
		}
	}
	for _, p := range add {
		found, ok := t.resolve(p.Attr)
		if !ok {
			continue
		}
		if found.attr == nil {
			for _, a := range found.all {
				include(filter.Path{Attr: filter.Attr{Schema: found.urn, Name: a.Name}})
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
		include(checked)
	}
	return paths, nil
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

type presenter struct {
	h         *handler
	base      string
	selection Selection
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

// appendNames parses the names in an attributes or excludedAttributes parameter.
func appendNames(paths []filter.Path, param, names string) ([]filter.Path, error) {
	if strings.TrimSpace(names) == "" {
		return paths, nil
	}
	more, err := filter.ParsePaths(names)
	if err != nil {
		return nil, syntaxError(TypeInvalidValue, param, err)
	}
	if paths = append(paths, more...); len(paths) > maxNames {
		return nil, badRequest(TypeInvalidValue, "%s can have at most %d names", param, maxNames)
	}
	return paths, nil
}
