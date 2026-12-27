package scim

import (
	"cmp"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/shutthegoatup/scim/filter"
)

func (h *handler) get(w http.ResponseWriter, r *http.Request, t *resourceType) error {
	sel, _, err := t.params(r)
	if err != nil {
		return err
	}
	id, err := checkID(r.PathValue("id"))
	if err != nil {
		return err
	}
	stored, err := t.Store.Get(r.Context(), id, sel)
	if err != nil {
		return err
	}
	stored, err = fromStore(stored)
	if err != nil {
		return err
	}
	base := h.baseURL(r)
	loc, tag := location(base, t, stored.ID()), etag(stored.version())
	if list := r.Header.Values("If-None-Match"); tag != "" && len(list) > 0 && matchTag(strings.Join(list, ","), tag) {
		w.Header().Set("Location", loc)
		w.Header().Set("ETag", tag)
		write(w, http.StatusNotModified, nil)
		return nil
	}
	return writeJSON(w, http.StatusOK, h.present(base, t, stored, sel), "Location", loc, "ETag", tag)
}

func (h *handler) list(w http.ResponseWriter, r *http.Request, t *resourceType) error {
	sel, params, err := t.params(r)
	if err != nil {
		return err
	}
	m := map[string]any{}
	switch values := param(params, "filter"); len(values) {
	case 0:
	case 1:
		m["filter"] = values[0]
	default:
		return badRequest(TypeInvalidFilter, "The query has more than one filter")
	}
	for _, name := range []string{"sortBy", "sortOrder", "startIndex", "count"} {
		if values := param(params, name); len(values) > 0 && values[0] != "" {
			m[name] = values[0]
		}
	}
	for _, name := range []string{"startIndex", "count"} {
		if s, ok := m[name].(string); ok {
			if m[name], err = strconv.ParseInt(s, 10, 64); err != nil {
				return badRequest(TypeInvalidValue, "%s is not a whole number", name)
			}
		}
	}
	return h.query(w, r, t, sel, m)
}

func (h *handler) search(w http.ResponseWriter, r *http.Request, t *resourceType) error {
	body, err := readJSON(r)
	if err != nil {
		return err
	}
	m, err := object(body, "The request")
	if err != nil {
		return err
	}
	only, err := memberNames(m, "attributes")
	if err != nil {
		return err
	}
	exclude, err := memberNames(m, "excludedAttributes")
	if err != nil {
		return err
	}
	sel, err := t.selection(only, exclude)
	if err != nil {
		return err
	}
	filters := 0
	for key := range m {
		if strings.EqualFold(key, "filter") {
			filters++
		}
	}
	if filters > 1 {
		return badRequest(TypeInvalidFilter, "The request has more than one filter")
	}
	return h.query(w, r, t, sel, m)
}

// query answers a search. Its parameters are those of a SearchRequest, wherever the client
// put them.
func (h *handler) query(w http.ResponseWriter, r *http.Request, t *resourceType, sel Selection, m map[string]any) error {
	start, err1 := memberOr[int64](m, "startIndex", 1)
	count, err2 := memberOr(m, "count", int64(h.MaxResults))
	sortBy, err3 := memberOr(m, "sortBy", "")
	sortOrder, err4 := memberOr(m, "sortOrder", "")
	if err := cmp.Or(err1, err2, err3, err4); err != nil {
		return err
	}
	q := Query{
		StartIndex: int(min(max(start, 1), math.MaxInt)),
		Count:      int(min(max(count, 0), int64(h.MaxResults))),
		Selection:  sel,
	}
	var err error
	// An empty filter is a mistake in making one, and must not give the client everyone.
	if v, ok := member(m, "filter"); ok {
		text, ok := v.(string)
		if !ok {
			return badRequest(TypeInvalidFilter, "The filter is not a string")
		}
		if q.Filter, err = t.parseFilter(text); err != nil {
			return err
		}
	}
	if h.Sort && sortBy != "" {
		if q.SortBy, err = t.sortBy(sortBy); err != nil {
			return err
		}
		q.Descending = strings.EqualFold(sortOrder, "descending")
	}

	page, err := t.Store.List(r.Context(), q)
	if err != nil {
		return err
	}
	base, b := h.baseURL(r), newBudget()
	resources := make([]any, len(page.Resources))
	for i, res := range page.Resources {
		if res, err = fromStore(res); err != nil {
			return err
		}
		if err := b.spend(r.Context(), q.Selection.terms()*size(map[string]any(res))); err != nil {
			return err
		}
		resources[i] = h.present(base, t, res, q.Selection)
	}
	return writeJSON(w, http.StatusOK, listResponse(resources, page.Total, q.StartIndex))
}

// memberNames reads a list of attributes' names from a search request.
func memberNames(m map[string]any, name string) ([]filter.Path, error) {
	v, _ := member(m, name)
	list, ok := v.([]any)
	if !ok && v != nil {
		return nil, badRequest(TypeInvalidValue, "%s is not a list", name)
	}
	var paths []filter.Path
	for _, v := range list {
		s, ok := v.(string)
		if !ok {
			return nil, badRequest(TypeInvalidValue, "%s is not a list of strings", name)
		}
		var err error
		if paths, err = appendNames(paths, name, s); err != nil {
			return nil, err
		}
	}
	return paths, nil
}

func (t *resourceType) sortBy(name string) (filter.Attr, error) {
	p, err := filter.ParsePath(name)
	if err != nil {
		return filter.Attr{}, syntaxError(TypeInvalidPath, "sortBy", err)
	}
	found, ok := t.resolve(p.Attr)
	if ok && found.attr != nil && found.sub == nil && found.attr.kind() == Complex {
		found.sub = found.attr.sub("value")
		ok = found.sub != nil
	}
	if !ok || found.attr == nil || p.Filter != nil || !found.searchable() {
		return filter.Attr{}, badRequest(TypeInvalidPath, "Resources cannot be sorted by %s", name)
	}
	return found.name(), nil
}

// params reads the query, and from it which attributes to return.
func (t *resourceType) params(r *http.Request) (Selection, url.Values, error) {
	// r.URL.Query leaves out what it cannot parse. A filter lost so would match everything.
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return Selection{}, nil, badRequest(TypeInvalidValue, "The URL's query is malformed")
	}
	var only, exclude []filter.Path
	for name, paths := range map[string]*[]filter.Path{"attributes": &only, "excludedAttributes": &exclude} {
		for _, names := range param(q, name) {
			if *paths, err = appendNames(*paths, name, names); err != nil {
				return Selection{}, nil, err
			}
		}
	}
	sel, err := t.selection(only, exclude)
	return sel, q, err
}

// param returns the values of a query parameter, whose name is matched without regard to case.
func param(q url.Values, name string) []string {
	var values []string
	for _, k := range slices.Sorted(maps.Keys(q)) {
		if strings.EqualFold(k, name) {
			values = append(values, q[k]...)
		}
	}
	return values
}
