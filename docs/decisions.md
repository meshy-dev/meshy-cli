# meshy-cli — design decisions

Each entry records a choice that is not derivable from the code alone, the evidence
behind it, and what a reviewer should check. IDs are stable; append, do not renumber.

From D-097 on, this file and the 0.8 line's copy on the `release/0.8` branch are
numbered separately. There, D-097 is "A JWT is an access token, whatever its prefix"
and D-098 is the API v1 deprecation notice, added there after 1.0 ships; here,
D-097 and D-098 are the entries below.

## D-001 Workspace and toolchain

- Fresh clone of `meshy-dev/meshy-cli` at `fd94490` (main == plan baseline, no delta),
  branch `feat/skill-parity-s1`. Skills baseline `b9db44b` is read-only.
- Node 24.20.0 via fnm (`.node-version` = 24, `engines >=24`); pnpm 11.24.0 via corepack
  from `package.json#packageManager`. Baseline `pnpm test` = 363 pass / 0 fail before any change.
- No AGENTS.md / CLAUDE.md exist in the repo; the existing conventions (TypeScript ESM,
  Commander, Zod, node:test + tsx, no lint script) are followed.

## D-002 `--output-schema v1` is a root-parsed global flag

*Superseded: D-080 made v1 the only schema; D-082 removed the flag.*

- Commander parses options declared on the root command wherever they appear in argv
  (positional options are disabled), so `meshy text-to-3d get ID --output-schema v1`
  and `meshy --output-schema v1 text-to-3d get ID` resolve identically. Verified
  empirically on 0.2.0 (`resources --format pretty` renders pretty).
- Existing commands default to `legacy`; new commands (uv-unwrap, creative-lab,
  animation-catalog, showcases, download, project, inspect, mesh, slicer, doctor)
  always emit v1. Passing `--output-schema legacy` to a v1-only command is a usage
  error (exit 2) rather than a silent no-op.
- `--json` keeps its existing priority over `--format`.

## D-003 Commander parse errors are usage errors (exit 2)

- Unknown options/commands, missing arguments and invalid choices are routed through
  `exitOverride()` into the unified error exit: exit 2, error payload on stdout
  (legacy shape or v1 envelope depending on the resolved schema), human line on stderr.
- 0.2.0 exited 1 for these while README already documented `2 usage`; this is a
  documented bug fix, listed in migration-notes.
- `--help` / `--version` remain plain text with exit 0.

## D-004 `get` never fails on task status

- `get` returning a valid task exits 0 in both schemas (0.2.0 exited 1 for
  PENDING/IN_PROGRESS — the probe in the implementation package reproduces it).
- Legacy `get` of a FAILED/CANCELED task keeps exit 1 (existing consumers may rely on
  it). v1 `get` is a query: `ok:true`, exit 0, `task.status` carries the server state.
- `wait`/`stream`/sync `create` ending in FAILED/CANCELED exit 1 with the full task in
  `result.task`.

## D-005 `make --async` returns after the first POST

- `--async` submits step 1 and returns `accepted` + `pending_steps`; zero polling.
- The previous behaviour (poll step 1, then stop) is available as `--stop-after-first`.
  Both flags together are a usage error before any request.
- Default sync behaviour is unchanged (text: preview → refine; image: textured).

## D-006 Registry-driven resources; `rigging list` enabled

*Partly superseded by D-082: `endpoint-contracts.json` is gone; the registry is the only description.*

- `src/client/resource-registry.ts` is the single source for command paths, API
  base, relative path, supported verbs, billing and media fields. `docs/skill-parity/
  endpoint-contracts.json` documents the same data and a test asserts they agree.
- 0.2.0 marked `rigging list` unsupported. The official rigging page lists
  `GET /openapi/v1/rigging` and the API serves it, so `list` is
  enabled. Recorded as an intentional difference from 0.2.0, not from the Skills.

## D-007 `showcases --showcase-type animated` is sent as `animate`

- The public docs and the Skill reference say `all | animated | static`; the API
  accepts `all | animate | static` and would reject `animated` with 400.
- The CLI accepts both spellings, sends `animate`, and adds a warning
  `showcase_type_alias` so the translation is visible. Live verification is not_run.

## D-008 Animation catalog search is local

- The frozen Skill baseline only uses `?category=`. The server also accepts `q` and
  `subCategory`, but those are outside the baseline and are not exposed in S1.
- `--search` filters the fetched batch case-insensitively over `name`, `key` and
  `subCategory`; the result says `search_scope: "local"` so nobody mistakes it for a
  server-side search. No pagination exists on this endpoint (`total` == list length).

## D-009 `face_count` is unknown unless the server sends it

*Partly superseded by D-115: API v2 sends the count as `output.face_count`. A missing count is still never 0.*

- The API's task responses do not include `face_count`. `inspect faces --resource … --task-id …` therefore usually yields
  `verdict: unknown`, exit 13. The legacy `check-faces` defaulted a missing value to 0
  and printed a passing line for a model it never measured; that is not reproduced.
- `--task-json` files that carry `face_count` (e.g. saved tasks from a future server
  version, or fixtures) produce pass/fail normally.

## D-010 Operation journal

- Location: `<MESHY_STATE_DIR>/operations/<operation_id>.json` when set, else
  `<MESHY_CONFIG_DIR or ~/.config/meshy>/operations/<operation_id>.json`;
  `DSH_MESHY_STATE_DIR` is an alias. Files use private mode and are written
  atomically under a lock (`operations/locks/`). Tests inject a root through
  `MESHY_CONFIG_DIR`.
- `MESHY_STATE_DIR` wins when both names are set. The alias stays: a DeepSeek
  Harness plugin can set only `DSH_*` variables (D-088).
- A create whose journal cannot be written still sends nothing (`local_io`, exit
  11), and its hint names `MESHY_STATE_DIR`. The CLI does not pick another
  directory by itself: a journal in a place the caller did not choose would not
  be read by the next command, and the same `--operation-id` would create again.
  For the same reason the hint says not to move the journal when it has, or may
  have, a record of the `--operation-id`.
- States: `started` → `accepted | rejected | unknown | not_submitted`. Records hold
  resource, endpoint, API origin, credential fingerprint (sha256 of profile/origin,
  never the key), payload fingerprint (sha256 of canonical JSON with media data URIs
  replaced by their length), timestamps and, when known, task id / request id.
- A second invocation with the same `--operation-id` and identical fingerprints returns
  the stored record without a new POST; a mismatch is `operation_conflict` (exit 2).
  This is a local record only and is never described as server idempotency.

## D-011 Exclusive file publish

- No-overwrite writes go to a temp file in the target directory, then
  `fs.linkSync(tmp, target)` (atomic EEXIST failure on POSIX and NTFS) followed by
  unlinking the temp. Where hard links are unsupported (EPERM/ENOTSUP/EXDEV) the
  fallback opens the target with `wx` and copies — still exclusive, not atomic, and
  reported in `warnings`.
- `--overwrite` uses `rename` over a target that `lstat` reports as a regular file;
  directories and symlinks are never replaced.

## D-012 Multi-file downloads are per-file atomic with a manifest

- Every asset is published individually; the envelope lists each file with
  `status: written | skipped | failed`. A failure after some files were written
  returns `ok:false` with the completed list — no rollback deletes user data and no
  cross-file transaction is claimed.

## D-013 Credential origin policy

- Stored profiles (OAuth or API key from `credentials*.json`) are sent only to the v1
  origin they were resolved for, to the v2 origin, and to a creative-lab base whose
  origin equals the v1 origin. A creative-lab override on a different origin requires
  an explicit key (`--api-key`, `MESHY_API_KEY`, or `--api-key-file`).
- Pre-existing behaviour: a `--base-url-v2` on a different origin than v1 already
  receives the stored profile. Unchanged in S1 and listed as a compatibility
  difference for review.
- Public catalog, media preflight and asset downloads use a transport with no
  Authorization header and refuse cross-origin redirects.

## D-014 Update-check policy

*Partly superseded by D-085: the local commands are those in `LOCAL_COMMANDS` (`resources`, `operations`, `inspect`, `mesh`, `slicer`, `doctor`, `download`).*

- The background npm check is skipped when `--no-update-check` is given, when the
  existing `MESHY_CLI_NO_UPDATE_NOTIFIER` / CI variables are set, for local commands
  (`resources`, `project`, `inspect`, `mesh`, `slicer`, `doctor`, `download` from a
  local source, `animation-catalog`), and for `make --dry-run`. The decision is taken
  from argv before `refreshCache()` runs.

## D-015 SSE handling

- Parser follows the WHATWG EventSource algorithm: UTF-8 across chunks, CR/LF/CRLF
  line endings, multi-line `data:` joined with `\n`, comments ignored, `event`, `id`,
  `retry` fields honoured for bookkeeping only.
- `event: message` → task; `event: error` → `{message,status_code}` mapped like an
  HTTP status; other event names → warning. No reconnect in S1; recovery is `get` or
  `wait`.
- `--timeout` is the total deadline; `--idle-timeout` (default 60 s) is reset by any
  bytes including keep-alives. Terminal status aborts the reader immediately.

## D-016 `--api-key-file` (the contract's `--env-file`)

- Only `MESHY_API_KEY` is read. Grammar: optional `export `, `KEY=value`, `#` comments,
  blank lines, single/double quotes (inner text verbatim), unquoted `#` after
  whitespace starts a comment. `${…}`, backticks and `$(…)` are never expanded; a key
  containing them is invalid. Duplicate `MESHY_API_KEY` lines are an error.
- An unreadable or malformed explicit file is an error even when a higher-priority key
  is present. No `.env` auto-discovery, ever.
- The flag is named `--api-key-file`, not `--env-file` — see D-025.

## D-017 Timeouts

- `requestJson` keeps the deadline armed until the body is fully consumed.
- `MESHY_CONNECT_TIMEOUT_MS` is still read for compatibility but fetch offers no
  separate connect timeout; the README says so instead of claiming one.

## D-018 Engineering limits

*Partly superseded by D-106: the Go CLI takes an SSE event up to 16 MiB. The Go
CLI also takes a local media file of up to the API's limit for it (D-121).*

- Media 50 MiB, task JSON 16 MiB, SSE event 1 MiB, download/OBJ 2 GiB, 5 redirects,
  preflight 10 s, download 300 s, lock wait 10 s. Enforced while reading, never by
  truncation. Tests inject smaller values through function parameters.

## D-019 v1 envelope identity

- `schema_version: "meshy.cli/v1"`. `command` is the dotted command path plus the verb
  (`text-to-3d.get`, `creative-lab.figure.prototype.create`, `animation-catalog.list`,
  `project.record`, `inspect.faces`, `mesh.prepare-print`, `slicer.open`, `doctor`).
- Fixed keys: `schema_version, command, ok, result, error, warnings`. Stream ndjson adds
  `event` and `sequence`.

## D-020 Tests build `dist/` first

- Subprocess tests spawn `dist/index.js` (the existing pattern in runtime.test.ts).
  A `pretest` script runs `tsc` so `pnpm test` always exercises the current sources.

## D-021 Project store

*Superseded by D-085: the project store is gone.*

- `metadata.json` gains `schema_version: 2` plus `resource`, `endpoint`,
  `parent_task_id`, `status`, `task_json`, `operation_id` per task; legacy files
  without `schema_version` are read as v1, migrated on first write with a
  `metadata.json.bak-<timestamp>` copy, unknown fields preserved.
- `history.json` keeps `{version: 1, projects: [...]}` and is an index only;
  `rebuild-index` regenerates it from the project folders. The CLI download `meta.json`
  is a third format and is never written to either of the other two paths.
- Locking: project lock (`<project>/.meshy.lock`) → commit metadata → release → root
  lock (`<root>/.meshy-history.lock`) → update index. Never nested the other way.

## D-022 OBJ transform

- Two passes over the file: pass 1 computes the rotated bounding box, pass 2 rewrites
  lines through a stream. Default output is `<stem>.print.obj` beside the input;
  `--in-place` is an explicit replacement via temp file + rename; `--output` to another
  directory requires the referenced `mtllib` files to be copied alongside (done for
  local relative references) or `--geometry-only`.
- Numbers use the fixture oracle tolerance `1e-5 mm + 1e-9 * height`.

## D-023 Slicers

- Seven registered slicers with the legacy `multicolor` capability flag. macOS checks
  `/Applications` and `~/Applications` bundles; Windows checks `%ProgramFiles%` and
  `%ProgramFiles(x86)%` including glob suffixes; Linux checks PATH for the three
  registered executables only (others report `unsupported_on_platform`).
- `open` spawns the detected path with `shell: false`, detached, and reports
  `launch_requested` + pid. No default-application fallback, no shell strings.

## D-024 doctor

- Default is fully local: versions, command inventory, config sources present (without
  reading secrets), workspace writability. `--check-api` performs one `GET /balance`;
  `--check-slicers` runs detection. Nothing else is contacted.

## D-025 `--env-file` cannot be offered: Node.js intercepts it

- Verified on Node 22.23.2 and 24.20.0 (`node script.js balance --env-file X`): Node
  scans the *whole* argv for `--env-file`, even after the script name. When the file
  exists Node loads every variable into `process.env` before the CLI starts
  (`NODE_OPTIONS` included, which Node then honours); when it is missing Node exits 9
  with its own message and the CLI never runs. Both contradict the contract ("only
  `MESHY_API_KEY`, never executed, no process reconfiguration").
- Therefore the CLI flag is `--api-key-file <path>` with exactly the contract's
  semantics. `--env-file` stays registered as a hidden option whose only behaviour is a
  usage error pointing at `--api-key-file`; the CLI cannot undo what Node already did,
  so the error also explains that. S2 Skill examples must use `--api-key-file`.
- Empty or placeholder `--api-key` / `MESHY_API_KEY` values keep meaning "unset"
  (0.2.0 behaviour that CI and the runtime tests depend on); only the explicit key
  file is strict.

## D-026 Asset URL policy

- Asset downloads (`meshy download`, legacy `-o`) accept `https:` to any host and
  `http:` only to loopback hosts (127.0.0.0/8, `localhost`, `::1`) so local test
  servers work without a global `--insecure`. Private-network literals (10/8,
  172.16/12, 192.168/16, 169.254/16, fc00::/7, fe80::/10) are refused, also as
  redirect targets; an https → http downgrade redirect is refused. Host names are
  not resolved before the request, so a DNS name pointing at a private address is
  not detected — documented limitation, not a claim.
- No Authorization or Cookie header is ever sent to an asset host; the API
  credential belongs to the API origins only.

## D-027 `--project` bookkeeping on task verbs and download

*Superseded by D-085: `--project` is gone.*

- `create/get/wait/stream --project <dir>` record the task in `metadata.json`
  (stage from `--stage`, else the payload `mode`, else the Creative Lab stage, else
  the task type suffix preview/refine/prototype/build, else the resource id) and
  save `task_<id>.json` whenever a full task is known. Async create records the
  id immediately without a snapshot. `download --project <dir>` defaults the
  output directory to the project and records the written files.
- A bookkeeping failure is `local_io` (exit 11) with the task id kept in
  `result` — it never reads as "no task was created".

## D-028 Tests that drive commands in-process

- The node test runner reports to its parent over the same stdout the CLI writes
  to, so in-process command tests forward non-string chunks (the runner's binary
  frames) to the real stdout and capture only the CLI's string writes. Black-box
  behaviour is still asserted through `dist/index.js` subprocesses wherever exit
  codes or stderr matter.

## D-029 Credential identity in the operation journal binds to the account

- Codex review round 1 (F05): `credential_fingerprint` hashed only
  source/profile/kind/origin, so two API keys exported through the same
  `MESHY_API_KEY` were one identity and a repeated `--operation-id` replayed the
  other account's task. It now includes a one-way digest of the API key
  (`sha256("meshy-cli/credential-binding/v1|<key>")`) for static keys, and the
  stable OAuth subject (`user_id` of the stored profile) for browser logins — never
  the access token, so a routine refresh keeps the identity while a different user
  under the same profile name does not. A profile without `user_id` binds to the
  profile name only (documented limitation). No key material is stored; the
  conflict message names what differs (`result.conflict`).

## D-030 Media content is part of the payload fingerprint

- Review F06: data URIs were reduced to `<mime>;len=<n>`, so two images of equal
  encoded length collided and a changed picture reused the old task. The
  fingerprint now hashes the *decoded bytes* of every data URI
  (`data:<mime>;sha256=<hex>`): the same file re-inlined (even with different
  base64 line wrapping) matches, different content of any length does not, and the
  journal still never holds the content. The previous test asserting the collision
  was wrong and was replaced.

## D-031 The wait deadline bounds every request

- Review F07: `pollUntilTerminal` passed only the abort signal to each GET and
  judged the deadline after the response, so a reply arriving late could be
  reported as an in-time SUCCEEDED and one more GET could start after the budget.
  Each request now carries `timeoutMs = min(remaining budget, read timeout)`; a
  deadline-bound request that times out *is* the timeout (exit 8), the sleep never
  overshoots, and no request starts once the budget is spent. `PollResult.task` is
  `null` only when no response arrived in time — the caller still knows the task id
  and reports it (`result.task_id`, `result.next`, legacy `{id, timed_out:true}`).
  `--timeout 0` keeps its single-query semantics bounded by the transport read
  timeout, not by a zero budget.

## D-032 `--workspace` is the root of every write, checked before the POST

*Partly superseded by D-085: no project or history root is left to confine.*

- Review F03: the v1 `-o` path handed the legacy downloader the output directory
  as its own root, `project` ignored the flag, and `make` never looked at it.
  `downloadArtifacts` now takes the workspace as root (directory, every planned
  file and the sidecar are proven inside it before `mkdir`), `project
  init/record/rebuild-index` confine `--root`/`--project`, task verbs confine
  `--project`, `mesh prepare-print` confines its output and every copied
  dependency (D-033), `download --project` confines the project. Without a
  workspace the command's own root (output directory / project directory) applies
  as before. `create` and `make` check `-o`, `--save-json` and `--project` *before*
  the billable POST (containment, symlink leaf, existing file, initialised
  project): a detectable conflict is exit 11 with "nothing was submitted" and zero
  requests.

## D-033 Dependency copies are proven inside the write root on real paths

*Partly superseded by D-085: copies are proven once, before any directory is created.*

- Review F04: `copyDependency` only lstat'ed the leaf, so `<target>/materials`
  being a symlink to another directory let `materials/a.mtl` land outside the
  workspace. Every planned copy target is now resolved with `resolveWithinRoot`
  against the write root (workspace, else the output directory) — deepest existing
  ancestor realpath'd, no symlink leaf — before any directory is created, and again
  immediately before the copy is published. The report keeps the planned path
  (beside the output) so `copied` stays consistent with `output`.

## D-034 An accepted task survives every later failure; one submission state machine

- Review F01/F02: after the server returned a task id, `--save-json` on an existing
  file, a 503 while polling, and (in `make`) a journal write failure all produced
  `result: null` or `submission_unknown`. Every post-acceptance step now runs in
  the task's context (`withTaskContext`): the thrown error keeps its own
  classification (code, HTTP status, hint, recovery, exit code) and its partial
  result (files written, a failed download manifest), and always carries
  `result.task_id`, `result.submission` and `result.next`. `make` uses the same
  `submitCreate` primitive as the resource commands, so accepted / rejected /
  unknown / journal-failure-after-acceptance (`local_io`, exit 11, id kept) are
  decided in exactly one place.
- Go CLI: a recovery that would run the command again (`retry`, or
  `retryable: true`, such as the one read of `--wait --timeout 0` failing on a
  dropped connection, a 429 or a 5xx) could create another task. It becomes
  `wait` with the command that waits for this task, and `retryable: false`;
  the code and exit code stay.
- Exception (Go CLI): a stored login removed or replaced while the command ran,
  when a run that names its profile may not use the same account (OAuth, same
  user id) on the same API base. A login of the same account on the same API
  base keeps `result.next` and the `wait` recovery, also when another profile
  became active meanwhile: their commands name the run's profile (D-100) and,
  when a variable chose it, its API base (D-104), so they read the task as
  that account. `result.task_id` and
  `result.submission` stay; `result.next` is left out, because its commands would
  read the task as another account, whose 404 reads as "no such task". The hint
  says the task belongs to the account the command started with, on the API base
  it names. The profile the command ran with no longer holds that login, and a
  plain `meshy auth login` writes the default profile, on the active profile's
  site, by the browser: the hint says another profile reads the task with that
  account, on the task's site, under a profile of its own and with the kind of
  credential the command used (the Creative Lab API refuses a login's token),
  and waits with it, `<name>` standing for that profile. It gives no login to
  copy: one with `--with-key` would leave the key in the shell's history.

## D-035 Nested option objects merge field by field

- Review F08: `mergePayload` is a shallow, later-wins merge (arrays and scalars
  replace wholesale, by design), so `--options` replaced the whole
  `--data.options` object and silently dropped the user's other settings before a
  billable build. A resource may declare `nestedObjectKeys` (Creative Lab build:
  `options`, `output`); those keys merge field by field across
  defaults < `--data` < flags, typed flags win, explicit `false`/`0` survive, and
  validation sees the combined object. Nothing else became a recursive merge.

## D-036 Downloaded OBJ sets are relinked, not renamed

*Partly superseded by D-085: only MTL `map_*` lines that name a served texture are rewritten; the OBJ is never rewritten.*

- Review F09: the downloader saved `model.obj`/`model.mtl`/`texture_<n>_<channel>.png`
  while the OBJ still said `mtllib box.mtl` and the MTL named the server's texture
  files, so a complete download did not load. After a set has landed the CLI
  rewrites `mtllib` to the saved MTL and each `map_*` reference to the saved
  texture (exact name → channel word in the name → channel of the MTL key
  (`map_Kd` → base color) → the only texture when there is exactly one reference);
  what it cannot resolve stays as written and is reported
  (`material_reference_unresolved`). Only the two text files the CLI just wrote are
  touched, rewritten manifest entries carry `relinked: true` with their final
  digest, and `result.downloads.material_links` lists every link. ZIP bundles
  (keychain / fridge-magnet OBJ) and `--geometry-only` downloads are never
  rewritten. Stable file names were kept over "preserve the server's names" so
  scripts and the download manifest stay predictable.

## D-037 `stream -o` downloads in every output format

- Review F10: the ndjson branch printed the outcome and returned before the
  download ran, so changing `--format` changed the command's side effects. The
  download (and the project record) now happen before the format branch; the
  ndjson `outcome` line carries the manifest, a download failure is one `ok:false`
  outcome (exit code of the failure, task kept), and json/pretty behave the same.

## D-038 The write root also covers report-only tasks and the implicit history root

*Partly superseded by D-085: the history root is gone.*

- Codex review round 2 (R2-F01): `-o` on a report-only task (analyze-printability)
  returned through `saveReportOnly` before the workspace check; `project record`
  with `--workspace` equal to the project directory wrote `history.json` into the
  parent; `downloadAssets` created the output directory before refusing it. Now
  `saveReportOnly` receives the workspace and proves the file/`meta.json` path
  inside it before any `mkdir`; `downloadAssets` checks directory and planned leaves
  first and creates the directory after; `indexRootFor` decides the history root
  (explicit `--root`, else the project's parent) and, when it resolves outside the
  workspace, the project verbs (`project record`, task `--project`, `download
  --project`) record `metadata.json` and skip the index with
  `index.updated=false` + the reason (`index_dirty` warning) — nothing is created,
  locked or temp-filed outside the boundary. An explicit `--root` outside the
  workspace stays a refusal before any write.

## D-039 Material relinking resolves by source name and never guesses between groups

*Superseded by D-085: a reference resolves by the served name alone.*

- R2-F02: `byChannel` kept the first texture per channel, so two `newmtl` groups'
  `map_Kd` lines both pointed at `texture_0_base_color.png`. Every downloaded
  texture now carries the name the server served it under (`basenameOfUrl`), and a
  reference resolves only when exactly one texture matches, in this order: saved
  name; source name (case-insensitive); source stem (extension and directories
  ignored); channel word in the reference; channel of the MTL key; the only texture
  when the MTL has one distinct reference. Several matches for a rule are an
  ambiguity: the reference stays as written, the candidates are listed on the
  `texture_maps` entry (`method: "ambiguous"`), `material_links.status` is
  `incomplete` and `material_reference_ambiguous` is warned. The `newmtl` group of
  every map is recorded. The legacy `-o` layout uses the same resolver.

## D-040 Bookkeeping failures after a stream are part of its terminal outcome

*Partly superseded by D-085: `--save-json` is the only bookkeeping left.*

- R2-F03: a `--save-json` conflict or `--project` failure after the SSE stream had
  emitted task events surfaced as a bare error envelope without `event`/`sequence`.
  `streamAndReport` now runs save/record inside the same terminal handling: the
  failure becomes the single `outcome` (ndjson, next sequence) or the single
  envelope (json/pretty), keeps the task context, and when the stream itself ended
  in a failure the bookkeeping error rides along as a `bookkeeping_failed` warning.

## D-041 Task `-o` downloads carry a per-file manifest and keep the failure class

- R2-F04: `maybeDownloadV1`/`make` reported `files: []` on any download failure
  and the legacy downloader turned every fetch error into a plain `Error`, so an
  asset host 503 read as `local_io` without status while `model.glb` sat on disk.
  `downloadArtifacts` now returns `files` (key, path, bytes, sha256, status) and,
  on failure, throws a CliError with the *original* code/HTTP status/recovery and
  `result.downloads = { state: partial|failed, files }`; `maybeDownloadV1` and
  `make` merge that manifest instead of replacing it. Legacy `-o` error payloads
  therefore now carry `code`, `status` and `result.downloads` (they used to be
  `{name:"Error", message}`); the file layout and success output are unchanged.

## D-042 Task `-o` downloads are cancellable

- R2-F05: the legacy downloader never received the abort signal, so Ctrl-C during
  an asset transfer printed "interrupted" and then finished the download with
  exit 0. The signal now travels from every task verb, `make` and the legacy
  reporter into `fetchToTemp`; an abort stops the transfer, deletes the temp file,
  skips relink/sidecar and surfaces as `interrupted` (130) with the task id,
  submission, `next` and the files already committed. `index.ts` re-wraps a
  post-SIGINT failure as `interrupted` *without* dropping `result`/`recovery`.

## D-043 OAuth logins are identified by user id or a per-login id — never "unknown"

- R2-F06: D-029 bound OAuth profiles without `user_id` to the profile name, so a
  different account logged into the same profile replayed the old journal record.
  `meshy auth login` now mints a random `login_id` on every OAuth profile; a silent
  refresh preserves it, a new login replaces it. The journal identity is
  `subject:<user_id>` when the token endpoint reported one, else
  `login:<login_id>`. A profile with neither (written before login ids existed) has
  no verifiable identity: it may start new operations, but `beginOperation` refuses
  to replay an existing record for it (`operation_conflict`, `result.conflict:
  ["credential_unverified"]`, recovery `meshy auth login`). Migration is a
  re-login; nothing secret (token, login id) is written to the journal — only the
  one-way fingerprint. Supersedes the "profile name only" limitation in D-029.

## D-044 Deadline tests are deterministic

- R2-F07: the round-1 test "one GET within a 250 ms budget" used real timers and
  failed intermittently when `setTimeout` woke a fraction early. `pollUntilTerminal`
  already injects `now`/`sleep`; the tests now drive a fake clock (exact expiry,
  early wake, late wake, deadline-bound request timeout, read-timeout-bound failure)
  and the one real-timer smoke asserts only the invariant a real clock can prove:
  no GET *starts* after the deadline. The subprocess tests with slow headers/bodies
  (R03) are kept.
- Round 4 (test-only): the R03 subprocess check "expiry during the sleep" capped
  the poll count at two, but the final budget-cut sleep may wake a fraction before
  the deadline and issue one more deadline-bound GET — the early-wake case above —
  so it failed about once in six runs. It now asserts what a real clock can prove:
  every GET the server saw started within the budget, the second waited the full
  interval, a third can only be the deadline wake-up, and the counted polls match
  the GETs seen (at most one cut off by the deadline).
- 0.6.0: the "third GET ≥ 280 ms after the first" bound is dropped. Offsets are
  measured from the first GET the server sees, but the CLI's deadline starts
  earlier (runtime setup, ~20 ms on CI), so a correct deadline wake-up showed at
  277–278 ms and failed CI twice. Where the third GET lands is proven by the
  fake-clock early-wake test; the subprocess test keeps the bounds a real clock
  can prove.

## D-045 The legacy sidecar is published like an asset

*Partly superseded by D-086: a sidecar of the same task is replaced, and one is written after a partial transfer too.*

- Codex review round 3 (R3-F01): `writeMeta` wrote `meta.json` / `<stem>_meta.json`
  with a truncating `writeFileSync` after a preflight that could be minutes old,
  so a symlink or file planted in the output directory during the transfer was
  followed or overwritten — even outside `--workspace`. The sidecar now goes
  through the same rules as every asset: the real path is re-proven inside the
  root at publication time (symlink leaf refused), the JSON is published
  exclusively and atomically (`writeJsonFile` → `link`), and an existing file,
  symlink or directory is a `local_io` refusal that keeps the committed model in
  the manifest. Preflight remains an early exit, never a substitute for the
  publication check. `saveReportOnly` (directory mode) uses the same path.

## D-046 Legacy-schema post-processing runs in the task's context

*Superseded by D-080 (one schema).*

- R3-F02: only the v1 `maybeDownloadV1` wrapped download failures in the task
  context; the legacy reporter (`-o` on a default-schema `create`, `wait`, `get`,
  `stream`, `make`) let the raw error escape, so a paid create whose asset host
  answered 503 printed an error without the accepted task id. Every legacy
  post-processing call is now wrapped with `withTaskContext` / `wrapWithResult`:
  the legacy error payload keeps its shape (`name`, `message`, `code`, `status`,
  `hint`, `result`) and gains additive `task_id` and `operation_id` fields, the
  `result` carries the real `submission`, `next` and the partial manifest, and the
  `hint` (printed on stderr) is the resume/download command, which names the task.

## D-047 Source identity beats a generated file name

*Superseded by D-085: a reference resolves by the served name alone.*

- R3-F03: a saved-name match ran before the source-name match, so an MTL that
  referenced `texture_1_base_color.png` — the *server's* name for the image the
  CLI saved as `texture_0_base_color.png` — kept pointing at the wrong file and
  was reported `unchanged`/`complete`. The order is now: the server-side source
  name; then a saved file of that name *only if* its own source is unknown or the
  same name (a generated name that belongs to a different source is an ambiguity
  with an explanatory `note`); then source stem, channel word, MTL-key channel and
  the single-texture rule. Channel rules additionally refuse to decide when two
  distinct references compete for the only texture of that channel. The
  conservative fallback without source evidence (unit callers) is unchanged.

## D-048 Download finalisation shares the transfer failure handling

- R3-F04: relink, digest refresh and sidecar publication ran outside the
  per-artifact `try`, so a failure there reached the caller as a bare error and
  the manifest collapsed to `files: []` although every asset was on disk. The
  three steps now run under one handler (`finalisationFailure`): the thrown
  CliError keeps the original class, re-takes every committed file's digest from
  disk (a relink may have rewritten some), marks `relinked` from the digest
  change, reports `downloads.state = "partial"` with the full `files` list and
  names the step in `downloads.failed_step` (`relink` | `digest` | `sidecar`).
  `downloadAssets` (`meshy download`) does the same for its relink step.

## D-049 The material rewrite is cooperative with SIGINT

- R3-F05: the abort signal stopped at the HTTP transfer; the asynchronous relink
  that followed did not receive it, so a Ctrl-C during a multi-megabyte OBJ
  rewrite printed "interrupted" and then exited 0 with a published sidecar.
  `relinkMaterials` now takes the signal and `rewriteLines` checks it before the
  first read, after every chunk and before publication, removing its temp file
  and throwing `interrupted`; `downloadArtifacts`/`downloadAssets` check it again
  before the sidecar. The result is exit 130 with the task id, `next`, the
  committed files (digests re-taken) and `failed_step: "relink"`; the OBJ on disk
  is either the original or the fully rewritten file, never a partial one.

## D-050 Project file records are computed in the real-path frame

*Superseded by D-085: `--project` is gone.*

- R3-F06: `download --project` compared the downloader's real paths with the
  project directory as given, so a project reached through an alias (a symlinked
  parent, macOS `/var` → `/private/var`) produced `../…` relative paths that were
  filtered out: the asset was inside the project but `metadata.tasks[].files`
  stayed empty and a false `files_outside_project` warning appeared. Both sides
  are now resolved with `realpathLenient` before the containment test and the
  relative path (as `saveTaskSnapshot` already did); the user-facing paths in the
  result are unchanged. Files genuinely outside the project are still not recorded.

## D-051 Material heuristics compete on the texture they actually reach

*Superseded by D-085: there are no material heuristics.*

- R4-F01: channel competition was computed on the channel each reference
  *declared* (a channel word in its name, else the MTL key's channel), while
  resolution fell through: `map_Kd body_normal.png` declared normal, found no
  normal texture and fell back to the key's base color — the very texture
  `map_Kd eyes_diffuse.png` reached through its name — and the base-color
  competition set had never counted it. Two material groups were rewritten to
  one image and the report said `complete`. Resolution now runs in two passes
  over the whole MTL: every distinct (key, reference) pair is resolved on its
  own (`source_name` / `exact` / `source_stem` are *identity* evidence, the
  channel and only-texture rules are *heuristics*), then `arbitrate` vetoes a
  heuristic hit whenever any other distinct reference contends for that
  texture — by a hit of either kind, or as an ambiguity it could not decide —
  and when the same reference would land on different textures under different
  keys. Identity hits are never vetoed, so C05's source-name mapping, N04's
  multi-material set and the round-1 distinct-channel fallbacks are unchanged;
  a lone reference may still fall back by key. Vetoed references stay as
  written with `method: "ambiguous"`, `candidates: [<texture>]` and one `note`
  shared by the group; `material_links.status` is `incomplete` and the single
  `material_reference_ambiguous` warning states each reason once, naming the
  material groups. The order of the references is irrelevant.

## D-052 A project-record failure keeps the download result and says how to redo the record alone

*Superseded by D-085: `--project` is gone.*

- R4-F02: in `meshy download --project` the realpath / `indexRootFor` /
  `recordTask` phase ran after the download's try/catch, so a refused
  metadata.json replacement (a symlink planted during the transfer), a damaged
  metadata.json or a lock/permission failure surfaced as `local_io` with
  `result: null` although every asset was on disk. The phase is now wrapped
  (`projectRecordFailure`): the error keeps its class (code, exit code, HTTP
  status), carries the complete result — `source`, `selection`, `downloads`
  with the digests actually on disk, `unknown_urls`, `saved_json` — plus
  `project: { action: "failed", stage, recorded_files: [], error, recovery }`,
  and `error.recovery = { action: "record_project", automatic: false, command }`
  (also the `hint`), where `command` is the exact `meshy project record …`
  invocation with the task id, stage, resource, task type, status and the files
  that landed inside the project (`projectRecordCommand`). Nothing is rolled
  back, re-downloaded or re-submitted, and `index_dirty` keeps its meaning
  (metadata committed, history index not). What can be seen before the
  transfer is refused before it (`preflightProject`: metadata.json must exist,
  be a regular file and parse as a project; `--stage` must not be blank) with
  "nothing was downloaded" and no request. The task verbs' `--project`
  attachment reports the same `record_project` recovery and hint on failure.

## D-053 `make`'s reported identity is asserted against the journal (R4-T01)

- Test-only. The round-3 C06 make scenarios had both POSTs return the same task
  id and only checked `operation_id` for presence, so a future regression that
  reported step 1's id would have passed. `tests/codex-review-round4.test.ts`
  runs the two-step text chain with distinct step ids under both schemas, for an
  asset 503 and for a SIGINT during the final download, and checks
  `result.task_id`, `submission.operation_id`, `executed[-1].operation_id` and
  the legacy top-level `operation_id` against the *last* accepted journal
  record, `executed[0].operation_id` against step 1's record, the refine
  payload's `preview_task_id` against step 1, and the request sequence
  POST GET POST GET GET. C06 keeps the create/wait/get/sidecar/SIGINT scenarios.

## D-054 A recovery command carries the original write boundary

*Superseded by D-085: no recovery command records a project.*

- R5-F01: `projectRecordCommand` emitted `meshy project record …` without the
  invocation's `--workspace`. Replayed after a repair, the command wrote where
  the original could not: with a workspace equal to the project, the original
  records metadata and skips the parent's history index (`index_dirty`), while
  the recovery refreshed that index and created its lock outside the boundary.
  The helper now takes the resolved absolute workspace and appends
  `--workspace <path>` (shell-quoted like every other argument); both callers —
  `download`'s `projectRecordFailure` and the task verbs' `attachToProject` —
  pass it. A recovery never reaches further than the command that failed; it is
  not made to succeed by dropping a constraint. Without an explicit workspace
  nothing is appended and the parent index is refreshed as before. The tests
  replay the command verbatim (nothing appended), including a workspace path
  with a space and a quote character.

## D-055 One reference is one file: keys are reconciled before textures compete

*Superseded by D-085: there are no material heuristics.*

- R5-F02: the same reference under two MTL keys — `map_Kd shared.png`
  (heuristic hit on the only base color) and `map_Bump shared.png` (ambiguous
  between two normals) — had only its *hits* compared across keys, so the base
  color line was rewritten while the normal line stayed, splitting one file into
  two. `arbitrate` now runs in two steps. Step 1 reconciles every reference
  across its keys: identity evidence (source name, safe saved name, source stem)
  is key-independent and wins as before; otherwise each key's channel rule yields
  a candidate set (a hit is a set of one, an ambiguity its candidates, a key
  whose channel has no texture contributes nothing) and all sets must be the same
  single texture — if not, every line of that reference stays as written with
  `method: "ambiguous"`, its own candidates and one note that spells out what
  each key would have made of it ("one reference names one file"). Step 2 is the
  round-4 rule: a heuristic hit is vetoed when any other distinct reference
  contends for the texture. The reviewer's 8 × 2 matrix (identity + heuristic,
  ambiguous rival, same reference with two hits / hit + ambiguity / same identity
  / same fallback, distinct channels, identity with an ambiguous rival) is a
  repository test; D01, C05, N04 and the round-1 relink cases are unchanged.

## D-056 The task verbs check the project inside the recovery context

*Superseded by D-085: `--project` is gone.*

- R5-F03: `attachToProject` resolved `--project` (metadata present, inside the
  workspace) before its try block, so a project whose metadata.json vanished
  between the preflight and the record step failed with `local_io` and a bare
  `wait` hint — task id, submission and journal intact, but no way to redo the
  record — across legacy/v1 × get/wait/stream/create --async/sync create (the
  damaged-JSON branch already had `record_project`). The recovery context (task
  id, journal operation, stage, resolved workspace) is now built first, then two
  distinct checks run inside the phase: a project that no longer resolves inside
  the workspace (or became a symlink) is a *boundary* failure — the error names
  the task and operation, says nothing was recorded and how to proceed, but hands
  out no command that would write across the boundary; everything else
  (`assertProjectMetadataPresent`: metadata.json missing or not a regular file
  after the preflight, a damaged file, a lock, a full disk) is *repairable* and
  gets the one `meshy project record …` command with `--operation-id` and the
  original `--workspace` (also the `hint`, so the legacy payload carries it).
  Nothing is re-submitted, no `project init` is suggested for a project that was
  valid, and `index_dirty` still means only "metadata committed, history index
  not". `meshy download --project` applies the same metadata assertion before its
  record step, so a metadata.json that disappears during the transfer is
  `local_io` with the record_project recovery rather than an API-style
  `not_found`.

## D-057 The write boundary is frozen before the first request

*Superseded by D-085: the root is checked on real paths, not frozen.*

- R6-F02: every containment check re-resolved the root (`--workspace`) with
  realpath at check time. A workspace directory swapped for a symlink to another
  tree while a request was in flight — or the alias a workspace was given
  through re-pointed — made root and target move together, so the check passed
  and the task snapshot, metadata and history landed outside the boundary the
  user had authorised; `get` and `create --async` reported success. The root is
  now an `AuthorisedRoot` frozen when the global flags are read (before any
  request or write): its real path and the identity (device, inode) of the
  physical directory behind it (`freezeRoot`). `resolveWithinRoot` given such a
  root never resolves it again: it first proves that this very directory is still
  at that path (a directory, same identity — a symlink or a different directory
  there is refused, D-057 message "changed since the command started"), then that
  the target's real path lies inside the frozen real path. The frozen root flows
  through every write: `--save-json`, `-o` downloads (`downloadArtifacts`,
  `downloadAssets`, sidecar, report-only), `make`, `mesh prepare-print`,
  `project` commands, and the task verbs' project attachment, whose project is
  written through its proven real path. Without a workspace the project directory
  itself is frozen at the start of `get`/`wait`/`stream`/`create` (a project
  that is not initialised is refused before any request) and of `download`.
  Stable aliases (macOS `/var` → `/private/var`, a symlinked parent, a workspace
  given through a symlink that keeps pointing at the same directory) resolve to
  the same physical directory and pass as before; the recovery command still
  carries the workspace as the user named it.

## D-058 The download command re-validates the project inside the frozen boundary

*Superseded by D-085: `--project` is gone.*

- R6-F01: `download --project` only checked that `metadata.json` behind the
  project path was a regular file, so a project directory (or its parent)
  replaced by a symlink to an outside project during the asset transfer was
  followed: the outside metadata was rewritten and the command exited 0 with a
  mere `files_outside_project` warning. Before any project lock, snapshot or
  metadata write the project is now resolved against the frozen boundary (the
  workspace, or the project directory itself when no workspace is given) and the
  record is written through its real path. A failure there is a *boundary*
  failure distinct from a repairable metadata problem: exit 11 / `local_io`, the
  complete download result (source, selection, manifest with on-disk digests,
  saved_json) is kept, `project.action = "failed"` with the reason and
  `recovery: null` — no `meshy project record` command is offered, because the
  only one that would succeed is one that writes across the boundary — and
  nothing is disguised as `index_dirty`. Assets already downloaded stay where
  they landed. Missing/damaged metadata after the preflight keeps the
  `record_project` recovery of D-052/D-056.

## D-059 Timestamps and counts a server sends as null read as 0

- Live verification (real account, 2026-09-08): the Creative Lab endpoints
  return `finished_at: null` (and may return null for the other "not yet"
  fields) while a task is IN_PROGRESS, whereas the v2 endpoints return 0. The
  task schema accepted only a number with a default for *absence*, so every
  `creative-lab … get`/`wait` on a running task failed with "unexpected task
  shape" (v1 `error.code: "server"`, HTTP 200) until the task had finished — a
  `wait` could never poll through. `progress`, `preceding_tasks`, `created_at`,
  `started_at`, `finished_at` and `expires_at` now accept null and absence alike
  and normalise both to 0, the value the v2 endpoints already use; the v1 task
  view keeps showing a timestamp that has not happened as `null`. The body
  captured live is `tests/fixtures/creative-lab-lamp-prototype.in-progress.json`
  and `tests/live-verification.test.ts` (L01) replays it through the schema and
  through `creative-lab lamp prototype get`/`wait`. Verified live afterwards: a
  keychain prototype created and waited on immediately polled through three
  IN_PROGRESS states to SUCCEEDED; the lamp prototype's `get`/`wait` and the lamp
  build completed.

## D-060 The legacy `-o` layout names Creative Lab parts and bundles like `meshy download`

*Superseded by D-082: `-o` is built on `meshy download`'s enumeration, so there is one naming.*

- Live verification (real account, 2026-09-08): the task verbs' `-o` downloader
  (`downloadArtifacts`, the 0.2.0 layout) derived every `model_urls` file name
  as `model.<key>`, which is right for format keys (`glb`, `obj`) but wrong for
  Creative Lab builds: the lamp parts landed as `model.lamp_stl` /
  `model.base_stl` and the keychain build's OBJ — which the server delivers as
  a ZIP bundle (model.obj + model.mtl + texture.png) — as `model.obj`, an
  extension no slicer or loader accepts. `meshy download` already named them
  `lamp.stl`, `base.stl`, `model.obj.zip` through the product-aware
  `modelAsset` mapping in artifacts.ts; that mapping is now shared: the legacy
  enumerator asks it for the file name and expected format (product taken from
  the task type), keeps its own slot keys (`model_lamp_stl`, `model_obj`) in
  `saved_files`/the manifest, and a ZIP bundle is neither relinked nor renamed
  by content type. `tests/live-verification.test.ts` (L02) covers both products;
  the same tasks re-downloaded live produce `lamp.stl`/`base.stl` (byte-identical
  to the mis-named files) and `model.obj.zip`.

## D-061 The supported Node floor is 22.12, and it is one number, not three

- `engines.node` was raised from `>=20` to `>=24` in `7edf056` ("chore: upgrade
  Node and dependencies") as a side effect of a dependency bump, not because any
  code needed Node 24. Checked on 2026-09-22: the only runtime gate in the tree
  was `REQUIRED_NODE_MAJOR = 24` in `doctor.ts`; `@types/node@^22` typechecks
  clean and the full suite is 563/563 on Node 22.22.0. The real floor is the
  strictest dependency, `commander@15` at `>=22.12.0`.
- The overstated floor was not a warning, it was a silent downgrade. npm resolves
  an unpinned install to the newest version whose `engines` the current runtime
  satisfies, so `npm i -g meshy-cli` on Node 22 installed **0.1.3** — the last
  version declaring `>=20` — with no warning at all. Reproduced against the live
  registry. Users then read `meshy --version` as 0.1.3 and reported the CLI as
  stale; agents read `engines` and reported it as incompatible.
- `engines.node`, `.node-version`, the CI `check` job and `doctor`'s floor are now
  all 22 / 22.12.0, and `tests/version.test.ts` pins `engines.node` to the value
  `doctor` enforces so the two cannot drift again. The smoke matrix is
  `[22, 24, 26]`: the floor, the current release line, and the next one.
- Reviewer check: `engines.node` must equal the strictest `engines.node` among
  `dependencies` — raise it only when a dependency or a used API forces it, and
  publish a release at the same time, because every version left behind the floor
  is what npm will hand to users below it.

## D-062 Everything user-facing that names the npm package reads it from package.json

- The same tree is published twice, as `meshy-cli` and — after `npm pkg set name`
  in `release.yml` — as `@meshy-ai/cli`. Both declare the same `meshy` and
  `meshy-cli` bins, and npm refuses to relink a bin owned by another package.
- The update notifier hardcoded `npm i -g meshy-cli@latest`, so an `@meshy-ai/cli`
  user who followed its advice got `EEXIST: file already exists` on
  `<prefix>/bin/meshy-cli` and no upgrade. Observed 2026-09-22.
- `version.ts` now exports `PACKAGE_NAME` alongside `VERSION` from the same
  package.json read, and the notifier derives `REGISTRY_URL`, `UPDATE_COMMAND`
  and its message from it — the alias checks and upgrades itself. Both scoped URL
  forms (`@meshy-ai/cli/latest` and `@meshy-ai%2Fcli/latest`) return 200.
- Not fixed in code, because it cannot be: installing both packages still
  collides. README says install one, and how to switch. Retiring the alias is a
  publishing decision, not a code change.

## D-063 `--format` follows the destination: pretty on a TTY, json everywhere else

- Reported 2026-09-22: `meshy balance` typed at a terminal answers with
  `{ "balance": 2357 }` spread over three lines. Surveyed the CLIs on the same machine — `gh release
  list`, `npm view`, `kubectl config get-contexts`, `docker` all render a human
  shape by default and keep the machine shape behind `--json` / `-o json` /
  `--format`. `aws` is the counterexample, and it is configurable. A CLI whose
  default face is raw JSON braces is the outlier, not the norm.
- The fix is the default, not the contract. `--format` untyped now resolves to
  `pretty` when `process.stdout.isTTY` and `json` otherwise. Every agent, script,
  pipe, redirect, `$(...)` and CI run reaches the CLI through something that is
  not a TTY, so the bytes they read are unchanged; `--format json` / `--json`
  still force it, and SKILL.md already told agents to pass it.
- Two traps this had to clear before it was safe:
  - commander carried `.default("json")` on the option, which made "not typed"
    indistinguishable from `--format json`. The default is gone from the option
    and lives in `parseOutputFormat`; `runtime.ts`'s duplicate `normalizeFormat`
    was deleted rather than taught the same rule twice.
  - legacy `-o <file>` renders through `emit()` with the same format, so a
    TTY-derived `pretty` would have silently landed in a file every caller reads
    back as JSON. `GlobalFlags.formatExplicit` records whether `--format` was
    actually typed; an untyped format writes JSON to a file whatever the
    terminal would have shown. `--save-json` was never affected — it has its own
    writer. Both branches are covered in `tests/output.test.ts`.
- Side effect, and the point: the update notifier's two channels finally
  separate. `attachUpdateNotice` already skipped `pretty`, so a human now gets
  one stderr line instead of a `_notice` blob inside their output *and* the line;
  a pipe still carries `_notice` in the JSON.
- Ceiling: `renderPretty` is a recursive `key: value` dump. Right for `balance`
  and `doctor`, thin for a 30-field task. Reach for a real table renderer when
  someone complains about a specific command, not before. (Raised by D-066:
  someone complained about `meshy make`.)
- Reviewer check: anything that writes to a file or is consumed by a machine
  must not read `flags.format` without also honouring `flags.formatExplicit`.

## D-064 Colour is a property of the stream, and the machine formats never have it

- Follows D-063: once `pretty` is what a person actually sees, the output should
  look like the CLIs it sits next to. Added in `src/internal/color.ts`, ~50 lines
  and no dependency — four SGR codes do not justify one.
- The decision table, in order: `FORCE_COLOR` (on, unless `0`), then `NO_COLOR`
  (off), then `TERM=dumb` (off), then whether the stream is a TTY. Both env vars
  are the cross-ecosystem conventions and users expect them to work here too.
- Painted against the stream the text is going to, never a global flag:
  - stdout, `pretty` only — `meshy doctor` in a terminal;
  - stderr for the `error:` / `hint:` lines and the update hint, so
    `meshy ... | jq` still shows a red error while `2> log` stays clean;
  - `json` / `ndjson` take the painter and ignore it, pinned by a test — this is
    the one that would silently corrupt every agent reading stdout;
  - anything written to a file renders unpainted, because `--format pretty -o
    notes.txt` must not put control codes on disk. `render()` therefore defaults
    to the plain painter and only the two stdout call sites opt in.
- Palette, deliberately small: keys dim, `null` dim, and whole-value state words
  (`ok`/`SUCCEEDED`/`true` green, `FAILED`/`error`/`false` red,
  `PENDING`/`skipped`/`IN_PROGRESS` yellow). Matched on the entire value, case
  insensitively, so a prompt reading "a failed robot" is never repainted.
- Reviewer check: a new writer must pass the painter for *its own* destination.
  `painterFor(process.stdout)` in something that writes to stderr or a file is
  the bug this table exists to prevent.

## D-065 A typed `--output-schema v1` means JSON, even on a TTY

*Superseded by D-082: the flag is gone.*

- The principle ENG-3488 settles on: an agent gets structured JSON, a person
  gets a readable view. The TTY default (D-063) covers almost every agent,
  because a subprocess pipe is not a terminal. It misses agents that run in a
  pseudo-terminal, which would now see the human view.
- The gap was real. SKILL.md's rule says "add `--output-schema v1 --format
  json`", but most of its examples carry only `--output-schema v1`. With
  `pretty` becoming a view that drops fields (D-066), copying one of those
  examples inside a PTY would hand an agent text it cannot parse.
- The rule, in `resolveFormat` (`runtime.ts`), in this order:
  - `--json` → json;
  - a typed `--format` → that format;
  - untyped, with a typed `--output-schema v1` → json;
  - otherwise → the TTY default.
- No person types a schema version, so typing it identifies a machine.
  `formatExplicit` stays false, so the `-o` rule from D-063 is unchanged.
  Commands that are v1 by default (`doctor`, `download`, …) do not count: only
  the typed flag does.
- The other direction: recovery commands are written for agents and carry
  `--output-schema v1`. A person copying one would now get braces. So in
  `pretty` the `hint:` line goes through `forHumans()`, which drops
  `--output-schema v1` and `--format json|ndjson`. The views read the same in
  both schemas, so the flags only get in the way. The envelope's
  `recovery.command` is untouched.

## D-066 `pretty` is a view per command; progress is a line per stream

- Reported 2026-09-23 (ENG-3488): `meshy make "a lovely baby husky"` printed
  two stderr lines, stayed silent for seven minutes, then dumped 13 `key: value`
  lines. Five of them were 450-character signed URLs and two were epoch-ms
  timestamps. It read like a log. `gh`, `vercel`, `docker` and `kubectl` all
  separate an I/O layer (TTY, colour, progress) from per-command views; this
  CLI had the first half (D-063/D-064) and not the second.
- `src/internal/views.ts` holds the views: pure functions of
  `(command, value, painter)`, dispatched on the dotted command name from the
  command context. The command call sites did not change: `emit` /
  `emitEnvelope` send `pretty` through `renderView`, and json/ndjson never reach
  it.
- Legacy needed no special case. Tasks are normalised through `toTaskView`, so
  a legacy summary and a v1 result of the same command render identically
  (pinned in `tests/human.test.ts`). Legacy's JSON bytes are untouched. Whether
  the default schema should become v1 is a separate, breaking decision.
- What a view shows: status, the full task id (people copy it), time, credits
  only when the server reported them (`null` is unknown, never "0"), and a
  one-line asset summary. URLs are never shown; `--json` carries them.
  - `make` without `-o` ends with a dim `tip:` holding the exact
    `meshy download …` command for this task, since re-running `make` would
    bill again.
  - `make` does not download by default, deliberately.
  - `make` shows the chain's estimate, not the last step's `consumed_credits`,
    because the latter would read as the total.
- The v1 envelope keys are for machines, so `pretty` hides them.
  - `warnings` become `warning:` lines on stderr.
  - A v1 error prints only its `error:` / `hint:` lines, now painted.
  - The hint falls back to `recovery.command` when there is none, so an
    interrupted `make` says how to resume.
- Progress (`src/internal/progress.ts`) has one mode per destination:
  - live on a terminal: `\r` redraw, spinner, clock, width-truncated, frozen as
    ✓ / ✗;
  - plain lines elsewhere: one per status change instead of one per poll. Now
    also shown for legacy `wait` and for `make`'s polls, which used to print
    nothing;
  - nothing under ndjson. Before this, `make` wrote step lines even under
    ndjson.
  - Downloads get a live-only spinner that is erased on completion, because
    the view lists the saved files.
  - `clearActiveProgress()` runs before log lines, and `stopActiveProgress()`
    before SIGINT and error output, so no half-drawn line is left behind.
- `auth` now opens a command context like every other command, so its
  results get views (`✓ Logged in to Meshy`, the balance in credits, `~` paths)
  instead of `status: logged_in / credential: … / balance: balance: n`.
  The browser and device logins show a live-only spinner while they wait on the
  person. The JSON shapes are unchanged (auth stays bare JSON), and so is
  `Enter code … at …`.
- Errors raised before any context existed (unknown flag, typo'd command, and
  until now every auth failure) resolved an untyped `--format` to json even on
  a TTY. They now follow the same `resolveFormat` rule as success. Commander's
  own copy of the error line is suppressed (`outputError`), because the unified
  exit already prints it; each error used to appear twice on stderr.
- Unchanged, and still pinned: json/ndjson bytes, file output unpainted, the
  `-o` JSON rule, the legacy `-o` report (`report.ts`) outside `pretty`, and the
  `Enter code … at …` device-login line meshy-3d-agent matches.
- Reviewer check: a new command gets a readable result from the fallback for
  free. Add a view in `views.ts` only when its payload has URLs, timestamps or a
  list shape. A view must return `null` for a payload it does not recognise,
  never a guess.


## D-067 Refine pins only what every refine target accepts

- Refine inherits its model from the preview, and the text-to-3d task GET does
  not return `ai_model`. The API refuses `remove_lighting` on a refine whose
  model cannot honour it, and `texture_resolution` 4k/8k on a model without HD
  textures — so a meshy-6-lite preview answered every default refine with 400.
- The standalone refine therefore pins `enable_pbr: true` and GLB output only.
  Omitting `remove_lighting` changes nothing on meshy-6/7: the API's default
  there is lighting removal on. Omitting `texture_resolution` gives the API's
  2k; ask for 4k with the flag.
- `make` keeps 4k and `remove_lighting: true`: it created the preview itself
  without `ai_model`, so it knows the preview runs on `latest`. Its resume and
  pending-step commands now carry `--texture-resolution 4k` so a resumed chain
  produces what an uninterrupted one would.

## D-068 A failed status request is retried at the next tick; `Retry-After` paces polling

- The API docs' task-lifecycle guidance: a failed status request (timeout,
  429, 5xx) does not mean the task failed — try again at the next poll; the
  poll interval is the `Retry-After` header when present. The API sends it on
  task reads and on 429.
- `pollUntilTerminal` retries a `TransportError` in the connect/request/body/
  timeout phases and any HTTP 429 or 5xx, sleeping `Retry-After` when sent and
  the local backoff otherwise, never past the deadline. A refused redirect,
  4xx other than 429, and a malformed task still end the wait at once.
- The outcome says what happened: `result.wait.failed_polls`,
  `result.wait.last_poll_error` and a `poll_retried` warning; an outage that
  outlasts `--timeout` is `timed_out` (exit 8) naming the last failure, never a
  bare `server` error. `--timeout 0` stays a single query that reports its
  failure as-is.
- The default budget stays 600 s (resumable with `wait`); the help and docs
  now say the API advises waiting up to 60 minutes and how to ask for it.

## D-069 409 is `conflict`, exit 14

- The API answers `DELETE` of an IN_PROGRESS task with 409 (credits for a
  started task are not refundable). It used to fall through to `server`,
  exit 1, which reads as "the server broke".
- `conflict` is a new error code with its own exit code, 14 — appended, so no
  existing code moves. The task `delete` verbs attach `recovery.command` (the
  resource's `wait`). The top-level `delete` does not know the resource, so its
  `recovery` is `{action: "wait"}` with no command: a `recovery.command` is
  always runnable verbatim, and a `<resource>` placeholder is not.
- The hint does not say "delete again". A running task cannot be stopped and
  its credits are spent; deleting it once it finishes is permanent and refunds
  nothing, so waiting is for the result, and a later delete is only for a user
  who wants the result gone.

## D-070 Inline models are glTF only

- The API accepts an inline (`data:`) model only as glTF (`model/gltf-binary`,
  `model/gltf+json`); `model/obj` and `model/stl` data URIs are refused, and an
  FBX cannot travel as a data URI (as `application/octet-stream` it is taken
  for a GLB). The CLI sends every local file inline, so a local
  `.stl`/`.obj`/`.fbx` was a 400 after the round trip — or a task built on the
  wrong format. The API has no upload endpoint to use instead.
- Every model input except the GLB-only ones (rigging, uv-unwrap) now declares
  `formats: ["glb", "gltf"]` with a `formatsHint` naming the alternatives (an
  http(s) URL, which the API fetches and checks itself, or `--input-task-id`):
  remesh, convert, resize, retexture, analyze/repair-printability.
  multi-color-print takes only GLB or FBX at all, so it declares `["glb"]`.
  URLs are not format-checked locally.
- A `data:application/octet-stream` URI — the MIME type the API docs suggest
  for inline models — is identified by its bytes: a GLB (glTF magic) passes,
  anything else is refused like the file it came from.
- The API docs say data URLs "bypass extension checks"; for inline models
  they do not.

## D-071 `meshy delete` covers everything but Creative Lab; Creative Lab "delete" is a cancel

- The shared `DELETE /openapi/v2/text-to-3d/:id` accepts a task of any
  resource except Creative Lab, which it answers with 404 (those products have
  their own per-stage DELETE). The help, the `resources` index and the root
  help now say so, and a 404 names the Creative Lab command.
- The per-product Creative Lab DELETE does not delete: it moves PENDING or
  IN_PROGRESS to `CANCELED` (refunding PENDING only) and refuses a finished
  task with 400. Its verb now reports `canceled: true, deleted: false`.

## D-072 The animation task type is `animate`

- The API reports animation tasks as `type: "animate"`; the registry said
  `"animation"`, so `download --task-json` could not match a saved animation
  task to its resource.

## D-073 The animation catalog is the documented library endpoint

- `animation-catalog list` now calls `GET /openapi/v1/animations/library`, the
  endpoint the API docs publish for this purpose: free, authenticated, a
  complete list, with server-side `search` (name or key), exact `category` and
  `sub_category`, and `action_ids` lookups. D-008's local search is gone, and
  so is the anonymous transport it needed.
- Items are passed through as the API returns them (`action_id`, `name`, `key`,
  `category`, `sub_category`, `preview_url`); `rig_type`, `is_default` and
  `is_free` are no longer reported, because the public endpoint does not
  return them. `result.search_scope` is `"server"`; `fetched`, `total` and
  `authenticated` are dropped.
- The command now needs a credential and is no longer a local command for the
  update check.

## D-074 Auto Split and Usage are v1-only commands

- `auto-split` is a task resource on `/print/split` with the full verb set;
  `usage tasks` is a one-page query on `/usage/tasks`. Both are new, so both
  speak only the v1 envelope (as D-002 did for the S1 commands).
- Auto Split's connector tuning without `--connectors true` is refused rather
  than sent to be ignored, and `by_parts` / `by_color` without a prompt fail
  before the request. Thin-wall reinforcement after a cut is always on in the
  API and has no flag.

## D-075 More Creative Lab products, and one without stages

- vinyl-figure and brick-figure follow figure (no build options); keycap's
  build needs the prototype's `candidate_id` and takes `head_size_mm` /
  `vertical_offset_mm` / `base_model` options; fidget-pixel's prototype needs
  `type` and takes no `remove_background`, and its build takes board options
  and `output.format` 3mf. Every option range the API documents is checked
  before the request, as for the existing products.
- fidget-collapsible has no prototype/build pair: one POST on the product
  root. It is registered as `creative-lab.fidget-collapsible` with
  `creativeLab.stage: null`, commanded as `meshy creative-lab
  fidget-collapsible <verb>`; the two-stage list (`CREATIVE_LAB_PRODUCTS`) stays
  two-stage only.
- keycap's `model_urls.obj_zip` is a ZIP bundle, named `model.obj.zip` like the
  keychain/fridge-magnet OBJ bundle (D-060).
- keychain's `name_text` (engraving, prototype stage) is limited to 10
  characters counted as code points after trimming, matching the API.

## D-076 New request parameters follow the existing flag conventions

- API booleans on resource commands stay `--flag <bool>` (`--alpha-thumbnail`,
  `--remove-background` on the image commands, `--connectors`); Creative Lab
  keeps its presence flags.
- A parameter the API documents as ignored or refused in a combination is
  refused locally with a usage error rather than sent: `--max-depth` with
  `--style cartoon`, text-to-3d preview-only flags on refine, `--target-polycount`
  outside smart-topology, `--geometry-resolution 2k|4k` with smart-topology,
  `--ultra-mode` together with `--geometry-resolution`, two print sizes at once,
  `--texture-image-urls` with `--texture-prompt` or without `--should-texture
  true`.
- Smart topology sends `model_type` without `ai_model` (the API picks
  meshy-t2) and `target_polycount` 10,000 unless asked otherwise, on text-to-3d
  as on image-to-3d: the rigging-friendly count image-to-3d already used,
  instead of the API's 4,000, so the two commands default alike.
- `balance` reports `monthly_credits`, `permanent_credits` and
  `monthly_resets_at` (null when the API omits them); the legacy payload gains
  them only when the API sends them.

## D-077 `delete` is an `action` in the resources index

- The v1 `resources` index listed the top-level `delete` as kind `local` with
  `endpoint: null`, which reads as an offline helper. It is a destructive API
  call. It is now kind `action` (a one-off API call that changes state) with
  its endpoint, and `counts` gains `action`. The entry keeps its keys and its
  place at the end of `items`.

## D-078 `--ai-model` picks the Smart Topology model: meshy-t2 or meshy-t2.5

- Smart topology now has two models, so "the mode is the model" no longer
  holds for it. image-to-3d and text-to-3d preview take `--ai-model
  meshy-t2|meshy-t2.5`, with `--model-type smart-topology` only. Standard mode
  keeps no model flag (other models stay reachable through `--data`), and
  multi-image-to-3d gets none: the API offers no Smart Topology there.
- Without `--ai-model` nothing changes: the request carries no `ai_model` and
  the API picks meshy-t2.
- `target_polycount` is checked per model before the request: meshy-t2
  100–15,000, meshy-t2.5 100–30,000. image-to-3d had no local range check
  before.
- Polycount default: meshy-t2 keeps the CLI's 10,000 (D-076). meshy-t2.5 sends
  none and gets the API's 15,000. The 10,000 pin exists because meshy-t2's own
  default (4,000) is too low for rigging; meshy-t2.5's is not, and pinning
  10,000 would quietly cap a model picked for denser meshes. The default
  follows `--ai-model`; a model set only through `--data` gets the meshy-t2
  default, which meshy-t2.5 also accepts.
- The checks run on the merged payload, so `--data` meets the same rules. A
  Smart Topology `ai_model` without `model_type: "smart-topology"`,
  `topology: "quad"` with smart-topology (its output is triangle-only; chain
  `remesh --topology quad` for quads) and an out-of-range polycount are usage
  errors (exit 2).
- Credits are meshy-t2's: 5 for a mesh only; image-to-3d with 2K or 4K textures
  15, with 8K textures 20. A text-to-3d refine of a meshy-t2.5 preview works
  like one of a meshy-t2 preview.

## D-079 Smart Topology defaults to Meshy T2.5

- Supersedes the omitted-model and flag-only polycount defaults in D-076 / D-078.
  On image-to-3d and text-to-3d preview, `model_type: "smart-topology"` now
  sends `ai_model: "meshy-t2.5"` when no model was supplied. This aligns the
  CLI with 3D Agent's Smart Topology generation.
- Conditional defaults run after defaults, raw JSON and flags have merged,
  so `--data` and flags select models consistently. Explicit model and
  polycount values survive; flags continue to take precedence over JSON.
- T2.5 leaves `target_polycount` omitted for the API's 15,000 default and
  accepts 100–30,000. Explicit `meshy-t2` retains the CLI's 10,000 default
  and 100–15,000 range. Standard generation and standalone refine retain
  their existing model defaults.
- Keep the public API's canonical model ID `meshy-t2.5`; the CLI does not
  introduce a renamed alias. Public API model names need not follow billing
  SKU conventions from the image-generation endpoints.

## D-080 The v1 envelope is the only output schema

*Partly superseded by D-082: the `--output-schema` no-op is gone too.*

- Supersedes the two-schema split in D-002 and the per-command defaults it
  listed: since 0.5.0 every command — the task resources, `make`, `balance`,
  `delete`, `api`, `resources`, the `auth` verbs included — prints one
  `meshy.cli/v1` envelope. The `legacy` data model (bare 0.2.0 payloads, the
  `-o` status report on stdout, the additive `{name, message, code, hint}`
  error payload, `_notice.update` decoration) is removed, not deprecated.
- `--output-schema v1` stays accepted as a hidden no-op so the recovery hints
  and skill examples already in the wild keep working; `--output-schema legacy`
  is a usage error (exit 2) whose message names the removal and the six keys.
  D-065 keeps its one remaining effect: a typed `--output-schema v1` with an
  untyped `--format` still means JSON on a TTY. Hints and recovery commands no
  longer carry the flag; `forHumans()` still strips it from old ones.
- Behaviours that only existed in the legacy model go with it: `get` of a
  FAILED/CANCELED task exits 0 (`ok: true`, status in `result.task.status`);
  `-o` on a JSON command (balance, api, delete, list, auth) is refused with
  the `--save-json` pointer instead of writing the payload to a file; a wait
  that times out before any status arrives is the `timed_out` error envelope
  (still exit 8, still naming the task).
- Why now: the split made the default shape unknowable from the command name,
  put a machine-only flag on every call in the skill, and existed only for
  pre-0.3 scripts. The CLI is 0.x and its callers are agents reading the
  envelope; the exit-code change for FAILED tasks is the one real break and
  rides the 0.5.0 bump.
- Tests that iterated `["legacy", "v1"]` now iterate `["bare", "v1"]` (with and
  without the flag) and assert the same envelope in both arms.

## D-081 `-o` saves the primary files; `--all-assets` saves everything

*Partly superseded by D-082: keys and file names are now the `meshy download` ones.*

- `-o <dir>` used to write every URL of the task. On a model → remesh → rig →
  animate chain that was about 250 MB: each GLB's texture maps were saved again
  as PNGs, the rig came as FBX and GLB, plus six bundled walking/running clips
  (downloaded since 0.3.0), and animate added an FBX copy of its clip.
- Default set: every `model_urls` format the task produced, except
  `pre_remeshed_glb`; the thumbnail, images, motion and `processed_*` outputs;
  the `rigged_character_*` / `animation_*` result in GLB (FBX only when no GLB
  exists); texture maps only when a delivered model does not embed them. GLB,
  USDZ and the ZIP bundles carry their maps, and STL, 3MF and VOX have none.
  OBJ, glTF, FBX and blend are not assumed to carry them.
- What stays on the server is listed as `{key, reason}` under
  `result.downloads.skipped` and in `meta.json`. `meta.json` keeps the full
  task, so `meshy download --task-json meta.json --asset <key>` fetches it.
  `--all-assets` (global, directory only, refused without `-o`) restores the
  0.5.0 set.
- A file path now picks the asset of that format: first among the selected
  files, then the alternate formats. The documented `make "…" -o car.glb` used
  to bill the chain and then refuse to write, because the refined task has a
  GLB, a thumbnail and textures. A path that matches nothing or several files
  is still refused.
- Classification reads the legacy slot keys (`model_*`, `texture_*`,
  `basic_animations_*`, `rigged_character_{glb,fbx}_url`, …). They are the
  stable `downloads.files[].key` contract of `-o`. Switching to the selective
  downloader's `enumerateAssets` would rename the files `-o` writes.
- `-o` and `--all-assets` are now listed in the help of the verbs that
  download (task create/get/wait/stream, `make`). The description no longer
  claims a "status report" on stdout, which has been the envelope since 0.5.0
  (D-080).

## D-082 No compatibility layers: one schema flag-free, one asset model, one metadata version

- The CLI is 0.x with a small user base, so 0.6.0 drops what only existed for
  0.2.0 callers and the retired Python skill instead of carrying it.
- `--output-schema` is an unknown option (it was a hidden no-op since 0.5.0),
  and D-065's "a typed schema means JSON" rule goes with it. `forHumans()`
  strips only `--format json|ndjson` from hints.
- `--ultra-mode` is gone; `--geometry-resolution 2k` is the Ultra pass. A raw
  `ultra_mode` still rides `--data`.
- `-o` is built on the selective downloader: `downloadTaskAssets` takes the
  assets from `enumerateAssets`, picks `selectDefaultAssets` (the D-081 rules,
  plus per-view/alpha thumbnails left out when a primary one exists) and writes
  them with `downloadAssets`. As a result:
  - `downloads.files[].key` and `downloads.skipped[].key` are the stable keys
    (`model.glb`, `texture.0.base_color`, `result.basic_animations.walking_glb_url`);
  - paths are real paths;
  - file names are the asset names (`rigged_character.glb`, `walking_glb.glb`);
  - models are content-checked;
  - a report task writes the report itself.

  A file path takes the asset of that format, or a sole image it can transcode;
  any other mismatch is refused instead of renamed. `LEGACY_KEY_ALIASES` and the
  0.2.0 key patterns are gone: `meshy download --asset` takes stable keys only.
- `project` reads `schema_version: 2` only. A Python-helper `metadata.json` is
  refused rather than migrated, and `migrated_from_legacy`, `legacy_format` and
  the `metadata_migrated` warning are removed.
- Pretty views render v1 results only (no bare task bodies, array list bodies or
  top-level `elapsed_seconds`).
- Removed as dead code:
  - `channelOfTextureKey`, `RESOURCE_NAMES`, `TASK_RESOURCE_IDS`,
    `TOP_LEVEL_TASK_RESOURCE_IDS`, `taskResourceByCommandPath`
  - `CREATIVE_LAB_SINGLE_PRODUCTS`, `CREATIVE_LAB_STAGE_NAMES`,
    `UV_UNWRAP_FACE_CEILING`
  - `getLogLevel`, `runDoctor`
  - the camelCase `resolveImageFields`/`resolveModelFields` API
  - unused type aliases
  - `HttpFetch` (balance uses `requestJson` like every endpoint)
  - the lamp prototype `text` guard

  `noUnusedLocals` is on so that leftovers fail the build.
- `legacyEndpoint` is renamed `endpoint`. `docs/skill-parity/` (the parity
  tracking against the retired skill) is deleted; this log moved to
  `docs/decisions.md` and the fixtures to `tests/fixtures/`.
- Tests that ran each case with and without `--output-schema` run it once. The
  tests that only checked 0.2.0 shapes, legacy key aliases or the
  `endpoint-contracts.json` mirror are deleted.

## D-083 Image generators texture by default; `inspect faces` measures a local model

*Partly superseded by D-115: the public task response has `output.face_count`, and the task sources judge it.*

- meshyd defaults `should_texture` to true on image-to-3d and multi-image-to-3d
  (v1 and v2). The CLI's draft-first `should_texture: false` default was a
  CLI-only divergence: an agent that forgot the flag paid for a white mesh, and
  `make` disagreed with the command it runs. Both commands now leave
  `should_texture` to the API. The game-ready texture settings (PBR maps, 4k)
  ride unless the flag or `--data` turns texturing off; `toDefaults` receives
  the parsed `--data` for that. Texture settings on an untextured run are
  refused after merging (`texturing.ts`), so `--data` and flags meet the same
  rule. `--should-texture false` is the draft.
- The public task response has no `face_count`. meshyd stores it, and the
  rigging ceiling reads it, but it is not exposed. So the task sources of
  `inspect faces` could only answer `unknown`.
- `--model <file>` counts the triangles of a local `.glb`/`.gltf` from the glTF
  JSON:
  - every mesh instance of the default scene counts;
  - strips and fans count `n - 2`; points and lines count nothing;
  - accessor counts are read without decoding, so compressed files count too.

  The count matches the outputs it was checked on: 982,320 for an image-to-3d
  model, 15,500 after remesh. A task source that answers `unknown` now hints at
  `--model`. A failing model suggests `remesh --model-url <file>`. D-009 still
  holds: a missing count is never 0.

## D-084 A pose on a nano-banana model warns that the ratio is not used

- meshyd renders an A/T pose on every non-GPT image model at 3:4
  (`api_image_generation_handlers.go`, since the endpoint's first version). It
  overrides `aspect_ratio` without an error or a warning. GPT Image models keep
  the ratio. Measured live with `--aspect-ratio 16:9`:
  - nano-banana-2 with t-pose came back 896×1200;
  - gpt-image-2 with t-pose came back 1536×864;
  - nano-banana-2 without a pose came back 1376×768.
- The request is still sent; the envelope carries a `pose_aspect_ratio` warning
  whenever a pose meets a nano-banana model and the ratio is not 3:4. That
  includes the 1:1 default. `--pose-mode` help says the same.
- `CreateSpec.warnPayload` is the hook. It reads the merged payload, so a
  `pose_mode` sent through `--data` (image-to-image has no flag for it) warns
  too.


## D-085 Less machinery: no project store, a plain write root, one relink rule, a small notifier

- The CLI is 0.x with few users, and three subsystems had grown to defend cases
  nobody hits. They are cut back to what a caller sees.
- `meshy project` (`init | record | show | list | rebuild-index`) and
  `--project`/`--stage` on the task verbs and `download` are gone. With them go
  `metadata.json`, `history.json`, the `task_<id>.json` snapshots, the
  `record_project` recovery and the journal's `project` field. The layout came
  from the retired Python skill. `-o` (with `meta.json`) and `--save-json`
  already keep what a task produced, and the Meshy account keeps the history.
- `--workspace` is a plain directory. Every write target is resolved on real
  paths against it before anything is created: the deepest existing ancestor is
  realpath'd and a symlink leaf is refused. For a create this happens before the
  POST. The frozen root (`AuthorisedRoot`, `freezeRoot`, `assertRootIntact`:
  device/inode captured at start and re-proven after the request) is gone. It
  only guarded a workspace swapped for a symlink while a request was in flight,
  and the local user can write there anyway. `mesh prepare-print` proves its
  dependency copies once, before any directory is created.
- OBJ material links follow what Meshy delivers. A live remesh to OBJ gives
  `mtllib model.mtl` (the name the CLI saves) and `map_Kd texture_0.png` (the
  served name of the image the CLI saves as `texture_0_base_color.png`). A map
  line is pointed at the saved texture when exactly one texture was served under
  that name. Anything else stays as written and is warned
  (`material_reference_unresolved`). The OBJ is never rewritten; an `mtllib`
  that names no saved MTL is reported. The channel, stem and only-texture
  heuristics and their arbitration are gone, along with the `method` and
  `candidates` report fields.
- The update notifier keeps its contract: a cache file, a detached child that
  asks npm at most once a day, and one stderr line for a person at a terminal.
  Nothing goes to stdout or the envelope. Versions compare as plain `x.y.z`.
  `shouldRunUpdateCheck` lives beside the notifier and takes the local commands,
  so it is testable without starting the CLI.
- Sizes: `update-notifier.ts` 440 → 134 lines, `material-links.ts` 639 → 141,
  `paths.ts` 207 → 109; `project-store.ts` (552) and `cmd/project.ts` (146) are
  deleted. The tests that only exercised the removed paths are deleted: the
  project store, the boundary swaps (review rounds 5 and 6) and the relink
  arbitration.

## D-086 Rerunning `-o` for the same task passes; its recovery is that rerun (ENG-4886)

- An agent that reran `get <id> -o <dir>` got exit 11 for its own files: the
  task had succeeded and nothing was charged twice, but every target already
  existed. A transfer that failed part-way (exit 7 on the second asset, exit 130)
  handed out `meshy download … --output-dir <dir>`. That command had a
  placeholder, and run as written it hit the same files.
- The sidecar is the record of what an `-o` saved: `resource`, the task, and
  `saved_files` (real paths). If the sidecar at the target belongs to the same
  resource and task, the files it lists are that task's own, and a rerun
  replaces them atomically (`DownloadAssetsOptions.replace`). The new sidecar
  lists this run's files plus the earlier ones still on disk, so a default run
  after an `--all-assets` run keeps the textures recorded.
- Anything else already at a target is refused before any transfer: exit 11,
  `local_io`, `choose_path`. That covers files with no sidecar, a sidecar of
  another task, and an unreadable sidecar. Nothing is compared by content: the
  OBJ set's MTL is rewritten after landing, so its bytes never match the served
  file.
- A transfer that fails part-way still writes the sidecar for the files that
  landed (`downloads.metadata_path`). Its recovery is the same `-o` again:
  `meshy <resource> get <id> -o <abs path>`, with `--all-assets` and
  `--workspace` when they were given. Paths are absolute and single-quoted
  where needed, so the command runs verbatim from any directory. `make` uses the
  final step's resource. A refusal before any transfer carries no rerun.
- A create can never own another run's files: a new task has a new id. Its
  preflight now also refuses an `-o` whose sidecar exists, before the POST, so a
  rerun of `create … -o dir` does not pay for a task and then fail to save it.
- Not covered: a process killed hard mid-transfer leaves files without a
  sidecar. A rerun then names them, and they have to be deleted first.

## D-087 The China site is a region of the same account; DeepSeek Harness tags itself

- One Meshy account works on both sites; only the hosts differ (`api.meshy.cn`
  and `meshy.cn` for sign-in). So `api.meshy.cn` is a production host and shares
  `credentials.json` with `api.meshy.ai`: a login on either site serves both,
  and the China host never lands in `credentials.dev.json` with staging.
- `meshy auth login --region cn` (or `MESHY_REGION=cn`) signs in at `meshy.cn`
  and stores `region: "cn"` on the profile. Every later command resolves its
  default bases from `MESHY_REGION`, else the active profile's region, else
  global, so an agent that cannot carry an environment variable from one shell
  call to the next still reaches the right site. An explicit
  `--base-url-v1/v2` or `MESHY_BASE_URL_*` wins over the region, as before.
- A login stores the region of the base it actually used, including a resumed
  device flow, whose base comes from the cached flow. `--region global` (or a
  new login without it) drops the stored region.
- DeepSeek Harness sets `DSH_SHELL=1` on every model shell call but lets a
  plugin add only `DSH_*` variables, so its Meshy plugin cannot set
  `MESHY_CLI_CLIENT`. Without that variable, such a call is tagged `dsh` in the
  User-Agent. An explicit `MESHY_CLI_CLIENT` still wins.

## D-088 Secrets are sealed under an OS-held key; a store the CLI cannot write is never refreshed; a host can hand over the session

- Stored secrets are AES-256-GCM ciphertext under one 32-byte master key the OS
  keeps: the login Keychain on macOS (through `/usr/bin/security`, so the
  item's trusted application does not change when Node does), DPAPI on Windows
  (through Windows PowerShell), the Secret Service on Linux when a session bus
  exists. Where that store is missing, locked or refuses the write, the key is
  a `0600` `master.key` file, and once that file exists it is used for every
  later seal. Each sealed value names its key store, so a profile stays
  readable after the store in use changes. The file keeps kind, masked hint,
  expiry, region and account in the clear, so `auth list` and the region
  lookup never need the key. No dependency is added.
- The sealed file is `credentials.v2.json` (`credentials.v2.dev.json`), not the
  pre-0.8 `credentials.json`. Sealing that file in place would hand older CLIs —
  still pinned by skills published before this release — a file with no
  usable credential; they would sign in, write plaintext, and the next 0.8
  write would seal it again, so the two would take turns forcing a login. 0.8
  reads the old file until its first write, then moves the profiles over and
  deletes it. It moves rather than copies: two stores holding one refresh token
  would each rotate it, and the API ends a login whose rotated-out refresh token
  is presented again. An older CLI signs in once more and keeps its own login.
- The API replaces the refresh token on every refresh. A sandboxed agent shell
  that refreshed, then failed to save the result, spent the stored token, and
  the next command ended the login — the reason agents in DeepSeek Harness had
  to sign in again in nearly every session. Before refreshing, the CLI now
  probes the credentials directory with a real file (a sandbox or a Windows ACL
  is not always visible to `access(2)`). If it cannot write there it does not
  refresh: a valid token is used as it is; an expired one is exit 3 saying where
  to refresh it, with the stored login intact. `auth login` checks the same
  before any flow starts, so nobody approves a login that cannot be kept.
- The refresh window grows from 60 seconds to 30 minutes, so every command
  starts with at least that long left and a long `wait` does not outlive its
  token. (D-095 narrows it to two thirds of the lifetime for a token that lives
  less than 45 minutes.) A refresh also keeps the profile's `region` (it used to drop it,
  moving a China-site login to the global site an hour after sign-in) and
  `account`.
- DeepSeek Harness lets a plugin add only `DSH_*` variables to a shell call, and
  its sandbox cannot write the config directory. Its Meshy plugin keeps the
  login on the host, refreshes it there, and gives each call
  `DSH_MESHY_CREDENTIAL` (used as-is, after `--api-key-file` and before the
  stored profile; never refreshed or stored), `DSH_MESHY_REGION`,
  `DSH_MESHY_SUBJECT` (journal binding) and `DSH_MESHY_STATE_DIR` (operation
  journal, which a create cannot proceed without). `auth status --show-token`
  is how the host reads the credential, the way `gh auth token` serves other
  tools.
- Logins ask for `openid profile email`, and `auth status` / `auth list` report
  `account` from the API's userinfo. It is shown, never relied on: a site that
  does not grant the scope, a pre-0.8 login and an API key report `null`, and
  the scope is not part of the granted-scope check.

## D-089 One process's refresh does not break the others

- The API ends the previous access token the moment a refresh issues a new
  one. With the 30-minute refresh window (D-088), a refresh in one process (a
  terminal, another agent, the DeepSeek Harness host) broke every other holder
  of the old token: a running `wait`, or a host-provided credential, until the
  next read.
- The refresh now runs entirely under the credentials lock, as lark-cli does:
  under the lock the CLI re-reads the profile and adopts a token another
  process already refreshed, so parallel commands spend the refresh token once.
  The B3 adoption after a failed refresh stays for CLIs before 0.8.1, which
  refresh outside the lock.
- From the refresh request to the save, forced exits (a second Ctrl-C, the end
  of SIGTERM / SIGHUP's grace period) wait (`withExitHeld`). A process killed
  after the API answered but before the save would leave only a spent refresh
  token, and the next refresh would end the login.
- After a 401 with an OAuth token, from the store or from a host, the transport
  asks for the token stored now for the same login (profile login id; for a
  host credential the profile whose user id or login id is `DSH_MESHY_SUBJECT`)
  and retries once when it differs and has not expired. A 401 is answered
  before the request is acted on, so the retry cannot repeat a create. Bodies
  that cannot be read twice (none today) are not retried. Another account's
  token is never used.
- The Windows key store (DPAPI through Windows PowerShell) waits up to 30 s
  instead of 5 s. PowerShell took 3–5 s to start on CI runners, so a cold or
  busy machine could fall back to the key file when sealing, or fail to open a
  stored login. DPAPI never prompts; the Keychain and the Secret Service keep
  5 s, since a locked keychain may.

## D-090 Retexture picks Meshy N1 with `--ai-model`; N1 flips the texture defaults (ENG-5144)

- Meshy N1 (`ai_model: "meshy-n1"`) is a retexture model. It makes a 2K base
  color texture from reference images only: one `image_style_url`, read as the
  front view, or 1–4 `multiview_image_urls`, the first the front and the rest in
  any order. It costs 10 credits and takes models within the face limit in the
  API docs (5,000,000 faces at launch, to be raised). The
  API answers 400 for N1 with a text prompt and no image, `enable_pbr: true`,
  `texture_resolution` 4k or 8k, `hd_texture: true` without a resolution, and
  `remove_lighting` with any value.
- `--ai-model` is a choice list, like the Smart Topology flag (D-078). It offers
  `latest`, `meshy-7`, `meshy-6` and `meshy-n1`: the models the CLI's defaults
  work with. The retired meshy-5 is not offered; the API refuses it.
  meshy-6-lite stays reachable through `--data` only, as before. It refuses the
  4k default too, and giving it a 2k default is a separate change.
- Every other model keeps the game-ready defaults: PBR maps on, a 4k base color,
  and the meshy-7 pin for multi-view. For N1 the defaults layer sends
  `enable_pbr: false` and `texture_resolution: "2k"` and pins no model, so N1
  with multi-view stays N1. The defaults flip per model instead of changing for
  everyone. They exist so a game-engine import carries the full map set at 4k.
  Dropping them globally would hand every Meshy 7 caller a 2k base color only,
  to suit a model that nobody gets by accident: N1 runs only when it is named,
  so its defaults can follow its name.
- The defaults read the model where the merged payload takes it from: the
  flag, else `--data`. Before this change, `--data '{"ai_model":"meshy-n1"}'`
  reached the API but carried the PBR and 4k defaults, a 400. Now it gets the
  N1 defaults, so `--data` stays the escape hatch it is documented to be.
- An explicit ask N1 cannot honour is refused before the POST (exit 2), as in
  D-076: a text prompt, `enable_pbr: true`, 4k or 8k, `hd_texture: true`,
  `remove_lighting`. A prompt beside an image in `--data` is refused too: v1
  would drop it without a word. A request with no reference image says N1 needs
  one. The checks run on the merged payload, so `--data` meets the same rules
  (D-078, D-083). Nothing is rewritten to what N1 can make: a quiet downgrade
  would return something other than what was asked for.
- `--ai-model latest` or `meshy-6` with `--multiview-image-urls` is refused
  locally: those values are the flag's own. An `ai_model` in `--data` beside
  multi-view is left to the server's gate, like the meshy-7 pin it overrides.
- The face limit is not checked locally. The CLI cannot count a remote model,
  and the API refuses a known count over the limit before the task starts.
  `meshy inspect faces --model` measures a local GLB.

## D-091 image-to-3d and multi-image-to-3d pick the texture model with `--texture-model`; the texture defaults follow it (PRO-4335)

- The v1 Image to 3D and Multi-Image to 3D creates take `texture_model`, the
  texture model apart from the geometry (PRO-4249, PRO-4277). `--texture-model`
  is a choice list: `meshy-7`, `meshy-n1`, `meshy-6-lite` on image-to-3d;
  `meshy-7`, `meshy-n1` on multi-image-to-3d, which the API limits to the
  multi-view texture models. `meshy-6` is not offered: the API takes it only as
  the Meshy 6 geometry's own, and that geometry is retiring. Omitted, nothing is
  sent and the geometry's own texture model runs, so no default changes.
- The texture defaults follow the texture model that runs: `texture_model`
  where the merged payload takes it from (the flag, then `--data`), else the
  geometry's own, read from `ai_model` the same way (Meshy 7.1, latest, T2.5
  and T2 → Meshy 7; Meshy 6 → Meshy 6; Meshy 6 Lite and the retired Meshy 5 →
  Meshy 6 Lite). Meshy N1
  gets `enable_pbr: false` and `2k`, Meshy 6 Lite `enable_pbr: true` and `2k`,
  everything else the game-ready PBR and 4k, as D-090 did for retexture. So
  `--data '{"ai_model":"meshy-6-lite"}'`, which used to carry a 4k default
  the API refuses, now sends 2k. On the 2k-only models a `--data`
  `hd_texture: true` gets no 2k default: the API takes `texture_resolution`
  over `hd_texture`, so the default would run that 4k ask at 2k without a
  word; left alone, it meets the refusal below.
- An ask the texture model that runs cannot honour is refused before the POST
  (exit 2), on the merged payload so `--data` meets the same rules: for Meshy
  N1 a texture prompt, `enable_pbr: true`, 4k/8k, `hd_texture: true`,
  `remove_lighting: true` and a quad remesh; for Meshy 6 Lite (picked, or the
  meshy-6-lite geometry's own) 4k/8k, `hd_texture: true` and
  `remove_lighting: true`; on multi-image-to-3d a `texture_model` of `meshy-6`
  or `meshy-6-lite` sent through `--data`. These mirror the API's 400s (meshyd
  `api_image_to_3d_texture_model.go`, `native_texture_rules.go`).
  `remove_lighting: false` asks for nothing the model cannot do and is sent. A
  quad remesh means one that runs: `should_remesh` as sent, else the API's
  default for the model (off on latest, Meshy 6, 7, 7.1, T2 and T2.5; on for
  Meshy 6 Lite), so `topology: "quad"` with no remesh is sent, as the API
  takes it.
- Two refusals are the CLI's own, stricter than the API, and both only with
  the `--texture-model` flag: `hd_texture: true` beside an explicit `"2k"`
  (the API runs it at 2k; as D-090), and the flag on an untextured run (the
  API ignores `texture_model` there; the CLI refuses it with the other texture
  settings, so a texture model asked for never vanishes). A request without
  the flag gains no refusal for a body the API accepts: `--data` with
  `should_texture: false` and a `texture_model`, or with `hd_texture: true`
  beside `"2k"`, is sent as it was before the flag existed.
- `create --help` ends with the "choose models by project" guide shared by
  every Meshy integration (geometry + texture model per project, with the
  Models page link) and a short note on how that command reaches each row.
  `--ai-model` is unchanged: Meshy 6 Lite as a geometry stays on `--data`.

## D-092 The User-Agent names the AI agent running the command

- Usage is split by agent, not only by client: a request says which AI agent
  ran the command, read from the variables agents set on the commands they
  execute. It is a statistic and decides nothing; like the rest of the
  User-Agent it is self-reported.
- The agent goes inside the parentheses, after the Node version:
  `meshy-cli/0.8.4 (win32 x64; node v22.12.0; agent cursor)`. The readers we
  know of take only the platform from the parentheses (the account settings
  page, its first token) and the tool name from after them (the API's
  `client_host`), so what they derive stays the same; a server that stores the
  raw header now stores the segment too. After the parentheses stays
  `MESHY_CLI_CLIENT`'s, as before.
- Only requests to Meshy carry it, decided by where the request goes. API
  requests carry it when their base origin is Meshy's (`meshy.ai`, `meshy.cn`
  and their subdomains); the transport follows no redirect and refuses a URL
  outside its base, so that origin is the only one reached. An API base
  elsewhere (a custom `MESHY_BASE_URL_*`, a server on this machine included,
  since nothing says whose it is) gets the string without it. Sign-in (OAuth, device), the
  preflight of an image or model URL given as input, and asset downloads
  follow redirects to wherever they lead, so they send the string without it
  too, exactly as before (platform, Node version, `MESHY_CLI_CLIENT`).
- The id comes from a fixed list (`cursor`, `claude-code`, `codex`, `copilot`,
  `gemini-cli`, `kiro-cli`, `opencode`, `hermes-agent`, `dsh`, `cline`,
  `roo-code`), with an optional surface from a small fixed list
  (`claude-code/desktop`, `codex/desktop`, `cursor/cloud`, `copilot/vscode`).
  Only markers with first-party evidence are read: the agent's docs, source
  or shipped code. Markers a human's terminal also carries (`TERM_PROGRAM`,
  `VSCODE_*`, `CLAUDECODE` alone, the retired `CURSOR_TRACE_ID`) and user
  configuration are not. Claude Code's surface comes from
  `CLAUDE_CODE_ENTRYPOINT`, folded into the list; raw values are never sent.
- An agent that sets only `AI_AGENT` is named by it, cut to lowercase
  letters, digits, `.` and `-` (at most 32). Claude Code's `_harness` form,
  set on the hooks and MCP servers it starts rather than on its model's
  commands, does not count.
- One agent inside another inherits the outer one's variables. Command-line
  agents are checked before IDE agents (Cursor running `claude -p` is Claude
  Code), and `AI_AGENT` last, since some agents keep an existing value.
- `MESHY_CLI_AGENT` names the agent explicitly, for one with no marker, or
  `none` turns detection off; an invalid value is ignored and `doctor` warns.
  `doctor` reports the agent and the variable that decided it, never a value.
- Inside DeepSeek Harness the request still ends in `dsh` after the
  parentheses (D-087) while servers that read only that part are in use; the
  agent segment says `dsh` too.

## D-093 Requests honor HTTPS_PROXY, HTTP_PROXY and NO_PROXY

- Node's fetch ignores the proxy variables unless Node itself was started
  with `NODE_USE_ENV_PROXY=1` (22.21+, 24+). Cursor's sandbox allows the
  network only through a proxy it names in those variables, so every command
  there failed at its first request (`oauth_network`), and the Meshy plugin
  had to start the CLI with `NODE_USE_ENV_PROXY=1`, which needs a newer Node
  than the CLI requires.
- At start, before any request, the CLI reads `https_proxy`, `HTTPS_PROXY`,
  `http_proxy`, `HTTP_PROXY` and `no_proxy`, `NO_PROXY` (lowercase first, as
  curl and undici do). When either proxy is set it installs a global
  dispatcher once, so every fetch goes through it: the API, sign-in,
  downloads, input URL checks, and the update check's child process, which
  starts through the same entry point. Without a proxy variable nothing
  changes.
- The dispatcher is undici's `EnvHttpProxyAgent`. `https:` URLs use
  `HTTPS_PROXY` (a CONNECT tunnel) and fall back to `HTTP_PROXY`. `http:` URLs
  go to an `http://` proxy as plain forwarded requests, as curl sends them, so
  a proxy that only forwards still works. undici tunnels through an
  `https://` proxy for every URL; curl would forward `http:` there, and the
  only `http:` targets are a custom `MESHY_BASE_URL_*` (usually this machine,
  which goes direct) and an input URL a user gives; Ark accepted this limit
  on 2026-11-09 rather than a hand-written forwarding client. `NO_PROXY` is
  passed as given, so `*` still means every host.
- This machine always goes direct: `localhost`, `127.0.0.0/8` and `::1`, as
  Go's `net/http` does (Ark, 2026-11-09). A custom `MESHY_BASE_URL_*` on
  loopback is a development server, and its credential would otherwise cross
  the proxy in the clear. `NO_PROXY` cannot express a range, so a thin
  dispatcher in front sends loopback hosts to a plain agent and everything
  else to `EnvHttpProxyAgent`.
- A proxy value undici cannot use (not `http://` or `https://`, no host, a
  query, a bad escape) does not fall back to going direct: every request
  fails before it leaves, with an error that names the variable and never its
  value, which may hold a password. The check builds the proxy agent undici
  would build, so nothing it accepts is refused. Local commands still run.
  Sign-in and downloads report the same message, and sign-in points at the
  proxy variables rather than at another way to sign in.
- A request the proxy refuses (a CONNECT answered other than 200, a forwarded
  request answered 407), or whose `https://` proxy fails the certificate check
  (a name mismatch, which undici wraps as `UND_ERR_PRX_TLS`; an untrusted or
  expired certificate, which arrives as its own errno), never reached Meshy:
  the transport records it as never sent (`not_submitted`), not as a
  submission whose outcome is unknown, and the error says it was the proxy.
  Other TLS failures with the proxy (an `https://` proxy URL pointing at a
  plain HTTP port, say) are still recorded as unknown, the conservative side.
  undici reports refusals only by message; `tests/proxy.test.ts` pins the
  messages of the version in the lockfile.
- undici is a dependency for this alone. Node's own `http.setGlobalProxyFromEnv`
  does the same, but Node 22 does not have it (24.20 does); one code path
  covers every Node the CLI supports (22.12+), and the global dispatcher is
  what Node's built-in fetch uses on both 22 and 24.
- The transport's own rules are unchanged: it still follows no redirect and
  refuses a URL outside its base. The proxy only carries the request, and for
  `https:` URLs it sees a CONNECT tunnel, not the request.

## D-094 `meshy view` shows a local model in a browser viewer served on 127.0.0.1

- Agents deliver a `.glb`, but some hosts cannot show one: an editor tab may
  only say "binary file", and a terminal has nothing to render with. Hosts with
  a browser panel or a default browser can show a page. `view` turns a local
  `.glb`/`.gltf` into that page. It is local only, with no API call and no
  credential, so it is in `LOCAL_COMMANDS`.
- One server shows one model. `/` is the page, `/model.glb` (or
  `/model.gltf`) is the file, and `/env.hdr` is the lighting environment. For a
  `.gltf`, the buffers and textures beside it (`.bin`, `.png`, `.jpg`, `.jpeg`,
  `.webp`, `.ktx2`) are also served, resolved with `realpath` and kept inside
  the model's folder. Nothing else on disk is reachable: not the folder's
  sidecars (which hold signed URLs), not other files, and not links out of the
  folder. The server binds 127.0.0.1 and answers only GET and HEAD with a
  `127.0.0.1` or `localhost` Host header, which blocks DNS rebinding. Its
  responses carry no CORS headers, so other origins cannot read them.
- The page aims for a neutral studio look rather than a debug view: Neutral
  tone mapping, a studio environment, a key light with a soft ground shadow,
  fills scaled to the model, a 35° camera framing the bounds, and a dark radial
  backdrop. The numbers live in `viewerPage()`, set so a white surface stays
  below clipping. Post-processing (AO, bloom) is left out to keep the page
  small. The first animation clip, if any, plays.
- An untextured preview often has no material and no normals. glTF's default
  material is white and fully metallic, which reads as a flat, overexposed
  shape, so a file without materials renders as matte grey clay. Missing
  normals are computed (smooth), as glTF asks of the viewer.
- three.js and its addons come from jsDelivr at a pinned version, and the
  import map carries each file's SRI hash. Bundling three.js would add about
  1 MB to the package for one command. The environment map ships in the
  package instead (`assets/viewer-env.hdr`, 512×256, about 0.5 MB), so the
  lighting works wherever jsDelivr does. It is built from Poly Haven's CC0 "Decor Shop" by
  `scripts/make-viewer-env.mjs`.
- `view` prints the envelope (`result.url`) once the server listens, then
  keeps serving until Ctrl-C (exit 0) or 30 minutes without a request.
  `--detach` starts the same server in a detached child, waits for its URL and
  returns at once with `detached: true` and the child's `pid`. That is the form
  an agent uses: one command, one URL to open in its browser panel.
  `--no-open` skips the default browser (`MESHY_CLI_NO_BROWSER` does as well).
- Reviewer check: a new route must not widen what the server reads beyond the
  one model and, for a `.gltf`, the files of the listed types inside its
  folder.

## D-095 The refresh window follows the token's lifetime

- D-088's 30-minute window assumed an access token that lives longer than 30
  minutes. The API now also issues access tokens that live 15 minutes
  (`expires_in: 900`). Such a token is always inside a 30-minute window, so
  every command refreshed it before running, and a quick run of commands (an
  agent working through a batch) hit the token endpoint's per-address limit
  with HTTP 429.
- The window is now 30 minutes or two thirds of the token's lifetime,
  whichever is shorter (`refreshSkewMs`). A 15-minute token is refreshed with
  10 minutes left, still enough for the default 10-minute `wait`; a token that
  lives 45 minutes or more keeps the 30-minute window, so nothing changes for
  it.
- The lifetime is `expires_at - issued_at`. Logins and refreshes now record
  `issued_at` in the profile. A profile saved by an older CLI has none and keeps
  the 30-minute window until its next refresh records one; an older CLI that
  refreshes the profile drops it again, which only costs one extra refresh.
- A `wait` longer than the token's remaining life still ends on its 401, as
  before; refreshing during a wait is separate work.
- Reviewer check: a change to the window must keep a fresh token outside it,
  or every command refreshes again.

## D-096 Relief: one v1 resource, a depth map asset, and the API's rules checked before the request

*Partly superseded by D-121: a local photo over 20 MB is refused before it is
sent.*

- `relief` is a task resource on `/openapi/v1/relief` with the full verb set
  and task type `relief`. Its `image_url` takes the photo formats the API
  accepts (JPG/JPEG, PNG, WebP), the same list as the Creative Lab photos
  (`PHOTO_FORMATS`). The 20 MB, 32 × 32 px and aspect-ratio limits are left to
  the API, which answers 400 without charging.
- Flags follow D-076: the API booleans are `--remove-base <bool>` and
  `--color-mapping <bool>`. `should_generate_model: false` is `--depth-only`,
  a presence flag: `--should-generate-model false` would read backwards for
  the one value anyone sends, and `--data` still reaches the field. Nothing is
  pinned; a flag left out is left out of the request, so the API's defaults
  (low, 60 mm, GLB + STL) apply.
- Every documented range is checked on the merged payload, `--data` included.
  `--mesh-resolution` is parsed as a number and must be an integer, so 1500.5
  is refused rather than truncated. `target_formats` must be a non-empty list
  of the documented lowercase values without repeats. `base_thickness_mm` is
  0.1-10, or left out or 0 with `remove_base: true`.
- Refused as D-076 refuses settings the API would not use: `removal_threshold`
  without `remove_base: true`, `bend_axis` / `bend_angle` without a convex or
  concave bend, and every model setting with `--depth-only` (the variant
  stays: it shapes the depth map). `carving_depth_mm: 0` with
  `remove_base: true` is a request the API documents and runs (an empty
  model, still billed), so it is sent with an `empty_model` warning rather
  than refused.
- `--color-mapping true` with only STL / 3MF formats is sent as asked, with a
  `color_not_in_formats` warning: those formats carry no color, but the API
  still returns the texture.
- The TaskView gains `depth_map_url` (null for other resources), so a v1
  envelope saved without `--include-raw` still names the depth map. The asset
  is `depth_map` (kind `depth_map`, file `depth_map.png`); `-o` saves it with
  the models, and a depth-only task saves it alone. It is never transcoded:
  sharp would flatten its 16 bits to 8, so a request for `.jpg` keeps the PNG
  under its own extension (`extension_corrected`).
- `--model-format` naming a format the task lacks now lists the formats it has
  (or says it has no model file). The 402 hint names both causes the API gives
  it, no credits or a plan without the endpoint.
- A relief task cannot be the input of another endpoint (403); the help, the
  usage guide and the skill say so. Its own `relief delete` is the documented
  delete; the shared `meshy delete` was not checked against relief tasks.
- Reviewer check: a new rule must come from the API reference, and must hold
  for the same field in `--data`.

## D-097 On Windows a workspace is not a directory whose name differs only in case

- NTFS can make a single directory case-sensitive (`fsutil file
  setCaseSensitiveInfo <dir> enable`, or a directory WSL created). In one,
  `ws` and `WS` are two directories. The containment check compared paths
  with `filepath.Rel`, which ignores case on Windows, so a file in `C:\p\WS`
  passed as inside `--workspace C:\p\ws`: a download, `--save-json` or `mesh
  prepare-print` (`--in-place` included) could write outside the workspace.
- 0.8.8's check (`path.relative`) ignores case on Windows as well; the Go CLI
  is stricter on purpose. Both paths are resolved first, which gives each
  existing directory the case it has on disk. A path is then inside the
  workspace when it starts with the workspace spelled the same way, or when
  the file system says one of its existing ancestors is the workspace
  directory (`os.SameFile`, the check that already lets a case-insensitive
  volume take any spelling). macOS and Linux compared exactly before, so
  nothing changes there.
- Refused now, accepted by 0.8.8: on Windows, a workspace that does not exist
  yet, typed in a different case from the output path (`--workspace C:\Out
  -o C:\out\m.glb`). Nothing on disk says yet whether the two will be one
  directory. Typing them alike works.
- Reviewer check: a containment check goes through `inside` and `below`
  (`within`, `Within` or `Contains`), never `filepath.Rel` alone. The tests
  in `internal/files/paths_windows_test.go` and
  `internal/cmd/mesh_windows_test.go` must run on CI: on GitHub Actions they
  fail, rather than skip, when they cannot make a case-sensitive directory.

## D-098 An -o file name that is only an extension is refused before any request

- Extensions are read as 0.8.8 read them, with Node's `path.extname`
  (`js.Extname`; `path.win32` on Windows): `meshy view`, `download` / `-o`
  and local file inputs. Under that rule a name that is only a dot and an
  extension (`.glb`, `.png`) has none, where `filepath.Ext` found one.
- So `-o out/.glb` names no format. 0.8.8 found that out only after the task
  had finished, a paid create included, and then refused the path or, for
  an image, saved it as `.png.png`. The Go CLI refuses such a file name as a
  usage error before any request: it checks where `-o` is read
  (`outputFlag`, shared by `create --wait`, `tasks get` / `wait` / `stream`
  and the Creative Lab commands, and `downloadCommand`), since the path
  alone decides. A name `LooksLikeFile` takes for a file, such as `.hidden`,
  is refused the same way; `.hidden/` is a directory.
- `mesh prepare-print -o` names the OBJ it writes and is not affected.
- Reviewer check: a command that saves a task's files with `-o` builds its
  `saveFiles` in `outputFlag` or `downloadCommand`, never elsewhere;
  `TestOutputThatIsOnlyAnExtensionSendsNothing` asserts no request is sent.

## D-099 The Go CLI reads the proxy variables as D-093 says

- Every client of the Go CLI used Go's `http.ProxyFromEnvironment`, which
  differs from D-093 where it matters behind a proxy: an `https:` URL uses
  `HTTPS_PROXY` alone, so with only `HTTP_PROXY` set every API call,
  sign-in and download went direct; a value it cannot parse is either
  ignored, so the request goes direct too, or read with `http://` put in
  front, which can name another host; and it reads the process
  environment once, not the run's.
- `internal/proxy` reads the variables as D-093 does, and every client that
  leaves this machine takes its transport from `proxy.Transport`, with the
  run's environment: the API (`exec`), sign-in, refresh and revocation
  (`auth`), file downloads (`files`), and the update check's refresh
  child (`notifier`). Lowercase spellings first; a blank value is unset.
- `https:` URLs use `HTTPS_PROXY`, else `HTTP_PROXY`; `http:` URLs use
  `HTTP_PROXY` alone. Through an `https://` proxy Go forwards an `http:`
  URL over TLS, as curl does, where undici tunnelled it.
- The values accepted are 0.8's, which read the value as a WHATWG URL:
  `http://` or `https://`, a host, a numeric port up to 65535, a user and
  password that decode to UTF-8, and nothing after the host but `/`. A
  user or password may hold letters outside ASCII, a space or any of
  ``"<>[]^`{|}`` as typed, as 0.8 took them. Tabs and line breaks are
  dropped wherever they are, as 0.8 dropped them; an escaped one, such as
  `%0A`, stays. The proxy gets credentials only when both a user and a
  password are given, as undici sent them. A host whose last label is a
  number is an IPv4 address, so `10.1` is `10.0.0.1` and `192.168.1.999`
  is refused. Anything else, such as `host:port` without a scheme,
  `socks5://` or an IPv6 zone (which Go could use), a path or a query,
  stops every request with 0.8's error, which names the variable and never
  its value.
- This machine goes direct: `localhost` in any case, `127.0.0.0/8` and
  `::1`, IPv4-mapped too. A host also goes direct when either 0.8's
  reading of `NO_PROXY` or Go's `net/http` reading covers it. Each reads
  the whole list by its own rules and only the answers are combined, so
  nothing that went direct under either now goes through the proxy, and
  nothing goes direct that neither sent direct.
  - 0.8 (undici 7) splits on commas and white space, reads `.domain` and
    `*.domain` as `domain`, which covers itself and its subdomains,
    compares a `:port` as a number and an IPv6 entry with its brackets,
    and takes `*` only as the whole value.
  - Go splits on commas, keeps `.domain` and `*.domain` to the subdomains,
    reads IP addresses and CIDR ranges (an IPv4-mapped range as IPv4),
    compares a `:port` as text, and takes any `*` entry.
  - Go's matching is ported, not imported (x/net would bring x/text
    along), and without its IDNA mapping: a domain outside ASCII is listed
    in `NO_PROXY` as the URL writes it.
- A request that failed at the proxy says so, and nothing reached Meshy: a
  CONNECT answered other than 200 (through `OnProxyConnectResponse`; Go's
  own error is just the status text, "Forbidden", which reads as the API's
  answer), a dial or TLS handshake with the proxy that failed (Go's
  `proxyconnect` error), or an unusable value. The executor already knows
  from `httptrace` that such a request was never written, so a create is
  journaled as not submitted. API calls, streams, sign-in and downloads say
  so in the error. Sign-in's hint names the proxy variables, not an API
  key, which would go through the same proxy; it does so too for any
  sign-in request through a proxy that got no answer, since Go does not
  say whether a connection that closed early closed at the proxy or past
  it.
- Not carried over: a plain forwarded request the proxy answers 407 comes
  back as an HTTP 407 response. That takes an `http://` API base off this
  machine; a create there is recorded as rejected, nothing created.
- Reviewer check: `TestEveryClientGoesThroughTheProxy` fails on
  `http.DefaultTransport`, `http.DefaultClient`, `http.Get` and its
  siblings, an `http.Client` without a `Transport`, or an `http.Transport`
  built outside `internal/proxy`. A new client takes
  `proxy.Transport(getenv)` with the run's getenv.

## D-100 A printed command names the profile the run used

- A run without `--profile` takes the active profile, and keeps to that
  login for its whole run even when a login made meanwhile in another
  process makes another account's profile active (D-034's exception covers
  the login itself being removed or replaced). The commands it printed to
  pick its task up did not say which profile: run as printed, another run
  took whichever profile was active then, and read the task as the other
  account, whose 404 reads as "no such task".
- Every command the Go CLI prints to read a task on, or to find what a
  create made, carries `--profile` with the stored profile the run's
  credentials came from (`credentialFlags`, from `auth.Site.Profile`),
  also when that was the active one: `result.next`, the `wait` recovery of
  a timeout, an interrupt, a dropped stream or the one read of
  `--timeout 0`, the `wait` of a task still running or a delete refused,
  the save of a task's files again (`-o`, `download`), and the `list` a
  create, `make` or `meshy api` POST whose outcome is unknown points to.
  The list is built once the credential is resolved
  (`exec.Options.Reconcile` is a function). A credential from
  `MESHY_API_KEY` or a host app names no profile; `--api-key-file` is
  carried as before.
- This was chosen over leaving the commands out when the active profile
  changed: the profile the run used is known without reading the
  credentials file again, and a command that names it stays right however
  the active profile changes after it was printed.

## D-101 A refresh that moved the login but left the pre-0.8 file says so

- The first write of a default v2 credentials file starts from the
  pre-0.8 file and then deletes it. When a token refresh made that write
  and only the delete failed (on macOS, a file locked with `chflags uchg`),
  the error said the new tokens could not be stored and that the login
  would have to be signed in again, and `doctor`'s `key_store` check still
  offered a login to move it. The tokens were stored, and a login would
  not delete the old file: it writes the v2 file, which now exists.
- The error now says the tokens (or, for `invalid_grant`, the mark that the
  login needs a new one) are stored in the v2 file, and its hint says to
  delete the pre-0.8 file by hand, since it may still hold the login in
  plain text and the CLI no longer reads it. It keeps `local_io`, exit 11
  and no recovery: the run that met it stops once, and the next one reads
  the v2 file. `auth.ErrLegacyNotRemoved` is in its chain, and `doctor`
  then reports the login as moved, with the old file to delete and no fix.
- A login or logout that met the same delete failure is unchanged: its
  error names the file it could not delete and claims nothing else.

## D-102 Creative Lab's 403 to a login says to use an API key

*D-119 made that refusal `auth` (exit 3), its recovery and hint unchanged, and
a refused image `validation` (exit 4), with a hint.*

- The Creative Lab API has no v2 and refuses a login's token with a 403
  `scope_not_granted` ("only API v2 honors" its permissions). That was a
  plain `server` error with no recovery, though only an API key works
  there.
- That refusal (a 403 with code `scope_not_granted` from a `/creative-lab/`
  path to an OAuth credential) now has the `use_api_key` recovery and a
  hint; other 403s there (a banned account, a moderated image) keep their
  plain error. The hint says to run the command again with `MESHY_API_KEY`,
  on the run's site: with `MESHY_REGION` set to the site's region, or on
  another API base with `MESHY_BASE_URL_V2` still set, and without
  `--profile`, which `MESHY_API_KEY` refuses. It names no saved key: `meshy
  auth login --with-key` would also make that profile the active one, and
  the login's other commands run without `--profile` would then use the
  key. For a host app's credential, `MESHY_API_KEY` too, which takes
  precedence over it. The code stays `server` and the exit code 1, as for
  any 403.

## D-103 The API commands follow the spec the docs site publishes, without a release

- The catalog was built from `spec/openapi.v2.json` when the binary was
  built, so a parameter or operation the API added reached users only with
  a CLI release. Now every run builds its catalog from the v2 spec the docs
  site publishes (`https://docs.meshy.ai/api/v2/openapi.json`, or
  `docs.meshy.cn` on the China site, as the run's profile or
  `MESHY_REGION` decides; `MESHY_SPEC_URL` replaces it), with the overlay
  and the builder the binary carries (`build.Runtime`). A spec is read by
  the code that reads specs today, so no catalog format has to stay
  readable by older binaries.
- A run reads its site once, before anything uses it: the catalog is that
  site's, and the run sends to that site (`meshy doctor` reports and
  checks it too) with the credential of the same read of the credentials
  file, so a login another process makes meanwhile, even while the run
  fetches the spec, cannot give its commands one site and its requests
  another. The site is read for `--profile` as the command's flags parse
  it: the raw arguments are read first, and when the flags parse another
  value (a flag's value was `--profile`), the site and the catalog of that
  one are taken, from the cache, before a fetch or the help. A flag the
  catalog does not have yet cannot be known to take a value: its value is
  read as a flag when it starts with `-`. Given `--profile` that way, the
  run may take another profile's site, fetch that site's spec and fail
  with an unknown flag; written `--flag=value`, it is read right. This was
  chosen over a way of choosing the site that does not depend on the
  catalog, which would change what existing command lines mean.
- The spec is cached under the configuration directory
  (`catalog/<host>-<digest of the URL>.spec`: a header line with the URL,
  digest, `info.version` and fetch time, then the bytes as fetched),
  replaced whole; on Windows a read that fails while another run replaces
  it is tried again. A run reads no network for it: a cache older than six
  hours is refreshed by a detached child after a run that sent a request
  to the API, or in which `meshy schema` listed or found commands; a run
  that did neither (a local command, a dry run, a usage error) starts
  none. It is tried at most every 15 minutes while it fails. A run that
  meets a command or flag its catalog lacks (an unknown command, a group's
  `--help` with one, an unknown flag of a generated command or a group,
  `meshy schema` of one) fetches once, for up to 5 seconds, and runs again
  on the new catalog when the spec changed (interrupted meanwhile, it ends
  as interrupted); within a minute of the last fetch it does not
  fetch, but runs again on a spec another run cached meanwhile. These
  limits are kept per configuration directory and are a best effort: runs
  that start at the same moment may each fetch once.
- The embedded catalog is used when there is no cache, it does not match
  its digest, or it does not build; also with `MESHY_CATALOG=embedded`,
  for runs that must not change (contract tests, pinned agents). With any
  other value of `MESHY_CATALOG` a command fails with a usage error
  (`--help` and `--version` still print).
- The spec decides commands and flags, never where requests go: its
  `servers` are not read, only `/v2/` operations become commands, the URL
  and every redirect (followed by the CLI, at most five) must be https
  without credentials, a query or a fragment; an error names a redirect it
  refused only without those, and not at all when its `Location` does not
  parse. A spec over 8 MiB is refused, and `$ref` expansion is bounded.
  A spec that lacks `tasks get`, `tasks list`, `tasks stream`,
  `balance get`, `text-to-3d create` or `image-to-3d create` is taken for
  a publish gone wrong and not used. `tasks stream` takes the parameters
  its operation gains; any other operation that answers with a stream is
  left out, since the CLI follows only that one.
- The build at run time does not stop on what the build at release time
  stops on, so a person can still decide later: an operation that does not
  build keeps its built-in command, or is left out when it is new; an
  overlay entry naming an operation or field the spec no longer has is
  dropped; an optional parameter that would take a CLI flag's name is left
  out (one named `help` stops the operation building, as at release time);
  a new operation in a group of hand-written commands (`auth`, `operations`)
  is left out, since the CLI would get two groups of one name; a create
  the overlay says nothing of is taken to spend credits; and a spec
  without the `x-meshy-*` extensions (the docs site before it publishes
  them) lends each operation the scopes, paging and streaming of
  the built-in command with its operationId. The release-time checks that
  are about publishing (allowed extensions, issue keys in text) are not
  run. `meshy catalog status` and `--debug` list each such note.
- Every envelope names the spec its run used under `meta.catalog`
  (`source` remote or embedded, `version`, `sha256`, and `url` when
  remote). `meshy catalog status` shows the catalog in use, the cached
  spec (its version, digest and fetch time from one read of the cache),
  the last refresh and its error or why a background refresh did not
  start, and the commands that differ from the built-in ones; `meshy
  catalog refresh` fetches now.
- A login asks for the scopes of the catalog of the site it signs in on
  (`--region`, else the active profile's), so a new operation's scope is
  granted by signing in again. When those come to more than the 512 bytes
  the authorization server keeps, it asks for the built-in catalog's and
  warns (`scopes_not_requested`) of the ones it left out.
- Still bound to a release: the hand-written commands and what the overlay
  adds (local files for media fields, billing, waiting and downloads,
  Creative Lab). `make` and `doctor` send the creates and the balance read
  they were written for, from the embedded catalog. The spec is not
  signed; the docs site and https are trusted as the API reference is.
- Reviewer check: `TestRuntimeRepoSpec` builds the committed spec at run
  time into exactly the embedded catalog, and without its extensions into
  the same commands; `internal/cmd/catalog_test.go` runs the CLI against a
  mock docs site.

## D-104 A printed command names the API base a variable chose

- A run's API base can come from `MESHY_BASE_URL_V2` or `MESHY_REGION` set
  for that one command (`MESHY_REGION=cn meshy …`). The commands it printed to
  pick its task up named the profile (D-100) but not the base: run in another
  shell, they went to the profile's own site, or to the global one, and for
  `MESHY_BASE_URL_V2` read the production credentials file. The task's 404
  there reads as "no such task". A variable cannot ride on the command itself
  in every shell (`VAR=… meshy` does not work in cmd or PowerShell), so a
  flag carries it.
- `--base-url-v2 <url>` is a global flag that does what `MESHY_BASE_URL_V2`
  does and overrides it, as 0.8's flag of that name overrode the variable:
  it chooses the site, the credentials file
  (`credentials.v2.dev.json` off production, unless `MESHY_CREDENTIALS_PATH`
  is set), the catalog's site and where the API requests go (the spec comes
  from the docs site, a task's files from the links in the task). It is
  checked as the variable is, a bare `?` or `#` included, and the errors of
  that check, of an empty flag and of a run whose parsed flags differ name
  the flag, not the value. Given empty, blank or without a value it is a
  usage error: read as unset, it would send to production. Given any value
  it refuses, a command fails on it before it runs (help and `--version`
  still print), and no site's spec is fetched or cached for it, not even
  for a command, flag or help the catalog lacks. The
  run reads its site before the flags are parsed (D-103), so the flag is read
  from the raw arguments with `--profile`, and the run is read again when
  the parsed flags differ.
- Every command `credentialFlags` builds (the commands D-100 lists) adds
  `--base-url-v2` with the run's base when `MESHY_BASE_URL_V2`,
  `MESHY_REGION` or the flag chose it, before `--profile`, which the hint of
  a replaced login takes off the end. On Windows a base of letters, digits,
  `.`, `/`, `:`, `~`, `-`, `_`, `%` and the brackets of an IPv6 host is
  printed bare, and any other in double quotes: cmd and PowerShell both
  hand either to the CLI as it is. A base with a `$` or a backtick, which
  PowerShell expands inside double quotes, with a `"` or `\`, with a
  typographic double quote, which PowerShell reads as `"`, or with a `%`
  pair cmd reads as one of its own variables (`%CD%`, inside quotes too)
  gets the PowerShell quotes `files.ShellWord` gives a path, and its
  commands run in PowerShell only: no quoting carries it in both, and in
  cmd they fail on the quotes rather than read another path. A `%` pair
  around a variable set where the command runs is read as it by cmd too. A base the stored login's region chose
  comes back with `--profile`; the default needs nothing; a host app hands
  its region (`DSH_MESHY_REGION`) with its credential on every call, and
  outside the host that credential is gone too. Those print as before.
- This was chosen over printing the base on every command, which would also
  hold when the profile's region or the shell's variables change later, but
  would lengthen every printed command where nothing was lost; and over a
  second flag for the region (`--region cn`), which would be shorter for the
  China site but would add a global flag named like `auth login --region`.
- Like the variable, the flag sends the run's credential to the base it
  names: `MESHY_API_KEY`, `--api-key-file` and a host app's credential go
  wherever it points, while a stored production login stays in the
  production file, which a base off production does not read unless
  `MESHY_CREDENTIALS_PATH` names one file for every base. 0.8's flag sent
  them there too. A
  host that limits what an agent may pass refuses `--base-url-*` already
  (meshy-dsh); it sets only `DSH_MESHY_REGION`, which is not carried, so
  its runs print no flag unless the host's own environment sets
  `MESHY_BASE_URL_V2` or `MESHY_REGION`.
- Not changed: the hints that say how to sign in again (a login the server
  stopped accepting, one whose key store cannot be opened) keep naming
  `MESHY_BASE_URL_V2`, and their login commands do not carry the flag. They
  are logins, not commands that pick a task up. One said nothing of the
  base: a login without the permission to download files, which only
  mentioned the variable when it was set. Followed on a base the flag
  chose, its login would have signed in to production under the same
  profile name; it now says to set `MESHY_BASE_URL_V2` to that base first,
  also over a variable that names another.
- Reviewer check: `TestPrintedCommandsKeepTheRunsProfile` runs every printed
  command without `MESHY_BASE_URL_V2`, and
  `TestPrintedCommandsKeepTheSiteAVariableChose` checks which sites are named
  and that the printed command reads the task on its site, without the
  variable that chose it. On Windows, `TestAPrintedBaseRunsInCmdAndPowerShell`
  runs one through cmd and PowerShell, for an IPv6 host, escapes and a
  path with `&` and `'`, and one with `%CD%` or typographic quotes through
  PowerShell, which cmd refuses. `TestABadBaseURLFlagFetchesNoSpec` and
  `TestOneSitePerRun` cover a refused flag and the second read of the site.

## D-105 `-o` saves the low-poly model into a directory, and a file path picks the detailed one

- text-to-3d, image-to-3d and multi-image-to-3d can make a low-poly model
  besides their result (`add_low_poly`, 10 more credits); its files are under
  `output.low_poly`. The request asked for it and paid for it, so the default
  set of a directory (D-081) has its models, as `model.low_poly.<format>`.
  Its preview is a preview besides the primary one and stays on the server.
- A file path picks among the task's own files only: `-o car.glb` is the
  detailed model, as before, and `-o car.fbx` is refused when only the
  low-poly model came as FBX. `--asset low_poly.model_urls.<format>` saves a
  low-poly file to a path. The textures of the detailed model are saved by
  whether its own files carry them, whatever formats the low-poly model has.
- A link under a `task_error` (`output.low_poly.task_error.doc_url` when the
  low-poly model failed) is the error's documentation, not a file of the
  task, and is not listed.

## D-106 The Go CLI's stream takes an event up to 16 MiB

- D-018's 1 MiB bound on one Server-Sent Event is too small for the Go CLI:
  every stream event is the whole task, whose `input` echoes the create
  request, and a model-edit selection of 500,000 face indices of a
  4,000,000-face model is up to 4,000,000 bytes. With 1 MiB, `tasks stream`
  stopped with a protocol error once a selection passed roughly 130,000 faces
  (seven-digit indices) to 150,000 (six-digit ones); `tasks wait` and
  `create --wait` poll and were not affected.
- The bound is 16 MiB, also the bound on a response body, about four times
  the largest selection. It stays finite, so a broken stream still cannot
  grow memory without end. It does not promise that the stream reads every
  task `tasks get` reads: the stream counts a line's `data:` prefix and its
  line endings, and the API may encode the same task to other bytes in the
  two, so a task within a few bytes of 16 MiB can pass one and not the other.
- The parser resumes its search for a line ending where the last read left
  it, so a long event costs time in proportion to its size rather than to its
  size squared over the read size.

## D-107 The Go CLI names the agent and the client as D-087 and D-092 say

- The Go CLI sent only `meshy-cli/<version> (<platform> <arch>; go<version>)`:
  `MESHY_CLI_CLIENT`, `MESHY_CLI_AGENT` and `DSH_SHELL` were not read, so
  usage could not be told apart by product or by agent as it is from 0.8.4
  on. It now builds the User-Agent as 0.8 does, with the Go version where
  0.8 has Node's:
  `meshy-cli/1.0.0 (darwin arm64; go1.27.0; agent claude-code/desktop) meshy-dcc/0.2.2 (blender)`.
- The agent segment goes on the requests of the API client (`exec`, which
  every API command, `api` and the stream of `tasks stream` use) when the
  URL's host is Meshy's (`meshy.ai`, `meshy.cn` and their subdomains). That
  client follows no redirect, so that host is the only one reached. Any
  other host, a server on this machine included, gets the string without
  it. File downloads and the fetch of the API reference from the docs site
  (D-103) follow redirects, so they send the string without it too. So do
  sign-in, refresh and revocation, as in 0.8, although here they follow no
  redirect and reach only the API base's origin (the OAuth metadata must
  name endpoints there). All of these carry `MESHY_CLI_CLIENT`'s part; the
  update check, which asks npm, sends neither, as before.
- The rules are D-092's, in `internal/agent`. Its case table is 0.8's
  `tests/fixtures/agent-env-cases.json`, copied to
  `internal/agent/testdata/`; while both are in the tree a test fails when
  they differ, so a case added for one implementation is checked by both.
  Go-only tables pin what the shared one does not reach alone: each marker
  without the others, the `AI_AGENT` values that carry a surface, every
  value the surface folds read, and the edges of the id charset and of
  `MESHY_CLI_AGENT`.
- The variables are read from the run's environment, the one each client
  is given, as the proxy variables are (D-099), so a test's environment
  decides them. Values, `MESHY_CLI_CLIENT`'s included, are trimmed as 0.8's
  JavaScript trims them, which differs from Go's `strings.TrimSpace`: U+FEFF
  is trimmed and U+0085 is not. Agent ids (`MESHY_CLI_AGENT`, `AI_AGENT`)
  are lowercased as JavaScript does before the id charset applies, which
  differs from `strings.ToLower` where it matters in U+0130: it lowercases
  to `i` with a combining dot, outside the charset. `MESHY_CLI_CLIENT`
  keeps its case.
- `doctor` has 0.8's `agent` check, after `cli`, and its report an `agent`
  field (`id`, `surface`, `via`, or null): the agent API requests to Meshy
  name and the variable that decided it, never a value. An invalid
  `MESHY_CLI_AGENT` is a `warn`.

## D-108 `meshy inspect model` measures a local model and never judges it

- An agent delivering a model is asked for things it can only check with
  numbers: real-world size in metres, a model standing on the ground with
  its origin at the bottom, a face budget per piece, textures no larger than
  2048, a skeleton and walk or run clips. Some agents cannot see an image of
  the model at all. `inspect model <file>` gives them those numbers from the
  file alone: no API call, no credential, no network, like the rest of the
  `inspect` group (`localCommands`).
- The name: `inspect` already holds the local checks, and `faces` is named
  after the one question it answers. This command answers many, so it is
  named after what it reads, and takes the file as an argument as
  `view <model>` does. `mesh` holds the OBJ helpers that write files, which
  this one never does.
- It reports and never judges: no limit flags, and exit 0 whenever the file
  was read. The limits belong to the request, as `--max-faces` does to the
  caller in `inspect faces`, which stays the gate (exits 12 and 13). A value
  it cannot measure is `null` with a warning, never an estimate:
  `max_dimension` is `null` when any image is unmeasured, so a texture limit
  cannot be met by an image nobody measured.
- glTF is read with `inspect faces`' reader and scene walk (one `openGLTF`,
  one `counter`), so `geometry.triangles` is `inspect faces`' face count of
  the same file, and every `.glb` or `.gltf` that `inspect faces --model`
  refuses is refused here too, the message naming the file without the
  `--model:` prefix. More are refused: an accessor count that is fractional
  or negative, which `inspect faces` floors and judges, gives no whole number
  of triangles or vertices, so every count of a drawn primitive is checked
  before it is summed. The rest of the file is read leniently: a part that
  cannot be measured is `null`, the others are still reported.
- The box is in the scene's space, as a viewer shows the model before a clip
  plays: each node's matrix or translation × rotation × scale applied down
  the default scene; a skinned mesh posed by its joints (joint world matrix ×
  inverse bind matrix, blended by each vertex's weights), its own node
  transform ignored as glTF requires. Only drawn vertices count: with
  indices, the ones they reference, since a vertex no triangle uses would
  move the lowest point. Every such vertex is read when it can be (float, or
  normalized integers as `KHR_mesh_quantization` stores them, any stride), so
  a rotation does not inflate the box. Byte offsets and lengths are whole
  numbers up to 2^53, so data past 2 GiB is read where it is; one that is
  not (negative, fractional, a stride other than the specification's 4 to
  252 in steps of 4), or a view past the length its buffer declares or
  holds, makes those positions unreadable, never read from 0. A
  meshopt-compressed view
  is read through its uncompressed data wherever a buffer holds it, a
  buffer marked `fallback: true` included (gltfpack `-cf` writes real data
  there); only a placeholder buffer without data is not. Positions or
  indices that cannot be read (Draco, meshopt without uncompressed data,
  sparse) are not decoded: the accessor's declared `min`/`max` (stored
  unnormalized, as the specification says) is placed as a box instead, by
  every joint matrix of a skin, which contains every blend of them.
  `bounds.method` says `accessor_bounds` and a warning names the meshes.
  Morph target weights are not applied (a warning says the box is of the
  base shape), and a node with `EXT_mesh_gpu_instancing`, or a skin whose
  joint matrices cannot be read, makes the box `null`.
- A clip's `duration_s` is the last keyframe time of the samplers its
  channels use; a sampler no channel plays does not lengthen it. Times are
  float scalars, at least one, none negative. A declared range is taken as
  written: a `min` below 0, or a `max` below the `min`, leaves the duration
  unknown without reading, and with both the `max` is the last time. Only
  an input without both has its times read.
- What the file gets wrong is unknown, not none: a skin whose joints are
  not a list of distinct node objects, a clip without channels or with one
  that is not an object, a sampler whose keyframe times are none, negative
  or not float scalars, an image that is not an object, or `skins`,
  `animations` or `images` that is not a list gives `null` counts or
  durations with a warning (`joints_unknown` for skins), and the rest is
  still measured.
- Ctrl-C ends the run `interrupted` (exit 130), as every command does, and
  never with facts from a partial read. The cancellation wins over any error
  the stopped read produced, since a file read part way can look malformed.
  The exit and the missing result are the promise; how soon the reading
  stops depends on where it is. The reads that grow with the model
  (vertices, indices, keyframes, an STL's triangles, an OBJ's lines) stop
  between blocks of a few thousand. The rest is checked only between steps,
  and the step under way finishes: a glTF's JSON (up to 64 MiB) is parsed,
  and its scene walked and counted, whole; its texture step goes on through
  the images left, opening each to read its header (a `data:` URI is decoded
  whole), and its clips step, once a keyframe read has stopped, goes on to
  the clips left, each stopping at its first input it cannot use; an input
  whose times would be read may still have its buffer opened, but none of
  its keyframes is read; an OBJ checks before
  each MTL it opens
  and each texture header, but looks up an `mtllib` line with spaces whole
  first, and locates every texture the MTL under way names. Checking inside
  those steps as well was considered and not done: what they read is the
  JSON, material files and images, not the vertex or keyframe data.
- Numbers are rounded to six decimals, a micrometre in metres: the float32
  noise of a file (`0.49999997`) does not reach the agent, and `-0` is `0`.
- A `.gltf`'s buffers and images are read through their URIs: base64 `data:`
  URIs, and relative references (percent-decoded) resolved against the
  model's directory. URLs and absolute paths are not read. Unlike the viewer
  (D-094), which serves files to a browser and so keeps to the model's
  folder, a reference may reach outside it: the command only reads image
  headers and the accessor ranges it measures, and prints numbers.
- An image's size comes from its bytes (the PNG, JPEG, WebP or KTX2 header),
  not its name or declared type, and only from a header that is all there:
  a PNG's whole IHDR chunk, KTX2's header and index, the WebP chunk holding
  its size fields inside the length the RIFF header declares, a JPEG frame
  header with its component records, within the file. A cut header is an
  unmeasured image.
- OBJ is read by `mesh prepare-print`'s reader, with its parsing and
  refusals; a face of n vertices is n − 2 triangles. Measuring reads two
  things prepare-print does not, only on its own path. A record continued
  with a backslash at the end of its text (before any comment) is one
  line. A texture statement's options (`-s 1 1 1`, `-bm 0.5`) are read as
  the MTL format defines them, values checked, so a name with spaces after
  them stays whole. The optional numbers of `-o`, `-s` and `-t` make more
  than one reading (`-s 1 07 a b.png` names `a b.png` or `07 a b.png`):
  every reading is followed, and a size is reported only when exactly one
  of the names they give is a file there; a negative value is a number,
  never an option. A statement whose file cannot be told (no reading with
  valid values, an option it does not know with values after it, or more
  than one existing file) gives a `material_dependency_unreadable` warning,
  an unmeasured texture and a `null` texture count; a single word that
  starts with `-` and is no option is a file name. prepare-print does none
  of that work, and counts no triangles and lists no textures, as before.
  Its textures are the
  texture files (`map_Kd` and the rest) its MTL files name, found inside its
  directory tree as prepare-print resolves them; one that is missing or
  outside is listed with a `null` size, and when an MTL file itself cannot
  be read, `count` and `max_dimension` are `null` as well, since its
  textures are unknown. An MTL file that cannot be read, or an MTL file or
  texture whose place cannot be checked (a permission error on the file),
  gives a `material_dependency_unreadable` warning and the same partial
  result; prepare-print, which reads every MTL file, still refuses an OBJ
  whose MTL file it cannot read, as before. A permission error on a folder
  on the way is not told apart from a missing file: it is reported as
  `material_dependency_missing`, so that code does not prove the file is
  absent. A texture that is found but cannot be opened has its size `null`
  with an `image_size_unknown` warning. A face record's comment
  (`f 1 2 3 # …`) is not a vertex. An STL is binary when its size is what
  its header's triangle count says (some binary files start with `solid`
  too), ASCII otherwise; an ASCII STL must close every facet with three
  vertices and every solid with `endsolid`, so a truncated file is refused
  rather than read as a smaller model. Neither format defines a unit or an
  up axis, so `units`, `up_axis`, `height` and `bottom` are `null` rather
  than an assumed metre and +Y.
- Every problem with the named file is a usage error (exit 2), whatever its
  format, as in `inspect faces`; prepare-print's validation errors are
  reported as usage errors here.
- Not read: FBX, whose binary encoding, compressed property arrays and unit
  settings are a parser of their own, while a model can usually be
  downloaded or exported as GLB instead. It is refused by name, as are USD,
  3MF, PLY, Collada and Blender files. Draco and meshopt streams are not
  decoded (above).
- Reviewer check: a new fact must be measured or `null` with a warning; it
  must never fall back to a default (a metre for OBJ, `0` for an unread
  count).

## D-109 The agent skill for running the CLI lives with the CLI, and tests hold it to the build

- `skills/meshy-cli/` says how to run the CLI: install it or find the one
  there is (a host app's plugin included), sign in or reuse a login, read
  the envelope, errors and exit codes, look commands up with `meshy schema`
  and `--help`, check costs, wait for tasks and save their files, and recover
  without creating a task twice. The 3D skills in meshy-3d-agent decide what
  to make and how to finish it, and build on this one; its description says
  that work goes to them. Until now each of them carried its own copy of the
  CLI part, released with the skills rather than with the CLI, so a CLI
  release (1.0.0 to 1.0.1) meant editing the skills.
- It teaches agents to look flags up rather than listing them: the API
  commands follow the published API reference (D-103), so a list would go
  stale between releases, and `meshy schema` is always this run's.
- `go test ./...` checks it on every OS CI runs: the format of the Agent
  Skills specification, a routing description (`Use when`, `Not for`, and
  the skills it hands work to), size budgets, links, and every `meshy …`
  command it shows, run against the CLI built from the commit with the
  built-in reference, no credential and no network. `schema` and dry runs
  run as written and must succeed; anything else runs with `--help`, which
  fails on a flag the command lacks but checks neither the command path nor
  the arguments: a command group's `--help` exits 0 for a word that names
  none of its commands, and a command's `--help` skips its argument count.
  So the check also compares the example with the command's Usage line: the
  command its help describes (after any global flags) and the number of
  arguments, the flags' values left out by what the help says each flag
  takes. A command named in a sentence without arguments is a mention, and
  only its name and flags are checked; a command in a shell code block is a
  command line, checked whole. A `schema` query after global flags still
  runs as written; a global flag whose value is a placeholder is left out of
  that run, since it does not change what `schema` prints, and a query with
  `--help` gets the `--help` check. After `--` every word is an argument.
  An UPPER_CASE word is a placeholder and is not checked as a command name.
- What a command checks only when it runs is left to review: flags that
  exclude or need one another, and values it rejects (`download --list`
  with `-o`, `operations resolve` with neither `--task-id` nor
  `--not-created`). Running every example offline and failing only on a
  usage error (exit 2) was considered and not used: it means a second way
  to run commands in the test, kept apart from logins, browsers, files and
  slicers, for rules that are visible in the command's own code.
- The pairing of the skill with the output contract is checked by content,
  both ways, in `internal/output`: `output.md`'s table of fields must list
  exactly the keys the envelope, its `error`, `error.recovery` and a warning
  encode to in JSON, with every field set; its exit-code table, and the
  table of `troubleshooting.md` (one row per code, with its exit codes in
  the same order), must list exactly the constants of type `Code` the
  package declares (found by type-checking it with `go/types`, so a
  `Code("x")` conversion or a derived constant counts as a literal does), each at the exit code `ExitCode` gives, and each must have an
  entry in `exitCodes`. A rule on which paths a pull
  request touches was considered and not used: it would fire on a refactor
  of `internal/output` that changes no output, and pass a contract change
  made elsewhere. What a field or a code means is not checked; review checks
  it.
- Every `meshy-cli@X.Y.Z` in the skill (the pinned `npm exec` fallback) must
  be `package.json`'s version, so the release that bumps the version updates
  the skill with it.
- Reviewer check: a command added to the skill passes the command check
  without a credential or the network; a change to what the CLI prints says
  so in the skill in the same pull request.

## D-110 `meshy skills` reads the skills the binary carries; `install` sets up the CLI and the skills

- `skills/embed.go` embeds `skills/meshy-cli`, and a test fails when a
  directory of `skills/` with a `SKILL.md` is left out. `meshy skills list`
  (each skill's name, description and files, and the CLI's version) and
  `meshy skills read <skill>[/<path>]` read that copy: it matches the
  binary's version and needs neither a skills directory nor the network, so
  an agent that has only the 3D skills, or a host that cannot reach GitHub,
  can still read it. `read` prints the file itself in `pretty` and
  `result.content` otherwise; a skill or file the binary does not carry is a
  `usage` error.
- `meshy skills install` runs the open skills installer,
  `npx --yes skills@1 add <source> -g -y`, for the meshy-cli skill and for
  the skills of meshy-dev/meshy-3d-agent (`--cli-skill-only` leaves those
  out). Global scope with `-y`: the installer picks the agent it runs in,
  else the agents it finds on the machine, either way with the agents that
  read the shared global skills directory; when it finds none, every agent
  it supports that has a global skills directory. The CLI passes no agent of
  its own. It runs with `--json`, so
  the installer exits 1 when it installed a skill nowhere (`skipped`, as on
  a conflict with a category directory) as well as when one failed; its
  JSON goes to stderr only then. Its major version is pinned, since its
  command line is what this depends on. A release installs meshy-cli from its own
  tag (`https://github.com/meshy-dev/meshy-cli/tree/v<version>/skills/meshy-cli`),
  so the installed copy is the one the binary carries; a development build
  (`0.0.0-dev`) takes the default branch, and so does meshy-3d-agent, whose
  releases are not tied to the CLI's.
- A repository whose skills `npx skills ls -g --json` lists already is left
  alone (`already_installed`); an entry with `status: "missing"` (in the
  installer's lock file, not on disk) does not count. When that list cannot
  be read, every source is installed, with an `installed_skills_unknown`
  warning, kept on the error when an install then fails. `npx skills update
  -g` follows each skill's source: it updates the 3D skills from the default
  branch, and keeps an installed meshy-cli skill at its release's tag. The
  `command` of the meshy-cli source in the result installs this release's
  over it; the commands' help and `docs/usage.md` say so.
- As with `slicer open`'s launcher, a failed installer is `local_io` (exit
  11), with `recovery.action: run_hint` and the command that does it by hand
  in `recovery.command` and the hint; no `npx` on PATH is `not_found` (exit
  5). The result keeps each source's status. The installers' own output goes
  to stderr, so stdout stays the envelope.
- `meshy install` is the setup the npm package offers as
  `npx meshy-cli@latest install`: the launcher passes `install` to the
  binary like any argument. First the CLI: when the launcher started the
  binary (`MESHY_CLI_NPM_PACKAGE`) and it is a release,
  `npm install -g <package>@<this version>`, unless meshy-cli or
  @meshy-ai/cli is installed at this version or a later one. That is read
  from the two packages' `package.json` in the directory `npm root -g`
  names, not from `npm ls -g`, whose list can leave an installed package out
  (npm settings such as `link`, a directory it cannot read) and which fails
  on a prefix where npm has installed nothing yet. A package directory that
  is missing or empty (or a whole directory that is missing) is not
  installed. The CLI is written only on what is known: a package at this
  version or later stops the step, even beside one whose version cannot be
  read; otherwise, when `npm root -g` fails or a package directory holds
  files but no version npm reads (a missing or unreadable `package.json`,
  no `version`, or one that is not SemVer), the step installs nothing and gives no
  command that writes: its reason names the two `package.json` files to
  check, or, when `npm root -g` fails, gives npm's error to fix before
  running again. With npm's view known, an older package is upgraded, and with
  neither installed the launching package is installed. When the other
  package is installed at an older version, that one is upgraded: both
  install the `meshy` command, and npm refuses the second. Versions are
  ordered as npm orders them (SemVer 2.0: prerelease identifiers that are
  numbers by value, build metadata ignored), so `1.1.0-beta.10` is not
  replaced by `1.1.0-beta.2`. No `sudo`, no npm setting. Then the skills, as `skills install`. A failed step does not
  stop the other; the run then fails `local_io`, or `not_found` (exit 5)
  when `npx` is missing, since Node.js comes first. Its recovery is the
  command of a write that ran and failed: npm's install of the CLI, else the
  first failed skills source; the hint lists each of them, and the CLI's
  reason when it wrote nothing.
- `skills` is one of the commands that start no update check: it calls no
  API command.
- Not run from npm's `postinstall`: an install script runs on every install,
  CI included, and would write to agents' directories nobody asked for.
- Reviewer check: a new skill directory goes into the embed line; a change
  to the installer's command line comes with a change of its pinned major
  version.


## D-111 The code that reads the v2 spec is a Go module of its own, `apiv2`

- Reading the API reference into operations is not CLI work: any Go client
  that follows the published spec instead of hand-written types needs the
  same reader, with the same rules for a spec fetched at run time. It moved
  from `internal/catalog/build` into `apiv2/spec`, in the module
  `github.com/meshy-dev/meshy-cli/apiv2`, which imports nothing from the CLI
  and nothing outside the standard library. The CLI keeps what is its own:
  command names (`internal/cmdpath`), flag names, the overlay, the lock
  file, and keeping a built-in command when a fetched spec breaks it.
- A module of its own in this repository, rather than packages of the CLI's
  module or a repository of its own. A package of the CLI's module would tie
  its API to the CLI's major version, and every user would require the
  whole CLI module. A repository of its own would make each change to the
  reader and to the CLI two pull requests and two releases. Here the root
  `go.mod` replaces the module with `./apiv2`, so one pull request changes
  and tests both, and the module is tagged `apiv2/vX.Y.Z` when another
  client needs a version. It stays at v0, without a compatibility promise,
  while the CLI is its main user.
- What a run reads is unchanged: the embedded catalog is byte for byte the
  same, and a fetched spec gives the same catalog and the same notes, but
  for two that are now worded for any client: a cookie parameter is in a
  place "which is not supported" (was "which the CLI does not send"), and a
  body schema with allOf, oneOf or anyOf is refused since "only a plain
  object maps to parameters" (was "to flags").
- The `replace` directive means `go install
  github.com/meshy-dev/meshy-cli/cmd/meshy@<version>` no longer works: the
  go command refuses a module with one. The CLI is released through npm and
  the release archives, which build from this repository.
- Reviewer check: `apiv2` imports no package of the CLI and no module but
  the standard library (its `go.mod` has no `require`); a reader rule
  changes in `apiv2/spec` with a test there, not in `internal/catalog/build`.

## D-112 Checking a call's values and sending it are in `apiv2` too

- A Go client that follows the spec needs more than the reader (D-111): it
  checks the values of a call before sending them, sends the call, decides
  when it may send it again, reads the v2 error body, and says whether a
  create made a task. Left in the CLI, each client would decide those for
  itself, the last one above all: when a create whose answer never came may
  be sent again. They moved into `apiv2/request` (the checks, and building
  the request) and `apiv2/client` (sending, retries, the error body, what a
  create did).
- The CLI keeps what is its own and hands it in as values and hooks: flag
  and argument names in messages (`--page-size`, `<task-id>`), the
  credential and its refresh after a 401, the proxy transport and its
  timeouts, how a failed request is described (with the variables that set
  the timeouts), the journal of creates, the `request_retried` warnings and
  the envelope.
- `client.Client` has no transport of its own: its caller gives it one, and
  a Client without one sends nothing. Every request the CLI makes goes
  through `proxy.Transport`, and a test fails on code that would send
  around it; a library that fell back to `http.DefaultTransport` would be
  such a path.
- A request that got no response counts as never sent only when the
  transport is an `*http.Transport`, which says through httptrace whether it
  wrote the request. Any other transport may have handed the request on (to
  a handler in the same process, say), and a trace hook it calls may come
  from a request of its own, so the request counts as sent, and a create
  whose answer was lost is unknown rather than safe to send again.
- What a run does is unchanged: the same requests, checks, retries,
  warnings, errors and envelopes.
- Reviewer check: a rule about which values a call may carry, when a call
  is sent again, or what an answer means changes in `apiv2` with a test
  there; `internal/exec` and `internal/catalog` only put it in the CLI's
  words.

## D-113 A create answered 408 or 499 has an unknown outcome

- A create answered with a 4xx counted as refused, and the journal
  recorded it as rejected: the API made no task. A 408 (Request
  Timeout) or a 499 (the status some proxies give a request whose client
  went away) does not say that: a proxy in front of the API may answer it
  after passing the request on, and the API may have made the task. A
  create answered with either is now `submission_unknown` (exit 10), as a
  5xx is, and the journal records it as unknown. `meshy api POST` reads its
  answers the same way.
- What changes for a script: a create or `meshy api POST` answered 408 or
  499 exits 10 (`submission_unknown`, `error.recovery.action: reconcile`)
  instead of 1 (`server`). The rule is in `apiv2/client.ClassifyCreate`,
  which other clients of the API share.
- Reviewer check: a status a create may get from something other than the
  API is unknown, not rejected; a test in `apiv2/client` names each status
  that is.

## D-114 A login asks the API for the links a task came without

- Some tasks come without links to their files: the API hands those out
  only through its download operation (`POST /v2/tasks/{id}/download`), one
  format per call, each counted as a download on the account's plan as one
  from the Meshy website is. `-o` and `meshy download` refused such a task
  with the error of links left out. A run whose credential is an OAuth login
  that may download files now asks the operation for the link of each file
  it saves, and fetches it as it fetches any other.
- The task object does not say which formats it downloads as, so the CLI
  asks for what the request names: `--asset model_urls.<format>` (or the
  rigged character, its walking or running clip, or an animation, as GLB or
  FBX), the format of a file path, and otherwise the GLB, with the previews
  that came linked. The operation cannot be asked for the other files a rig
  or an animation lists (an armature alone, a clip at another frame rate):
  those keep the error of links left out. `--all` gets
  the GLB too and warns (`formats_on_request`); `--list` is unchanged. The
  operation is asked with `no_zip`, and a format it still sends as a ZIP of
  the model and the files it needs is saved as `<name>.<format>.zip`
  (`saved_as_zip`), never under the name of a format it is not.
- Every link is asked for after the paths are checked and before anything
  is fetched or written. What is checked first: every path stays inside the
  workspace, no file is replaced that an earlier download of the task did
  not save, and no file stands where the output directory goes, or above
  it. What only writing shows fails after the link was issued, and the path
  in the way is left as it is (files the run saved before it stay saved): a
  directory where a file goes, a broken link above the output
  directory, a directory that cannot be written, and the name of a ZIP,
  which the file itself decides. Checking every such state first was not
  chosen: the list has no end, and the write refuses each of them anyway.
- A link is asked for once: one the API issued counts whether or not the
  answer arrived, so the call is not sent again after a failure. The one
  exception is the one every call has (`exec.Executor.Do`): a 401 answered
  while another process refreshed the login is sent again once with the new
  token. The API authenticates a request before it acts on it, so the
  refused call issued no link. A refusal for the plan is
  `credit` (exit 9, `error.details.code: plan_upgrade_required`) with no
  top-up recovery; a 404 or `input_task_unsupported` (an API without the
  operation, a task it does not serve) falls back to the error of links
  left out. An API key, a login without the download permission and Creative
  Lab tasks never ask.
- The operation is not in the API reference the commands are built from
  (D-103); the CLI calls it by path, and takes a 404 for its absence.
- Reviewer check: the tests name what is asked for each request shape, that
  nothing is written when a link is refused, that an API key never asks, and
  that a path in the way is refused before a link is asked for.

## D-115 `inspect faces` judges a task by `output.face_count`

- API v2 task responses report the delivered model's count as
  `output.face_count` (text-to-3d, image-to-3d, multi-image-to-3d). The task
  sources (`--task-id`, `--task-json`) read only a top-level `face_count`,
  which these responses never carry, so they answered `unknown` (exit 13)
  for every such task. A top-level count, as saved tasks and fixtures carry,
  is still read first and judged as before; a task without one is judged by
  `output.face_count`. `output.low_poly.face_count` belongs to the low-poly
  model and is not read. A missing, null or malformed count is unknown,
  never 0 (D-009).
- The count is of quads on a quad mesh and of triangles on a triangle mesh.
  `--max-faces` is a number of triangles, as `--model` counts them and as
  the rigging limit is set. The output does not say which mesh it is. The
  request echo (`input`) does when it names `topology`, but it leaves out
  defaults, and the default depends on the model, so only an echoed
  `"topology": "triangle"` makes the count triangles, and only on the types
  whose own request shapes the mesh: text-to-3d, its preview, image-to-3d
  and multi-image-to-3d. A refine keeps its preview's mesh, whatever
  topology its request names, and its preview is not looked up.
- Any other count is n faces of one or two triangles each, so between n and
  2n triangles. n over the limit fails, 2n within it passes, and anything
  between is `unknown` with a hint to count the downloaded model's
  triangles with `--model`. Two other ways were not chosen: judging n as
  triangles would pass a quad mesh up to twice the limit, and answering
  `unknown` for every count that may be of quads would turn the clear cases
  away too.
- A result judged from `output.face_count` carries `face_count_unit`:
  `triangles` or `quads_or_triangles`. The other sources leave it out, so
  their results stay as 0.8.8 printed them. An `unknown` of this kind keeps
  the count in `face_count`.
- A task that fails this way is told to download its model and remesh the
  file (`--model-url`), not to remesh the task by id: remesh answers a Meshy
  T3 Preview task with 400 `input_task_unsupported`, and the task does not
  always say it is one (the model may be a default the echo leaves out, or
  its preview's). A local file has to be a GLB or a glTF, so for a task
  whose formats left the GLB out the suggestion names `convert create`,
  which takes the task by id, in place of the download. That takes two
  commands, so the suggestion's `command` is null and its `description`
  names them. The file is named after the task, so that following it for
  several tasks in one directory does not remesh another task's model. The
  suggestions for `--model` and for a top-level count are unchanged.
- Reviewer check: the tests cover each source of the count, both units, each
  type whose topology counts, a refine that names triangles, the three
  bounds, and that a missing or malformed `output.face_count` stays unknown.

## D-116 `meshy auth whoami` asks the site whose the credential is, and the account's plan

*D-119 made the two 403s with a hint `auth` (exit 3).*

- People, agents and host apps ask which account a credential acts for and
  on which plan, and want the answer as of now: a plan changes when the
  account upgrades. The site answers at its OpenID Connect userinfo
  endpoint: `sub` (the account id) to any token granted `openid`, `name`
  and the account's `plan` with `profile`, `email` with `email`, and to an
  API key (GET only, once the site answers API keys there) `sub` and `plan`
  alone. A login asks for all three scopes (D-088), so a login made before
  the site reported plans gets the plan without signing in again.
- `auth whoami` sends the credential a command would use (`MESHY_API_KEY`,
  `--api-key-file`, a host app's, then the stored profile, refreshed when
  due) to the `userinfo_endpoint` the site's OAuth metadata names, which
  discovery holds to the API's origin, else to `/openapi/oauth/userinfo` on
  that origin: every API request of the run goes there anyway. A metadata
  request that got no answer stops it, since the next one would go to the
  same origin. The request has the 10 seconds a login's read of the same
  endpoint has. A 401 to an OAuth login is sent again once with the token
  another process refreshed meanwhile, as every API request is (D-089).
- The result carries `sub`, `name`, `email` and `plan` as the site sent
  them, `null` for one it did not send (or sent as `null` or `""`), with
  `kind`, `profile`, `region` (`global`, `cn`, or `null` on another API
  base) and `base_url`. `pretty` shows the four claims and leaves out a line
  the site did not send: before the site reports plans a person sees no
  plan, and nothing fails.
- A 401 is `auth` (exit 3), as from the API. To a login, its recovery signs
  that profile in again on its own site (`Resolver.Relogin`); to a host
  app's login, in the host app. To an API key it has no recovery: until the
  site answers API keys at userinfo it refuses every one, valid or not, so
  the message says either may be the cause and the hint checks the key
  with the free `balance get`. A 403 is `server` (exit 1), as from the API
  (D-102), with a hint for the two refusals of an API key the site names:
  a key restricted to some permissions (`scope_not_granted`), which the site
  honors on the v2 API alone, is told that whoami takes a key with full
  access; a key sent from an address outside its IP allowlist
  (`ip_not_authorized`), that the address is not on that list. Without the
  hint either reads as a broken site. Another 403 has no hint, and
  `error.details.oauth_error` carries the site's code in every case. Other
  statuses take their codes as API responses do: 404 `not_found`, 429
  `rate_limit` and a 5xx `server`.
- Not in `auth status`: it reads only, with no network call (D-088), and a
  host app runs it with `--show-token` whenever its login may have changed;
  a request there would add a delay and new failures to every such read.
  Its `account` stays what the login stored, shown and never relied on.
  `whoami` does not write it back either: it reads.
- Not through `meshy api GET /oauth/userinfo`: `meshy api` sends a path of
  the v2 API reference under the v2 base, and its executor knows only that
  base and Creative Lab's beside it. The userinfo endpoint belongs to the
  authorization server, whose endpoints the CLI takes from the metadata, as
  sign-in, refresh and logout do; opening `meshy api` to it would make the
  raw-request command a second, unchecked way there.
- Reviewer check: the tests cover a login with every claim, refreshed first;
  an API key with `sub` and `plan` alone, from the endpoint the metadata
  names and from the usual path without metadata; a key from
  `--api-key-file`; no plan in JSON and in `pretty`; a 401 to a login, to a
  host app's login and to an API key; a 403 to a restricted key, to an
  address outside the allowlist and another 403; a 404, a 429 and a 503; a
  redirect, not followed; a metadata request with no answer, which stops
  the run; a 401 sent again with a token refreshed meanwhile; the timeout;
  the China site; and that no key or token is printed, in JSON, in
  `pretty` or with `--debug`.

## D-117 A 402 for the plan suggests no top-up

*D-119 made a 403 with the same code `credit` (exit 9) too.*

- A 402 got the same recovery and hint whatever its cause: `top_up` with
  `meshy balance get`, and a hint to buy credits. When the API names the
  plan as the cause (`error.details.code: plan_upgrade_required`), neither
  helps: credits do not lift a plan's limit, and an agent that followed the
  recovery would check the balance or offer a top-up instead of telling the
  user that this request needs a higher plan. The limit is about one request
  (a kind of task, a model, a download), not the account: a Free plan
  creates tasks through a login, and Meshy decides per request which ones
  its plan covers.
- Such a 402 is still `credit` (exit 9), with no `error.recovery` and a
  hint that the request needs a higher plan, which credits do not lift, with
  the plans page, as the download gate's refusal for the plan already had
  (D-114). A paid plan can get it too, for a model kept to higher plans. Any
  other 402 (`insufficient_credits`, `credit_limit_reached`, a body without
  a v2 code) keeps the top-up recovery and its hint.
- A 403 with the same code, which other endpoints send (usage records for
  an account outside a Studio or Enterprise team), stays `server` (exit 1),
  as a 403 from the API is (D-102); `error.details.code` names the plan
  there too. Only a create's 402 and the download gate's refusal (D-114)
  are `credit`.
- What changes for a script: a 402 `plan_upgrade_required` has
  `error.recovery: null` where it had `action: top_up`; the exit code and
  `error.details` are unchanged.
- Reviewer check: `internal/exec` tests a 402 `insufficient_credits` with
  the top-up recovery and a 402 `plan_upgrade_required` with no recovery
  and a hint that names neither the balance nor a credit pack.

## D-118 A wait writes the task's id and status as JSON lines on stderr

- `make`, `create --wait` and `tasks wait` wrote their progress in `pretty`
  alone. In `json`, what every script and agent reads, they wrote nothing
  until they exited, though the docs said progress goes to stderr. A create
  that waits for minutes looked hung, and one killed at a shell's time limit
  had paid for a task whose id only the local journal knew.
- In `json` and `ndjson` the same progress now goes to stderr as one compact
  JSON object per line: `{"event":"accepted","task_id":"…"}` when the API has
  accepted the create, before the credential of the wait is read and the task
  polled, then `{"event":"status","task_id":"…","status":"…"}` for the first
  status read and for each one that differs from the last. `accepted` is the
  word of `result.submission.state`, and a replayed `--operation-id` has the
  line too. stdout is unchanged: one envelope.
- JSON and not the lines of `pretty`: those are a view for a person and may
  change, and stderr also carries prose (`error:`, `hint:`, logs), from which
  a line that starts with `{"event":` is easy to tell.
- No percentage, and nothing for a poll that changed nothing or failed: an
  agent's shell feeds the output into its context, and a long wait would fill
  it with lines that ask for no action. `pretty` keeps its percentages.
- No command to wait with in the `accepted` line: the envelope's
  `result.next` and `error.recovery` have it, and withhold it when the stored
  login changed meanwhile, which is known only after the line.
- `tasks stream` follows the same rule in `json`. In `ndjson` its events are
  already lines on stdout, so stderr has none.
- A reader that closes stderr after the line it wanted does not end the run:
  what it no longer reads is dropped, where Go would end the process with
  SIGPIPE before the result of a paid task reached stdout. That holds for
  every write to stderr and not for these lines alone, as a wait that timed
  out or failed writes its `error:` line before its envelope. A closed stdout
  still ends the process, and a program the CLI runs (npm) gets the stderr of
  the process itself, so it still finds a terminal there.
- No flag for it: `2>/dev/null` silences it, and `2>&1` was never a way to
  read the envelope, since a failure's `error:` line is on stderr too.
- What changes for a script: a wait that succeeded wrote nothing to stderr
  and now writes these lines. One that treats any stderr output as a failure
  must go by the exit code.
- Reviewer check: `internal/cmd` tests the lines of `make`, `create --wait`,
  `tasks wait` and `tasks stream`, with one envelope on stdout; the
  `accepted` line when no read of the task was answered; no line from a
  create that does not wait; and, with a stderr nobody reads, the envelope
  and exit code of a wait that succeeded, failed or timed out.

## D-119 A 403 is sorted by what the API refused, and an unknown flag says where to look

- Every 403 was `server` (exit 1) with no hint, except Creative Lab's to a
  login (D-102). The API answers 403 for four different things: a permission
  the credential lacks, the credential or account itself, the plan, and
  input that content moderation blocked. `server` reads as a fault of
  Meshy's that passes, when none of the four does by itself; the permissions
  the API said were missing were dropped; and the exit-code table already
  gave exit 3 to a login without a permission.
- `output.CodeForAPIError` sorts a 403 by the body's `code`, then by its
  `type`, as the API asks of a client that meets a code it does not know:
  - `scope_not_granted`, `ip_not_authorized` and any other
    `permission_denied` (`team_access_denied`, `access_denied`, a code to
    come) are `auth` (exit 3);
  - `moderation_blocked` and the codes that start with it, and any other
    `invalid_input`, are `validation` (exit 4);
  - `plan_upgrade_required` is `credit` (exit 9), as its 402 is (D-117), so
    one cause has one exit code whatever the endpoint;
  - a 403 whose body names none of these stays `server`.
- One refusal is known by its message. Creative Lab has no v2 error body, and
  when a team's IP Filtering flags an image it answers a message without a
  code, as it does for a banned account. It is an input to change, so
  `exec.ResponseError` makes it `validation` too, with a hint
  (`creativeLabImageRefused`): on a `/creative-lab/` path only, with no code,
  and for the messages known from it:
  `Content flagged for intellectual property violation` (a create, sometimes
  with what it saw after it), and `prohibited content` or
  `intellectual property content` (a task flagged when it is read or built
  on). Matching text is brittle, so it fails safe: a message that changes,
  or that only names what was flagged, is `server` with the message shown,
  as every other 403 without a code is. The opposite rule, an image refusal
  unless the message is about the account, would tell a banned account to
  change its image.
- No exit code is new. Two of the classes are the closest the table has, not
  an exact fit. `auth` for `access_denied` and `team_access_denied`: signing
  in again does not lift them, but what the API refused is the caller, and
  not the request or its own health; they have no `login` recovery, and
  their hint says that sending the request again does not help. `validation`
  for moderation that withholds a finished task's files: nothing in that
  request is wrong, but the API refused it for its content, not for a fault
  of its own. A separate exit code for a missing permission was not added:
  `error.details.code` tells it from a refused login.
- `error.details.required_scopes` carries the missing permissions, and the
  hint names them. A stored login's recovery is `login`, with the command
  that signs that profile in again on its own site (`Resolver.Relogin`), and
  its hint first runs `meshy catalog refresh`, since a login asks for the
  permissions the CLI's copy of the API reference lists. A host app's login
  is made again in the host app. An API key has no recovery: its owner uses
  another key or edits this one's access. Creative Lab's refusal of a login
  keeps `use_api_key` (D-102); an API key limited to some permissions, which
  it refuses too, is told that it takes a key with full access.
- Moderation gets the same hint from a 400, which some endpoints answer. A
  download that moderation refuses says the task's files are withheld
  instead: there is no input to change.
- `auth whoami` follows (D-116): its two 403s with a hint are `auth`.
- An unknown command or flag had a message alone. Its hint now names the
  lookup: `meshy schema <command>` and `--help` for a command generated from
  the API reference, `--help` alone for a command `meshy schema` does not
  know. A mistyped command still names the closest one in the message; flags
  have no such guess, since cobra has none and a wrong flag guessed for a
  create could change what is paid for.
- What changes for a script: these 403s exit 3, 4 or 9 where they exited 1,
  and `error.code` with them. A script that took exit 1 for them reads
  `error.http_status` or `error.details.code`, which are unchanged.
- Reviewer check: `internal/output` tests the class of every code the API
  documents for a 403, and of an unknown one by its type; `internal/exec`
  the hint of each; `internal/cmd` a missing permission met with a stored
  login on each site, on another API base, with a host app's login and with
  an API key, by a read and by the stream; Creative Lab's refusals of a
  login, of an image and of a banned account; the download
  operation and `auth whoami`; and the lookup hint of generated, hand-written
  and unknown commands.

## D-120 Flag help ends with the allowed values and the default

- `--help` showed the first sentence of a flag's description, and the values
  and the default are usually further on: for `--ai-model` it named no
  model. Each flag of an API command now ends with what its schema fixes, in
  one pair of parentheses: `(required; one of: triangle, quad; default
  triangle)`, `any of:` for a list. They come from the same schema as
  `meshy schema`, so a value the API adds shows up without a release
  (D-103), and nothing is restated by hand.
- Up to 15 values are listed. Of a longer list help shows the first 8, how
  many more there are and the command that has them: `and 15 more in meshy
  schema tasks list`. That keeps every model name in sight (the longest
  model list has 11) and cuts the one list that is a catalog of task types.
  The default is shown even when the cut leaves it out. Wrapping the help was
  not chosen: the rest of it leaves long lines to the terminal, and one line
  a flag is what `grep` and scripts read.
- A Creative Lab command is not in `meshy schema`, so its help lists every
  value. Its defaults moved from the descriptions into the schemas, so help
  says them once and the same way.
- A default the schema does not fix is not shown: `--should-remesh` and
  `--topology` depend on the model, and only the description says how. A
  number's range is not shown either. The schema's bounds can be wider than
  the rule (`--base-thickness-mm` has a minimum of 0 there and takes 0.1 to
  10; `--page-size` takes 255 and returns at most 100 items), so help would
  contradict the sentence before it. `null` is left out: a flag cannot
  send it.
- A boolean shows `[=true|false]`, as the CLI's own flags do: with a default
  of `true`, `--should-texture=false` is the only use of the flag.
- A sentence the reference wraps over two lines is no longer cut at the line
  break, which would leave the values after half a sentence.
- Help only: flag names, what is sent and what is checked are unchanged, and
  a value the CLI does not know is still sent with a warning.
- Reviewer check: golden flag help for `image-to-3d create`, `tasks list` and
  three `creative-lab lamp` commands, and a loop over every API command that
  holds each flag to one line with its values and default, and those to 400
  characters. The description before them has no limit: its length is the
  API reference's.

## D-121 A create without its input, or with a file over the API's limit, is refused before it is sent

- The API reference marks a field required only when every request needs it.
  Where a create takes one of several inputs, the rule is in the
  descriptions alone, so `image-to-3d create --dry-run` with no input
  passed, and a run was refused by the API. The overlay already listed
  groups of which a request may send at most one (`exclusive`); it now also
  lists groups of which a request must send at least one (`one_of`). A group
  in both takes exactly one. A request with none of a group is a usage error
  (exit 2) that names the flags, and `meshy schema` shows both lists.
- The groups, each from what the reference says of the request or of its
  fields:

  | Command | A request sends |
  |---|---|
  | `image-to-3d create` | `image_url` or `input_task_id`; with both, the API uses the task |
  | `multi-image-to-3d create` | `image_urls` or `input_task_id`; with both, the API uses the task |
  | `image-to-image create` | `reference_image_urls` or `input_task_id`; with both, the API uses the task |
  | `text-to-3d create` | `prompt` (one call, or a preview) or `preview_task_id` (a refine) |
  | `convert`, `model-edit`, `print analyze`, `print multi-color`, `print repair`, `remesh`, `resize`, `retexture`, `rigging` and `uv-unwrap create` | exactly one of `input_task_id` and `model_url` |
  | `resize create` | also at least one of `resize_height`, `resize_longest_side`, `auto_size` and `origin_at`, and not both `resize_height` and `resize_longest_side` |
  | `retexture create` | also exactly one of `texture_prompt`, `texture_image_url` and `multiview_image_urls` |
  | `animations create` | exactly one of `action_id`, `action_ids` and `motion_task_id` |

- A group is listed only when the API refuses a request with none of it
  whatever else the request holds. A field needed only with some value of
  another is left to the API: `texture_model` unless `should_texture` is
  false, the prompt of a split by parts or by color, which of `prompt` and
  `preview_task_id` a `mode` needs. So is a value that asks for nothing
  (`auto_size: false` as the only size), and `auto_size` beside
  `resize_height` or `resize_longest_side`: the API refuses that pair when
  `auto_size` is true and takes it when it is false.
- Null and a blank string count as not sent in both kinds of group; zero and
  false count as sent (action 0 is an animation). An empty list is no input,
  so it does not satisfy a `one_of` group. In an `exclusive` group it counts
  as sent, as before: the API refuses an empty `multiview_image_urls`, so
  `retexture create` with a prompt and `[]` stays a usage error.
- A fetched reference (D-103) may give a create a new input this release
  does not know, and a request with only that input must not be refused.
  When a fetched operation has a body field the built-in command lacks, its
  `one_of` groups are dropped, with a note in `meshy catalog status`, and
  the API decides. `exclusive` groups stay: a new field does not make two
  of the old ones acceptable.
- A local file was refused over 200 MiB, whatever it held, so a 150 MiB
  model was read, encoded and sent only for the API to refuse it. The limit
  is now the API's for the kind of file: 20 MB for an image (a Creative Lab
  photo too), 100 MB for a model, 200 MB for a video. The error names it and
  what to do: a public URL for a model, which the API takes up to 400 MB that
  way; a smaller file for an image or a video, whose limit is the same by
  URL. The reference gives the image and video limits in bytes (20,000,000
  and 200,000,000), and does not say which 100 MB a model's is: the CLI takes
  the larger reading, 100 MiB, and leaves the difference to the API rather
  than refuse a file it takes. The size of a `data:` URI given as such, and
  of a URL's file, is the API's to check, as before.
- These limits are in the code, not read from the descriptions, which are
  prose. A test compares them with the description of every media flag, so a
  spec refresh that moves one fails until the code follows. A CLI older than
  such a change refuses a file the API came to take; its URL still works.
- `--dry-run` has `result.note`: the request was checked on this machine
  only, and the API may still refuse it. The note of `make --dry-run` ends
  with the same sentence.
- What changes for a script: a create that the API answered with a 400
  (`validation`, exit 4) for a missing input or an oversized local file, and
  a dry run of one, which exited 0, now exit 2 (`usage`) with nothing sent.
- Reviewer check: a create whose reference says "send one of" has its group
  in `overlay/cli.yaml` and in `TestEmbeddedOneOfGroups`, which sends each
  member of a group alone and none of it; the limits are held by
  `TestInlineMediaHoldsTheAPILimits` and `TestInlineLimitsAreTheReferences`.

## D-122 A release stops when its copy of the API spec is stale

- A release embeds `spec/openapi.v2.json`, which commands use until the first
  fetch of the published spec, offline, and with `MESHY_CATALOG=embedded`
  (D-103). Refreshing it before a release was a step in `spec/README.md` that
  nothing checked, and 1.0.0 to 1.2.0 shipped the same copy while the
  published spec moved on. `release.yml` now runs `cmd/check-spec` before it
  builds anything, and stops when the copy is not the published spec.
- The check compares what the two specs hold, not their versions or their
  bytes. The docs site also publishes the same spec again under a new
  `info.version`, so comparing versions would stop a release whose copy was
  refreshed hours before, with nothing to gain from another refresh. Any
  other difference counts, in either direction: a published spec that went
  back to an earlier one is still the API of the day.
- A published spec that cannot be fetched or read stops the release too: a
  check that passes when it learned nothing would not be noticed.
  `allow-stale-spec`, an input of the workflow, turns either result into a
  warning on the run, for a release that cannot wait. A run that resumes a
  release (its tag exists at this commit) only warns as well: packages may
  already be published from the commit, and stopping would leave the
  release half done.
- The check runs in the release only, not on pull requests, where a change
  to the published spec would fail work that has nothing to do with it.
- Reviewer check: the tests cover the same spec, one with only another
  version, one with other content, a published spec that cannot be fetched
  or read, each with and without `-allow-stale`, and an embedded copy that
  cannot be read, which always fails.
