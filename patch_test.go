package scim_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
)

func TestPatch(t *testing.T) {
	const (
		user = `{
			"userName": "bjensen", "title": "Guide", "active": true,
			"name": {"givenName": "Barbara", "familyName": "Jensen"},
			"emails": [
				{"value": "bjensen@example.com", "type": "work", "primary": true},
				{"value": "babs@jensen.org", "type": "home"}
			],
			"addresses": [
				{"type": "work", "streetAddress": "100 Universal City Plaza", "locality": "Hollywood", "primary": false},
				{"type": "home", "streetAddress": "456 Hollywood Blvd", "locality": "Hollywood", "primary": true}
			],
			"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"department": "Tours", "manager": {"value": "1"}}
		}`
		group = `{"displayName": "Tour Guides", "members": [
			{"value": "2819c223", "display": "Babs Jensen", "type": "User"},
			{"value": "902c246b", "display": "Mandy Pepperidge"}
		]}`
		widget = `{"label": "A", "serial": "1", "secret": "s", "count": 1, "tags": ["red", "Blue"],
			"size": {"width": 2, "unit": "cm"},
			"parts": [{"value": "cog", "maker": "Acme"}, {"value": "wheel", "type": "big"}, {"type": "loose"}],
			"urn:example:2.0:Color": {"name": "red", "origin": "Rome"}}`
	)
	h := newHandler(t, scim.Config{ResourceTypes: append(resourceTypes(), widgets(newStore()))})

	for _, tc := range []struct {
		name string
		on   string
		ops  string
		// want has the attributes that change, null for one that is gone.
		want string
	}{
		// The examples of RFC 7644 §3.5.2.
		{"RFC add member", group, `{"op": "add", "path": "members", "value": [{"display": "James Smith", "$ref": "https://example.com/v2/Users/08e1d05d", "value": "08e1d05d"}]}`,
			`{"members": [{"$ref": "http://example.com/Users/2819c223", "value": "2819c223", "display": "Babs Jensen", "type": "User"}, {"value": "902c246b", "display": "Mandy Pepperidge"}, {"display": "James Smith", "value": "08e1d05d"}]}`},
		{"RFC add attributes", user, `{"op": "add", "value": {"emails": [{"value": "babs@example.org", "type": "other"}], "nickname": "Babs"}}`,
			`{"nickName": "Babs", "emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "babs@jensen.org", "type": "home"}, {"value": "babs@example.org", "type": "other"}]}`},
		{"RFC remove member", group, `{"op": "remove", "path": "members[value eq \"2819c223\"]"}`,
			`{"members": [{"value": "902c246b", "display": "Mandy Pepperidge"}]}`},
		{"RFC remove members", group, `{"op": "remove", "path": "members"}`, `{"members": null}`},
		{"RFC remove value", user, `{"op": "remove", "path": "emails[type eq \"work\" and value ew \"example.com\"]"}`,
			`{"emails": [{"value": "babs@jensen.org", "type": "home"}]}`},
		{"RFC remove and add member", group, `{"op": "remove", "path": "members[value eq\"2819c223\"]"}, {"op": "add", "path": "members", "value": [{"value": "08e1d05d"}]}`,
			`{"members": [{"value": "902c246b", "display": "Mandy Pepperidge"}, {"value": "08e1d05d"}]}`},
		{"RFC replace members", group, `{"op": "replace", "path": "members", "value": [{"value": "08e1d05d"}]}`, `{"members": [{"value": "08e1d05d"}]}`},
		{"RFC replace address", user, `{"op": "replace", "path": "addresses[type eq \"work\"]", "value": {"type": "work", "streetAddress": "911 Universal City Plaza", "region": "CA", "primary": true}}`,
			`{"addresses": [{"type": "work", "streetAddress": "911 Universal City Plaza", "region": "CA", "primary": true}, {"type": "home", "streetAddress": "456 Hollywood Blvd", "locality": "Hollywood", "primary": false}]}`},
		{"RFC replace street", user, `{"op": "replace", "path": "addresses[type eq \"work\"].streetAddress", "value": "1010 Broadway Ave"}`,
			`{"addresses": [{"type": "work", "streetAddress": "1010 Broadway Ave", "locality": "Hollywood", "primary": false}, {"type": "home", "streetAddress": "456 Hollywood Blvd", "locality": "Hollywood", "primary": true}]}`},
		{"RFC replace attributes", user, `{"op": "replace", "value": {"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "babs@jensen.org", "type": "home"}], "nickname": "Babs"}}`,
			`{"nickName": "Babs"}`},

		// Single values.
		{"add replaces", user, `{"op": "add", "path": "title", "value": "Boss"}`, `{"title": "Boss"}`},
		{"empty string", user, `{"op": "replace", "path": "title", "value": ""}`, `{"title": ""}`},
		{"remove ignores the value", user, `{"op": "remove", "path": "title", "value": "x"}`, `{"title": null}`},
		{"remove what is not there", user, `{"op": "remove", "path": "nickName"}`, `{}`},
		{"no path, null", user, `{"op": "add", "value": {"title": null}}`, `{"title": null}`},
		{"no path, unknown and readOnly attributes", user, `{"op": "replace", "value": {"shoeSize": 9, "department": "x", "id": "x", "groups": [], "schemas": [], "meta": {}, "title": "Boss"}}`, `{"title": "Boss"}`},
		{"no path, paths with filters", user, `{"op": "replace", "value": {"emails[type eq \"home\"].value": "new@jensen.org"}}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "new@jensen.org", "type": "home"}]}`},
		{"no path, the core schema's URN", user, `{"op": "replace", "value": {"urn:ietf:params:scim:schemas:core:2.0:User": {"title": "Boss"}}}`, `{"title": "Boss"}`},
		{"core URN", user, `{"op": "replace", "path": "urn:ietf:params:scim:schemas:core:2.0:User:name.givenName", "value": "Babs"}`, `{"name": {"givenName": "Babs", "familyName": "Jensen"}}`},
		{"members of the message in other cases", user, `{"OP": "REPLACE", "Path": "title", "VALUE": "Boss"}`, `{"title": "Boss"}`},
		{"empty path", user, `{"op": "replace", "path": "", "value": {"title": "Boss"}}`, `{"title": "Boss"}`},

		// Complex values.
		{"remove sub-attribute", user, `{"op": "remove", "path": "name.givenName"}`, `{"name": {"familyName": "Jensen"}}`},
		{"remove the last sub-attribute", user, `{"op": "remove", "path": "name.givenName"}, {"op": "remove", "path": "name.familyName"}`, `{"name": null}`},
		{"replace with null sub-attribute", user, `{"op": "replace", "path": "name", "value": {"givenName": null, "middleName": "Jane"}}`, `{"name": {"familyName": "Jensen", "middleName": "Jane"}}`},
		{"a new manager", user, `{"op": "replace", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:manager", "value": {"value": "2"}}`,
			`{"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"department": "Tours", "manager": {"value": "2", "$ref": "http://example.com/Users/2"}}}`},
		{"the same manager", user, `{"op": "replace", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:manager", "value": "1"}`, `{}`},
		{"manager.displayName is ignored", user, `{"op": "replace", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User:manager", "value": {"displayName": "x"}}`, `{}`},

		// Extensions.
		{"replace extension keeps the rest", user, `{"op": "replace", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User", "value": {"division": "Parks"}}`,
			`{"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"department": "Tours", "division": "Parks", "manager": {"value": "1", "$ref": "http://example.com/Users/1"}}}`},
		{"remove extension", user, `{"op": "remove", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"}`,
			`{"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": null, "schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"]}`},
		{"replace extension with null", user, `{"op": "replace", "path": "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User", "value": null}`,
			`{"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": null}`},
		{"remove an extension with required attributes", `{"label": "A", "urn:example:2.0:Color": {"name": "red", "shade": "dark"}}`, `{"op": "remove", "path": "urn:example:2.0:Color"}`,
			`{"urn:example:2.0:Color": null}`},

		// Multi-valued attributes.
		{"add a value that is there", user, `{"op": "add", "path": "emails", "value": [{"value": "BABS@jensen.org", "type": "home"}]}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "BABS@jensen.org", "type": "home"}]}`},
		{"add the same value with another type", user, `{"op": "add", "path": "emails", "value": [{"value": "babs@jensen.org", "type": "other"}]}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "babs@jensen.org", "type": "home"}, {"value": "babs@jensen.org", "type": "other"}]}`},
		{"add one value without a list", user, `{"op": "add", "path": "phoneNumbers", "value": {"value": "1"}}`, `{"phoneNumbers": [{"value": "1"}]}`},
		{"add primary", user, `{"op": "add", "path": "emails", "value": [{"value": "new@example.com", "primary": true}]}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": false}, {"value": "babs@jensen.org", "type": "home"}, {"value": "new@example.com", "primary": true}]}`},
		{"make primary", user, `{"op": "replace", "path": "emails[type eq \"home\"].primary", "value": "True"}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": false}, {"value": "babs@jensen.org", "type": "home", "primary": true}]}`},
		{"replace with an empty list", user, `{"op": "replace", "path": "emails", "value": []}`, `{"emails": null}`},
		{"add an empty list", user, `{"op": "add", "path": "emails", "value": []}`, `{}`},
		{"remove an empty list", group, `{"op": "remove", "path": "members", "value": []}`, `{}`},
		{"sub-attribute of all values", user, `{"op": "replace", "path": "addresses.locality", "value": "Burbank"}`,
			`{"addresses": [{"type": "work", "streetAddress": "100 Universal City Plaza", "locality": "Burbank", "primary": false}, {"type": "home", "streetAddress": "456 Hollywood Blvd", "locality": "Burbank", "primary": true}]}`},
		{"value of no values", user, `{"op": "add", "path": "phoneNumbers.value", "value": "1"}`, `{"phoneNumbers": [{"value": "1"}]}`},
		{"remove sub-attribute of a match", user, `{"op": "remove", "path": "addresses[type eq \"home\"].locality"}`,
			`{"addresses": [{"type": "work", "streetAddress": "100 Universal City Plaza", "locality": "Hollywood", "primary": false}, {"type": "home", "streetAddress": "456 Hollywood Blvd", "primary": true}]}`},
		{"add to a match", user, `{"op": "add", "path": "emails[type eq \"home\"]", "value": {"display": "Babs"}}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "babs@jensen.org", "type": "home", "display": "Babs"}]}`},
		{"add with no match", user, `{"op": "add", "path": "emails[type eq \"other\"]", "value": {"value": "new@example.com"}}`,
			`{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}, {"value": "babs@jensen.org", "type": "home"}, {"value": "new@example.com", "type": "other"}]}`},
		{"create from two conditions", user, `{"op": "add", "path": "phoneNumbers[type eq \"work\" and primary eq true].value", "value": "1"}`, `{"phoneNumbers": [{"value": "1", "type": "work", "primary": true}]}`},
		{"filter with not", user, `{"op": "remove", "path": "emails[not (type eq \"work\")]"}`, `{"emails": [{"value": "bjensen@example.com", "type": "work", "primary": true}]}`},
		{"remove values listed without a value", user, `{"op": "remove", "path": "addresses", "value": [{"type": "home", "locality": "Hollywood"}]}`,
			`{"addresses": [{"type": "work", "streetAddress": "100 Universal City Plaza", "locality": "Hollywood", "primary": false}]}`},
		{"remove a value and its other details", group, `{"op": "remove", "path": "members", "value": [{"value": "2819c223", "display": "renamed since"}]}`, `{"members": [{"value": "902c246b", "display": "Mandy Pepperidge"}]}`},
		{"ids are case-exact", group, `{"op": "remove", "path": "members[value eq \"2819C223\"]"}`, `{}`},
		{"member's displayName", group, `{"op": "replace", "path": "members[value eq \"2819c223\"].displayName", "value": "Babs"}`,
			`{"members": [{"$ref": "http://example.com/Users/2819c223", "value": "2819c223", "display": "Babs", "type": "User"}, {"value": "902c246b", "display": "Mandy Pepperidge"}]}`},
		{"add types to a value without one", `{"label": "A", "parts": [{"value": "x"}]}`,
			`{"op": "add", "path": "parts", "value": [{"value": "x", "type": "a"}, {"value": "x", "type": "b"}, {"value": "x"}]}`,
			`{"parts": [{"value": "x", "type": "a"}, {"value": "x", "type": "b"}]}`},
		{"add strings", widget, `{"op": "add", "path": "tags", "value": ["blue", "green"]}`, `{"tags": ["red", "Blue", "green"]}`},
		{"remove a string by list", widget, `{"op": "remove", "path": "tags", "value": ["BLUE"]}`, `{"tags": ["red"]}`},
		{"remove a string by filter", widget, `{"op": "remove", "path": "tags[value sw \"r\"]"}`, `{"tags": ["Blue"]}`},
		{"replace a string by filter", widget, `{"op": "replace", "path": "tags[value eq \"red\"]", "value": "pink"}`, `{"tags": ["pink", "Blue"]}`},
		{"a date in a filter becomes a value", widget, `{"op": "add", "path": "parts[since eq \"2011-05-13T04:42:34Z\"].value", "value": "new"}`,
			`{"parts": [{"value": "cog", "maker": "Acme"}, {"value": "wheel", "type": "big"}, {"type": "loose"}, {"value": "new", "since": "2011-05-13T04:42:34Z"}]}`},

		// Immutable attributes.
		{"set immutable to the same", widget, `{"op": "replace", "path": "serial", "value": "1"}`, `{}`},
		{"set immutable that has no value", widget, `{"op": "add", "path": "parts[value eq \"wheel\"].maker", "value": "Acme"}`,
			`{"parts": [{"value": "cog", "maker": "Acme"}, {"value": "wheel", "type": "big", "maker": "Acme"}, {"type": "loose"}]}`},
		{"replace a value and keep what is immutable", widget, `{"op": "replace", "path": "parts[value eq \"cog\"]", "value": {"type": "small"}}`,
			`{"parts": [{"value": "cog", "maker": "Acme", "type": "small"}, {"value": "wheel", "type": "big"}, {"type": "loose"}]}`},
		{"replace all values, immutable ones too", widget, `{"op": "replace", "path": "parts", "value": [{"value": "cog", "maker": "Other"}]}`, `{"parts": [{"value": "cog", "maker": "Other"}]}`},
		{"writeOnly", widget, `{"op": "replace", "path": "secret", "value": "t"}`, `{}`},
		{"whole number", widget, `{"op": "replace", "path": "count", "value": 2.0}`, `{"count": 2}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := createAny(t, h, tc.on)
			want := must(t, h, 200, "GET", path, "")
			for k, v := range decodeObject(t, tc.want) {
				if want[k] = v; v == nil {
					delete(want, k)
				}
			}
			got := must(t, h, 200, "PATCH", path, patchOps(tc.ops))
			delete(want, "meta")
			stored := must(t, h, 200, "GET", path, "")
			if !reflect.DeepEqual(got, stored) {
				t.Errorf("PATCH returned\n%v\nbut GET\n%v", got, stored)
			}
			if _, ok := decodeObject(t, tc.want)["schemas"]; !ok {
				delete(want, "schemas")
				delete(got, "schemas")
			}
			delete(got, "meta")
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got\n%v\nwant\n%v", got, want)
			}
		})
	}

	for _, tc := range []struct {
		name     string
		on       string
		ops      string
		scimType string
	}{
		{"no operations", user, ``, "invalidSyntax"},
		{"operation is not an object", user, `1`, "invalidSyntax"},
		{"no op", user, `{"path": "title", "value": "x"}`, "invalidSyntax"},
		{"unknown op", user, `{"op": "copy", "path": "title", "value": "x"}`, "invalidSyntax"},
		{"path is not a string", user, `{"op": "add", "path": 1, "value": "x"}`, "invalidPath"},
		{"no value", user, `{"op": "add", "path": "title"}`, "invalidValue"},
		{"no path, value is not an object", user, `{"op": "add", "value": "x"}`, "invalidValue"},
		{"no path, wrong type", user, `{"op": "add", "value": {"active": "maybe"}}`, "invalidValue"},
		{"no path, an attribute twice", user, `{"op": "add", "value": {"title": "x", "TITLE": "y"}}`, "invalidSyntax"},
		{"no path, extension is not an object", user, `{"op": "add", "value": {"` + enterprise + `": "x"}}`, "invalidSyntax"},
		{"remove without a path", user, `{"op": "remove", "value": {"title": "x"}}`, "noTarget"},

		{"unknown attribute", user, `{"op": "add", "path": "shoeSize", "value": 9}`, "invalidPath"},
		{"unknown sub-attribute", user, `{"op": "add", "path": "name.nick", "value": "x"}`, "invalidPath"},
		{"unknown URN", user, `{"op": "add", "path": "urn:example:2.0:User:x", "value": "x"}`, "invalidPath"},
		{"the core schema's URN", user, `{"op": "add", "path": "` + resources.UserSchemaID + `", "value": {}}`, "invalidPath"},
		{"malformed path", user, `{"op": "add", "path": "emails[type eq]", "value": "x"}`, "invalidPath"},
		{"filter on a single value", user, `{"op": "add", "path": "name[givenName eq \"x\"]", "value": "x"}`, "invalidPath"},
		{"filter with an unknown attribute", user, `{"op": "remove", "path": "emails[x eq \"x\"]"}`, "invalidFilter"},
		{"filter with the wrong type", user, `{"op": "remove", "path": "emails[primary eq \"x\"]"}`, "invalidFilter"},
		{"filter in dotted form", user, `{"op": "remove", "path": "emails[emails.type eq \"x\"]"}`, "invalidFilter"},

		{"id", user, `{"op": "replace", "path": "id", "value": "x"}`, "mutability"},
		{"schemas", user, `{"op": "replace", "path": "schemas", "value": []}`, "mutability"},
		{"meta", user, `{"op": "replace", "path": "meta.created", "value": "x"}`, "mutability"},
		{"readOnly attribute", user, `{"op": "add", "path": "groups", "value": [{"value": "x"}]}`, "mutability"},
		{"readOnly sub-attribute", user, `{"op": "add", "path": "` + enterprise + `:manager.displayName", "value": "x"}`, "mutability"},
		{"remove required", user, `{"op": "remove", "path": "userName"}`, "mutability"},
		{"required null", user, `{"op": "replace", "path": "userName", "value": null}`, "mutability"},
		{"required empty", user, `{"op": "replace", "path": "userName", "value": ""}`, "invalidValue"},
		{"remove required sub-attribute", group, `{"op": "remove", "path": "members[display pr].value"}`, "mutability"},

		{"wrong type", user, `{"op": "replace", "path": "title", "value": 1}`, "invalidValue"},
		{"several for one", user, `{"op": "replace", "path": "title", "value": ["a", "b"]}`, "invalidValue"},
		{"complex as a string", user, `{"op": "replace", "path": "name", "value": "Babs"}`, "invalidValue"},
		{"member without value", group, `{"op": "add", "path": "members", "value": [{"display": "x"}]}`, "invalidValue"},
		{"two primary", user, `{"op": "add", "path": "emails", "value": [{"value": "a", "primary": true}, {"value": "b", "primary": true}]}`, "invalidValue"},
		{"primary for all", user, `{"op": "replace", "path": "emails.primary", "value": true}`, "invalidValue"},
		{"list for a match", user, `{"op": "replace", "path": "emails[type eq \"work\"]", "value": [{"value": "a"}, {"value": "b"}]}`, "invalidValue"},
		{"nothing for a match", user, `{"op": "replace", "path": "emails[type eq \"work\"]", "value": {}}`, "invalidValue"},
		{"remove nulls", group, `{"op": "remove", "path": "members", "value": [null]}`, "invalidValue"},

		{"replace whole value with no match", user, `{"op": "replace", "path": "emails[type eq \"other\"]", "value": {"value": "x"}}`, "noTarget"},
		{"no member with the id", group, `{"op": "replace", "path": "members[value eq \"x\"].display", "value": "x"}`, "noTarget"},
		{"no match for more than equality", user, `{"op": "add", "path": "emails[type ne \"work\" and type ne \"home\"].value", "value": "x"}`, "noTarget"},
		{"detail of no values", user, `{"op": "add", "path": "phoneNumbers.type", "value": "x"}`, "noTarget"},

		{"immutable", widget, `{"op": "replace", "path": "serial", "value": "2"}`, "mutability"},
		{"remove immutable", widget, `{"op": "remove", "path": "serial"}`, "mutability"},
		{"immutable sub-attribute", widget, `{"op": "replace", "path": "size.unit", "value": "m"}`, "mutability"},
		{"immutable in the complex value", widget, `{"op": "replace", "path": "size", "value": {"unit": "m"}}`, "mutability"},
		{"immutable in a match", widget, `{"op": "replace", "path": "parts[value eq \"cog\"]", "value": {"maker": "Other"}}`, "mutability"},
		{"immutable of a match", widget, `{"op": "replace", "path": "parts[value eq \"cog\"].maker", "value": "Other"}`, "mutability"},
		{"immutable of an extension", widget, `{"op": "remove", "path": "urn:example:2.0:Color"}`, "mutability"},
		{"remove writeOnly", widget, `{"op": "remove", "path": "secret"}`, "mutability"},
		{"required sub-attribute", widget, `{"op": "remove", "path": "size.width"}`, "mutability"},
		{"required in an extension", widget, `{"op": "remove", "path": "urn:example:2.0:Color:name"}`, "mutability"},
	} {
		t.Run("refused "+tc.name, func(t *testing.T) {
			path := createAny(t, h, tc.on)
			before := must(t, h, 200, "GET", path, "")
			refuse(t, h, 400, tc.scimType, "PATCH", path, patchOps(tc.ops))
			if tc.ops != "" {
				// An operation that is fine must be undone.
				refuse(t, h, 400, tc.scimType, "PATCH", path, patchOps(`{"op": "replace", "path": "externalId", "value": "x"}, `+tc.ops))
			}
			if after := must(t, h, 200, "GET", path, ""); !reflect.DeepEqual(after, before) {
				t.Errorf("changed\n%v\nto\n%v", before, after)
			}
		})
	}

	t.Run("refused extension without its required attribute", func(t *testing.T) {
		path := createAny(t, h, `{"label": "A"}`)
		detail := refuse(t, h, 400, "invalidValue", "PATCH", path, patchOps(`{"op": "add", "path": "urn:example:2.0:Color:shade", "value": "dark"}`))
		if !strings.Contains(detail, "urn:example:2.0:Color:name is required") {
			t.Errorf("detail %q", detail)
		}
	})
	t.Run("refused filter that empties a required list", func(t *testing.T) {
		users := resources.Users(newStore())
		for i := range users.Schema.Attributes {
			users.Schema.Attributes[i].Required = users.Schema.Attributes[i].Name == "emails"
		}
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{users}})
		path := create(t, h, "/Users", `{"userName": "a", "emails": ["a", "b"]}`)
		unchanged(t, h, "mutability", "PATCH", path, patchOps(`{"op": "remove", "path": "emails[value pr]"}`))
		must(t, h, 200, "PATCH", path, patchOps(`{"op": "remove", "path": "emails[value eq \"a\"]"}`))
	})
	t.Run("without a change", func(t *testing.T) {
		path := createAny(t, h, group)
		before := must(t, h, 200, "GET", path, "")
		after := must(t, h, 200, "PATCH", path, patchOps(`{"op": "add", "path": "members", "value": [{"value": "2819c223"}]}`))
		if !reflect.DeepEqual(after, before) {
			t.Errorf("adding a member who is there changed\n%v\nto\n%v", before, after)
		}
	})
}
