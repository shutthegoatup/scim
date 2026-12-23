package scim_test

import (
	"encoding/json/v2"
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/scimtest"
)

// TestSchemasMatchRFC compares the served schemas with those of RFC 7643 §8.7.1.
func TestSchemasMatchRFC(t *testing.T) {
	b, err := os.ReadFile("testdata/rfc7643-schemas.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []map[string]any
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	got, _ := must(t, newServer(t), 200, "GET", "/Schemas", "")["Resources"].([]any)

	var differences []string
	for _, w := range want {
		i := slices.IndexFunc(got, func(g any) bool { return g.(map[string]any)["id"] == w["id"] })
		if i < 0 {
			t.Fatalf("%s is not served", w["id"])
		}
		g := got[i].(map[string]any)
		if g["name"] != w["name"] {
			t.Errorf("%s is called %v, want %v", w["id"], g["name"], w["name"])
		}
		differences = append(differences, compareAttributes(fmt.Sprint(w["name"]), g["attributes"], w["attributes"])...)
	}
	slices.Sort(differences)
	expected := []string{
		// The RFC's text says so, though its schema does not.
		"User.addresses.primary: added",
		"Group.members.display: added",
		// Errata 5368, 8471 and 8472.
		"Group.displayName.required: true, not false",
		"User.groups.$ref.referenceTypes: [Group], not [User Group]",
		"EnterpriseUser.manager.value.caseExact: true, not false",
		// An id is compared exactly wherever it is.
		"Group.members.value.caseExact: true, not false",
		"User.groups.value.caseExact: true, not false",
		// The handler makes it.
		"EnterpriseUser.manager.$ref.mutability: readOnly, not readWrite",
		"Group.members.$ref.mutability: readOnly, not immutable",
		// A member without its id says nothing.
		"Group.members.value.required: true, not false",
	}
	slices.Sort(expected)
	for _, d := range differences {
		if !slices.Contains(expected, d) {
			t.Errorf("not expected: %s", d)
		}
	}
	for _, e := range expected {
		if !slices.Contains(differences, e) {
			t.Errorf("expected, but not so: %s", e)
		}
	}
}

func compareAttributes(path string, got, want any) []string {
	var out []string
	byName := func(list any) map[string]map[string]any {
		m := map[string]map[string]any{}
		l, _ := list.([]any)
		for _, a := range l {
			a := a.(map[string]any)
			m[fmt.Sprint(a["name"])] = a
		}
		return m
	}
	g, w := byName(got), byName(want)
	for name := range g {
		if w[name] == nil {
			out = append(out, path+"."+name+": added")
		}
	}
	for name, a := range w {
		path := path + "." + name
		if g[name] == nil {
			out = append(out, path+": missing")
			continue
		}
		for _, k := range []string{"type", "multiValued", "required", "caseExact", "mutability", "returned", "uniqueness", "canonicalValues", "referenceTypes"} {
			gv, wv := g[name][k], a[k]
			if l, ok := wv.([]any); ok && len(l) == 0 {
				wv = nil
			}
			// The RFC leaves these out for booleans.
			if a["type"] == "boolean" && k == "caseExact" {
				wv = false
			}
			if a["type"] == "boolean" && k == "uniqueness" {
				wv = "none"
			}
			// RFC 7643 §2.3.6 and §2.3.7 make references and binaries exact, its schemas
			// do not. Complex attributes have neither characteristic.
			if k == "caseExact" && (a["type"] == "reference" || a["type"] == "binary") {
				wv = true
			}
			if a["type"] == "complex" && (k == "caseExact" || k == "uniqueness") {
				wv = nil
			}
			if !reflect.DeepEqual(gv, wv) {
				out = append(out, fmt.Sprintf("%s.%s: %v, not %v", path, k, gv, wv))
			}
		}
		out = append(out, compareAttributes(path, g[name]["subAttributes"], a["subAttributes"])...)
	}
	return out
}

// TestStructsMatchSchemas checks that the structs have a field for every attribute.
func TestStructsMatchSchemas(t *testing.T) {
	full := func(attrs []scim.Attribute) map[string]any { return fill(attrs) }
	user := full(scim.UserSchema().Attributes)
	user[enterprise] = full(scim.EnterpriseUserSchema().Attributes)
	for _, tc := range []struct {
		name string
		want map[string]any
		v    any
	}{
		{"User", user, &scim.User{}},
		{"Group", full(scim.GroupSchema().Attributes), &scim.Group{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.want["id"], tc.want["externalId"] = "1", "2"
			tc.want["meta"] = map[string]any{
				"resourceType": "x", "location": "x", "version": "x",
				"created": "2011-05-13T04:42:34Z", "lastModified": "2011-05-13T04:42:34Z",
			}
			if err := scim.Resource(tc.want).Decode(tc.v); err != nil {
				t.Fatal(err)
			}
			got, err := scim.NewResource(tc.v)
			if err != nil {
				t.Fatal(err)
			}
			if !got.Equal(tc.want) {
				t.Errorf("got\n%v\nwant\n%v", got, tc.want)
			}
		})
	}
}

func fill(attrs []scim.Attribute) map[string]any {
	m := map[string]any{}
	for _, a := range attrs {
		var v any = "x"
		switch a.Type {
		case scim.Boolean:
			v = true
		case scim.Complex:
			v = fill(a.SubAttributes)
		}
		if a.MultiValued {
			v = []any{v}
		}
		m[a.Name] = v
	}
	return m
}

func TestNewHandlerErrors(t *testing.T) {
	store := &scimtest.Store{}
	change := func(f func(*scim.ResourceType)) scim.Config {
		w := widgets(store)
		f(&w)
		return scim.Config{ResourceTypes: []scim.ResourceType{w}}
	}
	attribute := func(a scim.Attribute) scim.Config {
		return change(func(w *scim.ResourceType) { w.Schema.Attributes = append(w.Schema.Attributes, a) })
	}
	for _, tc := range []struct {
		want string
		cfg  scim.Config
	}{
		{`scim: no resource types`, scim.Config{}},
		{`scim: a limit is negative`, scim.Config{ResourceTypes: []scim.ResourceType{widgets(store)}, MaxResults: -1}},
		{`scim: resource type "Widget" is there twice`, scim.Config{ResourceTypes: []scim.ResourceType{widgets(store), widgets(store)}}},
		{`scim: resource type "": no name`, change(func(w *scim.ResourceType) { w.Name = "" })},
		{`scim: resource type "Widget": no store`, change(func(w *scim.ResourceType) { w.Store = nil })},
		{`scim: resource type "Widget": the endpoint "" is not a slash and a name`, change(func(w *scim.ResourceType) { w.Endpoint = "" })},
		{`scim: resource type "Widget": the endpoint "/a/{b}" is not a slash and a name`, change(func(w *scim.ResourceType) { w.Endpoint = "/a/{b}" })},
		{`scim: resource type "Widget": the endpoint "/schemas" is taken`, change(func(w *scim.ResourceType) { w.Endpoint = "/schemas" })},
		{`scim: resource type "Widget": the endpoint "/serviceConfiguration" is taken`, change(func(w *scim.ResourceType) { w.Endpoint = "/serviceConfiguration" })},
		{`scim: resource type "Widget": schema "Widget": the ID is not a URN`, change(func(w *scim.ResourceType) { w.Schema.ID = "Widget" })},
		{`scim: resource type "Widget": the schema "URN:EXAMPLE:2.0:WIDGET" is there twice`, change(func(w *scim.ResourceType) { w.Extensions[0].Schema.ID = "URN:EXAMPLE:2.0:WIDGET" })},
		{`scim: resource type "Widget": the attribute "externalID" is common to all resources and is not declared`, attribute(scim.Attribute{Name: "externalID"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": the attribute "LABEL" is there twice`, attribute(scim.Attribute{Name: "LABEL"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": "a.b" is not an attribute's name`, attribute(scim.Attribute{Name: "a.b"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": "" is not an attribute's name`, attribute(scim.Attribute{})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": unknown type "number"`, attribute(scim.Attribute{Name: "x", Type: "number"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": unknown mutability "x"`, attribute(scim.Attribute{Name: "x", Mutability: "x"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": unknown returned "x"`, attribute(scim.Attribute{Name: "x", Returned: "x"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": unknown uniqueness "x"`, attribute(scim.Attribute{Name: "x", Uniqueness: "x"})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": a complex attribute needs sub-attributes`, attribute(scim.Attribute{Name: "x", Type: scim.Complex})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": only a complex attribute has sub-attributes`, attribute(scim.Attribute{Name: "x", SubAttributes: []scim.Attribute{{Name: "y"}}})},
		{`scim: resource type "Widget": schema "urn:example:2.0:Widget": attribute "x": attribute "y": a sub-attribute cannot be complex`,
			attribute(scim.Attribute{Name: "x", Type: scim.Complex, SubAttributes: []scim.Attribute{{Name: "y", Type: scim.Complex}}})},
	} {
		h, err := scim.NewHandler(tc.cfg)
		if err == nil || err.Error() != tc.want || h != nil {
			t.Errorf("got %v, want %s", err, tc.want)
		}
	}
}

func TestDiscovery(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{widgets(&scimtest.Store{})}})
		equal(t, must(t, h, 200, "GET", "/ServiceProviderConfig", ""), `{
			"schemas": ["urn:ietf:params:scim:schemas:core:2.0:ServiceProviderConfig"],
			"patch": {"supported": true},
			"bulk": {"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
			"filter": {"supported": true, "maxResults": 200},
			"changePassword": {"supported": false},
			"sort": {"supported": false},
			"etag": {"supported": false},
			"authenticationSchemes": [],
			"meta": {"resourceType": "ServiceProviderConfig", "location": "http://example.com/ServiceProviderConfig"}
		}`)
	})
	t.Run("configured", func(t *testing.T) {
		h := newHandler(t, scim.Config{
			ResourceTypes: []scim.ResourceType{scim.Users(&scimtest.Store{})},
			Sort:          true, ETag: true, MaxBodySize: 1000, MaxResults: 5,
			DocumentationURI: "https://example.com/help",
			AuthenticationSchemes: []scim.AuthenticationScheme{
				{Type: "oauthbearertoken", Name: "Bearer token", Description: "A token from the settings page.", Primary: true},
			},
		})
		equal(t, must(t, h, 200, "GET", "/ServiceProviderConfig", ""), `{
			"documentationUri": "https://example.com/help",
			"patch": {"supported": true},
			"bulk": {"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
			"filter": {"supported": true, "maxResults": 5},
			"changePassword": {"supported": true},
			"sort": {"supported": true},
			"etag": {"supported": true},
			"authenticationSchemes": [
				{"type": "oauthbearertoken", "name": "Bearer token", "description": "A token from the settings page.", "primary": true}
			]
		}`)
		refuse(t, h, 501, "", "POST", "/Bulk", `{"Operations": []}`)
	})
	t.Run("bulk", func(t *testing.T) {
		h := newHandler(t, scim.Config{ResourceTypes: resourceTypes(), MaxBulkOperations: 7})
		equal(t, map[string]any{"bulk": must(t, h, 200, "GET", "/ServiceProviderConfig", "")["bulk"]},
			`{"bulk": {"supported": true, "maxOperations": 7, "maxPayloadSize": 4194304}}`)
	})
	t.Run("resource types", func(t *testing.T) {
		equal(t, must(t, newServer(t), 200, "GET", "/ResourceTypes/User", ""), `{
			"schemas": ["urn:ietf:params:scim:schemas:core:2.0:ResourceType"],
			"id": "User", "name": "User", "description": "User Account", "endpoint": "/Users",
			"schema": "urn:ietf:params:scim:schemas:core:2.0:User",
			"schemaExtensions": [{"schema": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User", "required": false}],
			"meta": {"resourceType": "ResourceType", "location": "http://example.com/ResourceTypes/User"}
		}`)
	})
	t.Run("schemas shared by resource types", func(t *testing.T) {
		a, b := widgets(&scimtest.Store{}), widgets(&scimtest.Store{})
		b.Name, b.Endpoint, b.Schema.ID = "Gadget", "/Gadgets", "urn:example:2.0:Gadget"
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{a, b}})
		if got := must(t, h, 200, "GET", "/Schemas", "")["totalResults"]; got != 3.0 {
			t.Errorf("%v schemas, want 3", got)
		}
		got := must(t, h, 200, "GET", "/Schemas/"+colorURN, "")
		equal(t, got, `{"id": "urn:example:2.0:Color", "attributes": [
			{"name": "name", "type": "string", "multiValued": false, "required": true, "caseExact": false, "mutability": "readWrite", "returned": "default", "uniqueness": "none"},
			{"name": "shade", "type": "string", "multiValued": false, "required": false, "caseExact": false, "mutability": "readWrite", "returned": "default", "uniqueness": "none"},
			{"name": "origin", "type": "string", "multiValued": false, "required": false, "caseExact": false, "mutability": "immutable", "returned": "default", "uniqueness": "none"}
		]}`)
	})
	t.Run("filters are refused", func(t *testing.T) {
		h := newServer(t)
		refuse(t, h, 403, "", "GET", `/Schemas?filter=id eq "x"`, "")
		refuse(t, h, 403, "", "GET", `/ResourceTypes?filter=id eq "x"`, "")
	})
}

func TestRequiredExtensionIsDiscovered(t *testing.T) {
	for _, required := range []bool{true, false} {
		w := widgets(newStore())
		w.Extensions[0].Required = required
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{w}})
		got := must(t, h, 200, "GET", "/ResourceTypes/Widget", "")["schemaExtensions"]
		if want := []any{map[string]any{"schema": colorURN, "required": required}}; !reflect.DeepEqual(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
}
