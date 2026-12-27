package scim_test

import (
	"context"
	"encoding/json/v2"
	"math/rand/v2"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/resources"
	"github.com/shutthegoatup/scim/scimtest"
)

// replaying is a Patcher that applies the operations by sending them, as it was given them,
// to a handler without one.
type replaying struct {
	*scimtest.Store
	t       testing.TB
	path    string
	handler http.Handler
}

func (r *replaying) Patch(_ context.Context, id string, ops []scim.Operation, _ scim.IfMatch, _ scim.Selection) (scim.Resource, error) {
	var list []any
	for _, o := range ops {
		m := map[string]any{"op": o.Op, "path": o.Path.String()}
		if o.Op != scim.Remove {
			m["value"] = o.Value
		}
		list = append(list, m)
	}
	w := send(r.t, r.handler, "PATCH", r.path+"/"+id, encode(r.t, map[string]any{"Operations": list}))
	if w.Code != 200 {
		var e struct {
			Type   scim.ErrorType `json:"scimType"`
			Detail string         `json:"detail"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &e); err != nil {
			r.t.Fatal(err)
		}
		return nil, &scim.Error{Status: w.Code, Type: e.Type, Detail: e.Detail}
	}
	return nil, nil
}

// patchCases have a resource, and the paths and values from which to make operations on it.
var patchCases = []struct {
	endpoint, body string
	paths, values  []string
}{
	{
		"/Users", `{"userName": "u", "active": true, "password": "p", "name": {"givenName": "B"},
			"emails": [{"value": "a", "type": "work", "primary": true}, {"value": "b", "type": "home"}, {"value": "c"}, {"display": "only"}],
			"` + enterprise + `": {"manager": {"value": "1"}, "department": "d"}}`,
		[]string{
			"", "active", "userName", "password", "name", "name.givenName", "emails", "emails.value", "emails.primary", "emails.display",
			`emails[type eq "work"]`, `emails[type eq "work"].value`, `emails[type eq "zz"].value`, `emails[type eq "zz"]`, `emails[value eq "a"]`,
			`emails[primary eq true].display`, `emails[type eq "home" or type eq "work"].primary`, `emails[type ne "work"]`,
			enterprise, enterprise + ":manager", enterprise + ":manager.value", enterprise + ".department", "department",
		},
		[]string{
			`"x"`, `""`, `null`, `[]`, `{}`, `true`, `"False"`, `{"value": "a", "type": "home"}`, `[{"value": "a"}, {"value": "n", "primary": true}]`,
			`[{"display": "only"}]`, `{"primary": true}`, `{"active": "False", "name.givenName": null, "emails[type eq \"work\"].value": "q", "` + enterprise + `": {"manager": "5"}}`,
			`{"password": null, "title": "t"}`, `{"givenName": "", "familyName": "F"}`, `{"manager": null, "department": ""}`, `[null]`, `["a", "b"]`,
			`[{"value": "c", "type": "work"}, {"value": "c", "type": "home"}, "c"]`,
		},
	},
	{
		"/Groups", `{"displayName": "G", "members": [{"value": "a", "type": "User"}, {"value": "b"}, {"value": "c", "type": "Group"}]}`,
		[]string{
			"", "displayName", "members", "members", "members", `members[value eq "a"]`, `members[value eq "zz"]`, `members[value eq "a"].display`,
			`members[value eq "b" or value eq "a"]`, `members[type eq "User"]`, "members.display", "members.value",
		},
		[]string{
			`"a"`, `""`, `null`, `[]`, `[{"value": "a"}]`, `[{"value": "a", "type": "Group"}, {"value": "A"}]`, `[{"type": "User"}]`, `{"display": "x"}`,
			`[{"display": "x"}, {"value": "n"}]`, `[{"value": "n", "display": "N"}]`, `{"members": [{"value": "n"}], "displayName": "H"}`, `{"members": null}`,
			`[{"value": "a", "$ref": "other"}]`,
		},
	},
	{
		"/Widgets", `{"label": "l", "serial": "s", "secret": "x", "count": 3, "on": true, "tags": ["a", "B"], "size": {"width": 1, "unit": "cm"},
			"parts": [{"value": "p", "maker": "m", "since": "2011-05-13T04:42:34Z"}, {"value": "q", "type": "t"}],
			"` + colorURN + `": {"name": "red", "origin": "o"}}`,
		[]string{
			"", "label", "serial", "secret", "count", "on", "tags", `tags[value eq "a"]`, "size", "size.width", "size.unit", "parts", `parts[value eq "p"]`,
			`parts[value eq "p"].maker`, `parts[since gt "2010-01-01T00:00:00Z"].type`, `parts[since eq "2012-01-01T00:00:00Z"].type`, "parts.maker", "parts.since",
			colorURN, colorURN + ":name", colorURN + ":origin", colorURN + ":shade",
		},
		[]string{
			`"x"`, `null`, `""`, `1`, `2.5`, `["a", "c"]`, `"A"`, `{"width": 2}`, `{"unit": "in"}`, `{"width": null}`, `[{"value": "p", "maker": "other"}]`,
			`{"value": "p", "type": "n"}`, `[{"since": "2011-05-13T05:42:34+01:00"}]`, `"2011-05-13T04:42:34Z"`, `{"name": "blue"}`, `{"shade": "dark"}`, `{"name": null}`, `[]`,
			`{"origin": "z"}`, `{"secret": null, "tags": "z"}`,
		},
	},
}

// FuzzPatcher checks that a Patcher and Store.Update refuse the same requests, though maybe for
// another of their mistakes, and that the operations which a Patcher is given do what the
// client's would have.
func FuzzPatcher(f *testing.F) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 1000 {
		seed := make([]byte, 1+3*(1+random.IntN(3)))
		for i := range seed {
			seed[i] = byte(random.IntN(256))
		}
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, choices []byte) {
		choose := func(n int) int {
			if len(choices) == 0 {
				return 0
			}
			c := int(choices[0]) % n
			choices = choices[1:]
			return c
		}
		pc := patchCases[choose(len(patchCases))]
		var ops []string
		for len(choices) > 0 && len(ops) < 8 {
			op := []string{"add", "replace", "remove"}[choose(3)]
			ops = append(ops, `{"op": "`+op+`", "path": `+encode(t, pc.paths[choose(len(pc.paths))])+`, "value": `+pc.values[choose(len(pc.values))]+`}`)
		}
		if len(ops) == 0 {
			return
		}
		request := patchOps(strings.Join(ops, ", "))

		types := func(store scim.Store) []scim.ResourceType {
			return []scim.ResourceType{resources.Users(store), resources.Groups(store), widgets(store)}
		}
		run := func(h http.Handler) (status int, before, after map[string]any) {
			path := create(t, h, pc.endpoint, pc.body)
			before = must(t, h, 200, "GET", path, "")
			w := send(t, h, "PATCH", path, request)
			after = must(t, h, 200, "GET", path, "")
			if w.Code >= 400 && !reflect.DeepEqual(after, before) {
				t.Errorf("%s was refused, but changed\n%v\nto\n%v", request, before, after)
			}
			for _, r := range []map[string]any{before, after} {
				delete(r, "id")
				delete(r, "meta")
			}
			return w.Code, before, after
		}
		status, _, after := run(newHandler(t, scim.Config{ResourceTypes: types(newStore())}))
		if status >= 500 {
			t.Fatalf("%s: status %d", request, status)
		}

		store := &scimtest.Store{}
		patcher := &replaying{Store: store, t: t, path: pc.endpoint, handler: newHandler(t, scim.Config{ResourceTypes: types(store)})}
		status2, before2, after2 := run(newHandler(t, scim.Config{ResourceTypes: types(patcher)}))
		if status2 == 204 {
			status2 = 200
		}
		if status == 400 && status2 == 400 {
			return // They may find different mistakes first.
		}
		if status != status2 || !reflect.DeepEqual(after, after2) {
			t.Errorf("%s on\n%v\nUpdate: %d %v\nPatcher: %d %v", request, before2, status, after, status2, after2)
		}
	})
}
