package scimtest_test

import (
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
	"github.com/shutthegoatup/scim/filter"
	"github.com/shutthegoatup/scim/scimtest"
)

func TestStoreSorts(t *testing.T) {
	const urn = "urn:example:2.0:X"
	var store scimtest.Store
	for _, r := range []scim.Resource{
		{"name": "b", "n": int64(2), "f": 0.5, "on": true, "tags": []any{"z"}, urn: map[string]any{"x": "2"},
			"emails": []any{map[string]any{"value": "a"}, map[string]any{"value": "c", "primary": true}}},
		{"name": "none"},
		{"name": "A", "n": int64(10), "f": 0.25, "on": false, "tags": []any{"y"}, urn: map[string]any{"x": "1"},
			"emails": []any{map[string]any{"value": "b"}}},
	} {
		if _, err := store.Create(t.Context(), r, scim.Selection{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		by         filter.Attr
		descending bool
		want       string
	}{
		{filter.Attr{}, false, "b none A"},
		{filter.Attr{Name: "name"}, false, "A b none"},
		{filter.Attr{Name: "name"}, true, "none b A"},
		{filter.Attr{Name: "n"}, false, "b A none"},
		{filter.Attr{Name: "f"}, false, "A b none"},
		{filter.Attr{Name: "on"}, false, "A b none"},
		{filter.Attr{Name: "tags"}, false, "A b none"},
		{filter.Attr{Name: "emails", Sub: "value"}, false, "A b none"},
		{filter.Attr{Schema: urn, Name: "x"}, false, "A b none"},
		{filter.Attr{Schema: urn, Name: "x"}, true, "none b A"},
	} {
		page, err := store.List(t.Context(), scim.Query{SortBy: tc.by, Descending: tc.descending, StartIndex: 1, Count: 10})
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, r := range page.Resources {
			names = append(names, r["name"].(string))
		}
		if got := strings.Join(names, " "); got != tc.want {
			t.Errorf("by %s, descending %v: got %s, want %s", tc.by, tc.descending, got, tc.want)
		}
	}
}

// TestStorePassword checks that a change without a password keeps the one there is, and that
// a client cannot see it.
func TestStorePassword(t *testing.T) {
	store := &scimtest.Store{}
	created, err := store.Create(t.Context(), scim.Resource{"userName": "a", "password": "secret"}, scim.Selection{})
	if err != nil || created["password"] != nil {
		t.Fatalf("got %v, %v", created, err)
	}
	_, err = store.Update(t.Context(), created.ID(), scim.Change{Apply: func(scim.Resource) (scim.Resource, error) {
		return scim.Resource{"id": created.ID(), "userName": "b"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	page, err := store.List(t.Context(), scim.Query{StartIndex: 1, Count: 1, Filter: filter.Compare{Attr: filter.Attr{Name: "password"}, Op: filter.Equal, Value: "secret"}})
	if err != nil || page.Total != 1 || page.Resources[0]["userName"] != "b" || page.Resources[0]["password"] != nil {
		t.Errorf("got %v, %v", page, err)
	}
}
