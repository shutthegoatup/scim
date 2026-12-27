// Package resources has the resources that RFC 7643 defines: the User with its enterprise
// extension, and the Group. Each is there as a schema, for package scim to serve, and as a
// struct, for the host's code.
//
// [Users] and [Groups] return the resource types to give to scim.NewHandler. A host may change
// them first, or describe types of its own with package scim alone.
package resources
