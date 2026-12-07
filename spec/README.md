# spec/

`openapi.v2.json` is the OpenAPI 3.1 description of the Meshy API v2 that the
CLI's API commands are generated from. It covers the v2 operations the API
reference documents: every create, the `/v2/tasks` routes, `/v2/balance`,
`/v2/usage/tasks` and `/v2/animations/library`. Its descriptions are the API
reference's. Its security scheme lists, under `x-meshy-scopes`, every
permission a credential can be limited to; each operation's `x-meshy-scopes`
names the ones it needs, and `overlay/cli.yaml` (`response_scopes`) names the
ones a login also asks for because they change what a response holds.

This is the spec the CLI is built with. At run time the CLI builds its
commands from the spec the docs site publishes now, and falls back to this
one (see `meshy catalog --help` and D-101 in `docs/decisions.md`).

`lock.json` pins it: `version` is the spec's `info.version`, `sha256` the
digest of `openapi.v2.json` as committed, and `sources` the versions it was
merged from.

The spec is produced outside this repository. To update it, replace both files
together (never edit `openapi.v2.json` by hand), then regenerate the command
catalog:

```sh
go generate ./internal/catalog
```

`go test ./...` fails when `lock.json` does not match the spec, when the spec
carries an extension other than `x-meshy-scopes`, `x-meshy-pagination`,
`x-meshy-stream` and `x-meshy-union`, when its text names an issue-tracker key,
or when `internal/catalog/catalog.json` is not what the spec and
`overlay/cli.yaml` generate.
