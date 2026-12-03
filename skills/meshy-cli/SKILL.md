---
name: meshy-cli
description: "Generate 3D models, motion clips, 2D images, bas-reliefs and Creative Lab print products with the Meshy API through the meshy-cli command — text-to-3D, image-to-3D, text-to-motion, remesh, UV unwrap, rigging, animation, retexture, printability, auto split into printable parts, photo to relief model and depth map (3D print, laser engraving, CNC), per-task credit usage, selective downloads, face checks, OBJ print preparation and slicer launch. Use for any Meshy asset or 3D-printing request."
license: MIT
compatibility: Requires meshy-cli on PATH (Node 22.12+, no Python) and a stored credential, MESHY_API_KEY or --api-key-file for API commands; network access to api.meshy.ai. Local helpers work offline.
metadata:
  version: "1.4.0"
  cli-help: "meshy --help"
---

# meshy-cli

## Setup

`npm i -g meshy-cli`, then `meshy auth login` (browser) or
`meshy auth login --with-key msy_...`. `MESHY_API_KEY` also works and wins over
a stored profile, which is what CI wants; `--api-key-file ./keys.env` reads only
`MESHY_API_KEY` from an explicit dotenv-style file (nothing is auto-discovered or
executed; do not use Node's `--env-file`). Never echo the key back or write it
into a shell profile. `meshy doctor` checks the environment without touching the
network; `meshy doctor --check-api` makes one free balance call. In mainland
China, log in with `meshy auth login --region cn`: the same account, and later
commands call `api.meshy.cn` on their own.

## Parse the envelope

Every command prints one `meshy.cli/v1` envelope on stdout. Add `--format json`
to every command you parse: untyped, `--format` is `pretty` at a terminal and
`json` elsewhere; say it and the rendering is fixed however you are spawned.
`pretty` is a human view that drops fields, so never parse it; `json` and
`ndjson` carry no colour codes. stdout is then exactly one JSON object with six
keys — `schema_version, command, ok, result, error, warnings` — and nothing
else. Progress goes to stderr as plain lines
(none under `ndjson`); it is for people, so read ids from stdout, not from it. `ok` is whether the
CLI operation completed; `result.task.status` is the server's task state (a `get`
of a FAILED task is `ok:true`). Fields the server did not send are `null` —
never treat a `null` `face_count` or `consumed_credits` as 0. `error.code` and
the exit code (below) are stable; `error.recovery.command`, when present, is a
command you can run verbatim, once a `<dir>`/`<file>` placeholder in it (download
recoveries) is replaced with a real path. The exception is exit 10: its
`… list   # …` only names the resource to check (see Exit 10 below).

## One model, one command

```bash
meshy make "a red sports car" -o car.glb     # prompt → text-to-3d preview → refine
meshy make ./cat.png -o out/cat/             # image  → image-to-3d, textured
meshy make "a red sports car" --dry-run      # planned steps + estimate, no spend, no network
meshy make "..." --max-credits 25                               # refuse to start over budget
meshy make "..." --async                     # one POST, returns step 1's task_id + pending_steps
```

The input decides the chain and nothing else does. If a later step fails, the
result carries the finished step's task id and the `resume` command — run it
verbatim rather than starting over, or the finished step is paid for twice.

## Everything else

`meshy resources` indexes every command (kind `task`, `query`,
`action` or `local`); each task resource carries the same verbs:

```bash
meshy <resource> create [flags] [--data '<json>'] [--async] [--timeout <s>] [--operation-id <id>]
meshy <resource> get|wait|stream|delete <task-id>
meshy <resource> list [--page-size <n>]
```

- `create` blocks until the task is terminal; `--async` submits **exactly one
  POST** and returns `result.submission.task_id` — parse ids from stdout, never
  from text shown in chat. `wait <id>` polls (`--timeout 0` = one query, exit 8 on
  timeout with the last status kept; a reply that lands after the deadline is a
  timeout, not a success); `stream <id> --format ndjson` follows Server-Sent
  Events (one line per event, last line `event:"outcome"`, which carries the `-o`
  download manifest).
- **Never re-run a create after exit 10** (`submission_unknown`): the request was
  sent and the server may have created the task. Reconcile first by the Exit 10 steps
  under "When something fails". `error.recovery.command` (`meshy <resource> list   # …`)
  only names the resource: do not run it as is or append flags to it, since everything
  after its `#` is a comment. Pass `--operation-id <your-id>` to a create so a
  repeat of the same request replays the recorded outcome instead of billing again;
  a different key/account, payload or image under the same id is refused (exit 2).
  An OAuth profile without an account id or login id (saved before `login_id` existed)
  is refused a replay (`credential_unverified`) — run `meshy auth login` once first.
- **An error after `create` was accepted still names the task**: read
  `result.task_id` / `result.submission.task_id` and `result.next` from any
  non-zero exit (11 local I/O, 8 timeout, 130 interrupt) before deciding
  anything; never create again because a later step failed.
- `-o <dir>` saves the primary files of a SUCCEEDED task (model formats it produced,
  thumbnail, images, the rig/animation result in GLB) plus `meta.json`; `-o <file.ext>`
  saves the one file of that format (`-o car.glb`, `-o hero.fbx` on a rig). Texture
  maps a GLB already embeds, the rig's bundled walking/running clips and FBX copies
  stay on the server, listed in `result.downloads.skipped`; `--all-assets` (directory
  only) saves them too. Between pipeline steps pass the task id
  (`--input-task-id`, `--rig-task-id`) instead of downloading.
- `--save-json <file>` stores the raw API task (use it as the input of `download` and
  `inspect faces`); `--include-raw` puts the raw response under `result.task.raw`.
- `--data '<json>'` reaches any field the CLI has no flag for (flags win, explicit
  `false`/`0` survive); `meshy api <METHOD> <PATH>` reaches any endpoint it has no
  command for. Media flags and the same fields inside `--data` accept URLs, local
  files and `data:` URIs.

## Creative Lab, UV, catalog, showcases

```bash
meshy uv-unwrap create --input-task-id <id> --async              # GLB only, ≤40k faces (server enforces)
meshy creative-lab <figure|vinyl-figure|brick-figure|lamp|keychain|fridge-magnet|keycap|fidget-pixel> prototype create --image-url ./photo.png --name demo --async
meshy creative-lab <product> build create --input-task-id <prototype-id> [--model-format …] [--options '<json>'] --async
meshy creative-lab fidget-collapsible create --image-url ./photo.png --async   # one stage → STL
meshy animation-catalog list --category DailyActions --search wave   # free; search is server-side
meshy auto-split create --input-task-id <id> --mode by_parts --prompt "head, torso" --async   # printable parts
meshy usage tasks --start-time 2026-08-01T00:00:00Z                 # Studio/Enterprise; credits per task
meshy showcases list --search car --page-size 3                      # Enterprise only; EVERY request is billed
```

Prototype meanings differ: most yield a concept image, lamp also yields a
lampshade GLB, keycap yields `candidate_ids` (pass one as the build's
`--candidate-id`), fidget-pixel needs `--type person|other`; keychain takes
`--name-text` (≤10 characters, printed flat on the face, not engraved). Build consumes a SUCCEEDED prototype
made through this API with the same key (web-app prototypes → 404). Lamp builds
output `lamp_stl`/`base_stl` or `bundle_zip`; keychain/fridge-magnet `obj` and
keycap `obj_zip` are ZIP bundles saved as `.zip`; fidget-pixel builds a 3MF.
Never call `showcases` in a health check.

## Relief (photo → bas-relief model and depth map)

```bash
meshy relief create --image-url ./photo.jpg -o out/relief/              # GLB + STL + depth_map.png + preview
meshy relief create --image-url ./photo.jpg --variant high --size-mm 120 --target-formats 3mf -o out/plaque/
meshy relief create --image-url ./photo.jpg --depth-only -o heightmap.png   # the 16-bit depth map alone
```

Use `relief` when the user wants a photo turned into a relief, plaque, medallion
or engraving, or a height map for laser or CNC software; the Creative Lab
keychain and fridge magnet are styled products with a prototype stage, not this.
Every task costs 20 credits, a depth-map-only task too, and needs a paid plan
(exit 9 on the free plan or without credits: relay it, do not retry).

- `--variant low` (default) is shallow, for laser engraving, CNC and thin
  plaques; `high` is deeper, for 3D-printed pieces.
- `--depth-only` returns only `depth_map_url` (a 16-bit grayscale PNG, relative
  heights): no model, no preview. Use it when the user asked for a height or
  depth map only. Model settings are refused with it.
- `--target-formats` (default `glb,stl`) is the only set generated: `glb`, `obj`
  (+ MTL), `fbx`, `stl`, `usdz`, `3mf`. STL and 3MF are in real millimetres, for
  printing. `--color-mapping true` colors GLB/OBJ/FBX/USDZ only; STL and 3MF stay
  white. Ask only for the formats the user needs: an STL is 80-105 MB at the
  default `--mesh-resolution 1024` and about 300 MB at 2048 (more with a bend).
- `--remove-base true` cuts the background away (then `--base-thickness-mm` is
  left out or 0); `--bend-mode convex|concave` curves it. Ranges and the
  combinations the API would ignore are refused before the request (exit 2).
- `-o <dir>` saves the models, `depth_map.png` and the preview;
  `meshy download --task-json <file> --asset depth_map --output <file.png>`
  fetches the depth map alone. It is never converted to another image format.
- **A relief task cannot feed another command** (`remesh`, `convert`, `resize`,
  `auto-split`, `multi-color-print` …: 403). Pick the formats, size and depth at
  create time; to change them, create a new relief.

## Downloads, printing (local, no key)

```bash
meshy download --task-json ./task.json --list
meshy download --task-json ./task.json --model-format glb --output ./model.glb
meshy download --task-json ./rig.json --asset result.basic_animations.walking_glb_url --output ./walking.glb
meshy download --resource image-to-3d --task-id <id> --all --output-dir ./out/
meshy inspect faces --model ./model.glb --max-faces 300000      # exit 0 pass | 12 fail | 13 unknown
meshy mesh prepare-print ./model.obj --height-mm 75              # writes ./model.print.obj (Y-up → Z-up, grounded)
meshy slicer detect
meshy slicer open --slicer OrcaSlicer --file ./model.print.obj  # launch only; not proof of import
meshy view ./model.glb --detach --no-open --format json           # result.url: interactive 3D view on 127.0.0.1
```

`download` needs an explicit selector when a task has several assets (it lists
them and exits 2 otherwise); it never overwrites without `--overwrite`. `inspect
faces` answers only the face-count question. The API does not report
`face_count`, so measure the downloaded model with `--model <file.glb>`; a task
source answers `unknown` (exit 13) — never treat that as a pass, and do not
start a remesh unless the user agrees. `prepare-print` never edits the input unless
`--in-place`. `view` shows a local `.glb`/`.gltf` in a browser viewer served on
127.0.0.1 (nothing is uploaded; the page loads three.js from jsDelivr) and stops
after 30 minutes without a request; `--detach` returns the URL at once.

## Constraints that will bite

These are API rules, not preferences — ignoring them produces failed tasks:

- **`refine` only works on a `text-to-3d` preview** (it consumes that task's
  latents). Uploaded models, `image-to-3d` output and remeshed meshes are
  textured with `retexture` instead.
- **`rigging` needs a textured biped GLB** under 300k faces, with clear limbs —
  not props, quadrupeds or untextured drafts. Too dense? `remesh` first. A
  successful rigging task already bundles walking and running clips
  (`result.basic_animations.*`), so check its result before calling `animate`.
  Leave out `--texture-image-url`: the rig keeps the model's own textures, and
  the flag replaces them with one image and drops the PBR maps.
- **`animate` takes a rigging task id**, not a model task id, plus exactly one
  of: an integer `--action-id` from the catalog, `--action-ids` (up to 10, one
  file with one clip each, billed per action) or a text-to-motion
  `--motion-task-id` (biped rigs).
- **`text-to-motion` produces a standalone skeletal clip**, not an animated
  character. Pass a 2–10 second duration in 0.5-second increments.
- **`repair-printability` drops textures and invalidates UVs.** Run it before
  texturing, or re-`retexture` afterwards.
- **A local `--model-url` must be `.glb`/`.gltf`** (multi-color-print: `.glb`)
  on every command: the API takes inline models as glTF only. Pass
  `.stl`/`.obj`/`.fbx` as an http(s) URL, or use `--input-task-id`.
- **`meshy delete <id>` never reaches Creative Lab tasks**; `meshy creative-lab
  <product> <stage> delete <id>` cancels one instead (`canceled: true`).
- **`uv-unwrap` takes one source** (`--input-task-id` or `--model-url`, GLB only).
- `multi-image-to-3d` takes 1-4 views of one object; use `image-to-3d` unless
  multi-view input was asked for. Both accept `--input-task-id` of a SUCCEEDED
  `text-to-image` / `image-to-image` task, so a generated image chains to 3D.
- `image-to-3d` and `multi-image-to-3d` texture by default, like the API (one
  task, full PBR maps, 4k base color). `--should-texture false` is an untextured
  draft to confirm first; texture it later with `retexture`.
- **`--texture-model`** picks the texture model apart from the geometry:
  `meshy-7` (the default on Meshy 7.1 and smart topology; PBR, up to 8K),
  `meshy-n1` (a 2K base color from the input images; no texture prompt, no PBR)
  or, on `image-to-3d` only, `meshy-6-lite` (2K). The CLI's texture defaults
  follow it (2K for `meshy-n1` / `meshy-6-lite`, PBR off for `meshy-n1`) and it
  refuses what the texture model cannot do. `create --help` lists which geometry
  and texture model suit which project (game character: `--model-type
  smart-topology` + `--texture-model meshy-n1`); detail at
  https://docs.meshy.ai/en/api/models.
- **The default model is `latest` = Meshy 7.1** on all three generators.
  `--geometry-resolution 2k|4k` runs the Ultra geometry pass (+5 credits;
  text-to-3d: preview only; multi-image: `2k` only; not with smart-topology).
  `--model-type smart-topology` (text-to-3d and image-to-3d) has a native
  `--target-polycount`: meshy-t2.5 is the CLI default, 100-30000 (default
  15000); `--ai-model meshy-t2` selects T2, 100-15000 (default 10000). `retexture`'s
  `--multiview-image-urls` runs on Meshy 7 (pinned by default) or Meshy N1 — it
  takes 1-4 views of **the same object**, front first, not style references.
- **`retexture --ai-model meshy-n1`** (Meshy N1, 10 credits) makes a 2K base color
  texture from a reference image only: `--image-style-url` (read as the front view)
  or 1-4 `--multiview-image-urls` (front first, the rest in any order). No text
  prompt, no PBR maps, no 4K/8K: the CLI sends `enable_pbr: false` and `2k` for it
  and refuses `--text-style-prompt`, `--enable-pbr true`, `--texture-resolution
  4k|8k` and `--remove-lighting`. Models over the Meshy N1 face limit in the
  API docs are refused; check a local GLB with `meshy inspect faces --model <file>
  --max-faces <limit>`.
- Printing: `analyze-`/`repair-printability` take `--printer-type
  fdm|sla|full_color` and one `--intended-print-height-mm` /
  `--intended-print-longest-side-mm`; `multi-color-print` takes `--style
  realistic|cartoon` and `--printer-brand`. `text-to-image` / `image-to-image`
  take `--remove-background true` (transparent PNG).
- **A standalone refine defaults to 2k textures**: 4k/8k and `--remove-lighting`
  are refused for a meshy-6-lite preview, so pass `--texture-resolution 4k` only
  for a meshy-6 / meshy-7.1 / latest preview (`make` does).

## Finding an animation id

`--action-id` is an integer from Meshy's animation library. Ask the live
library (free): `meshy animation-catalog list --category Fighting --search kick` →
`result.items[].action_id`; `--action-ids 92,4` checks
stored ids. Ids are not `1..N` (the catalog contains `-2`, `-1` and `0`) — never
guess one. This skill also bundles a
snapshot as `animation-library.json` (with hand-written descriptions the API does
not return; it can lag behind the live catalog).

Categories: WalkAndRun, BodyMovements, DailyActions, Fighting, Dancing.

## When something fails

Exit codes: `0` ok · `1` task FAILED/CANCELED while waiting, or unclassified ·
`2` usage · `3` auth · `4` validation · `5` not found · `6` rate limit ·
`7` network · `8` timed out (task keeps running) · `9` out of credits ·
`10` submission unknown (do not re-create) · `11` local I/O · `12` check failed ·
`13` check unknown · `14` conflict (delete of an IN_PROGRESS task) · `130` interrupted.

- Exit 9 → run `meshy balance`, relay the number, do not retry.
- Exit 6 → back off; the CLI does not retry for you.
- Exit 8 → `wait`/`stream` the same task id again; it was not cancelled. A
  429/5xx/timeout on a status request is already retried while waiting; the
  default `--timeout` is 600 s, the API advises waiting up to 60 min.
- Exit 14 → the task is running: it cannot be stopped and its credits are spent.
  `wait` for the result; delete it afterwards only if the user wants the result
  gone (permanent, no refund).
- Exit 7 or 130 after `-o` on a task that SUCCEEDED → the task and its credits are
  fine; only the files are incomplete. Run `error.recovery.command` (the same `get … -o`)
  once the cause is gone: it replaces what that task already saved there and fetches
  the rest. Never create again to get the files.
- `result.downloads.material_links.status: "incomplete"` → name the references that
  stayed unresolved (`texture_maps[].resolved_to: null`) instead of claiming the model
  loads.
- Exit 10 → never submit the same create again blindly; reconcile by hand:
  - Run `<resource> list` with the create's own credential, since `list` shows only
    that account's tasks. The CLI uses the first one set of `--api-key`, `MESHY_API_KEY`,
    `--api-key-file`, a host app's injected `DSH_MESHY_CREDENTIAL` and the active stored
    profile: give `list` the one the create used and make sure none ahead of it is set
    (e.g. unset `MESHY_API_KEY` when the create used `--api-key-file`). A create a host
    app sent is checked from that host's session, but a host can switch logins within
    one session: if you cannot confirm it still uses the create's account, leave the
    operation unresolved. Keep `MESHY_REGION` and any base-URL override the same.
  - `list` is newest first, 10 per page: page on with `--page 2`, `--page 3`, … until
    the tasks are older than the operation's `started_at`
    (`meshy operations show <operation-id>`) or the list runs out. Compare
    `result.items[].created_at` (epoch ms, `--format json`) with `started_at`. A larger
    `--page-size` covers the range in fewer requests, ideally one.
  - Found → `meshy operations resolve <operation-id> --task-id <task-id>`.
  - Not found → not proof yet: the server may still be creating it. Check again a few
    minutes after `started_at`, paging the same way. Only if that check also gets past
    `started_at`, or to the end of the list (empty included), without finding it,
    `meshy operations resolve <operation-id> --not-created` (the same `--operation-id`
    then submits once). A failed `list`, pages you could not reach, a task that may
    have been deleted since (deleted tasks do not show in `list`), a check that took more
    than one page when deletions between those requests cannot be ruled out (later
    pages shift and can skip it; the pages look the same either way), or any doubt →
    leave it unresolved, tell the user, and do not create again, even though the check
    got past `started_at` or to the end of the list.
  - A replay that says the operation is `started` is the same case (the earlier process
    was killed mid-request).
- A `FAILED` task → relay `result.task.task_error.message` verbatim; do not guess a cause.
- Any error may carry `error.recovery.command` — prefer it over improvising, except
  after exit 10 (follow the Exit 10 steps above).

## Docs

Endpoint reference and pricing: https://docs.meshy.ai/en/api/
