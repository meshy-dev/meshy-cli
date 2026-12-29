# meshy-cli for scripts and agents

The rule: **a terminal gets a readable view of a result, everything else gets
JSON.** An untyped `--format` is `pretty` when stdout is a terminal and `json`
otherwise, so a pipe, a redirect, `$(...)`, CI and every agent subprocess read
JSON without asking. Say it anyway (`--format json`) and the shape is yours however
you are spawned. Progress and prose go to stderr; stdout is only the result.
Never parse `pretty`: it is a view that drops fields.

## The envelope

In `json`, a command prints one envelope on stdout, with six fixed keys and
`meta`; `pretty` is a view of it for a person, and `--format ndjson` prints it
on one line (`tasks stream` prints each task event on a line of its own, and the
outcome last). Help prints plain text whatever `--format` says: `--help`,
`meshy help …`, and a command group run alone (`meshy`, `meshy auth`), as
does `--version`.

```json
{
  "schema_version": "meshy.cli/v2",
  "command": "remesh.create",
  "ok": true,
  "result": {
    "task": {
      "id": "0193a1b2-0000-7000-8000-000000000001",
      "type": "remesh",
      "status": "PENDING",
      "progress": 0,
      "input": { "input_task_id": "0193a1b2-0000-7000-8000-0000000000aa", "target_polycount": 30000 },
      "output": null
    },
    "submission": {
      "state": "accepted",
      "operation_id": "op-create-accepted",
      "task_id": "0193a1b2-0000-7000-8000-000000000001"
    }
  },
  "error": null,
  "warnings": [],
  "meta": {
    "catalog": {
      "source": "remote",
      "version": "v0.297.0+39b815b54",
      "sha256": "…",
      "url": "https://docs.meshy.ai/api/v2/openapi.json"
    }
  }
}
```

- `command` is the command path joined with dots (`tasks.get`,
  `print.analyze.create`).
- `result.task` is the task exactly as the API v2 sent it: `id`, `type`,
  `status`, `progress`, `input` and `output`, where the type's results live
  (`output.model_urls`, `output.thumbnail_url`, …). Its fields are in the
  [API reference](https://docs.meshy.ai/en/api/) and in
  `meshy schema tasks get`. A create without `--wait` puts the API's response
  in `result.task` as it came: its status is the API's (a print analysis can
  come back `SUCCEEDED`), and a text-to-3d create can answer with only
  `{"result": "<id>"}`. With `--wait`, `result.task` is the task as the wait
  last read it. A replay of a recorded `--operation-id` never sends the create
  again: without `--wait` it sends nothing and has `result.task: null`; with
  `--wait` it waits for the recorded task as any `--wait` does, and
  `result.task` is the task it read. Take a created task's id from
  `result.submission.task_id`.
- A list is `{"data": [...], "has_more": ...}` in `result`; page on with
  `--page-num` while `has_more` is `true`.
- `ok` says whether the CLI operation completed; `result.task.status` is the
  task's state. A `get` of a FAILED task is `ok: true` (the read worked); a
  `wait` that ends on FAILED is `ok: false`, with the task kept in `result`.
- `warnings` are `{code, message}` objects, such as `unknown_value` when a flag
  value is not one the CLI knows (it is sent anyway; the API decides).
- `meta.catalog` names the API reference the run's commands and flags were
  built from: `source` is `remote`, the one the docs site publishes (`url`
  says where from), or `embedded`, the one this release was built with;
  `version` is its `info.version` and `sha256` its digest; `url` is left out
  for `embedded`. The commands can gain flags, and new commands can appear,
  between two runs of the same release
  ([Where the commands come from](usage.md#where-the-commands-come-from)): set
  `MESHY_CATALOG=embedded` when a script needs the same ones on every run.

Errors are envelopes too:

```json
{
  "schema_version": "meshy.cli/v2",
  "command": "remesh.create",
  "ok": false,
  "result": {
    "task": null,
    "submission": { "state": "unknown", "operation_id": "op-create-lost-unknown", "task_id": null }
  },
  "error": {
    "code": "submission_unknown",
    "message": "remesh.create was sent but its outcome is unknown (…)",
    "http_status": null,
    "retryable": false,
    "recovery": { "action": "reconcile", "automatic": false, "command": "meshy tasks list" },
    "hint": "…"
  },
  "warnings": [],
  "meta": { "catalog": { … } }
}
```

`error.code` is one of the names in the exit-code table below, and decides the
exit code. When the API answered with an error, `error.message` carries its
message and `error.details` its own `code`, `type` and `doc_url` (and
`required_scopes`, the permissions a refused credential lacks).
`error.recovery.action` says what to do next (`login`, `retry`, `wait`,
`reconcile`, …) and `error.recovery.command` gives the command when there is
one; `error.hint` says the same for a person.

## Create, wait and money

- **A create sends one request** and returns the task the API accepted
  (`result.task`, `result.submission.task_id`). `--wait` then waits for it, as
  `meshy tasks wait` does; `--dry-run` prints the request and sends nothing.
  A dry run that exits 0 passed the CLI's own checks, not the API's.
- **It is not sent again when its outcome is unknown.** Before it goes out,
  the create is recorded in a local journal (`<MESHY_CONFIG_DIR>/operations/`,
  or `<MESHY_STATE_DIR>/operations/` when set; `DSH_MESHY_STATE_DIR` is an
  alias; no key material), and a create it cannot record sends nothing (exit
  11; in a sandboxed shell, see [Sandboxed shells](usage.md#log-in)). A lost
  response, a 5xx, a 408 or 499 (which a proxy in front of the API may answer
  after passing the request on) or a malformed success is
  `submission_unknown` (exit 10): the server may have created the task, so the
  CLI does not send it again and does not suggest running it again. The one
  request it does send twice is one the API refused with `401` before acting
  on it, when another process had just refreshed the stored OAuth login: it
  goes once more with the new token.
- **An unknown outcome is not only exit 10.** Ctrl-C while the request was
  in flight is exit 130 (`interrupted`), and it too may have created a task.
  Read `result.submission.state: unknown` on a create, and
  `error.recovery.action: reconcile` on a create or on `meshy api`, rather
  than the exit code.
- **Finding out whether an unknown create made a task** is a check you make,
  as the error's hint says: with the same credential, page back through the
  list `error.recovery.command` names (`meshy tasks list` for an API v2 task,
  the stage's own list for Creative Lab, such as
  `meshy creative-lab figure prototype list`), newest first, past the time the
  create was sent. Found:
  `meshy operations resolve <operation-id> --task-id <id>`. Not found right
  away does not prove there is no task, since the server may still be making
  it: look again several minutes later, and only if that look also gets past
  the time without finding it, `meshy operations resolve <operation-id>
  --not-created` (the same `--operation-id` can then submit again). While you
  cannot tell, leave the operation as it is and do not create again.
  `meshy operations list` and `meshy operations show <id>` read the journal.
- **`--operation-id <id>`** names the journal record. Running the same
  request with the same id returns the recorded outcome instead of creating
  again; a different request under that id is refused (`operation_conflict`,
  exit 2), and so is an id meshy-cli 0.8 recorded:
  [the upgrade guide](upgrading.md) says how to carry one on. This is a local
  record, not a server-side idempotency key.
- **Once the API has accepted a task**, its id is in
  `result.submission.task_id` (of a create or `make`), whatever fails
  afterwards: a failure after the create never reads as "no task was created".
  That id is the field to rely on. For what to do next, follow
  `error.recovery` when it is there (its `action`, and its `command` when it
  has one), otherwise `error.hint` when there is one; a task that ended
  `FAILED` or `CANCELED` has neither. A recovery that would otherwise retry
  the create waits for the task instead (`retryable: false`). Every command
  the CLI prints to pick a task up (`result.next`, a `wait` or `list`
  recovery, saving its files again) names the stored profile the run used with
  `--profile`, also when it was the active one, since another may be active by
  the time it runs. When `MESHY_BASE_URL_V2` or `MESHY_REGION` (or
  `--base-url-v2`) chose the API base, they also name it with `--base-url-v2`,
  so they read the task on its own site from a shell where that variable is
  not set; without it they could read another site, whose 404 reads as "no
  such task". On Windows they run in cmd and PowerShell alike, unless a path
  or name in them needs quotes (an `-o` path with a space, say), which they
  quote for PowerShell, or the base has a `$`, a backtick, a straight or
  typographic `"`, a `\` or a `%` pair cmd reads as a variable (`%CD%`): then
  PowerShell. The pretty format shows a failure's recovery command as its
  hint (`hint: Run: …`) when it has no other. A base the stored
  login's region chose comes back with `--profile`, and a host app's region
  with the host's credential. The other
  fields depend on where the command stopped, and
  may be missing or `null`. `result.next`, for one, is there only while the
  task may still be running, and not even then when the stored login was
  removed or replaced while the command ran and a run that names its profile
  may not use the same account on the same API base (its commands could read
  the task as another account). A new sign-in of the same account under that
  profile, on the same API base, keeps `result.next` and waits with it, also
  when another profile became active. Otherwise the hint names the account
  and API base the task
  belongs to: sign that account in there under a profile of its own, with the
  kind of credential the command used (an API key or a sign-in), and wait with
  that profile; its command carries `<name>` for the profile, so it does not
  run as it is. If the journal cannot be updated after the API accepted the
  task, the error is `local_io`, and its hint has the `meshy operations
  resolve` command to run once the journal is writable.
- **`tasks wait --timeout N`** polls with a deadline (default 600 seconds;
  `0` reads once) that also bounds each read: a response after the deadline is
  a timeout (exit 8), never a late success. Between reads it waits as long as
  the API's `Retry-After` says. A read that fails with a `429`, a `5xx`, a read
  timeout or a dropped connection is retried at the next poll
  (`result.wait.failed_polls` and `last_poll_error` say so); a `401`, a `404`
  or a response that is not a task ends the wait. The task keeps running after
  a timeout: wait again.
- **`tasks stream`** follows the API's events until a final status,
  `--timeout` (in total) or `--idle-timeout` (no bytes at all). It is not
  reopened when it closes early: `tasks wait` picks the task up.
- **Progress is on stderr,** one JSON object per line in `json` and `ndjson`,
  from `make`, `create --wait`, every `wait` and `tasks stream` (in `ndjson` a
  stream's events are lines on stdout instead):

  ```text
  {"event":"accepted","task_id":"0193a1b2-0000-7000-8000-000000000001"}
  {"event":"status","task_id":"0193a1b2-0000-7000-8000-000000000001","status":"PENDING"}
  {"event":"status","task_id":"0193a1b2-0000-7000-8000-000000000001","status":"IN_PROGRESS"}
  {"event":"status","task_id":"0193a1b2-0000-7000-8000-000000000001","status":"SUCCEEDED"}
  ```

  `accepted` comes from `make` and `create --wait` alone, as soon as the API
  accepted the task and before the first read of it. A `status` line comes
  with the first read and then only when the status changed, not for each
  poll or percentage. Lines may gain keys. stderr also carries prose (the
  `error:` and `hint:` lines, `--debug` logs): read the lines that start with
  `{"event":`.
  Go by the exit code and the envelope on stdout for the outcome, and keep the
  two streams apart: with `2>&1` the lines come before the envelope. No flag
  turns them off; `2>/dev/null` does.
- **A shell or host with a time limit** may kill a command while it waits.
  `--timeout` covers the wait alone: not the create before it, which may
  send a local file inline and has a read timeout of its own (120 seconds by
  default), nor the files `-o` saves after it. So give it a value that leaves
  room for both under that limit. If the task is not final by then, the
  command exits 8 with its envelope: repeat `tasks wait <id>`, with the same
  room, until it is. A stop with SIGTERM still prints the envelope (as Ctrl-C
  below); a hard kill prints none. Then do not run the create or `make` again,
  which would pay for a second task. Take the id from the `accepted` line, or
  from the journal: `meshy operations list` has the create, oldest first, with
  its `state` and `task_id`. `accepted`: `meshy tasks wait <task-id>` (with
  `-o` to save the files), run with the same credential and API base; for
  Creative Lab, the stage's own `wait`. `started`: the kill came before the
  answer, so whether there is a task is unknown, as above.
- **Ctrl-C** stops waiting, streaming or downloading (exit 130) and deletes
  nothing on the server. The envelope follows the rules above:
  `result.submission.task_id` once a create was accepted, an unknown outcome
  while it was in flight, and the rest depends on where it stopped. `result`
  and `error.recovery` can both be `null`: when `download` or `tasks get -o`
  is stopped during its first read of the task, the task id is the one you
  passed.

## Saving files

`-o` on `create --wait`, `tasks get`, `wait`, `stream` and `make`, and
`meshy download <id> -o`, save the files of a SUCCEEDED task and report them
in `result.downloads`:

- `state`: `completed`, `partial` (some files were saved before a failure),
  `failed` (none was) or `not_ready` (only from `tasks get -o` or a Creative
  Lab stage's `get -o`, reads that succeed whatever the task's status: the
  task has not succeeded, so has no files yet). `meshy download` (or a Creative Lab stage's `download`) of a
  task still running exits 8 (`timed_out`) with an `error.recovery` that waits
  for it, and of a task that `FAILED` or was `CANCELED`, exits 1
  (`task_failed`); neither has `result.downloads`.
- `files[]`: `{key, path, status, bytes, sha256}` per file; `key` is what
  `meshy download --asset` takes.
- `skipped[]`: `{key, reason}` for the task's files that stayed on the server.
- `metadata_path`: the sidecar (`meta.json`, or `<name>_meta.json` beside one
  file), which lists the task and the files saved.

Nothing is overwritten except the files the sidecar there says an earlier
download of the same task saved, so running the same download again replaces
those and fetches the rest; any other file in the way is refused before a
transfer (exit 11). A failed transfer keeps the files already saved and exits
with the file host's class (7 network, 5 not found, 4 a link that expired).
The sidecar lists them when it could be written: there is none when nothing was
saved, and files can be on disk without one when writing it failed.
When `error.recovery` is there, its action says what to do next; when it is
`null` (a task that `SUCCEEDED` without links to its files, for one),
`error.hint` does. `download`: run `error.recovery.command`,
the same download again. `choose_path`: a file is in the way, or files this
download saved are in no sidecar; pick another `-o`, and delete files there
only if you know this download saved them, never a file that was there
before. Between
steps of a pipeline, pass the task id (`--input-task-id`, `--rig-task-id`)
instead of downloading. Files are fetched without any Meshy credential.

## Measuring a model

`meshy inspect model <file>` reads a local `.glb`, `.gltf`, `.obj` or `.stl`
and reports what a delivery is checked against: how big the model is, where
it stands, how many faces it has, how large its textures are, and its rig and
clips. It needs no credential and sends nothing. It reports and never judges:
compare its numbers with the request. It exits 0 whenever it read the file,
2 (`usage`) when it cannot: a missing file, a format it does not read (FBX
among them), or a malformed one (a truncated ASCII STL, a fractional count),
and 130 (`interrupted`) on Ctrl-C.

```json
"result": {
  "file": { "path": "/work/panda.glb", "format": "glb", "bytes": 4565496 },
  "units": "m",
  "up_axis": "+y",
  "bounds": {
    "min": { "x": -0.337891, "y": -0.498047, "z": -0.347656 },
    "max": { "x": 0.341797, "y": 0.5, "z": 0.351562 },
    "size": { "x": 0.679688, "y": 0.998047, "z": 0.699218 },
    "center": { "x": 0.001953, "y": 0.000977, "z": 0.001953 },
    "height": 0.998047,
    "bottom": -0.498047,
    "method": "vertices"
  },
  "geometry": { "triangles": 2158, "vertices": 2179, "meshes": 1, "mesh_instances": 1, "primitives": 1 },
  "textures": {
    "count": 4,
    "max_dimension": 2048,
    "images": [
      { "name": null, "uri": null, "location": "embedded", "mime_type": "image/jpeg", "format": "jpeg", "width": 2048, "height": 2048, "bytes": 1589894 },
      …
    ]
  },
  "skins": [],
  "joints": 0,
  "animations": []
}
```

- **Units and axes.** glTF is in metres with +Y up, so `units` is `"m"` and
  `up_axis` `"+y"`. OBJ and STL define neither: both are `null`, the box is in
  the file's own numbers and axes, and `height` and `bottom` are `null`. Which
  axis is up, and what a unit is, then depends on where the file came from.
- **The box** (`bounds`) holds every vertex the model draws (in glTF, a
  vertex no index references is left out; an OBJ's box holds every `v` it
  lists), as a viewer shows it before an animation plays:
  node transforms applied, and skinned meshes posed by their joints as the file
  stores them. Morph target weights are not applied: when a mesh has non-zero
  default weights, a `bounds_approximate` warning says the box is of its base
  shape, which the visible model can leave. `height` is its size along
  the up axis. `bottom` is the lowest point: `0` when the model stands on the
  ground at the origin, below `0` when it reaches under it. `center` is the
  box's centre, which is also its offset from the origin: `x` and `z` near `0`
  with `bottom` at `0` put the origin at the bottom centre.
- **How the box was measured** (`bounds.method`): `vertices` when every drawn
  vertex was read and placed. `accessor_bounds` when some positions or indices
  could not be read (compressed with Draco or meshopt without uncompressed
  data, or sparse): the box the file declares for those positions was placed
  instead. That box contains their base shape, and is larger than it when a
  transform rotates it. A `bounds_approximate` warning names the meshes; read
  `method` together with the warnings.
- **Counts** (`geometry`) count every mesh instance: a mesh two nodes draw
  counts twice, as in `inspect faces`, whose face count is `triangles`. An STL
  stores three vertices per triangle, unshared, and `vertices` counts them so.
  `meshes`, `mesh_instances` and `primitives` are `null` for OBJ and STL.
- **Textures** are glTF's images, or the `map_*` files an OBJ's MTL names. Each
  size is read from the image's header (PNG, JPEG, WebP, KTX2), not from its
  name, and only from a header that is all there. `max_dimension` is the
  largest width or height, and `null` when there is no image or any image
  could not be measured, so a limit is never met by an image nobody measured.
  When an OBJ's MTL file is missing or cannot be read, or a glTF's `images`
  is not a list, its textures are unknown: `count` and `max_dimension` are
  both `null`, and the textures found are still listed. An MTL texture
  statement whose file cannot be told (options it cannot read, or more
  than one file it could name) is listed with no size; which file it names
  is not known, so `count` and `max_dimension` are both `null`.
- **Rig and clips.** `skins` lists each skin with its joint count, `joints`
  counts the distinct joints, and `animations` lists each clip's `name`,
  `duration_s` (the time of the last keyframe its channels play) and
  `channels`. What the file gets wrong is unknown, not none: a skin whose
  joints are not a list of distinct nodes has `joints` `null`, and so has
  the top-level `joints`; a clip without channels, or with one that is not
  an object, has `channels` and `duration_s` `null`, and a clip whose
  keyframe times are none, negative or not numbers has `duration_s`
  `null`; `skins` or `animations` that is not a list is `null`.
- **A value it cannot measure is `null`, never a guess,** and a warning says
  why: `no_geometry`, `bounds_unknown`, `bounds_approximate`,
  `vertices_unknown`, `image_size_unknown`, `animation_duration_unknown`,
  `joints_unknown`, and
  for an OBJ, `material_dependency_missing` (also when a folder on the way
  cannot be entered), `material_dependency_outside_input_dir` or
  `material_dependency_unreadable`.

```bash
meshy inspect model chair.glb --format json |
  jq '.result | {height: .bounds.height, bottom: .bounds.bottom, faces: .geometry.triangles, texture: .textures.max_dimension}'
```

## Exit codes

| Code | `error.code` | Meaning |
|---|---|---|
| 0 | | success: also a `get` of any status, an empty list, a check that passes |
| 1 | `task_failed`, `server`, … | the task ended FAILED or CANCELED while waiting, or an unclassified error |
| 2 | `usage`, `operation_conflict` | a flag or argument problem (for an unknown command or flag, `error.hint` says where to look it up); an operation id reused for another request |
| 3 | `auth` | no usable credential, or the API refused it (`401`); a login or an API key without a permission the command needs, or an account or credential the API does not let make the request (`403`) |
| 4 | `validation` | the API refused the request (`400`, `422`; content moderation also `403`), or the CLI did before sending it |
| 5 | `not_found` | `404` |
| 6 | `rate_limit` | `429` |
| 7 | `network` | the request or a download failed on the network |
| 8 | `timed_out` | the wait or stream ran out of time, or `download` found the task not finished; the task keeps running |
| 9 | `credit` | not enough credits (`402`), or the plan does not cover this request (`402` or `403`, `error.details.code: plan_upgrade_required`) |
| 10 | `submission_unknown` | a create was sent, but whether it created a task is unknown |
| 11 | `local_io` | a local file problem: a refused overwrite, a path outside `--workspace`, the journal |
| 12 | `check_failed` | `inspect faces` over the limit |
| 13 | `check_unknown` | `inspect faces` without a usable face count |
| 14 | `conflict` | `409`, such as deleting an `IN_PROGRESS` task |
| 130 | `interrupted` | Ctrl-C or a terminate signal; nothing was deleted on the server |

A `403` is sorted by what the API says it refused, in `error.details`:

| `error.details.code` | `error.code` (exit) | What to do |
|---|---|---|
| `scope_not_granted` | `auth` (3) | The credential lacks the permissions in `error.details.required_scopes`: sign in again and approve them, or use an API key that has them ([Scopes](usage.md#log-in)). On a Creative Lab command, which takes an API key with full access only, there is no such list, and to a login the recovery is `use_api_key`. |
| `ip_not_authorized` | `auth` (3) | The address is not in the API key's IP allowlist: add it, or run from one that is. |
| `team_access_denied`, `access_denied`, any other of type `permission_denied` | `auth` (3) | The account or credential may not make this request, for the reason in `error.message`. A new login does not change that by itself. |
| `moderation_blocked`, `moderation_blocked_nsfw`, `moderation_blocked_ip`, `moderation_blocked_public_figure` | `validation` (4) | Content moderation refused the prompt, image or video in the request: change it. Some endpoints answer `400` instead, with the same class and hint. From a download, it withholds the task's files. |
| `moderation_blocked_ip_filtering` | `validation` (4) | The organization's IP filtering refused the input or a task's files: change the input, or ask its administrator about the IP whitelist. |
| no code, from a Creative Lab command, with a message such as `Content flagged for intellectual property violation` or `prohibited content` | `validation` (4) | The team has IP Filtering turned on, and Meshy flagged the image, or the task's, for third-party intellectual property: start again from an image you have the rights to use. |
| any other of type `invalid_input` | `validation` (4) | Correct the input `error.message` names. |
| `plan_upgrade_required` | `credit` (9) | This request needs a higher plan; credits do not lift that. |
| none of these | `server` (1) | `error.message` is all the API said. |

Only `scope_not_granted` has an `error.recovery` (`login` or `use_api_key`,
and none for an API key); the others have at most an `error.hint`. None is
`retryable`.

## Agent skill

The `meshy-cli` skill, in [`skills/meshy-cli`](../skills/meshy-cli), teaches
an agent to run this CLI; from 1.1.0 the binary carries it
(`meshy skills read meshy-cli`), and `meshy skills install` installs it with
the 3D skills ([usage](usage.md#agent-skills)). The 3D skills for Claude Code,
Cursor and other agents are in
[meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent). Its 1.x
releases are written for meshy-cli 1.x (1.0.1 or later) and install it; its
0.9.x releases are for 0.8. An agent can also learn the commands on demand:
`meshy schema` lists the API commands,
`meshy schema <command>` describes one (flags, JSON Schemas, OAuth scopes,
billing, the response), and `meshy <command> --help` documents every command.
