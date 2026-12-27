# Contributing

Issues and pull requests are welcome. For anything larger than a fix, open an issue first so
the design can be agreed before the code is written. Report vulnerabilities privately: see
[SECURITY.md](SECURITY.md).

## Before you send a change

CI runs, and a change must pass:

```sh
gofmt -l .
go vet ./...
golangci-lint run
go mod tidy -diff
go test -race -shuffle=on ./...
go test -run TestWorkGrowsWithTheRequest .
```

- Add a test that fails without your change.
- For something a provider sends, add the request to `testdata/providers` with the URL of the page
  that documents it. If `scimtest.Run` can check it too, add it there, so that hosts test their
  stores with it.
- Work must grow in proportion to the request: see `TestWorkGrowsWithTheRequest`,
  which is left out with `-race`.
- A new leniency or difference from the RFCs goes in the README's lists.
- The package depends on the standard library alone. A dependency has to earn its place.
- Title the pull request as a [Conventional Commits](https://www.conventionalcommits.org/)
  header, such as `fix(filter): …`, written for a user. Mark a breaking change with `!`, as in
  `feat!: …`, and start a paragraph of the description with `BREAKING CHANGE:` saying what users
  must change. CI fails a change to the exported API that is not marked. Until v1 a breaking
  change is allowed in a minor version.
- Pull requests are merged with a merge commit, and each merge to main that changes a Go
  file or go.mod is released by CI: `feat` is a minor version, a breaking change is a minor
  version until v1, and anything else is a patch. The `BREAKING CHANGE:` paragraph goes
  into the release notes as it stands, so write it to be read on its own. Push a tag by
  hand only for a prerelease, such as `v0.3.0-rc.1`.
