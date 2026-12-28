# Using meshy-cli

The guide for people at a terminal; scripts and agents, see
[scripting.md](scripting.md). Coming from 0.8, see [upgrading.md](upgrading.md).
Every command documents itself (`meshy <command> --help`), and
`meshy schema <command>` shows an API command's flags with their JSON Schemas,
the OAuth scopes it needs and whether it may spend credits.

## Install

```bash
npm i -g meshy-cli          # installs `meshy` and `meshy-cli`
meshy doctor                # checks this machine's setup, sends nothing
meshy doctor --check-api    # also reads the sign-in metadata and the balance (free)
```

npm installs the binary for your platform from an optional dependency
(`@meshy-ai/cli-<platform>-<arch>`): an install with `--omit=optional` has no
binary, and `meshy` says so. The `meshy` command npm installs is a small
Node.js script that starts the binary; the archives on the
[releases page](https://github.com/meshy-dev/meshy-cli/releases) hold the
binary alone. `npm exec --yes --package=meshy-cli@latest -- meshy …`
runs it without installing.

## Log in

```bash
meshy auth login                                # browser sign-in with a device code
meshy auth login --with-key msy_your_key_here   # store an API key instead
meshy auth status                               # what is in effect, and whose it is
meshy auth whoami                               # ask the site whose it is, and the account's plan
meshy auth logout                               # remove the login here, asking the server to revoke an OAuth login first
```

`auth login` prints a link and a code on stderr and waits while you approve the
code in a browser, on this machine or any other, for as long as the code is
valid (about 10 minutes). In a terminal it also opens the link
(`MESHY_CLI_NO_BROWSER=1` to never). Nothing listens on a local port, so it
works the same over SSH, in CI and in an agent's shell. The login is
refreshed as commands need it.

**China site:** one Meshy account works on both sites. `auth login --region cn`
signs in on the China site and remembers it, so later commands call
`api.meshy.cn` without a flag. `MESHY_REGION=cn` does the same for one command
or for `MESHY_API_KEY`.

**API keys:** get one at <https://www.meshy.ai/developers/keys>. Store it with
`--with-key`, export `MESHY_API_KEY`, or name a dotenv-style file with
`--api-key-file` (only `MESHY_API_KEY` is read from it; nothing is run).
Creative Lab takes an API key only.

**Scopes:** a browser login asks for the OAuth scopes the API commands need,
as the reference of the site it signs in on lists them (the CLI's copy, else
the one this release was built with). The API refuses a command whose scope
the login lacks (`scope_not_granted`, exit 3, with the missing scopes in
`error.details.required_scopes`): run `meshy catalog refresh`, so the
copy has that command, then log in again and approve every permission. An
API key limited to some permissions is refused the same way: use a key that
has them, or give them to this one with **Edit access** in its menu on the
[API Keys page](https://www.meshy.ai/developers/keys). Should the list
grow past the 512 characters the sign-in server keeps, the login asks for the
scopes of the built-in commands and warns which it left out.

**Which credential is used:** the first that is set of `MESHY_API_KEY`,
`--api-key-file`, a host app's credential (`DSH_MESHY_CREDENTIAL`) and the
stored profile (`--profile`, else the active one). The variable comes first on
purpose, so a CI runner is never overridden by a login someone once made on
that machine. `--profile` is refused when a source ahead of it is set, rather
than send the request as another account.

**Whose it is, and the plan:** `auth status` reads only what is stored here,
with no network call, and its `account` is what the site said at login.
`auth whoami` asks the site now, at its OpenID Connect userinfo endpoint, with
the credential a command would use (refreshing a login that is due): the
account id (`sub`), a login's `name` and `email`, and the account's `plan` once
the site reports it. An API key gets the account id and plan alone. A line the
site does not send is left out (`null` in JSON). It spends no credits. A key
restricted to some permissions, or used from an address outside its IP
allowlist, is refused (exit 3) with a hint saying which.

**Profiles:** `auth login --profile work` stores a second login and makes it
the active one; `--profile <name>` picks one for a single command;
`auth status` lists them; `auth logout --profile work` removes one and
`auth logout --all` all of them. Logging out first asks the server to revoke an
OAuth login; when it cannot (no network, the site does not offer it), the login
is still removed here with a `revoke_failed` warning, and it may stay valid on
the server until it expires. An API key stays valid: revoke it in your Meshy
account.

**Where it lives:** `~/.config/meshy/credentials.v2.json` (`MESHY_CONFIG_DIR`
or `MESHY_CREDENTIALS_PATH` move it), the same file meshy-cli 0.8 uses, so a
login made by either works for both. Use 0.8.8 or later alongside 1.0: earlier
0.8 releases refresh an OAuth login on every command, and 0.8.0 refreshes it
outside the lock both share, which can end the login. The key or tokens in it
are encrypted, and the key that opens them is kept by the OS: the Keychain on
macOS, DPAPI on Windows, the Secret Service on a Linux desktop. Where none of
those works (CI, containers, SSH), or with `MESHY_KEYRING=file`, it is a `0600`
`master.key` file beside the credentials. A non-production `MESHY_BASE_URL_V2`
uses `credentials.v2.dev.json` instead, so testing does not touch a production
login, unless `MESHY_CREDENTIALS_PATH` is set: the file it names is used for
every API base, so give a test site a file of its own.

**Host apps:** a host app that keeps the login itself passes it to each command
in `DSH_MESHY_CREDENTIAL` (used as is, never refreshed or stored), with
`DSH_MESHY_REGION` (its site) and `DSH_MESHY_SUBJECT` (the account it belongs
to). A host whose shell cannot write `MESHY_CONFIG_DIR` sets
`DSH_MESHY_STATE_DIR` to a writable directory for the operations journal: a
create sends nothing when its operation cannot be recorded. It is the older
name of `MESHY_STATE_DIR`, which wins when both are set.

**Sandboxed shells:** where a shell cannot write `MESHY_CONFIG_DIR` (an agent's
sandbox that allows writes in the project only), every create stops with exit 11
before it is sent, since its operation cannot be recorded. Give the journal a
directory the shell can write:

```bash
export MESHY_STATE_DIR="$PWD/.meshy"    # the records go to .meshy/operations/
```

Use an absolute path for new creates and keep it the same for their follow-up
commands: a journal knows only the creates recorded in it. Keep any operation
already recorded in another journal on that original journal (run outside the
sandbox when it needs write access): `--operation-id` returns a recorded
outcome, and `meshy operations` finds a record, only in the journal that has
it, so a create repeated with an earlier `--operation-id` under another
`MESHY_STATE_DIR` is sent, and charged, again. The records hold no key; keep
the directory out of version control. Only the journal moves: an OAuth login due
for a refresh still needs to write `MESHY_CONFIG_DIR`. The CLI up to 1.2.0 reads
only `DSH_MESHY_STATE_DIR`, and its error has no hint.

## One model, one command

`make` runs the documented flow as one task, so a caller who wants a model does
not have to pick an endpoint:

```bash
meshy make "a red sports car" -o car.glb   # one textured text-to-3d task
meshy make ./cat.png -o out/cat/           # one textured image-to-3d task
```

The input decides the route: a prompt runs `text-to-3d` in one call, an image
(a local file or an http(s) URL) runs `image-to-3d`, both with 4K PBR textures
and a GLB. There is no other judgement: no route picked from what the prompt or
the image shows, no image step inserted ahead of a prompt. Compose anything
else from the API commands below. `make` has no option for the model: for a
low-poly model, or one to rig or 3D print, use the `create` commands with the
[model guide](https://docs.meshy.ai/en/api/v2/models).

```bash
meshy make "a red sports car" --dry-run            # the request and the estimate, nothing sent
meshy make "a red sports car" --max-credits 25     # refuse to start when over budget
```

All guards run before the task is created. If the wait ends early, the task
keeps running: run the result's `next` commands when they are there, and
otherwise wait for the task as the error's hint says (when `next` is left out
is in [scripting.md](scripting.md)). Running `make` again creates a new task
and pays again.

## API commands

The [Meshy API v2](https://docs.meshy.ai/en/api/) endpoints are commands,
named after their path: the path after `/v2/` is the command, and the method
is the verb. `POST` on a collection is `create`, `GET` is `get` or `list`,
`DELETE` is `delete`. Flags are the request's field names in kebab-case
(`texture_model` is `--texture-model`). `meshy schema` lists the API commands
this run has; an endpoint it does not have is reached with `meshy api`
(below). Creative Lab, which is not part of API v2, has commands of its own.

| Command | API |
|---|---|
| `text-to-3d create` | `POST /v2/text-to-3d` |
| `image-to-3d create` | `POST /v2/image-to-3d` |
| `multi-image-to-3d create` | `POST /v2/multi-image-to-3d` |
| `remesh create`, `convert create`, `resize create`, `uv-unwrap create` | `POST /v2/remesh`, `/v2/convert`, `/v2/resize`, `/v2/uv-unwrap` |
| `retexture create` | `POST /v2/retexture` |
| `rigging create`, `rigging check create` | `POST /v2/rigging`, `/v2/rigging/check` |
| `animations create`, `animations library list` | `POST /v2/animations`, `GET /v2/animations/library` |
| `text-to-motion create` | `POST /v2/text-to-motion` |
| `text-to-image create`, `image-to-image create` | `POST /v2/text-to-image`, `/v2/image-to-image` |
| `print analyze create`, `print repair create`, `print multi-color create`, `print split create` | `POST /v2/print/analyze`, `/repair`, `/multi-color`, `/split` |
| `relief create` | `POST /v2/relief` |
| `tasks get`, `list`, `wait`, `stream`, `delete` | `/v2/tasks` |
| `balance get` | `GET /v2/balance` |
| `usage tasks list` | `GET /v2/usage/tasks` |

```bash
meshy balance get

# text → 3D in one call
meshy text-to-3d create --prompt "a red sports car" --texture-model meshy-7 --wait -o car/

# image → 3D: a textured model names its texture model; --should-texture=false is the mesh only
meshy image-to-3d create --image-url ./cat.png --texture-model meshy-7 --enable-pbr --texture-resolution 4k
meshy image-to-3d create --image-url ./cat.png --should-texture=false

# a game asset at a set face count: a Smart Topology model
meshy image-to-3d create --image-url ./hero.png --ai-model meshy-t2.5 --target-polycount 20000 --texture-model meshy-7

# more files than a GLB
meshy image-to-3d create --image-url ./cat.png --texture-model meshy-7 --target-formats glb,fbx,usdz

# rig a model, then animate it with clips from the library
meshy rigging create --input-task-id <model-task-id> --wait
meshy animations library list --category DailyActions --search wave
meshy animations create --rig-task-id <rig-task-id> --action-id 92 --wait -o out/

# retexture, from a prompt or a reference image
meshy retexture create --input-task-id <id> --texture-model meshy-7 --texture-prompt "weathered bronze"
meshy retexture create --input-task-id <id> --texture-model meshy-n1 --texture-image-url ./front.png

# printing: a printability report, a repair, multi-color, parts
meshy print analyze create --input-task-id <id> --printer-type fdm --intended-print-height-mm 120 --wait
meshy print split create --input-task-id <id> --wait

# a photo → bas-relief model and depth map
meshy relief create --image-url ./photo.jpg --wait -o out/relief/

# images
meshy text-to-image create --ai-model nano-banana-2 --prompt "a leaf" --wait -o leaf.png

# usage records (Studio and Enterprise)
meshy usage tasks list --start-time 2026-12-01T00:00:00Z --page-size 100
```

The flags, their allowed values and their defaults come from the API
reference: `meshy <command> --help` lists them (of a list longer than 15, the
first 8 and how many more there are), and `meshy schema <command>` gives each
one's full description and JSON Schema: every value, the range of a number,
and a default that depends on another flag. Values the CLI does not
know yet are still sent: the API decides. A create sends only the flags you
give, so the API's defaults apply to the rest.

Some creates take one of several inputs: an image or the task that made one, a
model or the task that made one. `meshy schema <command>` lists such flags in
`one_of` (a request needs at least one of each group) and `exclusive` (at most
one). A create that breaks either rule is a usage error (exit 2) before
anything is sent.

`--dry-run` prints the request and sends nothing. The request is checked on
your machine only (required flags, these groups, value types, local files), as
`result.note` says: the API may still refuse it, for example over a value, an
input it cannot read or your plan.

### Where the commands come from

The commands and their flags come from the API reference the docs site
publishes (`https://docs.meshy.ai/api/v2/openapi.json`, or `docs.meshy.cn` on
the China site), so a flag or command the API added works without upgrading
the CLI. The reference decides commands and flags only: requests still go to
the CLI's API base. The hand-written commands (`make`, `doctor`, Creative Lab,
waiting and downloads) and what the CLI adds to the reference (billing, hints,
local files) come with a release.

- **The copy:** the CLI keeps the reference it last fetched under
  `<MESHY_CONFIG_DIR>/catalog/`, one per address. Without a copy, or once it
  is six hours old, a command that sent a request to the API, or
  `meshy schema`, fetches one in the background, without delaying that
  command. A background fetch is not started within 15 minutes of the last
  one that started or ended, so an offline machine is not asked on every run;
  runs that end at the same moment may still each start one.
- **Something new:** a command, or a flag of an API command, that the copy
  lacks makes the CLI fetch the reference once (for up to 5 seconds, and not
  within a minute of the last fetch that ended) before it says it does not
  know it. Give
  such a new flag a value that starts with `-` as `--flag=value`: until the
  copy has the flag, the CLI cannot tell that it takes one.
- **Fallback:** a reference that cannot be fetched, or is not usable (over
  8 MiB, or one the CLI cannot build its commands from), leaves the copy as it
  was; without a usable copy the CLI uses the reference this release was built
  with. An operation of a newer reference that the CLI cannot build keeps its
  built-in command, or is left out when it is new.
- **`meshy catalog status`** says which reference the commands come from
  (`remote`, or `embedded` and why), where it is fetched from and kept, when a
  fetch was last tried and how it went, whether one is due, the commands that
  differ from the built-in ones and what the build left out. It reads no
  network. **`meshy catalog refresh`** fetches the reference now, for up to 30
  seconds.
- **`MESHY_CATALOG=embedded`** keeps to the reference this release was built
  with, for a script or an agent that must see the same commands on every run;
  any other value is a usage error. **`MESHY_SPEC_URL`** fetches the reference
  from another https address, without credentials, a query or a fragment
  (redirects are followed only to such addresses). Every envelope names the
  reference its run used under `meta.catalog`
  ([scripting.md](scripting.md#the-envelope)).

### Create, wait and read

`create` sends one request and returns the task the API accepted, at once.
`--wait` waits for it to reach `SUCCEEDED`, `FAILED` or `CANCELED`, and `-o`
then saves its files. A create is not sent again when its outcome is unknown
(a lost response, a 5xx, a 408 or 499, Ctrl-C while it was in flight): the command says so
(`submission_unknown`, exit 10, or `interrupted`, exit 130) and how to find out
whether the task exists. The one request sent twice is one the API refused
with `401` before acting on it, right after another process refreshed the
stored OAuth login. [scripting.md](scripting.md) has the details.

API v2 tasks of every type are read through `meshy tasks` (Creative Lab tasks
through their own commands):

```bash
meshy tasks get <id>                         # one read; any status exits 0
meshy tasks wait <id> --timeout 3600 -o out/ # until a final status, then save the files
meshy tasks stream <id>                      # the API's progress events as they come
meshy tasks list --type image-to-3d --page-size 20
meshy tasks delete <id>
```

Waiting follows the API's `Retry-After`. A read that fails with a `429`, a
`5xx`, a read timeout or a dropped connection is retried at the next poll; a
`401` or `404` ends the wait. `--timeout` defaults to 600 seconds; the API
advises allowing up to 60 minutes. When it runs out the task keeps running,
the command exits 8, and `tasks wait <id>` picks it up again.

While a command waits, stderr says how the task moves: text in `pretty`, and
otherwise a JSON line with the task's id as soon as a create or `make` is
accepted, then one for each new status. If the command is killed before it
prints its result, take the id from there or from `meshy operations list`, and
wait with `meshy tasks wait <id>` rather than creating again
([scripting.md](scripting.md#create-wait-and-money) has the lines).

Deleting is permanent. A `PENDING` task is deleted and refunded; an
`IN_PROGRESS` task cannot be deleted (exit 14): wait for it, then delete it.

`meshy tasks list` returns tasks created with the API, on v1 or v2, newest
first; `--page-num` pages on while `has_more` is `true`. `--type` takes the
task's `type`, which is the command name for most tasks; the others are `rig`
(rigging), `rig-check`, `animate` (animations), `print-analyze`,
`print-repair`, `print-multi-color` and `print-split`, and text-to-3d's
`text-to-3d-preview` and `text-to-3d-refine`. The CLI sends a value it does not
know with a warning, and the API refuses it.

### Creative Lab

Physical products from a photo: `figure`, `vinyl-figure`, `brick-figure`,
`keycap`, `fidget-pixel`, `lamp`, `keychain` and `fridge-magnet` in two stages
(`prototype`, then `build` from a SUCCEEDED prototype made through the API with
the same key), and `fidget-collapsible` in one. Each stage has `create`, `get`,
`list`, `wait`, `download` and `delete` (which cancels the task). Creative Lab
takes an API key only.

```bash
meshy creative-lab figure prototype create --image-url ./photo.png --wait
meshy creative-lab figure build create --input-task-id <prototype-id> --wait -o figure/
meshy creative-lab lamp build create --input-task-id <id> --model-format zip --options '{"diameter_mm":180}'
meshy creative-lab fidget-collapsible create --image-url ./photo.png --wait
```

`--help` on a stage's `create` lists that product's options.

### Anything else

`meshy api` sends one request as written, with the credential in effect: for an
endpoint or a field the CLI does not have yet. A `2xx` response is in the
envelope's `result.http_status` and `result.body`; any other fails like every
command, with the status in `error.http_status` and the API's error code in
`error.details`.

```bash
meshy api GET '/v2/tasks?page_size=5&sort_by=-created_at'
meshy api POST /v2/remesh --data '{"input_task_id":"…","target_polycount":30000}'
```

It checks that the path is a v2 path and that `--data` is JSON, but not the
request against the API's schema. It keeps no journal and takes no
`--operation-id`, so do not use it for a paid create that a script may run
again. A `POST` whose outcome is unknown is not sent again: it fails with
`error.recovery.action: reconcile` (exit 10, or 130 after Ctrl-C), and the hint
says how to look for its task. As with a create, the one request sent twice is
one refused with `401` right after another process refreshed the stored
login.

## Media inputs

Flags that take an image, a model or a video (`--image-url`, `--image-urls`,
`--texture-image-url`, `--model-url`, `--video-url`, …) take an http(s) URL, a
`data:` URI or a local file path. A local file is sent inline as a `data:`
URI; `--dry-run` shows a placeholder naming the file. `meshy schema
<command>` gives each flag's full description, with the formats and sizes the
API takes. A local file over the API's limit is a usage error (exit 2) before
it is read:

| File | Largest local file | Larger |
|---|---|---|
| model | 100 MB | give a public http(s) URL: the API takes a file of up to 400 MB that way |
| image | 20 MB | make it smaller: the limit is the same for a URL |
| video | 200 MB | make it shorter or smaller: the limit is the same for a URL |

Sending a file inline takes about six times its size in memory, about 1.2 GB
for a 200 MB video; on a machine with little memory, give a large file's URL
too.

## Saving files

`-o` on `create --wait`, `tasks get`, `tasks wait`, `tasks stream` and `make`
saves the files of a SUCCEEDED task; `meshy download <id>` does the same for a
task that already finished.

```bash
meshy download <id> --list                       # every file of the task, with its key
meshy download <id> -o out/                      # the default set, with a meta.json sidecar
meshy download <id> -o car.glb                   # one file, picked by its extension
meshy download <id> -o out/ --asset model_urls.fbx
meshy download <id> -o out/ --all                # every file the task has
```

- **The default set** is every model format the task produced, the primary
  preview, generated images, the depth map, motion clips and other results,
  and the GLB of a rig or animation. `--all` adds the rest; `--asset <key>`
  picks files (an OBJ comes with its MTL and textures).
- **A low-poly model** (`--add-low-poly` on text-to-3d, image-to-3d and
  multi-image-to-3d) is in the default set, as `model.low_poly.<format>`. A
  file path such as `-o car.glb` picks the detailed model; the low-poly one
  only by its key, `--asset low_poly.model_urls.glb`.
- **Nothing is overwritten**, except the files an earlier download of the same
  task saved there: the sidecar (`meta.json`, or `<name>_meta.json` beside one
  file) records them, so running the same download again replaces them and
  fetches the rest. Anything else in the way stops the download (exit 11).
- **`--workspace <dir>`** confines the files the command saves to that
  directory (the configuration directory, with the credentials and the
  operations journal, is not affected).
- Files are fetched from the links in the task, without any Meshy credential.
  A failed transfer keeps the files already saved and exits with the file
  host's error class (7 network, 5 not found, 4 a link that expired).
- **A task that comes without links to its files** (one made in a Meshy
  connector, or a model made on a Free plan, for example) has them handed
  out by the API one at a time, each counted as a download on the account's
  plan, as one from the Meshy website is. A login asks for the link of each
  file it saves: `-o out/` saves the GLB with the preview, `-o car.fbx` or
  `--asset model_urls.fbx` another format. `--list` and `--all` know only the
  files that came with links. A format the API sends as a ZIP of the model
  and the files it needs is saved as `<name>.<format>.zip`. When the plan
  does not download the file (on a Free plan, a model's files may need a
  paid plan or extra downloads), the command exits 9
  (`error.details.code: plan_upgrade_required`) and the task stays; an API
  key cannot ask, and exits 1 with nothing saved.

## Local helpers

These need no credential and send nothing.

```bash
meshy view ./model.glb                               # an interactive viewer in the browser, served on 127.0.0.1
meshy inspect faces --model ./model.glb --max-faces 300000   # pass (0), fail (12) or unknown (13)
meshy inspect model ./model.glb                      # size, lowest point, faces, texture sizes, rig and clips
meshy mesh prepare-print ./model.obj --height-mm 75  # Y-up to Z-up, scaled, on the bed: model.print.obj
meshy slicer detect
meshy slicer open --slicer orca-slicer --file ./model.stl
meshy operations list                                # the local journal of creates
```

`inspect faces` also judges a task, by its `output.face_count`: `--task-id`
reads it from the API (a credential and one request), `--task-json` from a
saved file. `--max-faces` counts triangles, and a quad mesh's count is of
quads, each two triangles. The result's `face_count_unit` is `triangles` when
the request named `"topology": "triangle"`. Otherwise, and for every
text-to-3d refine (it keeps its preview's mesh), it is `quads_or_triangles`:
the count passes only when twice it is within the limit, and is unknown when
only the count itself is. Measure the downloaded GLB with `--model` for an
exact answer.

`inspect model` reads `.glb`, `.gltf`, `.obj` and `.stl` (not FBX) and
reports the numbers a delivery is checked against: the bounding box in
metres with +Y up for glTF (OBJ and STL define no unit or up axis), the
lowest point, triangles, every texture's pixel size, skins, joints, and each
animation's name and duration. It never judges them; compare them with the
request ([Measuring a model](scripting.md#measuring-a-model)).

`meshy doctor` checks the configuration directory, the credential, the key
store and the API base, and names the AI agent API requests will name (see
`MESHY_CLI_AGENT`); `--check-api` also reads the API's sign-in metadata and
the balance (free).

## Agent skills

The CLI carries an agent skill, `meshy-cli`, that teaches an AI agent to run
it: installing it, signing in, reading the envelope and the exit codes,
looking commands up, credits, waiting, downloading and recovering. The 3D
skills in [meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent) build
on it.

```bash
npx meshy-cli@latest install            # this CLI with npm, then every skill
meshy skills install                    # the skills alone
meshy skills install --cli-skill-only   # the meshy-cli skill alone
meshy skills list                       # the skills this binary carries
meshy skills read meshy-cli             # its SKILL.md; meshy-cli/references/auth.md for a reference
```

`install` and `skills install` put the skills into skill directories in
your home directory with the open skills installer (`npx skills`, which needs
Node.js 22.20 or later and Git on `PATH`, since it clones the repositories): `meshy-cli` from this release's tag on GitHub, and
the 3D skills from meshy-3d-agent. The installer picks the agents: the one it
runs in, else those it finds on this machine, either way with the agents
that read the shared global skills directory; when it finds none, every agent
it supports that has a global skills directory. A repository whose skills are installed
already is left alone. `npx skills update -g` updates the 3D skills; the
`meshy-cli` skill stays at the release it came from, and to bring it to this
one, run the `command` of its source in the result, which installs from this
release's tag over it:
`npx --yes skills@1 add https://github.com/meshy-dev/meshy-cli/tree/v<version>/skills/meshy-cli -g -y`.
An install that fails prints the command that does it by hand; when what npm
has installed cannot be told, the CLI step installs nothing and says what to
check instead.

Started through npm (`npx meshy-cli@latest install`), `install` first
installs this version of the CLI with npm, unless it or a later one is
installed already as `meshy-cli` or `@meshy-ai/cli`; a binary from a release
archive skips that step. It never uses `sudo`. `npm install` itself installs
no skill.

`skills list` and `skills read` read the copy in the binary, written for its
version, and need no network: an agent without the skill installed reads it
this way.

## Global flags

| Flag | Purpose |
|---|---|
| `--format json\|pretty\|ndjson` | stdout rendering; `pretty` on a terminal, `json` everywhere else |
| `--profile <name>` | the stored profile to use (default: the active one) |
| `--api-key-file <path>` | read `MESHY_API_KEY` from this dotenv-style file |
| `--base-url-v2 <url>` | the v2 API base, in place of `MESHY_BASE_URL_V2` (which it overrides), with the same effect on the credentials file |
| `--workspace <dir>` | confine the files a command saves to this directory (not the configuration directory) |
| `--debug` | log debug details to stderr |
| `--no-update-check` | do not check npm for a newer release |
| `-V`, `--version` | print the version |

## Environment variables

| Variable | Default |
|---|---|
| `MESHY_API_KEY` | unset: an API key, used ahead of any stored login |
| `MESHY_REGION` | the stored login's site, else `global`; `cn` is the China site |
| `MESHY_BASE_URL_V2` | `https://api.meshy.ai/openapi/v2` (`https://api.meshy.cn/openapi/v2` for `cn`); `--base-url-v2` overrides it |
| `MESHY_CONFIG_DIR` | `~/.config/meshy`: credentials, the operations journal (unless `MESHY_STATE_DIR` or its `DSH_MESHY_STATE_DIR` alias names another directory), the update check, the copy of the API reference |
| `MESHY_STATE_DIR` | unset: the directory whose `operations/` holds the operations journal, in place of `MESHY_CONFIG_DIR`; `DSH_MESHY_STATE_DIR`, its alias, is read when it is unset |
| `MESHY_CREDENTIALS_PATH` | `<MESHY_CONFIG_DIR>/credentials.v2.json` (`credentials.v2.dev.json` for a non-production API base); when set, used for every API base |
| `MESHY_KEYRING` | unset: the OS key store; `file` keeps the key in a `0600` file |
| `MESHY_CLI_NO_BROWSER` | unset; any value: `auth login` and `view` never open a browser |
| `MESHY_CONNECT_TIMEOUT_MS` | `10000` |
| `MESHY_READ_TIMEOUT_MS` | `120000`, for a whole request, the response body included |
| `HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY` | unset; when set, every request goes through the proxy, as 0.8 does, and this machine (`localhost`, `127.0.0.0/8`, `::1`) is always reached directly |
| `MESHY_CATALOG` | unset: the API commands follow the reference the docs site publishes; `embedded` keeps to the one this release was built with |
| `MESHY_SPEC_URL` | `https://docs.meshy.ai/api/v2/openapi.json` (`https://docs.meshy.cn/api/v2/openapi.json` for `cn`); an https URL without credentials, a query or a fragment |
| `MESHY_CLI_NO_UPDATE_NOTIFIER` | unset; any value turns the update check off |
| `MESHY_CLI_CLIENT` | unset: a tool that runs meshy-cli for its users names itself here (for example `meshy-dcc/0.2.2 (blender)`); appended to the User-Agent of API, sign-in and download requests (not of the update check). Inside DeepSeek Harness (`DSH_SHELL=1`) it defaults to `dsh` |
| `MESHY_CLI_AGENT` | unset: the AI agent running meshy-cli is detected from the variables it sets on its commands (Cursor, Claude Code, Codex, Copilot, Gemini CLI, Kiro CLI, OpenCode, Hermes, DeepSeek Harness, Cline, Roo Code, or any agent that sets `AI_AGENT`) and named in the User-Agent of API requests to Meshy (`meshy.ai`, `meshy.cn`) as `; agent <id>[/<surface>]` inside the parentheses; requests anywhere else, sign-in, downloads and the fetch of the API reference leave it out. Set a name (`grok-bot`, `claude-code/desktop`: lowercase letters, digits, `.` and `-`, each part starting with a letter or digit, the name at most 32 characters and the surface at most 16) to name it yourself, or `none` to leave it out. `meshy doctor` shows what was detected and from which variable |
| `DSH_MESHY_CREDENTIAL`, `DSH_MESHY_REGION`, `DSH_MESHY_SUBJECT`, `DSH_MESHY_STATE_DIR` | set by a host app (see Log in) |

## Update notifications

Installed from npm, a command run at a terminal reads a cached answer from npm
and, when there is a newer release, says so on stderr, with the
`npm install` command for the package it came from (`meshy-cli` or
`@meshy-ai/cli`). npm is
asked at most once a day, by a background process that a command calling the
API starts (a dry run and the local commands, such as `doctor`, start none),
so a slow registry never delays a command. CI (`CI`, `GITHUB_ACTIONS`,
`BUILD_NUMBER`, `RUN_ID`), `--no-update-check` and
`MESHY_CLI_NO_UPDATE_NOTIFIER` turn it off. The check looks at the `latest`
release only: a prerelease (the `next` tag) is never announced, and an
installed prerelease is told of its release like any newer one, on a run after
that check has seen it.
