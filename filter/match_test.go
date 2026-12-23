package filter

import (
	"testing"
	"time"
)

func TestMatch(t *testing.T) {
	const enterprise = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	resource := map[string]any{
		"userName": "BJensen",
		"empty":    "",
		"active":   true,
		"age":      int64(42),
		"height":   1.75,
		"name":     map[string]any{"familyName": "Jensen"},
		"tags":     []any{"Red", "blue"},
		"meta":     map[string]any{"created": "2015-10-10T14:38:21-07:00"},
		"none":     []any{},
		"emails": []any{
			map[string]any{"type": "work", "value": "b@example.com"},
			map[string]any{"type": "home", "value": "b@home.example", "primary": true},
		},
		enterprise: map[string]any{"department": "Tours"},
	}
	when, err := time.Parse(time.RFC3339, "2015-10-10T21:38:21Z")
	if err != nil {
		t.Fatal(err)
	}
	created := Attr{Name: "meta", Sub: "created"}

	for _, tc := range []struct {
		filter string
		expr   Expr // if filter is empty
		want   bool
	}{
		{filter: `userName eq "bjensen"`, want: true},
		{filter: `userName ne "bjensen"`, want: false},
		{filter: `userName ne "x"`, want: true},
		{filter: `userName co "JENS"`, want: true},
		{filter: `userName co "x"`, want: false},
		{filter: `userName sw "bj"`, want: true},
		{filter: `userName sw "jensen"`, want: false},
		{filter: `userName ew "SEN"`, want: true},
		{filter: `userName ew "bj"`, want: false},
		{filter: `userName gt "bj"`, want: true},
		{filter: `userName lt "bj"`, want: false},
		{filter: `userName eq true`, want: false},
		{expr: Compare{Attr: Attr{Name: "userName"}, Op: Equal, Value: "bjensen", CaseExact: true}, want: false},
		{expr: Compare{Attr: Attr{Name: "userName"}, Op: StartsWith, Value: "BJ", CaseExact: true}, want: true},

		{filter: `active eq true`, want: true},
		{filter: `active eq false`, want: false},
		{filter: `active ne false`, want: true},
		{filter: `active ne true`, want: false},
		{filter: `active gt false`, want: false},

		{filter: `age eq 42`, want: true},
		{filter: `age eq 42.0`, want: true},
		{filter: `age gt 41`, want: true},
		{filter: `age gt 42`, want: false},
		{filter: `age ge 42`, want: true},
		{filter: `age ge 43`, want: false},
		{filter: `age lt 42.5`, want: true},
		{filter: `age lt 42`, want: false},
		{filter: `age le 42`, want: true},
		{filter: `age le 41`, want: false},
		{filter: `age ne 42`, want: false},
		{filter: `age co 4`, want: false},
		{filter: `age eq 1e999`, want: false},
		{filter: `age eq "42"`, want: false},
		{filter: `height eq 1.75`, want: true},
		{filter: `height gt 1`, want: true},
		{expr: Compare{Attr: Attr{Name: "age"}, Op: Equal, Value: int64(42)}, want: true},

		{expr: Compare{Attr: created, Op: Equal, Value: when}, want: true},
		{expr: Compare{Attr: created, Op: Greater, Value: when.Add(-time.Second)}, want: true},
		{expr: Compare{Attr: created, Op: Greater, Value: when}, want: false},
		{expr: Compare{Attr: Attr{Name: "userName"}, Op: Less, Value: when}, want: false},

		{filter: `name.familyName eq "jensen"`, want: true},
		{filter: `name.givenName eq "jensen"`, want: false},
		{filter: `userName.x eq "jensen"`, want: false},
		{filter: enterprise + `:department eq "tours"`, want: true},
		{filter: `department eq "tours"`, want: false},
		{filter: `urn:other:department eq "tours"`, want: false},

		// Without a value, only ne and eq null match.
		{filter: `title eq "x"`, want: false},
		{filter: `title ne "x"`, want: true},
		{filter: `title gt "x"`, want: false},
		{filter: `title eq null`, want: true},
		{filter: `title ne null`, want: false},
		{filter: `title gt null`, want: false},
		{filter: `userName eq null`, want: false},
		{filter: `userName ne null`, want: true},
		{filter: `emails eq null`, want: false},
		{filter: `emails ne null`, want: true},

		{filter: `title pr`, want: false},
		{filter: `empty pr`, want: false},
		{filter: `userName pr`, want: true},
		{filter: `active pr`, want: true},
		{filter: `name pr`, want: true},
		{filter: `emails pr`, want: true},
		{filter: `emails.display pr`, want: false},

		{filter: `tags eq "red"`, want: true},
		{filter: `tags eq "green"`, want: false},
		{filter: `tags[value eq "red"]`, want: true},
		{filter: `tags[value eq "green"]`, want: false},
		{filter: `emails.value ew "home.example"`, want: true},
		{filter: `emails[type eq "work" and value ew "home.example"]`, want: false},
		{filter: `emails.type eq "work" and emails.value ew "home.example"`, want: true},
		{filter: `emails[type eq "home"].primary eq true`, want: true},
		{filter: `emails[not (type eq "work")]`, want: true},
		{filter: `emails[primary ne true]`, want: true},
		{filter: `ims[type eq "work"]`, want: false},
		{filter: `ims[type ne "work"]`, want: false},
		{filter: `ims.type ne "work"`, want: true},
		{expr: Compare{Attr: Attr{Name: "none"}, Op: NotEqual, Value: "x"}, want: true},

		{filter: `active eq true and age eq 42`, want: true},
		{filter: `active eq true and age eq 1`, want: false},
		{filter: `active eq false or age eq 42`, want: true},
		{filter: `active eq false or age eq 1`, want: false},
		{filter: `not (active eq false)`, want: true},
		{filter: `not (title eq "x")`, want: true},
		{filter: `active eq false and age eq 1 or userName pr`, want: true},
	} {
		e := tc.expr
		if e == nil {
			var err error
			if e, err = Parse(tc.filter); err != nil {
				t.Errorf("%s: %v", tc.filter, err)
				continue
			}
		}
		if got := Matcher(e)(resource); got != tc.want {
			t.Errorf("%s: got %v, want %v", e, got, tc.want)
		}
	}
	if !Matcher(nil)(resource) {
		t.Error("a nil filter, which is none, did not match")
	}
}

func TestString(t *testing.T) {
	value := func(v any) Compare { return Compare{Attr: Attr{Name: "a"}, Op: Equal, Value: v} }
	for _, tc := range []struct {
		expr Expr
		want string
	}{
		{value(int64(-7)), `a eq -7`},
		{value(1.5), `a eq 1.5`},
		{value(time.Date(2011, 5, 13, 4, 42, 34, 0, time.UTC)), `a eq "2011-05-13T04:42:34Z"`},
		{value(`"\`), `a eq "\"\\"`},
		{value(7), `a eq "7"`},
		{And{Or{value(true), value(false)}, And{value(nil), Not{value("x")}}}, `(a eq true or a eq false) and (a eq null and not (a eq "x"))`},
		{Or{Or{value(true), value(false)}, And{value(true), value(false)}}, `(a eq true or a eq false) or a eq true and a eq false`},
	} {
		if got := tc.expr.String(); got != tc.want {
			t.Errorf("got %s, want %s", got, tc.want)
		}
	}
}
