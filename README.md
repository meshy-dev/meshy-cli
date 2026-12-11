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
- **Follows the API:** commands and flags come from the published API
  reference, so what the API adds works without upgrading.
- **One command, one model:** `meshy make "a red sports car" -o car/`.
- **Local 3D-printing tools:** measure a model, scale it for print and open it
  in a slicer, all locally.
- **Credentials in the OS key store:** a browser sign-in, stored encrypted.
- **One install:** `npm i -g meshy-cli`, a native binary for macOS, Linux and
  Windows.

## Where to start

| You are | Start with |
|---|---|
| A person at a terminal | [Quick start for people](#for-people), then [Using meshy-cli](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md) |
| Setting up an AI agent | [Quick start for agents](#for-ai-agents) and the [agent skills](#agent-skills) |
| Writing a script or a CI job | [Going further](#going-further), then [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md) |
| Preparing 3D prints | The [printing skill](#agent-skills) and the [local helpers](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md#local-helpers) |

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

Creating tasks with a browser sign-in needs a paid
[Meshy plan](https://www.meshy.ai/pricing): a Free plan, or too few credits,
fails with exit 9. Dry runs need no login.

### For people

```bash
npm i -g meshy-cli                          # installs the `meshy` command
meshy auth login                            # prints a link and a code: approve them in any browser
meshy make "a red sports car" --dry-run     # the request and the credit estimate; sends nothing
meshy make "a red sports car" -o car/       # waits, then saves model.glb, thumbnail.png and meta.json
meshy view car/model.glb                    # an interactive viewer in your browser; nothing is uploaded
```

The binary is an optional dependency: do not use `--omit=optional`. Its
launcher needs Node.js; the [release archives](https://github.com/meshy-dev/meshy-cli/releases)
do not. `meshy doctor` checks the setup.
[`@meshy-ai/cli`](https://www.npmjs.com/package/@meshy-ai/cli) is the same
build; install only one, as both provide `meshy`.

### For AI agents

Read results from stdout with `--format json`; messages go to stderr.

1. **Find the CLI.** Without a 1.x `meshy --version`, run `npm i -g meshy-cli`,
   or, where global installs are not allowed, `npm exec --yes --package=meshy-cli@1 -- meshy`.
2. **Check the login** with `meshy balance get --format json` (free). Exit 0:
   go to step 4. Exit 3: if `meshy auth status --format json` says
   `"source": "env"`, `MESHY_API_KEY` was refused and a login will not replace
   it, so ask the user to fix or unset it; otherwise sign in.
   Any other exit: follow `error.hint`.
3. **Sign in.** Run `meshy auth login` and keep it running. It prints:

   ```text
   To sign in, open https://www.meshy.ai/oauth/device and enter the code ABCD-1234
     (or open https://www.meshy.ai/oauth/device?user_code=ABCD-1234)
   ```

   Send the link and code to the user exactly as printed, and wait: the
   command exits once they approve (within about 10 minutes). Do not ask for
   an API key or start a second login.
4. **Estimate.** `meshy make "a low-poly fox" --dry-run --format json` sends
   nothing. Tell the user `result.estimated_credits` and wait for their go-ahead.
5. **Run,** refusing an estimate above the approved one:
   `meshy make "a low-poly fox" -o fox/ --max-credits 30 --format json`.
   Check `ok` or the exit code, then read `result.submission.task_id` and
   `result.downloads.files[].path`.
6. **On failure,** follow `error.recovery` or `error.hint`. When
   `error.recovery.action` is `reconcile` (exit 10, or 130 after an
   interrupt), a task may exist: do not create again until you have settled
   it as [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md#create-wait-and-money) says.

## Agent skills

[meshy-3d-agent](https://github.com/meshy-dev/meshy-3d-agent) has two skills
that teach coding agents to use meshy-cli 1.x within a budget the user approves:

| Skill | Handles |
|---|---|
| [meshy-3d-generation](https://github.com/meshy-dev/meshy-3d-agent/tree/main/skills/meshy-3d-generation) | Generating, texturing, remeshing, converting, rigging and animating models; 2D images |
| [meshy-3d-printing](https://github.com/meshy-dev/meshy-3d-agent/tree/main/skills/meshy-3d-printing) | White models, multi-color 3MF, printability analysis and repair, Creative Lab, slicers |

To install the CLI and both skills, give your agent:

> Help me install Meshy CLI and the meshy-3d-agent skills:
> https://raw.githubusercontent.com/meshy-dev/meshy-3d-agent/main/INSTALL.md

To install them by hand, see the
[meshy-3d-agent README](https://github.com/meshy-dev/meshy-3d-agent#readme).

## Log in

| Command | What it does |
|---|---|
| `meshy auth login` | Prints a link and a code on stderr and waits while you approve the code in any browser; works over SSH and in containers |
| `meshy auth login --with-key msy_…` | Stores an API key instead |
| `meshy auth status` | Which credential is in effect, from where, and whose; exit 3 when there is none |
| `meshy auth logout` | Removes the stored login and asks the server to revoke an OAuth login; after a `revoke_failed` warning it may stay valid until it expires. `--all` removes this environment's credentials file |

Get an API key at <https://www.meshy.ai/developers/keys>. `MESHY_API_KEY`
uses one without storing it, ahead of any stored login. **Creative Lab takes an
API key only.** The China site, profiles and 0.8 logins are in
[Log in](https://github.com/meshy-dev/meshy-cli/blob/main/docs/usage.md#log-in).

## Three layers of commands

| Layer | Commands | Use it when |
|---|---|---|
| 1. Workflows | `make`, `creative-lab`, the local tools | you want the result in one step |
| 2. API commands | `<command> create`, `tasks`, `download` | you need a parameter `make` does not set, or a chain of tasks |
| 3. Raw requests | `meshy api <method> <path>` | the CLI has no command for an endpoint yet |

**Workflows.** `make` turns a prompt (text-to-3d) or an image (image-to-3d)
into a model with 4K PBR textures and a GLB:

```bash
meshy make ./cat.png -o cat/
meshy creative-lab figure prototype create --image-url ./photo.png --wait
```

**API commands** are the API v2 endpoints named after their path
(`POST /v2/rigging` is `meshy rigging create`), with the request's fields as
flags. `--wait` waits and `-o` saves the files; chain tasks by id:

```bash
meshy image-to-3d create --image-url ./cat.png --texture-model meshy-7 --wait -o cat/
meshy rigging create --input-task-id <task-id> --animation-type quadruped --wait
meshy tasks list --page-size 5
```

**Raw requests** go out as written, with no record of creates: not for a paid
create a script may repeat.

```bash
meshy api GET /v2/balance
```

## Going further

### Output and exit codes

`--format` takes `json`, `pretty` or `ndjson`. Unset, it is `pretty` on a
terminal and `json` elsewhere; do not parse `pretty`, which drops
fields. `ndjson` puts the envelope on one line, and `tasks stream` a line per
event. Help, a command group run alone (`meshy auth`) and `--version` print
plain text. A success, from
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

Check `ok` or the exit code. `ok` is about the command: a `tasks get` of a
FAILED task is `ok: true`.

| Exit | `error.code` | Meaning |
|---|---|---|
| 0 | | success |
| 1 | `task_failed`, … | the task FAILED or was CANCELED, or another error |
| 2 | `usage` | a flag or argument problem |
| 3 | `auth` | no usable credential, or the API refused it |
| 4 | `validation` | the request is invalid |
| 7 | `network` | a network failure |
| 8 | `timed_out` | the wait timed out; the task keeps running |
| 9 | `credit` | not enough credits, or a Free plan |
| 10 | `submission_unknown` | a create's outcome is unknown |
| 130 | `interrupted` | Ctrl-C |

[Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md)
has the full table and the rules for creates, waits and downloads.

### Dry runs, schemas and the API reference

- `--dry-run` on `make` and the API commands prints the request and sends
  nothing; `make` adds `estimated_credits`.
- `meshy schema rigging create` shows a command's flags, JSON Schemas, OAuth
  scopes, billing and response; `meshy schema` lists them all.
- `MESHY_CATALOG=embedded` keeps to the API reference this release was built
  with; `meshy catalog status` names the one in use.

## Safety and spending

- **An agent spends your credits.** `meshy schema` marks the commands that
  may (`"billing": "may-charge"`).
- **Estimate first.** `meshy make … --dry-run` shows the estimate and
  `--max-credits` refuses a run whose estimate is higher. `meshy balance get` is free;
  prices are at <https://docs.meshy.ai/en/api/pricing>.
- **No blind retries.** A create whose outcome is unknown is not sent again;
  settle it as [Scripts and agents](https://github.com/meshy-dev/meshy-cli/blob/main/docs/scripting.md#create-wait-and-money)
  says before creating again. Running `make` again pays again.
- **Credentials are encrypted.** The OS key store keeps the key, or a `0600`
  file where there is none (CI, containers).
- **In CI, use `MESHY_API_KEY`** from your CI's secret store; it is never stored.
- **Keep keys out of prompts and repositories;** an agent signs in through
  the browser instead. Report vulnerabilities as
  [SECURITY.md](https://github.com/meshy-dev/meshy-cli/blob/main/SECURITY.md) says.

## Contributing

Issues and pull requests are welcome; to build and test from source, see
[Developing meshy-cli](https://github.com/meshy-dev/meshy-cli/blob/main/docs/development.md).

## License

MIT, see [LICENSE](https://github.com/meshy-dev/meshy-cli/blob/main/LICENSE).
