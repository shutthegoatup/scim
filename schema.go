package scim

import (
	"cmp"
	"encoding/json/v2"
	"slices"
	"strings"
)

// Schema describes a set of attributes: a resource type's own, or an extension's. See RFC
// 7643 §7.
type Schema struct {
	// ID is the schema's URN.
	ID          string      `json:"id"`
	Name        string      `json:"name,omitempty"`
	Description string      `json:"description,omitempty"`
	Attributes  []Attribute `json:"attributes"`
}

// Attribute describes an attribute or a sub-attribute. The zero values of its fields are the
// RFC's defaults: an optional, singular string that clients may read and write, compared
// without regard to letter case.
type Attribute struct {
	Name string
	// Type is String if empty.
	Type        DataType
	MultiValued bool
	Description string
	Required    bool
	// CanonicalValues suggests values to clients. Others are accepted too.
	CanonicalValues []string
	CaseExact       bool
	// Mutability is ReadWrite if empty.
	Mutability Mutability
	// Returned is ReturnedDefault if empty.
	Returned Returned
	// Uniqueness is UniqueNone if empty. It tells clients what the store enforces.
	Uniqueness Uniqueness
	// ReferenceTypes says what a Reference refers to: names of resource types, "external"
	// or "uri". The handler fills in a ReadOnly sub-attribute called $ref that refers to
	// resources it serves, by the "value" next to it, and by its "type" if they may be of
	// several types.
	ReferenceTypes []string
	// SubAttributes are the attributes of a Complex attribute. They cannot be complex.
	SubAttributes []Attribute
}

// DataType is the type of an attribute's values.
type DataType string

// The data types.
const (
	String  DataType = "string"
	Boolean DataType = "boolean"
	Decimal DataType = "decimal"
	Integer DataType = "integer"
	// DateTime is a string in the format of RFC 3339.
	DateTime DataType = "dateTime"
	// Binary is a base64 string.
	Binary DataType = "binary"
	// Reference is a string holding a URI.
	Reference DataType = "reference"
	Complex   DataType = "complex"
)

// Mutability says how clients may change an attribute.
type Mutability string

// The kinds of mutability.
const (
	ReadWrite Mutability = "readWrite"
	// ReadOnly attributes are the host's to set. In a request's resource they are ignored.
	// ReadOnly sub-attributes of a value describe its "value": the handler drops them when a
	// client changes that.
	ReadOnly Mutability = "readOnly"
	// Immutable attributes can be set once.
	Immutable Mutability = "immutable"
	// WriteOnly attributes are never returned, and cannot be used in filters.
	WriteOnly Mutability = "writeOnly"
)

// Returned says when an attribute is in a response.
type Returned string

// When an attribute is returned.
const (
	// ReturnedDefault attributes are returned unless the client asks otherwise.
	ReturnedDefault Returned = "default"
	ReturnedAlways  Returned = "always"
	// ReturnedNever attributes cannot be used in filters either.
	ReturnedNever Returned = "never"
	// ReturnedRequest attributes are returned only to clients that ask for them by name.
	ReturnedRequest Returned = "request"
)

// Uniqueness says among which resources an attribute's value is unique.
type Uniqueness string

// The kinds of uniqueness.
const (
	UniqueNone   Uniqueness = "none"
	UniqueServer Uniqueness = "server"
	UniqueGlobal Uniqueness = "global"
)

// MarshalJSON gives the attribute as the /Schemas endpoint does, with the characteristics
// left empty spelled out.
func (a Attribute) MarshalJSON() ([]byte, error) {
	out := struct {
		Name            string      `json:"name"`
		Type            DataType    `json:"type"`
		MultiValued     bool        `json:"multiValued"`
		Description     string      `json:"description,omitempty"`
		Required        bool        `json:"required"`
		CanonicalValues []string    `json:"canonicalValues,omitempty"`
		CaseExact       *bool       `json:"caseExact,omitempty"`
		Mutability      Mutability  `json:"mutability"`
		Returned        Returned    `json:"returned"`
		Uniqueness      Uniqueness  `json:"uniqueness,omitempty"`
		ReferenceTypes  []string    `json:"referenceTypes,omitempty"`
		SubAttributes   []Attribute `json:"subAttributes,omitempty"`
	}{
		Name:            a.Name,
		Type:            a.kind(),
		MultiValued:     a.MultiValued,
		Description:     a.Description,
		Required:        a.Required,
		CanonicalValues: a.CanonicalValues,
		Mutability:      cmp.Or(a.Mutability, ReadWrite),
		Returned:        cmp.Or(a.Returned, ReturnedDefault),
		ReferenceTypes:  a.ReferenceTypes,
		SubAttributes:   a.SubAttributes,
	}
	// A complex attribute has neither: RFC 7643 §2.3.8.
	if a.kind() != Complex {
		out.CaseExact = new(a.caseExact())
		out.Uniqueness = cmp.Or(a.Uniqueness, UniqueNone)
	}
	return json.Marshal(out)
}

func (a *Attribute) kind() DataType { return cmp.Or(a.Type, String) }

// caseExact is always true of references and binaries: RFC 7643 §2.3.6 and §2.3.7.
func (a *Attribute) caseExact() bool {
	return a.CaseExact || a.Type == Reference || a.Type == Binary
}

// hidden reports whether clients can never see the attribute's value.
func (a *Attribute) hidden() bool {
	return a.Mutability == WriteOnly || a.Returned == ReturnedNever
}

func find(attrs []Attribute, name string) *Attribute {
	i := slices.IndexFunc(attrs, func(a Attribute) bool { return strings.EqualFold(a.Name, name) })
	if i < 0 {
		return nil
	}
	return &attrs[i]
}

// sub returns the named sub-attribute, or nil. Entra calls a member's display displayName,
// as the RFC once does.
func (a *Attribute) sub(name string) *Attribute {
	if s := find(a.SubAttributes, name); s != nil {
		return s
	}
	if strings.EqualFold(name, "displayName") {
		return find(a.SubAttributes, "display")
	}
	return nil
}

// commonAttributes are those of every resource, which no schema lists: RFC 7643 §3.1.
var commonAttributes = []Attribute{
	{Name: "schemas", Type: Reference, MultiValued: true, Mutability: ReadOnly, Returned: ReturnedAlways},
	{Name: "id", CaseExact: true, Mutability: ReadOnly, Returned: ReturnedAlways, Uniqueness: UniqueServer},
	{Name: "externalId", CaseExact: true},
	{Name: "meta", Type: Complex, Mutability: ReadOnly, SubAttributes: []Attribute{
		{Name: "resourceType", CaseExact: true, Mutability: ReadOnly},
		{Name: "created", Type: DateTime, Mutability: ReadOnly},
		{Name: "lastModified", Type: DateTime, Mutability: ReadOnly},
		{Name: "location", Type: Reference, Mutability: ReadOnly},
		{Name: "version", CaseExact: true, Mutability: ReadOnly},
	}},
}
