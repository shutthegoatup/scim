package resources_test

import (
	"encoding/json/v2"
	"fmt"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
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
	h, err := scim.NewHandler(scim.Config{ResourceTypes: []scim.ResourceType{
		resources.Users(&scimtest.Store{}), resources.Groups(&scimtest.Store{}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/Schemas", nil))
	var page struct{ Resources []any }
	if err := json.UnmarshalRead(w.Body, &page); w.Code != 200 || err != nil {
		t.Fatalf("GET /Schemas: status %d, %v", w.Code, err)
	}
	got := page.Resources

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
	user := full(resources.UserSchema().Attributes)
	user[resources.EnterpriseUserSchemaID] = full(resources.EnterpriseUserSchema().Attributes)
	for _, tc := range []struct {
		name string
		want map[string]any
		v    any
	}{
		{"User", user, &resources.User{}},
		{"Group", full(resources.GroupSchema().Attributes), &resources.Group{}},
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
