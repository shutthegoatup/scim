package scim

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/shutthegoatup/scim/filter"
)

// Config configures a handler. Only ResourceTypes is needed.
type Config struct {
	// ResourceTypes are the types of resource served. The handler must be the only one to use
	// them: change them before calling [NewHandler], not after.
	ResourceTypes []ResourceType

	// BaseURL returns the URL that the handler is reached at, such as
	// https://example.com/scim/v2, from which the resources' locations are made. By default
	// it is taken from the request, which is wrong behind a proxy that changes the host or
	// path, or that ends TLS.
	BaseURL func(*http.Request) string

	// Logger logs the errors answered as a 500. It is slog.Default() if nil.
	Logger *slog.Logger

	// Sort says that every store follows Query.SortBy. If false, sorting is not advertised,
	// and requests for it are ignored.
	Sort bool

	// ETag says that every store sets meta.version and checks IfMatch. If false, versions are
	// not advertised.
	ETag bool

	// MaxBodySize limits the body of a request, a bulk request too, in bytes. The default is
	// 4 MiB.
	MaxBodySize int64
	// MaxResults limits the resources in a page, and is the size of a page when the client
	// gives none. The default is 200.
	MaxResults int
	// MaxPatchOperations limits the operations in a PATCH request. The default is 1000.
	MaxPatchOperations int
	// MaxBulkOperations limits the operations in a bulk request. The default is 1000. A
	// negative number turns bulk requests off.
	MaxBulkOperations int

	// DocumentationURI is where the host documents its SCIM service, for clients to discover.
	DocumentationURI string
	// AuthenticationSchemes tells clients how the host's middleware authenticates them.
	AuthenticationSchemes []AuthenticationScheme
}

type handler struct {
	Config
	mux *http.ServeMux
}

// NewHandler returns a handler for SCIM requests. It serves paths such as /Users and
// /ServiceProviderConfig: wrap it in [http.StripPrefix] to serve them below another path. It
// returns an error if cfg cannot be served.
//
// It does not authenticate requests. See the package's documentation for what the host must
// do.
func NewHandler(cfg Config) (http.Handler, error) {
	if err := cfg.check(); err != nil {
		return nil, fmt.Errorf("scim: %w", err)
	}
	cfg.MaxBodySize = cmp.Or(cfg.MaxBodySize, 4<<20)
	cfg.MaxResults = cmp.Or(cfg.MaxResults, 200)
	cfg.MaxPatchOperations = cmp.Or(cfg.MaxPatchOperations, 1000)
	cfg.MaxBulkOperations = cmp.Or(cfg.MaxBulkOperations, 1000)
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	cfg.ResourceTypes = slices.Clone(cfg.ResourceTypes)
	h := &handler{Config: cfg, mux: http.NewServeMux()}

	h.route("/ServiceProviderConfig", methods{"GET": h.serviceProviderConfig})
	// The path at which Microsoft's reference serves it.
	h.route("/serviceConfiguration", methods{"GET": h.serviceProviderConfig})
	h.route("/ResourceTypes", methods{"GET": h.listResourceTypes})
	h.route("/ResourceTypes/{id}", methods{"GET": h.getResourceType})
	h.route("/Schemas", methods{"GET": h.listSchemas})
	h.route("/Schemas/{id}", methods{"GET": h.getSchema})
	h.route("/Bulk", methods{"POST": h.bulk})
	for i := range h.ResourceTypes {
		t := &h.ResourceTypes[i]
		on := func(f func(http.ResponseWriter, *http.Request, *ResourceType) error) endpoint {
			return func(w http.ResponseWriter, r *http.Request) error { return f(w, r, t) }
		}
		h.route(t.Endpoint, methods{"GET": on(h.list), "POST": on(h.post)})
		h.handle("POST "+t.Endpoint+"/.search", on(h.search))
		h.route(t.Endpoint+"/{id}", methods{
			"GET": on(h.get), "PUT": on(h.put), "PATCH": on(h.patch), "DELETE": on(h.delete),
		})
	}
	unsupported := func(detail string) endpoint {
		return func(http.ResponseWriter, *http.Request) error { return notImplemented(detail) }
	}
	h.handle("/Me", unsupported("The /Me alias is not supported"))
	h.handle("/Me/", unsupported("The /Me alias is not supported"))
	h.handle("/.search", unsupported("Search one type of resource at a time, such as at /Users/.search"))
	h.handle("/", func(_ http.ResponseWriter, r *http.Request) error {
		return &Error{Status: http.StatusNotFound, Detail: "There is no endpoint " + r.URL.Path}
	})
	return h, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

type endpoint func(http.ResponseWriter, *http.Request) error

type methods map[string]endpoint

// route handles a path, with or without a slash at the end, and refuses other methods.
func (h *handler) route(path string, m methods) {
	allowed := slices.Sorted(maps.Keys(m))
	if m["GET"] != nil {
		allowed = append(allowed, "HEAD")
	}
	for _, path := range []string{path, path + "/{$}"} {
		for method, e := range m {
			h.handle(method+" "+path, e)
		}
		h.handle(path, func(w http.ResponseWriter, r *http.Request) error {
			w.Header().Set("Allow", strings.Join(allowed, ", "))
			return &Error{Status: http.StatusMethodNotAllowed, Detail: "The method " + r.Method + " is not allowed here"}
		})
	}
}

func (h *handler) handle(pattern string, e endpoint) {
	h.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, h.MaxBodySize)
		if err := e(w, r); err != nil {
			e := h.clientError(r.Context(), err)
			writeJSON(w, e.Status, e.message())
		}
	})
}

// clientError returns what the client is told of an error, and logs those it is not told of.
func (h *handler) clientError(ctx context.Context, err error) *Error {
	if e, ok := errors.AsType[*Error](err); ok && e != nil && e.Status >= 400 && e.Status < 600 {
		return e
	}
	h.Logger.ErrorContext(ctx, "scim: request failed", "error", err)
	return &Error{Status: http.StatusInternalServerError, Detail: "Internal error"}
}

func (e *Error) message() map[string]any {
	m := map[string]any{
		"schemas": []any{"urn:ietf:params:scim:api:messages:2.0:Error"},
		"status":  strconv.Itoa(e.Status),
	}
	if e.Type != "" {
		m["scimType"] = e.Type
	}
	if e.Detail != "" {
		m["detail"] = e.Detail
	}
	return m
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json")
	w.WriteHeader(status)
	// What is written came from JSON or was converted by it, and the client may have gone.
	_ = json.MarshalWrite(w, v, json.Deterministic(true))
}

func readJSON(r *http.Request) (any, error) {
	if ct := r.Header.Get("Content-Type"); ct != "" {
		t, _, err := mime.ParseMediaType(ct)
		if err != nil || t != "application/json" && t != "application/scim+json" {
			return nil, &Error{
				Status: http.StatusUnsupportedMediaType,
				Detail: "The Content-Type must be application/scim+json or application/json",
			}
		}
	}
	b, err := io.ReadAll(r.Body)
	if e, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return nil, &Error{
			Status: http.StatusRequestEntityTooLarge,
			Detail: fmt.Sprintf("The request is larger than %d bytes", e.Limit),
		}
	}
	if err != nil {
		return nil, badRequest(TypeInvalidSyntax, "The request could not be read")
	}
	v, err := decodeJSON(b)
	if err != nil {
		return nil, badRequest(TypeInvalidSyntax, "The request is not valid JSON: %v", err)
	}
	return v, nil
}

func (h *handler) baseURL(r *http.Request) string {
	if h.BaseURL != nil {
		return strings.TrimSuffix(h.BaseURL(r), "/")
	}
	u := url.URL{Scheme: "http", Host: r.Host}
	if r.TLS != nil {
		u.Scheme = "https"
	}
	// What http.StripPrefix took off is still in RequestURI.
	if full, err := url.ParseRequestURI(r.RequestURI); err == nil {
		if prefix, ok := strings.CutSuffix(full.Path, r.URL.Path); ok {
			u.Path = prefix
		}
	}
	return u.String()
}

func location(base string, t *ResourceType, id string) string {
	return base + t.Endpoint + "/" + url.PathEscape(id)
}

// result is what became of a request for one resource.
type result struct {
	status   int
	resource Resource // nil for no body
	id       string
}

// writeResult answers with a resource and its headers.
func writeResult(w http.ResponseWriter, res result) {
	if res.resource == nil {
		w.WriteHeader(res.status)
		return
	}
	meta, _ := res.resource["meta"].(map[string]any)
	if v, ok := meta["version"].(string); ok {
		w.Header().Set("ETag", v)
	}
	writeJSON(w, res.status, res.resource)
}

// change is a request to create or change a resource, sent alone or in a bulk request.
type change struct {
	resourceType *ResourceType
	base         string
	id           string
	body         any
	match        IfMatch
	selection    Selection
}

func (h *handler) get(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
	sel, _, err := t.params(r)
	if err != nil {
		return err
	}
	id := r.PathValue("id")
	stored, err := t.Store.Get(r.Context(), id, sel)
	if err != nil {
		return err
	}
	stored, err = fromStore(stored)
	if err != nil {
		return err
	}
	loc := location(h.baseURL(r), t, stored.ID())
	w.Header().Set("Location", loc)
	if tag := etag(stored.version()); tag != "" {
		w.Header().Set("ETag", tag)
		if list := r.Header.Values("If-None-Match"); len(list) > 0 && matchTag(strings.Join(list, ","), tag) {
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
	}
	writeJSON(w, http.StatusOK, t.present(stored, loc, sel))
	return nil
}

// fromStore normalizes a resource that a store returned.
func fromStore(r Resource) (Resource, error) {
	r, err := normalize(r)
	if err != nil {
		return nil, err
	}
	if r.ID() == "" {
		return nil, errors.New("the store returned a resource without an id")
	}
	return r, nil
}

func (h *handler) post(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
	return h.change(w, r, t, h.create)
}

func (h *handler) put(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
	return h.change(w, r, t, h.replace)
}

func (h *handler) patch(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
	return h.change(w, r, t, h.modify)
}

func (h *handler) delete(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
	if err := t.Store.Delete(r.Context(), r.PathValue("id"), ifMatch(r)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func ifMatch(r *http.Request) IfMatch {
	return IfMatch{strings.Join(r.Header.Values("If-Match"), ",")}
}

func (h *handler) change(
	w http.ResponseWriter, r *http.Request, t *ResourceType,
	do func(context.Context, change) (result, error),
) error {
	sel, _, err := t.params(r)
	if err != nil {
		return err
	}
	body, err := readJSON(r)
	if err != nil {
		return err
	}
	c := change{
		resourceType: t,
		base:         h.baseURL(r),
		id:           r.PathValue("id"),
		body:         body,
		match:        ifMatch(r),
		selection:    sel,
	}
	res, err := do(r.Context(), c)
	if err != nil {
		return err
	}
	w.Header().Set("Location", location(c.base, t, res.id))
	writeResult(w, res)
	return nil
}

// respond makes the answer to a change from the resource that a store returned for it.
func (c change) respond(status int, stored Resource, err error) (result, error) {
	if err != nil {
		return result{}, err
	}
	stored, err = fromStore(stored)
	if err != nil {
		return result{}, err
	}
	id := stored.ID()
	return result{status, c.resourceType.present(stored, location(c.base, c.resourceType, id), c.selection), id}, nil
}

func (h *handler) create(ctx context.Context, c change) (result, error) {
	next, err := c.resourceType.read(c.body)
	if err != nil {
		return result{}, err
	}
	next["schemas"] = c.resourceType.schemas(next)
	stored, err := c.resourceType.Store.Create(ctx, next)
	return c.respond(http.StatusCreated, stored, err)
}

func (h *handler) replace(ctx context.Context, c change) (result, error) {
	next, err := c.resourceType.read(c.body)
	if err != nil {
		return result{}, err
	}
	stored, err := c.update(ctx, func(current Resource) (Resource, error) {
		return c.resourceType.replace(current, next)
	})
	return c.respond(http.StatusOK, stored, err)
}

func (h *handler) modify(ctx context.Context, c change) (result, error) {
	t := c.resourceType
	ops, err := t.operations(c.body, h.MaxPatchOperations)
	if err != nil {
		return result{}, err
	}
	if p, ok := t.Store.(Patcher); ok {
		stored, err := p.Patch(ctx, c.id, ops, c.match)
		if err == nil && stored == nil {
			if c.selection.only == nil && c.selection.exclude == nil {
				return result{status: http.StatusNoContent, id: c.id}, nil
			}
			stored, err = t.Store.Get(ctx, c.id, c.selection)
			return c.respond(http.StatusOK, stored, err)
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			return c.respond(http.StatusOK, stored, err)
		}
	}
	stored, err := c.update(ctx, func(current Resource) (Resource, error) {
		return t.patch(current, ops)
	})
	return c.respond(http.StatusOK, stored, err)
}

// update has the store change a resource, once its version is checked.
func (c change) update(ctx context.Context, apply func(Resource) (Resource, error)) (Resource, error) {
	return c.resourceType.Store.Update(ctx, c.id, func(current Resource) (Resource, error) {
		current, err := normalize(current)
		if err != nil {
			return nil, err
		}
		if err := c.match.Check(current.version()); err != nil {
			return nil, err
		}
		return apply(current)
	})
}

// param returns a query parameter, whose name is matched without regard to case.
func param(q url.Values, name string) string {
	for _, k := range slices.Sorted(maps.Keys(q)) {
		if strings.EqualFold(k, name) {
			return q[k][0]
		}
	}
	return ""
}

// params reads the query, and from it which attributes to return.
func (t *ResourceType) params(r *http.Request) (Selection, url.Values, error) {
	// r.URL.Query leaves out what it cannot parse. A filter lost so would match everything.
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return Selection{}, nil, badRequest(TypeInvalidValue, "The URL's query is malformed")
	}
	only, err := splitNames("attributes", param(q, "attributes"))
	if err != nil {
		return Selection{}, nil, err
	}
	exclude, err := splitNames("excludedAttributes", param(q, "excludedAttributes"))
	if err != nil {
		return Selection{}, nil, err
	}
	sel, err := t.selection(only, exclude)
	return sel, q, err
}

func (h *handler) list(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
	sel, params, err := t.params(r)
	if err != nil {
		return err
	}
	m := map[string]any{}
	for _, name := range []string{"filter", "sortBy", "sortOrder", "startIndex", "count"} {
		if s := param(params, name); s != "" {
			m[name] = s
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

func (h *handler) search(w http.ResponseWriter, r *http.Request, t *ResourceType) error {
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
	return h.query(w, r, t, sel, m)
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
		more, err := splitNames(name, s)
		if err != nil {
			return nil, err
		}
		paths = append(paths, more...)
	}
	return paths, nil
}

// memberOr returns a member of a search request, or def if it is not there.
func memberOr[T any](m map[string]any, name string, def T) (T, error) {
	v, _ := member(m, name)
	if v == nil {
		return def, nil
	}
	t, ok := v.(T)
	if !ok {
		return def, badRequest(TypeInvalidValue, "%s is not of the right type", name)
	}
	return t, nil
}

// query answers a search. Its parameters are those of a SearchRequest, wherever the client
// put them.
func (h *handler) query(w http.ResponseWriter, r *http.Request, t *ResourceType, sel Selection, m map[string]any) error {
	start, err1 := memberOr[int64](m, "startIndex", 1)
	count, err2 := memberOr(m, "count", int64(h.MaxResults))
	filterText, err3 := memberOr(m, "filter", "")
	sortBy, err4 := memberOr(m, "sortBy", "")
	sortOrder, err5 := memberOr(m, "sortOrder", "")
	if err := cmp.Or(err1, err2, err3, err4, err5); err != nil {
		return err
	}
	q := Query{
		StartIndex: int(min(max(start, 1), math.MaxInt32)),
		Count:      int(min(max(count, 0), int64(h.MaxResults))),
		Selection:  sel,
	}
	var err error
	if filterText != "" {
		if q.Filter, err = t.ParseFilter(filterText); err != nil {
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
	base := h.baseURL(r)
	resources := make([]any, len(page.Resources))
	for i, res := range page.Resources {
		if res, err = fromStore(res); err != nil {
			return err
		}
		resources[i] = t.present(res, location(base, t, res.ID()), q.Selection)
	}
	writeJSON(w, http.StatusOK, listResponse(resources, page.Total, q.StartIndex))
	return nil
}

func listResponse(resources []any, total, startIndex int) map[string]any {
	return map[string]any{
		"schemas":      []any{"urn:ietf:params:scim:api:messages:2.0:ListResponse"},
		"totalResults": total,
		"startIndex":   startIndex,
		"itemsPerPage": len(resources),
		"Resources":    resources,
	}
}

func (t *ResourceType) sortBy(name string) (filter.Attr, error) {
	p, err := filter.ParsePath(name)
	if err != nil {
		return filter.Attr{}, syntaxError(TypeInvalidPath, "sortBy", err)
	}
	found, ok := t.resolve(p.Attr)
	if ok && found.attr != nil && found.sub == nil && found.attr.kind() == Complex {
		found.sub = found.attr.sub("value")
		ok = found.sub != nil
	}
	if !ok || found.attr == nil || p.Filter != nil || found.attr.hidden() || found.sub != nil && found.sub.hidden() {
		return filter.Attr{}, badRequest(TypeInvalidPath, "Resources cannot be sorted by %s", name)
	}
	return found.name(), nil
}
