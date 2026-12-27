package scim

import (
	"strings"

	"github.com/shutthegoatup/scim/filter"
)

// ResourceType is a type of resource that a handler serves.
type ResourceType struct {
	// Name is the type's name and id, such as "User". It is meta.resourceType of each resource.
	Name        string
	Description string
	// Endpoint is the path of the resources below the handler's, such as "/Users". It is a
	// slash and then letters, digits, hyphens and underscores.
	Endpoint string
	// Schema describes the resources' own attributes. The common ones (id, externalId, meta
	// and schemas) are not listed.
	Schema     Schema
	Extensions []Extension
	Store      Store
}

// resourceType has the methods by which the handler works with a ResourceType, which is itself
// only configuration.
type resourceType ResourceType

// Extension adds a schema's attributes to a resource type. A resource holds them in an
// object under the schema's URN.
type Extension struct {
	Schema Schema
	// Required says that every resource must have the extension.
	Required bool
}

// target is what an attribute's name refers to in a resource type.
type target struct {
	// urn is the URN of the extension that attr belongs to, "" for the type's own schema.
	urn string
	// attr is nil when the name is a schema's URN, for all of the schema's attributes.
	attr *Attribute
	sub  *Attribute
	// all are the attributes of the schema when attr is nil.
	all []Attribute
}

// name returns the target's name as the schemas spell it.
func (t target) name() filter.Attr {
	a := filter.Attr{Schema: t.urn, Name: t.attr.Name}
	if t.sub != nil {
		a.Sub = t.sub.Name
	}
	return a
}

// leaf returns the attribute or sub-attribute that the target is.
func (t target) leaf() *Attribute {
	if t.sub != nil {
		return t.sub
	}
	return t.attr
}

// readOnly reports whether clients cannot change the target.
func (t target) readOnly() bool {
	return t.attr.Mutability == ReadOnly || t.sub != nil && t.sub.Mutability == ReadOnly
}

// searchable reports whether a store can filter and sort by the target. It does not have
// what the handler adds: each $ref and parts of meta.
func (t target) searchable() bool {
	if t.attr.hidden() || t.sub != nil && (t.sub.hidden() || t.sub.Name == "$ref" && t.sub.Mutability == ReadOnly) {
		return false
	}
	return t.sub == nil || t.urn != "" || t.attr.Name != "meta" || t.sub.Name != "resourceType" && t.sub.Name != "location"
}

// schema returns the target for a schema's URN.
func (t *resourceType) schema(urn string) (target, bool) {
	if strings.EqualFold(urn, t.Schema.ID) {
		return target{all: t.Schema.Attributes}, true
	}
	for i := range t.Extensions {
		if s := &t.Extensions[i].Schema; strings.EqualFold(urn, s.ID) {
			return target{urn: s.ID, all: s.Attributes}, true
		}
	}
	return target{}, false
}

// resolve finds what a name refers to. The URN may be followed by a dot, as Entra once
// wrote it, which the filter package cannot tell from a sub-attribute's.
func (t *resourceType) resolve(a filter.Attr) (target, bool) {
	if s, ok := t.schema(a.String()); ok {
		return s, true
	}
	if s, ok := t.schema(a.Schema + ":" + a.Name); ok {
		return s.lookup(a.Sub, "")
	}
	if a.Schema == "" {
		if found, ok := (target{all: t.Schema.Attributes}).lookup(a.Name, a.Sub); ok {
			return found, true
		}
		// The RFC wants the URN before an extension's attribute, but Microsoft's guide has a
		// PATCH of the path "manager".
		for i := range t.Extensions {
			s := &t.Extensions[i].Schema
			if attr := find(s.Attributes, a.Name); attr != nil {
				return target{urn: s.ID, all: s.Attributes}.lookup(a.Name, a.Sub)
			}
		}
		return target{}, false
	}
	if s, ok := t.schema(a.Schema); ok {
		return s.lookup(a.Name, a.Sub)
	}
	return target{}, false
}

func (t target) lookup(name, sub string) (target, bool) {
	t.attr = find(t.all, name)
	if t.attr == nil && t.urn == "" {
		t.attr = find(commonAttributes, name)
	}
	if t.attr == nil {
		return target{}, false
	}
	if sub != "" {
		t.sub = t.attr.sub(sub)
	}
	return t, sub == "" || t.sub != nil
}
