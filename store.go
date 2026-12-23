package scim

import (
	"context"

	"github.com/shutthegoatup/scim/filter"
)

// Store keeps the resources of one type. The handler calls it from many goroutines at once.
//
// Methods return a [*Error] to choose the response, such as [NotFound] for an id that does
// not exist and [NotUnique] for a value that is taken. Resources they return hold the id and
// everything else the store keeps, and meta with whichever of created, lastModified and
// version it has. They may leave out attributes that the [Selection] does not include, such as
// a group's members, but never "id" and "meta".
//
// The handler adds "schemas", the rest of meta, and the $ref of members, groups and managers
// to what it answers. A store need not return them, and is not given them. The handler does
// not modify the resources that a store returns.
//
// Test a store through the handler, as clients use it: scimtest.Run does.
type Store interface {
	// Create stores a new resource and returns it as stored. The resource it is given has no
	// id: the store assigns one, which must never be used for another resource.
	Create(ctx context.Context, r Resource, sel Selection) (Resource, error)

	// Get returns a resource.
	Get(ctx context.Context, id string, sel Selection) (Resource, error)

	// List returns a page of the resources that match a query.
	List(ctx context.Context, q Query) (Page, error)

	// Update changes a resource to what change.Apply makes of it and returns it as stored. In
	// one transaction, or under a lock, it loads the whole current resource, calls Apply and
	// saves the result. If Apply fails, Update changes nothing and returns Apply's error.
	Update(ctx context.Context, id string, change Change) (Resource, error)

	// Delete removes a resource. If match.Check refuses the current resource's version, it
	// changes nothing and returns that error. A store without versions passes "".
	Delete(ctx context.Context, id string, match IfMatch) error
}

// Change is what [Store].Update is to do to a resource.
type Change struct {
	// Apply returns what current, the whole resource, becomes. The result replaces it: an
	// attribute missing from it no longer has a value. The exception is a WriteOnly attribute
	// such as password, which is there only if the client set it. A result that is
	// [Resource.Equal] to current need not be saved, and should not change meta.lastModified.
	//
	// Apply does not modify current, and may be called again if the transaction must be
	// retried. It does the work of the request, which can take about a second for a large
	// resource and many operations, while the transaction is open.
	Apply func(current Resource) (Resource, error)
	// Replace is true if the client sent the whole resource, with a PUT, and false if it sent
	// changes to it, with a PATCH. The result of Apply is complete either way.
	Replace bool
	// Selection is for what Update returns. Apply needs all of the current resource.
	Selection Selection
}

// Patcher is implemented by a [Store] that can apply PATCH operations itself, for resources
// such as groups with too many members to load for each change.
type Patcher interface {
	Store

	// Patch applies all of the operations, of which there is at least one, in order, or
	// changes nothing and returns an error. It checks match as Delete does. It returns the
	// resource as stored, or nil if that would cost too much: the client is then answered 204
	// No Content, or, if it asked for certain attributes and Get succeeds, with what Get
	// returns. The answer to a bulk request then has no version for the operation.
	//
	// The handler limits the work that it does itself, not that of Patch.
	//
	// If the operations include one that Patch does not handle, it changes nothing and
	// returns an error that wraps [errors.ErrUnsupported]. The handler then calls Update.
	//
	// See [Operation] for what the handler has checked, and what is left to Patch.
	Patch(ctx context.Context, id string, ops []Operation, match IfMatch, sel Selection) (Resource, error)
}

// Query is a request for the resources that match a filter.
type Query struct {
	// Filter is nil if all resources match. The handler has checked it against the schemas:
	//
	//   - Attributes have the schema's letter case, and a URN only if they are an extension's.
	//   - A condition on a multi-valued complex attribute is always a filter.ValuePath, also
	//     when written emails.value eq "x" or emails co "x". Since emails.value ne "x" matches
	//     a resource without emails too, it becomes not (emails pr) or emails[value ne "x"].
	//   - Values have the attribute's type: string, bool, int64, float64, or time.Time for a
	//     DateTime. Comparisons with null have become filter.Present and filter.Not.
	//   - Compare.CaseExact is set from the schema.
	Filter filter.Expr
	// SortBy is the attribute to sort by, zero for the store's own order, which must be the
	// same from page to page. It is set only if Config.Sort is. For a multi-valued attribute
	// the primary value counts, or else the first.
	SortBy     filter.Attr
	Descending bool
	// StartIndex is the position among the matching resources of the first to return,
	// counted from 1.
	StartIndex int
	// Count is the most resources to return. It may be 0, for the total alone.
	Count int
	// Selection says which attributes the resources need.
	Selection Selection
}

// Page is the answer to a [Query].
type Page struct {
	Resources []Resource
	// Total is the number of resources that match, on all pages.
	Total int
}
