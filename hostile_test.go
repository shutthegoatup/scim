package scim_test

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/scimtest"
)

// TestHostile sends input made to exhaust the stack or the processor. Each must be answered
// soon, and not with a 500.
func TestHostile(t *testing.T) {
	h := newServer(t)
	path := create(t, h, "/Users", `{"userName": "`+strings.Repeat("a", 1000)+`"}`)
	const large = 1 << 20
	filterOf := func(s string) string { return "/Users?filter=" + url.QueryEscape(s) }

	for _, tc := range []struct {
		name, method, target, body string
	}{
		{"nested arrays", "POST", "/Users", strings.Repeat("[", large)},
		{"nested objects", "POST", "/Users", strings.Repeat(`{"a":`, large/5)},
		{"nested unknown attribute", "POST", "/Users", `{"userName": "b", "x": ` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`},
		{"nested value", "PATCH", path, patchOps(`{"op": "add", "path": "title", "value": ` + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + `}`)},
		{"long number", "POST", "/Users", `{"userName": "b", "title": ` + strings.Repeat("9", large) + `}`},
		{"great exponent", "POST", "/Users", `{"userName": "b", "title": 1e999999999}`},
		{"many attributes", "POST", "/Users", `{"userName": "b"` + manyKeys(100_000) + `}`},
		{"many emails", "POST", "/Users", `{"userName": "many", "emails": [` + strings.TrimSuffix(strings.Repeat(`{"display": "x"},`, 50_000), ",") + `]}`},
		{"many paths", "PATCH", path, patchOps(`{"op": "add", "value": {"x": 1` + manyKeys(100_000) + `}}`)},
		{"backtracking", "GET", filterOf(`userName co "` + strings.Repeat("a", 4000) + `!"`), ""},
		{"brackets", "GET", filterOf(strings.Repeat("(", 8000)), ""},
		{"nots", "GET", filterOf(strings.Repeat("not (", 1600)), ""},
		{"spaces", "GET", filterOf("not" + strings.Repeat(" ", 8000) + "x"), ""},
		{"many terms", "GET", filterOf(strings.TrimSuffix(strings.Repeat("title pr or ", 680), " or ")), ""},
		{"many attributes parameters", "GET", "/Users?attributes=" + strings.Repeat("title,", 1300), ""},
		{"escapes", "GET", filterOf(`title eq "` + strings.Repeat(`\u0000`, 1300) + `"`), ""},
		{"invalid UTF-8 in a filter", "GET", "/Users?filter=title%20eq%20%22%ff%22", ""},
		{"invalid UTF-8 in a path", "GET", "/Users/%ff%00", ""},
		{"dots in a path", "GET", "/Users/..%2f..%2fGroups", ""},
		{"long filter", "GET", filterOf(`title eq "` + strings.Repeat("a", 100_000) + `"`), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			w := send(t, h, tc.method, tc.target, tc.body)
			if w.Code >= 500 {
				t.Errorf("status %d\n%s", w.Code, w.Body)
			}
			if d := time.Since(start); d > 5*time.Second {
				t.Errorf("answered after %v", d)
			}
		})
	}
}

func manyKeys(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `, "x%d": 1`, i)
	}
	return b.String()
}

// TestLargeGroup changes a group with many members, which must not take time in proportion
// to the members times the changes.
func TestLargeGroup(t *testing.T) {
	const n = 20_000
	h := newServer(t)
	members := func(from, to int) string {
		var b strings.Builder
		for i := from; i < to; i++ {
			fmt.Fprintf(&b, `,{"value": "%d"}`, i)
		}
		return "[" + b.String()[1:] + "]"
	}
	path := create(t, h, "/Groups", `{"displayName": "G", "members": `+members(0, n)+`}`)
	start := time.Now()
	got := must(t, h, 200, "PATCH", path, patchOps(`{"op": "add", "path": "members", "value": `+members(n/2, n+10)+`}`))
	if m := got["members"].([]any); len(m) != n+10 {
		t.Errorf("%d members, want %d", len(m), n+10)
	}
	got = must(t, h, 200, "PATCH", path, patchOps(`{"op": "remove", "path": "members", "value": `+members(5, n+10)+`}`))
	if m := got["members"].([]any); len(m) != 5 {
		t.Errorf("%d members, want 5", len(m))
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestConcurrent(t *testing.T) {
	h := newServer(t)
	path := create(t, h, "/Groups", `{"displayName": "G"}`)
	var wg sync.WaitGroup
	const workers, each = 8, 20
	for i := range workers {
		wg.Go(func() {
			for j := range each {
				member := fmt.Sprintf("%d-%d", i, j)
				op := `{"op": "add", "path": "members", "value": [{"value": "` + member + `"}]}`
				if i%2 == 0 {
					if w := send(t, h, "PATCH", path, patchOps(op)); w.Code != 200 {
						t.Errorf("PATCH: status %d", w.Code)
					}
				} else {
					w := send(t, h, "POST", "/Bulk", `{"Operations": [
						{"method": "PATCH", "path": "`+path+`", "data": `+patchOps(op)+`},
						{"method": "POST", "path": "/Users", "bulkId": "u", "data": {"userName": "`+member+`"}},
						{"method": "DELETE", "path": "/Users/bulkId:u"}]}`)
					if w.Code != 200 || strings.Count(w.Body.String(), `"response"`) > 0 {
						t.Errorf("bulk: status %d\n%s", w.Code, w.Body)
					}
				}
				send(t, h, "GET", "/Groups?filter=members.value eq "+member, "")
			}
		})
	}
	wg.Wait()
	got, _ := must(t, h, 200, "GET", path, "")["members"].([]any)
	if len(got) != workers*each {
		t.Errorf("%d members, want %d", len(got), workers*each)
	}
	if n := must(t, h, 200, "GET", "/Users", "")["totalResults"]; n != 0.0 {
		t.Errorf("%v users are left", n)
	}
}

func fuzzServer(t testing.TB) (h http.Handler, user, group string) {
	h = newHandler(t, scim.Config{Sort: true, ETag: true, ResourceTypes: []scim.ResourceType{
		scim.Users(&scimtest.Store{Unique: "userName"}), scim.Groups(newStore()), widgets(newStore()),
	}})
	user = create(t, h, "/Users", `{"userName": "bjensen", "name": {"givenName": "Barbara"}, "title": "Guide",
		"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "babs@jensen.org", "type": "home"}],
		"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"manager": {"value": "1"}}}`)
	group = create(t, h, "/Groups", `{"displayName": "G", "members": [{"value": "1"}, {"value": "2"}]}`)
	return h, user, group
}

// FuzzPatch checks that a PATCH never causes a panic or a 500, and that one that is refused
// changes nothing. One that is accepted must leave a resource that a PUT accepts too.
func FuzzPatch(f *testing.F) {
	const add, remove, replace = 0, 1, 2
	f.Add(uint8(replace), `emails[type eq "work"].value`, `"x"`, uint8(remove), `emails[type eq "home"]`, ``)
	f.Add(uint8(add), ``, `{"name.givenName": "x", "`+enterprise+`:manager": "2", "active": "True"}`, uint8(replace), enterprise, `null`)
	f.Add(uint8(remove), `members`, `[{"value": "1"}]`, uint8(add), `members`, `"3"`)
	f.Add(uint8(add), `emails`, `[{"value": "y", "primary": true}]`, uint8(remove), `userName`, ``)
	f.Add(uint8(replace), `emails[primary eq true or type ne "work"]`, `{"type": "other"}`, uint8(replace), `emails.primary`, `false`)
	f.Add(uint8(replace), `members[value eq "1"].display`, `"x"`, uint8(replace), `displayName`, `"H"`)
	f.Add(uint8(add), `name`, `{"familyName": "J", "givenName": null}`, uint8(add), `addresses[type eq "work" and primary eq true].region`, `"CA"`)
	f.Add(uint8(remove), `name.givenName`, ``, uint8(add), `phoneNumbers.value`, `"1"`)
	operation := func(op uint8, path, value string) string {
		m := map[string]any{"op": []string{"add", "remove", "replace"}[op%3]}
		if path != "" {
			m["path"] = path
		}
		var v any
		if json.Unmarshal([]byte(value), &v) == nil {
			m["value"] = v
		} else if value != "" {
			m["value"] = value
		}
		b, _ := json.Marshal(m, jsontext.AllowInvalidUTF8(true))
		return string(b)
	}
	f.Fuzz(func(t *testing.T, op1 uint8, path1, value1 string, op2 uint8, path2, value2 string) {
		ops := operation(op1, path1, value1) + "," + operation(op2, path2, value2)
		h, user, group := fuzzServer(t)
		for _, path := range []string{user, group} {
			before := must(t, h, 200, "GET", path, "")
			w := send(t, h, "PATCH", path, patchOps(ops))
			after := must(t, h, 200, "GET", path, "")
			switch {
			case w.Code >= 500:
				t.Fatalf("status %d", w.Code)
			case w.Code != 200:
				if !reflect.DeepEqual(after, before) {
					t.Fatalf("refused with %s, but changed\n%v\nto\n%v", w.Body, before, after)
				}
			default:
				if got := decodeObject(t, w.Body.String()); !reflect.DeepEqual(got, after) {
					t.Fatalf("returned\n%v\nbut stored\n%v", got, after)
				}
				// A PUT may merge values that the PATCH made equal, but only once.
				put := must(t, h, 200, "PUT", path, encode(t, after))
				if again := must(t, h, 200, "PUT", path, encode(t, put)); !reflect.DeepEqual(again, put) {
					t.Fatalf("a PUT of\n%v\ngave\n%v", put, again)
				}
			}
		}
	})
}

// FuzzHandler checks that no request causes a panic or a 500, and that every body is JSON.
func FuzzHandler(f *testing.F) {
	f.Add(uint8(0), "/Users", "filter=userName eq \"bjensen\"&sortBy=title", "", "")
	f.Add(uint8(1), "/Users", "attributes=emails[type eq \"work\"]", `{"userName": "x", "emails": "a"}`, "")
	f.Add(uint8(2), "/Users/{id}", "", `{"userName": "x"}`, `W/"1"`)
	f.Add(uint8(3), "/Users/{id}", "excludedAttributes=emails", patchOps(`{"op": "add", "path": "title", "value": "x"}`), `"1", *`)
	f.Add(uint8(4), "/Users/{id}", "", "", "*")
	f.Add(uint8(1), "/Bulk", "", `{"failOnErrors": 1, "Operations": [{"method": "POST", "path": "/Users", "bulkId": "1", "data": {"userName": "bulkId:1"}}]}`, "")
	f.Add(uint8(1), "/Widgets/.search", "", `{"filter": "count gt 1", "attributes": ["size.width"], "count": 1}`, "")
	f.Add(uint8(1), "/Widgets", "", `{"label": "x", "count": 1.0, "made": "2011-05-13T04:42:34Z", "image": "aGk", "parts": [{"since": null}]}`, "")
	methods := []string{"GET", "POST", "PUT", "PATCH", "DELETE"}
	f.Fuzz(func(t *testing.T, method uint8, path, query, body, etag string) {
		h, user, _ := fuzzServer(t)
		r, err := http.NewRequest(methods[int(method)%len(methods)], "http://example.com/", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		r.URL.Path = "/" + strings.TrimPrefix(strings.ReplaceAll(path, "/Users/{id}", user), "/")
		r.URL.RawQuery = strings.ReplaceAll(query, " ", "+")
		r.RequestURI = r.URL.RequestURI()
		r.Header.Set("If-Match", etag)
		r.Header.Set("If-None-Match", etag)
		w := serve(h, r)
		if w.Code >= 500 && w.Code != http.StatusNotImplemented {
			t.Fatalf("status %d", w.Code)
		}
		if w.Body.Len() > 0 && slices.Contains(w.Header()["Content-Type"], "application/scim+json") {
			decodeObject(t, w.Body.String())
		}
	})
}
