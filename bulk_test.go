package scim_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
)

func sendBulk(t testing.TB, h http.Handler, body string) []map[string]any {
	t.Helper()
	res := must(t, h, 200, "POST", "/Bulk", body)
	if !reflect.DeepEqual(res["schemas"], []any{"urn:ietf:params:scim:api:messages:2.0:BulkResponse"}) {
		t.Errorf("schemas %v", res["schemas"])
	}
	list, ok := res["Operations"].([]any)
	if !ok {
		t.Fatalf("no Operations: %v", res)
	}
	ops := make([]map[string]any, len(list))
	for i, op := range list {
		ops[i] = op.(map[string]any)
	}
	return ops
}

func statuses(ops []map[string]any) string {
	var s []string
	for _, op := range ops {
		s = append(s, fmt.Sprint(op["status"]))
	}
	return strings.Join(s, " ")
}

// idOf returns the id at the end of an operation's location.
func idOf(op map[string]any) string {
	location := fmt.Sprint(op["location"])
	return location[strings.LastIndexByte(location, '/')+1:]
}

func TestBulk(t *testing.T) {
	// The examples of RFC 7644 §3.7.
	t.Run("RFC reference to a user", func(t *testing.T) {
		h := newServer(t)
		ops := sendBulk(t, h, `{"schemas": ["urn:ietf:params:scim:api:messages:2.0:BulkRequest"], "Operations": [
			{"method": "POST", "path": "/Users", "bulkId": "qwerty", "data": {"schemas": ["urn:ietf:params:scim:schemas:core:2.0:User"], "userName": "Alice"}},
			{"method": "POST", "path": "/Users", "bulkId": "ytrewq", "data": {"userName": "Bob",
				"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User": {"employeeNumber": "11250", "manager": {"value": "bulkId:qwerty"}}}}
		]}`)
		if got := statuses(ops); got != "201 201" {
			t.Fatalf("statuses %s\n%v", got, ops)
		}
		bob := must(t, h, 200, "GET", "/Users/"+idOf(ops[1]), "")
		manager := bob[enterprise].(map[string]any)["manager"].(map[string]any)["value"]
		if manager != idOf(ops[0]) {
			t.Errorf("Bob's manager is %v, want %v", manager, idOf(ops[0]))
		}
		want := map[string]any{"method": "POST", "bulkId": "qwerty", "status": "201", "version": `W/"1"`, "location": "http://example.com/Users/" + idOf(ops[0])}
		if !reflect.DeepEqual(ops[0], want) {
			t.Errorf("got %v, want %v", ops[0], want)
		}
	})
	t.Run("RFC circular references", func(t *testing.T) {
		h := newServer(t)
		ops := sendBulk(t, h, `{"Operations": [
			{"method": "POST", "path": "/Groups", "bulkId": "qwerty", "data": {"displayName": "Group A", "members": [{"type": "Group", "value": "bulkId:ytrewq"}]}},
			{"method": "POST", "path": "/Groups", "bulkId": "ytrewq", "data": {"displayName": "Group B", "members": [{"type": "Group", "value": "bulkId:qwerty"}]}},
			{"method": "POST", "path": "/Groups", "bulkId": "self", "data": {"displayName": "Group C", "members": [{"value": "bulkId:self"}]}}
		]}`)
		if got := statuses(ops); got != "409 409 409" {
			t.Errorf("statuses %s\n%v", got, ops)
		}
		if got := must(t, h, 200, "GET", "/Groups", "")["totalResults"]; got != 0.0 {
			t.Errorf("%v groups were created", got)
		}
	})
	t.Run("RFC add, update and remove", func(t *testing.T) {
		h := newServer(t)
		b, c, d := create(t, h, "/Users", `{"userName": "b"}`), create(t, h, "/Users", `{"userName": "c", "nickName": "x"}`), create(t, h, "/Users", `{"userName": "d"}`)
		ops := sendBulk(t, h, `{"failOnErrors": 1, "Operations": [
			{"method": "POST", "path": "/Users", "bulkId": "qwerty", "data": {"userName": "Alice"}},
			{"method": "PUT", "path": "`+b+`", "version": "W\/\"1\"", "data": {"userName": "Bob"}},
			{"method": "PATCH", "path": "`+c+`", "version": "W/\"1\"", "data": {"Operations": [{"op": "remove", "path": "nickName"}, {"op": "add", "path": "userName", "value": "Dave"}]}},
			{"method": "DELETE", "path": "`+d+`", "version": "W/\"1\""}
		]}`)
		if got := statuses(ops); got != "201 200 200 204" {
			t.Fatalf("statuses %s\n%v", got, ops)
		}
		if ops[1]["version"] != `W/"2"` || ops[1]["location"] != "http://example.com"+b || ops[1]["response"] != nil {
			t.Errorf("PUT returned %v", ops[1])
		}
		if ops[3]["location"] != "http://example.com"+d {
			t.Errorf("DELETE returned %v", ops[3])
		}
		equal(t, must(t, h, 200, "GET", c, ""), `{"userName": "Dave"}`)
		refuse(t, h, 404, "", "GET", d, "")
	})

	t.Run("references to later operations, in paths and PATCH", func(t *testing.T) {
		h := newServer(t)
		ops := sendBulk(t, h, `{"Operations": [
			{"method": "patch", "path": "/Groups/bulkId:g", "data": {"Operations": [{"op": "add", "path": "members", "value": [{"value": "bulkId:u"}]}]}},
			{"method": "POST", "path": "/Groups", "bulkId": "g", "data": {"displayName": "G"}},
			{"method": "POST", "path": "Users", "bulkId": "u", "data": {"userName": "bulkId is a word"}}
		]}`)
		if got := statuses(ops); got != "200 201 201" {
			t.Fatalf("statuses %s\n%v", got, ops)
		}
		equal(t, must(t, h, 200, "GET", "/Groups/"+idOf(ops[1]), ""), `{"displayName": "G", "members": [{"value": "`+idOf(ops[2])+`"}]}`)
	})
	t.Run("errors", func(t *testing.T) {
		h := newServer(t)
		path := create(t, h, "/Users", `{"userName": "a"}`)
		ops := sendBulk(t, h, `{"Operations": [
			{"method": "POST", "path": "/Users", "bulkId": "1", "data": {"userName": "a"}},
			{"method": "POST", "path": "/Groups", "bulkId": "2", "data": {"displayName": "G", "members": [{"value": "bulkId:1"}]}},
			{"method": "POST", "path": "/Groups", "bulkId": "3", "data": {"displayName": "G", "members": [{"value": "bulkId:none"}]}},
			{"method": "POST", "path": "/Users", "data": {"userName": "b"}},
			{"method": "POST", "path": "`+path+`", "bulkId": "4", "data": {"userName": "b"}},
			{"method": "PUT", "path": "/Users", "data": {"userName": "b"}},
			{"method": "GET", "path": "`+path+`"},
			{"method": "DELETE", "path": "/None/1"},
			{"method": "DELETE", "path": "/Users/1/2"},
			{"method": "DELETE", "path": "/Users/%zz"},
			{"method": "DELETE", "path": "`+path+`", "version": "W/\"0\""},
			{"method": "PATCH", "path": "`+path+`", "data": {}},
			{"method": "PUT", "path": "`+path+`"},
			{}
		]}`)
		if got, want := statuses(ops), "409 409 400 400 400 400 400 404 404 404 412 400 400 404"; got != want {
			t.Errorf("statuses %s, want %s", got, want)
		}
		if ops[0]["location"] != nil {
			t.Errorf("a failed POST has a location: %v", ops[0])
		}
		if res := ops[0]["response"].(map[string]any); res["scimType"] != "uniqueness" || res["status"] != "409" {
			t.Errorf("response %v", res)
		}
	})
	t.Run("failOnErrors", func(t *testing.T) {
		h := newServer(t)
		create(t, h, "/Users", `{"userName": "a"}`)
		const taken = `{"method": "POST", "path": "/Users", "bulkId": "%d", "data": {"userName": "a"}}`
		const free = `{"method": "POST", "path": "/Users", "bulkId": "%d", "data": {"userName": "free%[1]d"}}`
		one, two := fmt.Sprintf(taken, 1), fmt.Sprintf(taken, 2)
		ok3, ok4 := fmt.Sprintf(free, 3), fmt.Sprintf(free, 4)
		for _, tc := range []struct {
			ops, want string
		}{
			{`"failOnErrors": 1, "Operations": [` + strings.Join([]string{ok3, one, ok4}, ",") + `]`, "201 409"},
			{`"failOnErrors": 2, "Operations": [` + strings.Join([]string{one, two, ok4}, ",") + `]`, "409 409"},
			{`"failOnErrors": 0, "Operations": [` + strings.Join([]string{one, two, ok4}, ",") + `]`, "409 409 201"},
			// The second is not tried, since what it refers to was the last error allowed.
			{`"failOnErrors": 1, "Operations": [{"method": "DELETE", "path": "/Users/bulkId:1"},` + one + `]`, "409"},
		} {
			if got := statuses(sendBulk(t, h, "{"+tc.ops+"}")); got != tc.want {
				t.Errorf("%s: statuses %s, want %s", tc.ops, got, tc.want)
			}
		}
	})
	t.Run("nothing to do", func(t *testing.T) {
		if ops := sendBulk(t, newServer(t), `{"Operations": []}`); len(ops) != 0 {
			t.Errorf("got %v", ops)
		}
	})
	t.Run("many that depend on one another", func(t *testing.T) {
		h := newServer(t)
		var ops []string
		for i := range 1000 {
			ops = append(ops, fmt.Sprintf(`{"method": "POST", "path": "/Groups", "bulkId": "%d", "data": {"displayName": "%[1]d", "members": [{"value": "bulkId:%d"}]}}`, i, (i+1)%1000))
		}
		got := statuses(sendBulk(t, h, `{"Operations": [`+strings.Join(ops, ",")+`]}`))
		if got != strings.TrimSpace(strings.Repeat("409 ", 1000)) {
			t.Error("a circle of 1000 was not refused")
		}
	})

	h := newServer(t)
	for body, scimType := range map[string]string{
		`[]`:                  "invalidSyntax",
		`{}`:                  "invalidSyntax",
		`{"Operations": {}}`:  "invalidSyntax",
		`{"Operations": [1]}`: "invalidSyntax",
		`{"Operations": [], "failOnErrors": "1"}`:                                                "invalidValue",
		`{"Operations": [{"method": 1}]}`:                                                        "invalidValue",
		`{"Operations": [{"method": "POST", "bulkId": "1"}, {"method": "POST", "bulkId": "1"}]}`: "invalidValue",
	} {
		refuse(t, h, 400, scimType, "POST", "/Bulk", body)
	}
}

// TestBulkPatch204 has a store that does not return the resource it patched.
func TestBulkPatch204(t *testing.T) {
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, ResourceTypes: []scim.ResourceType{resources.Groups(&patcher{Store: newStore()})}})
	path := create(t, h, "/Groups", `{"displayName": "G"}`)
	ops := sendBulk(t, h, `{"Operations": [{"method": "PATCH", "path": "`+path+`", "data": {"Operations": [{"op": "add", "path": "members", "value": "1"}]}}]}`)
	if want := (map[string]any{"method": "PATCH", "status": "204", "location": "http://example.com" + path}); !reflect.DeepEqual(ops[0], want) {
		t.Errorf("got %v, want %v", ops[0], want)
	}
}

// TestBulkPathsThatBecomeTheSame checks that keys are compared once references are resolved.
func TestBulkPathsThatBecomeTheSame(t *testing.T) {
	for value, want := range map[string]string{
		`{"members[value eq \"bulkId:a\"].display": "1", "members[value eq \"bulkId:b\"].display": "2"}`:   "201 201 200",
		`{"members[value eq \"bulkId:a\"].display": "1", "members[value EQ \"bulkId:a\"].display": "2"}`:   "201 201 400",
		`{"members[value eq \"bulkId:a\"].display": "1", "members[(value eq \"bulkId:a\")].display": "2"}`: "201 201 400",
		`{"members[value eq \"bulkId:a\"].display": "1", "MEMBERS[value eq \"bulkId:a\"].display": "2"}`:   "201 201 400",
		`{"members[value eq \"x\"].display": "1", "members[value EQ \"x\"].display": "2"}`:                 "201 201 400",
	} {
		h := newServer(t)
		group := create(t, h, "/Groups", `{"displayName": "G"}`)
		ops := sendBulk(t, h, `{"Operations": [
			{"method": "POST", "path": "/Users", "bulkId": "a", "data": {"userName": "a"}},
			{"method": "POST", "path": "/Users", "bulkId": "b", "data": {"userName": "b"}},
			{"method": "PATCH", "path": "`+group+`", "data": {"Operations": [
				{"op": "add", "path": "members", "value": ["bulkId:a", "bulkId:b", "x"]}, {"op": "replace", "value": `+value+`}]}}]}`)
		if got := statuses(ops); got != want {
			t.Errorf("%s: statuses %s, want %s\n%v", value, got, want, ops[2])
		}
	}
}

func TestBulkIDThatNoStoreHas(t *testing.T) {
	store := &patcher{Store: newStore()}
	h := newHandler(t, scim.Config{MaxBulkOperations: 10, ResourceTypes: []scim.ResourceType{resources.Groups(store)}})
	ops := sendBulk(t, h, `{"Operations": [
		{"method": "PATCH", "path": "/Groups/a%00", "data": {"Operations": [{"op": "add", "path": "externalId", "value": "x"}]}},
		{"method": "PATCH", "path": "/Groups/a%ff", "data": {"Operations": [{"op": "add", "path": "externalId", "value": "x"}]}}]}`)
	if got := statuses(ops); got != "404 404" || store.ops != nil {
		t.Errorf("statuses %s, and the store was given %v", got, store.ops)
	}
}
