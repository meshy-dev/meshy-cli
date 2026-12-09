# meshy-cli

> **This is meshy-cli 1.0**: a rewrite in Go that calls the Meshy API v2. The
> commands changed: see
> [Upgrading from 0.8](https://github.com/meshy-dev/meshy-cli/blob/main/docs/upgrading.md).
> To stay on 0.8, install `meshy-cli@0.8`. Its guide is on the
> [release/0.8 branch](https://github.com/meshy-dev/meshy-cli/tree/release/0.8#readme),
> written when 0.8 was the default: add `@0.8` to the install commands there.

The command line for the [Meshy API](https://docs.meshy.ai/en/api/): text-to-3D,
image-to-3D, text-to-motion, remesh, convert, resize, UV unwrap, rigging,
animation, retexture, 2D images, printability, auto split, multi-color print,
photo to bas-relief, Creative Lab products and usage records, plus the local
helpers a 3D-printing or agent workflow needs. Built for people and AI agents:
a terminal gets a readable view, a pipe or an agent gets JSON.

## Install

```bash
npm i -g meshy-cli        # installs `meshy` and `meshy-cli`
meshy --version
meshy doctor              # checks this machine's setup, sends nothing
```

The CLI is a native binary. npm installs the build for your platform (macOS,
Linux and Windows, each on x64 and arm64) as an optional dependency, so do not
install with `--omit=optional`. The `meshy` command npm puts on your PATH is a
small Node.js script that starts that binary, so it needs Node.js (tested with
22 and 24); the archives below run without it.

To run it without installing:

```bash
npm exec --yes --package=meshy-cli@latest -- meshy --version
```

Each release on
[GitHub](https://github.com/meshy-dev/meshy-cli/releases) also has an archive
per platform and a `checksums.txt`.

The same build is published as
[`@meshy-ai/cli`](https://www.npmjs.com/package/@meshy-ai/cli), at the same
versions: `npm i -g @meshy-ai/cli` installs 1.0 and `@meshy-ai/cli@0.8` 0.8.
**Install one, not both**: they share the `meshy` command, and npm refuses the
second with `EEXIST`. To switch, `npm uninstall -g` the one you have first.

## Log in

```bash
meshy auth login                                # prints a link and a code: approve it in any browser
meshy auth login --with-key msy_your_key_here   # or store an API key
meshy auth status
```

Signed in with meshy-cli 0.8 already? 1.0 uses the same stored login.

In CI, set `MESHY_API_KEY` instead; it wins over a stored login. Get a key at
<https://www.meshy.ai/developers/keys>. Creative Lab takes an API key only.

## Your first model

One command, one model. `make` runs one task: a prompt makes a text-to-3D
model, an image an image-to-3D model, both with 4K PBR textures and a GLB:

```bash
meshy make "a red sports car" --dry-run   # the request and the credit estimate; sends nothing
meshy make "a red sports car" -o car/     # waits, then saves model.glb, thumbnail.png and meta.json
meshy make ./cat.png -o cat/              # a local image works too
```

The API v2 endpoints are also commands, named after their path:

```bash
meshy image-to-3d create --image-url ./cat.png --texture-model meshy-7   # returns the task at once
meshy tasks wait <task-id> -o cat/                                       # waits, then saves its files
meshy text-to-3d create --prompt "a toy robot" --texture-model meshy-7 --wait -o robot/
meshy tasks list
meshy download <task-id> --list
meshy balance get
meshy schema                     # the API commands this run has
meshy schema rigging create      # one command's flags, schemas and billing
```

A create returns as soon as the API accepts the task; `--wait` waits for it,
and `-o` saves its files. API tasks of every type are read with
`meshy tasks get`, `list`, `wait`, `stream` and `delete` (Creative Lab has
commands of its own). `meshy <command> --help` documents each command, and
`meshy api GET /v2/balance` sends a request as written, for an endpoint the CLI
does not have yet.

## For scripts and agents

stdout is the result and nothing else; progress and messages go to stderr.
Whenever stdout is not a terminal, a command prints its result as one
`meshy.cli/v2` envelope in JSON (`schema_version`, `command`, `ok`, `result`,
`error`, `warnings`, and `meta`, which names the API reference the commands
came from); a terminal gets a readable view of it. Help (`--help`,
`meshy help …`, a command group run alone such as `meshy auth`) and
`--version` print plain text, and `tasks stream --format ndjson` prints a
line per event, as
[Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md)
says. Say `--format json` and the shape never depends on how you are run:

```bash
meshy text-to-3d create --prompt "a cactus" --texture-model meshy-7 --format json \
  | jq -r .result.submission.task_id
```

The API commands and their flags follow the API reference the docs site
publishes, so a parameter or command the API adds works without upgrading;
`MESHY_CATALOG=embedded` keeps a script to the ones this release was built
with, and `meshy catalog status` says which reference a run uses.

Exit codes are stable (`3` auth, `8` timed out, `10` submission unknown, …),
and a create whose outcome is unknown is never sent again behind your back. The envelope, the
create, wait and download rules and the exit codes are in
[Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md).

## Documentation

- [Using meshy-cli](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md):
  logins, `make`, the commands and where they come from, downloads, local
  helpers, environment variables
- [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md):
  the envelope, create and wait, downloads, exit codes
- [Upgrading from 0.8](https://github.com/meshy-dev/meshy-cli/blob/main/docs/upgrading.md):
  the commands, flags and API v2 changes
- [Developing](https://github.com/meshy-dev/meshy-cli/blob/main/docs/development.md):
  building from source
- [Meshy API reference](https://docs.meshy.ai/en/api/): parameters and credit
  costs

## License

MIT — see [LICENSE](LICENSE).
