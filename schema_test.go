package scim_test

import (
	"reflect"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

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
			ResourceTypes: []scim.ResourceType{resources.Users(&scimtest.Store{})},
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
