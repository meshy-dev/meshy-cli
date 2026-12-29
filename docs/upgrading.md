# Upgrading from 0.8 to 1.0

meshy-cli 1.0 is a rewrite in Go that calls the Meshy API v2. The commands
follow the v2 API, so scripts and agent skills written for 0.8 need changes.
Your login does not: 1.0 reads and writes the same credentials file.

```bash
npm i -g meshy-cli           # 1.0
npm i -g meshy-cli@0.8       # back to 0.8
```

Installed as `@meshy-ai/cli`? Use that name the same way
(`npm i -g @meshy-ai/cli`, `@0.8` to go back). The two packages share
the `meshy` command, so to switch names, `npm uninstall -g` the one you have
first.

## What stays the same

- **Logins and keys.** `~/.config/meshy/credentials.v2.json` and its
  encryption are shared, so a login made with 0.8 works in 1.0 and the other
  way round. Run 0.8.8 or later if you use both at the same time: earlier 0.8
  releases refresh an OAuth login on every command, and 0.8.0 refreshes it
  outside the lock both share, which can end the login. `MESHY_API_KEY`,
  `--api-key-file`, `--profile`, `MESHY_REGION` and `auth login --region cn`
  work as before.
- **Output.** A command's result is `pretty` on a terminal and JSON everywhere
  else; help (`--help`, `meshy help …`, a command group run alone such as
  `meshy auth`) and `--version` are plain text. The envelope keeps its six
  keys (`schema_version`, `command`, `ok`, `result`, `error`, `warnings`)
  and adds `meta`, which names the API reference the commands came from;
  `schema_version` is now `meshy.cli/v2` (it was `meshy.cli/v1`), so a
  script that compares it with the old value needs the new one. Stdout is
  only the result. The exit-code table is unchanged, and `error.code` uses
  the same names.
- **A create is not sent again when its outcome is unknown.**
  `--operation-id`, `meshy operations` and `submission_unknown` (exit 10) work
  as before, on the commands' own `create`, and `meshy operations list` and
  `show` read what 0.8 recorded. A 1.0 create does not replay an operation id
  0.8 recorded: it refuses it (`operation_conflict`, exit 2) with no
  `error.recovery`, so its advice to use a new id holds only for a new
  request. Before a script submits again, read the record with
  `meshy operations show <id>`. Its `resource` says where the task is: a
  Creative Lab stage (`creative-lab.figure.prototype` is
  `meshy creative-lab figure prototype`), or `meshy tasks` for any other.
  `accepted`: wait for its `task_id` there (`meshy tasks wait <task-id>`,
  `meshy creative-lab figure prototype wait <task-id>`). `unknown`: with the
  credential that sent it, page back through that place's `list` past the
  record's `started_at` and resolve the record as
  [scripting.md](scripting.md#create-wait-and-money) says (`--task-id` when
  found; `--not-created` only after a second look minutes later, which lets
  the same id submit again). Until then, do not submit again.
- **Local tools.** `make`, `view`, `inspect faces`, `mesh prepare-print`,
  `slicer`, `doctor`, `api`, `--workspace` (it confines the files a command
  saves, not the configuration directory) and the proxy variables
  (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`). `download` changed: see the
  tables below.

## Install

- The npm package holds a small launcher; the `meshy` binary comes from a
  package for your platform (`@meshy-ai/cli-<platform>-<arch>`), which npm
  installs as an optional dependency. Installing with `--omit=optional` (or
  `omit=optional` in `.npmrc`) leaves the binary out.
- The package has no JavaScript API: `require('meshy-cli')` no longer finds
  anything. Run the `meshy` command.
- The agent skill is no longer in the npm package. Meshy's agent skills are in
  [meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent): its 1.x
  releases are written for meshy-cli 1.x (1.0.1 or later) and install it, and
  its 0.9.x releases are for 0.8. Upgrade the CLI first, then the skills.

## Commands

API commands are named after the v2 API path: the path is the command, and the
method is the verb (`POST /v2/print/analyze` is `meshy print analyze create`).
`meshy schema` lists them, and `meshy schema <command>` shows one in full.

| 0.8 | 1.0 |
|---|---|
| `meshy balance` | `meshy balance get` |
| `meshy <resource> create …` (waits) | `meshy <resource> create … --wait` |
| `meshy <resource> create … --async` | `meshy <resource> create …` (returns at once) |
| `meshy <resource> get <id>`, `wait`, `stream` | `meshy tasks get <id>`, `wait`, `stream` |
| `meshy <resource> list` | `meshy tasks list --type <type>`: the type is the resource name, except the ones below |
| `meshy rigging list` | `meshy tasks list --type rig` |
| `meshy animate list` | `meshy tasks list --type animate` |
| `meshy analyze-printability list` | `meshy tasks list --type print-analyze` |
| `meshy repair-printability list` | `meshy tasks list --type print-repair` |
| `meshy multi-color-print list` | `meshy tasks list --type print-multi-color` |
| `meshy auto-split list` | `meshy tasks list --type print-split` |
| `meshy <resource> delete <id>`, `meshy delete <id>` | `meshy tasks delete <id>` |
| `meshy analyze-printability create` | `meshy print analyze create` |
| `meshy repair-printability create` | `meshy print repair create` |
| `meshy multi-color-print create` | `meshy print multi-color create` |
| `meshy auto-split create` | `meshy print split create` |
| `meshy animate create` | `meshy animations create` |
| `meshy animation-catalog list` | `meshy animations library list` |
| `meshy usage tasks` | `meshy usage tasks list` |
| `meshy resources` | `meshy schema` |
| `meshy download --resource <r> --task-id <id> …` | `meshy download <id> …` (with `-o` or `--list`) |
| `meshy download --task-json <file>`, `--url <url>` | not available: download by task id, which reads the task with your credential, or fetch the link yourself |
| `meshy creative-lab <product> <stage> stream <id>` | `meshy creative-lab <product> <stage> wait <id>` |
| `meshy auth list` | `meshy auth status` (lists the stored profiles) |
| `meshy auth use <name>` | `--profile <name>` on a command, or `meshy auth login --profile <name>` |
| `meshy showcases list` | not available: the endpoint is in API v1 only |

Creative Lab keeps its commands (`meshy creative-lab <product> prototype|build
create|get|list|wait|download|delete`) and still takes an API key only. It is
not part of API v2, so `meshy tasks` does not read its tasks.

A downloaded OBJ still comes with its MTL and textures, and the MTL is not
rewritten: a texture is saved under the name the server gives it when that is
a plain image file name no other texture has (otherwise under a name of the
CLI's own, which the MTL may not use). `result.downloads.material_links`,
`result.downloads.files[].relinked` and the `material_reference_unresolved`
warning are gone.

## Flags

**A create sends only the flags you give.** 0.8 filled in some values of its
own; 1.0 leaves them to the API's defaults, which differ. For image-to-3d and
multi-image-to-3d, 0.8 sent `texture_model` `meshy-7`, PBR maps and a 4K
texture; with 1.0, a textured model needs `--texture-model` (the API refuses
the request without it), and PBR maps (`--enable-pbr`) and 4K
(`--texture-resolution 4k`) are asked for. `make` still sends `meshy-7`, PBR
and 4K. `--dry-run` shows the request a create would send.

**Booleans are switches.** `--enable-pbr` turns a field on and
`--should-texture=false` turns it off; `--should-texture false` is a usage
error (exit 2).

**The API checks media URLs.** Before a paid create, 0.8 requested each
http(s) media URL and checked each data URI, and stopped with a usage error
(exit 2) when one could not be used. 1.0 sends URLs and data URIs as given,
and the API checks them. For example, an `image-to-3d create` whose
`--image-url` the API cannot download is refused with HTTP 400 (`validation`,
exit 4, `input_download_failed` in `error.details.code`): no task is created
and nothing is charged. Other inputs may not fail that early, and one the
request does not use (a texture URL with `--should-texture=false`) is not
checked at all, so read the exit code and the task's status. A local file is
still read and sent inline.

| 0.8 | 1.0 |
|---|---|
| `--async` | the default; `--wait` waits |
| `--api-key <key>` | `MESHY_API_KEY`, or `--api-key-file <file>` |
| `--json` | `--format json` |
| `--data <json>` on `create` | the command's flags, which keep the journal and `--operation-id`. `meshy api POST /v2/<path> --data <json>` sends a body as written, without them: not for a paid create a script may run again |
| `--save-json <file>` on tasks | gone. `--format json` prints the whole envelope; the task is `result.task`. A shell redirect replaces an existing file even when the command fails, which `--save-json` refused to do: redirect into a new file and check the exit code before using it |
| `--include-raw` | not needed: `result.task` is the task as the API sent it |
| `--all-assets` | `meshy download <id> --all -o <dir>` |
| `--page` | `--page-num` |
| `-v`, `--verbose`, `--log-level` | `--debug` |
| `--base-url-v1`, `--base-url-creative-lab` | `--base-url-v2` or `MESHY_BASE_URL_V2`, the one base the API requests go to; Creative Lab is reached beside it (`…/openapi/creative-lab/…` on the same host), so a separate Creative Lab host is not possible. A non-production base keeps its login in `credentials.v2.dev.json`, unless `MESHY_CREDENTIALS_PATH` names one file for every base |
| `auth login --port`, `--device`, `--manual`, `--no-wait` | not needed: sign-in uses a device code (below) |
| `auth status --offline` | not needed: `auth status` reads only, and never refreshes a login |
| `download --resource`, `--task-id` | `meshy download <id>` |
| `download --model-format`, `--kind`, `--output-dir`, `--output` | `--asset <key>` (keys from `--list`), `--all`, `-o` |
| `download --overwrite` | not available: an existing file is replaced only when the sidecar there says an earlier download of the same task saved it |
| `inspect faces --resource` | `--task-id` alone |
| `doctor --check-slicers` | `meshy slicer detect` |
| `animate create --post-process-operation`, `--post-process-fps` | `animations create --post-process <json>` |
| `make --async` | not available: `make` waits for its task (`--timeout`, default 600 seconds). To submit and return, run the create `make` would run (`make --dry-run` names it and prints its request) without `--wait` |
| `make --stop-after-first` | not needed: `make` runs one task |
| `text-to-3d create --mode preview\|refine` | leave `--mode` out for one call; the API stops taking `mode` on 2027-03-15 |

## Signing in

`meshy auth login` now uses a device code: it prints a link and a code and
waits while you approve the code in any browser, on any machine. A terminal
also opens the link (`MESHY_CLI_NO_BROWSER=1` to never). Nothing listens on a
local port, so it works the same over SSH, in CI and in an agent's shell.
`meshy auth logout` now asks the server to revoke an OAuth login before it
removes it from this machine. When that fails (no network, the site does not
offer it), the login is still removed here with a `revoke_failed` warning, and
it may stay valid on the server until it expires. An API key stays valid:
revoke it in your Meshy account.

## What API v2 changes

0.8 calls API v1 (text-to-3d excepted). 1.0 calls v2 (and Creative Lab, which
has no v2), so these follow:

- **A create returns the task.** Without `--wait`, `result.task` is the API's
  response as it was sent: the new task, with the status the API gave it
  (usually `PENDING`; a print analysis the API has already made for that model
  can come back `SUCCEEDED`), or, from a text-to-3d create, possibly only
  `{"result": "<id>"}`. With `--wait` it is the task as the wait last read it.
  A replay of a recorded `--operation-id` never sends the create again:
  without `--wait` it has `result.task: null`; with `--wait` it waits for the
  recorded task and `result.task` is the task it read. Read the id from
  `result.submission.task_id`, which every accepted create has.
- **One task object.** A task the CLI reads (`tasks get`, `wait`) is the v2
  task as the API sends it:
  `id`, `type`, `status`, `progress`, `input` (the request echoed) and
  `output`, which holds what used to sit at the top level under the same names
  (`output.model_urls`, `output.thumbnail_url`, `output.printability`, …).
  0.8's own fields (`task_id`, `resource`, a normalized `face_count`) are gone.
- **Lists** are `{"data": [...], "has_more": ...}`: read `result.data`.
  There is no total count; ask for the next page while `has_more` is `true`.
- **Errors.** `error.code` keeps the CLI's names, so exit codes do not change,
  except a `403`'s, which goes by what the API refused
  ([exit codes](scripting.md#exit-codes)); the API's own code (such as `parameter_invalid_value`) is in
  `error.details`.
- **Fewer files by default.** Leaving out `--target-formats` gives a GLB only
  on image-to-3d, multi-image-to-3d, retexture, remesh, relief and print split
  (which always returns a GLB, plus the formats you ask for). Text-to-3d still
  makes every format but 3MF, `convert` needs `--target-formats`, and
  multi-color print makes a 3MF. Ask for `--target-formats glb,fbx` (and so
  on) when you need more.
- **A textured model names its texture model.** `--texture-model` (`meshy-7`,
  `meshy-n1`, `meshy-6-lite`) is required for a textured image-to-3d,
  multi-image-to-3d, text-to-3d (one call) or retexture task.
- **Renamed and removed parameters.** Flags are the v2 field names:
  - image-to-3d: `--model-type smart-topology` is
    `--ai-model meshy-t2.5` (or `meshy-t2`) with `--target-polycount`. v2 also
    dropped `surface_mode`, `symmetry_mode`, `is_a_t_pose` (use
    `--pose-mode`), `hd_texture` and `alpha_thumbnail`.
  - remesh: `--alpha-thumbnail` is gone, and v2 dropped `auto_size`,
    `origin_at`, `resize_height`, `resize_longest_side` and
    `convert_format_only`: use `meshy resize create` and
    `meshy convert create`.
  - retexture: `--text-style-prompt` is `--texture-prompt`,
    `--image-style-url` is `--texture-image-url`, and `--ai-model` is
    `--texture-model`; `--alpha-thumbnail` is gone, and v2 dropped `art_style`
    and `hd_texture`. `--enable-original-uv true` is `--uv-mode preserve`
    (which fails when the model's UVs are too small to use) and `false` is
    `--uv-mode regenerate`. Left out, 0.8 made new UVs; v2's default, `auto`,
    keeps the model's UVs when they are usable: pass `--uv-mode regenerate`
    for the old result.
  - rigging: `--texture-image-url` is gone.
  - text-to-image, image-to-image: `--remove-background` is
    `--background transparent|opaque` (default `transparent`).
  - print repair: `--alpha-thumbnail` is gone.
- **Unknown fields are refused.** The API answers `400`
  (`parameter_unknown`) to a field it does not know. The CLI's flags only send
  v2 fields; a body you send with `meshy api` must use them too.
- **Tasks from 0.8 can be read.** `meshy tasks get` and `meshy tasks list`
  return tasks created on v1, so a task id from 0.8 still works with
  `meshy tasks wait` and `meshy download`. Creative Lab tasks are read with
  `meshy creative-lab <product> <stage> get`, as before.

The v2 API reference is at <https://docs.meshy.ai/en/api/>, and Meshy's
migration guide at <https://docs.meshy.ai/en/api/migrate-to-v2>.

## Known limitations

- These variables are not read: `MESHY_BASE_URL_V1`,
  `MESHY_BASE_URL_CREATIVE_LAB`, `MESHY_OAUTH_AUTHORIZE_URL`,
  `MESHY_POLL_INTERVAL_MS` (waits follow the API's `Retry-After`) and
  `MESHY_LOG_LEVEL` (`--debug` instead).
