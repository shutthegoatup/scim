package scim_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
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

// TestWorkGrowsWithTheRequest checks that four times as much takes about four times as long.
// If each of the values were compared with each, it would take sixteen times as long.
func TestWorkGrowsWithTheRequest(t *testing.T) {
	const members = `{"value": "m%d"}`
	newLimits := func(t *testing.T) http.Handler {
		return newHandler(t, scim.Config{
			MaxPatchOperations: 1_000_000, MaxBulkOperations: 1_000_000, MaxBodySize: 1 << 30,
			ResourceTypes: resourceTypes(),
		})
	}
	group := func(t *testing.T, h http.Handler, n int) string {
		return create(t, h, "/Groups", `{"displayName": "G", "members": [`+repeat(n, object(members))+`]}`)
	}
	user := func(t *testing.T, h http.Handler, n int) string {
		return create(t, h, "/Users", `{"userName": "u", "emails": [`+repeat(n, object(`{"value": "m%d", "display": "d%[1]d"}`))+`]}`)
	}
	// Each returns the request to time.
	for name, prepare := range map[string]func(t *testing.T, h http.Handler, n int) (method, path, body string){
		"create members": func(_ *testing.T, _ http.Handler, n int) (string, string, string) {
			return "POST", "/Groups", `{"displayName": "G", "members": [` + repeat(n, object(members)) + `]}`
		},
		"create emails that differ in type": func(_ *testing.T, _ http.Handler, n int) (string, string, string) {
			return "POST", "/Users", `{"userName": "u", "emails": [` + repeat(n, object(`{"value": "same", "type": "t%d"}`)) + `]}`
		},
		"add members": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(`{"op": "add", "path": "members", "value": [` + repeat(n, object(`{"value": "%d"}`)) + `]}`)
		},
		"add members one by one": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(repeat(n, object(`{"op": "add", "path": "members", "value": "%d"}`)))
		},
		"remove members": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(`{"op": "remove", "path": "members", "value": [` + repeat(n, object(members)) + `]}`)
		},
		"remove members one by one": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", group(t, h, n), patchOps(repeat(n, object(`{"op": "remove", "path": "members[value eq \"m%d\"]"}`)))
		},
		"remove emails by display": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", user(t, h, n), patchOps(`{"op": "remove", "path": "emails", "value": [` + repeat(n, object(`{"display": "d%d"}`)) + `]}`)
		},
		"replace emails": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PUT", user(t, h, n), `{"userName": "u", "emails": [` + repeat(n, object(`{"value": "m%d"}`)) + `]}`
		},
		"unknown attributes": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "PATCH", user(t, h, 1), patchOps(`{"op": "add", "value": {` + repeat(n, object(`"x%d": 1`)) + `, "title": "T"}}`)
		},
		"paths in a value": func(t *testing.T, h http.Handler, n int) (string, string, string) {
			return "POST", "/Users", `{"userName": "u", ` + repeat(n, object(`"emails[type eq \"%d\"].value": "x"`)) + `}`
		},
		"bulk references": func(_ *testing.T, _ http.Handler, n int) (string, string, string) {
			n /= 10
			return "POST", "/Bulk", `{"Operations": [` + repeat(n, func(i int) string {
				return fmt.Sprintf(`{"method": "POST", "path": "/Groups", "bulkId": "g%d", "data": {"displayName": "G", "members": [{"value": "bulkId:g%d"}]}}`, i, i+1)
			}) + `, {"method": "POST", "path": "/Groups", "bulkId": "g` + fmt.Sprint(n) + `", "data": {"displayName": "G"}}]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(n int) time.Duration {
				best := time.Hour
				for range 3 {
					h := newLimits(t)
					method, path, body := prepare(t, h, n)
					start := time.Now()
					w := send(t, h, method, path, body)
					best = min(best, time.Since(start))
					if w.Code >= 300 || strings.Contains(w.Body.String(), `"response"`) {
						t.Fatalf("status %d\n%.300s", w.Code, w.Body)
					}
				}
				return best
			}
			const n = 3000
			small, large := run(n), run(4*n)
			if large > 9*small {
				t.Errorf("%d took %v, but %d took %v", n, small, 4*n, large)
			}
		})
	}
}

// TestWorkIsLimited checks that a request which multiplies its size with a resource's is
// refused, before it has taken long.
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
	refused := func(name, scimType, method, path, body string) {
		t.Helper()
		start := time.Now()
		refuse(t, h, 400, scimType, method, path, body)
		if d := time.Since(start); d > 10*time.Second {
			t.Errorf("%s took %v", name, d)
		}
	}
	refused("many adds", "tooMany", "PATCH", user, patchOps(repeat(999, object(`{"op": "add", "path": "emails", "value": "x%d"}`))))
	refused("many filters", "tooMany", "PATCH", user, patchOps(repeat(20, same(`{"op": "remove", "path": "emails[`+terms(200)+`]"}`))))
	refused("many operations in a value", "invalidValue", "PATCH", user, patchOps(`{"op": "add", "value": {`+repeat(1001, object(`"emails[type eq \"%d\"].value": "x"`))+`}}`))
	refused("operations for a complex attribute", "invalidValue", "PATCH", user, patchOps(repeat(501, same(`{"op": "add", "path": "name", "value": {"givenName": "a", "familyName": "b"}}`))))
	refused("a long value", "tooMany", "PATCH", group, patchOps(`{"op": "add", "path": "members[value eq \"1\"].display", "value": "`+strings.Repeat("x", 2<<20)+`"}, {"op": "remove", "path": "members[`+strings.ReplaceAll(terms(200), "value", "display")+`]"}`))
	refused("many names", "invalidValue", "POST", "/Users/.search", names(1001, `"x%d"`))
	refused("many names in a string", "invalidValue", "POST", "/Users/.search", `{"attributes": ["`+repeat(1001, object(`x%d`))+`"]}`)
	refused("many filters in names", "tooMany", "POST", "/Users/.search", names(500, `"emails[value eq \"x%d\"]"`))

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

func (s *cancelling) Update(ctx context.Context, id string, sel scim.Selection, apply func(scim.Resource) (scim.Resource, error)) (scim.Resource, error) {
	return s.Store.Update(ctx, id, sel, func(current scim.Resource) (scim.Resource, error) {
		s.cancel()
		return apply(current)
	})
}

func TestCancelledRequest(t *testing.T) {
	var logged bytes.Buffer
	store := &cancelling{}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, Logger: slog.New(slog.NewTextHandler(&logged, nil)), ResourceTypes: []scim.ResourceType{scim.Groups(store)}})
	path := create(t, h, "/Groups", `{"displayName": "G"}`)
	op := patchOps(`{"op": "add", "path": "members", "value": "a"}`)
	for _, target := range []struct{ method, path, body string }{
		{"PATCH", path, op},
		{"POST", "/Bulk", `{"Operations": [{"method": "PATCH", "path": "` + path + `", "data": ` + op + `}, {"method": "DELETE", "path": "` + path + `"}]}`},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		store.cancel = cancel
		w := serve(h, httptest.NewRequestWithContext(ctx, target.method, target.path, strings.NewReader(target.body)))
		if w.Code != 503 {
			t.Errorf("%s: status %d, want 503\n%s", target.path, w.Code, w.Body)
		}
	}
	if logged.Len() > 0 {
		t.Errorf("logged %s", &logged)
	}
	if got := must(t, h, 200, "GET", path, ""); got["members"] != nil {
		t.Errorf("a cancelled request changed the group to %v", got)
	}
}
