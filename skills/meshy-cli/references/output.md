# Read what a command prints

Contents: JSON on stdout · the envelope · deciding success · the results you will read · errors ·
warnings and the catalog · exit codes.

## JSON on stdout

Pass `--format json` on every command. Without it the CLI prints JSON whenever stdout is not a
terminal, and a readable view for a person at a terminal; saying it keeps the shape the same
however the command is run. stdout carries the result and nothing else: progress, the sign-in
instruction and messages go to stderr. Never parse the readable view (`--format pretty`): it
drops fields.

While a command waits (`make`, `… create --wait`, a `wait`, `tasks stream`), its progress is one
JSON object per line on stderr: `{"event":"accepted","task_id":"…"}` as soon as the API accepted
a task the command created, then `{"event":"status","task_id":"…","status":"IN_PROGRESS"}` for
each new status. Keep the id. The outcome is the envelope on stdout, so do not merge the two
streams when you parse it.

Three outputs are not an envelope: help (`--help`, `meshy help …`, and a command group run
alone, such as `meshy auth`) and `--version` print plain text, and `meshy tasks stream
TASK_ID --format ndjson` prints one line per task event as it arrives, each an envelope with
`event` and `sequence` added, and its outcome as the last line (`"event": "outcome"`).
`--format ndjson` on any other command prints the one envelope on a single line.

## The envelope

```json
{
  "schema_version": "meshy.cli/v2",
  "command": "remesh.create",
  "ok": true,
  "result": {
    "task": { "id": "0193a1b2-…", "type": "remesh", "status": "PENDING", "progress": 0, "input": { … }, "output": null },
    "submission": { "state": "accepted", "operation_id": "op-…", "task_id": "0193a1b2-…" }
  },
  "error": null,
  "warnings": [],
  "meta": { "catalog": { "source": "remote", "version": "…", "sha256": "…", "url": "…" } }
}
```

Its fields, and those of the objects inside it:

| Object | Fields |
|---|---|
| the envelope | `schema_version`, `command`, `ok`, `result`, `error`, `warnings`, `meta`, `event`, `sequence` |
| `error` | `code`, `message`, `http_status`, `retryable`, `recovery`, `hint`, `details` |
| `error.recovery` | `action`, `automatic`, `command` |
| an item of `warnings` | `code`, `message` |

- `schema_version` is `meshy.cli/v2` for every command of CLI 1.x.
- `command` is the command path joined with dots (`tasks.get`, `print.analyze.create`).
- `ok` says whether the CLI operation completed.
- `result` is shaped per command, and is kept on a failure when something in it must survive:
  a task already created, files already saved.
- `error` is `null` on success (next sections).
- `warnings` is always a list.
- `meta.catalog` names the API reference the run's commands came from.

## Deciding success

Go by `ok`, or the exit code: `ok: true` is exit 0, and every failure has its own exit code
(the table at the end). `ok` is about the command, not the task: `result.task.status` is the
task's state. A `tasks get` of a `FAILED` task is `ok: true` (the read worked); a `tasks wait`
that ends on `FAILED` or `CANCELED` is `ok: false`, `task_failed`, exit 1, with the task kept
in `result`. Some fields depend on where a command stopped and can be missing or `null`: check
before reading them.

## The results you will read

- `result.task`: the task exactly as the API sent it: `id`, `type`, `status` (`PENDING`,
  `IN_PROGRESS`, `SUCCEEDED`, `FAILED`, `CANCELED`), `progress`, `input`, and `output`, where the
  type's results live (`output.model_urls`, `output.thumbnail_url`, …). A failed task's reason
  is in `result.task.task_error.message`. `meshy schema tasks get` describes the fields.
- `result.submission`, on every create and `make`: `state` (`accepted` once the API took the
  task, `unknown` when it may or may not have), `operation_id` (the local record of this create)
  and `task_id`. **Take a created task's id from `result.submission.task_id`**: it is there once
  the API accepted the task, whatever failed afterwards. `meshy api` has none: its unknown
  outcome is `error.recovery.action: "reconcile"`.
- `result.next`: the commands that read the task again (`get`, `wait`, and `stream` when the
  task has one), while it may still be running. Run them as they are: they name the profile and
  API base this run used.
- `result.downloads`, when `-o` or `download` saved files: `state` (`completed`, `partial`,
  `failed`, or `not_ready` from a read of a task that has not succeeded), `files[]` (`key`,
  `path`, `status`, `bytes`, `sha256`), `skipped[]` (`key`, `reason`) and `metadata_path`, the
  sidecar that lists what was saved.
- A list: `result.data` and `result.has_more`; ask for the next `--page-num` while `has_more` is
  `true`.
- A dry run (`--dry-run`): `result.dry_run: true` and `result.request` (`method`, `url`,
  `body`), the request that would have gone out, checked by the CLI and not by the API.
  `make --dry-run` adds `estimated_credits`.
- `meshy auth status`: `authenticated`, `source`, `kind`, `account`, `profile`, `base_url`,
  `profiles`, `active_profile` ([auth.md](auth.md)).
- `meshy auth whoami`: what the site says now of the credential in use: `sub` (the account id),
  `name`, `email`, `plan`, each `null` when the site did not send it (an API key gets `sub` and
  `plan` alone), with `kind`, `profile`, `region` and `base_url`.

`meshy schema COMMAND --format json` describes the request and the response of every API
command; read it rather than guessing a field.

## Errors

```json
"error": {
  "code": "submission_unknown",
  "message": "remesh.create was sent but its outcome is unknown (…)",
  "http_status": null,
  "retryable": false,
  "recovery": { "action": "reconcile", "automatic": false, "command": "meshy tasks list" },
  "hint": "…"
}
```

- `code` is one of the names in the table below, and decides the exit code.
- `message` says what happened. When the API answered with an error, it carries the API's
  message, and `details` the API's own `code` (such as `insufficient_credits`), `type` and
  `doc_url`; a sign-in error names `details.oauth_error`.
- `http_status` is the API's HTTP status, or `null` when no response was read.
- `retryable` is `true` when the error may go away if the same request is sent again later: a
  `429`, a network failure, a `5xx`. It never says that a write did not happen: before sending
  a create, or a `meshy api` request other than `GET`, again, read `result.submission` and
  `recovery` ([troubleshooting.md](troubleshooting.md)). It is never `true` when a create's
  outcome is unknown.
- `recovery` says what to do next: `action` (`login`, `retry`, `wait`, `reconcile`, `download`,
  `choose_path`, `use_api_key`, …), `automatic` (whether the CLI already did it) and, when there
  is one, `command`, to run as it is. It can be `null`. A `retry` after a write is no exception
  to the rule under `retryable`, and a `login` runs only as [auth.md](auth.md) says (section 1
  for a stored login, section 2 for a sign-in code that expired or was denied).
- `hint` says the same for a person, and is what to follow when `recovery` is `null`.

[troubleshooting.md](troubleshooting.md) has what to do for each code.

## Warnings and the catalog

`warnings` holds `{code, message}` objects: something worth knowing that did not stop the
command, such as `unknown_value` for a flag value the CLI does not know (it is sent anyway, and
the API decides) or `revoke_failed` after a logout. Read them and pass on the ones that change
what the user gets.

`meta.catalog` says which API reference the commands and flags came from: `source` is `remote`
(the one the docs site publishes; `url` says where from) or `embedded` (the one this release was
built with), with its `version` and `sha256`. The commands can gain flags, and new commands can
appear, between two runs of the same release; `MESHY_CATALOG=embedded` keeps a script to the
built-in ones, and `meshy catalog status --format json` says which one a run uses.

## Exit codes

| Exit | `error.code` | Meaning |
|---|---|---|
| 0 | | success: also a `get` of a task in any status, an empty list, a check that passes |
| 1 | `task_failed`, `server`, `protocol`, `internal` | the task ended `FAILED` or `CANCELED` while waiting; a server error; a response the CLI could not read; an unclassified error |
| 2 | `usage`, `operation_conflict` | a flag or argument problem; an operation id reused for another request |
| 3 | `auth` | no usable credential, or the API refused it (`401`); a login or an API key without a permission the command needs, or an account or credential the API does not let make the request (`403`) |
| 4 | `validation` | the API refused the request (`400`, `422`; content moderation also `403`), or the CLI did before sending it; or saving a task's files failed: the file host refused the link (`401`, `403`, `410`, often an expired link) or sent a file that is not a model. Only a create refused before the API accepted it made no task |
| 5 | `not_found` | `404`: no such task for this account on this site, or no such route |
| 6 | `rate_limit` | `429` |
| 7 | `network` | the request or a download failed on the network |
| 8 | `timed_out` | the wait or stream ran out of time, or `download` found the task not finished; the task keeps running. On `auth login`: the sign-in code expired |
| 9 | `credit` | the account cannot pay for this (`402`), or its plan does not cover this request (`402` or `403`, `plan_upgrade_required`) |
| 10 | `submission_unknown` | a create was sent, but whether it created a task is unknown |
| 11 | `local_io` | a local file problem: a refused overwrite, a path outside `--workspace`, the journal |
| 12 | `check_failed` | `inspect faces` over the limit |
| 13 | `check_unknown` | `inspect faces` without a usable face count |
| 14 | `conflict` | `409`, such as deleting a task that is already running |
| 130 | `interrupted` | Ctrl-C or a terminate signal; nothing was deleted on the server |

These are the CLI's codes, not HTTP statuses; `error.http_status` carries the HTTP status when
there was one.
