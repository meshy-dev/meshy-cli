import test from "node:test";
import assert from "node:assert/strict";
import { jsonReply, parseSingleJson, runCli, startMockApi } from "./helpers/cli.js";

test("resize validates the merged source and sizing mode before making a request", async () => {
  const api = await startMockApi((_req, res) => jsonReply(res, 200, { result: "task-resized" }));
  try {
    const cases: Array<[string, string[], RegExp]> = [
      ["missing source in JSON", ["--data", '{"resize_height":1}'], /provide --input-task-id or --model-url/],
      ["missing mode in JSON", ["--data", '{"input_task_id":"source"}'], /exactly one sizing mode/],
      ["mixed modes", ["--data", '{"input_task_id":"source","resize_height":1}', "--resize-longest-side", "2"], /exactly one sizing mode/],
      ["zero height", ["--input-task-id", "source", "--resize-height", "0"], /resize_height.*greater than 0/],
      ["negative longest side", ["--data", '{"input_task_id":"source","resize_longest_side":-1}'], /resize_longest_side.*greater than 0/],
      ["string dimension", ["--data", '{"input_task_id":"source","resize_height":"1"}'], /resize_height.*greater than 0/],
      ["nonfinite JSON dimension", ["--data", '{"input_task_id":"source","resize_height":1e999}'], /resize_height.*greater than 0/],
      ["false cannot select autosizing", ["--data", '{"input_task_id":"source","auto_size":false}'], /auto_size.*true/],
      ["explicit false is still a second field", ["--input-task-id", "source", "--resize-height", "1", "--auto-size", "false"], /exactly one sizing mode/],
    ];
    for (const [label, args, expected] of cases) {
      const r = await runCli(["resize", "create", "--async", ...args], { env: api.env() });
      assert.equal(r.code, 2, `${label}: ${r.stdout}${r.stderr}`);
      const out = parseSingleJson(r.stdout) as { error: { code: string; message: string } };
      assert.equal(out.error.code, "usage", label);
      assert.match(out.error.message, expected, label);
    }
    assert.equal(api.requests.length, 0);
  } finally {
    await api.close();
  }
});

test("resize accepts each sizing mode and preserves same-field flag precedence", async () => {
  const api = await startMockApi((_req, res) => jsonReply(res, 200, { result: "task-resized" }));
  try {
    const cases: Array<[string[], Record<string, unknown>]> = [
      [["--data", '{"input_task_id":"source","resize_height":1}', "--resize-height", "1.5"], { input_task_id: "source", resize_height: 1.5 }],
      [["--input-task-id", "source", "--resize-longest-side", "2"], { input_task_id: "source", resize_longest_side: 2 }],
      [["--data", '{"input_task_id":"source","auto_size":true}', "--origin-at", "center"], { input_task_id: "source", auto_size: true, origin_at: "center" }],
    ];
    for (const [args, expected] of cases) {
      const r = await runCli(["resize", "create", "--async", ...args], { env: api.env() });
      assert.equal(r.code, 0, r.stdout + r.stderr);
      assert.deepEqual(api.requests.at(-1)?.json, expected);
    }
    assert.equal(api.requests.length, cases.length);
    assert.ok(api.requests.every((request) => request.method === "POST" && request.path === "/openapi/v1/resize"));
  } finally {
    await api.close();
  }
});
