package resources

import (
	"time"

	"github.com/shutthegoatup/scim"
)

// UserSchemaID and the others are the URNs of the schemas in RFC 7643 §8.7.1.
const (
	UserSchemaID           = "urn:ietf:params:scim:schemas:core:2.0:User"
	EnterpriseUserSchemaID = "urn:ietf:params:scim:schemas:extension:enterprise:2.0:User"
	GroupSchemaID          = "urn:ietf:params:scim:schemas:core:2.0:Group"
)

// Users returns the RFC's User with its enterprise extension, at /Users. Each call returns
// one that shares nothing with the others, so the host may change it.
func Users(store scim.Store) scim.ResourceType {
	return scim.ResourceType{
		Name:        "User",
		Description: "User Account",
		Endpoint:    "/Users",
		Schema:      UserSchema(),
		Extensions:  []scim.Extension{{Schema: EnterpriseUserSchema()}},
		Store:       store,
	}
}

// UserSchema returns the schema of RFC 7643 §4.1.
func UserSchema() scim.Schema {
	return scim.Schema{ID: UserSchemaID, Name: "User", Description: "User Account", Attributes: []scim.Attribute{
		{Name: "userName", Required: true, Uniqueness: scim.UniqueServer, Description: "The name the user is known by to the service, unique among its users. Often an email address."},
		{Name: "name", Type: scim.Complex, Description: "The parts of the user's name.", SubAttributes: []scim.Attribute{
			{Name: "formatted", Description: "The full name, as it is displayed."},
			{Name: "familyName", Description: "The family name, or last name in most Western languages."},
			{Name: "givenName", Description: "The given name, or first name in most Western languages."},
			{Name: "middleName", Description: "The middle names."},
			{Name: "honorificPrefix", Description: "The titles before the name, such as 'Ms.'."},
			{Name: "honorificSuffix", Description: "The suffixes after the name, such as 'III'."},
		}},
		{Name: "displayName", Description: "The user's name for display."},
		{Name: "nickName", Description: "What the user is called in daily life."},
		{Name: "profileUrl", Type: scim.Reference, ReferenceTypes: []string{"external"}, Description: "The URL of the user's profile page."},
		{Name: "title", Description: "The user's job title."},
		{Name: "userType", Description: "How the user relates to the organization, such as 'Employee' or 'Contractor'."},
		{Name: "preferredLanguage", Description: "The language the user prefers, as in an Accept-Language header."},
		{Name: "locale", Description: "The locale for formatting dates, numbers and currency, such as 'en-US'."},
		{Name: "timezone", Description: "The user's IANA time zone, such as 'America/Los_Angeles'."},
		{Name: "active", Type: scim.Boolean, Description: "Whether the user may use the service."},
		{Name: "password", Mutability: scim.WriteOnly, Returned: scim.ReturnedNever, Description: "A password to set. It is never returned."},
		plural("emails", "Email addresses.", scim.Attribute{}, "work", "home", "other"),
		plural("phoneNumbers", "Phone numbers.", scim.Attribute{}, "work", "home", "mobile", "fax", "pager", "other"),
		plural("ims", "Instant messaging addresses.", scim.Attribute{}, "aim", "gtalk", "icq", "xmpp", "msn", "skype", "qq", "yahoo"),
		plural("photos", "URLs of photos.", scim.Attribute{Type: scim.Reference, ReferenceTypes: []string{"external"}}, "photo", "thumbnail"),
		{Name: "addresses", Type: scim.Complex, MultiValued: true, Description: "Postal addresses.", SubAttributes: []scim.Attribute{
			{Name: "formatted", Description: "The full address, as on a label."},
			{Name: "streetAddress", Description: "The street, house number and the like."},
			{Name: "locality", Description: "The city."},
			{Name: "region", Description: "The state or region."},
			{Name: "postalCode", Description: "The postal code."},
			{Name: "country", Description: "The country."},
			{Name: "type", CanonicalValues: []string{"work", "home", "other"}, Description: "What the address is for."},
			{Name: "primary", Type: scim.Boolean, Description: "Whether this is the preferred one. At most one is."},
		}},
		{Name: "groups", Type: scim.Complex, MultiValued: true, Mutability: scim.ReadOnly, Description: "The groups the user is in. They are changed through the groups.", SubAttributes: []scim.Attribute{
			{Name: "value", CaseExact: true, Mutability: scim.ReadOnly, Description: "The group's id."},
			{Name: "$ref", Type: scim.Reference, ReferenceTypes: []string{"Group"}, Mutability: scim.ReadOnly, Description: "The group's URL."},
			{Name: "display", Mutability: scim.ReadOnly, Description: "The group's name."},
			{Name: "type", CanonicalValues: []string{"direct", "indirect"}, Mutability: scim.ReadOnly, Description: "Whether the user is in the group itself or in one within it."},
		}},
		plural("entitlements", "Things the user has a right to.", scim.Attribute{}),
		plural("roles", "The user's roles.", scim.Attribute{}),
		plural("x509Certificates", "The user's certificates.", scim.Attribute{Type: scim.Binary}),
	}}
}

// plural returns a multi-valued attribute with the sub-attributes most of them have.
func plural(name, description string, value scim.Attribute, types ...string) scim.Attribute {
	value.Name, value.Description = "value", "The value itself."
	return scim.Attribute{Name: name, Type: scim.Complex, MultiValued: true, Description: description, SubAttributes: []scim.Attribute{
		value,
		{Name: "display", Description: "The value for display."},
		{Name: "type", CanonicalValues: types, Description: "What the value is for."},
		{Name: "primary", Type: scim.Boolean, Description: "Whether this is the preferred one. At most one is."},
	}}
}

// EnterpriseUserSchema returns the schema of the extension in RFC 7643 §4.3.
func EnterpriseUserSchema() scim.Schema {
	return scim.Schema{ID: EnterpriseUserSchemaID, Name: "EnterpriseUser", Description: "Enterprise User", Attributes: []scim.Attribute{
		{Name: "employeeNumber", Description: "The number or code the organization gave the person."},
		{Name: "costCenter", Description: "The name of a cost center."},
		{Name: "organization", Description: "The name of an organization."},
		{Name: "division", Description: "The name of a division."},
		{Name: "department", Description: "The name of a department."},
		{Name: "manager", Type: scim.Complex, Description: "The user's manager.", SubAttributes: []scim.Attribute{
			{Name: "value", CaseExact: true, Description: "The id of the manager's User."},
			{Name: "$ref", Type: scim.Reference, ReferenceTypes: []string{"User"}, Mutability: scim.ReadOnly, Description: "The URL of the manager's User."},
			{Name: "displayName", Mutability: scim.ReadOnly, Description: "The manager's displayName."},
		}},
	}}
}

// Meta is the metadata of a resource. The handler fills in ResourceType and Location.
type Meta struct {
	ResourceType string    `json:"resourceType,omitempty"`
	Created      time.Time `json:"created,omitzero"`
	LastModified time.Time `json:"lastModified,omitzero"`
	Location     string    `json:"location,omitempty"`
	// Version identifies this state of the resource, for ETag headers. A value that is not
	// an entity tag, such as "42", is made into a weak one, W/"42". Otherwise it must not
	// have double quotes in it.
	Version string `json:"version,omitempty"`
}

// User is a user as [UserSchema] describes it, with the enterprise extension. To add an
// extension, embed User in a struct with a field for the extension, whose JSON name is the
// extension's URN.
type User struct {
	ID                string `json:"id,omitempty"`
	ExternalID        string `json:"externalId,omitempty"`
	Meta              Meta   `json:"meta,omitzero"`
	UserName          string `json:"userName,omitempty"`
	Name              Name   `json:"name,omitzero"`
	DisplayName       string `json:"displayName,omitempty"`
	NickName          string `json:"nickName,omitempty"`
	ProfileURL        string `json:"profileUrl,omitempty"`
	Title             string `json:"title,omitempty"`
	UserType          string `json:"userType,omitempty"`
	PreferredLanguage string `json:"preferredLanguage,omitempty"`
	Locale            string `json:"locale,omitempty"`
	Timezone          string `json:"timezone,omitempty"`
	// Active is nil if the client did not say. Most hosts take that for true in a new user.
	// Never take it for true in an update, which could let someone back in: there it is nil
	// only if the store returned a user without it.
	Active           *bool      `json:"active,omitempty"`
	Password         string     `json:"password,omitempty"`
	Emails           []Value    `json:"emails,omitempty"`
	PhoneNumbers     []Value    `json:"phoneNumbers,omitempty"`
	IMs              []Value    `json:"ims,omitempty"`
	Photos           []Value    `json:"photos,omitempty"`
	Addresses        []Address  `json:"addresses,omitempty"`
	Groups           []GroupRef `json:"groups,omitempty"`
	Entitlements     []Value    `json:"entitlements,omitempty"`
	Roles            []Value    `json:"roles,omitempty"`
	X509Certificates []Value    `json:"x509Certificates,omitempty"`

	Enterprise EnterpriseUser `json:"urn:ietf:params:scim:schemas:extension:enterprise:2.0:User,omitzero"`
}

// Name is the parts of a [User]'s name.
type Name struct {
	Formatted       string `json:"formatted,omitempty"`
	FamilyName      string `json:"familyName,omitempty"`
	GivenName       string `json:"givenName,omitempty"`
	MiddleName      string `json:"middleName,omitempty"`
	HonorificPrefix string `json:"honorificPrefix,omitempty"`
	HonorificSuffix string `json:"honorificSuffix,omitempty"`
}

// Value is one of a multi-valued attribute's values, such as an email address.
type Value struct {
	Value   string `json:"value,omitempty"`
	Display string `json:"display,omitempty"`
	Type    string `json:"type,omitempty"`
	// Primary is nil if the client did not say, which means the same as false.
	Primary *bool `json:"primary,omitempty"`
}

// Address is a postal address of a [User].
type Address struct {
	Formatted     string `json:"formatted,omitempty"`
	StreetAddress string `json:"streetAddress,omitempty"`
	Locality      string `json:"locality,omitempty"`
	Region        string `json:"region,omitempty"`
	PostalCode    string `json:"postalCode,omitempty"`
	Country       string `json:"country,omitempty"`
	Type          string `json:"type,omitempty"`
	Primary       *bool  `json:"primary,omitempty"`
}

// GroupRef is a group that a [User] is in. The handler fills in Ref.
type GroupRef struct {
	Value   string `json:"value,omitempty"`
	Ref     string `json:"$ref,omitempty"`
	Display string `json:"display,omitempty"`
	Type    string `json:"type,omitempty"`
}

// EnterpriseUser is the enterprise extension of a [User].
type EnterpriseUser struct {
	EmployeeNumber string  `json:"employeeNumber,omitempty"`
	CostCenter     string  `json:"costCenter,omitempty"`
	Organization   string  `json:"organization,omitempty"`
	Division       string  `json:"division,omitempty"`
	Department     string  `json:"department,omitempty"`
	Manager        Manager `json:"manager,omitzero"`
}

// Manager is the manager of an [EnterpriseUser]. Value is the id of the manager's User. The
// handler fills in Ref.
type Manager struct {
	Value       string `json:"value,omitempty"`
	Ref         string `json:"$ref,omitempty"`
	DisplayName string `json:"displayName,omitempty"`
}
