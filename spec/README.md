# spec/

`openapi.v2.json` is the OpenAPI 3.1 description of the Meshy API v2 that the
CLI's API commands are generated from. It covers the v2 operations the API
reference documents: every create, the `/v2/tasks` routes, `/v2/balance`,
`/v2/usage/tasks` and `/v2/animations/library`. Its descriptions are the API
reference's. Its security scheme lists, under `x-meshy-scopes`, every
permission a credential can be limited to; each operation's `x-meshy-scopes`
names the ones it needs, and `overlay/cli.yaml` (`response_scopes`) names the
ones a login also asks for because they change what a response holds.

It is a copy, byte for byte, of the spec the docs site publishes at
`https://docs.meshy.ai/api/v2/openapi.json`. The China site publishes the
same spec at `docs.meshy.cn`, with only its site addresses changed; the CLI
reads that one when it calls the China site's API. At run time the CLI
builds its commands from the spec its site publishes now, and falls back to
this copy, which is built into the release (see `meshy catalog --help` and
D-103 in `docs/decisions.md`).

`lock.json` pins it: `version` is the spec's `info.version`, `sha256` the
digest of `openapi.v2.json` as committed, and `sources` the address it was
copied from.

## Updating it

Refresh the copy before a release, so the fallback is the spec of the day.
The release stops when the copy is stale; `go run ./cmd/check-spec` says
whether it is.
Never edit `openapi.v2.json` by hand.

```sh
curl -fsSL https://docs.meshy.ai/api/v2/openapi.json -o spec/openapi.v2.json &&
  jq -n --arg v "$(jq -r .info.version spec/openapi.v2.json)" \
    --arg h "$(shasum -a 256 spec/openapi.v2.json | cut -d' ' -f1)" \
    '{sha256: $h, sources: {published: "https://docs.meshy.ai/api/v2/openapi.json"}, version: $v}' \
    > spec/lock.json &&
  go generate ./internal/catalog &&
  go test ./...
```

Each step runs only when the one before it worked. After a failed download,
`git restore --source=HEAD --staged --worktree spec/openapi.v2.json spec/lock.json`
puts the committed copy back.

`go generate` refuses the spec when a create has no `billing` in
`overlay/cli.yaml`: add one for each new create, with a hint taken from the
API reference (what it costs, which task id it takes). `go test ./...` fails
when `lock.json` does not match the spec, when the spec carries an extension
other than `x-meshy-scopes`, `x-meshy-pagination`, `x-meshy-stream` and
`x-meshy-union`, when its text names an issue-tracker key (the words that
only look like one, such as the video format MPEG-4, are listed in
`internal/catalog/build/spec.go`), when a link in a task's output has no
download rule in `internal/files`, or when `internal/catalog/catalog.json` is
not what the spec and `overlay/cli.yaml` generate.
