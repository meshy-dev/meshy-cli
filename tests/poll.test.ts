/**
 * Tests for pollUntilTerminal — the main polling loop behind `wait` + sync
 * `create`. We substitute a fake TaskEndpoint so tests stay offline.
 */

import test from "node:test";
import assert from "node:assert/strict";
import type { TaskEndpoint } from "../src/client/endpoints/base.js";
import { pollUntilTerminal } from "../src/internal/poll.js";
import { TransportError } from "../src/client/transport.js";
import type { Task } from "../src/client/types.js";

function fakeEndpoint(statuses: string[]): TaskEndpoint {
  let i = 0;
  const retrieve = async (id: string): Promise<Task> => {
    const status = statuses[Math.min(i, statuses.length - 1)] ?? "PENDING";
    i += 1;
    return { id, status, type: "", progress: 0, preceding_tasks: 0, created_at: 0, started_at: 0, finished_at: 0, expires_at: 0 } as unknown as Task;
  };
  return {
    retrieve,
    async retrieveDetailed(id: string): Promise<{ task: Task; raw: unknown }> {
      const task = await retrieve(id);
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
}

test("pollUntilTerminal — returns immediately when already SUCCEEDED", async () => {
  const ep = fakeEndpoint(["SUCCEEDED"]);
  const { task, timedOut } = await pollUntilTerminal(ep, "abc", {
    timeoutSeconds: 5,
    intervalMs: 250,
  });
  assert.equal(task?.status, "SUCCEEDED");
  assert.equal(timedOut, false);
});

test("pollUntilTerminal — iterates through PENDING → IN_PROGRESS → SUCCEEDED", async () => {
  const seen: string[] = [];
  const ep = fakeEndpoint(["PENDING", "IN_PROGRESS", "SUCCEEDED"]);
  const { task } = await pollUntilTerminal(ep, "abc", {
    timeoutSeconds: 5,
    intervalMs: 10,
    onTick: (t) => seen.push(t.status),
  });
  assert.equal(task?.status, "SUCCEEDED");
  assert.deepEqual(seen, ["PENDING", "IN_PROGRESS", "SUCCEEDED"]);
});

test("pollUntilTerminal — treats FAILED and CANCELED as terminal", async () => {
  const a = await pollUntilTerminal(fakeEndpoint(["FAILED"]), "x", {
    timeoutSeconds: 5,
    intervalMs: 10,
  });
  assert.equal(a.task?.status, "FAILED");
  assert.equal(a.timedOut, false);

  const b = await pollUntilTerminal(fakeEndpoint(["CANCELED"]), "x", {
    timeoutSeconds: 5,
    intervalMs: 10,
  });
  assert.equal(b.task?.status, "CANCELED");
  assert.equal(b.timedOut, false);
});

test("pollUntilTerminal — times out when a task never terminates", async () => {
  const ep = fakeEndpoint(["PENDING"]); // stays PENDING forever
  const started = Date.now();
  const { task, timedOut } = await pollUntilTerminal(ep, "abc", {
    timeoutSeconds: 0.3,
    intervalMs: 50,
  });
  const elapsed = Date.now() - started;
  assert.equal(timedOut, true);
  assert.equal(task?.status, "PENDING");
  assert.ok(elapsed >= 200, `elapsed=${elapsed}ms should be at least 200`);
  assert.ok(elapsed < 2000, `elapsed=${elapsed}ms should not blow past the deadline`);
});

/** Deterministic clock: `now` reads a counter, `sleep` advances it by the requested ms (optionally skewed). */
function fakeClock(skew: (requested: number) => number = (ms) => ms) {
  let t = 0;
  return {
    now: () => t,
    sleep: async (ms: number) => {
      t += skew(ms);
    },
    advance: (ms: number) => {
      t += ms;
    },
  };
}

function inProgress(id: string): Task {
  return { id, status: "IN_PROGRESS", type: "", progress: 0, preceding_tasks: 0, created_at: 0, started_at: 0, finished_at: 0, expires_at: 0 } as unknown as Task;
}

test("pollUntilTerminal — deterministic: the budget runs out during the sleep, no GET starts after the deadline", async () => {
  const clock = fakeClock();
  const starts: number[] = [];
  const ep = {
    async retrieveDetailed(id: string, extras?: { timeoutMs?: number }): Promise<{ task: Task; raw: unknown }> {
      starts.push(clock.now());
      assert.ok((extras?.timeoutMs ?? Infinity) <= 250 - clock.now() || clock.now() === 0, "each GET is capped by the remaining budget");
      const task = inProgress(id);
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
  const res = await pollUntilTerminal(ep, "abc", { timeoutSeconds: 0.25, intervalMs: 300, now: clock.now, sleep: clock.sleep });
  assert.equal(res.timedOut, true);
  assert.equal(res.task?.status, "IN_PROGRESS");
  assert.deepEqual(starts, [0], "one GET at t=0; the sleep consumed the whole budget (min(interval 300, remaining 250)) and no GET followed");
  assert.equal(res.polls, 1);
});

test("pollUntilTerminal — deterministic: a timer that wakes early may poll again, but never after the deadline", async () => {
  // The sleep wakes half a millisecond early (as real timers may); the second
  // GET starts inside the budget, is capped to the 1 ms left, and nothing starts
  // after 250 — the next sleep carries the clock to the deadline and the loop stops.
  const clock = fakeClock((ms) => ms - 0.5);
  const starts: number[] = [];
  const caps: Array<number | undefined> = [];
  const ep = {
    async retrieveDetailed(id: string, extras?: { timeoutMs?: number }): Promise<{ task: Task; raw: unknown }> {
      starts.push(clock.now());
      caps.push(extras?.timeoutMs);
      const task = inProgress(id);
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
  const res = await pollUntilTerminal(ep, "abc", { timeoutSeconds: 0.25, intervalMs: 300, requestTimeoutMs: 5000, now: clock.now, sleep: clock.sleep });
  assert.equal(res.timedOut, true);
  assert.ok(starts.every((t) => t < 250), `every GET started before the deadline: ${JSON.stringify(starts)}`);
  assert.deepEqual(starts, [0, 249.5]);
  assert.deepEqual(caps, [250, 1], "the request cap is the remaining budget, rounded up to a whole millisecond");
  // The second sleep starts at 249.5 with 0.5 ms left → the loop finds the budget spent and stops.
  assert.equal(res.polls, 2);
});

test("pollUntilTerminal — deterministic: a timer that wakes late never polls again; a deadline-bound request timeout is the timeout", async () => {
  const late = fakeClock((ms) => ms + 20);
  const starts: number[] = [];
  const ep = {
    async retrieveDetailed(id: string): Promise<{ task: Task; raw: unknown }> {
      starts.push(late.now());
      const task = inProgress(id);
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
  const res = await pollUntilTerminal(ep, "abc", { timeoutSeconds: 0.25, intervalMs: 300, now: late.now, sleep: late.sleep });
  assert.equal(res.timedOut, true);
  assert.deepEqual(starts, [0]);

  // The very first GET takes longer than the whole budget: the transport
  // aborts it (phase timeout) and the poll reports a timeout with no task.
  const slow = fakeClock();
  const slowEp = {
    async retrieveDetailed(_id: string, extras?: { timeoutMs?: number }): Promise<{ task: Task; raw: unknown }> {
      slow.advance(extras?.timeoutMs ?? 0);
      throw new TransportError({ message: "request timed out", phase: "timeout", path: "/x" });
    },
  } as unknown as TaskEndpoint;
  const out = await pollUntilTerminal(slowEp, "abc", { timeoutSeconds: 0.25, intervalMs: 300, now: slow.now, sleep: slow.sleep });
  assert.equal(out.timedOut, true);
  assert.equal(out.task, null);
  assert.equal(out.polls, 0);
  // A read-timeout-bound failure (budget still left) says nothing about the
  // task: it is retried at the next tick (docs: task-lifecycle), and only the
  // deadline ends the wait — with the failure kept.
  const readCap = fakeClock();
  const readEp = {
    async retrieveDetailed(_id: string, extras?: { timeoutMs?: number }): Promise<{ task: Task; raw: unknown }> {
      readCap.advance(extras?.timeoutMs ?? 0);
      throw new TransportError({ message: "request timed out", phase: "timeout", path: "/x" });
    },
  } as unknown as TaskEndpoint;
  const retried = await pollUntilTerminal(readEp, "abc", { timeoutSeconds: 10, intervalMs: 300, requestTimeoutMs: 50, now: readCap.now, sleep: readCap.sleep });
  assert.equal(retried.timedOut, true);
  assert.equal(retried.task, null);
  assert.ok(retried.failedPolls > 1);
  assert.ok(retried.lastError instanceof TransportError);
  // A non-transient failure (a refused redirect, a 404) still ends it at once.
  const redirectEp = {
    async retrieveDetailed(): Promise<{ task: Task; raw: unknown }> {
      throw new TransportError({ message: "refusing redirect", phase: "response", path: "/x" });
    },
  } as unknown as TaskEndpoint;
  await assert.rejects(pollUntilTerminal(redirectEp, "abc", { timeoutSeconds: 10, intervalMs: 300, now: readCap.now, sleep: readCap.sleep }), TransportError);
});

test("pollUntilTerminal — real timers (smoke): no GET starts after the deadline, whatever the timer jitter", async () => {
  // Real setTimeout may wake a fraction early or late; the only invariant a
  // real clock can prove is that no request *starts* past the deadline. The
  // decision is judged with the very clock reading the loop used (the last
  // value the injected `now` returned before the GET), not with a fresh
  // performance.now() taken microseconds later inside the endpoint — that
  // would turn call overhead into a false failure.
  let origin: number | null = null;
  let lastNow = 0;
  const now = () => {
    const t = performance.now();
    if (origin === null) origin = t;
    lastNow = t;
    return t;
  };
  const starts: number[] = [];
  const ep = {
    async retrieveDetailed(id: string): Promise<{ task: Task; raw: unknown }> {
      starts.push(lastNow);
      const task = inProgress(id);
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
  const res = await pollUntilTerminal(ep, "abc", { timeoutSeconds: 0.12, intervalMs: 300, now });
  assert.equal(res.timedOut, true);
  assert.ok(starts.length >= 1);
  const deadline = (origin ?? 0) + 120;
  assert.ok(starts.every((t) => t < deadline), `GET decisions relative to the deadline: ${JSON.stringify(starts.map((t) => Number((t - deadline).toFixed(3))))}`);
});

test("pollUntilTerminal — --timeout 0 is a single query that is not bounded by the (zero) budget", async () => {
  const ep = {
    async retrieveDetailed(id: string, extras?: { timeoutMs?: number }): Promise<{ task: Task; raw: unknown }> {
      assert.equal(extras?.timeoutMs, 4321, "the transport read timeout applies, not a 0 ms budget");
      await new Promise((r) => setTimeout(r, 30));
      const task = { id, status: "IN_PROGRESS", type: "", progress: 0, preceding_tasks: 0, created_at: 0, started_at: 0, finished_at: 0, expires_at: 0 } as unknown as Task;
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
  const res = await pollUntilTerminal(ep, "abc", { timeoutSeconds: 0, intervalMs: 300, requestTimeoutMs: 4321 });
  assert.equal(res.polls, 1);
  assert.equal(res.timedOut, true);
  assert.equal(res.task?.status, "IN_PROGRESS");
});

test("pollUntilTerminal - preserves the last in-budget task when a terminal response arrives late", async () => {
  const clock = fakeClock();
  const seen: string[] = [];
  const first = inProgress("abc");
  const firstRaw = { status: first.status };
  let calls = 0;
  const ep = {
    async retrieveDetailed(): Promise<{ task: Task; raw: unknown }> {
      if (++calls === 1) return { task: first, raw: firstRaw };
      // The next GET starts at 250 ms, but settles at the 300 ms deadline.
      clock.advance(50);
      return { task: { ...first, status: "SUCCEEDED" }, raw: { status: "SUCCEEDED" } };
    },
  } as unknown as TaskEndpoint;

  const result = await pollUntilTerminal(ep, "abc", {
    timeoutSeconds: 0.3, intervalMs: 250, now: clock.now, sleep: clock.sleep,
    onTick: (task) => seen.push(task.status),
  });
  assert.equal(calls, 2);
  assert.equal(result.timedOut, true);
  assert.equal(result.polls, 1);
  assert.equal(result.task, first);
  assert.equal(result.raw, firstRaw);
  assert.deepEqual(seen, ["IN_PROGRESS"]);
});

test("pollUntilTerminal - a terminal response is accepted just before the deadline or in single-query mode", async () => {
  for (const timeoutSeconds of [0.3, 0]) {
    const clock = fakeClock();
    const result = await pollUntilTerminal({
      async retrieveDetailed(id: string): Promise<{ task: Task; raw: unknown }> {
        clock.advance(timeoutSeconds === 0 ? 500 : 299);
        const task = { ...inProgress(id), status: "SUCCEEDED" } as Task;
        return { task, raw: task };
      },
    } as unknown as TaskEndpoint, "abc", {
      timeoutSeconds, intervalMs: 250, now: clock.now, sleep: clock.sleep,
    });
    assert.equal(result.task?.status, "SUCCEEDED");
    assert.equal(result.timedOut, false);
    assert.equal(result.polls, 1);
  }
});

test("pollUntilTerminal - does not start the first GET when the budget has already elapsed", async () => {
  let reads = 0;
  let gets = 0;
  const ep = {
    async retrieveDetailed(id: string): Promise<{ task: Task; raw: unknown }> {
      gets += 1;
      const task = inProgress(id);
      return { task, raw: task };
    },
  } as unknown as TaskEndpoint;
  const result = await pollUntilTerminal(ep, "abc", {
    timeoutSeconds: 0.001, intervalMs: 250,
    now: () => reads++ === 0 ? 0 : 1,
  });
  assert.equal(gets, 0);
  assert.equal(result.timedOut, true);
  assert.equal(result.task, null);
});

test("pollUntilTerminal - a failure first delivered after the deadline does not replace the timeout", async () => {
  const clock = fakeClock();
  const ep = {
    async retrieveDetailed(): Promise<never> {
      clock.advance(301);
      throw new TransportError({ message: "refusing redirect", phase: "response", path: "/x" });
    },
  } as unknown as TaskEndpoint;
  const result = await pollUntilTerminal(ep, "abc", {
    timeoutSeconds: 0.3, intervalMs: 250, now: clock.now, sleep: clock.sleep,
  });
  assert.equal(result.timedOut, true);
  assert.equal(result.task, null);
  assert.equal(result.polls, 0);
});
