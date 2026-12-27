package scim_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

// TestResponseThatIsNotJSON checks that the status is not sent before the body is known to
// be good.
func TestResponseThatIsNotJSON(t *testing.T) {
	var log bytes.Buffer
	store := failing{resource: scim.Resource{"id": "1", "userName": "a\xff"}}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, Logger: slog.New(slog.NewTextHandler(&log, nil)), ResourceTypes: []scim.ResourceType{resources.Users(store)}})
	for _, r := range [][3]string{
		{"GET", "/Users/1", ""},
		{"GET", "/Users", ""},
		{"POST", "/Users", `{"userName": "a"}`},
		{"PATCH", "/Users/1", patchOps(`{"op": "replace", "path": "title", "value": "x"}`)},
	} {
		log.Reset()
		w := send(t, h, r[0], r[1], r[2])
		if w.Code != 500 || w.Header().Get("Location") != "" || decodeObject(t, w.Body.String())["detail"] != "Internal error" {
			t.Errorf("%s %s: status %d, %v\n%s", r[0], r[1], w.Code, w.Header(), w.Body)
		}
		if got := log.String(); !strings.Contains(got, "method="+r[0]+" path="+r[1]) || !strings.Contains(got, "UTF-8") {
			t.Errorf("%s %s logged %q", r[0], r[1], got)
		}
	}

	store.resource["id"] = "\xff"
	store.resource["userName"] = "a"
	h = newHandler(t, scim.Config{MaxBulkOperations: 10, Logger: slog.New(slog.NewTextHandler(&log, nil)), ResourceTypes: []scim.ResourceType{resources.Users(store)}})
	w := send(t, h, "POST", "/Bulk", `{"Operations": [{"method": "POST", "path": "/Users", "bulkId": "a", "data": {"userName": "a"}}]}`)
	if w.Code != 200 && w.Code != 500 || len(decodeObject(t, w.Body.String())) == 0 {
		t.Errorf("bulk: status %d\n%s", w.Code, w.Body)
	}

	// An error may repeat what the client sent, whatever it was.
	w = httptest.NewRecorder()
	scim.WriteError(w, &scim.Error{Status: 400, Detail: "a\xff"})
	if got := decodeObject(t, w.Body.String())["detail"]; w.Code != 400 || got != "a�" {
		t.Errorf("status %d, detail %q", w.Code, got)
	}
}

func TestWriteError(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))

	w := httptest.NewRecorder()
	w.Header().Set("WWW-Authenticate", "Bearer")
	scim.WriteError(w, fmt.Errorf("checking the token: %w", &scim.Error{Status: 401, Detail: "The token has expired"}))
	const want = `{"detail":"The token has expired","schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"status":"401"}`
	if w.Code != 401 || w.Body.String() != want || w.Header().Get("Content-Type") != "application/scim+json" || w.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Errorf("status %d, %v\n%s", w.Code, w.Header(), w.Body)
	}
	if log.Len() > 0 {
		t.Errorf("logged %s", &log)
	}

	w = httptest.NewRecorder()
	scim.WriteError(w, errors.New("password=hunter2"))
	if w.Code != 500 || strings.Contains(w.Body.String(), "hunter2") || !strings.Contains(log.String(), "hunter2") {
		t.Errorf("status %d\n%s\nlogged %s", w.Code, w.Body, &log)
	}
}

func TestDefaultLogger(t *testing.T) {
	var log bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Users(failing{err: errors.New("lost connection")})}})
	refuse(t, h, 500, "", "GET", "/Users/1", "")
	if !strings.Contains(log.String(), "lost connection") {
		t.Errorf("logged %q", &log)
	}
}

func TestResponseHeaders(t *testing.T) {
	h := newServer(t)
	path := create(t, h, "/Users", `{"userName": "a"}`)
	for _, query := range []string{"", "?attributes=userName", "?excludedAttributes=meta"} {
		for _, r := range [][3]string{
			{"GET", path, ""},
			{"PUT", path, `{"userName": "a", "title": "` + query + `"}`},
			{"PATCH", path, patchOps(`{"op": "replace", "path": "nickName", "value": "` + query + `"}`)},
			{"POST", "/Users", `{"userName": "b` + strings.TrimPrefix(query, "?") + `"}`},
		} {
			w := send(t, h, r[0], r[1]+query, r[2])
			if w.Header().Get("ETag") == "" || w.Header().Get("Location") == "" {
				t.Errorf("%s %s: status %d, headers %v", r[0], query, w.Code, w.Header())
			}
		}
	}
	version := send(t, h, "GET", path, "").Header().Get("ETag")
	for _, r := range [][2]string{{"GET", path}, {"GET", "/Users"}, {"GET", "/none"}, {"GET", "/Schemas"}, {"DELETE", path}} {
		if got := send(t, h, r[0], r[1], "").Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%v: Cache-Control is %q", r, got)
		}
	}
	path = create(t, h, "/Users", `{"userName": "a"}`)
	w := send(t, h, "GET", path, "", "If-None-Match", send(t, h, "GET", path, "").Header().Get("ETag"))
	if w.Code != 304 || w.Header().Get("Cache-Control") != "no-store" || version == "" {
		t.Errorf("status %d, headers %v", w.Code, w.Header())
	}
}

// TestPathsAreNotRedirected checks that the mux does not send clients to a path outside the
// prefix that the host has taken off.
func TestPathsAreNotRedirected(t *testing.T) {
	h := http.StripPrefix("/scim/v2", newServer(t))
	for _, path := range []string{"/scim/v2//Users", "/scim/v2/./Users", "/scim/v2/x/../Users", "/scim/v2"} {
		if w := send(t, h, "GET", path, ""); w.Code != 404 || w.Header().Get("Location") != "" {
			t.Errorf("%s: status %d, Location %q", path, w.Code, w.Header().Get("Location"))
		}
	}
	must(t, h, 200, "GET", "/scim/v2/Users", "")
	// An id may have a slash in it.
	refuse(t, h, 404, "", "GET", "/scim/v2/Users/a%2F%2Fb", "")
}

func TestReferences(t *testing.T) {
	const both = `{"displayName": "G", "members": [{"value": "a b", "type": "User"}, {"value": "2", "type": "group"}, {"value": "3"}, {"value": "4", "type": "Device"}]}`
	refs := func(r map[string]any, name string) string {
		var out []string
		list, _ := r[name].([]any)
		for _, m := range list {
			out = append(out, fmt.Sprint(m.(map[string]any)["$ref"]))
		}
		return strings.Join(out, " ")
	}
	h := newHandler(t, scim.Config{BaseURL: func(*http.Request) string { return "https://example.com/v2" }, ResourceTypes: resourceTypes()})
	if got, want := refs(must(t, h, 201, "POST", "/Groups", both), "members"),
		"https://example.com/v2/Users/a%20b https://example.com/v2/Groups/2 <nil> <nil>"; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	h = newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Groups(newStore())}})
	if got, want := refs(must(t, h, 201, "POST", "/Groups", both), "members"),
		"<nil> http://example.com/Groups/2 http://example.com/Groups/3 <nil>"; got != want {
		t.Errorf("only groups: got  %s\nwant %s", got, want)
	}

	user := scim.Resource{"id": "1", "userName": "a", "groups": []any{
		map[string]any{"value": "g", "type": "direct"}, map[string]any{"value": "h", "$ref": "https://elsewhere.example/h"}}}
	h = newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Users(failing{resource: user}), resources.Groups(newStore())}})
	if got, want := refs(must(t, h, 200, "GET", "/Users/1", ""), "groups"), "http://example.com/Groups/g https://elsewhere.example/h"; got != want {
		t.Errorf("groups: got  %s\nwant %s", got, want)
	}
	equal(t, must(t, h, 200, "GET", "/Users/1?attributes=groups.value", ""), `{"groups": [{"value": "g"}, {"value": "h"}]}`)
	equal(t, must(t, h, 200, "GET", "/Users/1?attributes=groups.$ref", ""),
		`{"groups": [{"$ref": "http://example.com/Groups/g"}, {"$ref": "https://elsewhere.example/h"}]}`)
	h = newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Users(failing{resource: user})}})
	if got, want := refs(must(t, h, 200, "GET", "/Users/1", ""), "groups"), "<nil> https://elsewhere.example/h"; got != want {
		t.Errorf("without groups: got  %s\nwant %s", got, want)
	}

	refuse(t, h, 400, "invalidFilter", "GET", "/Users?filter="+`groups.$ref+eq+"x"`, "")
	refuse(t, h, 400, "mutability", "PATCH", "/Users/1", patchOps(`{"op": "add", "path": "`+enterprise+`:manager.$ref", "value": "x"}`))
}

// structs is a store which keeps users as the package's structs, and so has nothing that it
// has no field for.
type structs struct {
	scimtest.Store
	t       *testing.T
	unequal int
}

func (s *structs) convert(r scim.Resource) scim.Resource {
	var u struct {
		resources.User
		Enterprise resources.EnterpriseUser `json:"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User,omitzero"`
		Meta       any                      `json:"meta,omitzero"`
	}
	if r["schemas"] != nil {
		s.t.Errorf("the store was given schemas: %v", r)
	}
	if err := r.Decode(&u); err != nil {
		s.t.Error(err)
	}
	out, err := scim.NewResource(u)
	if err != nil {
		s.t.Error(err)
	}
	return out
}

func (s *structs) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	return s.Store.Create(ctx, s.convert(r), sel)
}

func (s *structs) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	apply := change.Apply
	change.Apply = func(current scim.Resource) (scim.Resource, error) {
		next, err := apply(s.convert(current))
		if err == nil && !next.Equal(s.convert(current)) {
			s.unequal++
		}
		return next, err
	}
	return s.Store.Update(ctx, id, change)
}

func TestNoChangeIsEqual(t *testing.T) {
	const body = `{"userName": "a", "active": true, "emails": [{"value": "a@example.com", "primary": false}, {"value": "b@example.com"}],
		"` + enterprise + `": {"manager": {"value": "1"}}}`
	store := &structs{t: t}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Users(store)}})
	path := create(t, h, "/Users", body)
	want := must(t, h, 200, "GET", path, "")
	for method, body := range map[string]string{
		"PUT":   body,
		"PATCH": patchOps(`{"op": "replace", "path": "active", "value": true}, {"op": "add", "path": "emails", "value": {"value": "b@example.com"}}`),
	} {
		if got := must(t, h, 200, method, path, body); !reflect.DeepEqual(got, want) {
			t.Errorf("%s changed\n%v\nto\n%v", method, want, got)
		}
	}
	if store.unequal > 0 {
		t.Errorf("%d changes to the same were not Equal", store.unequal)
	}
	if e := want["emails"].([]any)[0].(map[string]any); e["primary"] != false {
		t.Errorf("primary false became %v", e["primary"])
	}
}

// TestMembersOfStruct checks that a store can tell clients that a group has no members, or
// that it did not load them.
func TestMembersOfStruct(t *testing.T) {
	for want, members := range map[string][]resources.Member{`{"displayName": "G"}`: nil, `{"displayName": "G", "members": []}`: {}} {
		r, err := scim.NewResource(struct {
			resources.Group
			ID string `json:"id"`
		}{resources.Group{DisplayName: "G", Members: members}, "1"})
		if err != nil {
			t.Fatal(err)
		}
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Groups(failing{resource: r})}})
		equal(t, must(t, h, 200, "GET", "/Groups/1", ""), want)
	}
}

// selecting keeps the selections that a store is given.
type selecting struct {
	scimtest.Store
	members map[string]bool
	patches bool
}

func (s *selecting) note(call string, sel scim.Selection) {
	s.members[call] = sel.Includes("members")
}

func (s *selecting) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	s.note("Create", sel)
	return s.Store.Create(ctx, r, sel)
}

func (s *selecting) Get(ctx context.Context, id string, sel scim.Selection) (scim.Resource, error) {
	s.note("Get", sel)
	return s.Store.Get(ctx, id, sel)
}

func (s *selecting) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	s.note("Update", change.Selection)
	return s.Store.Update(ctx, id, change)
}

func (s *selecting) Patch(_ context.Context, _ string, _ []scim.Operation, _ scim.IfMatch, sel scim.Selection) (scim.Resource, error) {
	s.note("Patch", sel)
	if s.patches {
		return nil, nil
	}
	return nil, errors.ErrUnsupported
}

func TestStoresGetTheSelection(t *testing.T) {
	store := &selecting{members: map[string]bool{}}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	path := create(t, h, "/Groups", `{"displayName": "G", "members": ["a"]}`)
	group := `{"displayName": "G", "members": ["a", "b"]}`
	op := patchOps(`{"op": "add", "path": "members", "value": "c"}`)
	all := map[string]bool{"Create": true, "Get": true, "Update": true, "Patch": true}
	none := map[string]bool{"Create": false, "Get": false, "Update": false, "Patch": false}
	for query, want := range map[string]map[string]bool{"": all, "?excludedAttributes=members": none, "?attributes=displayName": none} {
		clear(store.members)
		must(t, h, 201, "POST", "/Groups"+query, group)
		must(t, h, 200, "GET", path+query, "")
		must(t, h, 200, "PUT", path+query, group)
		must(t, h, 200, "PATCH", path+query, op)
		if !reflect.DeepEqual(store.members, want) {
			t.Errorf("%q: got %v, want %v", query, store.members, want)
		}
	}
	// Nor does a Patcher that returns nothing get to choose.
	reads := &selecting{members: map[string]bool{}, patches: true}
	h2 := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Groups(reads)}})
	other := create(t, h2, "/Groups", group)
	must(t, h2, 200, "PATCH", other+"?attributes=displayName", op)
	if reads.members["Get"] {
		t.Error("Get after a Patch was asked for the members")
	}

	// A bulk response has nothing of the resources.
	clear(store.members)
	must(t, h, 200, "POST", "/Bulk", `{"Operations": [
		{"method": "POST", "path": "/Groups", "bulkId": "g", "data": `+group+`},
		{"method": "PATCH", "path": "`+path+`", "data": `+op+`}]}`)
	if want := map[string]bool{"Create": false, "Update": false, "Patch": false}; !reflect.DeepEqual(store.members, want) {
		t.Errorf("bulk: got %v, want %v", store.members, want)
	}
}

func TestBulkIsOffByDefault(t *testing.T) {
	h := newHandler(t, scim.Config{ResourceTypes: resourceTypes()})
	refuse(t, h, 501, "", "POST", "/Bulk", `{"Operations": []}`)
	if _, err := scim.NewHandler(scim.Config{MaxBulkOperations: -1, ResourceTypes: resourceTypes()}); err == nil {
		t.Error("a negative limit was accepted")
	}
}

// TestPatchOfNothing checks that operations which come to nothing are a read, for which a
// Patcher need not be ready.
func TestPatchOfNothing(t *testing.T) {
	store := &patcher{Store: newStore()}
	h := newHandler(t, scim.Config{ETag: true, ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	path := create(t, h, "/Groups", fullGroup)
	nothing := patchOps(`{"op": "add", "path": "members", "value": []}, {"op": "replace", "value": {"id": "x"}}`)
	want := must(t, h, 200, "GET", path, "")
	if got := must(t, h, 200, "PATCH", path, nothing); !reflect.DeepEqual(got, want) || store.ops != nil {
		t.Errorf("got %v, and the operations %v", got, store.ops)
	}
	refuse(t, h, 412, "", "PATCH", path, nothing, "If-Match", `"x"`)
	must(t, h, 200, "PATCH", path, nothing, "If-Match", fmt.Sprint(want["meta"].(map[string]any)["version"]))
	refuse(t, h, 404, "", "PATCH", "/Groups/none", nothing)
}

func TestOperationDecode(t *testing.T) {
	store := &patcher{}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	must(t, h, 204, "PATCH", "/Groups/1", patchOps(`{"op": "add", "path": "members", "value": [{"value": "a", "type": "User"}, "b"]}`))
	var members []resources.Member
	if err := store.ops[0].Decode(&members); err != nil {
		t.Fatal(err)
	}
	if want := []resources.Member{{Value: "a", Type: "User"}, {Value: "b"}}; !reflect.DeepEqual(members, want) {
		t.Errorf("got %v, want %v", members, want)
	}
	if err := store.ops[0].Decode(new(int)); err == nil {
		t.Error("members were decoded into a number")
	}
}

// TestStartIndexIsEchoed checks that a client is not told of another page than it asked for.
func TestStartIndexIsEchoed(t *testing.T) {
	h := newServer(t)
	for asked, want := range map[string]float64{"3000000000": 3e9, "7": 7, "0": 1, "-1": 1} {
		if got := must(t, h, 200, "GET", "/Users?startIndex="+asked, "")["startIndex"]; got != want {
			t.Errorf("startIndex=%s was answered with %v", asked, got)
		}
	}
}

func TestBulkReferencesInPaths(t *testing.T) {
	h := newServer(t)
	ops := sendBulk(t, h, `{"Operations": [
		{"method": "PATCH", "path": "/Groups/bulkId:g", "data": {"Operations": [
			{"op": "remove", "path": "members[value eq \"bulkId:a\"]"},
			{"op": "add", "path": "members", "value": "bulkId:c"},
			{"op": "add", "value": {"members[value eq \"bulkId:b\"].display": "\"bulkId:a\""}}]}},
		{"method": "POST", "path": "/Groups", "bulkId": "g", "data": {"displayName": "bulkId", "members": ["bulkId:a", "bulkId:b"]}},
		{"method": "POST", "path": "/Users", "bulkId": "a", "data": {"userName": "a"}},
		{"method": "POST", "path": "/Users", "bulkId": "b", "data": {"userName": "b"}},
		{"method": "POST", "path": "/Users", "bulkId": "c", "data": {"userName": "c"}}
	]}`)
	if got := statuses(ops); got != "200 201 201 201 201" {
		t.Fatalf("statuses %s\n%v", got, ops)
	}
	ids := map[string]string{}
	for _, op := range ops[1:] {
		ids[fmt.Sprint(op["bulkId"])] = idOf(op)
	}
	equal(t, must(t, h, 200, "GET", "/Groups/"+ids["g"], ""),
		`{"displayName": "bulkId", "members": [{"value": "`+ids["b"]+`", "display": "\"bulkId:a\""}, {"value": "`+ids["c"]+`"}]}`)

	ops = sendBulk(t, h, `{"Operations": [{"method": "PATCH", "path": "/Groups/`+ids["g"]+`", "data": {"Operations": [
		{"op": "remove", "path": "members[not (value eq \"bulkId:none\") or display pr]"}]}}]}`)
	if got := statuses(ops); !strings.HasPrefix(got, "4") {
		t.Errorf("an unknown bulkId in a path gave %s", got)
	}
}

// replacing notes which changes replace a resource.
type replacing struct {
	scimtest.Store
	seen []bool
}

func (s *replacing) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	s.seen = append(s.seen, change.Replace)
	return s.Store.Update(ctx, id, change)
}

func TestStoresCanTellPutFromPatch(t *testing.T) {
	store := &replacing{}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	const group = `{"displayName": "G"}`
	path := create(t, h, "/Groups", group)
	patch := patchOps(`{"op": "replace", "path": "displayName", "value": "H"}`)
	must(t, h, 200, "PUT", path, group)
	must(t, h, 200, "PATCH", path, patch)
	must(t, h, 200, "POST", "/Bulk", `{"Operations": [
		{"method": "PUT", "path": "`+path+`", "data": `+group+`}, {"method": "PATCH", "path": "`+path+`", "data": `+patch+`}]}`)
	if want := []bool{true, false, true, false}; !slices.Equal(store.seen, want) {
		t.Errorf("Replace was %v, want %v", store.seen, want)
	}
}
