# Recover without creating a task twice

Every command uses `--format json` and prints one `meshy.cli/v2` envelope
([output.md](output.md)). Read the exit code and the envelope's `error`, `result` and
`warnings`; keep any task id, operation id, saved files and recovery command even when `ok` is
false. Follow `error.recovery` when it is there (its `command` as it is), otherwise
`error.hint`, with two exceptions. A write: a `retry` recovery or `retryable: true` on a create,
or on a `meshy api` request other than `GET`, says the error may go away, not that the write did
not happen: find out whether it took effect first (*Unknown submission* below) and send it again
only as that section says. A sign-in (`error.recovery.action: "login"`): being named does not
make it the next step. [auth.md](auth.md) decides: section 1 for a stored login (the reason the
message gives, the user's agreement, the job's profile and site), section 2 for a sign-in code
that expired or was denied.

Contents: runner problems · sign-in and connectivity · what to do for each error code · unknown
submission, failure and timeout · deleting a task · local files.

## Runner problems

- **`meshy: command not found`**, **a 0.x version** or **1.0.0**: install the newest 1.x as
  [setup.md](setup.md), section 1 describes. If npm cannot write its global folder (`EACCES`,
  `EPERM` or `EROFS`), use the temporary package
  (`npm exec --yes --package=meshy-cli@1.2.0 -- meshy …`) and carry on with the same job; if the
  user, the host or the machine's policy declined the install, tell the user and stop.
- **A global 2.0 or newer** answers `--version`. Do not uninstall or downgrade it; use the
  temporary package for this work and mention the mismatch once.
- **`unknown flag`** (exit 2, `usage`) on a flag such as `--async`, `--model-type` or
  `--resource` means a command line written for the 0.8 CLI: look the command up with
  `meshy schema COMMAND` or `meshy COMMAND --help` and write it the 1.x way rather than retrying
  it. The CLI builds its API commands from the reference the docs site publishes and fetches it
  once before calling a flag unknown, so a flag the API documents that is still refused means an
  older CLI or a pinned catalog (`MESHY_CATALOG=embedded`): `meshy catalog status --format json`
  names the reference in use.
- **`there is no build for …`** from the npm package: this platform has no 1.x binary. Report the
  platform; do not fall back to an older CLI.
- **`npm exec` cannot reach the registry**: report the network or proxy error. A cached package
  still runs offline; an uncached one cannot.
- **Something about the machine** (the configuration directory, the key store, which credential
  or API base a run picks): `meshy doctor --format json` reports it and sends nothing.

## Sign-in and connectivity

`auth status` reads the stored credential without a network call. Whether the site accepts it
shows on the first real call, so use the free `meshy balance get --format json` for a typed
answer, with the same `--api-key-file` or `--profile` the job uses.

- **Network failure** (exit 7, `network`): say it is a connectivity problem, keep the stored
  credential, and retry the check when the network is back. Do not start a new sign-in.
- **Refused for what it may do** (exit 3, `auth`, with `error.http_status` 403): the credential
  works, so it did not expire. On a Creative Lab command, `scope_not_granted` lists no permissions
  and a new sign-in does not help: follow `error.hint`, and `use_api_key` below when that is the
  recovery. On any other, the credential lacks the permissions in `error.details.required_scopes`;
  tell the user which. A stored login gets them by signing in again as `error.hint` says, once the
  user agrees, approving every permission; an API key is changed or replaced by the user.
  `ip_not_authorized`, `team_access_denied`, `access_denied`: pass on `error.message` and
  `error.hint`; do not sign in again or resend.
- **Refused credential** (exit 3, `auth`, on a call that reached the site, any but the 403 above): a
  stored login (`kind: "oauth"`, `source: "file"`, or `needs_login`) is signed in again into the
  same profile on its own site, as [auth.md](auth.md), section 1 says; a refused API key, from any
  source, is reported to the user, not replaced by a login. Do not delete profiles.
- **Stored login cannot be read** (exit 3, `auth`, from `auth status` or any signed-in command,
  with an `error.message` starting `The stored login cannot be read`; `auth status` still lists
  the profile in `result.profiles`, with no `kind` and no `needs_login`): neither a refusal nor a
  missing login. The key that opens it ([auth.md](auth.md), section 3) cannot be used here, and
  the site was never asked. Start no login, and do not delete profiles; the rest of the message
  gives the reason:
  - `the … key could not be read (…)` for any reason but `is corrupt` (a locked OS keychain,
    `permission denied` on the key file, a sandbox or SSH session that cannot reach the OS
    store): access to the key failed. Ask the user to restore it, or run the same command again
    outside the sandbox, then repeat the free check. A new login is no way out: while a key file
    cannot be read, the CLI cannot save one either (exit 11, `local_io`, after the user approved).
  - `the file key could not be read (… is corrupt)` or `its file key is unusable`: the key file
    itself is broken, and the CLI seals every new login with it, so none can be saved. Tell the
    user, and start no login until they repair or replace it.
  - Any other reason (an OS store key that is corrupt or unusable, a key that `is gone`, a value
    that `does not match`, a sealed value of unknown format): the key no longer opens this login,
    and a new one can still be saved. Tell the user, and sign in again only when they agree, as
    for a refused login ([auth.md](auth.md), section 1), with the job's `--profile` or else
    `result.active_profile`; never with a plain `meshy auth login`, which writes `default` and
    makes it active.
- **Refresh failure**: a still-valid access token may keep working; an expired one cannot.
  Exit 3 whose message says the refresh needs to write the credentials file means a sandbox, not
  a refused login: run the command outside it.
- **Sign-in code expired or denied** (on `auth login`: exit 8, `timed_out`, with
  `error.details.oauth_error: "expired_token"`, or exit 3, `auth`, such as `access_denied`): run
  the same `auth login` again for a fresh code, and show the new URL and code. Nothing paid is
  retried because a sign-in timed out.
- **Works in another terminal**: compare `auth status`'s `source`, `active_profile`, the OS user,
  and the configuration and API variables. An environment key overrides a stored login.
- **`use_api_key`** in `error.recovery.action`: on `auth login`, this API host offers no device
  sign-in, so the user hands the CLI their own key as [auth.md](auth.md), section 4 says, never
  typed into a command. On a Creative Lab command (HTTP 403, exit 3): Creative Lab takes an API
  key, not a login, and a create refused this way made no task. Do not sign in again. The key
  can be any account's, and `auth status` cannot say whose: so the command runs on the user's
  key as a new job, which they ask for once told that (auth.md, section 3, *After a new
  sign-in*), with the key in `MESHY_API_KEY` from their secret settings, no `--profile`, and the
  same site, as `error.hint` says. Before the job has an identity (no `auth status` of it
  succeeded) the key simply becomes its credential.

## What to do for each error code

| `error.code` (exit) | What to do |
|---|---|
| `task_failed` (1) | The task ended `FAILED` or `CANCELED`: explain `result.task.task_error.message`. With a `task_error.code` of `moderation_blocked…` or `provider_content_refused`, a safety check refused the input: change it before another try. A new task is another paid create (below). |
| `server`, `protocol`, `internal` (1) | Read `error.message` and any task already known before deciding the next step; on a create, check `result.submission` first. |
| `usage` (2) | Correct the arguments, looking the command up (`meshy schema`, `--help`). |
| `operation_conflict` (2) | The `--operation-id` already records another request or outcome: do not invent a fresh id to get around it; see *Unknown submission* below. |
| `auth` (3) | The sign-in checks above and [auth.md](auth.md). |
| `validation` (4) | Which step failed decides. A create (an API `… create`, `make`) refused before the API accepted it, with no `result.submission.task_id`, made no task and charged nothing: read `error.message` and `error.details.code`, correct the input it names or explain the unsupported request; never send it again unchanged. A `moderation_blocked…` code (or, on a Creative Lab command, a 403 with no code): content moderation refused the prompt, image or video; tell the user, and change that content with them rather than rewording it to get past the check. Saving a task's files is a later step, on any command that saves (`--wait -o`, `make -o`, `tasks wait -o`, `tasks get -o`, `download`): the file host refused a link (it may have expired) or sent a file that is not a model, or moderation withholds the files (the same codes: do not repeat it). The task stays and `error.message` names it (`task … SUCCEEDED, but saving its files failed`). Repeat only that step (*Local files* below). |
| `not_found` (5) | `task_not_found`: check the task id, the account and the site. Meshy keeps a task's files for a limited time ([Asset retention](https://docs.meshy.ai/en/api/v2/asset-retention)): while a task can still be read, read its `expires_at`, when its file links stop working (`null` on a `SUCCEEDED` task: they have no end date). Text to 3D and Image to 3D models made with a browser sign-in also appear in the Meshy web app, and Meshy keeps them as long as the user's other models there, unless they are deleted. Look for a saved copy, and have the user look in the web app, before proposing a new paid generation. `route_not_found`: the API has no such route here; report it, since a retry does not change it. |
| `rate_limit` (6) | Back off for reads; respect `Retry-After`. A create refused with `pending_task_limit_reached` or `concurrent_task_limit_reached` made no task: too many of the account's tasks are queued or running, so wait for one to finish, then submit once. |
| `network` (7) | Retry reads once the network is back; check `result.submission` before doing anything about a create. |
| `timed_out` (8) | On `auth login`, the sign-in code expired: run the same login again ([auth.md](auth.md), section 2). Otherwise wait again on the same task: `error.recovery.command` is the wait to run. After `make -o`, a create with `--wait -o` or `tasks wait -o`, that wait also saves the files; never run the `make` or the create again to get them, which is a new paid task. After a `download` of a task still running, it only waits: once the task has SUCCEEDED, run the same `download` again (same `--asset`, `-o` and identity), as `error.hint` says. |
| `credit` (9) | `error.details.code` names the cause: `insufficient_credits`, `credit_limit_reached` (a member, workspace or key limit) or `plan_upgrade_required` (the plan does not allow this request; credits do not lift it, so the error has no `error.recovery` and its hint names the plans page, <https://www.meshy.ai/pricing>; do not suggest a balance check or a top-up, even when an older CLI's `error.recovery` does). Report the cause and do not send the same request again. `plan_upgrade_required` is about this one request (a kind of task, a model, a download), not the whole account: a Free plan creates tasks with a login too, as Meshy decides per request. Tell the user this step needs a plan upgrade, and go on with steps that do not depend on it. On a step that saves files (`-o`, `download`), `plan_upgrade_required` means the plan does not download that file (on a Free plan, a model's files may need a paid plan or extra downloads): the task SUCCEEDED and stays. |
| `submission_unknown` (10) | Reconcile first (below); never send the create again on your own. |
| `local_io` (11) | Fix the path or permissions, or choose another path when the target holds files that are not that task's own; then run the same `-o` or `download` again. A create that cannot write the operations journal (a sandbox; `nothing was submitted`) made no task: do as `error.hint` says. When it names `MESHY_STATE_DIR` to set, use one absolute path in the workspace for every `meshy` command of the job, `operations` included. An older CLI gives no hint for this and does not read `MESHY_STATE_DIR`: install the newest 1.x once ([setup.md](setup.md), section 1), and if the error still has no hint, the create has to run outside the sandbox. |
| `check_failed`, `check_unknown` (12, 13) | Read the check's details; never present an unknown result as a pass. |
| `conflict` (14) | A delete of a task that is running: see *Deleting a task*. |
| `interrupted` (130) | Keep the task and operation ids; if a create was in flight, reconcile before continuing. |

## Unknown submission, failure and timeout

A create may have reached Meshy even if the response was lost. Three commands can end that way:

- **An API `… create`** (`text-to-3d create`, `remesh create`, …) and **`make`**:
  `submission_unknown` (exit 10) or `result.submission.state: "unknown"`; Ctrl-C during the
  request is exit 130 and can be one too. The local journal has a record of the create:
  `result.submission.operation_id`, and `meshy operations show OPERATION_ID` gives its
  `started_at`, the time it was sent.
- **`meshy api POST …`**: `submission_unknown` (exit 10) or Ctrl-C during the request (exit 130),
  with `error.recovery.action: "reconcile"`. It has no journal record and no
  `result.submission`: the time it was sent is the time you ran it.

For all three, look for the task before anything else, and never send the request again on your
own. Look with the create's own identity ([auth.md](auth.md), section 3): the same profile or
`--api-key-file`, the same `MESHY_API_KEY` when the create took its key from there, the same
configuration directory, and the API base the job resolved, passed as `--base-url-v2`. Without
them the list shows another account or another site, and sends the credential there.
`error.recovery.command` names the list to read: `meshy tasks list` for an API task, a Creative
Lab stage's own list for that stage (`meshy creative-lab figure prototype list`, …). An API task
is in the list of its type, newest first: request the next `--page-num` while `has_more` is true
and the page's oldest task is still newer than the time the create was sent (`started_at` is an
RFC 3339 time; a task's `created_at` is Unix milliseconds).

```bash
meshy tasks list --type TASK_TYPE --page-size 100 --format json
meshy operations list --state unknown --format json
meshy operations resolve OPERATION_ID --task-id TASK_ID --format json
meshy operations resolve OPERATION_ID --not-created --format json
```

`TASK_TYPE` is the type the task carries, not always the command name: `image-to-3d`,
`text-to-3d` (which also lists older previews and refines), `rig` for rigging, `animate` for
animations. A task created after the create was sent whose `input` matches the request is a
lead.

A lead is only a lead: the list does not say which create made a task, and another session on
the same account may have sent the same request. Even a single candidate is this request's task
only on evidence beyond the list: the user confirms the task is this request, or this create's
task id was kept somewhere else. Until then show the user the candidate ids and carry on with
none of them. Once a task is confirmed:

- An API create: bind the record to it, `meshy operations resolve OPERATION_ID --task-id
  TASK_ID`. Running the same create again with `--operation-id OPERATION_ID` then returns that
  task and sends nothing. Carry on with the task's `get` or `wait`.
- `make`: bind the record the same way, then carry on with the task itself: `make` takes no
  `--operation-id`, so read, wait for or download that task (`meshy tasks wait TASK_ID -o DIR`,
  `meshy download TASK_ID -o DIR`).
- `meshy api POST …`: carry on with the task; there is no record to bind.

Finding no candidate, or failing to read the list, does not prove that nothing was created
(right after the create the server may still be making it): keep the outcome unknown and tell
the user that the request may already have been accepted and charged. Some unknown submissions
therefore cannot be resumed automatically. Only when the user, told that, chooses to submit
again, send it again as a new paid create: for an API create or `make`, release the record
first with `meshy operations resolve OPERATION_ID --not-created` (an API create run again with
`--operation-id OPERATION_ID` is refused until then); for `meshy api POST …`, there is nothing to
release. A record still at `started` (the process was killed mid-request) is reconciled the same
way. These `operations` commands are local and need no sign-in, but they read one journal: run
them with the `MESHY_STATE_DIR` the create had, if any. Do not generate another operation id to
get around a record. Changing the credential or account during recovery can
also cause an operation conflict.

A `make` or a create with `--wait` that was killed before it printed a result is not one of
these when the API had accepted it: stderr has the task id in its line with
`"event":"accepted"`, and `meshy operations list --format json` has the record (oldest first)
with `state: "accepted"` and its `task_id`. Wait for that task, with the same identity and `-o`.

If a task id is already known, read or wait on **that same task** with `tasks get` or
`tasks wait` (a Creative Lab task with its product's own `get` or `wait`). A wait that timed
out, or a task paused at 99%, does not cancel the task on the server: wait again, and do not
create a replacement. `tasks wait` already rides out a rate limit, a server error or a slow
response on a status check and polls again, so one of those is not a reason to stop either.

A task that ended `FAILED` is different from a failed read. A `tasks get` of one is a successful
query (exit 0, `ok: true`): read `result.task.status` and `result.task.task_error.message`. A
`tasks wait` that ends `FAILED` is `ok: false` with exit 1 (`task_failed`) and the whole task kept
in `result`. Explain the server's reason. A replacement is another paid create, and the refund
of the failed one does not pay for it: create again only within what the user already agreed to
spend (SKILL.md, *Credits*), otherwise offer that choice with its cost. Do not apply generic
retry loops to creates or to whole multi-step pipelines.

## Deleting a task

Delete only what the user asked to remove, with `meshy tasks delete TASK_ID --format json`. A
`PENDING` task is deleted and refunded. A task that is already running cannot be stopped:
delete exits 14 (`conflict`, `task_in_progress`), the task keeps running and its credits are
already spent. Wait for its result instead; delete it afterwards only if the user still wants it
gone, which is permanent and refunds nothing.

Creative Lab tasks are not reached by `meshy tasks delete` (it answers not found); a stage has
its own `delete` (`meshy creative-lab fidget-collapsible delete TASK_ID` for the single-stage
product), and it is a cancel, not a delete. `PENDING` is refunded. A running task is stopped,
losing both its result and its credits. A finished one cannot be cancelled (exit 4) or deleted
at all. The task stays listed as `CANCELED`.

## Local files

A write refused as outside the workspace means the path escaped `WORKSPACE` (or a symlink pointed
out of it). Fix the path or widen the workspace deliberately — do not drop `--workspace`. An
existing destination file is refused rather than overwritten (exit 11, before anything is
downloaded, `error.recovery.action: "choose_path"`): choose a new name, or ask the user before
deleting the file in the way. Neither `-o` nor `download` has an overwrite flag; each replaces
only the files the same task's earlier run saved there, which its sidecar names.

If a task succeeded but a download or a local step failed, keep the task and repeat only the
failed step. A part-way transfer (exit 7 or 130) still writes its sidecar for the files that
landed, and `error.recovery.command` repeats the failed command (`tasks get … -o …` or
`download …`) with the same file selection, absolute paths, `--profile` and API base: run it as
printed once the cause is gone, and it replaces what landed and fetches the rest. A process
killed hard mid-transfer leaves files without a sidecar; the rerun then refuses them, so choose a
new path, or ask the user before deleting those partial files. Never create the task again to
get a missing file.
