package filter

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func eq(name string, value any) Compare {
	return Compare{Attr: Attr{Name: name}, Op: Equal, Value: value}
}

func TestParse(t *testing.T) {
	const urn = "urn:ietf:params:scim:schemas:core:2.0:User"
	a, b, c := eq("a", json.Number("1")), eq("b", json.Number("2")), eq("c", json.Number("3"))
	work := eq("type", "work")
	atExample := Compare{Attr: Attr{Name: "value"}, Op: Contains, Value: "@example.com"}

	for _, tc := range []struct {
		in   string
		want Expr
	}{
		// The examples of RFC 7644 §3.4.2.2.
		{`userName eq "bjensen"`, eq("userName", "bjensen")},
		{`name.familyName co "O'Malley"`, Compare{Attr: Attr{Name: "name", Sub: "familyName"}, Op: Contains, Value: "O'Malley"}},
		{`userName sw "J"`, Compare{Attr: Attr{Name: "userName"}, Op: StartsWith, Value: "J"}},
		{urn + `:userName sw "J"`, Compare{Attr: Attr{Schema: urn, Name: "userName"}, Op: StartsWith, Value: "J"}},
		{`title pr`, Present{Attr{Name: "title"}}},
		{`meta.lastModified gt "2011-05-13T04:42:34Z"`, Compare{Attr: Attr{Name: "meta", Sub: "lastModified"}, Op: Greater, Value: "2011-05-13T04:42:34Z"}},
		{`title pr and userType eq "Employee"`, And{Present{Attr{Name: "title"}}, eq("userType", "Employee")}},
		{`title pr or userType eq "Intern"`, Or{Present{Attr{Name: "title"}}, eq("userType", "Intern")}},
		{`schemas eq "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"`, eq("schemas", "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User")},
		{`userType eq "Employee" and (emails co "example.com" or emails.value co "example.org")`, And{
			eq("userType", "Employee"),
			Or{
				Compare{Attr: Attr{Name: "emails"}, Op: Contains, Value: "example.com"},
				Compare{Attr: Attr{Name: "emails", Sub: "value"}, Op: Contains, Value: "example.org"},
			},
		}},
		{`userType ne "Employee" and not (emails co "example.com")`, And{
			Compare{Attr: Attr{Name: "userType"}, Op: NotEqual, Value: "Employee"},
			Not{Compare{Attr: Attr{Name: "emails"}, Op: Contains, Value: "example.com"}},
		}},
		{`emails[type eq "work" and value co "@example.com"]`, ValuePath{Attr{Name: "emails"}, And{work, atExample}}},
		{`emails[type eq "work" and value co "@example.com"] or ims[type eq "xmpp"]`, Or{
			ValuePath{Attr{Name: "emails"}, And{work, atExample}},
			ValuePath{Attr{Name: "ims"}, eq("type", "xmpp")},
		}},

		{`a eq 1 or b eq 2 and c eq 3`, Or{a, And{b, c}}},
		{`a eq 1 and b eq 2 or c eq 3`, Or{And{a, b}, c}},
		{`(a eq 1 or b eq 2) and c eq 3`, And{Or{a, b}, c}},
		{`a eq 1 and b eq 2 and c eq 3`, And{a, b, c}},
		{`not (a eq 1) and b eq 2`, And{Not{a}, b}},
		{`((a eq 1))`, a},
		{`A EQ 1 AND NOT(B Eq 2)`, And{eq("A", json.Number("1")), Not{eq("B", json.Number("2"))}}},
		{" a\teq  1 ", a},
		{`a eq"1"and b pr`, And{eq("a", "1"), Present{Attr{Name: "b"}}}},
		{`not pr`, Present{Attr{Name: "not"}}},
		{`or eq 1 or and eq 2`, Or{eq("or", json.Number("1")), eq("and", json.Number("2"))}},

		{`a eq true`, eq("a", true)},
		{`a eq false`, eq("a", false)},
		{`a eq null`, eq("a", nil)},
		{`a eq -1.5e3`, eq("a", json.Number("-1.5e3"))},
		{`a eq "\"\\\u00e9\n"`, eq("a", "\"\\é\n")},
		{`a eq "] ) and"`, eq("a", "] ) and")},
		{`$ref eq "x"`, eq("$ref", "x")},

		// What providers send besides.
		{`emails[type eq "work"].value eq "x"`, ValuePath{Attr{Name: "emails"}, And{work, eq("value", "x")}}},
		{`emails[type eq "work" and primary eq true].value eq "x"`, ValuePath{Attr{Name: "emails"}, And{work, eq("primary", true), eq("value", "x")}}},
		{`emails[type eq "work"].value pr`, ValuePath{Attr{Name: "emails"}, And{work, Present{Attr{Name: "value"}}}}},
		{`(externalId eq jyoung) and active eq True`, And{eq("externalId", "jyoung"), eq("active", "True")}},
		{`t gt 2015-10-10T14:38:21.8617979-07:00`, Compare{Attr: Attr{Name: "t"}, Op: Greater, Value: "2015-10-10T14:38:21.8617979-07:00"}},
		{`a eq 01`, eq("a", "01")},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := Parse(tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %#v, want %#v", got, tc.want)
			}
			again, err := Parse(got.String())
			if err != nil || !reflect.DeepEqual(again, got) {
				t.Errorf("%s was parsed to %#v, %v", got, again, err)
			}
		})
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct {
		in     string
		offset int
		want   string
	}{
		{``, 0, "expected an attribute, found the end"},
		{`userName`, 8, "expected an operator, found the end"},
		{`userName eq`, 11, "expected a value, found the end"},
		{`userName eq "x`, 12, "malformed string"},
		{`userName eq "\x"`, 12, "malformed string"},
		{`userName eq 'x'`, 12, "strings are written in double quotes"},
		{`userName eq "x" extra`, 16, `expected the end, found "extra"`},
		{`userName eq "x" and`, 19, "expected an attribute, found the end"},
		{`userName is "x"`, 9, `the operator "is" is not supported`},
		{`userName "x"`, 9, `expected an operator, found "x"`},
		{`userName eq (`, 12, `expected a value, found "("`},
		{`(a pr`, 5, `expected ")", found the end`},
		{`a pr)`, 4, `expected the end, found ")"`},
		{`a[b pr`, 6, `expected "]", found the end`},
		{`a[b pr)`, 6, `expected "]", found ")"`},
		{`a[]`, 2, `expected an attribute, found "]"`},
		{`a[b[c pr]]`, 3, "a value path cannot contain another"},
		{`a.b[c pr]`, 3, "a sub-attribute cannot be filtered"},
		{`a[b pr].1 eq 2`, 7, `"1" is not a sub-attribute's name`},
		{`not a pr`, 4, `the operator "a" is not supported`},
		{`1a pr`, 0, `"1a" is not an attribute's name`},
		{`a..b pr`, 0, `"a..b" is not an attribute's name`},
		{`:a pr`, 0, `":a" is not an attribute's name`},
		{`a: pr`, 0, `"a:" is not an attribute's name`},
		{`$ pr`, 0, `"$" is not an attribute's name`},
		{`a, b pr`, 1, `expected an operator, found ","`},
		{"a eq \"\xff\"", 0, "invalid UTF-8"},
		{strings.Repeat("(", MaxDepth+1), MaxDepth, "nested more than 32 deep"},
		{strings.Repeat("not (", MaxDepth+1), 5*MaxDepth + 4, "nested more than 32 deep"},
		{strings.Repeat("x", MaxLength+1), MaxLength, "longer than 8192 bytes"},
	} {
		t.Run(tc.in[:min(len(tc.in), 30)], func(t *testing.T) {
			_, err := Parse(tc.in)
			e, ok := errors.AsType[*SyntaxError](err)
			if !ok {
				t.Fatalf("got %v, want a SyntaxError", err)
			}
			if e.Offset != tc.offset || e.Message != tc.want {
				t.Errorf("got %v, want %s at offset %d", e, tc.want, tc.offset)
			}
		})
	}
}

func TestParseLimits(t *testing.T) {
	deep := strings.Repeat("(", MaxDepth) + "a pr" + strings.Repeat(")", MaxDepth)
	if _, err := Parse(deep); err != nil {
		t.Errorf("a filter of the greatest depth: %v", err)
	}
	const start = `a eq "`
	long := start + strings.Repeat("x", MaxLength-len(start)-1) + `"`
	if _, err := Parse(long); err != nil {
		t.Errorf("a filter of the greatest length: %v", err)
	}
	// Brackets after one another are not nested in one another.
	if _, err := Parse(strings.Repeat("(a pr) or ", MaxDepth*2) + "a pr"); err != nil {
		t.Errorf("many groups: %v", err)
	}
}

func TestParsePath(t *testing.T) {
	const urn = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	for _, tc := range []struct {
		in   string
		want Path
	}{
		// The examples of RFC 7644 §3.5.2.
		{`members`, Path{Attr: Attr{Name: "members"}}},
		{`name.familyName`, Path{Attr: Attr{Name: "name", Sub: "familyName"}}},
		{`addresses[type eq "work"]`, Path{Attr{Name: "addresses"}, eq("type", "work")}},
		{`members[value eq "2819c223-7f76-453a-919d-413861904646"]`, Path{Attr{Name: "members"}, eq("value", "2819c223-7f76-453a-919d-413861904646")}},
		{`members[value eq "2819c223-7f76-453a-919d-413861904646"].displayName`, Path{Attr{Name: "members", Sub: "displayName"}, eq("value", "2819c223-7f76-453a-919d-413861904646")}},

		{urn + `:department`, Path{Attr: Attr{Schema: urn, Name: "department"}}},
		{urn + `:manager.value`, Path{Attr: Attr{Schema: urn, Name: "manager", Sub: "value"}}},
		{urn + `.manager.value`, Path{Attr: Attr{Schema: urn, Name: "manager", Sub: "value"}}},
		// Only the schemas can tell that User is not an attribute here.
		{urn + `.manager`, Path{Attr: Attr{Schema: "urn:ietf:params:scim:schemas:extension:enterprise:2.0", Name: "User", Sub: "manager"}}},
	} {
		t.Run(tc.in, func(t *testing.T) {
			got, err := ParsePath(tc.in)
			if err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %#v, %v, want %#v", got, err, tc.want)
			}
			if again, err := ParsePath(got.String()); err != nil || !reflect.DeepEqual(again, got) {
				t.Errorf("%s was parsed to %#v, %v", got, again, err)
			}
		})
	}
	for _, in := range []string{``, `a b`, `a,b`, `a[b pr`, `a[b pr]c`, `a[b pr].`, `a[b pr].c.d`, `a.b[c pr]`, `a[b[c pr]]`, `[a pr]`, `"a"`} {
		if got, err := ParsePath(in); err == nil {
			t.Errorf("%q was parsed to %#v", in, got)
		} else if _, ok := errors.AsType[*SyntaxError](err); !ok {
			t.Errorf("%q: %T is not a SyntaxError", in, err)
		}
	}
}

func TestParsePaths(t *testing.T) {
	for in, want := range map[string][]string{
		``:                  nil,
		`a`:                 {`a`},
		`a,b.c`:             {`a`, `b.c`},
		` a , b `:           {`a`, `b`},
		`a,,b,`:             {`a`, `b`},
		`a[b in,c]`:         nil,
		`a[b eq "x,y"].c,d`: {`a[b eq "x,y"].c`, `d`},
	} {
		got, err := ParsePaths(in)
		if (err != nil) != (in == `a[b in,c]`) {
			t.Errorf("%q: %v", in, err)
		}
		var s []string
		for _, p := range got {
			s = append(s, p.String())
		}
		if !reflect.DeepEqual(s, want) {
			t.Errorf("%q was parsed to %q, want %q", in, s, want)
		}
	}
	if _, err := ParsePaths("a b"); err == nil {
		t.Error("paths without a comma between them were accepted")
	}
}

func TestAnyOf(t *testing.T) {
	for in, want := range map[string][]string{
		`value eq "a"`: {"a"},
		`value eq "a" or value eq "b" or value eq "a"`: {"a", "b", "a"},
		`value ne "a"`:                       nil,
		`value eq "a" and value eq "b"`:      nil,
		`value eq "a" or type eq "b"`:        nil,
		`value eq "a" or value eq 1`:         nil,
		`value eq "a" or not (value eq "b")`: nil,
	} {
		e, err := Parse(in)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := AnyOf(e, "value"); !reflect.DeepEqual(got, want) || ok != (want != nil) {
			t.Errorf("%s: got %q, %v, want %q", in, got, ok, want)
		}
	}
}

func FuzzParse(f *testing.F) {
	for _, s := range []string{
		`userName eq "bjensen"`,
		`a.b co "x" and not (c pr or d[e gt 1.5 and f eq null].g ne "\u00e9")`,
		`urn:a:2.0:User:x.y sw True`,
		`a eq 1e999 or b eq "`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if e, err := Parse(s); err == nil {
			// Printing may add brackets and escapes, and so exceed a limit.
			again, err := Parse(e.String())
			if err != nil && len(e.String()) <= MaxLength && !strings.Contains(err.Error(), "deep") {
				t.Fatalf("%q was printed as %q, which fails: %v", s, e, err)
			}
			if err == nil && !reflect.DeepEqual(again, e) {
				t.Fatalf("%q was parsed to %#v, but its text %q to %#v", s, e, e, again)
			}
			Matcher(e)(map[string]any{"a": "x", "b": []any{map[string]any{"c": 1.5}, "y", nil}, "d": map[string]any{"e": true}})
		}
		if p, err := ParsePath(s); err == nil {
			again, err := ParsePath(p.String())
			if err != nil && len(p.String()) <= MaxLength && !strings.Contains(err.Error(), "deep") {
				t.Fatalf("%q was printed as %q, which fails: %v", s, p, err)
			}
			if err == nil && !reflect.DeepEqual(again, p) {
				t.Fatalf("%q was parsed to %#v, but its text %q to %#v", s, p, p, again)
			}
		}
	})
}

func BenchmarkParse(b *testing.B) {
	for b.Loop() {
		if _, err := Parse(`userType eq "Employee" and emails[type eq "work" and value co "@example.com"]`); err != nil {
			b.Fatal(err)
		}
	}
}
