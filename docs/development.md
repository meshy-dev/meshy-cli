# Developing meshy-cli

meshy-cli 1.0 is written in Go. The TypeScript 0.8 releases are developed on
the `release/0.8` branch.

## Build and test

You need the Go version `go.mod` names.

```bash
go build -o meshy ./cmd/meshy     # reports version 0.0.0-dev
./meshy --help
go vet ./...
go test ./...
```

A few tests also run meshy-cli 0.8.8, to show that each release reads the
credentials the other wrote: point `MESHY_TEST_TS_CLI` at an installed
`meshy-cli@0.8.8` package directory to include them, as CI does.

CI also runs [golangci-lint](https://golangci-lint.run) with
`.golangci.yml`, for each of `GOOS=linux`, `darwin` and `windows`, and
[actionlint](https://github.com/rhysd/actionlint) on the workflows; the
`lint` job in `.github/workflows/go.yml` names the versions. To run them
locally:

```bash
GOOS=windows golangci-lint run ./...
actionlint
```

`go run ./cmd/dist -out dist` builds what a release publishes: the binary for
each platform, one npm package per platform, and the release archives with
`checksums.txt`. The version comes from `package.json`, whose
`optionalDependencies` must name every platform package at that same version.

## Layout

```
meshy-cli/
├── cmd/
│   ├── meshy/          # the CLI's main package
│   ├── catalog-gen/    # writes internal/catalog/catalog.json
│   └── dist/           # builds the binaries, npm packages and archives
├── internal/
│   ├── catalog/        # the command catalog generated from the API spec
│   ├── cmd/            # the commands: the generated API commands and the hand-written ones
│   ├── exec/           # sends API requests: one create, waits, streams
│   ├── auth/           # logins, the credentials file, the OS key store
│   ├── files/          # local inputs and downloads
│   ├── operations/     # the local journal of creates
│   └── output/         # the envelope, error codes, exit codes
├── spec/               # the Meshy API v2 spec the commands are generated from
├── overlay/cli.yaml    # what the spec does not say: billing, local inputs, hints
├── npm/meshy.js        # the npm launcher that runs the platform binary
├── docs/               # usage, scripting, upgrading, development, decisions
└── package.json        # the meshy-cli npm package
```

## The API commands are generated

Each API command comes from `spec/openapi.v2.json`, the API v2 reference as
OpenAPI, plus `overlay/cli.yaml`, which adds what the reference does not say
(billing, which flags take a local file, hints for agents). The overlay can
only refer to operations and fields the spec has. After either changes:

```bash
go generate ./internal/catalog
```

`go test ./...` fails when `internal/catalog/catalog.json` is stale.
That catalog is the one built into a release. At run time the CLI builds its
catalog the same way from the spec the docs site publishes
(`internal/catalog/live`, `build.Runtime`), with the overlay the binary
carries; `MESHY_CATALOG=embedded` keeps to the built-in one (D-103).
[spec/README.md](../spec/README.md) says how the spec is updated.

## Design decisions

Choices the code alone does not explain, one `D-NNN` entry each, live in
[`decisions.md`](decisions.md). Append a new entry; mark the ones it replaces
as superseded instead of rewriting them.
