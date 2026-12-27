package scim

import (
	"context"
	"errors"
	"net/http"
	"strings"
)

// writeRequest is a request to create or change a resource, sent alone or in a bulk request.
type writeRequest struct {
	resourceType *ResourceType
	base         string
	id           string
	body         any
	match        IfMatch
	selection    Selection
	budget       *budget
	// brief is set if the answer needs no resource.
	brief bool
}

// result is what became of a change.
type result struct {
	status   int
	id       string
	version  string
	resource Resource // nil for no body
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
	id, err := checkID(r.PathValue("id"))
	if err != nil {
		return err
	}
	if err := t.Store.Delete(r.Context(), id, ifMatch(r)); err != nil {
		return err
	}
	write(w, http.StatusNoContent, nil)
	return nil
}

func ifMatch(r *http.Request) IfMatch {
	return IfMatch{strings.Join(r.Header.Values("If-Match"), ",")}
}

func (h *handler) change(
	w http.ResponseWriter, r *http.Request, t *ResourceType,
	do func(context.Context, writeRequest) (result, error),
) error {
	sel, _, err := t.params(r)
	if err != nil {
		return err
	}
	id, err := checkID(r.PathValue("id"))
	if err != nil {
		return err
	}
	body, err := readJSON(r)
	if err != nil {
		return err
	}
	c := writeRequest{
		resourceType: t,
		base:         h.baseURL(r),
		id:           id,
		body:         body,
		match:        ifMatch(r),
		selection:    sel,
		budget:       newBudget(),
	}
	res, err := do(r.Context(), c)
	if err != nil {
		return err
	}
	loc := location(c.base, t, res.id)
	if res.resource == nil {
		w.Header().Set("Location", loc)
		write(w, res.status, nil)
		return nil
	}
	return writeJSON(w, res.status, res.resource, "Location", loc, "ETag", res.version)
}

func (h *handler) create(ctx context.Context, c writeRequest) (result, error) {
	next, err := c.resourceType.read(c.body)
	if err != nil {
		return result{}, err
	}
	stored, err := c.resourceType.Store.Create(ctx, next, c.selection)
	return h.respond(c, http.StatusCreated, stored, err)
}

func (h *handler) replace(ctx context.Context, c writeRequest) (result, error) {
	next, err := c.resourceType.read(c.body)
	if err != nil {
		return result{}, err
	}
	stored, err := c.update(ctx, true, func(current Resource) (Resource, error) {
		return c.resourceType.replace(current, next)
	})
	return h.respond(c, http.StatusOK, stored, err)
}

func (h *handler) modify(ctx context.Context, c writeRequest) (result, error) {
	t := c.resourceType
	ops, err := t.operations(c.body, h.MaxPatchOperations)
	if err != nil {
		return result{}, err
	}
	if len(ops) == 0 {
		// Such as an empty list of members to add.
		stored, err := t.Store.Get(ctx, c.id, c.selection)
		if err == nil {
			err = c.match.Check(stored.metaVersion())
		}
		return h.respond(c, http.StatusOK, stored, err)
	}
	if p, ok := t.Store.(Patcher); ok {
		stored, err := p.Patch(ctx, c.id, ops, c.match, c.selection)
		if err == nil && stored == nil {
			none := result{status: http.StatusNoContent, id: c.id}
			if c.brief || c.selection.only == nil && c.selection.exclude == nil {
				return none, nil
			}
			if stored, err = t.Store.Get(ctx, c.id, c.selection); err != nil {
				// The change is saved, so that this can only be logged.
				_ = h.clientError(ctx, http.MethodPatch, t.Endpoint+"/"+c.id, err)
				return none, nil
			}
			return h.respond(c, http.StatusOK, stored, err)
		}
		if !errors.Is(err, errors.ErrUnsupported) {
			return h.respond(c, http.StatusOK, stored, err)
		}
	}
	stored, err := c.update(ctx, false, func(current Resource) (Resource, error) {
		return t.patch(ctx, c.budget, current, ops)
	})
	return h.respond(c, http.StatusOK, stored, err)
}

// update has the store change a resource, once its version is checked.
func (c writeRequest) update(ctx context.Context, replace bool, apply func(Resource) (Resource, error)) (Resource, error) {
	// A bulk request can load a large resource many times.
	if err := c.budget.spend(ctx, 0); err != nil {
		return nil, err
	}
	checked := func(current Resource) (Resource, error) {
		current, err := normalize(current)
		if err != nil {
			return nil, err
		}
		defer c.budget.owe(size(map[string]any(current)))
		if err := c.match.Check(current.version()); err != nil {
			return nil, err
		}
		return apply(current)
	}
	return c.resourceType.Store.Update(ctx, c.id, Change{Apply: checked, Replace: replace, Selection: c.selection})
}

// respond makes the answer to a change from the resource that a store returned for it. The
// change is saved by then, so that only a mistake of the store's is still an error.
func (h *handler) respond(c writeRequest, status int, stored Resource, err error) (result, error) {
	if err != nil {
		return result{}, err
	}
	if c.brief {
		stored = Resource{"id": stored["id"], "meta": stored["meta"]}
	}
	if stored, err = fromStore(stored); err != nil {
		return result{}, err
	}
	res := result{status: status, id: stored.ID(), version: etag(stored.version())}
	if !c.brief {
		res.resource = h.present(c.base, c.resourceType, stored, c.selection)
	}
	return res, nil
}
