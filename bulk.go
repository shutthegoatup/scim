package scim

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	ops  []*bulkOperation
	// creates has the operation that creates each bulkId, and ids the id it was given.
	creates map[string]*bulkOperation
	ids     map[string]string
	// failOnErrors is the number of errors at which to stop, or 0.
	failOnErrors int64
	errors       int64
}

func (h *handler) bulk(w http.ResponseWriter, r *http.Request) error {
	if h.MaxBulkOperations < 0 {
		return notImplemented("Bulk requests are not supported")
	}
	body, err := readJSON(r)
	if err != nil {
		return err
	}
	b := &bulkRequest{h: h, base: h.baseURL(r), creates: map[string]*bulkOperation{}, ids: map[string]string{}}
	if err := b.read(body); err != nil {
		return err
	}
	for _, op := range b.ops {
		if b.stopped() || r.Context().Err() != nil {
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
	writeJSON(w, http.StatusOK, map[string]any{
		"schemas":    []any{"urn:ietf:params:scim:api:messages:2.0:BulkResponse"},
		"Operations": responses,
	})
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
		op.data = replaceStrings(op.data, func(s string) string {
			if ref, ok := strings.CutPrefix(s, bulkIDPrefix); ok {
				op.refs = append(op.refs, ref)
			}
			return s
		})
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
		e := b.h.clientError(ctx, err)
		op.state = failed
		op.response["status"], op.response["response"] = strconv.Itoa(e.Status), e.message()
		b.errors++
		return
	}
	op.state = succeeded
	if meta, _ := res.resource["meta"].(map[string]any); meta["version"] != nil {
		op.response["version"] = meta["version"]
	}
	if op.method == http.MethodPost && op.bulkID != "" {
		b.ids[op.bulkID] = res.id
	}
}

func (b *bulkRequest) resolveAndDo(ctx context.Context, op *bulkOperation) (result, error) {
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
	data := replaceStrings(op.data, b.resolve)

	t, id, ok := b.target(op)
	if !ok {
		return result{}, &Error{Status: http.StatusNotFound, Detail: "There is no endpoint " + op.path}
	}
	c := change{resourceType: t, base: b.base, id: id, body: data, match: IfMatch{op.version}, selection: Selection{resourceType: t}}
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

// replaceStrings returns v with every string in it, but for the keys, replaced.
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
