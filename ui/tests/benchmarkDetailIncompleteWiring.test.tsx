import { createI18n, dom } from "./helpers/dom.ts";
import assert from "node:assert/strict";
import { after, afterEach, test } from "node:test";
import React from "react";
import type { BenchmarkPoint, BenchmarkPointEvidence, BenchmarkRequestEvidence, BenchmarkTokenDistribution } from "../src/api.ts";

// The detail page hands the timeline the selected point's attempted requests
// (version 1 evidence only) and whether the run recorded missing detail parts.
const context = new Proxy(function () {} as never, {
  get: (_target: never, prop: string | symbol) => prop === "canvas" ? { width: 600, height: 280, style: {} } : prop === "dpr" ? 1 : prop === "measureText" ? () => ({ width: 10 }) : context,
  set: () => true,
  apply: () => context,
});
dom.window.HTMLCanvasElement.prototype.getContext = () => context as CanvasRenderingContext2D;
Object.defineProperty(globalThis, "localStorage", { value: dom.window.localStorage, configurable: true });
Object.defineProperty(globalThis, "EventSource", { value: class { addEventListener() {} removeEventListener() {} close() {} }, configurable: true });

const { cleanup, render, screen, within } = await import("@testing-library/react");
const { MemoryRouter, Route, Routes } = await import("react-router-dom");
const { I18nextProvider } = await import("react-i18next");
const { api } = await import("../src/api.ts");
const { default: EvaluationDetailPage } = await import("../src/pages/evaluations/EvaluationDetailPage.tsx");
const { i18n } = await createI18n(["evaluations", "common"]);
const originals = { ...api };
afterEach(() => { cleanup(); Object.assign(api, originals); });
after(() => dom.window.close());

const emptyDistribution = (): BenchmarkTokenDistribution => ({ count: 0, total: 0, min: 0, max: 0, p50: 0, p99: 0 });
function group(): BenchmarkRequestEvidence {
  const dist = emptyDistribution;
  const metric = { count: 0, mean_ms: 0, p50_ms: 0, p99_ms: 0 };
  return {
    attempted: 0, success: 0, failed: 0, canceled: 0,
    ttft: metric, tpot: metric, last_output_latency: metric, completion: metric,
    tokens: { input: dist(), output: dist(), context: dist(), server_input: dist(), server_output: dist(), local_input: dist(), local_output: dist(), reasoning: dist(), failed_output: dist(), input_sources: {}, output_sources: {} },
    cache: { reported: 0, unknown: 0, ratio_requests: 0, successful_reported: 0, input_tokens: 0, cached_tokens: 0 },
    finish_reasons: {}, error_stages: {},
  };
}
function evidence(): BenchmarkPointEvidence {
  const all = group();
  all.attempted = 40; all.success = 39; all.failed = 1;
  all.cache = { reported: 36, unknown: 4, ratio_requests: 36, successful_reported: 36, input_tokens: 1000, cached_tokens: 100 };
  all.tokens.output = { count: 39, total: 1950, min: 50, max: 50, p50: 50, p99: 50 };
  all.finish_reasons = { stop: 39 }; all.error_stages = { http: 1 };
  const first = group(); first.attempted = 4; first.success = 3; first.failed = 1;
  first.ttft = { count: 3, mean_ms: 55000, p50_ms: 54000, p99_ms: 56000 };
  first.cache.unknown = 4;
  const follow = group(); follow.attempted = 36; follow.success = 36;
  follow.ttft = { count: 36, mean_ms: 1500, p50_ms: 1000, p99_ms: 2500 };
  return {
    version: 1, plan: { planned_sessions: 4, planned_requests: 52, turns_per_session: 13, output_budget: 220, output_policy: "natural" },
    outcomes: { skipped: 12, canceled_before_start: 0, completed_sessions: 3, failed_sessions: 1, canceled_sessions: 0, retry_count: 0 },
    all, first_turn: first, followup_turns: follow, by_turn: {},
    timing: { started_at: "2026-10-20T01:00:00Z", finished_at: "2026-10-20T01:01:00Z", completed_session_latency: { count: 3, mean_ms: 50000, p50_ms: 50000, p99_ms: 60000 } },
    execution: { seed: 42, seed_derivation: "cumulative_stride_v1", cache_policy: "unknown", cache_state: "unknown", retry_policy: "none", tokenizer_source: "provided", local_token_count_method: "local_tokenizer_estimate", detail_policy: "optional", warmup_requests: 1, warmup_succeeded: 1 },
    sessions: [{ session_id: "session-4", planned_turns: 13, attempted: 1, success: 0, failed: 1, canceled: 0, skipped: 12, state: "failed", started_at: "2026-10-20T01:00:00Z", finished_at: "2026-10-20T01:00:01Z" }],
    sessions_truncated: false,
  };
}

function point(e?: BenchmarkPointEvidence): BenchmarkPoint {
  return {
    id: 1, seq: 1, concurrency: 4, target_isl: 128, target_osl: 64, state: "done", success: 39, errors: 1, actual_isl: 128, actual_osl: 64,
    input_tokens: 5000, output_tokens: 2500, output_tput: 100, total_tput: 300, max_output_tput: 110, max_total_tput: 310, request_tput: 2,
    avg_ttft: 10, p50_ttft: 10, p99_ttft: 20, avg_tpot: 5, p50_tpot: 5, p99_tpot: 7, avg_latency: 400, p50_latency: 390, p99_latency: 500,
    long_tail: e ? { ttft_ms: null, tpot_ms: null, latency_ms: null, itl_ms: null, approximate_tokens: false, peak_input_tokens: 128, evidence: e } : undefined,
  };
}

async function showTimeline(points: BenchmarkPoint[], warnings: string[]) {
  api.benchmark = async () => ({
    id: 9, name: "Moved run", target_kind: "external", model: "model", mode: "grid", state: "done", ended: true, keep_detail: true,
    created_at: "2026-12-03T00:00:00Z", dataset: { kind: "random" }, search: {}, points, warnings,
  }) as never;
  api.benchmarkMeta = async () => ({ modes: [], statuses: [], datasets: [], dataset_profiles: {}, agentic_presets: [], agentic_defaults: { preset: "agentic", turns: 13, concurrency: [1], sessions_per_point: {}, sessions_per_concurrency: 2, min_sessions_per_point: 4, subsequent_turn_input_tokens: 753, output_tokens: 220 }, load_defaults: { point_duration_s: 60, ignore_eos_datasets: [] }, mode_defaults: {}, detail_cap_mb: { default: 20 }, objectives: [], sla_constraints: [], tokenizer_schemes: {} }) as never;
  api.benchmarkCurve = async () => ({ points: [] }) as never;
  const reads: number[] = [];
  api.benchmarkPointTimeline = async (_id, seq) => { reads.push(seq); return { status: "incomplete", records: [] }; };
  render(<I18nextProvider i18n={i18n}><MemoryRouter initialEntries={["/evaluations/9"]}>
    <Routes><Route path="/evaluations/:id" element={<EvaluationDetailPage />} /></Routes>
  </MemoryRouter></I18nextProvider>);
  await screen.findByRole("heading", { name: "Moved run" });
  const title = await screen.findByText(i18n.t("evaluations:timeline.incomplete"));
  return { notice: title.closest(".ant-alert") as HTMLElement, reads };
}

test("the page passes the point's attempted requests and the run's missing-parts warning", async () => {
  const { notice, reads } = await showTimeline([point(evidence())], ["BENCHMARK_DETAIL_PARTS_MISSING"]);
  assert.deepEqual(reads, [1]);
  assert.ok(within(notice).getByText((text) => text.includes(i18n.t("evaluations:timeline.incompletePartsMissing"))));
  assert.ok(notice.textContent?.includes(i18n.t("evaluations:timeline.shownOf", { shown: 0, attempted: 40 })));
  assert.equal(within(notice).queryByRole("button"), null);
  // The run's warning block names the same fact.
  assert.ok(screen.getByText(i18n.t("evaluations:benchmarkWarning.BENCHMARK_DETAIL_PARTS_MISSING")));
});

test("without version 1 evidence the attempted count is unknown, and without the warning so is the cause", async () => {
  const legacy = { ...evidence(), version: 0 };
  const { notice } = await showTimeline([point(legacy)], []);
  const unknown = i18n.t("evaluations:timeline.unknown");
  assert.ok(notice.textContent?.includes(i18n.t("evaluations:timeline.shownOf", { shown: 0, attempted: unknown })));
  assert.ok(notice.textContent?.includes(i18n.t("evaluations:timeline.incompleteUnknown")));
  assert.equal(notice.textContent?.includes(i18n.t("evaluations:timeline.incompletePartsMissing")), false);
  assert.equal(notice.textContent?.includes(i18n.t("evaluations:timeline.shownOf", { shown: 0, attempted: 0 })), false);
});
