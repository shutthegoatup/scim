package scim

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Config configures a handler. Only ResourceTypes is needed.
type Config struct {
	// ResourceTypes are the types of resource served. The handler must be the only one to use
	// them: change them before calling [NewHandler], not after.
	ResourceTypes []ResourceType

	// BaseURL returns the URL that the handler is reached at, such as
	// https://example.com/scim/v2, from which the resources' locations are made. By default
	// it is taken from the request, which is wrong behind a proxy that changes the host or
	// path, or that ends TLS, and lets a client choose the host by its Host header.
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
	// MaxPatchOperations limits the operations in a PATCH request, as the client sends them
	// and as a store sees them: see [Operation]. The default is 1000.
	MaxPatchOperations int
	// MaxBulkOperations limits the operations in a bulk request. If it is 0, bulk requests are
	// refused and not advertised. Middleware that authorizes by method and path sees only a
	// POST to /Bulk, whatever the operations in it do.
	MaxBulkOperations int

	// DocumentationURI is where the host documents its SCIM service, for clients to discover.
	DocumentationURI string
	// AuthenticationSchemes tells clients how the host's middleware authenticates them.
	AuthenticationSchemes []AuthenticationScheme
}

type handler struct {
	Config
	types []*resourceType // of Config.ResourceTypes
	mux   *http.ServeMux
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
		t := (*resourceType)(&h.ResourceTypes[i])
		h.types = append(h.types, t)
		on := func(f func(http.ResponseWriter, *http.Request, *resourceType) error) endpoint {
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
		return noEndpoint(r.URL.Path)
	})
	return h, nil
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The mux would redirect from a path such as //Users, but does not know what
	// http.StripPrefix took off, and would send the client elsewhere.
	p := r.URL.EscapedPath()
	if clean := path.Clean("/" + p); p != clean && p != clean+"/" {
		h.fail(w, r, noEndpoint(p))
		return
	}
	h.mux.ServeHTTP(w, r)
}

func noEndpoint(path string) error {
	return &Error{Status: http.StatusNotFound, Detail: "There is no endpoint " + path}
}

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
			h.fail(w, r, err)
		}
	})
}

func (h *handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	writeError(w, h.clientError(r.Context(), r.Method, r.URL.Path, err))
}

// clientError returns what the client is told of an error, and logs those it is not told of.
func (h *handler) clientError(ctx context.Context, method, path string, err error) *Error {
	return clientError(ctx, h.Logger.With("method", method, "path", path), err)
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

func location(base string, t *resourceType, id string) string {
	return base + t.Endpoint + "/" + url.PathEscape(id)
}

// checkID refuses an id that no store has, but that databases answer with an error.
func checkID(id string) (string, error) {
	if !utf8.ValidString(id) || strings.IndexByte(id, 0) >= 0 {
		return "", NotFound(strconv.Quote(id))
	}
	return id, nil
}
