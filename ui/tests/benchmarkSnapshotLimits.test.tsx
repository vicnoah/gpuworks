import { createI18n, dom } from "./helpers/dom.ts";
import assert from "node:assert/strict";
import { after, afterEach, test } from "node:test";
import React from "react";
import type { BenchmarkRun } from "../src/api.ts";

const { cleanup, render, screen } = await import("@testing-library/react");
const { I18nextProvider } = await import("react-i18next");
const { BenchmarkSnapshotPanel } = await import("../src/pages/evaluations/BenchmarkSnapshotPanel.tsx");
afterEach(cleanup);
after(() => dom.window.close());

function run(snapshot: Partial<NonNullable<BenchmarkRun["target_snapshot"]>>): BenchmarkRun {
  return {
    id: 9, name: "limits", target_kind: "instance", model: "m", mode: "grid", state: "done", created_at: "2026-12-04T00:00:00Z",
    dataset: { kind: "random" }, search: {},
    target_snapshot: { target_kind: "instance", model: "m", load_origin: "server", num_gpus: 1, ...snapshot },
  } as BenchmarkRun;
}

async function limitsRow(language: "en" | "zh", snapshot: Partial<NonNullable<BenchmarkRun["target_snapshot"]>>) {
  const { i18n } = await createI18n(["evaluations", "common"], language);
  render(<I18nextProvider i18n={i18n}><BenchmarkSnapshotPanel run={run(snapshot)} expanded /></I18nextProvider>);
  const label = screen.getByText(language === "zh" ? "容器资源上限" : "Container limits");
  return label.closest("tr")!.textContent!;
}

// The run's environment record shows the limits the measured instance was
// launched with, with the layer each came from; none reads as unlimited, and a
// run that recorded nothing reads as not recorded, never as unlimited.
test("the snapshot names the container limits the instance ran with", async () => {
  const limits = { cpu_millis: 2500, memory_bytes: 64 * 1024 ** 3, cpu_source: "site_default", memory_source: "deployment" };
  assert.match(await limitsRow("en", { container_limits: limits }), /CPU 2\.5 cores \(site default\) · Memory 64\.0 GiB \(deployment\)/);
  cleanup();
  assert.match(await limitsRow("zh", { container_limits: limits }), /CPU 2\.5 核（站点默认） · 内存 64\.0 GiB（部署）/);
  cleanup();
  const none = { cpu_millis: 0, memory_bytes: 0, cpu_source: "none", memory_source: "none" };
  assert.match(await limitsRow("en", { container_limits: none }), /CPU unlimited · Memory unlimited/);
  cleanup();
  const unrecorded = await limitsRow("en", {});
  assert.match(unrecorded, /Not recorded/);
  assert.doesNotMatch(unrecorded, /unlimited/);
});
