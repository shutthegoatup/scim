# scim

[![Go Reference](https://pkg.go.dev/badge/github.com/shutthegoatup/scim.svg)](https://pkg.go.dev/github.com/shutthegoatup/scim)
[![CI](https://github.com/shutthegoatup/scim/actions/workflows/ci.yml/badge.svg)](https://github.com/shutthegoatup/scim/actions/workflows/ci.yml)

A SCIM 2.0 server library for Go.

SCIM (RFC 7643 and RFC 7644) is how an identity provider such as Microsoft Entra ID, Okta or
OneLogin keeps an application's users and groups in step with a company's directory: it creates
a user when someone joins, and deactivates them when they leave. This package is the server's
side of that, as an `http.Handler` over storage of your own.

- Users with the enterprise extension, and groups, ready-made; other resource types and
  extensions by declaring their schemas.
- The whole of the RFC's filter language, parsed to a tree that turns into SQL parameters.
- PATCH as the RFC has it, and as the providers send it. Both PATCH and PUT are one function to
  apply to the current resource, inside your transaction.
- Bulk requests with references, ETags, sorting, attribute selection and discovery.
- `scimtest.Run`, which checks your storage through the handler.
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
	ResourceTypes: []scim.ResourceType{scim.Users(users), scim.Groups(groups)},
	BaseURL:       func(*http.Request) string { return "https://example.com/scim/v2" },
})
if err != nil { ... }
mux.Handle("/scim/v2/", authenticate(http.StripPrefix("/scim/v2", h)))
```

`users` and `groups` are your stores. A `Store` has five methods. This is the one that both
PUT and PATCH use, over `database/sql`:

```go
func (s *Users) Update(ctx context.Context, id string, apply func(scim.Resource) (scim.Resource, error)) (scim.Resource, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	current, err := load(ctx, tx, tenant(ctx), id) // SELECT … FOR UPDATE; scim.NotFound(id) if there is none
	if err != nil {
		return nil, err
	}
	next, err := apply(current)
	if err != nil {
		return nil, err
	}
	var user scim.User
	if err := next.Decode(&user); err != nil {
		return nil, err
	}
	stored, err := save(ctx, tx, tenant(ctx), id, user) // scim.NotUnique("userName") if it is taken
	if err != nil {
		return nil, err
	}
	return stored, tx.Commit()
}
```

Runnable examples are in the
[documentation](https://pkg.go.dev/github.com/shutthegoatup/scim#pkg-examples): a server, an
extension, and a [filter to SQL](https://pkg.go.dev/github.com/shutthegoatup/scim/filter#pkg-examples).

## What the host does

- **Authentication.** The handler answers whoever reaches it. Put middleware before it, and say
  what it expects in `Config.AuthenticationSchemes`.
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
  users := scim.Users(store)
  users.Schema.Attributes = slices.DeleteFunc(users.Schema.Attributes, func(a scim.Attribute) bool {
  	return a.Name == "password" || a.Name == "photos"
  })
  ```

- **Large groups.** A store of groups may implement `scim.Patcher` too, to add and remove members
  with one statement each and not load the rest.
- **Deactivation.** Most providers send `active: false` and not a DELETE. What that does to the
  user's sessions and tokens is up to you.

Then check it all, against a test database:

```go
func TestSCIM(t *testing.T) { scimtest.Run(t, handler) }
```

## What is supported

| | |
|---|---|
| Endpoints | create, get, list, replace, patch and delete; `/Users/.search`; `/Bulk`; `/ServiceProviderConfig`, `/ResourceTypes`, `/Schemas` |
| Filters | `eq ne co sw ew gt ge lt le pr`, `and or not`, grouping, value paths |
| Lists | `startIndex` and `count`; `sortBy` and `sortOrder` if your stores sort |
| Responses | `attributes` and `excludedAttributes`, on writes too |
| Versions | `ETag`, `If-Match` and `If-None-Match` if your stores keep versions |
| Limits | body size, page size, PATCH and bulk operations, filter length and depth |

Not supported: `/Me`, searches across resource types at the root (both answer 501), and cursor
pagination (RFC 9865).

## Providers' departures from the RFCs

These are accepted, as Microsoft, Okta and OneLogin send them:

- Booleans as the strings `"True"` and `"False"`; `op` and the names of attributes, message members
  and query parameters in any letter case.
- A single value in a list, or a list's one value without the list; a manager or member given as
  its bare id; `""` to clear a manager.
- `Remove` of `members` with the members listed in `value`.
- `emails[type eq "work"].value` in a PATCH when there is no such email, which creates it.
- Keys such as `name.givenName`, a URN and attribute, or a path with a filter, in a PATCH without a
  `path`; the resource's own `id` repeated there.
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
- `remove` with a value list removes those values and not the whole attribute.
- `If-Match` compares weakly, as the RFC's examples need, though HTTP does not.
- PUT keeps an immutable attribute that the client left out.
- Unknown attributes in a resource are ignored, unknown ones in a filter or path are errors.
- `co`, `sw` and `ew` are for strings, and ordering is not for booleans, as the RFC says; other
  mismatches of an attribute's type and a filter's value are errors too.
- A comparison with an attribute that has no value is false, but for `ne`.
- Attributes that are never returned cannot be used in filters, which would reveal them; nor can
  `meta.location` and `meta.resourceType`, which stores do not have.
- `canonicalValues` are suggestions: others are accepted.
- `password` cannot be removed, only replaced.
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
