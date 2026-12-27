package scim_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

// saving is a store that calls a function whenever it has saved something.
type saving struct {
	scimtest.Store
	saved func()
}

func (s *saving) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	defer s.saved()
	return s.Store.Create(ctx, r, sel)
}

func (s *saving) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	defer s.saved()
	return s.Store.Update(ctx, id, change)
}

// titles is a Patcher that takes every operation to set the title.
type titles struct {
	*saving
	returns bool
	get     error
}

func (p *titles) Patch(ctx context.Context, id string, ops []scim.Operation, _ scim.IfMatch, sel scim.Selection) (scim.Resource, error) {
	r, err := p.Update(ctx, id, scim.Change{Selection: sel, Apply: func(current scim.Resource) (scim.Resource, error) {
		next := maps.Clone(current)
		next["title"] = ops[0].Value
		return next, nil
	}})
	if !p.returns {
		r = nil
	}
	return r, err
}

func (p *titles) Get(ctx context.Context, id string, sel scim.Selection) (scim.Resource, error) {
	if p.get != nil {
		return nil, p.get
	}
	return p.saving.Get(ctx, id, sel)
}

func usersIn(t *testing.T, store scim.Store, log *bytes.Buffer) http.Handler {
	return newHandler(t, scim.Config{
		MaxBulkOperations: 10, Logger: slog.New(slog.NewTextHandler(log, nil)), ResourceTypes: []scim.ResourceType{resources.Users(store)},
	})
}

// savingStores returns a store of each kind that a change can go through.
func savingStores(saved func()) map[string]scim.Store {
	return map[string]scim.Store{
		"Update":                            &saving{saved: saved},
		"Patcher":                           &titles{saving: &saving{saved: saved}},
		"Patcher that returns the resource": &titles{saving: &saving{saved: saved}, returns: true},
	}
}

// TestSavedIsNotRefused checks that a request refused for the work of its answer has changed
// nothing.
func TestSavedIsNotRefused(t *testing.T) {
	filters := func(n int) string { return url.QueryEscape(repeat(n, object(`emails[value eq "%d"]`))) }
	user := `{"userName": "u", "title": "%s", "emails": [` + repeat(100, object(`{"value": "%d"}`)) + `]}`
	for name, store := range savingStores(func() {}) {
		t.Run(name, func(t *testing.T) {
			h := usersIn(t, store, &bytes.Buffer{})
			path := create(t, h, "/Users", user)
			versions := func() string {
				return fmt.Sprint(must(t, h, 200, "GET", "/Users?attributes=meta.version", "")["Resources"])
			}
			n := 0
			for _, query := range []struct {
				text string
				ok   bool
			}{
				{"", true},
				{"?attributes=title", true},
				{"?attributes=" + filters(3), true},
				{"?excludedAttributes=" + filters(3), true},
				{"?attributes=" + filters(250), false},
				{"?excludedAttributes=" + filters(250), false},
				{"?attributes=" + filters(125) + "&excludedAttributes=" + filters(125), false},
				{"?attributes=" + url.QueryEscape(`emails[`+strings.Repeat(`value eq "x" or `, 200)+`value eq "1"]`), false},
			} {
				for _, request := range []struct{ method, path, body string }{
					{"POST", "/Users", user},
					{"PUT", path, user},
					{"PATCH", path, patchOps(`{"op": "replace", "path": "title", "value": "%s"}`)},
				} {
					n++
					before := versions()
					body := strings.Replace(request.body, "%s", fmt.Sprint(n), 1)
					if query.ok {
						if w := send(t, h, request.method, request.path+query.text, body); w.Code >= 300 {
							t.Errorf("%s%.80s: status %d\n%.300s", request.method, query.text, w.Code, w.Body)
						}
					} else {
						refuse(t, h, 400, "tooMany", request.method, request.path+query.text, body)
					}
					if saved := versions() != before; saved != query.ok {
						t.Errorf("%s%.80s: saved is %v", request.method, query.text, saved)
					}
				}
			}
		})
	}
}

// TestCancelledOnceSaved has clients that go away when their change is saved. Middleware may
// still note the status.
func TestCancelledOnceSaved(t *testing.T) {
	var cancel func()
	for name, store := range savingStores(func() { cancel() }) {
		t.Run(name, func(t *testing.T) {
			h := usersIn(t, store, &bytes.Buffer{})
			run := func(method, path, body string) *httptest.ResponseRecorder {
				var ctx context.Context
				ctx, cancel = context.WithCancel(t.Context())
				defer cancel()
				return serve(h, httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body)))
			}
			w := run("POST", "/Users", `{"userName": "u"}`)
			if w.Code != 201 {
				t.Fatalf("POST: status %d\n%s", w.Code, w.Body)
			}
			path := "/Users/" + fmt.Sprint(decodeObject(t, w.Body.String())["id"])
			patch := patchOps(`{"op": "replace", "path": "title", "value": "T"}`)
			for _, query := range []string{"", "?attributes=title"} {
				if w := run("PUT", path+query, `{"userName": "u"}`); w.Code != 200 {
					t.Errorf("PUT%s: status %d\n%s", query, w.Code, w.Body)
				}
				if w := run("PATCH", path+query, patch); w.Code != 200 && w.Code != 204 {
					t.Errorf("PATCH%s: status %d\n%s", query, w.Code, w.Body)
				}
			}

			op := `{"method": "PATCH", "path": "` + path + `", "data": ` + patch + `}`
			w = run("POST", "/Bulk", `{"Operations": [`+op+`, `+op+`, {"method": "DELETE", "path": "`+path+`"}]}`)
			if w.Code != 200 {
				t.Fatalf("POST /Bulk: status %d\n%s", w.Code, w.Body)
			}
			var got []string
			for _, op := range decodeObject(t, w.Body.String())["Operations"].([]any) {
				got = append(got, fmt.Sprint(op.(map[string]any)["status"]))
			}
			if got[0] != "200" && got[0] != "204" || got[1] != "503" || got[2] != "503" {
				t.Errorf("the operations' statuses are %v, want 503 for those after the first", got)
			}
			must(t, h, 200, "GET", path, "")
		})
	}
}

// TestSavedButNotRead has a Patcher whose resource cannot be read once it is saved.
func TestSavedButNotRead(t *testing.T) {
	var log bytes.Buffer
	store := &titles{saving: &saving{saved: func() {}}}
	h := usersIn(t, store, &log)
	path := create(t, h, "/Users", `{"userName": "u"}`)
	patch := patchOps(`{"op": "replace", "path": "title", "value": "T"}`)

	store.get = scim.NotFound("u")
	must(t, h, 204, "PATCH", path+"?attributes=title", patch)
	if log.Len() > 0 {
		t.Errorf("logged %s", &log)
	}
	store.get = errors.New("connection reset")
	must(t, h, 204, "PATCH", path+"?attributes=title", patch)
	if !strings.Contains(log.String(), "connection reset") {
		t.Errorf("the log has %q", &log)
	}
}

// TestBulkDetailThatIsNotUTF8 checks that one operation's error does not hide what became of
// the others.
func TestBulkDetailThatIsNotUTF8(t *testing.T) {
	store := &patcher{Store: newStore(), err: &scim.Error{Status: 400, Detail: "caf\xe9"}}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	ops := sendBulk(t, h, `{"Operations": [
		{"method": "POST", "path": "/Groups", "bulkId": "g", "data": {"displayName": "G"}},
		{"method": "PATCH", "path": "/Groups/bulkId:g", "data": {"Operations": [{"op": "add", "path": "externalId", "value": "x"}]}}]}`)
	if got := statuses(ops); got != "201 400" {
		t.Errorf("statuses %s", got)
	}
}
