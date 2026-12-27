# scim

[![Go Reference](https://pkg.go.dev/badge/github.com/shutthegoatup/scim.svg)](https://pkg.go.dev/github.com/shutthegoatup/scim)
[![CI](https://github.com/shutthegoatup/scim/actions/workflows/ci.yml/badge.svg)](https://github.com/shutthegoatup/scim/actions/workflows/ci.yml)

A SCIM 2.0 server library for Go.

SCIM (RFC 7643 and RFC 7644) is how an identity provider such as Microsoft Entra ID, Okta or
OneLogin keeps an application's users and groups in step with a company's directory: it creates
a user when someone joins, and deactivates them when they leave. This package is the server's
side of that, as an `http.Handler` over storage of your own.

- Users with the enterprise extension, and groups, ready-made in package `resources`; other
  resource types and extensions by declaring their schemas.
- The whole of the RFC's filter language, parsed to a tree that turns into SQL parameters.
- PATCH as the RFC has it, and as the providers send it. Both PATCH and PUT are one function to
  apply to the current resource, inside your transaction.
- Bulk requests with references, ETags, sorting, attribute selection and discovery.
- `scimtest.Run`, which checks your storage through the handler.
- `Patcher`, for groups with too many members to load for each change.
- No dependencies beyond the standard library.

Status: v0.x. The API may change between minor versions until v1.

## Install

```sh
go get github.com/shutthegoatup/scim
```

Go 1.27 or later.

## Use

```go
h, err := scim.NewHandler(scim.Config{
	ResourceTypes: []scim.ResourceType{resources.Users(users), resources.Groups(groups)},
	BaseURL:       func(*http.Request) string { return "https://example.com/scim/v2" },
})
if err != nil { ... }
mux.Handle("/scim/v2/", authenticate(http.StripPrefix("/scim/v2", h)))
```

`users` and `groups` are your stores. A `Store` has five methods. This is the one that both
PUT and PATCH use, over `database/sql`:

```go
func (s *Users) Update(ctx context.Context, id string, change scim.Change) (scim.Resource, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := load(ctx, tx, tenant(ctx), id) // SELECT … FOR UPDATE; scim.NotFound(id) if there is none
	if err != nil {
		return nil, err
	}
	next, err := change.Apply(current)
	if err != nil {
		return nil, err
	}
	if next.Equal(current) {
		return current, nil // Providers often send what is there already.
	}
	var user resources.User
	if err := next.Decode(&user); err != nil {
		return nil, err
	}
	// An empty user.Password means that the client did not set one: keep the old. What User
	// has no field for, such as your own extension, is in next.
	stored, err := save(ctx, tx, tenant(ctx), id, user, next) // scim.NotUnique("userName") if it is taken
	if err != nil {
		return nil, err
	}
	return stored, tx.Commit()
}
```

Runnable examples are in the
[documentation](https://pkg.go.dev/github.com/shutthegoatup/scim#pkg-examples): a server, an
extension, a `Patcher`, and a [filter to SQL](https://pkg.go.dev/github.com/shutthegoatup/scim/filter#pkg-examples).

## What the host does

- **Authentication.** The handler answers whoever reaches it. Put middleware before the whole of it,
  never before a list of its routes: `/Users/` is served as `/Users` is, and the handler answers the
  paths that it does not know, such as `/users`, too. Say what the middleware expects in
  `Config.AuthenticationSchemes`. `scim.WriteError` refuses a request in SCIM's form.
- **Authorization by method and path**, if you do that, has two exceptions to know. A POST to
  `/Users/.search` only reads, and must need no more than a GET of `/Users`. A POST to `/Bulk` does
  whatever its operations say, to any resource type. Bulk requests are off unless you set `Config.MaxBulkOperations`.
- **Its own address.** Without `Config.BaseURL` the handler takes the links in its answers from the
  request, whose `Host` header is the client's to choose. Set it.
- **Timeouts and panics.** Set `ReadTimeout`, `WriteTimeout` and `MaxHeaderBytes` on your
  `http.Server`. A store that panics does what any `http.Handler` that panics does: `net/http` logs it
  and closes the connection, so add middleware if you want a 500.
- **Tenancy.** One handler serves any number of tenants: the middleware puts the tenant in the
  request's context, and the stores read it there. A store that forgets to leaks one tenant's
  users to another.
- **Transactions.** `Update` loads, applies and saves in one transaction, with the row locked.
  Two changes at once would otherwise undo one another, and providers do send them so.
- **Uniqueness.** The store refuses a `userName` that is taken, whatever its letter case, with
  `scim.NotUnique`.
- **Truthful schemas.** Clients read `/Schemas` to learn what they can send. Remove what you don't
  store, or it is lost without an error:

  ```go
  users := resources.Users(store)
  users.Schema.Attributes = slices.DeleteFunc(users.Schema.Attributes, func(a scim.Attribute) bool {
  	return a.Name == "password" || a.Name == "photos"
  })
  ```

- **Large groups.** A store of groups may implement `scim.Patcher` too, to add and remove members
  with one statement each and not load the rest.
- **Deactivation.** Most providers send `active: false` and not a DELETE. What that does to the
  user's sessions and tokens is up to you. Never take a nil `User.Active` for true in an update: it
  could let someone back in.

Then check it all, against a test database:

```go
func TestSCIM(t *testing.T) { scimtest.Run(t, handler, scimtest.Options{}) }
```

Tests of your own should go through the handler too. It makes the queries, selections and operations
that your stores are given, for which there are no constructors.

## What is supported

| | |
|---|---|
| Endpoints | create, get, list, replace, patch and delete; `/Users/.search`; `/Bulk`; `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas` |
| Filters | `eq ne co sw ew gt ge lt le pr`, `and or not`, grouping, value paths |
| Lists | `startIndex` and `count`; `sortBy` and `sortOrder` if your stores sort |
| Responses | `attributes` and `excludedAttributes`, on writes too |
| Versions | `ETag`, `If-Match` and `If-None-Match` if your stores keep versions |
| Limits | body size, page size, PATCH and bulk operations, filter length and depth, names in `attributes`, and the work of one request |

Not supported: `/Me`, searches across resource types at the root (both answer 501), and cursor
pagination (RFC 9865).

## Providers' departures from the RFCs

These are accepted, as Microsoft, Okta and OneLogin send them:

- Booleans as the strings `"True"` and `"False"`; `op` and the names of attributes, message members
  and query parameters in any letter case.
- A single value in a list, or a list's one value without the list; a manager or member given as
  its bare id; `""` to clear a manager.
- `Remove` of `members`, or of another list, with the values to remove listed in `value`.
- `emails[type eq "work"].value` in a PATCH when there is no such email, which creates it.
- Keys such as `name.givenName`, a URN and attribute, or a path with a filter, in a PATCH without a
  `path`; the resource's own `id` repeated there. The first two in a POST or PUT as well.
- A dot for the colon after a schema's URN; an extension's attribute without its URN in a path or
  filter.
- Filters with unquoted values, or a sub-attribute after a value path:
  `emails[type eq "work"].value eq "a@example.com"`.
- Filters in `attributes`; `startIndex` below 1; `/Users/` for `/Users`; `/serviceConfiguration` for
  `/ServiceProviderConfig`.
- Any `schemas` in a request, or none: Entra's group URN of 2006, the SCIM 1.0 URNs.
- `application/json`, or no `Content-Type`.

## Differences from the RFCs

On purpose:

- A PATCH that *replaces* a sub-attribute of a value that does not exist creates the value, where
  RFC 7644 §3.5.2.3 wants `noTarget`: Entra depends on it. Filters on `value`, which name one certain
  value, and filters that are more than equality still get `noTarget`.
- `remove` with a value list removes those values and not the whole attribute. An element's `value`
  alone finds them, of every `type` and whatever else the element has. A value that is not in the list
  is no error, nor is any `remove` of what is not there.
- An element of a list that is null, empty, or has nothing the schema knows is refused, also in a
  `remove`, where one could otherwise select more than was meant or leave a list empty.
- An attribute given twice in one object, under names that differ in letter case or form, is refused.
- `active`, and any boolean attribute of a resource itself, always keeps a value once it has one,
  where RFC 7643 §2.5 lets a client unassign it. It cannot be null or removed, and a PUT without it
  leaves it as it was. A user whose `active` is unassigned could be taken for an active one.
- A member's `value` alone identifies it: adding a member who is there under another `type` changes
  nothing. An email address, phone number and the like is identified by its `value` and `type`: the
  same address can be there for work and for home, and one without a `type` is the same as one with.
- What the server says of a value in readOnly sub-attributes, such as a manager's `displayName`, stays
  with it in a PUT and goes when the `value` changes. In a list they stay with the same `value` and
  `type`, or the same member: one given another `type` loses them. Those of a value without a `value`,
  such as a postal address, stay when a PATCH changes a part of it and go when a PUT replaces it.
- Each `$ref` of a member, group or manager is the handler's to make: one in a request, such as
  `manager.$ref`, is ignored. A store need not return any, and one that it does return is shown as it
  is. The handler's is left out if the resource type cannot be told, as for a member without a `type`
  where both users and groups are served.
- `If-Match` compares weakly, as the RFC's examples need, though HTTP does not.
  A malformed one matches nothing: 412.
- PUT keeps an immutable attribute that the client left out.
- A PUT without an extension removes it, also if an attribute in it is required, unless the extension
  itself is, which is a 400. Its booleans, readOnly and immutable attributes stay, so that what is
  left may lack the required one.
- Unknown attributes in a resource are ignored, and so are those in the value of a PATCH without a
  `path`. Unknown ones in a filter or path are errors. A key with a filter, such as
  `emails[type eq "work"].value`, means something in a PATCH only: in a POST or PUT it is ignored too.
- Unknown names in `attributes` and `excludedAttributes` are ignored; the two may be given together; an
  empty `attributes` is as none. The `ETag` header is there whatever they say.
- An empty `filter` is an error, as is more than one, and any `filter` on `/Schemas` or
  `/ResourceTypes` is a 403.
- `co`, `sw` and `ew` are for strings, and ordering is not for booleans, as the RFC says; other
  mismatches of an attribute's type and a filter's value are errors too.
- A comparison with an attribute that has no value is false, but for `ne`, also when the attribute is
  a list: `emails.type ne "work"` finds users without emails, and `emails[type ne "work"]` does not.
- Attributes that are never returned cannot be used in filters, which would reveal them; nor can
  `meta.location`, `meta.resourceType` and `$ref`, which stores do not have.
- `sortBy` is ignored if the stores do not sort. A `count` above the limit gives the limit, a negative
  one 0. A date and time needs a zone. Text cannot have the character NUL, which databases refuse.
- PATCH operations are counted by attribute: one without a `path` counts once for each in its value.
- A request whose operations multiply with the size of a large resource is refused with `tooMany`,
  before it changes anything. Adding members one by one counts as one operation, and so does removing
  them, but only in a row. Of adds and removes by turns, a PATCH of a group of 10,000 members can have
  about 150, and of 100,000 about 15; a bulk request can change those groups about 80 and 8 times. For
  a `Patcher`, which does its own work, only `Config.MaxPatchOperations` counts.
- The filters in `attributes` and `excludedAttributes` can have 10 comparisons.
- In a bulk request, a POST needs a `bulkId`, `failOnErrors` below 1 is as none, and references that
  form a circle get a 409. References are also resolved in PATCH paths.
- Responses have `Cache-Control: no-store`. A path with `//` or `..` in it is a 404, not a redirect.
- `canonicalValues` are suggestions: others are accepted.
- `password`, and any writeOnly attribute, cannot be removed, only replaced. An extension with one, or
  with a boolean, cannot be removed as a whole. If it is null in a PATCH without a `path`, though, and
  nothing of it is stored, there is nothing to refuse.
- A bulk request that is cancelled is answered with what was done, and a 503 for each operation that
  was not.
- In `/Schemas`, members have a `display` and must have a `value`, addresses have a `primary`, and ids
  are `caseExact`. The errata to the RFCs are applied.

And from Microsoft's
[reference](https://github.com/AzureAD/SCIMReferenceCode), whose
[test collections](testdata/microsoft) this package is tested with:

- A PATCH of a group is answered 200 with the group, not 204. Both are the RFC's. A store that
  implements `Patcher` may choose 204.
- Its operators outside the RFC (`bitAnd`, `includes`, `isMemberOf`, `matchesExpression` and their
  negations) are not supported.
- Every error has a SCIM body, with a `scimType` where the RFC has one. An unexpected error is logged
  and tells the client nothing, where the reference sends the exception's message.
- It has no token endpoint, since authentication is the host's.

## Development

```sh
go test -race -shuffle=on ./...
go test -run '^$' -fuzz FuzzPatch -fuzztime 30s .
```

See [CONTRIBUTING.md](CONTRIBUTING.md) before sending a change.

## Licence

MIT. The files in `testdata/microsoft` are Microsoft's, under
[their own MIT licence](testdata/microsoft/LICENSE).
