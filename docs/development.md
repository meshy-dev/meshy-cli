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

The repository is public, so CI also checks the text a pull request adds,
and its title and description, for what points into private tools: an
issue-tracker key, a path in someone's home directory, a link into a chat,
tracker or document workspace. `cmd/check-public-text` lists the patterns, and a line that must keep such
a word (an example, a test) carries `public-text: allow`. To run it on your
branch:

```bash
go run ./cmd/check-public-text origin/main
```

`go run ./cmd/dist -out dist` builds what a release publishes: the binary for
each platform, one npm package per platform, and the release archives with
`checksums.txt`. The version comes from `package.json`, whose
`optionalDependencies` must name every platform package at that same version.

Before a release builds anything, `release.yml` checks that the embedded copy
of the API spec, `spec/openapi.v2.json`, is the spec the docs site publishes
now. When it is not, refresh it as [spec/README.md](../spec/README.md) says,
merge that and release from the new commit. A version of the spec that
changes nothing but its `info.version` needs no refresh. To run the check
locally, which sends no credential:

```bash
go run ./cmd/check-spec
```

The release also stops when the published spec cannot be read; start it again
once the docs site answers. For a release that cannot wait, tick
`allow-stale-spec` when you start the workflow: in either case the run then
warns and goes on (D-122). A run that resumes a release whose tag exists only
warns, without the input.

After npm publication, the `mirror` job in `release.yml` checks `meshy-cli`,
`@meshy-ai/cli` and all platform pins on npm and npmmirror while the GitHub
release proceeds independently. It reads full metadata, including the
publication times pnpm can require even for other platforms, and downloads
and hashes both registries' tarballs without installing them. It uses the
exact release version even for prereleases and reruns.

The check retries outstanding packages for up to ten minutes. If it fails,
npm publication has already succeeded. Check the reported package and
version, allow time for propagation and rerun only the `mirror` job. To
verify locally from the release commit, substitute the exact version in
`go run ./cmd/check-npm-mirror -version VERSION`. This command only reads
the registries. Do not republish to fix mirror lag.

## Layout

```
meshy-cli/
├── apiv2/              # a Go module of its own: reads the v2 spec, checks and sends calls (apiv2/README.md)
├── cmd/
│   ├── meshy/          # the CLI's main package
│   ├── catalog-gen/    # writes internal/catalog/catalog.json
│   ├── check-spec/     # fails a release whose copy of the API spec is stale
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
├── skills/meshy-cli/   # the agent skill for running the CLI, and its checks
├── npm/meshy.js        # the npm launcher that runs the platform binary
├── docs/               # usage, scripting, upgrading, development, decisions
└── package.json        # the meshy-cli npm package
```

## The apiv2 module

`apiv2/` is a Go module of its own, `github.com/meshy-dev/meshy-cli/apiv2`:
the code a client of the API v2 needs whatever its interface, which the CLI
is built on and other clients can use. It reads the spec into operations
(`apiv2/spec`), checks a call's values and builds its request
(`apiv2/request`), and sends it and reads the answer (`apiv2/client`). The
CLI keeps what is its own around them: flag names in messages, the
credential, the proxy transport, the journal of creates and the envelope.
It imports nothing from the CLI and nothing outside the
standard library. The root `go.mod` replaces it with this directory, so a
change to it and to the CLI that uses it go in one pull request; `go test
./...` at the root does not reach its tests, so run them in `apiv2/` too:

```bash
(cd apiv2 && go vet ./... && go test ./...)
```

It is tagged `apiv2/vX.Y.Z` apart from the CLI's releases, and stays at v0
(no compatibility promise) while the CLI is its main user. D-111 and D-112
say why it is here and what moved into it.

## The API commands are generated

Each API command comes from `spec/openapi.v2.json`, the API v2 reference as
OpenAPI, plus `overlay/cli.yaml`, which adds what the reference does not say
(billing, which flags take a local file, hints for agents). The overlay can
only refer to operations and fields the spec has. After either changes:

```bash
go generate ./internal/catalog
```

`go test ./...` fails when `internal/catalog/catalog.json` is stale. A new
spec can also change the golden flag help in `internal/cmd/testdata/help`:
rewrite it with `go test ./internal/cmd -run TestFlagHelpGolden -update` and
read the diff.
That catalog is the one built into a release. At run time the CLI builds its
catalog the same way from the spec the docs site publishes
(`internal/catalog/live`, `build.Runtime`), with the overlay the binary
carries; `MESHY_CATALOG=embedded` keeps to the built-in one (D-103). Both
read the spec with `apiv2/spec`; `internal/catalog/build` names the commands
and flags and applies the overlay.
[spec/README.md](../spec/README.md) says how the spec is updated.

## The agent skill

`skills/meshy-cli/` is an [Agent Skills](https://agentskills.io) skill that
teaches an AI agent to run this CLI: installing it, signing in, reading the
envelope and the exit codes, looking commands up, credits, waiting and
downloading, and recovering from errors. The skills that make 3D models and
prints, in [meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent), build
on it. It changes with the CLI, so `go test ./...` holds it to this commit:

- `skills/skills_test.go` checks its format (the frontmatter fields, the name,
  relative links, Markdown only, LF line endings, and that every
  `meshy-cli@X.Y.Z` it names is `package.json`'s version), its routing (the
  description says when to use it and which skills take the work it does not
  do) and its size, and runs every `meshy …` command it shows against the CLI
  built from this commit, with the built-in API reference, no credential and
  no network: `schema` and `--dry-run` commands as written; any other with
  `--help`, which fails on a flag the command lacks, and against the
  command's Usage line, for the command it names and how many arguments it
  takes. Global flags may come first (also before `schema`), and a line
  ending in `\` goes on to the next. A `schema` query runs even with a
  global flag whose value is a placeholder (`--workspace WORKSPACE`): that
  flag is left out of the run; a placeholder in the query itself
  (`meshy schema COMMAND`), or `--help`, leaves only the `--help` check. A command named in a sentence without
  arguments is a mention: only its name and flags are checked; a command in
  a shell code block is always checked whole. After `--` every word is an
  argument. Write a value the reader fills in as an UPPER_CASE word
  (`TASK_ID`), so the check knows it is one. What a command checks only when
  it runs is not covered: flags that exclude or need one another, or a
  value it rejects (`download TASK_ID --list -o DIR`, `operations resolve`
  with neither `--task-id` nor `--not-created`). `--help` does not reach
  those rules, and running every example would need a credential or act on
  the account, so review checks them.
- `internal/output/skill_test.go` pairs the skill with the output contract,
  both ways: the table of fields in `references/output.md` against the keys
  of the JSON the envelope, its `error`, `error.recovery` and the items of
  `warnings` encode to, and the tables of `output.md` and
  `troubleshooting.md` against every constant of type `Code` (found by
  type-checking the package, however it is declared) and the exit code
  `ExitCode` gives it (a `troubleshooting.md` row gives its codes' exit codes
  in order, or one they share). A code without an exit code in `exitCodes`
  fails too. Adding, removing or renaming one fails there until the skill
  says the same; what a field or a code means is for review to check.

## Design decisions

Choices the code alone does not explain, one `D-NNN` entry each, live in
[`decisions.md`](decisions.md). Append a new entry; mark the ones it replaces
as superseded instead of rewriting them.
