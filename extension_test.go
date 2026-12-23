package scim_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/shutthegoatup/scim"
)

// colorWith returns widgets whose extension has another attribute.
func colorWith(store scim.Store, a scim.Attribute) scim.ResourceType {
	t := widgets(store)
	color := &t.Extensions[0].Schema
	color.Attributes = append(color.Attributes, a)
	return t
}

// TestExtensionRemoved removes a whole extension, which may take away what is required in it
// but not what can only be replaced.
func TestExtensionRemoved(t *testing.T) {
	const color = `"` + colorURN + `"`
	for _, tc := range []struct {
		name      string
		attribute scim.Attribute
		value     string
		refused   bool
	}{
		{"required", scim.Attribute{Name: "code", Required: true}, `"c"`, false},
		{"boolean", scim.Attribute{Name: "glossy", Type: scim.Boolean}, `true`, true},
		{"writeOnly", scim.Attribute{Name: "pin", Mutability: scim.WriteOnly, Returned: scim.ReturnedNever}, `"1"`, true},
	} {
		patching := &patcher{Store: newStore()}
		for route, store := range map[string]scim.Store{"Update": newStore(), "Patcher": patching} {
			t.Run(tc.name+" with "+route, func(t *testing.T) {
				h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{colorWith(store, tc.attribute)}})
				created := fmt.Sprintf(`{"label": "l", %s: {"name": "red", %q: %s}}`, color, tc.attribute.Name, tc.value)
				for _, op := range []string{
					`{"op": "remove", "path": ` + color + `}`,
					`{"op": "replace", "path": ` + color + `, "value": null}`,
					`{"op": "add", "path": ` + color + `, "value": null}`,
					`{"op": "replace", "value": {` + color + `: null}}`,
					`{"op": "add", "value": {` + color + `: null}}`,
				} {
					path := create(t, h, "/Widgets", created)
					patching.ops = nil
					if tc.refused {
						if route == "Patcher" && !strings.Contains(op, "path") {
							continue // See TestNullExtension.
						}
						unchanged(t, h, "mutability", "PATCH", path, patchOps(op))
						if patching.ops != nil {
							t.Errorf("%s reached the Patcher", op)
						}
						continue
					}
					w := send(t, h, "PATCH", path, patchOps(op))
					if route == "Patcher" {
						if w.Code != 204 || len(patching.ops) != 4 {
							t.Errorf("%s: status %d, operations %v", op, w.Code, patching.ops)
						}
					} else if got := must(t, h, 200, "GET", path, ""); w.Code != 200 || got[colorURN] != nil {
						t.Errorf("%s: status %d and left %v", op, w.Code, got)
					}
				}
			})
		}
	}
}

// TestNullExtension checks that a null extension among the values of a PATCH is refused only if
// there is something to remove.
func TestNullExtension(t *testing.T) {
	const color = `"` + colorURN + `"`
	for _, a := range []scim.Attribute{
		{Name: "glossy", Type: scim.Boolean},
		{Name: "pin", Mutability: scim.WriteOnly, Returned: scim.ReturnedNever},
	} {
		h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{colorWith(newStore(), a)}})
		null := `{"op": "replace", "value": {` + color + `: null, "code": "c"}}`
		path := create(t, h, "/Widgets", `{"label": "l"}`)
		equal(t, must(t, h, 200, "PATCH", path, patchOps(null)), `{"label": "l", "code": "c"}`)
		equal(t, must(t, h, 200, "PATCH", path, patchOps(null+", "+null)), `{"label": "l", "code": "c"}`)
		unchanged(t, h, "mutability", "PATCH", path, patchOps(`{"op": "remove", "path": `+color+`}`))
		unchanged(t, h, "mutability", "PATCH", path, patchOps(`{"op": "add", "path": "`+colorURN+`:name", "value": "red"}, `+null))
		unchanged(t, h, "mutability", "PATCH", create(t, h, "/Widgets", `{"label": "l", `+color+`: {"name": "red"}}`), patchOps(null))

		store := &patcher{}
		h = newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{colorWith(store, a)}})
		must(t, h, 204, "PATCH", "/Widgets/1", patchOps(`{"op": "replace", "value": {`+color+`: null}}`))
		if len(store.ops) != 4 || store.ops[0].Path.String() != colorURN+":"+a.Name {
			t.Errorf("the Patcher was given %v, want the removal of %s first", store.ops, a.Name)
		}
	}
}

// TestExtensionWithReadOnly checks that what the server alone says is not in the way of a removal,
// nor removed.
func TestExtensionWithReadOnly(t *testing.T) {
	store := &patcher{}
	faded := scim.Attribute{Name: "faded", Type: scim.Boolean, Mutability: scim.ReadOnly}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{colorWith(store, faded)}})
	must(t, h, 204, "PATCH", "/Widgets/1", patchOps(`{"op": "remove", "path": "`+colorURN+`"}`))
	if len(store.ops) != 3 {
		t.Errorf("the Patcher was given %v, want the removal of the three others", store.ops)
	}
}

func TestNullExtensionThatIsRequired(t *testing.T) {
	w := widgets(newStore())
	w.Extensions[0].Required = true
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{w}})
	path := create(t, h, "/Widgets", `{"label": "l", "`+colorURN+`": {"name": "red"}}`)
	unchanged(t, h, "invalidValue", "PATCH", path, patchOps(`{"op": "replace", "value": {"`+colorURN+`": null}}`))
	unchanged(t, h, "mutability", "PATCH", path, patchOps(`{"op": "remove", "path": "`+colorURN+`"}`))
}

// TestExtensionLeftOut checks what a PUT without an extension leaves of it.
func TestExtensionLeftOut(t *testing.T) {
	glossy := scim.Attribute{Name: "glossy", Type: scim.Boolean}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{colorWith(newStore(), glossy)}})
	const red = `{"label": "l", "` + colorURN + `": {"name": "red", "shade": "dark"%s}}`
	for _, tc := range []struct{ created, put, want string }{
		{fmt.Sprintf(red, ""), `{"label": "l"}`, `{"label": "l"}`},
		{fmt.Sprintf(red, ""), `{"label": "l", "` + colorURN + `": null}`, `{"label": "l"}`},
		{fmt.Sprintf(red, `, "glossy": true, "origin": "o"`), `{"label": "l"}`, `{"label": "l", "` + colorURN + `": {"glossy": true, "origin": "o"}}`},
		{fmt.Sprintf(red, `, "glossy": false`), fmt.Sprintf(red, ""), fmt.Sprintf(red, `, "glossy": false`)},
		{fmt.Sprintf(red, `, "glossy": false`), fmt.Sprintf(red, `, "glossy": true`), fmt.Sprintf(red, `, "glossy": true`)},
	} {
		path := create(t, h, "/Widgets", tc.created)
		equal(t, must(t, h, 200, "PUT", path, tc.put), tc.want)
	}
}

// crews is a resource type with members of whom one leads, and shifts that start at a time.
func crews(store scim.Store) scim.ResourceType {
	return scim.ResourceType{Name: "Crew", Endpoint: "/Crews", Store: store, Schema: scim.Schema{ID: "urn:example:2.0:Crew", Attributes: []scim.Attribute{
		{Name: "crew", Type: scim.Complex, MultiValued: true, SubAttributes: []scim.Attribute{
			{Name: "value", Mutability: scim.Immutable, Required: true},
			{Name: "role"},
			{Name: "badge", Mutability: scim.Immutable},
			{Name: "primary", Type: scim.Boolean},
		}},
		{Name: "shifts", Type: scim.Complex, MultiValued: true, SubAttributes: []scim.Attribute{
			{Name: "place", Required: true},
			{Name: "code", CaseExact: true},
			{Name: "start", Type: scim.DateTime},
			{Name: "note", Returned: scim.ReturnedNever},
		}},
	}}}
}

func TestListsOfTheHostsOwn(t *testing.T) {
	const crew = `{"crew": [{"value": "a", "badge": "1"}, {"value": "b", "primary": true}],
		"shifts": [{"place": "dock", "code": "X", "start": "2026-01-01T08:00:00Z"}, {"place": "yard", "code": "x"}]}`
	const shifts = `"shifts": [{"place": "dock", "code": "X", "start": "2026-01-01T08:00:00Z"}, {"place": "yard", "code": "x"}]`
	const members = `"crew": [{"value": "a", "badge": "1"}, {"value": "b", "primary": true}]`
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{crews(newStore())}})
	for _, tc := range []struct{ name, op, want string }{
		{"the second of two primaries wins, as when they come alone",
			`{"op": "add", "path": "crew", "value": {"value": "c", "primary": true}}, {"op": "add", "path": "crew", "value": {"value": "d", "primary": true}}`,
			`{"crew": [{"value": "a", "badge": "1"}, {"value": "b", "primary": false}, {"value": "c", "primary": false}, {"value": "d", "primary": true}], ` + shifts + `}`},
		{"a member who is there gains what they lacked, but keeps what cannot change",
			`{"op": "add", "path": "crew", "value": [{"value": "a", "badge": "2", "role": "cook"}, {"value": "b", "badge": "3"}]}`,
			`{"crew": [{"value": "a", "badge": "1", "role": "cook"}, {"value": "b", "primary": true, "badge": "3"}], ` + shifts + `}`},
		{"a listed time in another zone", `{"op": "remove", "path": "shifts", "value": [{"start": "2026-01-01T09:00:00+01:00"}]}`,
			`{` + members + `, "shifts": [{"place": "yard", "code": "x"}]}`},
		{"a listed value whose letter case counts", `{"op": "remove", "path": "shifts", "value": [{"code": "x"}]}`,
			`{` + members + `, "shifts": [{"place": "dock", "code": "X", "start": "2026-01-01T08:00:00Z"}]}`},
		{"a listed value whose letter case counts, among others", `{"op": "remove", "path": "shifts", "value": [{"code": "x", "place": "dock"}, {"code": "x", "place": "YARD"}]}`,
			`{` + members + `, "shifts": [{"place": "dock", "code": "X", "start": "2026-01-01T08:00:00Z"}]}`},
		{"a listed value whose letter case does not", `{"op": "remove", "path": "shifts", "value": [{"place": "DOCK"}]}`,
			`{` + members + `, "shifts": [{"place": "yard", "code": "x"}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			equal(t, must(t, h, 200, "PATCH", create(t, h, "/Crews", crew), patchOps(tc.op)), tc.want)
		})
	}

	path := create(t, h, "/Crews", crew)
	// Which shifts have a note is a secret, and a removal would tell.
	unchanged(t, h, "invalidValue", "PATCH", path, patchOps(`{"op": "remove", "path": "shifts", "value": [{"note": "x"}]}`))
	unchanged(t, h, "invalidValue", "PATCH", path, patchOps(`{"op": "replace", "path": "shifts[code eq \"X\"]", "value": {"code": "Y"}}`))
}

// TestAddsToAPatcher checks that adds are not joined to one with two primaries.
func TestAddsToAPatcher(t *testing.T) {
	store := &patcher{}
	h := newHandler(t, scim.Config{ResourceTypes: []scim.ResourceType{crews(store)}})
	add := func(value string) string { return `{"op": "add", "path": "crew", "value": ` + value + `}` }
	must(t, h, 204, "PATCH", "/Crews/1", patchOps(add(`"a"`)+", "+add(`{"value": "b", "primary": true}`)+", "+add(`"c"`)+", "+add(`{"value": "d", "primary": true}`)))
	var got []int
	for _, op := range store.ops {
		got = append(got, len(op.Value.([]any)))
	}
	if fmt.Sprint(got) != "[1 2 1]" {
		t.Errorf("the operations add %v members, want [1 2 1]", got)
	}
}
