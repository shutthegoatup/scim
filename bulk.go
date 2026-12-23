package scim

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/shutthegoatup/scim/filter"
)

const bulkIDPrefix = "bulkId:"

// bulkOperation is one operation of a bulk request.
type bulkOperation struct {
	method, bulkID, path, version string
	data                          any
	// refs are the bulkIds that data and path refer to.
	refs []string

	state    bulkState
	response map[string]any
}

type bulkState int

const (
	waiting bulkState = iota
	running
	succeeded
	failed
)

// bulkRequest runs the operations of a bulk request.
type bulkRequest struct {
	h    *handler
	base string
	// budget is one for all the operations.
	budget *budget
	ops    []*bulkOperation
	// creates has the operation that creates each bulkId, and ids the id it was given.
	creates map[string]*bulkOperation
	ids     map[string]string
	// failOnErrors is the number of errors at which to stop, or 0.
	failOnErrors int64
	errors       int64
}

func (h *handler) bulk(w http.ResponseWriter, r *http.Request) error {
	if h.MaxBulkOperations == 0 {
		return notImplemented("Bulk requests are not supported")
	}
	body, err := readJSON(r)
	if err != nil {
		return err
	}
	b := &bulkRequest{h: h, base: h.baseURL(r), budget: newBudget(), creates: map[string]*bulkOperation{}, ids: map[string]string{}}
	if err := b.read(body); err != nil {
		return err
	}
	for _, op := range b.ops {
		if b.stopped() {
			break
		}
		b.run(r.Context(), op)
	}
	responses := []any{}
	for _, op := range b.ops {
		if op.response != nil {
			responses = append(responses, op.response)
		}
	}
	// As in writeError, a detail may not be UTF-8. It must not hide what has been saved.
	content, _ := json.Marshal(map[string]any{
		"schemas":    []any{"urn:ietf:params:scim:api:messages:2.0:BulkResponse"},
		"Operations": responses,
	}, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
	write(w, http.StatusOK, content)
	return nil
}

func (b *bulkRequest) read(body any) error {
	m, err := object(body, "The request")
	if err != nil {
		return err
	}
	if b.failOnErrors, err = memberOr[int64](m, "failOnErrors", 0); err != nil {
		return err
	}
	v, _ := member(m, "Operations")
	list, ok := v.([]any)
	if !ok {
		return badRequest(TypeInvalidSyntax, "A bulk request needs a list of Operations")
	}
	if len(list) > b.h.MaxBulkOperations {
		return &Error{
			Status: http.StatusRequestEntityTooLarge,
			Detail: fmt.Sprintf("A bulk request can have at most %d operations", b.h.MaxBulkOperations),
		}
	}
	for _, v := range list {
		m, err := object(v, "An operation")
		if err != nil {
			return err
		}
		op := &bulkOperation{}
		for name, field := range map[string]*string{
			"method": &op.method, "bulkId": &op.bulkID, "path": &op.path, "version": &op.version,
		} {
			if *field, err = memberOr(m, name, ""); err != nil {
				return err
			}
		}
		op.method = strings.ToUpper(op.method)
		op.data, _ = member(m, "data")
		b.ops = append(b.ops, op)
		if op.method == http.MethodPost && op.bulkID != "" {
			if b.creates[op.bulkID] != nil {
				return badRequest(TypeInvalidValue, "The bulkId %q is there twice", op.bulkID)
			}
			b.creates[op.bulkID] = op
		}
	}
	for _, op := range b.ops {
		err := op.replaceData(func(s string) string {
			if ref, ok := strings.CutPrefix(s, bulkIDPrefix); ok {
				op.refs = append(op.refs, ref)
			}
			return s
		})
		if err != nil {
			return err
		}
		if _, id, ok := splitPath(op.path); ok {
			if ref, ok := strings.CutPrefix(id, bulkIDPrefix); ok {
				op.refs = append(op.refs, ref)
			}
		}
	}
	return nil
}

func (b *bulkRequest) stopped() bool {
	return b.failOnErrors > 0 && b.errors >= b.failOnErrors
}

// run runs an operation, once those that create what it refers to have run. It does nothing
// if the operation has run already.
func (b *bulkRequest) run(ctx context.Context, op *bulkOperation) {
	if op.state != waiting {
		return
	}
	op.state = running
	res, err := b.resolveAndDo(ctx, op)
	if err != nil && b.stopped() {
		// It was not tried, because one that it refers to was the last error allowed.
		op.state = waiting
		return
	}

	op.response = map[string]any{"method": op.method, "status": strconv.Itoa(res.status)}
	if op.bulkID != "" {
		op.response["bulkId"] = op.bulkID
	}
	if t, id, ok := b.target(op); ok {
		if res.id != "" {
			id = res.id
		}
		if id != "" {
			op.response["location"] = location(b.base, t, id)
		}
	}
	if err != nil {
		e := b.h.clientError(ctx, op.method, op.path, err)
		op.state = failed
		op.response["status"], op.response["response"] = strconv.Itoa(e.Status), e.message()
		b.errors++
		return
	}
	op.state = succeeded
	if res.version != "" {
		op.response["version"] = res.version
	}
	if op.method == http.MethodPost && op.bulkID != "" {
		b.ids[op.bulkID] = res.id
	}
}

func (b *bulkRequest) resolveAndDo(ctx context.Context, op *bulkOperation) (result, error) {
	if ctx.Err() != nil {
		return result{}, &Error{Status: http.StatusServiceUnavailable, Detail: "The request was cancelled before this operation"}
	}
	for _, ref := range op.refs {
		create := b.creates[ref]
		if create == nil {
			return result{}, badRequest(TypeInvalidValue, "No operation creates the bulkId %q", ref)
		}
		b.run(ctx, create)
		switch create.state {
		case running:
			return result{}, &Error{Status: http.StatusConflict, Detail: fmt.Sprintf("The reference to the bulkId %q is circular", ref)}
		case failed, waiting:
			return result{}, &Error{Status: http.StatusConflict, Detail: fmt.Sprintf("The resource with the bulkId %q was not created", ref)}
		}
	}
	if err := op.replaceData(b.resolve); err != nil {
		return result{}, err
	}

	t, id, ok := b.target(op)
	if !ok {
		return result{}, noEndpoint(op.path)
	}
	if _, err := checkID(id); err != nil {
		return result{}, err
	}
	c := writeRequest{
		resourceType: t, base: b.base, id: id, body: op.data, match: IfMatch{op.version}, budget: b.budget, brief: true,
		// A response has the location and version of the resource, and not the rest.
		selection: Selection{resourceType: t, only: []filter.Path{{Attr: filter.Attr{Name: "meta"}}}},
	}
	if (op.method == http.MethodPost) != (id == "") {
		return result{}, badRequest(TypeInvalidValue, "The path %s does not suit the method %s", op.path, op.method)
	}
	switch op.method {
	case http.MethodPost:
		if op.bulkID == "" {
			return result{}, badRequest(TypeInvalidValue, "The method POST needs a bulkId")
		}
		return b.h.create(ctx, c)
	case http.MethodPut:
		return b.h.replace(ctx, c)
	case http.MethodPatch:
		return b.h.modify(ctx, c)
	case http.MethodDelete:
		return result{status: http.StatusNoContent, id: id}, t.Store.Delete(ctx, id, c.match)
	}
	return result{}, badRequest(TypeInvalidValue, "The method %q is not POST, PUT, PATCH or DELETE", op.method)
}

// resolve returns the id for a reference to a bulkId, and other strings as they are.
func (b *bulkRequest) resolve(s string) string {
	if ref, ok := strings.CutPrefix(s, bulkIDPrefix); ok {
		if id, ok := b.ids[ref]; ok {
			return id
		}
	}
	return s
}

// target returns the resource type and id that an operation's path names.
func (b *bulkRequest) target(op *bulkOperation) (t *ResourceType, id string, ok bool) {
	endpoint, id, ok := splitPath(op.path)
	if !ok {
		return nil, "", false
	}
	for i := range b.h.ResourceTypes {
		if t := &b.h.ResourceTypes[i]; t.Endpoint == endpoint {
			return t, b.resolve(id), true
		}
	}
	return nil, "", false
}

// splitPath splits /Users/2819c223 into an endpoint and an id.
func splitPath(path string) (endpoint, id string, ok bool) {
	name, id, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if strings.Contains(id, "/") {
		return "", "", false
	}
	id, err := url.PathUnescape(id)
	return "/" + name, id, err == nil
}

// replaceData replaces the strings in the operation's data, and those in the filters of a
// PATCH operation's paths. It leaves the keys of objects alone unless they are such paths, and
// refuses two that become the same.
func (op *bulkOperation) replaceData(f func(string) string) error {
	op.data = replaceStrings(op.data, f)
	m, _ := op.data.(map[string]any)
	v, _ := member(m, "Operations")
	list, _ := v.([]any)
	if op.method != http.MethodPatch {
		return nil
	}
	for _, v := range list {
		m, _ := v.(map[string]any)
		for name, v := range m {
			switch path, isString := v.(string); {
			case isString && strings.EqualFold(name, "path"):
				m[name] = replaceInPath(path, f)
			case strings.EqualFold(name, "value"):
				value, _ := v.(map[string]any)
				for _, key := range sortedKeys(value) {
					path := replaceInPath(key, f)
					if path == key {
						continue
					}
					if _, ok := value[path]; ok {
						return badRequest(TypeInvalidSyntax, "The path %s is there twice", path)
					}
					value[path] = value[key]
					delete(value, key)
				}
			}
		}
	}
	return nil
}

// replaceStrings returns a copy of v with every string in it, but for the keys, replaced.
func replaceStrings(v any, f func(string) string) any {
	switch v := v.(type) {
	case string:
		return f(v)
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = replaceStrings(e, f)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = replaceStrings(e, f)
		}
		return out
	}
	return v
}

// replaceInPath replaces the values in a path's filter. It returns a path that it leaves alone,
// or that is malformed, as it was.
func replaceInPath(path string, f func(string) string) string {
	p, err := filter.ParsePath(path)
	if err != nil || p.Filter == nil {
		return path
	}
	changed := false
	p.Filter = replaceInFilter(p.Filter, func(s string) string {
		out := f(s)
		changed = changed || out != s
		return out
	})
	if !changed {
		return path
	}
	return p.String()
}

func replaceInFilter(e filter.Expr, f func(string) string) filter.Expr {
	all := func(terms []filter.Expr) []filter.Expr {
		out := make([]filter.Expr, len(terms))
		for i, t := range terms {
			out[i] = replaceInFilter(t, f)
		}
		return out
	}
	switch e := e.(type) {
	case filter.And:
		return filter.And(all(e))
	case filter.Or:
		return filter.Or(all(e))
	case filter.Not:
		return filter.Not{Expr: replaceInFilter(e.Expr, f)}
	case filter.Compare:
		if s, ok := e.Value.(string); ok {
			e.Value = f(s)
		}
		return e
	}
	return e
}
