package scim_test

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
)

// patcher is a store that keeps the operations it is given.
type patcher struct {
	scim.Store
	ops      []scim.Operation
	match    scim.IfMatch
	resource scim.Resource
	err      error
}

func (p *patcher) Patch(_ context.Context, _ string, ops []scim.Operation, match scim.IfMatch) (scim.Resource, error) {
	p.ops, p.match = ops, match
	return p.resource, p.err
}

// TestPatcherOperations checks the forms that Operation documents.
func TestPatcherOperations(t *testing.T) {
	store := &patcher{}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{scim.Users(store), scim.Groups(store)}})
	for _, tc := range []struct {
		path, ops string
		want      []string // op and path
		values    []any
	}{
		{"/Groups/1", `{"op": "Add", "path": "MEMBERS", "value": [{"value": "a"}, "b", {"VALUE": "a"}]}`,
			[]string{`add members`}, []any{[]any{map[string]any{"value": "a"}, map[string]any{"value": "b"}}}},
		{"/Groups/1", `{"op": "remove", "path": "members", "value": [{"value": "a"}, {"value": "b"}]}`,
			[]string{`remove members[value eq "a" or value eq "b"]`}, []any{nil}},
		{"/Groups/1", `{"op": "remove", "path": "members", "value": {"type": "User", "display": "x"}}`,
			[]string{`remove members[display eq "x" and type eq "User"]`}, []any{nil}},
		{"/Groups/1", `{"op": "remove", "path": "members[value eq a]"}`,
			[]string{`remove members[value eq "a"]`}, []any{nil}},
		{"/Groups/1", `{"op": "replace", "path": "members", "value": []}, {"op": "add", "path": "members", "value": []}`,
			[]string{`remove members`}, []any{nil}},
		{"/Groups/1", `{"op": "replace", "value": {"id": "1", "displayName": "G"}}`,
			[]string{`replace displayName`}, []any{"G"}},
		{"/Users/1", `{"op": "replace", "path": "name", "value": {"familyName": "F", "givenName": "G", "middleName": null}}`,
			[]string{`replace name.familyName`, `replace name.givenName`, `remove name.middleName`}, []any{"F", "G", nil}},
		{"/Users/1", `{"op": "replace", "path": "` + enterprise + `", "value": {"manager": "m", "department": "d"}}`,
			[]string{`replace ` + enterprise + `:department`, `replace ` + enterprise + `:manager.value`}, []any{"d", "m"}},
		{"/Users/1", `{"op": "replace", "path": "active", "value": "False"}`,
			[]string{`replace active`}, []any{false}},
		{"/Users/1", `{"op": "add", "path": "emails[type eq \"work\"].value", "value": "x"}`,
			[]string{`add emails[type eq "work"].value`}, []any{"x"}},
		{"/Users/1", `{"op": "remove", "path": "name"}`, []string{`remove name`}, []any{nil}},
	} {
		must(t, h, 204, "PATCH", tc.path, patchOps(tc.ops), "If-Match", `"1"`)
		var got []string
		var values []any
		for _, op := range store.ops {
			got = append(got, string(op.Op)+" "+op.Path.String())
			values = append(values, op.Value)
		}
		if !reflect.DeepEqual(got, tc.want) || !reflect.DeepEqual(values, tc.values) {
			t.Errorf("%s: got\n%q %v\nwant\n%q %v", tc.ops, got, values, tc.want, tc.values)
		}
		if store.match.Check("1") != nil || store.match.Check("2") == nil {
			t.Error("Patch was not given the If-Match header")
		}
	}

	must(t, h, 204, "PATCH", "/Groups/1", patchOps(`{"op": "remove", "path": "members", "value": [{"value": "a"}, {"value": "b"}]}`))
	if ids, ok := filter.AnyOf(store.ops[0].Path.Filter, "value"); !ok || !reflect.DeepEqual(ids, []string{"a", "b"}) {
		t.Errorf("AnyOf gave %q, %v", ids, ok)
	}

	store.ops = nil
	refuse(t, h, 400, "invalidPath", "PATCH", "/Groups/1", patchOps(`{"op": "remove", "path": "members"}, {"op": "add", "path": "x", "value": 1}`))
	if store.ops != nil {
		t.Error("Patch was called for a request with a mistake")
	}
}

func TestPatcherResults(t *testing.T) {
	const op = `{"op": "replace", "path": "displayName", "value": "H"}`
	store := &patcher{Store: newStore()}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{scim.Groups(store)}})
	path := create(t, h, "/Groups", `{"displayName": "G"}`)

	w := send(t, h, "PATCH", path, patchOps(op))
	if w.Code != 204 || w.Body.Len() != 0 || w.Header().Get("Location") != "http://example.com"+path {
		t.Errorf("nil: status %d, Location %q\n%s", w.Code, w.Header().Get("Location"), w.Body)
	}
	// RFC 7644 §3.5.2 wants a body if the client named attributes.
	equal(t, must(t, h, 200, "PATCH", path+"?attributes=displayName", patchOps(op)), `{"displayName": "G"}`)

	store.resource = scim.Resource{"id": "1", "displayName": "returned"}
	equal(t, must(t, h, 200, "PATCH", path, patchOps(op)), `{"displayName": "returned"}`)

	store.resource, store.err = nil, scim.NotFound("1")
	refuse(t, h, 404, "", "PATCH", path, patchOps(op))

	store.err = errors.Join(errors.New("displayName"), errors.ErrUnsupported)
	equal(t, must(t, h, 200, "PATCH", path, patchOps(op)), `{"displayName": "H"}`)
}
