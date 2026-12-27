package scim_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

const (
	fullUser = `{"userName": "bjensen", "active": false, "title": "Guide", "name": {"givenName": "Babs"},
		"emails": [{"value": "a@example.com", "type": "work", "display": "A"}, {"value": "b@example.com", "type": "home"}],
		"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"department": "Tours", "manager": {"value": "1"}}}`
	fullGroup = `{"displayName": "G", "members": [{"value": "a", "type": "User"}, {"value": "b"}]}`
)

// unchanged checks that a request is refused and leaves the resource as it was.
func unchanged(t *testing.T, h http.Handler, scimType, method, path, body string) {
	t.Helper()
	before := must(t, h, 200, "GET", path, "")
	refuse(t, h, 400, scimType, method, path, body)
	if after := must(t, h, 200, "GET", path, ""); !reflect.DeepEqual(after, before) {
		t.Errorf("%s changed\n%v\nto\n%v", body, before, after)
	}
}

// TestMalformedValues checks that a mistake in a list is not taken for a shorter list, which
// in a removal selects more, and in a replacement keeps less.
func TestMalformedValues(t *testing.T) {
	h := newServer(t)
	user, group := create(t, h, "/Users", fullUser), create(t, h, "/Groups", fullGroup)

	for _, element := range []string{`null`, `{}`, `""`, `[]`, `{"shoeSize": 9}`, `{"id": "a"}`, `{"$ref": "../Users/a"}`} {
		for _, list := range []string{"[" + element + "]", `[{"value": "a"}, ` + element + "]"} {
			for _, op := range []string{"add", "replace", "remove"} {
				unchanged(t, h, "invalidValue", "PATCH", group, patchOps(fmt.Sprintf(`{"op": %q, "path": "members", "value": %s}`, op, list)))
				unchanged(t, h, "invalidValue", "PATCH", user, patchOps(fmt.Sprintf(`{"op": %q, "path": "emails", "value": %s}`, op, list)))
			}
			unchanged(t, h, "invalidValue", "PATCH", group, patchOps(`{"op": "replace", "value": {"members": `+list+`}}`))
			unchanged(t, h, "invalidValue", "PUT", group, `{"displayName": "G", "members": `+list+`}`)
			unchanged(t, h, "invalidValue", "PUT", user, `{"userName": "bjensen", "emails": `+list+`}`)
			refuse(t, h, 400, "invalidValue", "POST", "/Groups", `{"displayName": "H", "members": `+list+`}`)
			refuse(t, h, 400, "invalidValue", "POST", "/Users", `{"userName": "x", "emails": `+list+`}`)
		}
	}

	for _, tc := range []struct{ path, value string }{
		{"members", `[{"type": "User"}]`},
		{"members", `[{"value": null}]`},
		{"members", `[{"value": ""}]`},
		{"members", `[{"value": []}]`},
		{"members", `[{"value": null, "type": "User"}]`},
		{"members", `[{"value": 1}]`},
		{"members", `{"display": "x"}`},
		{"members", `null`},
		{"members", `""`},
		{"emails", `null`},
		{"emails", `""`},
		{"emails", `[{"value": null, "type": "work"}]`},
		{"emails", `[{"value": "", "type": "work"}]`},
		{"emails", `[{"type": "work", "shoeSize": 9}]`},
		{"emails", `[{"type": "work", "display": null}]`},
		{"emails.value", `null`},
		{"emails.value", `[""]`},
	} {
		path := user
		if strings.HasPrefix(tc.path, "members") {
			path = group
		}
		unchanged(t, h, "invalidValue", "PATCH", path, patchOps(fmt.Sprintf(`{"op": "remove", "path": %q, "value": %s}`, tc.path, tc.value)))
	}
	unchanged(t, h, "invalidValue", "PATCH", user, patchOps(`{"op": "replace", "path": "emails", "value": ""}`))
	unchanged(t, h, "invalidValue", "PATCH", group, patchOps(`{"op": "add", "path": "members", "value": ""}`))

	members := func(h http.Handler, ops string) string {
		path := create(t, h, "/Groups", fullGroup)
		got := must(t, h, 200, "PATCH", path, patchOps(ops))
		var ids []string
		list, _ := got["members"].([]any)
		for _, m := range list {
			ids = append(ids, fmt.Sprint(m.(map[string]any)["value"]))
		}
		return strings.Join(ids, " ")
	}
	for ops, want := range map[string]string{
		`{"op": "replace", "path": "members", "value": []}`:                                                 "",
		`{"op": "replace", "path": "members", "value": null}`:                                               "",
		`{"op": "remove", "path": "members"}`:                                                               "",
		`{"op": "remove", "path": "members", "value": []}`:                                                  "a b",
		`{"op": "add", "path": "members", "value": []}`:                                                     "a b",
		`{"op": "add", "path": "members", "value": null}`:                                                   "a b",
		`{"op": "remove", "path": "members", "value": [{"value": "x"}, {"value": "a"}]}`:                    "b",
		`{"op": "remove", "path": "members", "value": [{"value": "a", "$ref": "x"}]}`:                       "b",
		`{"op": "remove", "path": "members", "value": [{"value": "a", "type": "Group"}]}`:                   "b",
		`{"op": "remove", "path": "members.value", "value": "a"}`:                                           "b",
		`{"op": "add", "path": "members", "value": [{"value": "a", "type": "Group"}, "c"]}`:                 "a b c",
		`{"op": "add", "path": "members", "value": [{"value": "b", "type": "User"}, "b"]}`:                  "a b",
		`{"op": "remove", "path": "members", "value": "a"}, {"op": "add", "path": "members", "value": "a"}`: "b a",
	} {
		if got := members(h, ops); got != want {
			t.Errorf("%s left the members %q, want %q", ops, got, want)
		}
	}
}

// TestRemovedByValue checks that what stands beside the "value" of a value to remove, which
// says all that is needed, does not matter.
func TestRemovedByValue(t *testing.T) {
	h := newServer(t)
	for _, beside := range []string{`"display": null`, `"display": ""`, `"type": []`, `"$ref": null`, `"primary": null`, `"shoeSize": {}`, `"display": "", "type": null`, `"display": 1`} {
		body := patchOps(`{"op": "remove", "path": "%s", "value": [{` + beside + `, "value": "%s"}]}`)
		group := create(t, h, "/Groups", fullGroup)
		equal(t, must(t, h, 200, "PATCH", group, fmt.Sprintf(body, "members", "a")), `{"displayName": "G", "members": [{"value": "b"}]}`)
		user := create(t, h, "/Users", fullUser)
		got := must(t, h, 200, "PATCH", user+"?attributes=emails", fmt.Sprintf(body, "emails", "a@example.com"))
		equal(t, got, `{"emails": [{"value": "b@example.com", "type": "home"}]}`)
		must(t, h, 204, "DELETE", user, "")
	}
}

// TestCreatedValues checks what an operation may put in a value that its filter did not find.
func TestCreatedValues(t *testing.T) {
	users := resources.Users(newStore())
	for i := range users.Schema.Attributes {
		if a := &users.Schema.Attributes[i]; a.Name == "emails" {
			a.SubAttributes = append(a.SubAttributes, scim.Attribute{Name: "verified", Type: scim.Boolean, Mutability: scim.ReadOnly})
		}
	}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{users}})
	user := create(t, h, "/Users", `{"userName": "x"}`)
	for _, path := range []string{
		`emails[verified eq true].value`,
		`emails[type eq "work" and verified eq true].value`,
		`emails[type eq "work" and type eq "home"].value`,
		`emails[value eq "a"].display`,
	} {
		unchanged(t, h, "noTarget", "PATCH", user, patchOps(fmt.Sprintf(`{"op": "add", "path": %q, "value": "x"}`, path)))
	}
	unchanged(t, h, "noTarget", "PATCH", user, patchOps(`{"op": "add", "path": "emails[verified eq true]", "value": {"value": "x"}}`))
}

// TestTwoSpellings checks that one attribute under two names is refused, as which value the
// client meant is not to be guessed.
func TestTwoSpellings(t *testing.T) {
	h := newServer(t)
	user := create(t, h, "/Users", fullUser)
	const core = resources.UserSchemaID
	for _, attrs := range []string{
		`"active": false, "ACTIVE": true`,
		`"active": false, "` + core + `:active": true`,
		`"active": false, "` + strings.ToUpper(core) + `:Active": true`,
		`"active": false, "` + core + `": {"active": true}`,
		`"name": {"givenName": "a"}, "name.givenName": "b"`,
		`"name.givenName": "a", "NAME.givenname": "b"`,
		`"name": {"givenName": "a", "GIVENNAME": "b"}`,
		`"` + enterprise + `": {"department": "a"}, "` + enterprise + `:department": "b"`,
		`"` + enterprise + `": {"department": "a"}, "` + strings.ToLower(enterprise) + `": {"department": "b"}`,
		`"` + enterprise + `": {"manager": {"value": "a"}, "manager.value": "b"}`,
		`"emails": [{"value": "a", "VALUE": "b"}]`,
	} {
		unchanged(t, h, "invalidSyntax", "PATCH", user, patchOps(`{"op": "replace", "value": {`+attrs+`}}`))
		unchanged(t, h, "invalidSyntax", "PUT", user, `{"userName": "bjensen", `+attrs+`}`)
		refuse(t, h, 400, "invalidSyntax", "POST", "/Users", `{"userName": "x", `+attrs+`}`)
	}
	unchanged(t, h, "invalidSyntax", "PATCH", user, patchOps(`{"op": "replace", "path": "name", "value": {"givenName": "a", "GivenName": "b"}}`))

	// These are different attributes.
	const both = `"name": {"givenName": "a"}, "name.familyName": "b", "` + enterprise + `:department": "c", "` + enterprise + `": {"manager": "2"}`
	const want = `{"name": {"givenName": "a", "familyName": "b"}, "` + enterprise + `": {"department": "c", "manager": {"value": "2", "$ref": "http://example.com/Users/2"}}}`
	got := must(t, h, 201, "POST", "/Users?attributes=name,"+enterprise, `{"userName": "y", `+both+`}`)
	equal(t, got, want)
	got = must(t, h, 200, "PATCH", user+"?attributes=name,"+enterprise, patchOps(`{"op": "replace", "value": {`+both+`}}`))
	equal(t, got, want)
}

// TestBooleansKeepAValue checks that nothing unassigns active, which a host could take for
// true.
func TestBooleansKeepAValue(t *testing.T) {
	h := newServer(t)
	user := create(t, h, "/Users", fullUser)
	for _, value := range []string{`null`, `""`, `[]`} {
		refuse(t, h, 400, "invalidValue", "POST", "/Users", `{"userName": "x", "active": `+value+`}`)
		unchanged(t, h, "invalidValue", "PUT", user, `{"userName": "bjensen", "active": `+value+`}`)
		unchanged(t, h, "invalidValue", "PATCH", user, patchOps(`{"op": "replace", "path": "active", "value": `+value+`}`))
		unchanged(t, h, "invalidValue", "PATCH", user, patchOps(`{"op": "add", "value": {"active": `+value+`}}`))
	}
	unchanged(t, h, "mutability", "PATCH", user, patchOps(`{"op": "remove", "path": "active"}`))

	got := must(t, h, 200, "PUT", user, `{"userName": "bjensen"}`)
	equal(t, got, `{"userName": "bjensen", "active": false}`)
	equal(t, must(t, h, 200, "PUT", user, `{"userName": "bjensen", "active": true}`), `{"userName": "bjensen", "active": true}`)
	// A detail of a value is not such a switch.
	must(t, h, 201, "POST", "/Users", `{"userName": "y", "emails": [{"value": "a", "primary": null}]}`)
}

func TestFilterGivenBadly(t *testing.T) {
	h := newServer(t)
	create(t, h, "/Users", fullUser)
	for _, query := range []string{"filter=", "filter", "filter=%20", "Filter=", "filter=userName+pr&filter=title+pr", "filter=userName+pr&FILTER=title+pr", "filter=&filter=userName+pr"} {
		refuse(t, h, 400, "invalidFilter", "GET", "/Users?"+query, "")
	}
	for _, body := range []string{`{"filter": ""}`, `{"filter": null}`, `{"FILTER": ""}`, `{"filter": "userName pr", "Filter": "title pr"}`} {
		refuse(t, h, 400, "invalidFilter", "POST", "/Users/.search", body)
	}
	refuse(t, h, 403, "", "GET", "/Schemas?filter=", "")
}

func TestNotEqualWithoutValues(t *testing.T) {
	h := newServer(t)
	create(t, h, "/Users", `{"userName": "none"}`)
	create(t, h, "/Users", `{"userName": "work", "emails": [{"type": "work", "value": "a"}]}`)
	create(t, h, "/Users", `{"userName": "home", "emails": [{"type": "home", "value": "a"}]}`)
	for f, want := range map[string]string{
		`emails.type ne "work"`:       "none home",
		`emails ne "b"`:               "none work home",
		`emails[type ne "work"]`:      "home",
		`not (emails.type eq "work")`: "none home",
		`title ne "x"`:                "none work home",
	} {
		var names []string
		for _, r := range must(t, h, 200, "GET", "/Users?filter="+url.QueryEscape(f), "")["Resources"].([]any) {
			names = append(names, fmt.Sprint(r.(map[string]any)["userName"]))
		}
		if got := strings.Join(names, " "); got != want {
			t.Errorf("%s found %q, want %q", f, got, want)
		}
	}
}

// TestStringsThatDatabasesRefuse checks that what PostgreSQL has no room for is the client's
// mistake, not the server's.
func TestStringsThatDatabasesRefuse(t *testing.T) {
	h := newServer(t)
	user := create(t, h, "/Users", fullUser)
	unchanged(t, h, "invalidValue", "PUT", user, `{"userName": "a\u0000b"}`)
	unchanged(t, h, "invalidValue", "PATCH", user, patchOps(`{"op": "replace", "path": "title", "value": "a\u0000b"}`))
	refuse(t, h, 400, "invalidFilter", "GET", "/Users?filter="+url.QueryEscape("userName eq \"a\x00b\""), "")
	refuse(t, h, 400, "invalidFilter", "GET", "/Users?filter="+url.QueryEscape(`userName eq "a\u0000b"`), "")
	for _, id := range []string{"a%00b", "a%ffb"} {
		for method, body := range map[string]string{"GET": "", "DELETE": "", "PUT": `{"userName": "x"}`, "PATCH": patchOps(`{"op": "replace", "path": "title", "value": "x"}`)} {
			refuse(t, h, 404, "", method, "/Users/"+id, body)
		}
	}
	unready := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{resources.Users(failing{err: errors.New("invalid byte sequence")})}})
	refuse(t, unready, 404, "", "GET", "/Users/a%00b", "")
	refuse(t, unready, 404, "", "GET", "/Users/a%ffb", "")
	got := must(t, h, 200, "POST", "/Bulk", `{"Operations": [{"method": "DELETE", "path": "/Users/a%00b"}]}`)
	if op := got["Operations"].([]any)[0].(map[string]any); op["status"] != "404" {
		t.Errorf("got %v", op)
	}
}

// annotating is a store that says of each new user's email addresses that they are verified,
// and what the manager is called.
type annotating struct{ scimtest.Store }

func (s *annotating) Create(ctx context.Context, r scim.Resource, sel scim.Selection) (scim.Resource, error) {
	emails, _ := r["emails"].([]any)
	for _, e := range emails {
		e.(map[string]any)["verified"] = true
	}
	if ext, ok := r[enterprise].(map[string]any); ok {
		ext["manager"].(map[string]any)["displayName"] = "Boss"
	}
	return s.Store.Create(ctx, r, sel)
}

// TestReadOnlyDetails checks that what the server says of a value stays with it, and goes
// with it.
func TestReadOnlyDetails(t *testing.T) {
	users := resources.Users(&annotating{})
	for i := range users.Schema.Attributes {
		if a := &users.Schema.Attributes[i]; a.Name == "emails" {
			a.SubAttributes = append(a.SubAttributes, scim.Attribute{Name: "verified", Type: scim.Boolean, Mutability: scim.ReadOnly})
		}
	}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{users}})
	const email = `{"value": "A@example.com", "type": "work"}`
	const manager = `"` + enterprise + `": {"manager": {"value": "1"}}`
	verified := func(r map[string]any) string {
		var out []string
		list, _ := r["emails"].([]any)
		for _, e := range list {
			m := e.(map[string]any)
			out = append(out, fmt.Sprint(m["value"], "=", m["verified"]))
		}
		ext, _ := r[enterprise].(map[string]any)
		m, _ := ext["manager"].(map[string]any)
		return strings.Join(append(out, fmt.Sprint(m["displayName"])), " ")
	}
	for _, tc := range []struct{ method, body, want string }{
		{"PUT", `{"userName": "x", ` + manager + `, "emails": [{"value": "b"}, {"value": "a@example.com", "type": "Work", "verified": false}]}`, "b=<nil> a@example.com=true Boss"},
		{"PUT", `{"userName": "x", ` + manager + `, "emails": [{"value": "a@example.com", "type": "home"}, ` + email + `]}`, "a@example.com=<nil> A@example.com=true Boss"},
		{"PUT", `{"userName": "x", "` + enterprise + `": {"manager": "2"}, "emails": [` + email + `]}`, "A@example.com=true <nil>"},
		{"PATCH", patchOps(`{"op": "replace", "path": "emails", "value": [{"value": "a@example.com", "type": "work"}, "b"]}`), "a@example.com=true b=<nil> Boss"},
		{"PATCH", patchOps(`{"op": "replace", "path": "emails[type eq \"work\"].value", "value": "b"}`), "b=<nil> Boss"},
		{"PATCH", patchOps(`{"op": "replace", "path": "emails[type eq \"work\"]", "value": {"value": "b"}}`), "b=<nil> Boss"},
		{"PATCH", patchOps(`{"op": "replace", "path": "emails[type eq \"work\"].display", "value": "b"}`), "A@example.com=true Boss"},
		{"PATCH", patchOps(`{"op": "replace", "path": "` + enterprise + `:manager", "value": "2"}`), "A@example.com=true <nil>"},
		{"PATCH", patchOps(`{"op": "replace", "path": "` + enterprise + `:manager", "value": "1"}`), "A@example.com=true Boss"},
	} {
		path := create(t, h, "/Users", `{"userName": "x", `+manager+`, "emails": [`+email+`]}`)
		if got := verified(must(t, h, 200, tc.method, path, tc.body)); got != tc.want {
			t.Errorf("%s left %q, want %q", tc.body, got, tc.want)
		}
	}
}
