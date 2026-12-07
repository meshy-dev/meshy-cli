# Upgrading from 0.8 to 1.0

meshy-cli 1.0 is a rewrite in Go that calls the Meshy API v2. The commands
follow the v2 API, so scripts and agent skills written for 0.8 need changes.
Your login does not: 1.0 reads and writes the same credentials file.

```bash
npm i -g meshy-cli@next      # the 1.0 beta
npm i -g meshy-cli@latest    # back to 0.8
```

## What stays the same

- **Logins and keys.** `~/.config/meshy/credentials.v2.json` and its
  encryption are shared, so a login made with 0.8 works in 1.0 and the other
  way round. Run 0.8.8 or later if you use both at the same time: earlier 0.8
  releases refresh an OAuth login on every command, and 0.8.0 refreshes it
  outside the lock both share, which can end the login. `MESHY_API_KEY`,
  `--api-key-file`, `--profile`, `MESHY_REGION` and `auth login --region cn`
  work as before.
- **Output.** `pretty` on a terminal, JSON everywhere else; the envelope keeps
  its six keys (`schema_version`, `command`, `ok`, `result`, `error`,
  `warnings`); stdout is only the result. The exit-code table is unchanged,
  and `error.code` uses the same names.
- **Creates are sent once.** A create is never retried; `--operation-id`,
  `meshy operations` and `submission_unknown` (exit 10) work as before.
- **Local tools.** `make`, `download`, `view`, `inspect faces`,
  `mesh prepare-print`, `slicer`, `doctor`, `api`, `--workspace` and the proxy
  variables (`HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY`).

## Install

- The npm package holds a small launcher; the `meshy` binary comes from a
  package for your platform (`@meshy-ai/cli-<platform>-<arch>`), which npm
  installs as an optional dependency. Installing with `--omit=optional` (or
  `omit=optional` in `.npmrc`) leaves the binary out.
- The package has no JavaScript API: `require('meshy-cli')` no longer finds
  anything. Run the `meshy` command.
- The agent skill is no longer in the npm package. It lives in
  [meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent).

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
| `meshy <resource> list` | `meshy tasks list --type <type>` |
| `meshy <resource> delete <id>`, `meshy delete <id>` | `meshy tasks delete <id>` |
| `meshy analyze-printability create` | `meshy print analyze create` |
| `meshy repair-printability create` | `meshy print repair create` |
| `meshy multi-color-print create` | `meshy print multi-color create` |
| `meshy auto-split create` | `meshy print split create` |
| `meshy animate create` | `meshy animations create` |
| `meshy animation-catalog list` | `meshy animations library list` |
| `meshy usage tasks` | `meshy usage tasks list` |
| `meshy resources` | `meshy schema` |
| `meshy download --resource <r> --task-id <id> …` | `meshy download <id> …` |
| `meshy creative-lab <product> <stage> stream <id>` | `meshy creative-lab <product> <stage> wait <id>` |
| `meshy auth list` | `meshy auth status` (lists the stored profiles) |
| `meshy auth use <name>` | `--profile <name>` on a command, or `meshy auth login --profile <name>` |
| `meshy showcases list` | not available: the endpoint is in API v1 only |

Creative Lab keeps its commands (`meshy creative-lab <product> prototype|build
create|get|list|wait|download|delete`) and still takes an API key only.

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

| 0.8 | 1.0 |
|---|---|
| `--async` | the default; `--wait` waits |
| `--api-key <key>` | `MESHY_API_KEY`, or `--api-key-file <file>` |
| `--json` | `--format json` |
| `--data <json>` on `create` | the command's flags; `meshy api POST /v2/<path> --data <json>` sends a body as written |
| `--save-json <file>` on tasks | `--format json > file` (the task is `result.task`) |
| `--include-raw` | not needed: `result.task` is the task as the API sent it |
| `--all-assets` | `meshy download <id> --all -o <dir>` |
| `--page` | `--page-num` |
| `-v`, `--verbose`, `--log-level` | `--debug` |
| `--base-url-v1`, `--base-url-v2`, `--base-url-creative-lab` | `MESHY_BASE_URL_V2` |
| `auth login --port`, `--device`, `--manual`, `--no-wait` | not needed: sign-in uses a device code (below) |
| `auth status --offline` | not needed: `auth status` reads only, and never refreshes a login |
| `download --resource`, `--task-id`, `--task-json`, `--url` | `meshy download <id>`, which reads the task |
| `download --model-format`, `--kind`, `--output-dir`, `--output`, `--overwrite` | `--asset <key>` (keys from `--list`), `--all`, `-o` |
| `inspect faces --resource` | `--task-id` alone |
| `doctor --check-slicers` | `meshy slicer detect` |
| `animate create --post-process-operation`, `--post-process-fps` | `animations create --post-process <json>` |
| `make --async`, `make --stop-after-first` | not needed: `make` runs one task |
| `text-to-3d create --mode preview\|refine` | leave `--mode` out for one call; the API stops taking `mode` on 2027-03-15 |

## Signing in

`meshy auth login` now uses a device code: it prints a link and a code and
waits while you approve the code in any browser, on any machine. A terminal
also opens the link (`MESHY_CLI_NO_BROWSER=1` to never). Nothing listens on a
local port, so it works the same over SSH, in CI and in an agent's shell.
`meshy auth logout` also revokes an OAuth login on the server before it
removes it from this machine.

## What API v2 changes

0.8 calls API v1 (text-to-3d excepted). 1.0 calls v2 only, so these follow:

- **A create returns the task.** `result.task` is the new task (`PENDING`);
  its id is `result.task.id` and `result.submission.task_id`.
- **One task object.** `result.task` is the v2 task as the API sends it:
  `id`, `type`, `status`, `progress`, `input` (the request echoed) and
  `output`, which holds what used to sit at the top level under the same names
  (`output.model_urls`, `output.thumbnail_url`, `output.printability`, …).
  0.8's own fields (`task_id`, `resource`, a normalized `face_count`) are gone.
- **Lists** are `{"data": [...], "has_more": ...}`: read `result.data`.
  There is no total count; ask for the next page while `has_more` is `true`.
- **Errors.** `error.code` keeps the CLI's names, so exit codes do not change;
  the API's own code (such as `parameter_invalid_value`) is in
  `error.details`.
- **Fewer files by default.** Leaving out `--target-formats` gives a GLB only,
  except on text-to-3d, which still makes every format but 3MF. Ask for
  `--target-formats glb,fbx` (and so on) when you need more.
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
    `--image-style-url` is `--texture-image-url`, `--enable-original-uv` is
    `--uv-mode`, and `--ai-model` is `--texture-model`; `--alpha-thumbnail`
    is gone, and v2 dropped `art_style` and `hd_texture`.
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

## Not in this beta

- The User-Agent does not name the AI agent or the tool running the CLI yet:
  `MESHY_CLI_AGENT` and `MESHY_CLI_CLIENT` are not read.
- These variables are not read: `MESHY_BASE_URL_V1`,
  `MESHY_BASE_URL_CREATIVE_LAB`, `MESHY_OAUTH_AUTHORIZE_URL`,
  `MESHY_POLL_INTERVAL_MS` (waits follow the API's `Retry-After`) and
  `MESHY_LOG_LEVEL` (`--debug` instead).
