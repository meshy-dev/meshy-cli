#!/usr/bin/env bash
# Checks an installed meshy-cli the way a new user would first run it, with no
# login and without spending credits: the version, doctor, schema, catalog
# status, and creates with --dry-run, which send nothing. It runs the `meshy`
# and `meshy-cli` on PATH, each check in a new configuration directory.
#
#   scripts/check-install.sh <version> [--remote-catalog]
#
# The commands built from the API reference (schema, the dry runs and
# balance get) run through embedded(), with the built-in reference
# (MESHY_CATALOG=embedded), which also keeps them from refreshing it from the
# docs site in the background. --version, doctor and catalog status run in
# the default mode. --remote-catalog also fetches the reference from the docs
# site (`meshy catalog refresh`) and checks that the commands are then built
# from it. That needs the network, so go.yml leaves it out.
#
# go.yml runs this after installing the commit's own npm packages from a
# local registry; install-check.yml runs it after installing a published
# version from npmjs.org.
set -euo pipefail

want="${1:?usage: check-install.sh <version> [--remote-catalog]}"
remote=false
if [ "${2:-}" = --remote-catalog ]; then remote=true; fi
export WANT="$want"

base="${RUNNER_TEMP:-$(mktemp -d)}/meshy-check"
rm -rf "$base"
mkdir -p "$base"
cd "$base"

# Nothing from the runner's environment may pick a credential, a site or a spec.
unset MESHY_API_KEY MESHY_BASE_URL_V2 MESHY_REGION MESHY_CATALOG MESHY_SPEC_URL MESHY_CREDENTIALS_PATH

n=0
fresh() {
  n=$((n + 1))
  MESHY_CONFIG_DIR="$base/config-$n"
  mkdir -p "$MESHY_CONFIG_DIR"
  export MESHY_CONFIG_DIR
}

# check <what> <exit code> <expression> <command…> runs the command and
# fails unless it exits with that code and the JavaScript expression, over
# the JSON envelope `e` it printed, is true.
check() {
  local what="$1" want_code="$2" expr="$3"
  shift 3
  local out code=0
  out="$("$@" 2> "$base/stderr.txt")" || code=$?
  if [ "$code" != "$want_code" ]; then
    echo "::error::$what: '$*' exited $code, want $want_code"
    printf '%s\n' "$out"
    cat "$base/stderr.txt"
    exit 1
  fi
  if ! printf '%s' "$out" | node -e '
    const [what, expr] = process.argv.slice(1);
    const text = require("fs").readFileSync(0, "utf8");
    const path = require("path");
    let e, ok = false;
    try { e = JSON.parse(text); } catch {
      console.error(`::error::${what}: not JSON: ${text.slice(0, 500)}`);
      process.exit(1);
    }
    try { ok = new Function("e", "path", "return (" + expr + ");")(e, path); } catch {}
    if (!ok) {
      console.error(`::error::${what}: expected ${expr}; got ${JSON.stringify(e).slice(0, 2000)}`);
      process.exit(1);
    }
    console.log(`ok: ${what}`);
  ' "$what" "$expr"; then
    echo "command: $*"
    echo "stderr:"
    cat "$base/stderr.txt"
    exit 1
  fi
}

# Runs a command with the built-in API reference.
embedded() {
  env MESHY_CATALOG=embedded "$@"
}

for command in meshy meshy-cli; do
  code=0
  got="$("$command" --version 2> "$base/stderr.txt")" || code=$?
  if [ "$code" != 0 ] || [ "$got" != "$want" ]; then
    echo "::error::'$command --version' exited $code and printed '$got', want exit 0 and '$want'"
    cat "$base/stderr.txt"
    exit 1
  fi
done
echo "ok: meshy and meshy-cli report $want"

fresh
check "doctor" 0 \
  'e.ok === true && e.result.cli.version === process.env.WANT
   && !e.result.checks.some(c => c.status === "fail")
   && e.result.checks.find(c => c.id === "credential").status === "warn"' \
  meshy doctor --format json

fresh
check "schema lists the API commands" 0 \
  'e.ok === true && ["balance.get", "tasks.get", "tasks.list", "text-to-3d.create", "image-to-3d.create"]
     .every(c => e.result.commands.some(x => x.command === c))
   && e.meta.catalog.source === "embedded"' \
  embedded meshy schema --format json
check "schema image-to-3d create" 0 \
  'e.ok === true && e.result.command === "image-to-3d.create" && e.result.method === "POST"
   && e.result.flags.length > 0 && e.meta.catalog.source === "embedded"' \
  embedded meshy schema image-to-3d create --format json

# A new configuration directory has fetched nothing yet: the built-in
# reference is in use.
fresh
check "catalog status in a new configuration directory" 0 \
  'e.ok === true && e.result.source === "embedded" && e.result.reason === "not_fetched"
   && e.result.url === "https://docs.meshy.ai/api/v2/openapi.json"
   && e.result.spec.version === e.result.builtin.version' \
  meshy catalog status --format json
check "catalog status for the China site" 0 \
  'e.ok === true && e.result.url === "https://docs.meshy.cn/api/v2/openapi.json"' \
  env MESHY_REGION=cn meshy catalog status --format json

if [ "$remote" = true ]; then
  fresh
  # The catalog is remote even when one command could not be built from the
  # fetched reference and kept its built-in definition (a builtin_kept note),
  # so the create checked below must not be one of those.
  check "catalog refresh from the docs site" 0 \
    'e.ok === true && e.result.in_use === "remote" && e.result.extensions === true
     && !(e.result.notes || []).some(n => n.kind === "builtin_kept" && n.command === "text-to-3d.create")' \
    meshy catalog refresh --format json
  check "catalog status after the refresh" 0 \
    'e.ok === true && e.result.source === "remote"
     && path.resolve(e.result.cache_file).startsWith(path.resolve(process.env.MESHY_CONFIG_DIR) + path.sep)' \
    meshy catalog status --format json
  check "a create built from the fetched reference" 0 \
    'e.ok === true && e.meta.catalog.source === "remote"
     && e.meta.catalog.url === "https://docs.meshy.ai/api/v2/openapi.json"' \
    meshy text-to-3d create --prompt "a small cube" --dry-run --format json
fi

# Dry runs print the request and send nothing: with a key and an API base
# where nothing listens, they still succeed, and the key is not printed.
fresh
check "text-to-3d create --dry-run" 0 \
  'e.ok === true && e.result.dry_run === true && e.result.request.method === "POST"
   && e.result.request.url === "https://api.meshy.ai/openapi/v2/text-to-3d"
   && e.result.request.body.prompt === "a small cube" && e.meta.catalog.source === "embedded"' \
  embedded meshy text-to-3d create --prompt "a small cube" --dry-run --format json
check "a dry run with a key sends nothing and does not print the key" 0 \
  'e.ok === true && e.result.request.url === "http://127.0.0.1:9/openapi/v2/text-to-3d"
   && !JSON.stringify(e).includes("msy_check_install_key")' \
  embedded env MESHY_API_KEY=msy_check_install_key MESHY_BASE_URL_V2=http://127.0.0.1:9/openapi/v2 \
  meshy text-to-3d create --prompt "a small cube" --dry-run --format json

# A local image goes inline as a data URI; the dry run names the file
# instead of printing its bytes.
node -e 'require("fs").writeFileSync(process.argv[1], Buffer.from(process.argv[2], "base64"))' "$base/cube.png" \
  iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/iZk9HQAAAABJRU5ErkJggg==
check "image-to-3d create --dry-run with a local image" 0 \
  'e.ok === true && /^data:image\/png;base64,/.test(e.result.request.body.image_url)' \
  embedded meshy image-to-3d create --image-url "$base/cube.png" --dry-run --format json

check "make --dry-run" 0 \
  'e.ok === true && e.result.dry_run === true && e.result.route === "text"
   && e.result.request.url === "https://api.meshy.ai/openapi/v2/text-to-3d"' \
  embedded meshy make "a small cube" --dry-run --format json

# An API command with no credential is refused before any request.
fresh
check "balance get with no credential" 3 \
  'e.ok === false && e.error.code === "auth"' \
  embedded meshy balance get --format json

echo "all checks passed for meshy-cli $want"
