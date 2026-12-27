package scim_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

// repeat joins n texts with commas.
func repeat(n int, text func(i int) string) string {
	var b strings.Builder
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(text(i))
	}
	return b.String()
}

func object(format string) func(i int) string {
	return func(i int) string { return fmt.Sprintf(format, i) }
}

func same(text string) func(int) string {
	return func(int) string { return text }
}

// repeating is a store that lists every resource n times.
type repeating struct {
	scim.Store
	n int
}

func (s *repeating) List(ctx context.Context, q scim.Query) (scim.Page, error) {
	page, err := s.Store.List(ctx, q)
	page.Resources = slices.Repeat(page.Resources, s.n)
	return page, err
}

// TestWorkIsLimited checks that a request which multiplies its size with a resource's is
// refused.
func TestWorkIsLimited(t *testing.T) {
	const n = 20_000
	h := newServer(t)
	user := create(t, h, "/Users", `{"userName": "u", "emails": [`+repeat(n, object(`{"value": "%d"}`))+`]}`)
	group := create(t, h, "/Groups", `{"displayName": "G", "members": [`+repeat(5*n, object(`{"value": "%d"}`))+`]}`)
	terms := func(n int) string {
		return strings.Join(strings.Split(repeat(n, object(`value co \"x%d\"`)), ","), " or ")
	}
	names := func(n int, name string) string {
		return `{"filter": "userName eq \"u\"", "attributes": [` + repeat(n, func(i int) string { return fmt.Sprintf(name, i) }) + `]}`
	}
	refuse(t, h, 400, "tooMany", "PATCH", user, patchOps(repeat(999, object(`{"op": "add", "path": "emails", "value": "x%d"}`))))
	refuse(t, h, 400, "tooMany", "PATCH", user, patchOps(repeat(20, same(`{"op": "remove", "path": "emails[`+terms(200)+`]"}`))))
	refuse(t, h, 400, "invalidValue", "PATCH", user, patchOps(`{"op": "add", "value": {`+repeat(1001, object(`"emails[type eq \"%d\"].value": "x"`))+`}}`))
	refuse(t, h, 400, "invalidValue", "PATCH", user, patchOps(repeat(501, same(`{"op": "add", "path": "name", "value": {"givenName": "a", "familyName": "b"}}`))))
	refuse(t, h, 400, "tooMany", "PATCH", group, patchOps(`{"op": "add", "path": "members[value eq \"1\"].display", "value": "`+strings.Repeat("x", 2<<20)+`"}, {"op": "remove", "path": "members[`+strings.ReplaceAll(terms(200), "value", "display")+`]"}`))
	refuse(t, h, 400, "invalidValue", "POST", "/Users/.search", names(1001, `"x%d"`))
	refuse(t, h, 400, "invalidValue", "POST", "/Users/.search", `{"attributes": ["`+repeat(1001, object(`x%d`))+`"]}`)
	refuse(t, h, 400, "tooMany", "POST", "/Users/.search", names(11, `"emails[value eq \"x%d\"]"`))
	many := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Users(&repeating{Store: newStore(), n: 100})}})
	create(t, many, "/Users", `{"userName": "u", "emails": [`+repeat(n, object(`{"value": "%d"}`))+`]}`)
	refuse(t, many, 400, "tooMany", "POST", "/Users/.search", names(10, `"emails[value eq \"x%d\"]"`))
	must(t, h, 200, "POST", "/Users/.search", names(10, `"emails[value eq \"x%d\"]"`))

	got := must(t, h, 200, "POST", "/Bulk", `{"failOnErrors": 1, "Operations": [`+
		repeat(200, object(`{"method": "PATCH", "path": "`+group+`", "data": {"Operations": [{"op": "add", "path": "members", "value": "x%d"}]}}`))+`]}`)
	ops := got["Operations"].([]any)
	last := ops[len(ops)-1].(map[string]any)
	if response, _ := last["response"].(map[string]any); len(ops) < 5 || len(ops) == 200 || response["scimType"] != "tooMany" {
		t.Errorf("%d operations ran, and the last one gave %v", len(ops), last)
	}

	got = must(t, h, 200, "POST", "/Bulk", `{"failOnErrors": 1, "Operations": [`+
		repeat(200, same(`{"method": "PATCH", "path": "`+group+`", "data": {"Operations": [{"op": "replace", "path": "externalId", "value": "x"}]}}`))+`]}`)
	if n := len(got["Operations"].([]any)); n < 5 || n == 200 {
		t.Errorf("%d operations loaded the group", n)
	}

	// A stale version does not make loading the group free.
	got = must(t, h, 200, "POST", "/Bulk", `{"failOnErrors": 200, "Operations": [`+
		repeat(200, same(`{"method": "PATCH", "path": "`+group+`", "version": "W/\"0\"", "data": {"Operations": [{"op": "replace", "path": "externalId", "value": "x"}]}}`))+`]}`)
	stale := 0
	for _, op := range got["Operations"].([]any) {
		if op.(map[string]any)["status"] == "412" {
			stale++
		}
	}
	if stale < 5 || stale == 200 {
		t.Errorf("%d operations with a stale version loaded the group", stale)
	}

	// None of it is refused for a large resource alone, or for saying the same twice.
	must(t, h, 200, "POST", "/Users/.search", `{"attributes": [`+repeat(900, same(`"emails[value eq \"1\"]"`))+`]}`)
	must(t, h, 200, "PATCH", group, patchOps(`{"op": "add", "path": "members", "value": "new"}, {"op": "remove", "path": "members", "value": ["1", "2"]}, {"op": "replace", "path": "members[value eq \"3\"].display", "value": "Three"}`))
	must(t, h, 200, "POST", "/Users/.search", names(400, `"emails.value", "x%d"`))
}

// cancelling is a store in which the client goes away during a request.
type cancelling struct {
	scimtest.Store
	cancel func()
}

func (s *cancelling) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	apply := change.Apply
	change.Apply = func(current scim.Resource) (scim.Resource, error) {
		s.cancel()
		return apply(current)
	}
	return s.Store.Update(ctx, id, change)
}

func TestCancelledRequest(t *testing.T) {
	var logged bytes.Buffer
	store := &cancelling{}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, Logger: slog.New(slog.NewTextHandler(&logged, nil)), ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	path := create(t, h, "/Groups", `{"displayName": "G"}`)
	op := patchOps(`{"op": "add", "path": "members", "value": "a"}`)
	for _, target := range []struct {
		method, path, body string
		status             int
	}{
		{"PATCH", path, op, 503},
		// Its operations fail one by one, in case some were saved.
		{"POST", "/Bulk", `{"Operations": [{"method": "PATCH", "path": "` + path + `", "data": ` + op + `}, {"method": "DELETE", "path": "` + path + `"}]}`, 200},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		store.cancel = cancel
		w := serve(h, httptest.NewRequestWithContext(ctx, target.method, target.path, strings.NewReader(target.body)))
		if w.Code != target.status || strings.Count(w.Body.String(), `"status":"503"`) == 0 {
			t.Errorf("%s: status %d, want %d\n%s", target.path, w.Code, target.status, w.Body)
		}
	}
	if logged.Len() > 0 {
		t.Errorf("logged %s", &logged)
	}
	if got := must(t, h, 200, "GET", path, ""); got["members"] != nil {
		t.Errorf("a cancelled request changed the group to %v", got)
	}
}
