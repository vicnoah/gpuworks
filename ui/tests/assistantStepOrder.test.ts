// One round's tool calls start concurrently, so their "running" step events
// reach the console in any order; the answer lists them in the model's order.
import "./helpers/dom.ts";
import assert from "node:assert/strict";
import { test } from "node:test";
import { applyEvent, emptyLive } from "../src/assistant/AssistantContext.tsx";

test("steps are listed by id whatever order their events arrive in", () => {
  let live = emptyLive;
  for (const ev of [
    { type: "step", id: 1, tool: "change_api", args: '{"method":"DELETE"}', status: "running", ms: 0 },
    { type: "step", id: 0, tool: "change_api", args: '{"method":"POST"}', status: "running", ms: 0 },
    { type: "step", id: 1, tool: "change_api", args: '{"method":"DELETE"}', status: "done", ms: 3 },
  ] as const) {
    live = applyEvent(live, ev);
  }
  assert.deepEqual(live.steps.map((s) => [s.id, s.status]), [[0, "running"], [1, "done"]]);
});
