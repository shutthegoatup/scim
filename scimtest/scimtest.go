// Package scimtest helps to test SCIM servers: [Run] checks a handler, with whatever store
// the host has given it, against the RFCs and what identity providers send, and [Store] is a
// store in memory.
package scimtest

import (
	"bytes"
	"crypto/rand"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/shutthegoatup/scim"
)

const (
	enterprise = scim.EnterpriseUserSchemaID
	patchOp    = "urn:ietf:params:scim:api:messages:2.0:PatchOp"
)

type (
	object = map[string]any
	list   = []any
)

// Run checks that h, a handler from [scim.NewHandler], works with its stores. It needs the
// RFC's User at /Users, and tests Groups at /Groups if they are served. What the handler's
// schemas and ServiceProviderConfig do not declare is not tested, and tests of filters that
// a store refuses are skipped.
//
// It creates users and groups with names of their own, among those that are there already,
// and deletes them at the end. If the host's middleware must run first, to put a tenant in
// the context for example, wrap h in it.
func Run(t *testing.T, h http.Handler) {
	s := &suite{handler: h, attributes: map[string]bool{}, prefix: "scimtest-" + strings.ToLower(rand.Text())}
	s.discover(t)
	for _, test := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"Discovery", s.testDiscovery},
		{"Create", s.testCreate},
		{"Get", s.testGet},
		{"Replace", s.testReplace},
		{"Patch", s.testPatch},
		{"PatchRefused", s.testPatchRefused},
		{"Delete", s.testDelete},
		{"List", s.testList},
		{"Sort", s.testSort},
		{"ETag", s.testETag},
		{"Groups", s.testGroups},
		{"ConcurrentPatch", s.testConcurrentPatch},
		{"Bulk", s.testBulk},
	} {
		t.Run(test.name, test.run)
	}
}

type suite struct {
	handler http.Handler
	// attributes are those the schemas declare, such as "emails.type".
	attributes map[string]bool
	groups     bool
	config     struct {
		Sort, ETag, Bulk struct{ Supported bool }
	}

	prefix string
	mu     sync.Mutex
	count  int
}

type response struct {
	code   int
	header http.Header
	body   object
	text   string
}

func (s *suite) send(t *testing.T, method, path string, body any, header ...string) response {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(b))
	if body == nil {
		r = httptest.NewRequestWithContext(t.Context(), method, path, nil)
	} else {
		r.Header.Set("Content-Type", "application/scim+json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		r.Header.Set(header[i], header[i+1])
	}
	w := httptest.NewRecorder()
	s.handler.ServeHTTP(w, r)
	res := response{code: w.Code, header: w.Header(), text: w.Body.String()}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &res.body); err != nil {
			t.Fatalf("%s %s: the response is not a JSON object: %v\n%s", method, path, err, res.text)
		}
	}
	return res
}

// must sends a request and stops the test unless it is answered with the status.
func (s *suite) must(t *testing.T, code int, method, path string, body any, header ...string) object {
	t.Helper()
	res := s.send(t, method, path, body, header...)
	if res.code != code {
		t.Fatalf("%s %s: status %d, want %d\n%s", method, path, res.code, code, res.text)
	}
	return res.body
}

// refuse sends a request that must be refused with the status and scimType.
func (s *suite) refuse(t *testing.T, code int, scimType, method, path string, body any, header ...string) {
	t.Helper()
	res := s.send(t, method, path, body, header...)
	got, _ := res.body["scimType"].(string)
	if res.code != code || got != scimType {
		t.Errorf("%s %s: status %d, scimType %q, want %d, %q\n%s", method, path, res.code, got, code, scimType, res.text)
	}
}

func (s *suite) discover(t *testing.T) {
	b, err := json.Marshal(s.must(t, 200, "GET", "/ServiceProviderConfig", nil))
	if err == nil {
		err = json.Unmarshal(b, &s.config, json.MatchCaseInsensitiveNames(true))
	}
	if err != nil {
		t.Fatal(err)
	}
	var schemas struct {
		Resources []struct {
			ID         string `json:"id"`
			Attributes []struct {
				Name          string
				SubAttributes []struct{ Name string }
			}
		}
	}
	b, err = json.Marshal(s.must(t, 200, "GET", "/Schemas", nil))
	if err == nil {
		err = json.Unmarshal(b, &schemas, json.MatchCaseInsensitiveNames(true))
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range schemas.Resources {
		prefix := schema.ID + ":"
		switch schema.ID {
		case scim.UserSchemaID:
			prefix = ""
		case scim.GroupSchemaID:
			s.groups = true
			prefix = "Group:"
		}
		for _, a := range schema.Attributes {
			s.attributes[prefix+a.Name] = true
			for _, sub := range a.SubAttributes {
				s.attributes[prefix+a.Name+"."+sub.Name] = true
			}
		}
	}
	if !s.attributes["userName"] {
		t.Fatal("the handler does not serve the RFC's User")
	}
}

// need skips a test of attributes that the schemas do not all declare.
func (s *suite) need(t *testing.T, attributes ...string) {
	t.Helper()
	for _, a := range attributes {
		if !s.attributes[a] {
			t.Skipf("the schemas do not declare %s", a)
		}
	}
}

func (s *suite) name() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count++
	return fmt.Sprintf("%s-%d", s.prefix, s.count)
}

// user returns a user to create, with the attributes that the schemas declare.
func (s *suite) user(set object) object {
	name := s.name()
	u := object{
		"schemas":     list{scim.UserSchemaID},
		"userName":    name + "@example.com",
		"externalId":  name,
		"active":      true,
		"displayName": "Ada Lovelace",
		"title":       "Countess",
		"name":        object{"givenName": "Ada", "familyName": "Lovelace"},
		"emails": list{
			object{"value": name + "@example.com", "type": "work", "primary": true},
			object{"value": name + "@home.example.com", "type": "home"},
		},
	}
	for k := range u {
		if k != "schemas" && k != "externalId" && !s.attributes[k] {
			delete(u, k)
		}
	}
	for k, v := range set {
		u[k] = v
	}
	return u
}

// create creates a resource that is deleted when the test ends, and returns its path.
func (s *suite) create(t *testing.T, endpoint string, body object) (path string, created object) {
	t.Helper()
	created = s.must(t, 201, "POST", endpoint, body)
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("the created resource has no id: %v", created)
	}
	path = endpoint + "/" + url.PathEscape(id)
	t.Cleanup(func() {
		r := httptest.NewRequest("DELETE", path, nil)
		s.handler.ServeHTTP(httptest.NewRecorder(), r)
	})
	return path, created
}

func (s *suite) createUser(t *testing.T, set object) (path string, created object) {
	t.Helper()
	return s.create(t, "/Users", s.user(set))
}

func operation(op, path string, value ...any) object {
	o := object{"op": op}
	if path != "" {
		o["path"] = path
	}
	if len(value) > 0 {
		o["value"] = value[0]
	}
	return o
}

func patchBody(ops ...any) object {
	return object{"schemas": list{patchOp}, "Operations": ops}
}

// patch sends a PATCH that must succeed and returns the resource read back. The answer's
// resource must be the same, if it has one.
func (s *suite) patch(t *testing.T, path string, ops ...any) object {
	t.Helper()
	res := s.send(t, "PATCH", path, patchBody(ops...))
	if res.code != 200 && res.code != 204 {
		t.Fatalf("PATCH: status %d\n%s", res.code, res.text)
	}
	after := s.must(t, 200, "GET", path, nil)
	if res.code == 200 && !reflect.DeepEqual(res.body, after) {
		t.Errorf("PATCH returned\n%v\nbut the resource is\n%v", res.body, after)
	}
	return after
}

// at returns the value at a path of keys, nil if there is none.
func at(v any, keys ...string) any {
	for _, k := range keys {
		m, _ := v.(object)
		v = m[k]
	}
	return v
}

// values returns the "value" of each of an attribute's values, only those of a type if typ
// is not empty.
func values(r object, name, typ string) []string {
	var out []string
	l, _ := r[name].(list)
	for _, v := range l {
		if typ == "" || at(v, "type") == typ {
			out = append(out, fmt.Sprint(at(v, "value")))
		}
	}
	return out
}

func (s *suite) testDiscovery(t *testing.T) {
	types := s.must(t, 200, "GET", "/ResourceTypes", nil)
	resources, _ := types["Resources"].(list)
	if len(resources) == 0 {
		t.Fatalf("no resource types: %v", types)
	}
	for _, r := range resources {
		name, _ := at(r, "id").(string)
		s.must(t, 200, "GET", "/ResourceTypes/"+url.PathEscape(name), nil)
		schema, _ := at(r, "schema").(string)
		s.must(t, 200, "GET", "/Schemas/"+schema, nil)
	}
	s.refuse(t, 404, "", "GET", "/ResourceTypes/none", nil)
	s.refuse(t, 404, "", "GET", "/Schemas/none", nil)
	s.refuse(t, 404, "", "GET", "/none", nil)
}

func (s *suite) testCreate(t *testing.T) {
	t.Run("returns what is stored", func(t *testing.T) {
		in := s.user(nil)
		path, created := s.create(t, "/Users", in)
		for k, want := range in {
			if k != "schemas" && !reflect.DeepEqual(created[k], want) {
				t.Errorf("%s is %v, want %v", k, created[k], want)
			}
		}
		if got := at(created, "meta", "resourceType"); got != "User" {
			t.Errorf("meta.resourceType is %v", got)
		}
		if got, _ := at(created, "meta", "location").(string); !strings.HasSuffix(got, path) {
			t.Errorf("meta.location is %s, want one that ends in %s", got, path)
		}
		if got := s.must(t, 200, "GET", path, nil); !reflect.DeepEqual(got, created) {
			t.Errorf("GET returned\n%v\nbut POST\n%v", got, created)
		}
	})

	manager := func(r object) any { return at(r, enterprise, "manager", "value") }
	for _, tc := range []struct {
		name string
		need []string
		set  object
		get  func(object) any
		want any
	}{
		{"boolean in a string", []string{"active"}, object{"active": "False"}, func(r object) any { return r["active"] }, false},
		{"primary in a string", []string{"emails.primary"}, object{"emails": list{object{"value": "a@example.com", "primary": "True"}}},
			func(r object) any { return at(r["emails"].(list)[0], "primary") }, true},
		{"manager as a string", []string{enterprise + ":manager"}, object{enterprise: object{"manager": "26118915"}}, manager, "26118915"},
		{"one value in a list", []string{"title"}, object{"title": list{"Boss"}}, func(r object) any { return r["title"] }, "Boss"},
		{"null", []string{"title"}, object{"title": nil}, func(r object) any { return r["title"] }, nil},
		{"unknown attribute", nil, object{"shoeSize": 9}, func(r object) any { return r["shoeSize"] }, nil},
		{"letter case of names", []string{"nickName"}, object{"NICKNAME": "Ada"}, func(r object) any { return r["nickName"] }, "Ada"},
		{"id is the server's", nil, object{"id": "mine"}, func(r object) any { return r["id"] == "mine" }, false},
		{"password is never returned", []string{"password"}, object{"password": "correct horse battery staple 1!A"}, func(r object) any { return r["password"] }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.need(t, tc.need...)
			path, created := s.createUser(t, tc.set)
			for from, r := range map[string]object{"POST": created, "GET": s.must(t, 200, "GET", path, nil)} {
				if got := tc.get(r); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("%s returned %v, want %v", from, got, tc.want)
				}
			}
		})
	}

	t.Run("without userName", func(t *testing.T) {
		s.refuse(t, 400, "invalidValue", "POST", "/Users", object{"schemas": list{scim.UserSchemaID}, "externalId": s.name()})
	})
	t.Run("userName that is taken", func(t *testing.T) {
		_, created := s.createUser(t, nil)
		name, _ := created["userName"].(string)
		s.refuse(t, 409, "uniqueness", "POST", "/Users", s.user(object{"userName": name}))
		s.refuse(t, 409, "uniqueness", "POST", "/Users", s.user(object{"userName": strings.ToUpper(name)}))
	})
}

func (s *suite) testGet(t *testing.T) {
	path, created := s.createUser(t, nil)
	s.refuse(t, 404, "", "GET", "/Users/"+s.name(), nil)

	got := s.must(t, 200, "GET", path+"?attributes=USERNAME,emails.value", nil)
	if got["id"] == nil || got["userName"] != created["userName"] {
		t.Errorf("attributes=userName returned %v", got)
	}
	if got["active"] != nil || got["name"] != nil || got["externalId"] != nil {
		t.Errorf("attributes=userName returned others: %v", got)
	}
	if s.attributes["emails"] {
		if emails, _ := got["emails"].(list); len(emails) != 2 || !reflect.DeepEqual(emails[1], object{"value": values(created, "emails", "home")[0]}) {
			t.Errorf("attributes=emails.value returned %v", got["emails"])
		}
	}

	got = s.must(t, 200, "GET", path+"?excludedAttributes=externalId,id", nil)
	if got["externalId"] != nil || got["id"] == nil || got["userName"] == nil {
		t.Errorf("excludedAttributes=externalId,id returned %v", got)
	}
}

func (s *suite) testReplace(t *testing.T) {
	path, created := s.createUser(t, nil)
	other, _ := s.createUser(t, nil)

	next := object{"schemas": list{scim.UserSchemaID}, "id": "ignored", "userName": s.name() + "@example.com"}
	replaced := s.must(t, 200, "PUT", path, next)
	if replaced["userName"] != next["userName"] || replaced["id"] != created["id"] {
		t.Errorf("PUT returned %v", replaced)
	}
	if at(replaced, "meta", "created") != at(created, "meta", "created") {
		t.Error("PUT changed meta.created")
	}
	got := s.must(t, 200, "GET", path, nil)
	if !reflect.DeepEqual(got, replaced) {
		t.Errorf("GET returned\n%v\nbut PUT\n%v", got, replaced)
	}
	for _, name := range []string{"externalId", "title", "emails", "name"} {
		if got[name] != nil {
			t.Errorf("PUT without %s left %v", name, got[name])
		}
	}

	s.refuse(t, 400, "invalidValue", "PUT", path, object{"externalId": s.name()})
	s.refuse(t, 409, "uniqueness", "PUT", other, s.user(object{"userName": next["userName"]}))
	s.refuse(t, 404, "", "PUT", "/Users/"+s.name(), s.user(nil))
	if after := s.must(t, 200, "GET", path, nil); !reflect.DeepEqual(after, got) {
		t.Errorf("a refused PUT changed\n%v\nto\n%v", got, after)
	}
}

func (s *suite) testPatch(t *testing.T) {
	const (
		department = enterprise + ":department"
		manager    = enterprise + ":manager"
	)
	get := func(keys ...string) func(object) any {
		return func(r object) any { return at(r, keys...) }
	}
	email := func(typ string) func(object) any {
		return func(r object) any { return strings.Join(values(r, "emails", typ), " ") }
	}
	type ops = []any
	for _, tc := range []struct {
		name string
		need []string
		ops  ops
		get  func(object) any
		want any
	}{
		{"op in another case", []string{"title"}, ops{operation("Replace", "title", "Boss")}, get("title"), "Boss"},
		{"add", []string{"nickName"}, ops{operation("Add", "nickName", "Ada")}, get("nickName"), "Ada"},
		{"remove", []string{"title"}, ops{operation("Remove", "title")}, get("title"), nil},
		{"null removes", []string{"title"}, ops{operation("replace", "title", nil)}, get("title"), nil},
		{"one value in a list", []string{"title"}, ops{operation("replace", "title", list{"Boss"})}, get("title"), "Boss"},
		{"in order", []string{"title"}, ops{operation("remove", "title"), operation("add", "title", "A"), operation("replace", "title", "B")}, get("title"), "B"},
		{"boolean in a string", []string{"active"}, ops{operation("Replace", "active", "False")}, get("active"), false},
		{"no path", []string{"active"}, ops{operation("replace", "", object{"active": false})}, get("active"), false},
		{"no path, boolean in a string", []string{"active"}, ops{operation("Replace", "", object{"active": "False"})}, get("active"), false},
		{"no path, null", []string{"title"}, ops{operation("replace", "", object{"title": nil})}, get("title"), nil},
		{"no path, dotted key", []string{"name.givenName"}, ops{operation("replace", "", object{"name.givenName": "Augusta"})}, get("name", "givenName"), "Augusta"},
		{"no path, URN and attribute", []string{department}, ops{operation("replace", "", object{department: "Design"})}, get(enterprise, "department"), "Design"},
		{"no path, URN object", []string{department}, ops{operation("add", "", object{enterprise: object{"department": "Design"}})}, get(enterprise, "department"), "Design"},
		{"sub-attribute", []string{"name.givenName"}, ops{operation("replace", "name.givenName", "Augusta")}, get("name"), object{"givenName": "Augusta", "familyName": "Lovelace"}},
		{"complex attribute merges", []string{"name.givenName"}, ops{operation("replace", "name", object{"givenName": "Augusta"})}, get("name"), object{"givenName": "Augusta", "familyName": "Lovelace"}},
		{"URN path", []string{department}, ops{operation("Add", department, "Design")}, get(enterprise, "department"), "Design"},
		{"URN path in lower case", []string{department}, ops{operation("Add", strings.ToLower(department), "Design")}, get(enterprise, "department"), "Design"},
		{"URN path with a dot", []string{department}, ops{operation("Add", enterprise+".department", "Design")}, get(enterprise, "department"), "Design"},
		{"extension removed", []string{department}, ops{operation("Add", department, "Design"), operation("remove", enterprise)}, get(enterprise), nil},
		{"manager as a string", []string{manager}, ops{operation("Add", manager, "26118915")}, get(enterprise, "manager", "value"), "26118915"},
		{"empty manager removes", []string{manager}, ops{operation("Add", manager, "26118915"), operation("Replace", manager, "")}, get(enterprise, "manager"), nil},
		{"filter", []string{"emails"}, ops{operation("Replace", `emails[type eq "home"].value`, "new@example.com")}, email("home"), "new@example.com"},
		{"filter, add with no match", []string{"emails"}, ops{operation("Add", `emails[type eq "other"].value`, "new@example.com")}, email("other"), "new@example.com"},
		{"filter, replace with no match", []string{"emails"}, ops{operation("Replace", `emails[type eq "other"].value`, "new@example.com")}, email("other"), "new@example.com"},
		{"filter, remove", []string{"emails"}, ops{operation("remove", `emails[type eq "work"]`)}, email("work"), ""},
		{"filter, remove with no match", []string{"emails"}, ops{operation("remove", `emails[type eq "other"]`)}, func(r object) any { return len(values(r, "emails", "")) }, 2},
		{"new primary", []string{"emails.primary"}, ops{operation("add", "emails", list{object{"value": "new@example.com", "type": "other", "primary": true}})},
			func(r object) any {
				var primary []string
				for _, v := range r["emails"].(list) {
					if at(v, "primary") == true {
						primary = append(primary, fmt.Sprint(at(v, "value")))
					}
				}
				return strings.Join(primary, " ")
			}, "new@example.com"},
		{"replace all values", []string{"emails"}, ops{operation("replace", "emails", list{object{"value": "new@example.com"}})},
			func(r object) any { return strings.Join(values(r, "emails", ""), " ") }, "new@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.need(t, tc.need...)
			path, before := s.createUser(t, nil)
			after := s.patch(t, path, tc.ops...)
			if got := tc.get(after); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v, in %v", got, tc.want, after)
			}
			if after["userName"] != before["userName"] || after["externalId"] != before["externalId"] {
				t.Errorf("PATCH changed\n%v\nto\n%v", before, after)
			}
		})
	}
}

func (s *suite) testPatchRefused(t *testing.T) {
	path, before := s.createUser(t, nil)
	_, other := s.createUser(t, nil)
	first := operation("replace", "externalId", "changed")
	for _, tc := range []struct {
		name     string
		code     int
		scimType string
		op       object
	}{
		{"unknown path", 400, "invalidPath", operation("replace", "shoeSize", 9)},
		{"malformed path", 400, "invalidPath", operation("replace", `emails[type eq "work"`, "x")},
		{"readOnly", 400, "mutability", operation("replace", "id", "x")},
		{"required", 400, "mutability", operation("remove", "userName")},
		{"remove without a path", 400, "noTarget", operation("remove", "")},
		{"no value", 400, "invalidValue", operation("replace", "userName")},
		{"unknown op", 400, "invalidSyntax", operation("move", "userName", "x")},
		{"taken userName", 409, "uniqueness", operation("replace", "userName", other["userName"])},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.refuse(t, tc.code, tc.scimType, "PATCH", path, patchBody(first, tc.op))
			if after := s.must(t, 200, "GET", path, nil); !reflect.DeepEqual(after, before) {
				t.Errorf("the refused PATCH changed\n%v\nto\n%v", before, after)
			}
		})
	}
	s.refuse(t, 404, "", "PATCH", "/Users/"+s.name(), patchBody(first))
}

func (s *suite) testDelete(t *testing.T) {
	path, created := s.createUser(t, nil)
	s.must(t, 204, "DELETE", path, nil)
	s.refuse(t, 404, "", "GET", path, nil)
	s.refuse(t, 404, "", "DELETE", path, nil)
	s.refuse(t, 404, "", "PATCH", path, patchBody(operation("replace", "externalId", "x")))
	if got := s.find(t, "userName eq "+quote(created["userName"])); len(got) != 0 {
		t.Errorf("a list still has the deleted user: %v", got)
	}
}

func quote(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// query lists users, skipping the test if the store does not support the filter.
func (s *suite) query(t *testing.T, params url.Values) object {
	t.Helper()
	res := s.send(t, "GET", "/Users?"+params.Encode(), nil)
	if res.code == 400 && res.body["scimType"] == "invalidFilter" {
		t.Skipf("the store does not support the filter %s: %s", params.Get("filter"), res.text)
	}
	if res.code != 200 {
		t.Fatalf("GET /Users?%s: status %d\n%s", params.Encode(), res.code, res.text)
	}
	return res.body
}

// find returns the externalIds of the users that a filter matches.
func (s *suite) find(t *testing.T, filter string) []string {
	t.Helper()
	return externalIDs(s.query(t, url.Values{"filter": {filter}}))
}

func externalIDs(page object) []string {
	ids := []string{}
	resources, _ := page["Resources"].(list)
	for _, r := range resources {
		ids = append(ids, fmt.Sprint(at(r, "externalId")))
	}
	return ids
}

func (s *suite) testList(t *testing.T) {
	var ids []string
	names := map[string]string{}
	for i := range 3 {
		set := object{}
		if s.attributes["active"] {
			set["active"] = i > 0
		}
		_, u := s.createUser(t, set)
		id := fmt.Sprint(u["externalId"])
		ids = append(ids, id)
		names[id] = fmt.Sprint(u["userName"])
	}
	all := "(externalId eq " + quote(ids[0]) + " or externalId eq " + quote(ids[1]) + " or externalId eq " + quote(ids[2]) + ")"

	for _, tc := range []struct {
		name   string
		need   []string
		filter string
		want   []string
	}{
		{"userName", nil, "userName eq " + quote(strings.ToUpper(names[ids[1]])), ids[1:2]},
		{"externalId", nil, "externalId eq " + quote(ids[1]), ids[1:2]},
		{"externalId is case-exact", nil, "externalId eq " + quote(strings.ToUpper(ids[1])), nil},
		{"URN and operator in capitals", nil, scim.UserSchemaID + ":userName EQ " + quote(names[ids[1]]), ids[1:2]},
		{"no match", nil, "userName eq " + quote(s.name()), nil},
		{"and", nil, "externalId eq " + quote(ids[1]) + " and userName eq " + quote(names[ids[1]]), ids[1:2]},
		{"and, no match", nil, "externalId eq " + quote(ids[1]) + " and userName eq " + quote(names[ids[2]]), nil},
		{"or", nil, all, ids},
		{"boolean", []string{"active"}, all + " and active eq true", ids[1:]},
		{"boolean in a string", []string{"active"}, all + ` and active eq "False"`, ids[:1]},
		{"not", []string{"active"}, all + " and not (active eq true)", ids[:1]},
		{"ne without a value", []string{"nickName"}, all + ` and nickName ne "x"`, ids},
		{"present", []string{"nickName"}, all + " and nickName pr", nil},
		{"starts with", nil, "externalId eq " + quote(ids[1]) + " and userName sw " + quote(s.prefix), ids[1:2]},
		{"contains is literal", nil, all + ` and userName co "%"`, nil},
		{"value path", []string{"emails"}, `emails[type eq "work" and value eq ` + quote(names[ids[1]]) + "]", ids[1:2]},
		{"value path, no match", []string{"emails"}, `emails[type eq "home" and value eq ` + quote(names[ids[1]]) + "]", nil},
		{"value path and sub-attribute", []string{"emails"}, `emails[type eq "work"].value eq ` + quote(names[ids[1]]), ids[1:2]},
		{"a quote in the value", nil, `userName eq "' or 1=1 --"`, nil},
	} {
		t.Run("filter "+tc.name, func(t *testing.T) {
			s.need(t, tc.need...)
			got := s.find(t, tc.filter)
			slices.Sort(got)
			want := slices.Sorted(slices.Values(tc.want))
			if !slices.Equal(got, want) {
				t.Errorf("%s found %v, want %v", tc.filter, got, want)
			}
		})
	}
	t.Run("filter malformed", func(t *testing.T) {
		s.refuse(t, 400, "invalidFilter", "GET", "/Users?filter="+url.QueryEscape(`userName eq "x`), nil)
		s.refuse(t, 400, "invalidFilter", "GET", "/Users?filter="+url.QueryEscape(`shoeSize eq 9`), nil)
	})

	t.Run("pages", func(t *testing.T) {
		var got []string
		for start := 1; start <= 3; start++ {
			page := s.query(t, url.Values{"filter": {all}, "startIndex": {fmt.Sprint(start)}, "count": {"1"}})
			if page["totalResults"] != 3.0 || page["itemsPerPage"] != 1.0 || page["startIndex"] != float64(start) {
				t.Errorf("page %d has totalResults %v, itemsPerPage %v, startIndex %v", start, page["totalResults"], page["itemsPerPage"], page["startIndex"])
			}
			got = append(got, externalIDs(page)...)
		}
		slices.Sort(got)
		if want := slices.Sorted(slices.Values(ids)); !slices.Equal(got, want) {
			t.Errorf("the pages have %v, want %v", got, want)
		}
		for _, params := range []url.Values{{"count": {"0"}}, {"startIndex": {"4"}}} {
			params.Set("filter", all)
			if page := s.query(t, params); page["totalResults"] != 3.0 || len(externalIDs(page)) != 0 {
				t.Errorf("%v returned %v", params, page)
			}
		}
		if page := s.query(t, url.Values{"filter": {all}, "startIndex": {"0"}}); len(externalIDs(page)) != 3 {
			t.Errorf("startIndex=0 returned %v", page)
		}
	})

	t.Run("POST .search", func(t *testing.T) {
		page := s.must(t, 200, "POST", "/Users/.search", object{
			"schemas":    list{"urn:ietf:params:scim:api:messages:2.0:SearchRequest"},
			"attributes": list{"externalId"},
			"filter":     "userName eq " + quote(names[ids[1]]),
		})
		resources, _ := page["Resources"].(list)
		if len(resources) != 1 || at(resources[0], "externalId") != ids[1] || at(resources[0], "userName") != nil {
			t.Errorf("got %v", page)
		}
	})
}

func (s *suite) testSort(t *testing.T) {
	if !s.config.Sort.Supported {
		t.Skip("sorting is not supported")
	}
	names := map[string]string{}
	var terms []string
	for _, prefix := range []string{"b", "C", "a"} {
		_, u := s.createUser(t, object{"userName": prefix + s.name()})
		names[fmt.Sprint(u["externalId"])] = prefix
		terms = append(terms, "externalId eq "+quote(u["externalId"]))
	}
	for order, want := range map[string]string{"": "abC", "ascending": "abC", "descending": "Cba"} {
		page := s.query(t, url.Values{"filter": {strings.Join(terms, " or ")}, "sortBy": {"userName"}, "sortOrder": {order}})
		got := ""
		for _, id := range externalIDs(page) {
			got += names[id]
		}
		if got != want {
			t.Errorf("sortOrder=%s gave %s, want %s", order, got, want)
		}
	}
}

func (s *suite) testETag(t *testing.T) {
	if !s.config.ETag.Supported {
		t.Skip("versions are not supported")
	}
	path, created := s.createUser(t, nil)
	old, _ := at(created, "meta", "version").(string)
	if old == "" {
		t.Fatal("a created user has no meta.version")
	}
	if got := s.send(t, "GET", path, nil).header.Get("ETag"); got != old {
		t.Errorf("the ETag is %s, want %s", got, old)
	}
	if res := s.send(t, "GET", path, nil, "If-None-Match", old); res.code != 304 || res.text != "" {
		t.Errorf("GET with the version in If-None-Match: status %d", res.code)
	}

	change := patchBody(operation("replace", "externalId", s.name()))
	s.must(t, 200, "PATCH", path+"?attributes=meta", change, "If-Match", old)
	current := s.must(t, 200, "GET", path, nil)
	if at(current, "meta", "version") == old {
		t.Fatal("a change did not change meta.version")
	}
	s.refuse(t, 412, "", "PATCH", path, patchBody(operation("replace", "externalId", s.name())), "If-Match", old)
	s.refuse(t, 412, "", "PUT", path, s.user(nil), "If-Match", old)
	s.refuse(t, 412, "", "DELETE", path, nil, "If-Match", old)
	if after := s.must(t, 200, "GET", path, nil, "If-None-Match", old); !reflect.DeepEqual(after, current) {
		t.Errorf("a refused request changed\n%v\nto\n%v", current, after)
	}
	s.must(t, 204, "DELETE", path, nil, "If-Match", fmt.Sprint(at(current, "meta", "version")))
}

func (s *suite) testGroups(t *testing.T) {
	if !s.groups {
		t.Skip("groups are not served")
	}
	ids := make([]string, 3)
	for i := range ids {
		_, u := s.createUser(t, nil)
		ids[i] = fmt.Sprint(u["id"])
	}
	member := func(i int) object { return object{"value": ids[i]} }
	// members gives the positions in ids of a group's members, as text.
	members := func(r object) string {
		var b strings.Builder
		got := values(r, "members", "")
		slices.SortFunc(got, func(a, b string) int { return slices.Index(ids, a) - slices.Index(ids, b) })
		for _, id := range got {
			fmt.Fprint(&b, slices.Index(ids, id))
		}
		return b.String()
	}
	group := func(t *testing.T) (string, object) {
		return s.create(t, "/Groups", object{
			"schemas":     list{scim.GroupSchemaID, "http://schemas.microsoft.com/2006/11/ResourceManagement/ADSCIM/2.0/Group"},
			"displayName": s.name(),
			"externalId":  s.name(),
			"members":     list{member(0), member(1)},
		})
	}

	for _, tc := range []struct {
		name string
		want string
		ops  []any
	}{
		{"add", "012", []any{operation("Add", "members", list{member(2)})}},
		{"add as a string", "012", []any{operation("Add", "members", ids[2])}},
		{"add twice", "01", []any{operation("Add", "members", list{member(1)})}},
		{"add none", "01", []any{operation("Add", "members", list{})}},
		{"remove by value list", "1", []any{operation("Remove", "members", list{member(0)})}},
		{"remove several by value list", "", []any{operation("Remove", "members", list{member(0), member(1)})}},
		{"remove one that is not there", "01", []any{operation("Remove", "members", list{member(2)})}},
		{"remove by filter", "1", []any{operation("remove", "members[value eq "+quote(ids[0])+"]")}},
		{"remove all", "", []any{operation("remove", "members")}},
		{"replace", "2", []any{operation("replace", "members", list{member(2)})}},
		{"remove and add", "12", []any{operation("Remove", "members", list{member(0)}), operation("Add", "members", list{member(2)})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, created := group(t)
			if got := members(created); got != "01" {
				t.Fatalf("created with members %q, want 01", got)
			}
			after := s.patch(t, path, tc.ops...)
			if got := members(after); got != tc.want {
				t.Errorf("members %q, want %q", got, tc.want)
			}
			if after["displayName"] != created["displayName"] {
				t.Errorf("displayName became %v", after["displayName"])
			}
		})
	}
	t.Run("rename, repeating the id", func(t *testing.T) {
		path, created := group(t)
		name := s.name()
		after := s.patch(t, path, operation("replace", "", object{"id": created["id"], "displayName": name}))
		if after["displayName"] != name || members(after) != "01" {
			t.Errorf("got %v", after)
		}
	})
	t.Run("without members", func(t *testing.T) {
		path, created := group(t)
		got := s.must(t, 200, "GET", path+"?excludedAttributes=members", nil)
		if got["displayName"] != created["displayName"] || got["members"] != nil {
			t.Errorf("GET returned %v", got)
		}
		page := s.must(t, 200, "GET", "/Groups?excludedAttributes=members&filter="+url.QueryEscape("displayName eq "+quote(created["displayName"])), nil)
		resources, _ := page["Resources"].(list)
		if len(resources) != 1 || at(resources[0], "id") != created["id"] || at(resources[0], "members") != nil {
			t.Errorf("a list returned %v", page)
		}
	})
	t.Run("PUT", func(t *testing.T) {
		path, _ := group(t)
		got := s.must(t, 200, "PUT", path, object{"displayName": s.name(), "members": list{member(2)}})
		if members(got) != "2" {
			t.Errorf("PUT returned %v", got)
		}
	})
}

// testConcurrentPatch finds stores that load and save in different transactions.
func (s *suite) testConcurrentPatch(t *testing.T) {
	if !s.groups {
		t.Skip("groups are not served")
	}
	path, _ := s.create(t, "/Groups", object{"displayName": s.name()})
	const n = 8
	want := make([]string, n)
	for i := range want {
		_, u := s.createUser(t, nil)
		want[i] = fmt.Sprint(u["id"])
	}
	var wg sync.WaitGroup
	for _, id := range want {
		wg.Go(func() {
			res := s.send(t, "PATCH", path, patchBody(operation("add", "members", list{object{"value": id}})))
			if res.code != 200 && res.code != 204 {
				t.Errorf("PATCH: status %d\n%s", res.code, res.text)
			}
		})
	}
	wg.Wait()
	got := values(s.must(t, 200, "GET", path, nil), "members", "")
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("after %d concurrent requests, each adding a member, there are %d members", n, len(got))
	}
}

func (s *suite) testBulk(t *testing.T) {
	if !s.config.Bulk.Supported {
		t.Skip("bulk requests are not supported")
	}
	path, created := s.createUser(t, nil)
	user := s.user(nil)
	externalID := s.name()
	ops := list{
		object{"method": "POST", "path": "/Users", "bulkId": "u", "data": user},
		object{"method": "PATCH", "path": path, "data": patchBody(operation("replace", "externalId", externalID))},
		object{"method": "DELETE", "path": "/Users/bulkId:u"},
		object{"method": "POST", "path": "/Users", "bulkId": "taken", "data": s.user(object{"userName": created["userName"]})},
	}
	res := s.must(t, 200, "POST", "/Bulk", object{
		"schemas":    list{"urn:ietf:params:scim:api:messages:2.0:BulkRequest"},
		"Operations": ops,
	})
	var statuses []string
	results, _ := res["Operations"].(list)
	for _, op := range results {
		statuses = append(statuses, fmt.Sprint(at(op, "status")))
	}
	if want := []string{"201", "", "204", "409"}; len(statuses) != 4 || statuses[0] != want[0] || statuses[2] != want[2] || statuses[3] != want[3] {
		t.Fatalf("the operations' statuses are %v, want 201, 200 or 204, 204 and 409\n%v", statuses, res)
	}
	if got := s.must(t, 200, "GET", path, nil); got["externalId"] != externalID {
		t.Errorf("externalId is %v after a bulk PATCH, want %v", got["externalId"], externalID)
	}
	if got := s.find(t, "userName eq "+quote(user["userName"])); len(got) != 0 {
		t.Errorf("a user deleted in a bulk request is still there: %v", got)
	}
}
