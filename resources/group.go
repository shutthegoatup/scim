package resources

import "github.com/shutthegoatup/scim"

// Groups returns the RFC's Group, at /Groups. Each call returns one that shares nothing with
// the others, so the host may change it.
func Groups(store scim.Store) scim.ResourceType {
	return scim.ResourceType{
		Name:        "Group",
		Description: "Group",
		Endpoint:    "/Groups",
		Schema:      GroupSchema(),
		Store:       store,
	}
}

// GroupSchema returns the schema of RFC 7643 §4.2, with the display of members that the RFC
// uses but does not define. A member must have a value, the id of the User or Group.
func GroupSchema() scim.Schema {
	return scim.Schema{ID: GroupSchemaID, Name: "Group", Description: "Group", Attributes: []scim.Attribute{
		{Name: "displayName", Required: true, Description: "The group's name."},
		{Name: "members", Type: scim.Complex, MultiValued: true, Description: "The group's members.", SubAttributes: []scim.Attribute{
			{Name: "value", Required: true, CaseExact: true, Mutability: scim.Immutable, Description: "The member's id."},
			{Name: "$ref", Type: scim.Reference, ReferenceTypes: []string{"User", "Group"}, Mutability: scim.ReadOnly, Description: "The member's URL."},
			{Name: "type", CanonicalValues: []string{"User", "Group"}, Mutability: scim.Immutable, Description: "The member's type of resource."},
			{Name: "display", Description: "The member's name."},
		}},
	}}
}

// Group is a group as [GroupSchema] describes it.
type Group struct {
	ID          string `json:"id,omitempty"`
	ExternalID  string `json:"externalId,omitempty"`
	Meta        Meta   `json:"meta,omitzero"`
	DisplayName string `json:"displayName,omitempty"`
	// Members is left out of a response if nil, and an empty list if empty.
	Members []Member `json:"members,omitzero"`
}

// Member is a member of a [Group]. Value is the id of the User or Group that Type says it is.
// The handler fills in Ref, which takes a Type if it serves both.
type Member struct {
	Value   string `json:"value,omitempty"`
	Ref     string `json:"$ref,omitempty"`
	Type    string `json:"type,omitempty"`
	Display string `json:"display,omitempty"`
}
