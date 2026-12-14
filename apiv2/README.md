# apiv2

`github.com/meshy-dev/meshy-cli/apiv2` is Go code for clients of the
[Meshy API v2](https://docs.meshy.ai/api/v2) that work from its published
OpenAPI reference instead of hand-written types. The meshy CLI is built on it.

- `spec` reads the reference into operations: each one's method and path,
  parameters with their JSON Schemas, credential scopes, paging, streaming
  and success response. It holds the rules for reading a reference fetched
  at run time (a size limit, a bound on how far `$ref` may expand, only
  `/v2/` operations, never the document's `servers`) and the checks a
  published reference must pass (`Lint`). `InputSchema` turns an
  operation's parameters into one JSON Schema (2020-12) object, for a tool
  definition or a form.

It depends on the Go standard library only.

## Versions

The module is tagged `apiv2/vX.Y.Z` in this repository, apart from the CLI's
own releases. It is at v0: any release may change its API. Pin the version
you build with.

The CLI builds it from this directory (a `replace` directive in the root
`go.mod`), so a change to the module and the CLI's use of it are made and
tested in one pull request. Run its checks from here:

```bash
cd apiv2
go vet ./...
go test ./...
```
