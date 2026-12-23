package scim_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
	"github.com/shutthegoatup/scim/scimtest"
)

func TestCreate(t *testing.T) {
	h := newWidgets(t)
	for _, tc := range []struct {
		name, body, want string
	}{
		{"every type", `{"label": "A", "count": 3, "weight": 1.5, "made": "2011-05-13T04:42:34Z", "image": "aGk=", "home": "https://example.com", "on": true, "tags": ["a", "b"]}`,
			`{"label": "A", "count": 3, "weight": 1.5, "made": "2011-05-13T04:42:34Z", "image": "aGk=", "home": "https://example.com", "on": true, "tags": ["a", "b"]}`},
		{"readOnly is ignored", `{"label": "A", "stock": 3, "size": {"width": 1, "area": 9}}`, `{"label": "A", "size": {"width": 1}}`},
		{"writeOnly is not returned", `{"label": "A", "secret": "x"}`, `{"label": "A"}`},
		{"returned on request", `{"label": "A", "notes": "x", "size": {"width": 1, "note": "x"}}`, `{"label": "A", "size": {"width": 1}}`},
		{"names in another case", `{"LABEL": "A", "Size": {"WIDTH": 1}, "URN:example:2.0:color": {"NAME": "red"}}`, `{"label": "A", "size": {"width": 1}, "urn:example:2.0:Color": {"name": "red"}}`},
		{"duplicates in a list", `{"label": "A", "tags": ["a", "b", "A"], "parts": [{"value": "x", "type": "1"}, {"value": "x", "type": "1", "primary": true}]}`,
			`{"label": "A", "tags": ["a", "b"], "parts": [{"value": "x", "type": "1", "primary": true}]}`},
		{"one value for a list", `{"label": "A", "tags": "a", "parts": {"value": "x"}}`, `{"label": "A", "tags": ["a"], "parts": [{"value": "x"}]}`},
		{"a list of nothing", `{"label": "A", "tags": null, "parts": [{"value": "x", "type": null, "shoeSize": 9}]}`, `{"label": "A", "parts": [{"value": "x"}]}`},
		{"empty containers", `{"label": "A", "tags": [], "parts": [], "size": {}, "urn:example:2.0:Color": {}}`, `{"label": "A"}`},
		{"whole number as a fraction", `{"label": "A", "count": 1e2, "weight": 2}`, `{"label": "A", "count": 100, "weight": 2}`},
		{"schemas are the server's", `{"schemas": ["x"], "label": "A", "urn:example:2.0:Color": {"name": "red"}}`,
			`{"schemas": ["urn:example:2.0:Widget", "urn:example:2.0:Color"], "label": "A", "urn:example:2.0:Color": {"name": "red"}}`},
		{"null extension", `{"schemas": "x", "label": "A", "urn:example:2.0:Color": null}`, `{"schemas": ["urn:example:2.0:Widget"], "label": "A"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			equal(t, must(t, h, 201, "POST", "/Widgets", tc.body), tc.want)
		})
	}

	for _, tc := range []struct{ name, body, scimType string }{
		{"empty body", ``, "invalidSyntax"},
		{"not an object", `[]`, "invalidSyntax"},
		{"null", `null`, "invalidSyntax"},
		{"trailing data", `{"label": "A"} {}`, "invalidSyntax"},
		{"a name twice", `{"label": "A", "label": "B"}`, "invalidSyntax"},
		{"a name twice in different cases", `{"label": "A", "LABEL": "B"}`, "invalidSyntax"},
		{"a sub-attribute twice in different cases", `{"label": "A", "size": {"WIDTH": 1, "Width": 2}}`, "invalidSyntax"},
		{"an extension twice", `{"label": "A", "urn:example:2.0:Color": {"name": "x"}, "urn:example:2.0:color": {"name": "x"}}`, "invalidSyntax"},
		{"invalid UTF-8", "{\"label\": \"\xff\"}", "invalidSyntax"},
		{"number out of range", `{"label": "A", "count": 1e999}`, "invalidSyntax"},
		{"extension is not an object", `{"label": "A", "urn:example:2.0:Color": 1}`, "invalidSyntax"},
		{"missing", `{}`, "invalidValue"},
		{"empty", `{"label": ""}`, "invalidValue"},
		{"missing in an extension", `{"label": "A", "urn:example:2.0:Color": {"shade": "dark"}}`, "invalidValue"},
		{"missing sub-attribute", `{"label": "A", "size": {"unit": "cm"}}`, "invalidValue"},
		{"string", `{"label": 1}`, "invalidValue"},
		{"integer", `{"label": "A", "count": 1.5}`, "invalidValue"},
		{"integer too large to be exact", `{"label": "A", "count": 1e18}`, "invalidValue"},
		{"decimal", `{"label": "A", "weight": "1"}`, "invalidValue"},
		{"boolean", `{"label": "A", "on": 1}`, "invalidValue"},
		{"date", `{"label": "A", "made": "yesterday"}`, "invalidValue"},
		{"date without a zone", `{"label": "A", "made": "2011-05-13T04:42:34"}`, "invalidValue"},
		{"binary", `{"label": "A", "image": "?"}`, "invalidValue"},
		{"complex", `{"label": "A", "size": 1}`, "invalidValue"},
		{"in a list", `{"label": "A", "tags": ["a", 1]}`, "invalidValue"},
		{"two primary", `{"label": "A", "parts": [{"value": "x", "primary": true}, {"value": "y", "primary": true}]}`, "invalidValue"},
	} {
		t.Run("refused "+tc.name, func(t *testing.T) {
			refuse(t, h, 400, tc.scimType, "POST", "/Widgets", tc.body)
		})
	}
	if got := must(t, h, 200, "GET", "/Widgets?count=0", "")["totalResults"]; got != 12.0 {
		t.Errorf("%v widgets were created, want 12", got)
	}

	t.Run("response", func(t *testing.T) {
		w := send(t, h, "POST", "/Widgets", `{"label": "A"}`, "Content-Type", "application/scim+json; charset=utf-8")
		created := decodeObject(t, w.Body.String())
		meta, _ := created["meta"].(map[string]any)
		location := fmt.Sprintf("http://example.com/Widgets/%s", created["id"])
		if meta["location"] != location || w.Header().Get("Location") != location {
			t.Errorf("meta.location %v, Location %q, want %s", meta["location"], w.Header().Get("Location"), location)
		}
		if w.Header().Get("ETag") != `W/"1"` || meta["version"] != `W/"1"` {
			t.Errorf("meta.version %v, ETag %q", meta["version"], w.Header().Get("ETag"))
		}
		if got := w.Header().Get("Content-Type"); got != "application/scim+json" {
			t.Errorf("Content-Type %q", got)
		}
	})
	t.Run("required extension", func(t *testing.T) {
		w := widgets(newStore())
		w.Extensions[0].Required = true
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{w}})
		refuse(t, h, 400, "invalidValue", "POST", "/Widgets", `{"label": "A"}`)
		path := create(t, h, "/Widgets", `{"label": "A", "urn:example:2.0:Color": {"name": "red"}}`)
		refuse(t, h, 400, "mutability", "PATCH", path, patchOps(`{"op": "remove", "path": "urn:example:2.0:Color"}`))
	})
}

func TestReplace(t *testing.T) {
	h := newWidgets(t)
	path := create(t, h, "/Widgets", `{"label": "A", "externalId": "x", "serial": "1", "count": 1, "size": {"width": 1, "unit": "cm"},
		"urn:example:2.0:Color": {"name": "red", "shade": "dark", "origin": "Rome"}}`)

	// What is immutable stays, whether or not the client repeats it.
	equal(t, must(t, h, 200, "PUT", path, `{"label": "B", "size": {"width": 2}, "urn:example:2.0:Color": {"name": "blue"}}`),
		`{"label": "B", "serial": "1", "size": {"width": 2, "unit": "cm"}, "urn:example:2.0:Color": {"name": "blue", "origin": "Rome"}}`)
	equal(t, must(t, h, 200, "PUT", path, `{"label": "B", "serial": "1", "stock": 9, "id": "x"}`),
		`{"label": "B", "serial": "1", "urn:example:2.0:Color": {"origin": "Rome"}}`)

	for _, body := range []string{
		`{"label": "B", "serial": "2"}`,
		`{"label": "B", "urn:example:2.0:Color": {"name": "blue", "origin": "Paris"}}`,
	} {
		refuse(t, h, 400, "mutability", "PUT", path, body)
	}
	refuse(t, h, 400, "invalidValue", "PUT", path, `{"serial": "1"}`)
}

func TestSelection(t *testing.T) {
	h := newWidgets(t)
	const body = `{"label": "A", "externalId": "x", "code": "c", "notes": "n", "tags": ["red", "blue"],
		"size": {"width": 1, "note": "n"},
		"parts": [{"value": "cog", "type": "small"}, {"value": "wheel", "type": "big"}],
		"urn:example:2.0:Color": {"name": "red", "shade": "dark"}}`
	path := create(t, h, "/Widgets", body)

	for _, tc := range []struct{ query, want string }{
		{``, `{"label": "A", "externalId": "x", "code": "c", "tags": ["red", "blue"], "size": {"width": 1}, "parts": [{"value": "cog", "type": "small"}, {"value": "wheel", "type": "big"}], "urn:example:2.0:Color": {"name": "red", "shade": "dark"}}`},
		{`attributes=label`, `{"label": "A", "code": "c"}`},
		{`attributes=LABEL, externalId`, `{"label": "A", "externalId": "x", "code": "c"}`},
		{`attributes=urn:example:2.0:Widget:label`, `{"label": "A", "code": "c"}`},
		{`attributes=notes`, `{"notes": "n", "code": "c"}`},
		{`attributes=size`, `{"size": {"width": 1}, "code": "c"}`},
		{`attributes=size.note`, `{"size": {"note": "n"}, "code": "c"}`},
		{`attributes=parts.type`, `{"parts": [{"type": "small"}, {"type": "big"}], "code": "c"}`},
		{`attributes=parts[type eq "big"]`, `{"parts": [{"value": "wheel", "type": "big"}], "code": "c"}`},
		{`attributes=parts[type eq "big"].value`, `{"parts": [{"value": "wheel"}], "code": "c"}`},
		{`attributes=parts[type eq "none"]`, `{"code": "c"}`},
		{`attributes=tags[value eq "red"]`, `{"tags": ["red"], "code": "c"}`},
		{`attributes=urn:example:2.0:Color`, `{"urn:example:2.0:Color": {"name": "red", "shade": "dark"}, "code": "c"}`},
		{`attributes=urn:example:2.0:Color:shade`, `{"urn:example:2.0:Color": {"shade": "dark"}, "code": "c"}`},
		{`attributes=secret,shoeSize`, `{"code": "c"}`},
		{`attributes=`, `{"label": "A", "externalId": "x", "code": "c", "tags": ["red", "blue"], "size": {"width": 1}, "parts": [{"value": "cog", "type": "small"}, {"value": "wheel", "type": "big"}], "urn:example:2.0:Color": {"name": "red", "shade": "dark"}}`},
		{`excludedAttributes=tags,parts,size,externalId,code,urn:example:2.0:Color`, `{"label": "A", "code": "c"}`},
		{`excludedAttributes=tags,parts.type,size.width,externalId,urn:example:2.0:Color:name`, `{"label": "A", "code": "c", "parts": [{"value": "cog"}, {"value": "wheel"}], "urn:example:2.0:Color": {"shade": "dark"}}`},
		{`excludedAttributes=tags,parts[type eq "big"],size,externalId,urn:example:2.0:Color`, `{"label": "A", "code": "c", "parts": [{"value": "cog", "type": "small"}]}`},
		{`attributes=label,parts&excludedAttributes=parts.type`, `{"label": "A", "code": "c", "parts": [{"value": "cog"}, {"value": "wheel"}]}`},
		{`ATTRIBUTES=label`, `{"label": "A", "code": "c"}`},
	} {
		t.Run(tc.query, func(t *testing.T) {
			equal(t, must(t, h, 200, "GET", path+"?"+tc.query, ""), tc.want)
			page := must(t, h, 200, "GET", "/Widgets?"+tc.query, "")
			equal(t, page["Resources"].([]any)[0].(map[string]any), tc.want)
			equal(t, must(t, h, 200, "PUT", path+"?"+tc.query, body), tc.want)
		})
	}
	got := must(t, h, 200, "GET", path+"?attributes=label&excludedAttributes=id,schemas", "")
	if got["id"] == nil || got["schemas"] == nil || got["meta"] != nil {
		t.Errorf("id and schemas are always returned, and meta only by default: %v", got)
	}
	for _, query := range []string{"attributes=a b", "excludedAttributes=parts[", `attributes=parts[x eq "1"]`, "attributes=%zz"} {
		if w := send(t, h, "GET", path+"?"+query, ""); w.Code != 400 {
			t.Errorf("%s: status %d, want 400", query, w.Code)
		}
	}
}

func TestSelectionIncludes(t *testing.T) {
	var got scim.Selection
	users := scim.Users(spy{Store: newStore(), list: func(q scim.Query) { got = q.Selection }})
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{users}})
	for _, tc := range []struct {
		query, name string
		want        bool
	}{
		{``, "emails", true},
		{``, "password", false},
		{``, "shoeSize", false},
		{``, "not a name", false},
		{`excludedAttributes=emails`, "emails", false},
		{`excludedAttributes=emails`, "emails.value", false},
		{`excludedAttributes=emails`, "title", true},
		{`excludedAttributes=emails.value`, "emails", true},
		{`excludedAttributes=emails.value`, "emails.value", false},
		{`excludedAttributes=emails[type eq "work"]`, "emails", true},
		{`attributes=emails.value`, "emails", true},
		{`attributes=emails.value`, "emails.value", true},
		{`attributes=emails.value`, "emails.type", false},
		{`attributes=emails.value`, "title", false},
		{`attributes=emails.value`, "id", true},
		{`attributes=shoeSize`, "title", false},
		{`attributes=` + enterprise, enterprise + ":department", true},
		{`attributes=` + enterprise + ":manager", enterprise + ":department", false},
	} {
		must(t, h, 200, "GET", "/Users?"+tc.query, "")
		if got.Includes(tc.name) != tc.want {
			t.Errorf("?%s: Includes(%q) is %v", tc.query, tc.name, !tc.want)
		}
	}
	if !(scim.Selection{}).Includes("members") {
		t.Error("the zero Selection does not include members")
	}
}

// spy is a store that shows the test what it is asked.
type spy struct {
	scim.Store
	list func(scim.Query)
}

func (s spy) List(ctx context.Context, q scim.Query) (scim.Page, error) {
	s.list(q)
	return s.Store.List(ctx, q)
}

func TestQuery(t *testing.T) {
	var got scim.Query
	w := widgets(spy{Store: newStore(), list: func(q scim.Query) { got = q }})
	h := newHandler(t, scim.Config{Sort: true, MaxResults: 10, ResourceTypes: []scim.ResourceType{w}})
	when := time.Date(2011, 5, 13, 4, 42, 34, 0, time.UTC)

	compare := func(name string, op filter.Op, value any) filter.Compare {
		return filter.Compare{Attr: filter.Attr{Name: name}, Op: op, Value: value}
	}
	exact := func(c filter.Compare) filter.Compare { c.CaseExact = true; return c }
	parts := func(e filter.Expr) filter.Expr { return filter.ValuePath{Attr: filter.Attr{Name: "parts"}, Filter: e} }
	present := func(name string) filter.Expr { return filter.Present{Attr: filter.Attr{Name: name}} }

	for _, tc := range []struct {
		filter string
		want   filter.Expr
	}{
		{`LABEL eq "a"`, compare("label", filter.Equal, "a")},
		{`urn:example:2.0:Widget:label eq "a"`, compare("label", filter.Equal, "a")},
		{`code eq "a"`, exact(compare("code", filter.Equal, "a"))},
		{`home eq "a"`, exact(compare("home", filter.Equal, "a"))},
		{`externalId eq "a"`, exact(compare("externalId", filter.Equal, "a"))},
		{`urn:example:2.0:color:SHADE eq "a"`, filter.Compare{Attr: filter.Attr{Schema: colorURN, Name: "shade"}, Op: filter.Equal, Value: "a"}},
		{`shade eq "a"`, filter.Compare{Attr: filter.Attr{Schema: colorURN, Name: "shade"}, Op: filter.Equal, Value: "a"}},
		{`count ge 2.0`, compare("count", filter.GreaterOrEqual, int64(2))},
		{`weight lt 2`, compare("weight", filter.Less, 2.0)},
		{`on eq true`, compare("on", filter.Equal, true)},
		{`on eq "True"`, compare("on", filter.Equal, true)},
		{`on ne False`, compare("on", filter.NotEqual, false)},
		{`label eq 7`, compare("label", filter.Equal, "7")},
		{`label eq true`, compare("label", filter.Equal, "true")},
		{`made gt "2011-05-13T04:42:34Z"`, compare("made", filter.Greater, when)},
		{`tags co "a"`, compare("tags", filter.Contains, "a")},
		{`meta.created gt 2011-05-13T04:42:34Z`, filter.Compare{Attr: filter.Attr{Name: "meta", Sub: "created"}, Op: filter.Greater, Value: when}},
		{`size.width eq 1`, filter.Compare{Attr: filter.Attr{Name: "size", Sub: "width"}, Op: filter.Equal, Value: int64(1)}},

		{`parts eq "a"`, parts(compare("value", filter.Equal, "a"))},
		{`parts.value eq "a"`, parts(compare("value", filter.Equal, "a"))},
		{`parts.type pr`, parts(present("type"))},
		{`parts pr`, present("parts")},
		{`parts[TYPE eq "a"]`, parts(compare("type", filter.Equal, "a"))},
		{`parts[since gt "2011-05-13T04:42:34Z"]`, parts(compare("since", filter.Greater, when))},
		{`tags[value eq "a"]`, filter.ValuePath{Attr: filter.Attr{Name: "tags"}, Filter: compare("value", filter.Equal, "a")}},

		{`label eq null`, filter.Not{Expr: present("label")}},
		{`label ne null`, present("label")},
		{`parts.type eq null`, filter.Not{Expr: parts(present("type"))}},
		{`not (label pr) and (code pr or tags pr)`, filter.And{filter.Not{Expr: present("label")}, filter.Or{present("code"), present("tags")}}},
	} {
		t.Run(tc.filter, func(t *testing.T) {
			must(t, h, 200, "GET", "/Widgets?filter="+url.QueryEscape(tc.filter), "")
			if !reflect.DeepEqual(got.Filter, tc.want) {
				t.Errorf("got %#v, want %#v", got.Filter, tc.want)
			}
		})
	}
	for _, f := range []string{
		`shoeSize eq 9`, `urn:example:2.0:Widget eq "a"`, `urn:x:y:label eq "a"`, `label.x eq "a"`, `meta eq "x"`,
		`secret eq "x"`, `secret pr`, `secret sw "a"`,
		`meta.location eq "x"`, `meta.resourceType eq "Widget"`,
		`count eq "1"`, `count eq x`, `count eq 1.5`, `count co 1`, `count eq 1e999`, `weight eq true`,
		`on gt true`, `on eq "x"`, `made eq "x"`, `made sw "2011"`, `image gt "x"`, `image co "x"`,
		`label gt null`, `size eq 1`, `size[width eq 1]`, `parts[shoeSize eq 1]`, `parts[parts.type eq "a"]`, `tags[type eq "a"]`,
		`not (secret pr)`, `label pr and secret pr`, `label pr or secret pr`, `label`,
	} {
		refuse(t, h, 400, "invalidFilter", "GET", "/Widgets?filter="+url.QueryEscape(f), "")
		refuse(t, h, 400, "invalidFilter", "POST", "/Widgets/.search", fmt.Sprintf(`{"filter": %q}`, f))
	}

	for _, tc := range []struct {
		query        string
		start, count int
		sortBy       filter.Attr
		descending   bool
	}{
		{"", 1, 10, filter.Attr{}, false},
		{"startIndex=3&count=2", 3, 2, filter.Attr{}, false},
		{"STARTINDEX=3&Count=2", 3, 2, filter.Attr{}, false},
		{"startIndex=0", 1, 10, filter.Attr{}, false},
		{"startIndex=-5&count=-1", 1, 0, filter.Attr{}, false},
		{"count=11", 1, 10, filter.Attr{}, false},
		{"startIndex=9223372036854775807", math.MaxInt, 10, filter.Attr{}, false},
		{"sortBy=LABEL", 1, 10, filter.Attr{Name: "label"}, false},
		{"sortBy=parts&sortOrder=Descending", 1, 10, filter.Attr{Name: "parts", Sub: "value"}, true},
		{"sortBy=" + colorURN + ":shade&sortOrder=ascending", 1, 10, filter.Attr{Schema: colorURN, Name: "shade"}, false},
		{"sortOrder=descending", 1, 10, filter.Attr{}, false},
		{"startIndex=&count=&sortBy=&sortOrder=", 1, 10, filter.Attr{}, false},
		{"startIndex=2&startIndex=3&count=4&count=5&sortBy=label&sortBy=code", 2, 4, filter.Attr{Name: "label"}, false},
	} {
		must(t, h, 200, "GET", "/Widgets?"+tc.query, "")
		if got.StartIndex != tc.start || got.Count != tc.count || got.SortBy != tc.sortBy || got.Descending != tc.descending {
			t.Errorf("?%s: got %+v", tc.query, got)
		}
	}
	must(t, h, 200, "POST", "/Widgets/.search", `{"startIndex": 3, "COUNT": 2, "sortBy": "label", "sortOrder": "descending", "filter": "label pr"}`)
	if got.StartIndex != 3 || got.Count != 2 || got.SortBy.Name != "label" || !got.Descending || got.Filter == nil {
		t.Errorf("a search request gave %+v", got)
	}

	for _, query := range []string{"count=x", "startIndex=1.5", "count=99999999999999999999", "filter=%zz"} {
		refuse(t, h, 400, "invalidValue", "GET", "/Widgets?"+query, "")
	}
	for _, sortBy := range []string{"shoeSize", "secret", "size", "a b", colorURN, "meta.location", `parts[type eq "a"]`} {
		refuse(t, h, 400, "invalidPath", "GET", "/Widgets?sortBy="+url.QueryEscape(sortBy), "")
	}
	for _, body := range []string{`{"count": "1"}`, `{"startIndex": 1.5}`, `{"attributes": "label"}`, `{"attributes": [1]}`, `{"excludedAttributes": ["a b"]}`} {
		refuse(t, h, 400, "invalidValue", "POST", "/Widgets/.search", body)
	}
	refuse(t, h, 400, "invalidSyntax", "POST", "/Widgets/.search", `[]`)
	refuse(t, h, 400, "invalidFilter", "POST", "/Widgets/.search", `{"filter": 1}`)

	t.Run("sorting off", func(t *testing.T) {
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{w}})
		must(t, h, 200, "GET", "/Widgets?sortBy=label", "")
		if got.SortBy != (filter.Attr{}) {
			t.Errorf("got %v", got.SortBy)
		}
	})
}

func TestRouting(t *testing.T) {
	h := newServer(t)
	path := create(t, h, "/Users", `{"userName": "a"}`)
	for _, tc := range []struct {
		method, path string
		status       int
		allow        string
	}{
		{"GET", "/", 404, ""},
		{"GET", "/users", 404, ""},
		{"GET", "/Users/a/b", 404, ""},
		{"DELETE", "/Users", 405, "GET, POST, HEAD"},
		{"POST", path, 405, "DELETE, GET, PATCH, PUT, HEAD"},
		{"GET", "/Bulk", 405, "POST"},
		{"POST", "/Schemas", 405, "GET, HEAD"},
		{"GET", "/Me", 501, ""},
		{"PATCH", "/Me/x", 501, ""},
		{"POST", "/.search", 501, ""},
	} {
		w := send(t, h, tc.method, tc.path, "")
		body := decodeObject(t, w.Body.String())
		if w.Code != tc.status || w.Header().Get("Allow") != tc.allow || body["status"] != fmt.Sprint(tc.status) {
			t.Errorf("%s %s: status %d, Allow %q\n%s", tc.method, tc.path, w.Code, w.Header().Get("Allow"), w.Body)
		}
		if ct := w.Header().Get("Content-Type"); ct != "application/scim+json" {
			t.Errorf("%s %s: Content-Type %q", tc.method, tc.path, ct)
		}
	}
	for _, target := range []string{"/Users/", "/Schemas/", path + "/", "/serviceConfiguration", "/Schemas/" + strings.ToLower(enterprise)} {
		must(t, h, 200, "GET", target, "")
	}
	if w := send(t, h, "HEAD", path, ""); w.Code != 200 {
		t.Errorf("HEAD: status %d", w.Code)
	}
}

func TestContentType(t *testing.T) {
	h := newServer(t)
	for ct, status := range map[string]int{
		"application/scim+json":                201,
		"Application/JSON; charset=utf-8":      201,
		"text/plain":                           415,
		"application/x-www-form-urlencoded; x": 415,
		"/":                                    415,
	} {
		if w := send(t, h, "POST", "/Groups", `{"displayName": "a"}`, "Content-Type", ct); w.Code != status {
			t.Errorf("%s: status %d, want %d", ct, w.Code, status)
		}
	}
}

func TestBaseURL(t *testing.T) {
	location := func(t *testing.T, h http.Handler, r *http.Request) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Header().Get("Location")
	}
	h := newServer(t)
	if got := location(t, http.StripPrefix("/scim/v2", h), httptest.NewRequest("GET", "/scim/v2/ServiceProviderConfig?x=y", nil)); got != "http://example.com/scim/v2/ServiceProviderConfig" {
		t.Errorf("below a path: %s", got)
	}
	r := httptest.NewRequest("GET", "/ServiceProviderConfig", nil)
	r.TLS = &tls.ConnectionState{}
	if got := location(t, h, r); got != "https://example.com/ServiceProviderConfig" {
		t.Errorf("over TLS: %s", got)
	}

	h = newHandler(t, scim.Config{
		ResourceTypes: resourceTypes(),
		BaseURL:       func(r *http.Request) string { return "https://scim.example.org/" + r.Header.Get("Tenant") + "/" },
	})
	r = httptest.NewRequest("GET", "/ServiceProviderConfig", nil)
	r.Header.Set("Tenant", "a")
	if got := location(t, h, r); got != "https://scim.example.org/a/ServiceProviderConfig" {
		t.Errorf("configured: %s", got)
	}
}

func TestLimits(t *testing.T) {
	h := newHandler(t, scim.Config{
		ResourceTypes: resourceTypes(),
		MaxBodySize:   300, MaxPatchOperations: 2, MaxBulkOperations: 2,
	})
	long := strings.Repeat("x", 300)
	refuse(t, h, 413, "", "POST", "/Users", `{"userName": "`+long+`"}`)
	refuse(t, h, 413, "", "POST", "/Bulk", `{"Operations": [], "x": "`+long+`"}`)
	refuse(t, h, 413, "", "POST", "/Users/.search", `{"filter": "`+long+`"}`)
	path := create(t, h, "/Users", `{"userName": "a"}`)
	const op = `{"op": "remove", "path": "title"}`
	must(t, h, 200, "PATCH", path, patchOps(op+","+op))
	refuse(t, h, 400, "invalidValue", "PATCH", path, patchOps(op+","+op+","+op))
	const bulkOp = `{"method": "DELETE", "path": "/Users/x"}`
	must(t, h, 200, "POST", "/Bulk", `{"Operations": [`+bulkOp+","+bulkOp+`]}`)
	refuse(t, h, 413, "", "POST", "/Bulk", `{"Operations": [`+bulkOp+","+bulkOp+","+bulkOp+`]}`)
	refuse(t, h, 400, "invalidFilter", "POST", "/Users/.search", `{"filter": "`+strings.Repeat("(", 40)+`"}`)
}

func TestDefaultLimitOfPatchOperations(t *testing.T) {
	h := newServer(t)
	path := create(t, h, "/Users", `{"userName": "a"}`)
	titles := func(n int) string {
		return patchOps(repeat(n, object(`{"op": "replace", "path": "title", "value": "%d"}`)))
	}
	must(t, h, 200, "PATCH", path, titles(1000))
	refuse(t, h, 400, "invalidValue", "PATCH", path, titles(1001))
}

func TestETag(t *testing.T) {
	h := newWidgets(t)
	path := create(t, h, "/Widgets", `{"label": "A"}`)
	for _, tc := range []struct {
		header string
		status int
	}{
		{`W/"1"`, 304}, {`"1"`, 304}, {`"0", W/"1"`, 304}, {`"0","1"`, 304}, {`*`, 304},
		{`"2"`, 200}, {`1`, 200}, {`"1`, 200}, {`"`, 200}, {`"0" "1`, 200}, {`W/`, 200}, {`,,`, 200}, {`"",`, 200},
	} {
		w := send(t, h, "GET", path, "", "If-None-Match", tc.header)
		if w.Code != tc.status || w.Header().Get("ETag") != `W/"1"` {
			t.Errorf("If-None-Match: %s: status %d, want %d", tc.header, w.Code, tc.status)
		}
	}

	const op = `{"op": "replace", "path": "count", "value": 1}`
	refuse(t, h, 412, "", "PATCH", path, patchOps(op), "If-Match", `W/"0"`)
	refuse(t, h, 412, "", "PUT", path, `{"label": "B"}`, "If-Match", `W/"0"`)
	refuse(t, h, 412, "", "DELETE", path, "", "If-Match", `W/"0"`)
	w := send(t, h, "PATCH", path, patchOps(op), "If-Match", `"0"`, "If-Match", `W/"1"`)
	if w.Code != 200 || w.Header().Get("ETag") != `W/"2"` {
		t.Errorf("status %d, ETag %q", w.Code, w.Header().Get("ETag"))
	}
	must(t, h, 200, "PUT", path, `{"label": "B"}`, "If-Match", "*")
	must(t, h, 204, "DELETE", path, "", "If-Match", `W/"3"`)

	if err := (scim.IfMatch{}).Check(""); err != nil {
		t.Errorf("the zero IfMatch: %v", err)
	}
}

// failing is a store whose methods return what the test chooses.
type failing struct {
	scim.Store
	resource scim.Resource
	err      error
}

func (f failing) Create(context.Context, scim.Resource, scim.Selection) (scim.Resource, error) {
	return f.resource, f.err
}

func (f failing) Get(context.Context, string, scim.Selection) (scim.Resource, error) {
	return f.resource, f.err
}

func (f failing) List(context.Context, scim.Query) (scim.Page, error) {
	return scim.Page{Resources: []scim.Resource{f.resource}, Total: 1}, f.err
}

func (f failing) Update(_ context.Context, _ string, _ scim.Selection, apply func(scim.Resource) (scim.Resource, error)) (scim.Resource, error) {
	if f.err != nil {
		return nil, f.err
	}
	return apply(f.resource)
}

func (f failing) Delete(context.Context, string, scim.IfMatch) error { return f.err }

func TestStoreErrors(t *testing.T) {
	requests := [][3]string{
		{"POST", "/Users", `{"userName": "a"}`},
		{"GET", "/Users/1", ``},
		{"GET", "/Users", ``},
		{"PUT", "/Users/1", `{"userName": "a"}`},
		{"PATCH", "/Users/1", patchOps(`{"op": "replace", "path": "title", "value": "x"}`)},
		{"DELETE", "/Users/1", ``},
	}
	for _, tc := range []struct {
		name     string
		store    failing
		status   int
		scimType string
		logged   string
	}{
		{"plain", failing{err: errors.New("password=hunter2")}, 500, "", "hunter2"},
		{"wrapped", failing{err: fmt.Errorf("saving: %w", scim.NotUnique("userName"))}, 409, "uniqueness", ""},
		{"not found", failing{err: scim.NotFound("1")}, 404, "", ""},
		{"of the host's choice", failing{err: &scim.Error{Status: 503, Detail: "Later"}}, 503, "", ""},
		{"status that is no error", failing{err: &scim.Error{Status: 200}}, 500, "", "scim: 200"},
		{"nil *Error", failing{err: (*scim.Error)(nil)}, 500, "", "request failed"},
		{"no id", failing{resource: scim.Resource{"userName": "a"}}, 500, "", "without an id"},
		{"nil", failing{}, 500, "", "without an id"},
		{"not JSON", failing{resource: scim.Resource{"id": "1", "title": make(chan int)}}, 500, "", "chan int"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			h := newHandler(t, scim.Config{
				Logger:        slog.New(slog.NewTextHandler(&log, nil)),
				ResourceTypes: []scim.ResourceType{scim.Users(tc.store)},
			})
			for _, r := range requests {
				if r[0] == "DELETE" && tc.store.err == nil {
					continue
				}
				log.Reset()
				w := send(t, h, r[0], r[1], r[2])
				body := decodeObject(t, w.Body.String())
				scimType, _ := body["scimType"].(string)
				if w.Code != tc.status || scimType != tc.scimType {
					t.Errorf("%s: status %d, scimType %q\n%s", r[0], w.Code, scimType, w.Body)
				}
				if tc.status == 500 && body["detail"] != "Internal error" {
					t.Errorf("%s: the client is told %q", r[0], body["detail"])
				}
				if (log.Len() > 0) != (tc.logged != "") || !strings.Contains(log.String(), tc.logged) {
					t.Errorf("%s: logged %q, want %q", r[0], log.String(), tc.logged)
				}
			}
		})
	}
}

// TestStoreTypes has a store return Go values that are not those of decoded JSON.
func TestStoreTypes(t *testing.T) {
	store := failing{resource: scim.Resource{
		"id": "1", "label": "A", "count": 3, "tags": []string{"a"}, "shoeSize": 9, "notes": nil,
		"made": time.Date(2011, 5, 13, 4, 42, 34, 0, time.UTC), "secret": "s",
		"parts": []map[string]any{{"value": "x", "maker": nil}},
		"meta":  scim.Meta{Version: `"abc"`, Location: "wrong"},
	}}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{widgets(store)}})
	const want = `{"id": "1", "label": "A", "count": 3, "tags": ["a"], "made": "2011-05-13T04:42:34Z", "parts": [{"value": "x"}],
		"meta": {"resourceType": "Widget", "location": "http://example.com/Widgets/1", "version": "\"abc\""}}`
	equal(t, must(t, h, 200, "GET", "/Widgets/1", ""), want)
	equal(t, must(t, h, 200, "PATCH", "/Widgets/1", patchOps(`{"op": "add", "path": "tags", "value": "a"}`)), want)
	if store.resource["tags"].([]string)[0] != "a" || store.resource["count"] != 3 {
		t.Errorf("the handler changed the store's resource: %v", store.resource)
	}
}

func TestResource(t *testing.T) {
	r, err := scim.NewResource(scim.User{UserName: "a", Active: new(false), Name: scim.Name{GivenName: "B"}})
	if err != nil {
		t.Fatal(err)
	}
	if want := (scim.Resource{"userName": "a", "active": false, "name": map[string]any{"givenName": "B"}}); !reflect.DeepEqual(r, want) {
		t.Errorf("got %v, want %v", r, want)
	}
	if r.Equal(scim.Resource{"userName": "a"}) || !r.Equal(r) {
		t.Error("Equal is wrong")
	}
	if !(scim.Resource{"n": int64(1), "x": nil}).Equal(scim.Resource{"n": 1}) {
		t.Error("Equal minds the types of numbers, or nil")
	}
	if (scim.Resource{"x": make(chan int)}).Equal(scim.Resource{"x": make(chan int)}) {
		t.Error("resources that are not JSON are equal")
	}
	for _, v := range []any{1, make(chan int), nil} {
		if r, err := scim.NewResource(v); err == nil {
			t.Errorf("NewResource(%T) returned %v", v, r)
		}
	}
	var user scim.User
	if err := (scim.Resource{"userName": 1}).Decode(&user); err == nil {
		t.Error("a number was decoded into a string")
	}
}

func TestErrorString(t *testing.T) {
	for want, err := range map[string]*scim.Error{
		"scim: 409 uniqueness: userName is already in use": scim.NotUnique("userName"),
		"scim: 404: Resource 1 not found":                  scim.NotFound("1"),
		"scim: 503":                                        {Status: 503},
	} {
		if err.Error() != want {
			t.Errorf("got %q, want %q", err, want)
		}
	}
}

// TestTenants serves two tenants from one handler, by the request's context.
func TestTenants(t *testing.T) {
	type key struct{}
	stores := map[string]*scimtest.Store{"a": {}, "b": {}}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, ResourceTypes: []scim.ResourceType{scim.Users(tenantStore{func(ctx context.Context) scim.Store {
		return stores[ctx.Value(key{}).(string)]
	}})}})
	tenant := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), key{}, name)))
		})
	}
	path := create(t, tenant("a"), "/Users", `{"userName": "x"}`)
	must(t, tenant("a"), 200, "GET", path, "")
	refuse(t, tenant("b"), 404, "", "GET", path, "")
	refuse(t, tenant("b"), 404, "", "PATCH", path, patchOps(`{"op": "remove", "path": "title"}`))
	got := must(t, tenant("b"), 200, "POST", "/Bulk", `{"Operations": [{"method": "DELETE", "path": "`+path+`"}]}`)
	if op := got["Operations"].([]any)[0].(map[string]any); op["status"] != "404" {
		t.Errorf("a bulk request of tenant b returned %v", op)
	}
}

type tenantStore struct {
	of func(context.Context) scim.Store
}

func (s tenantStore) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	return s.of(ctx).Create(ctx, r, sel)
}

func (s tenantStore) Get(ctx context.Context, id string, sel scim.Selection) (scim.Resource, error) {
	return s.of(ctx).Get(ctx, id, sel)
}

func (s tenantStore) List(ctx context.Context, q scim.Query) (scim.Page, error) {
	return s.of(ctx).List(ctx, q)
}

func (s tenantStore) Update(ctx context.Context, id string, sel scim.Selection, apply func(scim.Resource) (scim.Resource, error)) (scim.Resource, error) {
	return s.of(ctx).Update(ctx, id, sel, apply)
}

func (s tenantStore) Delete(ctx context.Context, id string, match scim.IfMatch) error {
	return s.of(ctx).Delete(ctx, id, match)
}
