package scim

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/shutthegoatup/scim/filter"
)

// check returns an error if the configuration cannot be served.
func (c *Config) check() error {
	if len(c.ResourceTypes) == 0 {
		return errors.New("no resource types")
	}
	if c.MaxBodySize < 0 || c.MaxResults < 0 || c.MaxPatchOperations < 0 || c.MaxBulkOperations < 0 {
		return errors.New("a limit is negative")
	}
	names := map[string]bool{}
	endpoints := map[string]bool{
		"/bulk": true, "/me": true, "/resourcetypes": true, "/schemas": true,
		"/serviceconfiguration": true, "/serviceproviderconfig": true,
	}
	for i := range c.ResourceTypes {
		t := &c.ResourceTypes[i]
		if err := t.check(); err != nil {
			return fmt.Errorf("resource type %q: %w", t.Name, err)
		}
		if names[strings.ToLower(t.Name)] {
			return fmt.Errorf("resource type %q is there twice", t.Name)
		}
		names[strings.ToLower(t.Name)] = true
		if endpoints[strings.ToLower(t.Endpoint)] {
			return fmt.Errorf("resource type %q: the endpoint %q is taken", t.Name, t.Endpoint)
		}
		endpoints[strings.ToLower(t.Endpoint)] = true
	}
	return nil
}

func (t *ResourceType) check() error {
	if t.Name == "" {
		return errors.New("no name")
	}
	if t.Store == nil {
		return errors.New("no store")
	}
	path, ok := strings.CutPrefix(t.Endpoint, "/")
	if !ok || path == "" || strings.ContainsFunc(path, func(r rune) bool {
		return r > unicode.MaxASCII || !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '-' && r != '_'
	}) {
		return fmt.Errorf("the endpoint %q is not a slash and a name", t.Endpoint)
	}
	schemas := []Schema{t.Schema}
	for _, e := range t.Extensions {
		schemas = append(schemas, e.Schema)
	}
	for i, s := range schemas {
		if slices.ContainsFunc(schemas[:i], func(o Schema) bool { return strings.EqualFold(o.ID, s.ID) }) {
			return fmt.Errorf("the schema %q is there twice", s.ID)
		}
		if err := s.check(); err != nil {
			return fmt.Errorf("schema %q: %w", s.ID, err)
		}
	}
	for _, a := range t.Schema.Attributes {
		if find(commonAttributes, a.Name) != nil {
			return fmt.Errorf("the attribute %q is common to all resources and is not declared", a.Name)
		}
	}
	return nil
}

func (s *Schema) check() error {
	// The colon tells an extension's object from an attribute.
	if !strings.Contains(s.ID, ":") || strings.ContainsAny(s.ID, " \t\r\n\"()[],") {
		return errors.New("the ID is not a URN")
	}
	return checkAttributes(s.Attributes, false)
}

func checkAttributes(attrs []Attribute, sub bool) error {
	for i := range attrs {
		a := &attrs[i]
		if p, err := filter.ParsePath(a.Name); err != nil || p.Attr != (filter.Attr{Name: a.Name}) {
			return fmt.Errorf("%q is not an attribute's name", a.Name)
		}
		if find(attrs[:i], a.Name) != nil {
			return fmt.Errorf("the attribute %q is there twice", a.Name)
		}
		if err := a.check(sub); err != nil {
			return fmt.Errorf("attribute %q: %w", a.Name, err)
		}
	}
	return nil
}

func (a *Attribute) check(sub bool) error {
	switch a.Type {
	case "", String, Boolean, Decimal, Integer, DateTime, Binary, Reference:
		if len(a.SubAttributes) > 0 {
			return errors.New("only a complex attribute has sub-attributes")
		}
	case Complex:
		if sub {
			return errors.New("a sub-attribute cannot be complex")
		}
		if len(a.SubAttributes) == 0 {
			return errors.New("a complex attribute needs sub-attributes")
		}
	default:
		return fmt.Errorf("unknown type %q", a.Type)
	}
	switch a.Mutability {
	case "", ReadWrite, ReadOnly, Immutable, WriteOnly:
	default:
		return fmt.Errorf("unknown mutability %q", a.Mutability)
	}
	switch a.Returned {
	case "", ReturnedDefault, ReturnedAlways, ReturnedNever, ReturnedRequest:
	default:
		return fmt.Errorf("unknown returned %q", a.Returned)
	}
	switch a.Uniqueness {
	case "", UniqueNone, UniqueServer, UniqueGlobal:
	default:
		return fmt.Errorf("unknown uniqueness %q", a.Uniqueness)
	}
	return checkAttributes(a.SubAttributes, true)
}
