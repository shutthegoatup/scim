package scim_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

// authenticate stands for the host's own middleware.
func authenticate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// A server for users and groups, below /scim/v2. A real one has stores over its database in
// place of scimtest.Store.
func Example() {
	h, err := scim.NewHandler(scim.Config{
		ResourceTypes: []scim.ResourceType{
			resources.Users(&scimtest.Store{Unique: "userName"}),
			resources.Groups(&scimtest.Store{}),
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/scim/v2/", authenticate(http.StripPrefix("/scim/v2", h)))
	server := httptest.NewServer(mux)
	defer server.Close()

	req, err := http.NewRequest("POST", server.URL+"/scim/v2/Users?attributes=userName,active",
		strings.NewReader(`{"userName": "bjensen", "active": "True"}`))
	if err != nil {
		log.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Content-Type", "application/scim+json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		log.Fatal(err)
	}
	defer resp.Body.Close()
	var user resources.User
	if err := decode(resp.Body, &user); err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.StatusCode, user.UserName, *user.Active)
	// Output: 201 bjensen true
}

// Badge is the extension of ExampleExtension as the host's code sees it.
type Badge struct {
	Number int64  `json:"number,omitzero"`
	Color  string `json:"color,omitempty"`
}

// Employee is a user with the extension.
type Employee struct {
	resources.User
	Badge Badge `json:"urn:example:params:scim:schemas:extension:badge:2.0:User,omitzero"`
}

// An extension of the host's own on the RFC's User, declared as a schema for clients and as
// a struct for the host's code.
func ExampleExtension() {
	store := &scimtest.Store{Unique: "userName"}
	users := resources.Users(store)
	users.Extensions = append(users.Extensions, scim.Extension{Schema: scim.Schema{
		ID:   "urn:example:params:scim:schemas:extension:badge:2.0:User",
		Name: "Badge",
		Attributes: []scim.Attribute{
			{Name: "number", Type: scim.Integer, Description: "The number on the badge."},
			{Name: "color", CanonicalValues: []string{"red", "blue"}},
		},
	}})
	h, err := scim.NewHandler(scim.Config{ResourceTypes: []scim.ResourceType{users}})
	if err != nil {
		log.Fatal(err)
	}

	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/Users", strings.NewReader(`{
		"schemas": [
			"urn:ietf:params:scim:schemas:core:2.0:User",
			"urn:example:params:scim:schemas:extension:badge:2.0:User"
		],
		"userName": "bjensen",
		"urn:example:params:scim:schemas:extension:badge:2.0:User": {"number": 42, "color": "red"}
	}`)))
	var created scim.Resource
	if err := decode(w.Body, &created); err != nil {
		log.Fatal(err)
	}
	var e Employee
	if err := created.Decode(&e); err != nil {
		log.Fatal(err)
	}
	fmt.Println(w.Code, e.UserName, e.Badge.Number, e.Badge.Color)

	w = httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("POST", "/Users", strings.NewReader(`{
		"userName": "jsmith",
		"urn:example:params:scim:schemas:extension:badge:2.0:User": {"number": "forty-two"}
	}`)))
	fmt.Println(w.Body)
	// Output:
	// 201 bjensen 42 red
	// {"detail":"The attribute urn:example:params:scim:schemas:extension:badge:2.0:User:number is of type integer","schemas":["urn:ietf:params:scim:api:messages:2.0:Error"],"scimType":"invalidValue","status":"400"}
}

// groupTable stands for a host's tables of groups and their members.
type groupTable struct {
	scimtest.Store // for all but Patch
}

// Patch changes a group without loading its members, in one transaction that the printing
// stands for. What it does not know it leaves to Update. This host keeps no versions.
func (g *groupTable) Patch(_ context.Context, id string, ops []scim.Operation, match scim.IfMatch, _ scim.Selection) (scim.Resource, error) {
	if err := match.Check(""); err != nil {
		return nil, err
	}
	var statements []string
	for _, op := range ops {
		if op.Path.Attr != (filter.Attr{Name: "members"}) {
			return nil, errors.ErrUnsupported
		}
		ids, listed := filter.AnyOf(op.Path.Filter, "value")
		switch {
		case op.Op == scim.Add && op.Path.Filter == nil:
			var members []resources.Member
			if err := op.Decode(&members); err != nil {
				return nil, err
			}
			for _, m := range members {
				statements = append(statements, "INSERT INTO group_member VALUES ("+id+", "+m.Value+") ON CONFLICT DO NOTHING")
			}
		case op.Op == scim.Remove && listed:
			statements = append(statements, "DELETE FROM group_member WHERE group_id = "+id+" AND user_id = ANY ("+strings.Join(ids, ", ")+")")
		default:
			return nil, errors.ErrUnsupported
		}
	}
	fmt.Println(strings.Join(statements, "\n"))
	return nil, nil
}

// A store for groups with many members implements Patcher for the changes that providers
// make most.
func ExamplePatcher() {
	h, err := scim.NewHandler(scim.Config{ResourceTypes: []scim.ResourceType{resources.Groups(&groupTable{})}})
	if err != nil {
		log.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("PATCH", "/Groups/7", strings.NewReader(`{
		"schemas": ["urn:ietf:params:scim:api:messages:2.0:PatchOp"],
		"Operations": [
			{"op": "Add", "path": "members", "value": [{"value": "1"}, {"value": "2"}]},
			{"op": "Remove", "path": "members", "value": [{"value": "3"}]},
			{"op": "remove", "path": "members[value eq \"4\"]"}
		]
	}`)))
	fmt.Println(w.Code)
	// Output:
	// INSERT INTO group_member VALUES (7, 1) ON CONFLICT DO NOTHING
	// INSERT INTO group_member VALUES (7, 2) ON CONFLICT DO NOTHING
	// DELETE FROM group_member WHERE group_id = 7 AND user_id = ANY (3, 4)
	// 204
}

func decode(r io.Reader, v any) error {
	return json.UnmarshalRead(r, v)
}
