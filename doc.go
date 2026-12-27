// Package scim serves SCIM 2.0 (RFC 7643 and RFC 7644), the protocol through which identity
// providers such as Microsoft Entra ID, Okta and OneLogin create, update and remove an
// application's users and groups.
//
// [NewHandler] returns an [http.Handler] for the resource types it is given, each with a
// [Store] that the host implements over its own database. Package
// [github.com/shutthegoatup/scim/resources] has the RFC's User, with its enterprise extension,
// and Group; a host may change them, or describe types of its own.
//
//	h, err := scim.NewHandler(scim.Config{
//		ResourceTypes: []scim.ResourceType{resources.Users(users), resources.Groups(groups)},
//	})
//
// The handler parses and checks requests, applies PATCH operations, and shapes responses, so
// a store sees only resources and filters that fit the schemas. The [Store] methods run in
// the request's context.
//
// # What the host does
//
// The handler does not authenticate: put middleware that does in front of it. One handler
// can serve many tenants, whose middleware puts the tenant in the request's context for the
// store to read. Set [Config].BaseURL if the handler is behind a proxy or its URL depends on
// the tenant.
//
// Describe only what the store keeps. The schemas are what clients discover, and what the
// store does not keep is lost without an error, so remove those attributes from
// [ResourceType].Schema.
//
// # Leniency
//
// Providers depart from the RFCs, and the handler accepts the departures they are known for.
// The README lists them, and where this package differs from the RFCs on purpose.
package scim
