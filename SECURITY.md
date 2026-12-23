# Security

## Reporting a vulnerability

Please report a vulnerability privately, through
[GitHub's security advisories](https://github.com/shutthegoatup/scim/security/advisories/new),
not in a public issue. Say what you found, how to reproduce it and which version you used.

You should have an answer within a week. A fix is released as a new version, with an
advisory that credits you unless you ask otherwise.

## Supported versions

Until v1, only the latest release gets fixes.

## What scim trusts

- Its caller to have authenticated the request. The handler does not, and anyone who reaches it
  can change every user.
- The stores to keep tenants apart, by the request's context.
- Not the client: bodies, filters and paths are limited in size and depth, and no input should
  cause a panic, a 500 or work out of proportion to its size. If one does, please report it.
