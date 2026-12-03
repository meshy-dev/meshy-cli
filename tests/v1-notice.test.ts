/**
 * API v1 deprecation notice (D-098): two `notice:` lines at the end of stderr for
 * every top-level command Commander dispatches to outside LOCAL_COMMANDS,
 * success or failure, whoever runs it. stdout keeps exactly the envelope it
 * had before; LOCAL_COMMANDS, help and --version print no notice;
 * MESHY_CLI_NO_V1_NOTICE turns it off.
 */

import test from "node:test";
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { cpSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { printV1Notice, shouldShowV1Notice, v1NoticeLines } from "../src/internal/v1-notice.js";
import { LOCAL_COMMANDS } from "../src/root.js";
import { DIST_ENTRY, isolatedEnv, jsonReply, parseSingleJson, runCli, startMockApi, tmpDir, V1_NOTICE } from "./helpers/cli.js";

const LINE_1 = "Meshy API v1 is deprecated: on 2027-03-15, the v1 endpoints that have a v2 version stop working, and most meshy-cli 0.8 commands use them.";
const lineTwo = (pkg: string): string =>
  `Upgrade to meshy-cli 1.0 (npm i -g ${pkg}@latest; commands and flags change in 1.0). ` +
  "If your agent runs meshy-cli through the Meshy 3D Agent skills, update the skills instead.";

test("the notice: the date, then the upgrade command for the package this build came from", () => {
  assert.deepEqual(v1NoticeLines("meshy-cli"), [LINE_1, lineTwo("meshy-cli")]);
  assert.deepEqual(v1NoticeLines("@meshy-ai/cli"), [LINE_1, lineTwo("@meshy-ai/cli")]);
});

test("shouldShowV1Notice: a dispatched command outside LOCAL_COMMANDS; not LOCAL_COMMANDS, help, no command, or the opt-out", () => {
  for (const c of ["balance", "text-to-3d", "image-to-3d", "make", "auth", "api", "creative-lab"]) {
    assert.equal(shouldShowV1Notice(c, LOCAL_COMMANDS, {}), true, c);
  }
  for (const c of ["resources", "operations", "inspect", "mesh", "slicer", "doctor", "download", "view", "__refresh-update-cache"]) {
    assert.equal(shouldShowV1Notice(c, LOCAL_COMMANDS, {}), false, c);
  }
  assert.equal(shouldShowV1Notice("help", LOCAL_COMMANDS, {}), false);
  assert.equal(shouldShowV1Notice(undefined, LOCAL_COMMANDS, {}), false);
  for (const v of ["1", "true", "0"]) assert.equal(shouldShowV1Notice("balance", LOCAL_COMMANDS, { MESHY_CLI_NO_V1_NOTICE: v }), false, v);
  assert.equal(shouldShowV1Notice("balance", LOCAL_COMMANDS, { MESHY_CLI_NO_V1_NOTICE: "" }), true, "an empty value is unset");
  assert.equal(
    shouldShowV1Notice("balance", LOCAL_COMMANDS, { MESHY_CLI_NO_UPDATE_NOTIFIER: "1", CI: "1", GITHUB_ACTIONS: "true" }),
    true,
    "the update notifier's opt-out and CI do not hide it",
  );
});

test("printV1Notice writes plain lines to a stream that is not a terminal, even with FORCE_COLOR; a terminal gets a yellow prefix", async (t) => {
  const saved = process.env["FORCE_COLOR"];
  t.after(() => (saved === undefined ? delete process.env["FORCE_COLOR"] : (process.env["FORCE_COLOR"] = saved)));
  process.env["FORCE_COLOR"] = "1";
  let written = "";
  await printV1Notice({ isTTY: false, write: (s: string, cb: () => void) => ((written += s), cb()) });
  assert.equal(written, `notice: ${LINE_1}\nnotice: ${lineTwo("meshy-cli")}\n`);
  let tty = "";
  await printV1Notice({ isTTY: true, write: (s: string, cb: () => void) => ((tty += s), cb()) });
  assert.ok(tty.startsWith("\x1b[33mnotice:\x1b[0m "), JSON.stringify(tty));
});

test("an API command ends stderr with the notice in CI with --no-update-check; stdout is the same envelope as with the opt-out", async () => {
  const api = await startMockApi((req, res) => {
    if (req.path === "/openapi/v1/balance") return jsonReply(res, 200, { balance: 42 });
    return jsonReply(res, 404, { message: "nope" });
  });
  try {
    // --format json before the command name: the notice finds the command after a global flag's value.
    const args = ["--format", "json", "balance", "--no-update-check"];
    const on = await runCli(args, { env: api.env({ CI: "1", MESHY_CLI_NO_UPDATE_NOTIFIER: "1" }) });
    assert.equal(on.code, 0, on.stderr);
    assert.equal((parseSingleJson(on.stdout) as { ok: boolean }).ok, true);
    assert.ok(on.stderr.endsWith(V1_NOTICE), on.stderr);
    assert.ok(!on.stdout.includes("notice:"), "the notice never reaches stdout");

    const off = await runCli(args, { env: api.env({ CI: "1", MESHY_CLI_NO_V1_NOTICE: "true" }) });
    assert.equal(off.code, 0, off.stderr);
    assert.equal(off.stdout, on.stdout, "stdout is byte-for-byte the same with and without the notice");
    assert.ok(!off.stderr.includes("notice:"), off.stderr);
  } finally {
    await api.close();
  }
});

test("a failed API command still ends with the notice, after the error, and keeps its error envelope and exit code", async () => {
  const r = await runCli(["balance", "--format", "json"], { env: isolatedEnv() });
  assert.notEqual(r.code, 0);
  const payload = parseSingleJson(r.stdout) as { ok: boolean; error: { code: string } };
  assert.equal(payload.ok, false);
  assert.match(r.stderr, /^error: /);
  assert.ok(r.stderr.endsWith(V1_NOTICE), r.stderr);
  assert.equal(r.stderr.indexOf("notice:"), r.stderr.length - V1_NOTICE.length, "the notice appears once, last");
});

test("the command Commander runs decides, not a global option's value that names a command", async () => {
  const api = await startMockApi((req, res) => {
    if (req.path === "/openapi/v1/balance") return jsonReply(res, 200, { balance: 42 });
    return jsonReply(res, 404, { message: "nope" });
  });
  try {
    const api1 = await runCli(["--workspace", "resources", "balance", "--format", "json"], { env: api.env() });
    assert.equal(api1.code, 0, api1.stderr);
    assert.ok(api1.stderr.endsWith(V1_NOTICE), `balance in a workspace named resources: ${api1.stderr}`);
    const local = await runCli(["--workspace", "balance", "resources", "--format", "json"], { env: api.env() });
    assert.equal(local.code, 0, local.stderr);
    assert.ok(!local.stderr.includes("notice:"), `resources in a workspace named balance: ${local.stderr}`);
    const usage = await runCli(["balance", "--bogus"], { env: api.env() });
    assert.equal(usage.code, 2, usage.stderr);
    assert.ok(usage.stderr.endsWith(V1_NOTICE), `an unknown option on an API command: ${usage.stderr}`);
    for (const args of [["--bogus", "balance"], ["--format", "yaml", "balance"], ["balance", "--format", "yaml"]]) {
      const rejected = await runCli(args, { env: api.env() });
      assert.equal(rejected.code, 2, `${args.join(" ")}: ${rejected.stderr}`);
      assert.ok(!rejected.stderr.includes("notice:"), `a command line the root rejects before dispatch, ${args.join(" ")}: ${rejected.stderr}`);
    }
    const helpTarget = await runCli(["auth", "help", "logn"], { env: api.env() });
    assert.equal(helpTarget.code, 1, helpTarget.stderr);
    assert.match(helpTarget.stderr, /^Usage: \S+ auth /, "the usage Commander prints stays");
    assert.ok(helpTarget.stderr.endsWith(V1_NOTICE), `a help target auth does not have: ${helpTarget.stderr}`);
    const incomplete = await runCli(["auth"], { env: api.env() });
    assert.equal(incomplete.code, 1, incomplete.stderr);
    assert.match(incomplete.stderr, /^Usage: \S+ auth /, "the usage Commander prints stays");
    assert.ok(incomplete.stderr.endsWith(V1_NOTICE), `an API command missing its subcommand: ${incomplete.stderr}`);
  } finally {
    await api.close();
  }
});

test("a stderr nobody reads any more does not change the exit code of a command that succeeded", async () => {
  const api = await startMockApi((req, res) => {
    if (req.path === "/openapi/v1/balance") return jsonReply(res, 200, { balance: 42 });
    return jsonReply(res, 404, { message: "nope" });
  });
  try {
    const r = await runCli(["balance", "--format", "json"], { env: api.env(), onSpawn: (child) => child.stderr?.destroy() });
    assert.equal(r.code, 0);
    assert.equal((parseSingleJson(r.stdout) as { ok: boolean }).ok, true);
  } finally {
    await api.close();
  }
});

test("installed as @meshy-ai/cli, the notice's upgrade command names @meshy-ai/cli", (t) => {
  // The release publishes the same tree under the scoped name (`npm pkg set name`); copy the build the same way.
  const repo = dirname(dirname(DIST_ENTRY));
  const root = tmpDir("meshy-scoped-");
  // rmSync removes the node_modules link itself, not the repo's node_modules behind it.
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const pkg = JSON.parse(readFileSync(join(repo, "package.json"), "utf8")) as { name: string };
  writeFileSync(join(root, "package.json"), JSON.stringify({ ...pkg, name: "@meshy-ai/cli" }));
  cpSync(join(repo, "dist"), join(root, "dist"), { recursive: true });
  symlinkSync(join(repo, "node_modules"), join(root, "node_modules"), "junction");
  const r = spawnSync(process.execPath, [join(root, "dist", "index.js"), "balance", "--format", "json"], {
    env: isolatedEnv() as NodeJS.ProcessEnv,
    cwd: root,
    encoding: "utf8",
  });
  assert.notEqual(r.status, 0);
  assert.ok(r.stderr.endsWith(`notice: ${LINE_1}\nnotice: ${lineTwo("@meshy-ai/cli")}\n`), r.stderr);
});

test("local commands, --version, help and a bare meshy print no notice", async () => {
  for (const args of [["--format", "json", "resources"], ["--version"], ["balance", "--help"], ["auth", "--help"], ["help", "auth"], ["help"], []]) {
    const r = await runCli(args);
    assert.ok(!r.stderr.includes("notice:") && !r.stdout.includes("notice:"), `${args.join(" ")}: ${r.stderr}`);
  }
});
