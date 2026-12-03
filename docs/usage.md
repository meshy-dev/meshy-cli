# Using meshy-cli

The full guide for people at a terminal. Scripts and agents: see
[scripting.md](scripting.md). Every command also documents itself —
`meshy <command> --help` — and `meshy resources` lists them all.

## Auth

Log in once and the credential is stored for you:

```bash
meshy auth login                                # opens the browser (OAuth, loopback + PKCE)
meshy auth login --with-key msy_your_key_here   # paste an existing API key instead
meshy auth status                               # what's in effect, and does it work
```

The default `auth login` opens `https://www.meshy.ai/oauth/authorize` in your
browser, starts a loopback server on port 8765 (override with `--port`), and
waits for the callback. The authorize URL is always printed to **stderr** so you
can copy-paste it if the browser doesn't open automatically.

**China site:** one Meshy account works on both sites; only the endpoint
differs. `meshy auth login --region cn` signs in at `https://meshy.cn` and
remembers the region on the profile, so later commands call
`https://api.meshy.cn` without any flag. `MESHY_REGION=cn` does the same for a
single call or for `MESHY_API_KEY`; `--region global` switches back.

In headless or agent contexts where a browser is not available, use
`--with-key` or set `MESHY_API_KEY` instead. Set `MESHY_CLI_NO_BROWSER=1` to
suppress the browser-open attempt (the URL is still printed to stderr).

Or keep it in the environment — unchanged, and still the right choice for CI:

```bash
export MESHY_API_KEY=msy_your_key_here
meshy-cli --api-key msy_... balance             # or per-call
meshy balance --api-key-file ./keys.env         # dotenv-style file; only MESHY_API_KEY is read
```

Get a key at <https://www.meshy.ai/developers/keys>.

**Resolution order:** `--api-key` › `MESHY_API_KEY` › `--api-key-file` › a host app's credential (`DSH_MESHY_CREDENTIAL`, below) › the active stored profile.
The environment variable stays ahead of the stored credential on purpose, so a
CI runner is never overridden by whatever a developer once logged into on that
machine. With none of the four, commands exit `3` and print the command that
fixes it. An empty or placeholder `--api-key` / `MESHY_API_KEY` counts as unset.

**`--api-key-file`** reads exactly one variable, `MESHY_API_KEY`, from a
dotenv-style file (`export` prefix, quotes and `#` comments accepted; nothing is
expanded or executed, other keys are ignored). A file you name but that is
missing, malformed or key-less is an error — never a silent fall-through to
another account. There is no automatic `.env` discovery. The flag is not called
`--env-file` because Node.js itself intercepts that name anywhere in argv and
loads the whole file into the environment before the CLI starts.

**Where it lives:** `~/.config/meshy/credentials.v2.json`, mode `0600`, on every
platform (`MESHY_CONFIG_DIR` or `MESHY_CREDENTIALS_PATH` move it). The API key or
tokens in it are encrypted (AES-256-GCM); the key that opens them is kept by the
OS: the login Keychain on macOS, DPAPI on Windows, the Secret Service (GNOME
Keyring, KWallet) on Linux desktops. Where none of those is usable — CI,
containers, an SSH session, a locked keychain, or `MESHY_KEYRING=file` — the key
is a `0600` `master.key` file next to the credentials instead. Writes go through
a cross-process lock and a temp-file rename, because several agents driving this
CLI at once is the normal case. The global and China API hosts (`api.meshy.ai`,
`api.meshy.cn`) share this file, since one account works on both. A
non-production `--base-url-v1` reads and writes `credentials.v2.dev.json`
instead, so staging cannot clobber a production login. Stored profiles are only
ever sent to the v1/v2 origins they were resolved for (and to a Creative Lab base
on the same origin).

Releases before 0.8 kept a plaintext `credentials.json`. 0.8 reads it until its
first write, which moves the profiles into the encrypted file and deletes it. An
older CLI on the same machine then finds no login and signs in once on its own;
the two logins do not interfere afterwards.

**OAuth token refresh:** when the stored OAuth access token has less than 30
minutes left (for a token that lives less than 45 minutes: less than two thirds
of its lifetime, so 10 minutes for a 15-minute token), or has already expired,
the CLI silently refreshes it using the stored refresh token before running the
command, so a command never starts with a token about to run out. A refresh
failure with an unexpired token is swallowed (the existing token is used); a
failure with an expired token exits `3` with a
hint to run `meshy auth login`. Where the credentials directory cannot be
written — a sandboxed agent shell — the CLI does not refresh at all: the API
replaces the refresh token on every use, so a refresh it could not save would
spend the stored login. It uses a still-valid token as it is, and for an expired
one exits `3` saying where to refresh it; the stored login stays intact.
`auth login` checks the same thing before it opens the browser.

The refresh runs under the credentials lock, so commands started together
refresh once and the rest pick up the new token. Once a refresh request is
sent it is always saved, even if a second Ctrl-C or a terminate signal arrives
meanwhile; the exit follows the save. The API ends the previous access token as
soon as it issues a new one, so a command whose token another process replaced
gets a 401: it then retries once with the token now stored for the same login
(the same profile, or for `DSH_MESHY_CREDENTIAL` the login named by
`DSH_MESHY_SUBJECT`), and never with another account's.

**Who is signed in:** `auth status` and `auth list` show the `account` (name and
email) of a browser login. It is reported by the site at sign-in, so a login
made before 0.8, an API key, and the China site (which does not report it yet)
show `null`. `auth status --show-token` also prints the credential itself, for a
host app that hands it to sandboxed tools.

**Host apps (DeepSeek Harness):** a shell the host runs in a sandbox cannot
write the credentials directory, and the host may only add `DSH_*` variables to
it. The Meshy plugin therefore keeps the login on the host side and gives every
shell call `DSH_MESHY_CREDENTIAL` (the current access token or API key, used as
is and never refreshed or stored), `DSH_MESHY_REGION` (its site),
`DSH_MESHY_SUBJECT` (the account the operation journal binds to) and
`DSH_MESHY_STATE_DIR` (a writable directory for the operation journal).

**Profiles:** `auth login --profile work`, `auth list`, `auth use work`,
`auth logout [--all]`.

## One model, one command

`make` chains the documented flows so a caller who wants a model does not have
to pick an endpoint and carry task ids between steps:

```bash
meshy make "a red sports car" -o car.glb   # text-to-3d preview → refine
meshy make ./cat.png -o out/cat/           # image-to-3d, textured
```

The input decides the chain: a prompt runs the two-stage text flow, an image
runs the single textured `image-to-3d` task. There is no third judgement — no
route picked by inspecting the input, no image step inserted ahead of a prompt,
no pause between stages. Those are opinions, and a CLI that acts on its own
opinions spends someone else's credits. Compose anything else from the resource
commands below.

```bash
meshy make "a red sports car" --dry-run            # the steps and the estimate, no spend, no network
meshy make "a red sports car" --max-credits 25     # refuse to start when over budget
meshy make "a red sports car" --async              # submit step 1 (one POST), return its id + pending_steps
meshy make "a red sports car" --stop-after-first   # wait for step 1, then return the resume command
```

All guards run before the first task is created. If a later step fails, the
error carries the finished step's task id and the command that resumes from it —
running that beats starting over, which would pay for the finished step twice.
`--async` and `--stop-after-first` are mutually exclusive.

## At a glance

```bash
# account: total, monthly and permanent credits, next monthly reset
meshy-cli balance

# text → 3D (sync by default: blocks until the task finishes)
meshy-cli text-to-3d create --mode preview --prompt "a red sports car"
meshy-cli text-to-3d create --mode refine  --preview-task-id <id> --texture-resolution 4k

# image → 3D, textured by default like the API (full PBR maps, 4k base color);
# --should-texture false is the untextured draft (texture it later with retexture);
# --geometry-resolution 2k|4k runs the Ultra geometry pass (billed on top)
meshy-cli image-to-3d create --image-url https://example.com/cat.png --geometry-resolution 2k
meshy-cli image-to-3d create --image-url cat.png --should-texture false

# the texture model, apart from the geometry (create --help has the choose-by-project
# guide): meshy-7 (the default on Meshy 7.1 and smart topology; PBR, up to 8k),
# meshy-n1 (a 2k base color from the input images; no prompt, no PBR) or, on
# image-to-3d only, meshy-6-lite (2k). The texture defaults follow it: the CLI sends
# 2k for meshy-n1 and meshy-6-lite and PBR off for meshy-n1, and refuses what the
# texture model cannot do (a prompt, PBR, 4k/8k or --remove-lighting true on meshy-n1).
meshy-cli image-to-3d create --image-url hero.png --model-type smart-topology --target-polycount 20000 --texture-model meshy-n1
meshy-cli multi-image-to-3d create --image-urls front.png,side.png --texture-model meshy-n1

# text → standalone motion clip (Prime/FBX by default; Swift produces BVH)
meshy-cli text-to-motion create --prompt "a character waving" --duration 3

# smart topology: component-aware low-poly with a native polycount (triangles only).
# meshy-t2.5 (CLI default): 100-30000, default the API's 15000;
# --ai-model meshy-t2: 100-15000, CLI default 10000. Credits for either: 5 mesh only,
# 15 textured at 2k/4k, 20 at 8k. A meshy-t2.5 preview refines like any other.
meshy-cli image-to-3d create --image-url cat.png --model-type smart-topology
meshy-cli image-to-3d create --image-url cat.png --model-type smart-topology --target-polycount 25000
meshy-cli image-to-3d create --image-url cat.png --model-type smart-topology --ai-model meshy-t2
meshy-cli text-to-3d create --mode preview --prompt "a toy robot" --model-type smart-topology --target-polycount 8000

# printability with a print size: also checks (analyze) or thickens (repair) thin walls
meshy-cli analyze-printability create --input-task-id <id> --printer-type fdm --intended-print-height-mm 120
meshy-cli multi-color-print create --input-task-id <id> --style cartoon --printer-brand prusa

# multi-view → 3D (Meshy 7.1 by default); 2k turns on the Ultra pass (+5 credits),
# the web app's Ultra 2K geometry setting
meshy-cli multi-image-to-3d create --image-urls front.png,side.png,back.png --geometry-resolution 2k

# retexture an existing model from a prompt or a reference image (PBR maps, 4k base color).
# --ai-model meshy-n1 (Meshy N1, 10 credits) makes a 2k base color texture from reference
# images only — one image, read as the front view, or 1-4 views with the front first —
# with no text prompt and no PBR maps, on models within the face limit in the API docs; the CLI sends
# enable_pbr false and 2k for it, and refuses a prompt, PBR, 4k/8k or --remove-lighting.
meshy-cli retexture create --input-task-id <id> --image-style-url look.png
meshy-cli retexture create --input-task-id <id> --ai-model meshy-n1 --image-style-url front.png
meshy-cli retexture create --input-task-id <id> --ai-model meshy-n1 --multiview-image-urls front.png,back.png

# fire-and-forget (--async): exactly one POST, returns the task_id, query later
TASK=$(meshy-cli text-to-image create --prompt "mountain landscape" --async | jq -r .result.submission.task_id)
meshy-cli text-to-image get  "$TASK"
meshy-cli text-to-image wait "$TASK" --save-json ./task.json
meshy-cli text-to-image stream "$TASK" --format ndjson   # Server-Sent Events

# UV unwrap and Creative Lab (photo → printable product, two stages)
meshy uv-unwrap create --input-task-id <id> --async
meshy creative-lab figure prototype create --image-url ./photo.png --name demo --async
meshy creative-lab figure build create --input-task-id <prototype-id> --async
meshy creative-lab lamp build create --input-task-id <id> --model-format zip --options '{"diameter_mm":180}'

# animation library (free; server-side search), several clips in one file, a text-to-motion clip
meshy animation-catalog list --category DailyActions --search wave
meshy animate create --rig-task-id <rig-id> --action-ids 10,25,92
meshy animate create --rig-task-id <rig-id> --motion-task-id <text-to-motion-id>

# split a model into printable parts; usage records (Studio/Enterprise)
meshy auto-split create --input-task-id <id> --mode by_parts --prompt "head, torso, legs" --connectors true
meshy usage tasks --start-time 2026-08-01T00:00:00Z --endpoints image-to-3d --page-size 100

# photo → bas-relief model + 16-bit depth map (3D print, laser engraving, CNC); 20 credits, paid plan
meshy relief create --image-url ./photo.jpg -o out/relief/                      # GLB, STL, depth map, preview
meshy relief create --image-url ./photo.jpg --variant high --size-mm 120 --target-formats 3mf
meshy relief create --image-url ./photo.jpg --depth-only -o heightmap.png       # the depth map alone

# Enterprise showcases (billed per request)
meshy showcases list --search car --page-size 3 --model-format glb

# local helpers (no key, no network)
meshy download --task-json ./task.json --asset result.basic_animations.walking_glb_url --output walking.glb
meshy inspect faces --model ./model.glb --max-faces 300000
meshy mesh prepare-print ./model.obj --height-mm 75
meshy slicer detect
meshy doctor
meshy operations list --state unknown     # the local journal of create requests

# raw passthrough for any endpoint
meshy-cli api GET  /balance
meshy-cli api POST /text-to-3d --data '{"mode":"preview","prompt":"a cactus"}'
```

## What a person sees at a terminal

`pretty`, the default on a TTY, is a view designed per command, not a dump of the
payload. Every command shows the same view, whatever its JSON looks like:

```text
✓ [1/2] text-to-3d preview (geometry)  1m 27s  01a0c94c-…
✓ [2/2] text-to-3d refine (textures)   5m 36s  01a0c94d-…

✓ SUCCEEDED  text-to-3d-refine
Task     01a0c94d-eaba-710e-b5b7-da5b2f620c95
Created  2026-09-23 14:02
Took     7m 03s
Credits  ~30 (estimate for the whole chain)
Assets   glb, fbx · textures: base_color, metallic, normal, roughness · thumbnail

tip: download it now:  meshy download --resource text-to-3d --task-id 01a0c94d-… --all --output-dir ./a-lovely-baby-husky
     or add -o <dir> to make to save files automatically
```

- **Progress** goes to stderr. On a terminal it is one line redrawn in place:
  spinner, status, clock. When a step ends the line is frozen as a ✓ / ✗ line.
  Anywhere else (a pipe, CI, `2> log`) it is one plain line per status change.
  With `--format ndjson` there is none.
- **Results** show what a person acts on: status, the full task id, time,
  credits (only when the server reported them), and a summary of the assets.
  Signed URLs and raw timestamps are not shown; `--json` has every field.
  `list` is a table. Warnings are `warning:` lines on stderr. Errors are
  `error:` / `hint:` lines on stderr, and the hint is always a command a person
  can run.
- Commands without a dedicated view print their `result` as `key: value`, with
  local times and URLs stripped of their query strings.

## Resources

One command per endpoint. They are all registered and all supported, but they
are indexed by `meshy resources` rather than listed in `meshy --help` — that
help text is read on every invocation (an agent pays for the whole surface each
time), so it should not grow with the API. `meshy <resource> --help` documents
each one in full; `meshy resources` also lists the query and
local commands with their kind.

| Command | Meshy endpoint | Docs |
|---|---|---|
| `balance` | `GET /balance` | [docs](https://docs.meshy.ai/en/api/balance) |
| `text-to-3d` | `/text-to-3d` (v2) | [docs](https://docs.meshy.ai/en/api/text-to-3d) |
| `image-to-3d` | `/image-to-3d` | [docs](https://docs.meshy.ai/en/api/image-to-3d) |
| `multi-image-to-3d` | `/multi-image-to-3d` | [docs](https://docs.meshy.ai/en/api/multi-image-to-3d) |
| `remesh` | `/remesh` | [docs](https://docs.meshy.ai/en/api/remesh) |
| `convert` | `/convert` | [docs](https://docs.meshy.ai/en/api/convert) |
| `resize` | `/resize` | [docs](https://docs.meshy.ai/en/api/resize) |
| `uv-unwrap` | `/uv-unwrap` | [docs](https://docs.meshy.ai/en/api/uv-unwrap) |
| `rigging` | `/rigging` | [docs](https://docs.meshy.ai/en/api/rigging) |
| `animate` | `/animations` | [docs](https://docs.meshy.ai/en/api/animation) |
| `text-to-motion` | `/text-to-motion` | [docs](https://docs.meshy.ai/en/api/text-to-motion) |
| `retexture` | `/retexture` | [docs](https://docs.meshy.ai/en/api/retexture) |
| `text-to-image` | `/text-to-image` | [docs](https://docs.meshy.ai/en/api/text-to-image) |
| `image-to-image` | `/image-to-image` | [docs](https://docs.meshy.ai/en/api/image-to-image) |
| `multi-color-print` | `/print/multi-color` | [docs](https://docs.meshy.ai/en/api/multi-color-print) |
| `analyze-printability` | `/print/analyze` | [docs](https://docs.meshy.ai/en/api/analyze-printability) |
| `repair-printability` | `/print/repair` | [docs](https://docs.meshy.ai/en/api/repair-printability) |
| `auto-split` | `/print/split` | [docs](https://docs.meshy.ai/en/api/auto-split) |
| `relief` | `/relief` | [docs](https://docs.meshy.ai/en/api/relief) |
| `creative-lab <product> prototype\|build` | `/openapi/creative-lab/<product>/v1/<stage>` | [figure](https://docs.meshy.ai/en/api/creative-lab-figure) · [vinyl-figure](https://docs.meshy.ai/en/api/creative-lab-vinyl-figure) · [brick-figure](https://docs.meshy.ai/en/api/creative-lab-brick-figure) · [lamp](https://docs.meshy.ai/en/api/creative-lab-lamp) · [keychain](https://docs.meshy.ai/en/api/creative-lab-keychain) · [fridge-magnet](https://docs.meshy.ai/en/api/creative-lab-fridge-magnet) · [keycap](https://docs.meshy.ai/en/api/creative-lab-keycap) · [fidget-pixel](https://docs.meshy.ai/en/api/creative-lab-fidget-pixel) |
| `creative-lab fidget-collapsible` | `/openapi/creative-lab/fidget-collapsible/v1` | [docs](https://docs.meshy.ai/en/api/creative-lab-fidget-collapsible) |
| `animation-catalog list` | `GET /animations/library` (free) | [docs](https://docs.meshy.ai/en/api/animation#list-animations) |
| `usage tasks` | `GET /usage/tasks` (Studio/Enterprise; free) | [docs](https://docs.meshy.ai/en/api/usage) |
| `showcases list` | `GET /showcases` (Enterprise; every request is billed) | [docs](https://docs.meshy.ai/en/api/enterprise-api) |

Per-resource actions (all single-HTTP-call except `wait`/`stream`):

```
meshy-cli <resource> create [flags] [--data <json>] [--async] [--timeout <s>] [--operation-id <id>]
meshy-cli <resource> get    <task-id> [--save-json <file>] [--include-raw]
meshy-cli <resource> list   [--page <n>] [--page-size <n>] [--sort-by <field>]
meshy-cli <resource> wait   <task-id> [--timeout <s>]
meshy-cli <resource> stream <task-id> [--timeout <s>] [--idle-timeout <s>]
meshy-cli <resource> delete <task-id>
```

Top-level shortcut:

```
meshy-cli delete <task-id>
    # The shared DELETE accepts a task of any resource except Creative Lab, but
    # GET is per resource, so `get`/`wait`/`stream` live only on their resource.
```

Delete is permanent. A PENDING task is deleted and refunded. An IN_PROGRESS
one cannot be stopped and its credits are spent: the API refuses it (409) and
the CLI reports `conflict`, exit `14`, with the resource's `wait` command (none
from the top-level `delete`, which does not know the resource) to get the
result. A finished task is deleted without a refund, so delete it only if the
result should be gone. Creative Lab tasks are reached only through
`meshy creative-lab <product> <stage> delete`, and that one **cancels**: the
task stays, as `CANCELED` (PENDING refunded, IN_PROGRESS not, a finished task
refused), and the result says `canceled: true`, `deleted: false`.

`create` is **synchronous by default** — it polls until the task reaches a
terminal status (`SUCCEEDED` / `FAILED` / `CANCELED`) or `--timeout` hits.
Pass `--async` to return the `task_id` immediately; then call
`<resource> get <id>`, `wait <id>` or `stream <id>` when you need the result.

Polling follows the API's [task lifecycle](https://docs.meshy.ai/en/api/task-lifecycle)
guidance: the interval is the server's `Retry-After` when it sends one, and a
status request that fails with a `429`, a `5xx`, a read timeout or a dropped
connection is retried at the next tick — it says nothing about the task. A
`401`, `404` or malformed task still ends the wait at once. The default
`--timeout` is 600 s, shorter than the "at least 60 minutes from `created_at`"
the docs recommend: when it runs out the task keeps running, the error (exit
`8`) carries the task id, and `wait <id>` resumes. Pass `--timeout 3600` to
wait the whole hour in one go.

### Creative Lab

Eight two-stage products (`figure`, `vinyl-figure`, `brick-figure`, `lamp`,
`keychain`, `fridge-magnet`, `keycap`, `fidget-pixel`), each with a `prototype`
stage (photo → concept image; the lamp prototype also yields a lampshade GLB)
and a `build` stage that consumes a SUCCEEDED prototype created through this API
with the same key. Build options are validated per product before anything is
sent: lamp `--options` (diameter, thickness, light-source preset, rotations …)
with `--model-format stl|zip`; keychain and fridge-magnet relief options with
`--model-format glb|obj|zip` — their `obj` output is a ZIP bundle and is saved
as `.zip`; keycap `--candidate-id` (from the prototype's `candidate_ids`) and
`--options` (`head_size_mm`, `vertical_offset_mm`), delivering a GLB and an OBJ
bundle (`model.obj.zip`) at real-world millimetres; fidget-pixel `--options`
(`shape`, `grid_size` 16|32, `piece_size_mm`, `color_count`, `piece_height_mm`)
and a 3MF board. The fidget-pixel prototype needs `--type person|other`; the
keychain prototype takes `--name-text` (up to 10 characters, printed as a flat coloured detail; the build
inherits it). The figure-style products have no build options. Prototypes made
in the web app are rejected by the server (404).

`fidget-collapsible` has a single stage:
`meshy creative-lab fidget-collapsible create --image-url ./photo.png` →
a printable STL (plus a preview GLB when available), with the same
get/list/wait/stream/delete verbs.

### Relief

`relief` turns one photo into a bas-relief model and a 16-bit grayscale depth
map, for 3D printing, laser engraving and CNC carving. A task costs 20 credits,
depth map only included, and needs a paid plan (`402` on the free plan). The
photo is a JPG, PNG or WebP of at most 20 MB and at least 32 × 32 px; a local
file is sent inline.

```bash
meshy relief create --image-url ./photo.jpg -o out/relief/
meshy relief create --image-url ./photo.jpg --variant high --carving-depth-mm 10 \
  --bend-mode convex --bend-angle 90 --color-mapping true --target-formats glb,obj,stl -o out/plaque/
meshy relief create --image-url ./logo.png --remove-base true --removal-threshold 0.05 --target-formats stl
meshy relief create --image-url ./photo.jpg --depth-only -o heightmap.png
```

- `--variant low` (the default) carves shallow, for laser engraving, CNC and
  thin plaques; `high` carves deeper, for printed pieces. The variant shapes the
  depth map and sets the default `--carving-depth-mm` (3 or 6).
- `--depth-only` returns only the depth map: no model, no preview image, the
  same price. The model settings do not apply to it, so the CLI refuses them.
- `--size-mm` (20-250, default 60) is the photo's longer side on the model.
  `--carving-mode engrave` cuts the subject in instead of raising it.
  `--remove-base true` cuts the background away and builds no plate; with it,
  `--base-thickness-mm` is left out or 0 and `--removal-threshold` (0.01-1)
  sets what counts as background. `--bend-mode convex|concave` with
  `--bend-axis` and `--bend-angle` curves the relief.
- `--target-formats` (default `glb,stl`) lists the only formats generated:
  `glb`, `obj` (with its MTL), `fbx`, `stl`, `usdz`, `3mf`. STL and 3MF keep the
  real size in millimetres. `--color-mapping true` colors GLB, OBJ, FBX and
  USDZ with the photo and returns the texture; STL and 3MF stay white.
- Files are large: at the default `--mesh-resolution 1024` a GLB is about
  40-50 MB and an STL 80-105 MB; at 2048 about 150 MB and 300 MB, and a bend
  makes them larger still. List only the formats you need.

Every documented range and rule is checked before the request, also for the
same fields in `--data`. A parameter the API would ignore in the combination
asked for (a threshold without `--remove-base true`, a bend angle with no bend)
is refused rather than sent. `--carving-depth-mm 0` with `--remove-base true`
is sent, with an `empty_model` warning: it builds an empty model that is still
billed.

`-o <dir>` saves every model format, the depth map (`depth_map.png`), the
preview and, when an OBJ or FBX needs it, the texture; `meshy download
--asset depth_map` fetches the depth map alone. The depth map is never
converted to another image format: that would drop its 16-bit levels.

A relief task cannot be the input of another command (`remesh`, `convert`,
`resize`, `auto-split` …): the API answers 403.

## Saving artifacts with `-o` and `meshy download` (selective)

When `-o` is set on a `create`/`wait`/`get`/`stream` or on `make`, the CLI
saves the task's **primary** files with the same downloader as `meshy download`,
writes a sidecar metadata file, and reports the download in `result.downloads`
(stdout keeps the usual envelope; keys are the `meshy download --asset` keys).
Directory-mode outputs share a single `meta.json`; single-file outputs get a
per-file `<stem>_meta.json`. A task that is not yet SUCCEEDED yields
`downloads.state: "not_ready"` with exit 0.

The primary files are:

- every model format the task produced. That is GLB unless `--target-formats`
  asked for more.
- the primary thumbnail, the relief depth map, the generated images, motion
  clips, `processed_*` outputs and reports (`printability.json`).
- the rig or animation result in GLB (`rigged_character.glb`, `animation_glb.glb`).

Left on the server by default, and listed under `result.downloads.skipped`
(`{key, reason}`) and in `meta.json`:

- `embedded_textures`: the texture PNGs of a GLB/USDZ/STL/3MF-only task. The
  model already carries them. OBJ, glTF and FBX keep their maps.
- `bundled_animation`: the walking/running clips the rigging API attaches to
  every rig.
- `alternate_format`: the FBX copy of a rig or animation result that also came
  as GLB.
- `pre_remesh_variant`: `model_urls.pre_remeshed_glb`.
- `extra_thumbnail`: per-view and alpha thumbnails next to a primary one.

`--all-assets` saves all of them too, and needs a directory. `meta.json` keeps every URL, so
`meshy download --task-json meta.json --asset <key>` fetches a skipped file
later.

A file path picks the one file of that format: `-o car.glb` writes the model
GLB, `-o hero.fbx` on a rigging task writes the FBX rigged character, and
`-o leaf.jpeg` converts a single generated image. When no file or more than one
file matches — or the extension names another model format — the command asks
for a directory instead of renaming anything.

Running the same `-o` again for the same task is safe and costs no credits.
The sidecar records which files that task saved, so the rerun replaces them and
fetches anything missing. Any other file already at a target path is never
overwritten: the command refuses before downloading anything (exit 11). A
transfer that fails part-way (exit 7, 130) still writes the sidecar for what
landed, and `error.recovery.command` is the same `get … -o …` with absolute
paths, ready to run once the cause is gone. A create that would write into a
place holding another run's files is refused before the request is sent.

```bash
meshy-cli text-to-image create --ai-model nano-banana-2-1 --aspect-ratio 16:9 --prompt "a leaf" -o assets/leaf-wide.jpeg
meshy-cli text-to-image create --ai-model nano-banana-2-lite --prompt "a leaf" -o assets/leaf.jpeg
meshy-cli text-to-image create --ai-model gpt-image-2-5-sunburst --aspect-ratio 3:2 --prompt "a leaf" -o assets/leaf-wide.png
meshy-cli text-to-image create --ai-model nano-banana-2 --pose-mode t-pose --prompt "a knight" -o knight.png   # 3:4: nano-banana renders a pose at 3:4 (warning pose_aspect_ratio)
meshy-cli image-to-3d wait <id> -o out/robot/            # model.glb + thumbnail.png + meta.json
meshy-cli rigging create --input-task-id <id> -o hero.glb  # the rigged character only
meshy-cli rigging get <id> -o out/rig/ --all-assets        # + FBX copy and the walking/running clips
```

`meshy download` is the selective, scriptable counterpart:

```bash
meshy download --task-json ./task.json --list                                    # what is there?
meshy download --task-json ./task.json --model-format glb --output ./model.glb
meshy download --task-json ./rig.json --asset result.basic_animations.walking_glb_url --output ./walking.glb
meshy download --task-json ./task.json --kind thumbnail --output-dir ./previews/
meshy download --resource image-to-3d --task-id <id> --all --output-dir ./out/   # one GET, then the assets
meshy download --url https://assets.meshy.ai/... --output ./file.glb
```

Sources are `--task-json` (an API task, a `meta.json` sidecar, or a v1 envelope),
`--url`, or `--resource` + `--task-id`; selectors are `--asset <key>` (repeatable),
`--model-format`, `--kind`, `--all`. With several assets and no selector the
command lists the candidates and exits 2 instead of guessing. Selecting an OBJ
pulls its MTL and textures (`--geometry-only` to skip); once the set has landed
the MTL's `map_*` references are pointed at the names actually saved
(`texture_0.png` is saved as `texture_0_base_color.png`) so the model loads from
that directory. A reference is rewritten only when exactly one saved texture was
served under that name; anything else stays as written and is warned
(`material_reference_unresolved`), and an OBJ whose `mtllib` names a file other
than the saved MTL is reported, never rewritten. Every link is listed under
`result.downloads.material_links` (`status: complete | incomplete`). Files are
published exclusively (never overwritten without `--overwrite`), checked against
the content type and magic bytes, kept inside the output directory (or
`--workspace`), and listed with size and sha256 in `result.downloads.files`.
Asset hosts never receive the API credential; an expired signed URL is refreshed
once when the task came from the API and reported as unrefreshable when it came
from a file.

## Printing helpers

```bash
meshy inspect faces --model ./model.glb --max-faces 300000       # pass (0) | fail (12) | unknown (13)
meshy mesh prepare-print ./model.obj --height-mm 75                # writes ./model.print.obj
meshy mesh prepare-print ./model.obj --height-mm 80 --in-place
meshy slicer detect
meshy slicer open --slicer OrcaSlicer --file ./model.print.obj
```

`inspect faces` answers only whether a face count is within the limit you pass
(`--max-faces` is required). `--model` counts the triangles of a local
`.glb`/`.gltf` (every mesh instance in the scene, from the glTF JSON; compressed
files count too). The Meshy API does not report `face_count`, so the task
sources (`--task-json`, `--resource --task-id`) answer `unknown` unless a count
is present; a missing count is never 0. A failing verdict only *describes* a
remesh. `prepare-print` rotates a
Y-up OBJ to Z-up, scales it to the target height, centres it on XY and rests it
on Z=0, preserving faces, UVs, normals (rotated only) and material references;
it never overwrites without `--in-place`, and the MTL/texture copies it makes
beside the output are proven — on real paths, before any directory is created —
to lie inside the output directory (or `--workspace`), so a symlinked
`materials/` cannot redirect them. `slicer open` launches only a
registered slicer at its detected path with the file as a single argument — no
shell, no default-application fallback; `launch_requested` is not proof that
the import succeeded.

## Image and 3D-model inputs

Flags that take a media source (`--image-url`, `--image-urls`,
`--reference-image-urls`, `--texture-image-url`, `--image-style-url`,
`--multiview-image-urls`, `--model-url`) — and the same fields inside `--data` —
accept:

- **http(s) URLs** — preflighted with an unauthenticated HEAD so unreachable sources fail fast.
- **Local file paths** — absolute or relative to cwd. MIME-sniffed via magic
  bytes (with extension fallback), size-capped, and inlined as `data:` URIs on the wire.
- **`data:` URIs** — validated (base64, MIME kind, size) and passed through.

Missing files and 4xx/5xx preflights exit with code `2` and a flag-prefixed
message before any task is created. GLB-only fields (`uv-unwrap`, `rigging`
`--model-url`) reject other formats locally. Every other `--model-url`
(remesh, convert, resize, retexture, analyze/repair-printability) takes an
inline model — a local file or a `data:` URI — as glTF only, `.glb` or `.gltf`
(multi-color-print: `.glb`); the API refuses inline STL/OBJ/FBX, so host those
at an http(s) URL or pass `--input-task-id`. A `data:application/octet-stream`
URI is accepted when its bytes are a GLB.

## Global flags

| Flag | Purpose |
|------|---------|
| `--api-key <key>` | Override `MESHY_API_KEY` |
| `--api-key-file <path>` | Read `MESHY_API_KEY` from an explicit dotenv-style file (only that key) |
| `--base-url-v1 <url>` / `--base-url-v2 <url>` | Override endpoints (staging/proxy) |
| `--base-url-creative-lab <url>` | Override the Creative Lab base (default: `<v1 origin>/openapi/creative-lab`) |
| `--format json\|pretty\|ndjson` | Stdout rendering. Defaults to `pretty` when stdout is a terminal and `json` everywhere else — piped, redirected, or spawned as a subprocess, which is every agent, script and CI run. `--json` is shorthand for `--format json` |
| `-o, --output <path>` | Task verbs and `make`: save the primary files of a SUCCEEDED task into a directory (+ `meta.json`), or the one file of a format into a file path (`car.glb`); stdout keeps the envelope and adds `result.downloads`. `mesh prepare-print`: the output file |
| `--all-assets` | With `-o <dir>`: also save texture maps, the rig's bundled clips, FBX copies and the pre-remesh model (listed in `result.downloads.skipped` otherwise) |
| `--workspace <dir>` | Confine every written file to this directory: `download`, `-o` on task verbs and `make` (report-only tasks included), `--save-json`, `mesh prepare-print` outputs and their copied materials — checked on real paths before anything, even a directory, is created; for a create, before the request is sent |
| `--no-update-check` | Skip the background npm version check in this process |
| `NO_COLOR` / `FORCE_COLOR` (env) | Colour is on only when the stream is a terminal. `NO_COLOR` turns it off, `FORCE_COLOR` forces it on (`FORCE_COLOR=0` off), `TERM=dumb` disables it. `json` and `ndjson` are never coloured, and neither is anything written to a file |
| `-v, --verbose` | Debug logging to stderr |
| `--log-level <level>` | `debug \| info \| warn \| error \| silent` |

## Environment variables

| Variable | Default |
|---|---|
| `MESHY_API_KEY` | — (required unless a profile is stored or `--api-key-file` is given) |
| `MESHY_REGION` | the stored profile's region, else `global` — `cn` calls the China site (`api.meshy.cn`) |
| `MESHY_BASE_URL_V1` | `https://api.meshy.ai/openapi/v1` (`https://api.meshy.cn/openapi/v1` for `cn`) |
| `MESHY_BASE_URL_V2` | `https://api.meshy.ai/openapi/v2` (`https://api.meshy.cn/openapi/v2` for `cn`) |
| `MESHY_BASE_URL_CREATIVE_LAB` | derived from the v1 origin (`/openapi/creative-lab`) |
| `MESHY_OAUTH_AUTHORIZE_URL` | `https://www.meshy.ai/oauth/authorize` (`https://meshy.cn/oauth/authorize` for `cn`) — override for staging/testing |
| `MESHY_CLI_NO_BROWSER` | unset — set to `1` to suppress browser open (URL still printed to stderr) |
| `MESHY_CONFIG_DIR` | `~/.config/meshy` (credentials, operation journal, update cache) |
| `MESHY_KEYRING` | unset — the OS key store; `file` keeps the credentials key in a `0600` file instead |
| `DSH_MESHY_CREDENTIAL`, `DSH_MESHY_REGION`, `DSH_MESHY_SUBJECT`, `DSH_MESHY_STATE_DIR` | set by the DeepSeek Harness plugin for its sandboxed shell calls (see Credentials) |
| `MESHY_CONNECT_TIMEOUT_MS` | `10000` (read for compatibility; fetch has no separate connect timeout) |
| `MESHY_READ_TIMEOUT_MS` | `120000` — covers headers *and* body |
| `MESHY_POLL_INTERVAL_MS` | `3000` |
| `MESHY_LOG_LEVEL` | `warn` |
| `MESHY_CLI_CLIENT` | unset — a tool that runs meshy-cli for its users names itself here (for example `meshy-dcc/0.2.2 (blender)`); appended to the User-Agent of every request. Inside DeepSeek Harness (`DSH_SHELL=1`) it defaults to `dsh` |
| `MESHY_CLI_AGENT` | unset — the AI agent running meshy-cli is detected from the variables it sets on its commands (Cursor, Claude Code, Codex, Copilot, Gemini CLI, Kiro CLI, OpenCode, Hermes, DeepSeek Harness, Cline, Roo Code, or any agent that sets `AI_AGENT`) and named in the User-Agent of API requests to Meshy (`meshy.ai`, `meshy.cn`) as `; agent <id>[/<surface>]` inside the parentheses; requests anywhere else, sign-in, input URL checks and asset downloads leave it out. Set a name (`grok-bot`, `claude-code/desktop`: lowercase letters, digits, `.`, `-`) to name it yourself, or `none` to leave it out. `meshy doctor` shows what was detected and from which variable |
| `HTTPS_PROXY`, `HTTP_PROXY`, `NO_PROXY` | unset — when `HTTPS_PROXY` or `HTTP_PROXY` is set (lowercase spellings too, lowercase first), every request goes through that proxy: API calls, sign-in, downloads, input URL checks and the update check. `HTTPS_PROXY` covers `https:` URLs (through a CONNECT tunnel) and falls back to `HTTP_PROXY`; `http:` URLs go to an `http://` proxy as plain forwarded requests, as with curl (an `https://` proxy tunnels them too). `NO_PROXY` lists hosts that go direct (comma-separated; `*` for all), and this machine (`localhost`, `127.0.0.0/8`, `::1`) always does, so a local API's credential never crosses the proxy. A value that is not a usable `http://` or `https://` proxy URL stops every request with an error naming the variable (never its value), rather than going direct. A request the proxy refuses (a CONNECT not answered 200, a 407), or whose `https://` proxy fails its certificate check, was never sent. Needed inside sandboxes that allow the network only through a proxy, such as Cursor's |
| `MESHY_CLI_NO_UPDATE_NOTIFIER` | unset — any non-empty value disables update checks; CI envs (`CI`, `GITHUB_ACTIONS`, `BUILD_NUMBER`, `RUN_ID`) auto-skip |
| `MESHY_CLI_NO_V1_NOTICE` | unset — any non-empty value turns off the API v1 deprecation notice (see below). Neither `--no-update-check` nor the CI variables turn it off |

## API v1 deprecation notice

Meshy API v1 is deprecated: on 2027-03-15, the v1 endpoints that have a v2 version stop working, and most meshy-cli 0.8 commands use them. Every command meshy-cli runs, except the local ones (`resources`, `operations`, `inspect`, `mesh`, `slicer`, `doctor`, `download`, `view`), `--help` and `--version`, ends with two lines on stderr, after the result and after a failed command's error. A command line rejected before it reaches a command (an unknown option before the command name, or a bad `--format` value anywhere) prints nothing, like a bare `meshy`:

```text
notice: Meshy API v1 is deprecated: on 2027-03-15, the v1 endpoints that have a v2 version stop working, and most meshy-cli 0.8 commands use them.
notice: Upgrade to meshy-cli 1.0 (npm i -g meshy-cli@latest; commands and flags change in 1.0). If your agent runs meshy-cli through the Meshy 3D Agent skills, update the skills instead.
```

- **It shows on every run of those commands, in every format** (`pretty`, `json`, `ndjson`), at a terminal, in a script, in CI or under an agent. `--no-update-check` and the CI variables do not hide it: those are the runs that break first when v1 stops answering.
- **stdout and the envelope do not change** — a script that reads stdout gets exactly the bytes it got before.
- **`MESHY_CLI_NO_V1_NOTICE=1`** turns it off, for a script that cannot tolerate extra lines on stderr.

## Update notifications

meshy-cli checks the npm registry for a newer version at most once per 24 hours. The result is cached at `<MESHY_CONFIG_DIR>/update-state.json`. The refresh runs in a detached background process so it can never slow down or fail a command, and it never runs for local commands (`resources`, `operations`, `inspect`, `mesh`, `slicer`, `doctor`, `download`), for `make --dry-run`, `--help`, `--version`, or with `--no-update-check`.

When a newer version is available:

- **The envelope is never decorated** — the six keys are the contract; humans get the hint on stderr.
- **Humans on an interactive terminal** get a single line on stderr after the command output.
- **stdout is never polluted** — the notice never appears on stdout.
