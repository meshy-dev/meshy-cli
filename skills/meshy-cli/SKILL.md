---
name: meshy-cli
description: "Runs the Meshy CLI (`meshy`) well: installs or finds it, signs in or reuses a stored login, reads its JSON envelope, exit codes and errors, looks commands and flags up with `meshy schema` and `--help`, checks what a command costs, waits for tasks, saves their files, and recovers from a failed or uncertain command without creating a task twice. Use when a task runs `meshy` or `meshy-cli`, when the user asks to install, sign in to, update or troubleshoot the Meshy CLI, or when another Meshy skill says to read meshy-cli first. Not for deciding what to make or how to finish it: generating, texturing, remeshing, converting, rigging or animating a model goes to meshy-3d-generation, and 3D printing to meshy-3d-printing; both build on this skill."
license: MIT
compatibility: "Needs the Meshy CLI 1.x (npm install -g meshy-cli@1) and network access to the Meshy API; the local helpers work offline."
metadata:
  requires:
    bins: ["meshy"]
---

# Meshy CLI

`meshy` is the command line for the Meshy API. This skill is how to run it: install it or find
the one there is, sign in, read what it prints, find the command you need, keep spending to what
the user asked for, wait for tasks and save their files, and recover when something fails.
Skills that make 3D models or prints build on it: meshy-3d-generation and meshy-3d-printing
decide *what* to run; this skill says *how* the CLI behaves.

## Read what this request needs

| Need | Reference |
|---|---|
| Installing or finding the CLI, a host app's plugin that ships it, where files go | [Setup](references/setup.md) |
| Signing in, reusing a login, API keys, profiles, the China site | [Auth](references/auth.md) |
| The JSON envelope, results, errors, warnings and exit codes | [Output](references/output.md) |
| A command that failed, timed out, or may have created a task anyway | [Troubleshooting](references/troubleshooting.md) |

Reading this through `meshy skills read meshy-cli` rather than from a skills directory? Read
each reference the same way: `meshy skills read meshy-cli/references/setup.md`.

## Before the first command

1. **The CLI.** Run `meshy --version` without asking. 1.0.1 or a later 1.x runs as it is.
   Missing, 0.x or 1.0.0: install the newest 1.x with `npm install -g meshy-cli@1` and say so in
   one line. In DeepSeek Harness with the Meshy plugin (`DSH_MESHY_CLI` is set) install nothing:
   the plugin's `meshy` tool runs the CLI ([Setup](references/setup.md), section 2).
2. **A working sign-in**, for commands that call the API. Local work (inspecting, preparing or
   measuring a file, finding or starting a slicer), `schema` and `operations` need none. Reuse
   what is there:
   `meshy auth status --format json`, then the free `meshy balance get --format json`. Exit 0
   means it works: no new login. A login stored in a profile (`source: "file"`) fixes the job's
   identity: pass its `result.profile` as `--profile` on every later signed-in command
   ([Auth](references/auth.md), section 3). A stored login the site stopped accepting, or one this
   shell cannot read, is not a missing one: never start a first login for it ([Auth](references/auth.md),
   section 1). With no credential stored at all (`auth status` exits 3 with `result.profiles`
   `[]`; a failure without that list is not one), run `meshy auth login --format json`,
   show the user the link and code it prints on stderr as soon as they appear, word for word,
   and keep waiting on that same command until it exits ([Auth](references/auth.md)).
3. **Where files go.** Settle the output directory from the user's words before anything is
   written, and pass `--workspace` on every command that saves a file
   ([Setup](references/setup.md), section 3).

## Read every result as JSON

Add `--format json` to every command. stdout then carries exactly one `meshy.cli/v2` envelope:
`ok`, `result`, `error`, `warnings`. Progress and messages go to stderr. `ok: true` and exit 0 mean
the command did what it was asked (a save from a task that has not succeeded is the exception: see
*Wait for tasks*); otherwise `error.code` names the class of failure, `error.recovery` says what to
do next (with a `command` to run when there is one; a sign-in, `action: "login"`, only as
[Auth](references/auth.md) says: section 1 for a stored login, section 2 for an `auth login` whose
code expired or was denied), and `result` still carries what must not be lost, such as the id of a
task already created. Keep task ids, operation ids and saved paths from every envelope.
[Output](references/output.md) has the fields and the exit codes.

## Look commands up instead of guessing

```bash
meshy schema --format json
meshy schema remesh create --format json
meshy tasks wait --help
```

- `meshy schema` lists the API commands this run has, and whether each may charge (`billing`).
  `meshy schema COMMAND` gives one command's flags, their JSON Schemas, the request and the
  response. Read it before using a flag you have not used in this session.
- `meshy COMMAND --help` documents every command, the hand-written ones too: `make`, `download`,
  `tasks wait`, `auth login`, `inspect`, `mesh`, `slicer`, `view`, `creative-lab`. An API flag's
  line ends with its allowed values (the first 8 of a list longer than 15) and its default; limits,
  a default that depends on another flag, and flags that exclude each other are in `schema`.
- The API commands are built from the API reference Meshy publishes, so they gain flags and
  commands without a CLI upgrade; `meshy catalog status --format json` names the reference this
  run used. A flag refused as unknown (exit 2, `usage`) is not tried again as it is: look it up.
- `meshy api GET /v2/balance` sends one request as written, for an endpoint the CLI has no
  command for yet.

## Credits

```bash
meshy make "a red sports car" --dry-run --format json
meshy balance get --format json
```

- What spends: `make`, every API command whose `billing` is `may-charge` in `meshy schema` (the
  `… create` commands), the Creative Lab `create` commands, which `schema` does not list (their
  `--help` says `Billing: may spend credits`), and a request other than `GET` through `meshy api`
  can. Reads, lists, waits, downloads, `--dry-run`, `schema` and the local helpers are free.
- `--dry-run` prints the request and sends nothing: it passes the CLI's own checks, and the
  API may still refuse the request. `make --dry-run` also returns
  `estimated_credits`, and `make --max-credits N` refuses to start above N. Other prices are in
  the published list, <https://docs.meshy.ai/en/api/pricing>; quote it as an estimate.
  `meshy balance get` reports the balance, never a price.
- Spend only what the request covers. When it says nothing about cost, show the estimate and
  ask before the first paid command. A skill built on this one may set its own budget rules:
  follow those.
- Never send a create again because its outcome is unknown (exit 10,
  `result.submission.state: "unknown"`, or `error.recovery.action: "reconcile"` from
  `meshy api`): it may have created and charged a task already.
  [Troubleshooting](references/troubleshooting.md) says how to find out.

## Wait for tasks and save their files

```bash
meshy tasks wait TASK_ID -o ./meshy_output/fox --workspace ./meshy_output --format json
meshy download TASK_ID --list --format json
```

- A create returns as soon as the API accepts the task; its id is
  `result.submission.task_id`. `--wait` makes the same command wait, and `-o` saves the files.
- `meshy tasks wait TASK_ID` waits for a task you already have, polling at the pace the API
  asks for: write no polling loop of your own. It stops after `--timeout` seconds (600 by
  default; the API advises allowing up to an hour); a timeout (exit 8) leaves the task running,
  so run the same wait again. A task that ends `FAILED` makes the wait exit 1 (`task_failed`),
  with the task and its error in `result`.
- Keep a command that waits running in this turn, and read it with the host's tool for a
  running command until it exits. Do not detach it or end the turn while it runs: nobody would
  read its result. Where the shell stops commands after a time limit, pass a `--timeout` well
  below it, as it covers the wait alone, not the create or the save. If the task is not final by
  then (exit 8), repeat `tasks wait`. A create or `make` killed while it waited still made its
  task: never run it again, [find the task](references/troubleshooting.md) and wait for it.
- A save is done when `result.downloads.state` is `completed` and each file you need is in
  `files[]` with `status: "written"`. `partial` (the command failed): report only the written files and
  repeat the failed step ([Troubleshooting](references/troubleshooting.md)). `not_ready`:
  `tasks get -o` of a task that has not succeeded exits 0 with no file and a `task_not_ready`
  warning; read `result.task.status`: still running, wait on the same task with the command the
  warning names; `FAILED` or `CANCELED`, report it. A `download` of a running task exits 8.
- `meshy download TASK_ID --list` shows the files a task has, by key; `--asset KEY` picks one,
  `-o` saves. A file already in the way is refused, never overwritten, except the files the same
  task's earlier download saved there: run the same download again to finish a partial one.
- `meshy tasks get TASK_ID` reads a task once and `meshy tasks list --type TYPE` lists them.
  Creative Lab tasks have commands of their own (`meshy creative-lab --help`); `tasks` does not
  reach them.

## Keep secrets out of the conversation

- Never print, paste or store an API key, an access or refresh token, or the credentials file,
  and do not run `auth status --show-token`. Never ask the user for an API key in chat: they
  store it in their own terminal ([Auth](references/auth.md), section 4).
- Task results and sidecars carry signed download links: report task ids and saved paths, not
  the links.
- Only the CLI touches its configuration directory: never read, copy, edit or delete a file
  there, and never look for credentials anywhere else.
