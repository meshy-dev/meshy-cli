# Find the CLI, and where files go

Two things are settled before the first command: **how to run the CLI** and **where files
go**. Signing in is [auth.md](auth.md). The supported CLI is **1.x, from 1.0.1**. npm installs
it: the `meshy` command npm puts on `PATH` is a small Node.js script that starts the native
binary, so it needs Node.js (any current release). The binaries in the release archives on
GitHub run without Node.js.

Contents: 1 find or install the CLI · 2 DeepSeek Harness · 3 where files go · 4 the agent
skills.

## 1. Find or install the CLI

In DeepSeek Harness with the Meshy plugin the plugin ships the CLI and holds the sign-in. Check
for it first:

```bash
test -n "$DSH_MESHY_CLI" && echo meshy-dsh
```

When that prints `meshy-dsh`, go to section 2 and install nothing. Everywhere else:

```bash
meshy --version
```

| Observation | What to do |
|---|---|
| `meshy --version` prints 1.0.1 or a later 1.x | run `meshy` |
| no `meshy` command, a 0.x version, or 1.0.0 | install the newest 1.x (below), then run `meshy` |
| 2.0 or newer | keep it, since something else may rely on it, and run the temporary package |

```bash
npm install -g meshy-cli@1
```

Check and install without asking first; say in one line that you are installing it (1.0.0 is
replaced too: 1.0.1 has the same commands, built with a Go release that has security fixes).
Install at most once: when `meshy --version` still reports 0.x or 1.0.0 afterwards, another
`meshy` comes first on `PATH` or the registry this machine uses lags npm, so report that
instead of installing again. `meshy-cli` and `@meshy-ai/cli` are the same CLI and share the
`meshy` command: npm refuses the second with `EEXIST`, so do not install both.

Never use `sudo` or change system policy. When npm cannot write its global folder (`EACCES`,
`EPERM` or `EROFS`), use the temporary package instead. It runs the same CLI without installing
anything: put `npm exec --yes --package=meshy-cli@1.1.1 --` in front of the same arguments, and
the exit code and the JSON on stdout are forwarded unchanged. Commands in these skills are
written as `meshy …`; for example:

```bash
npm exec --yes --package=meshy-cli@1.1.1 -- meshy auth status --format json
```

The first such call downloads the package into the npm cache; later calls reuse it. It names an
exact version because `npm exec` keeps reusing whatever matching version it cached first. On
Windows both commands go through `npm.cmd`. When the user or the host declines the install, or
the machine's policy forbids installing packages, do not run the CLI another way: tell the user
what is needed, and stop. No `npm` at all means the user installs Node.js (any current release
ships npm) or the CLI themselves: report that and stop.

`meshy doctor --format json` checks this machine's setup (configuration directory, credential,
key store, API base) and sends nothing; `--check-api` also makes the free balance call.

## 2. DeepSeek Harness

When section 1 printed `meshy-dsh`, check which CLI the plugin ships before anything else. Call
the plugin's `meshy` tool with `args` `["auth", "status"]`: it is free and only reads the stored
sign-in (that tool takes no bare `--version`). When the job is local only (inspecting, preparing
or measuring a file, finding or starting a slicer), call it with `["slicer", "detect"]` instead,
which needs no sign-in, and check `auth status` only before the first cloud command. Read the
`schema_version` of the envelope it returns, whether `ok` is true or false:

- `meshy.cli/v2`: the plugin ships CLI 1.x. Go on below.
- `meshy.cli/v1` or any other value: the plugin's CLI is not 1.x (plugin releases before CLI 1.x
  ship 0.x, which lacks commands such as `balance get` and `tasks wait`). Stop before any other
  Meshy command and tell the user that the Meshy plugin's CLI does not match these skills. They
  come from a copy installed in DeepSeek Harness (for example in the project's `.dsh/skills`),
  which is used instead of the skills the plugin ships for its own CLI. Ask the user to update
  the Meshy plugin, or to remove this copy so the plugin's own skills are used.
- No envelope (the tool is missing, or it fails or times out before the CLI answers): the CLI
  could not be checked. Stop before any other Meshy command, tell the user so with the error, and
  check again when they ask; do not call the CLI old.

Either way, do not install or run another CLI there: the plugin holds the sign-in.

On `meshy.cli/v2`, run every command through that same `meshy` tool, never in the shell, and
install nothing. A local-only job then runs without signing in; any other job, or a local one at
its first cloud command, checks the sign-in as [auth.md](auth.md), section 6 says.
Its `args` are the command's arguments after `meshy`, one item per argument: `meshy download
TASK_ID --list --format json` becomes `["download", "TASK_ID", "--list"]`. The tool runs the
plugin's CLI signed in as the user, in the session's workspace, and returns the CLI's envelope.
Where these skills assume a shell, it works this way instead:

- **Arguments.** Nothing is quoted or escaped: a path with spaces or non-ASCII characters is one
  item as it is. Leave out `--format json` and `--workspace WORKSPACE`: the plugin sets both
  itself, and its workspace is the session's. So `WORKSPACE` (section 3) is the session
  workspace: relative paths resolve there, and `JOB_DIR` and every `-o` path go inside it. The
  CLI refuses to write outside it, and a command that saves files may refuse an input outside it
  too (`local_io`, as `mesh prepare-print` does), while a check that only reads, such as
  `inspect model`, takes one. When a path the user named is refused, say so and offer one inside
  the workspace.
- **Results.** The tool returns the envelope, not the exit code: where these skills name an exit
  code, go by `ok` and `error.code`. Exit 0 is `ok: true`; [output.md](output.md), *Exit codes*,
  names the `error.code` of every other exit code.
- **Credits.** A command that spends credits (`make`, an API `create`, a non-GET `api`) asks the
  user before it runs. Pass `estimated_credits` and `estimate_source` with it from
  `make --dry-run` or the published price list (SKILL.md, *Credits*), never a guess; leave both
  out when neither covers the step. A declined command spent nothing and is the user's no to
  that step: do not send it again unasked. With no one to ask (the tool says approval is
  unavailable in this session, as in an unattended run), it spent nothing either: paid steps
  cannot run there. Do the free steps, and list each paid step not run, with its estimate, when
  you report back.
- **Waiting.** `make`, `tasks wait`, `tasks stream` and any command run with `--wait` run as
  background jobs: when the tool says it started one, it returns at once, and a notice with the
  CLI's envelope arrives when the command ends. When it returns the envelope itself (a
  `make --dry-run` always does, and so does a job that could not start), read that as the result.
  A notice too long to carry the envelope says to read the job's output with `job_output`
  instead: call that tool with the job's id and read the envelope from what it returns.
  The notice stands in for the rule to keep the turn open on a running command (SKILL.md,
  *Wait for tasks*): do not poll the job, run it again or keep the turn busy waiting for it.
  Where a command waits with `tasks wait TASK_ID`, follow the task with `tasks stream TASK_ID`
  and the same `--timeout` and `-o`: it shows the task's progress and ends like the wait. A
  Creative Lab stage keeps its own `wait`. A timeout or a dropped stream ends only the job, and
  the task keeps running on Meshy: after a timeout, follow it again with `tasks stream TASK_ID`;
  after a dropped stream (`network`), with `tasks wait TASK_ID` and the same `-o`, as the CLI's
  `error.recovery` says. Never follow it with a new create.
- **Not here.** The tool refuses `auth` other than `auth status` (sign in as [auth.md](auth.md),
  section 6 says), `view`, and the options that would replace the sign-in or send it to another
  site, `--api-key-file` and `--base-url-v2` among them: the plugin's sign-in fixes the account
  and the site, so leave such options out, also from an `error.recovery.command`. The plugin's
  Meshy Studio is the 3D viewer for `.glb`, `.3mf`, `.png`, `.jpg`, `.jpeg` and `.webp` files: of
  the files a command saves in the workspace, the plugin opens one there on its own (a model
  before an image), and the `meshy_preview_model` tool opens any other such file, or a finished
  task. For any other format (glTF, OBJ, FBX, STL) give the file's path, and open the task that
  produced it when there is one. Skip `meshy view` wherever the skills run or offer it.

## 3. Where files go

Two paths decide every write. Resolve them from the user's own words *before* the first command:

| The user named | `WORKSPACE` (the write boundary) | `JOB_DIR` (previews, intermediate downloads) | Final file |
|---|---|---|---|
| nothing | `./meshy_output` | `./meshy_output/<job>` | inside `JOB_DIR` |
| a directory, e.g. `./assets` | `./assets` | `./assets/meshy_output/<job>` | `./assets/<descriptive-name>.<ext>` |
| a file, e.g. `./assets/chest.glb` | `./assets` | `./assets/meshy_output/<job>` | exactly `./assets/chest.glb` |

`<job>` is a short descriptive folder name you choose for this job; the CLI creates it on the
first write, and another job's folder is never reused. `./meshy_output` is only the **default**,
never an override: a path the user asked for wins. When the named directory is itself called
`meshy_output`, `JOB_DIR` is `<that directory>/<job>` (no nested `meshy_output/meshy_output`).
Quote paths with spaces or non-ASCII characters as single shell arguments; they need no other
special handling.

Every command that writes a file (`-o`, `download`, `mesh` preparation) carries
`--workspace WORKSPACE`, so the CLI refuses any path that escapes it or follows a symlink out of
it (exit 11, `local_io`); a `create`, `get` or `wait` that saves nothing needs no workspace.
Keep one workspace per job: previews, intermediate downloads and delivered files all live inside
it. Say the output location when the job starts.

`-o` takes a directory, which gets the task's files and a `meta.json` sidecar listing them, or a
path ending in an extension (`car.glb`), which gets the one file of that format and a
`car_meta.json` beside it. Existing files are never replaced: `-o` and `download` refuse a
target that holds anything but the same task's earlier output (rerunning the same command for
the same task is fine). So an existing `chest.glb` from somewhere else is a decision — pick a
new name the user's request covers, or ask — not a silent clobber.

## 4. The agent skills

From 1.1.0 the CLI carries this skill: `meshy skills list` names the skills it carries, and
`meshy skills read meshy-cli` prints its SKILL.md (`meshy skills read
meshy-cli/references/setup.md` this page), as written for that version, with no network. The 3D skills, meshy-3d-generation
and meshy-3d-printing, come from meshy-dev/meshy-3d-agent and build on this one.

Install skills into the user's agents only when the user asks: it writes to their agents'
skill directories in their home directory.

```bash
meshy skills install --format json
```

It installs this skill and the 3D skills with the open skills installer (`npx skills`, Node.js
22.20 or later and Git), for the agents the installer picks (the one it runs in, else those it finds,
with the agents that read the shared skills directory; finding none, every agent with a global
skills directory), and leaves alone a repository whose skills are
all installed; `--cli-skill-only` installs this skill alone. A step that fails exits 11
(`local_io`), with the command that does it by hand in `error.recovery.command`; without `npx`
it exits 5 (`not_found`). An installed copy of this skill stays at its release: the `command` of
its source in `result.sources` installs this release's over it. `npx meshy-cli@latest install`
also installs the CLI with npm first, unless this version or a later one is installed already;
`meshy install` does that step only when the npm package's `meshy` started it.

