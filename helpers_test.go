package scim_test

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

const enterprise = resources.EnterpriseUserSchemaID

func send(t testing.TB, h http.Handler, method, target, body string, header ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, strings.NewReplacer(" ", "%20", `"`, "%22").Replace(target), strings.NewReader(body))
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Add(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// must sends a request that must be answered with the status, and returns the body.
func must(t testing.TB, h http.Handler, status int, method, target, body string, header ...string) map[string]any {
	t.Helper()
	w := send(t, h, method, target, body, header...)
	if w.Code != status {
		t.Fatalf("%s %s: status %d, want %d\n%s\n%s", method, target, w.Code, status, body, w.Body)
	}
	if w.Body.Len() == 0 {
		return nil
	}
	return decodeObject(t, w.Body.String())
}

// refuse sends a request that must be refused with the status and scimType, and returns the
// detail.
func refuse(t testing.TB, h http.Handler, status int, scimType, method, target, body string, header ...string) string {
	t.Helper()
	got := must(t, h, status, method, target, body, header...)
	if s, _ := got["scimType"].(string); s != scimType {
		t.Errorf("%s %s: scimType %q, want %q\n%s\n%v", method, target, s, scimType, body, got["detail"])
	}
	detail, _ := got["detail"].(string)
	return detail
}

func decodeObject(t testing.TB, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("%v\n%s", err, s)
	}
	return m
}

// equal compares a resource with JSON, but for its meta, id and schemas.
func equal(t testing.TB, got map[string]any, want string) {
	t.Helper()
	w := decodeObject(t, want)
	g := map[string]any{}
	for k, v := range got {
		if _, asked := w[k]; asked || k != "meta" && k != "id" && k != "schemas" {
			g[k] = v
		}
	}
	if !reflect.DeepEqual(g, w) {
		t.Errorf("got\n%v\nwant\n%v", g, w)
	}
}

func patchOps(ops string) string {
	return `{"schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"], "Operations": [` + ops + `]}`
}

const widgetURN, colorURN = "urn:example:2.0:Widget", "urn:example:2.0:Color"

// widgets is a resource type with an attribute of every kind.
func widgets(store scim.Store) scim.ResourceType {
	return scim.ResourceType{
		Name: "Widget", Endpoint: "/Widgets", Store: store,
		Schema: scim.Schema{ID: widgetURN, Attributes: []scim.Attribute{
			{Name: "label", Required: true},
			{Name: "serial", Mutability: scim.Immutable},
			{Name: "stock", Type: scim.Integer, Mutability: scim.ReadOnly},
			{Name: "secret", Mutability: scim.WriteOnly, Returned: scim.ReturnedNever},
			{Name: "code", Returned: scim.ReturnedAlways, CaseExact: true},
			{Name: "notes", Returned: scim.ReturnedRequest},
			{Name: "count", Type: scim.Integer},
			{Name: "weight", Type: scim.Decimal},
			{Name: "made", Type: scim.DateTime},
			{Name: "image", Type: scim.Binary},
			{Name: "home", Type: scim.Reference, ReferenceTypes: []string{"external"}},
			{Name: "on", Type: scim.Boolean},
			{Name: "tags", MultiValued: true},
			{Name: "size", Type: scim.Complex, SubAttributes: []scim.Attribute{
				{Name: "width", Type: scim.Integer, Required: true},
				{Name: "unit", Mutability: scim.Immutable},
				{Name: "area", Type: scim.Integer, Mutability: scim.ReadOnly},
				{Name: "note", Returned: scim.ReturnedRequest},
			}},
			{Name: "parts", Type: scim.Complex, MultiValued: true, SubAttributes: []scim.Attribute{
				{Name: "value"},
				{Name: "type"},
				{Name: "primary", Type: scim.Boolean},
				{Name: "maker", Mutability: scim.Immutable},
				{Name: "since", Type: scim.DateTime},
			}},
		}},
		Extensions: []scim.Extension{{Schema: scim.Schema{ID: colorURN, Attributes: []scim.Attribute{
			{Name: "name", Required: true},
			{Name: "shade"},
			{Name: "origin", Mutability: scim.Immutable},
		}}}},
	}
}

func newWidgets(t testing.TB) http.Handler {
	return newHandler(t, scim.Config{Sort: true, ETag: true, ResourceTypes: []scim.ResourceType{widgets(&scimtest.Store{})}})
}

// create creates a resource and returns its path.
func create(t testing.TB, h http.Handler, endpoint, body string) string {
	t.Helper()
	id, _ := must(t, h, 201, "POST", endpoint, body)["id"].(string)
	return endpoint + "/" + id
}

func newStore() scim.Store { return &scimtest.Store{} }

func resourceTypes() []scim.ResourceType {
	return []scim.ResourceType{resources.Users(newStore()), resources.Groups(newStore())}
}

// createAny creates a user, group or widget, whichever body is.
func createAny(t testing.TB, h http.Handler, body string) string {
	t.Helper()
	m := decodeObject(t, body)
	switch {
	case m["userName"] != nil:
		return create(t, h, "/Users", body)
	case m["displayName"] != nil:
		return create(t, h, "/Groups", body)
	}
	return create(t, h, "/Widgets", body)
}

func encode(t testing.TB, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
