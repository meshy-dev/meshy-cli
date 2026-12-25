# meshy-cli

The command line for the [Meshy API](https://docs.meshy.ai/en/api/): turn a
prompt or a photo into a 3D model, then texture, remesh, rig, animate or print
it, from a terminal, a script or an AI agent.

[![npm](https://img.shields.io/npm/v/meshy-cli)](https://www.npmjs.com/package/meshy-cli)
[![License: MIT](https://img.shields.io/github/license/meshy-dev/meshy-cli)](https://github.com/meshy-dev/meshy-cli/blob/main/LICENSE)
[![CI](https://github.com/meshy-dev/meshy-cli/actions/workflows/go.yml/badge.svg?branch=main)](https://github.com/meshy-dev/meshy-cli/actions/workflows/go.yml)

[Why](#why-meshy-cli) · [Where to start](#where-to-start) · [What it does](#what-it-does) · [Quick start](#quick-start) · [Agent skills](#agent-skills) · [Log in](#log-in) · [Commands](#three-layers-of-commands) · [Going further](#going-further) · [Safety](#safety-and-spending) · [Contributing](#contributing)

> Coming from 0.8? The commands changed in 1.0: see [Upgrading from 0.8](https://github.com/meshy-dev/meshy-cli/blob/main/docs/upgrading.md).

## Why meshy-cli

- **Built for agents:** JSON whenever stdout is not a terminal, stable exit
  codes, and a create whose outcome is unknown is never sent again.
- **Follows the API:** commands and flags come from the API reference the docs
  site publishes, so what the API adds works without upgrading.
- **One command, one model:** `meshy make "a red sports car" -o car/`.
- **Local 3D-printing tools:** measure a model, scale it to print size and open
  it in a slicer, with nothing uploaded.
- **Credentials in the OS key store:** sign in through the browser; the login
  is stored encrypted.
- **One install:** `npm i -g meshy-cli`, a native binary for macOS, Linux and
  Windows (x64 and arm64).

## Where to start

| You are | Start with |
|---|---|
| A person at a terminal | [Quick start for people](#quick-start), then [Using meshy-cli](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md) |
| Setting up an AI agent | [Quick start for agents](#quick-start) and the [agent skills](#agent-skills) |
| Writing a script or a CI job | [Going further](#going-further), then [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md) |
| Preparing 3D prints | The [printing skill](#agent-skills) and the [local helpers](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md#local-helpers) |

Full guides: [Using meshy-cli](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md) ·
[Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md) ·
[Upgrading from 0.8](https://github.com/meshy-dev/meshy-cli/blob/main/docs/upgrading.md) ·
[Meshy API reference](https://docs.meshy.ai/en/api/)

## What it does

| Area | What | Commands |
|---|---|---|
| Generate | A textured model from a prompt, an image or several views | `make`, `text-to-3d`, `image-to-3d`, `multi-image-to-3d` |
| Post-process | Fewer faces, another format, a real size, UVs, a reshaped mesh | `remesh`, `convert`, `resize`, `uv-unwrap`, `model-edit` |
| Texture | New textures from a prompt or a reference image | `retexture` |
| Rig and animate | Rig a character; animate it from a library, a prompt or a video | `rigging`, `animations`, `text-to-motion`, `video-to-motion` |
| 2D images | Generate an image, or edit and combine images | `text-to-image`, `image-to-image` |
| Print | Printability analysis and repair, multi-color, auto split, photo to bas-relief | `print`, `relief` |
| Creative Lab | Figures, keycaps, lamps, keychains and more from a photo | `creative-lab` |
| Local tools | Viewer, measurements, face-count gate, print preparation, slicers | `view`, `inspect`, `mesh`, `slicer` |
| Account | Logins, credit balance, your tasks, usage records | `auth`, `balance`, `tasks`, `usage` |

## Quick start

Creating tasks with a browser sign-in works on a Free
[Meshy plan](https://www.meshy.ai/pricing) too: Meshy, not the CLI, decides
which requests each plan covers. On a Free plan, saving the files of a model
(`-o`, `meshy download`) may need a paid plan or extra downloads. A request
with too few credits, or a create or download the plan does not cover, fails
with exit 9 (`credit`). Another request the plan does not cover, such as
`meshy usage tasks list`, is refused with a 403 and exits 1 (`server`). A
refusal for the plan has `error.details.code: plan_upgrade_required` either
way. Dry runs need no login and spend nothing.

### For people

```bash
npm i -g meshy-cli                          # installs the `meshy` command
meshy auth login                            # prints a link and a code: approve them in any browser
meshy make "a red sports car" --dry-run     # the request and the credit estimate; sends nothing
meshy make "a red sports car" -o car/       # waits, then saves model.glb, thumbnail.png and meta.json
meshy view car/model.glb                    # an interactive viewer in your browser; nothing is uploaded
```

npm installs the binary for your platform as an optional dependency, so do
not install with `--omit=optional`. The `meshy` launcher npm puts on your PATH
needs Node.js (tested with 22 and 24); the archives on the
[releases page](https://github.com/meshy-dev/meshy-cli/releases) run without
it. `meshy doctor` checks this machine's setup and sends nothing. The same
build is also published as
[`@meshy-ai/cli`](https://www.npmjs.com/package/@meshy-ai/cli): install one of
the two, not both, since they share the `meshy` command.

### For AI agents

Read results from stdout with `--format json`; progress and messages go to
stderr.

1. **Find the CLI.** Run `meshy --version`. If there is no `meshy`, or it is
   not 1.x, run `npm i -g meshy-cli`. Where npm cannot write its global
   folder (`EACCES`, `EPERM` or `EROFS`), use
   `npm exec --yes --package=meshy-cli@1 -- meshy` in place of `meshy`. Where
   the user or the host declines the install, or the machine's policy forbids
   installing packages, tell the user what is needed and stop.
2. **Check the login** with `meshy balance get --format json`, which is free.
   Exit 0: the login works, so go to step 4. Any other result: decide whether
   to sign in, and how to recover a login or API key that was refused, as
   [Sign in](https://github.com/meshy-dev/meshy-3d-agent/blob/main/INSTALL.md#step-3-sign-in) in the agent
   skills' install guide says. When it says to sign in, do step 3; when it
   says to tell the user, do that and stop.
3. **Sign in**, only when step 2 sends you here. Run `meshy auth login` and
   keep it running. It prints:

   ```text
   To sign in, open https://www.meshy.ai/oauth/device and enter the code ABCD-1234
     (or open https://www.meshy.ai/oauth/device?user_code=ABCD-1234)
   ```

   Send the link and the code to the user exactly as printed, and ask them to
   approve in a browser on any device. Do not ask for an API key, and do not
   start a second login. The command exits once they approve, or when the
   code expires after about 10 minutes. If it succeeded, go back to step 2.
   If it failed (the code expired, or the user declined), tell the user, and
   sign in again only if they ask.
4. **Estimate.** `meshy make "a lovely baby husky" --dry-run --format json`
   sends nothing. Tell the user `result.estimated_credits`, and wait for their
   go-ahead before spending.
5. **Run,** refusing an estimate above the one the user approved:
   `meshy make "a lovely baby husky" -o husky/ --max-credits 30 --format json`.
   Check `ok` or the exit code, then read the task id in
   `result.submission.task_id` and the saved files in
   `result.downloads.files[].path`. While it waits, stderr has a JSON line
   with the task's id once the API accepted it, then one for each new status.
   If your shell stops commands after a time limit, add a `--timeout` (in
   seconds) well below it: it covers the wait alone, not the create before it
   or the save after it. If the task is not final by then, the command exits
   8, and `error.recovery.command` waits on. If the command was killed and
   printed no result, do not run it again: take the id from stderr or from
   `meshy operations list --format json`, and run
   `meshy tasks wait <id> -o husky/ --format json`. With no id in either, a
   task may still exist: settle it as step 6 says for `reconcile`.
6. **On failure,** first check `error.details.code`. `plan_upgrade_required`
   (exit 9 on a create or a download, 1 on another request) means this one
   request needs a higher plan: that kind of task, that model, or saving
   that model's files. It does not mean the account can do nothing, and it
   comes with no `error.recovery`. Tell the user this step needs a plan
   upgrade, do not send it again, and do not suggest checking the balance
   or buying credits, which do not lift it; steps that do not depend on it
   can go on. A task that SUCCEEDED before its files were refused stays in
   the account.
   Otherwise follow `error.recovery` (its `action`, and its `command` when it
   has one), or `error.hint`; with neither, report the error to the user. When
   `error.recovery.action` is `reconcile` (exit 10, or 130 after an
   interrupt), a task may exist: do not create again until you have settled
   it as [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md#create-wait-and-money) says.

## Agent skills

Three skills teach coding agents to drive meshy-cli 1.x. `meshy-cli`, in this
repository, covers running the CLI itself; the two in
[meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent) build on it for
3D work. They quote a credit estimate and stay within the budget the user
approves.

| Skill | What it handles |
|---|---|
| [meshy-cli](https://github.com/meshy-dev/meshy-cli/tree/main/skills/meshy-cli) | Installing and signing in, reading the JSON output and the errors, looking commands up, credits, waiting for tasks, downloading, and recovering without creating a task twice |
| [meshy-3d-generation](https://github.com/meshy-dev/meshy-3d-agent/tree/main/skills/meshy-3d-generation) | Text, image and multi-view to 3D, 2D images, textures, remeshing, format conversion, sizing, UVs, rigging and animation |
| [meshy-3d-printing](https://github.com/meshy-dev/meshy-3d-agent/tree/main/skills/meshy-3d-printing) | White models, multi-color 3MF, printability analysis and repair, Creative Lab products, slicers |

From 1.1.0, one command installs the CLI and all three skills, for the
agents on this machine (the skills installer needs Node.js 22.20 or later and
Git):

```bash
npx meshy-cli@latest install
```

`meshy skills install` installs the skills alone, and `meshy skills read
meshy-cli` prints the skill as the installed CLI carries it
([Agent skills](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md#agent-skills)).
To install the CLI and the 3D skills through your agent instead, give it this
prompt:

> Help me install Meshy CLI and the meshy-3d-agent skills:
> https://raw.githubusercontent.com/meshy-dev/meshy-3d-agent/main/INSTALL.md

Installing them by hand, and the details for each agent host, are in the
[meshy-3d-agent README](https://github.com/meshy-dev/meshy-3d-agent#readme).

## Log in

| Command | What it does |
|---|---|
| `meshy auth login` | Signs in through the browser: prints a link and a code on stderr, and waits while you approve the code in any browser (about 10 minutes). Nothing listens on a local port, so it works over SSH and in containers. |
| `meshy auth login --with-key msy_…` | Stores an API key instead. |
| `meshy auth status` | Shows which credential a command would use, where it came from and, when the credential names one, its account; exits 3 when there is none. |
| `meshy auth whoami` | Asks the site whose that credential is: the account id, a login's name and email, and the account's plan once the site reports it. Unlike `auth status`, it calls the API. |
| `meshy auth logout` | Removes the stored login. For an OAuth login it first asks the server to revoke it; after a `revoke_failed` warning the login may stay valid on the server until it expires. `--all` deletes this environment's whole credentials file. |

Get an API key at <https://www.meshy.ai/developers/keys>. `MESHY_API_KEY`, or
`--api-key-file` (a dotenv-style file the CLI reads only that key from), uses
a key without storing it, and wins over a stored login. **Creative Lab takes an
API key only.** The China site, more than one profile, and logins shared with
0.8 are in [Log in](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md#log-in).

## Three layers of commands

| Layer | Commands | Use it when |
|---|---|---|
| 1. Workflows | `make`, `creative-lab`, the local tools | you want the result in one step |
| 2. API commands | `<command> create`, `tasks`, `download` | you need a parameter `make` does not set, or a chain of tasks |
| 3. Raw requests | `meshy api <method> <path>` | the CLI has no command for an endpoint yet |

**Workflows** run a whole flow in one command. `make` runs one text-to-3d task
for a prompt, or one image-to-3d task for an image (a local file or a URL),
both with 4K PBR textures and a GLB, then waits and saves the files:

```bash
meshy make ./cat.png -o cat/
meshy creative-lab figure prototype create --image-url ./photo.png --wait
meshy inspect model cat/model.glb        # size, lowest point, faces, textures, rig and clips; sends nothing
```

**API commands** are the Meshy API v2 endpoints, named after their path
(`POST /v2/rigging` is `meshy rigging create`), with the request's fields as
flags. A create returns as soon as the API accepts the task; `--wait` waits
for it and `-o` saves its files. To chain steps, pass a task's id to the next
command instead of downloading in between:

```bash
meshy image-to-3d create --image-url ./cat.png --texture-model meshy-7 --wait -o cat/
meshy rigging create --input-task-id <task-id> --animation-type quadruped --wait
meshy tasks list --page-size 5
```

**Raw requests** go out as written, with the credential in effect. `meshy api`
keeps no record of creates, so do not use it for a paid create that a script
may run again:

```bash
meshy api GET /v2/balance
```

## Going further

### Output and exit codes

`--format` takes `json`, `pretty` or `ndjson`. Left unset, it is `pretty` on a
terminal and `json` everywhere else, so a pipe, CI and an agent's shell get
JSON without asking. Do not parse `pretty`: it leaves fields out. `ndjson`
prints the envelope on one line, and `tasks stream --format ndjson` prints a
line per task event. Help, a command group run alone (such as `meshy auth`)
and `--version` print plain text.

In `json`, a command's result is one `meshy.cli/v2` envelope on stdout. A
success, from
`meshy make "a red sports car" --dry-run --format json`:

```json
{
  "schema_version": "meshy.cli/v2",
  "command": "make",
  "ok": true,
  "result": {
    "dry_run": true, "route": "text", "command": "text-to-3d create", "estimated_credits": 30,
    "request": { "method": "POST", "url": "https://api.meshy.ai/openapi/v2/text-to-3d", "headers": {}, "body": { … } },
    "note": "Estimates only: …"
  },
  "error": null,
  "warnings": [],
  "meta": { "catalog": { "source": "remote", "version": "…", "sha256": "…", "url": "https://docs.meshy.ai/api/v2/openapi.json" } }
}
```

A failure, from `meshy balance get` with no login (exit 3):

```json
{
  "schema_version": "meshy.cli/v2",
  "command": "balance.get",
  "ok": false,
  "result": null,
  "error": {
    "code": "auth",
    "message": "No credentials found. Export MESHY_API_KEY, pass --api-key-file, or log in.",
    "http_status": null, "retryable": false,
    "recovery": { "action": "login", "automatic": false },
    "hint": "Run: meshy auth login  (or export MESHY_API_KEY)"
  },
  "warnings": [],
  "meta": { "catalog": { … } }
}
```

Check `ok` or the exit code: 0 is success, and anything else is a failure that
`error.code` names. `ok` is about the command, not the task: a `tasks get` of
a FAILED task is `ok: true`, with the task's state in `result.task.status`.

| Exit | `error.code` | Meaning |
|---|---|---|
| 0 | | success |
| 1 | `task_failed`, … | the task ended FAILED or CANCELED while waiting, or an unclassified error |
| 2 | `usage` | a flag or argument problem |
| 3 | `auth` | no usable credential, or the API refused it |
| 4 | `validation` | the API, or the CLI before sending, refused the request |
| 7 | `network` | the request or a download failed on the network |
| 8 | `timed_out` | the wait ran out of time; the task keeps running |
| 9 | `credit` | not enough credits, or the plan does not cover this create or download (`plan_upgrade_required`; another request the plan does not cover exits 1) |
| 10 | `submission_unknown` | a create was sent, but whether it made a task is unknown |
| 130 | `interrupted` | Ctrl-C; nothing is deleted on the server |

[Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md) has every exit code, and the rules for
creates, waits and downloads.

### Dry runs, schemas and the API reference

- **`--dry-run`** on `make` and on the API commands prints the request and
  sends nothing, without a login; on `make` it also gives `estimated_credits`.
- **`meshy schema`** lists the API commands. `meshy schema <command>` (such as
  `meshy schema rigging create`) shows its flags with their JSON Schemas, the
  OAuth scopes it needs, whether it may spend credits and the shape of its
  response.
- **`MESHY_CATALOG=embedded`** keeps a run to the API reference this release
  was built with, for a script that needs the same commands on every run.
- **`meshy catalog status`** says which reference the commands come from;
  every envelope names it in `meta.catalog`.

## Safety and spending

- **An agent spends your credits.** With your login, an agent can create paid
  tasks on your account. `meshy schema` marks the API commands that may spend
  credits (`"billing": "may-charge"`); Creative Lab creates spend credits too,
  as their `--help` says.
- **Estimate first.** `meshy make … --dry-run` shows the estimate, and
  `--max-credits` refuses a run whose estimate is higher; it compares the
  estimate, not the final charge. `meshy balance get` is free. Prices are at
  <https://docs.meshy.ai/en/api/pricing>.
- **No blind retries.** A create whose outcome is unknown is never sent again
  on its own. Settle it as
  [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md#create-wait-and-money)
  says before you create again. Running `make` again creates a new task and
  pays again.
- **Credentials are encrypted.** The OS key store (Keychain, DPAPI, Secret
  Service) keeps the key that opens them, or a `0600` file where there is none
  (CI, containers).
- **In CI, use `MESHY_API_KEY`** from your CI's secret store; the CLI never
  stores it.
- **Keep keys out of prompts and repositories.** An agent signs in through the
  browser and never needs a key. Revoke a leaked key at
  <https://www.meshy.ai/developers/keys>, and report vulnerabilities as
  [SECURITY.md](https://github.com/meshy-dev/meshy-cli/blob/main/SECURITY.md) says.

## Contributing

Issues and pull requests are welcome.
[Developing meshy-cli](https://github.com/meshy-dev/meshy-cli/blob/main/docs/development.md)
says how to build and test from source.

## License

MIT, see [LICENSE](https://github.com/meshy-dev/meshy-cli/blob/main/LICENSE).
