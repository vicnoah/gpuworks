import assert from "node:assert/strict";
import fs from "node:fs";
import { afterEach, test } from "node:test";
import { JSDOM } from "jsdom";
import React from "react";
import { createInstance } from "i18next";
import { I18nextProvider, initReactI18next } from "react-i18next";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://localhost/" });
for (const name of ["window", "document", "navigator", "HTMLElement", "SVGElement", "Element", "Node", "MutationObserver", "ShadowRoot"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
Object.defineProperty(globalThis, "getComputedStyle", { value: (element: Element) => dom.window.getComputedStyle(element), configurable: true });
Object.defineProperty(dom.window, "matchMedia", { configurable: true, value: () => ({ matches: false, addListener() {}, removeListener() {}, addEventListener() {}, removeEventListener() {}, dispatchEvent: () => false }) });
class ResizeObserverStub { observe() {} unobserve() {} disconnect() {} }
Object.defineProperty(globalThis, "ResizeObserver", { value: ResizeObserverStub, configurable: true });

const i18n = createInstance();
await i18n.use(initReactI18next).init({
  lng: "en",
  fallbackLng: "en",
  resources: {
    en: {
      monitoring: JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/monitoring.json", import.meta.url), "utf8")),
      deployments: JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/deployments.json", import.meta.url), "utf8")),
      common: JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/common.json", import.meta.url), "utf8")),
      scheduling: JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/scheduling.json", import.meta.url), "utf8")),
      deploy: JSON.parse(fs.readFileSync(new URL("../src/i18n/locales/en/deploy.json", import.meta.url), "utf8")),
    },
  },
  defaultNS: "monitoring",
  interpolation: { escapeValue: false },
});

const { MemoryRouter } = await import("react-router-dom");
const { cleanup, render, screen, waitFor, fireEvent } = await import("@testing-library/react");
const { api } = await import("../src/api.ts");
const { default: ServiceLogStream } = await import("../src/pages/monitor/ServiceLogStream.tsx");
const { logReplicaColors } = await import("../src/theme/terminalTheme.ts");
import type { InstanceEvent, LogEntry, LogsPage } from "../src/api";
import { cursorPage } from "./helpers/listPage.ts";
import { customRange, type MonitorRange } from "../src/monitorRange.ts";

// Real instance uuids are auth.NewUUID() - 32 lowercase hex characters, no
// dashes (internal/server/auth/token.go). The fixtures here mirror that
// shape rather than an invented dashed format, since ServiceLogStream's own
// short-id prefix parsing (REPLICA_PREFIX) assumes exactly that.
const REPLICA_A = "1111aaaa2222bbbb3333cccc4444dddd";
const REPLICA_B = "5555eeee6666ffff7777000088889999";
const SHORT_A = "1111aaaa";
const SHORT_B = "5555eeee";

const DEPLOYMENT_ID = 7;

const originalLogsSearch = api.logsSearch;
const originalInstanceEvents = api.instanceEvents;
const originalDeploymentEvents = api.deploymentEvents;

afterEach(() => {
  cleanup();
  api.logsSearch = originalLogsSearch;
  api.instanceEvents = originalInstanceEvents;
  api.deploymentEvents = originalDeploymentEvents;
});

function entry(uuid: string, timeMS: number, line: string, level = "info"): LogEntry {
  return { id: timeMS, instance: uuid, node: "node-1", level: level, source: "instance", time_ms: timeMS, line: line };
}

function stubLogs(page: LogsPage) {
  api.logsSearch = async () => page;
}

// The stream reads the deployment's timeline, never an instance's: the
// deployment timeline is newest first and names each instance entry's
// instance (and, once known, its node), as the server sends it.
function stubEvents(timeline: InstanceEvent[]) {
  api.instanceEvents = async () => { throw new Error("the stream must not read per-instance timelines"); };
  api.deploymentEvents = async (id: number) => {
    assert.equal(id, DEPLOYMENT_ID);
    return cursorPage(timeline);
  };
}

// liveInstances defaults to every logged replica: most cases here have no
// replica removed.
function renderStream(logInstances: string[], range: "1h" | "6h" = "1h", liveInstances: string[] = logInstances) {
  return render(
    <I18nextProvider i18n={i18n}>
      <MemoryRouter><ServiceLogStream deploymentId={DEPLOYMENT_ID} logInstances={logInstances} liveInstances={liveInstances} range={range} /></MemoryRouter>
    </I18nextProvider>,
  );
}

function preText(container: HTMLElement): string {
  return container.querySelector("pre")?.textContent ?? "";
}

test("shows a loading skeleton until the first fetch resolves", async () => {
  let resolveFetch: (page: LogsPage) => void = () => {};
  api.logsSearch = () => new Promise((resolve) => { resolveFetch = resolve; });
  stubEvents([]);
  const { container } = renderStream([REPLICA_A]);
  assert.equal(container.querySelector(".ant-skeleton") != null, true);
  assert.equal(container.querySelector("pre"), null);

  resolveFetch({ items: [entry(REPLICA_A, 1000, "line")] });
  await waitFor(() => assert.ok(container.querySelector("pre")));
  assert.equal(container.querySelector(".ant-skeleton"), null);
});

test("an empty replica set shows the empty state without fetching", async () => {
  let called = false;
  api.logsSearch = async () => { called = true; return { items: [] }; };
  render(<I18nextProvider i18n={i18n}><MemoryRouter><ServiceLogStream deploymentId={DEPLOYMENT_ID} logInstances={[]} liveInstances={[]} range="1h" /></MemoryRouter></I18nextProvider>);
  await waitFor(() => assert.ok(screen.getByText("No replicas to show logs for")));
  assert.equal(called, false);
});

test("each log line is prefixed with its replica's short id, colored consistently per replica, tinted by level, newest first", async () => {
  // The search API already returns newest-first (a's 2000 before b's 1000);
  // the stream must not reorder it into chronological order.
  stubLogs({ items: [entry(REPLICA_A, 2000, "line from a"), entry(REPLICA_B, 1000, "line from b", "error")] });
  stubEvents([]);
  const { container } = renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.ok(preText(container).includes("line from a")));

  const spans = [...container.querySelectorAll("pre span[style*='color']")];
  const aBadge = spans.find((el) => el.textContent === `[${SHORT_A}]`);
  const bBadge = spans.find((el) => el.textContent === `[${SHORT_B}]`);
  assert.ok(aBadge, `expected a colored [${SHORT_A}] badge`);
  assert.ok(bBadge, `expected a colored [${SHORT_B}] badge`);
  assert.notEqual((aBadge as HTMLElement).style.color, (bBadge as HTMLElement).style.color);
  assert.ok(preText(container).indexOf("line from a") < preText(container).indexOf("line from b"), "newest first: a (2000) before b (1000)");

  const errorLine = [...container.querySelectorAll(".log-line > span")].find((el) => el.textContent?.includes("line from b")) as HTMLElement;
  assert.notEqual(errorLine.style.color, "", "an error-level line is tinted, not left at the default color");
});

test("system lines from each replica's own events merge into the stream, newest first", async () => {
  stubLogs({ items: [entry(REPLICA_A, 1000, "log a1"), entry(REPLICA_A, 3000, "log a2")] });
  stubEvents([{ id: 1, instance_uuid: REPLICA_A, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(2000).toISOString() }]);
  const { container } = renderStream([REPLICA_A]);
  await waitFor(() => assert.ok(preText(container).includes("log a2")));

  const lines = preText(container).split("\n");
  assert.equal(lines.length, 3);
  // Newest first: a2 (3000), then the event (2000), then a1 (1000).
  assert.ok(lines[0].includes("log a2"));
  assert.ok(lines[1].includes(`[${SHORT_A}]`) && lines[1].includes("State changed to Running"), `expected a system line: ${lines[1]}`);
  assert.ok(lines[2].includes("log a1"));
  const eventLine = [...container.querySelectorAll<HTMLSpanElement>("pre span")].find(el => el.textContent?.includes("State changed to Running") && el.style.background);
  assert.ok(eventLine);
  assert.equal(eventLine.style.color, "rgb(161, 210, 254)", "platform events use readable information blue");
  assert.equal(container.querySelector("pre")?.style.fontSize, "var(--font-size-body)");
});

test("a per-replica filter chip hides that replica's lines and events", async () => {
  stubLogs({ items: [entry(REPLICA_A, 1000, "line from a"), entry(REPLICA_B, 2000, "line from b")] });
  stubEvents([]);
  const { container } = renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.ok(preText(container).includes("line from a")));
  assert.ok(preText(container).includes("line from b"));

  fireEvent.click(screen.getByText(SHORT_B));
  await waitFor(() => assert.equal(preText(container).includes("line from b"), false));
  assert.ok(preText(container).includes("line from a"), "the unfiltered replica's lines stay visible");

  // Re-checking the chip brings its lines back.
  fireEvent.click(screen.getByText(SHORT_B));
  await waitFor(() => assert.ok(preText(container).includes("line from b")));
});

test("a fetch failure shows an error banner with a working retry", async () => {
  let calls = 0;
  api.logsSearch = async () => { calls += 1; if (calls === 1) throw new Error("network down"); return { items: [entry(REPLICA_A, 1000, "recovered")] }; };
  stubEvents([]);
  renderStream([REPLICA_A]);
  await waitFor(() => assert.ok(screen.getByText("Failed to load logs")));
  assert.ok(screen.getByText("network down"));

  // fireEvent (not a bare .click()) so the state update it triggers is
  // flushed inside act() before the next assertion runs.
  fireEvent.click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => assert.equal(screen.queryByText("Failed to load logs"), null));
  assert.equal(calls, 2);
});

test("a successful fetch with zero matching lines shows the no-logs-in-range message", async () => {
  stubLogs({ items: [] });
  stubEvents([]);
  const { container } = renderStream([REPLICA_A]);
  await waitFor(() => assert.ok(preText(container).includes("No log lines in the selected range")));
});

test("the truncated banner reports the tail limit when the server returns a full 2000-line page", async () => {
  // A realistic truncated:true response: exactly LOG_TAIL_LIMIT (2000)
  // entries, matching what the server now actually sends once it honors the
  // requested limit and sets Truncated itself - not an unrealistic
  // zero-entries-but-truncated stub.
  // Newest-first, matching the real search API's own ordering convention.
  const entries = Array.from({ length: 2000 }, (_, i) => entry(REPLICA_A, 3000 - i, `line ${i}`));
  stubLogs({ items: entries, truncated: true });
  stubEvents([]);
  const { container } = renderStream([REPLICA_A]);
  await waitFor(() => assert.ok(screen.getByText(/More than 2000 log lines/)));
  assert.equal(preText(container).split("\n").length, 2000);
});

test("the header link deep-links to the first replica only, scoped to the stream's fetch window", async () => {
  stubLogs({ items: [entry(REPLICA_A, 1000, "line")] });
  stubEvents([]);
  const before = Date.now();
  renderStream([REPLICA_A, REPLICA_B]);
  const link = await waitFor(() => screen.getByRole("link", { name: "Open first replica in log console" })) as HTMLAnchorElement;
  const after = Date.now();

  const url = new URL(link.getAttribute("href") ?? "", "http://localhost");
  assert.equal(url.pathname, "/logs");
  assert.equal(url.searchParams.get("instance"), REPLICA_A);
  const to = Number(url.searchParams.get("to"));
  const from = Number(url.searchParams.get("from"));
  assert.ok(to >= before && to <= after, `to=${to} should fall within [${before}, ${after}]`);
  assert.equal(from, to - 3_600_000, "range=1h in this test's renderStream call");
});

test("each rendered line carries its own deep link to the log console for its own replica", async () => {
  stubLogs({ items: [entry(REPLICA_A, 1000, "line from a")] });
  stubEvents([]);
  const { container } = renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.ok(screen.getByText("line from a")));

  const lineLink = screen.getByRole("link", { name: new RegExp(SHORT_A) }) as HTMLAnchorElement;
  assert.equal(lineLink.textContent, "→", "the arrow glyph must render literally, not as an unescaped HTML entity");
  const url = new URL(lineLink.getAttribute("href") ?? "", "http://localhost");
  assert.equal(url.searchParams.get("instance"), REPLICA_A);
  assert.ok(url.searchParams.get("from"));
  assert.ok(url.searchParams.get("to"));

  // Structural, not just visual: the arrow lives in a user-select:none
  // sibling of the line's text (src/styles.css hides/reveals it), not
  // interleaved inside the text itself - so selecting/copying the line's
  // text can never also select the arrow.
  const line = container.querySelector(".log-line") as HTMLElement;
  const linkWrapper = line.querySelector(".log-line-link") as HTMLElement;
  assert.ok(linkWrapper.contains(lineLink), "the link lives inside the .log-line-link wrapper");
  assert.equal(linkWrapper.previousElementSibling?.textContent?.includes("line from a"), true, "the text lives in a sibling span, not the same span as the link");
  assert.equal(line.getAttribute("tabindex"), "0", "the line itself is a keyboard stop, so the link can be reached (and revealed) via Tab without a mouse");
});

test("a system line's own deep link points at its own replica, not the first one", async () => {
  stubLogs({ items: [] });
  stubEvents([{ id: 1, instance_uuid: REPLICA_B, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(1000).toISOString() }]);
  renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.ok(screen.getByText(/State changed to Running/)));

  const link = screen.getByRole("link", { name: `Open in log console (${SHORT_B})` }) as HTMLAnchorElement;
  const url = new URL(link.getAttribute("href") ?? "", "http://localhost");
  assert.equal(url.searchParams.get("instance"), REPLICA_B);
});

test("the timeline is read once for the deployment, whatever the number of replicas", async () => {
  stubLogs({ items: [] });
  let calls = 0;
  let page: { limit?: number; before?: number } | undefined = { limit: -1 };
  api.instanceEvents = async () => { throw new Error("the stream must not read per-instance timelines"); };
  api.deploymentEvents = async (id: number, requested?: { limit?: number; before?: number }) => {
    calls += 1;
    page = requested;
    assert.equal(id, DEPLOYMENT_ID);
    return cursorPage([{ id: 1, instance_uuid: REPLICA_B, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(1000).toISOString() }]);
  };
  renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.ok(screen.getByText(/State changed to Running/)));
  assert.equal(calls, 1, "one deployment timeline request, not one per replica");
  // The page size is the server's rule: the stream asks for its default page.
  assert.equal(page?.limit, undefined);
  assert.equal(page?.before, undefined);
});

// The events follow the time range the logs are read in (GWKS-948): the
// stream asks the server for the window it reads the logs of, and the server
// answers only the entries written in it - the stub filters as the server
// does, both ends included - so an entry outside the range is not shown, and
// a new range reads its own events.
test("the events are read in the time range the logs are read in, and an entry outside it is not shown", async () => {
  const from = Date.UTC(2026, 9, 1, 8, 0, 0);
  const to = Date.UTC(2026, 9, 1, 9, 0, 0);
  const logWindows: Array<{ from?: number; to?: number }> = [];
  api.logsSearch = (async (params: { from?: number; to?: number }) => { logWindows.push({ from: params.from, to: params.to }); return { items: [] }; }) as typeof api.logsSearch;
  const timeline: InstanceEvent[] = [
    { id: 3, instance_uuid: REPLICA_A, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "failed" }, created_at: new Date(to + 60_000).toISOString() },
    { id: 2, instance_uuid: REPLICA_A, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(to).toISOString() },
    { id: 1, instance_uuid: REPLICA_A, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "starting" }, created_at: new Date(from - 60_000).toISOString() },
  ];
  const asked: Array<{ since?: string; until?: string }> = [];
  api.instanceEvents = async () => { throw new Error("the stream must not read per-instance timelines"); };
  api.deploymentEvents = async (id: number, requested?: { limit?: number; before?: number; since?: string; until?: string }) => {
    assert.equal(id, DEPLOYMENT_ID);
    asked.push({ since: requested?.since, until: requested?.until });
    const since = requested?.since ? Date.parse(requested.since) : -Infinity;
    const until = requested?.until ? Date.parse(requested.until) : Infinity;
    return cursorPage(timeline.filter((event) => Date.parse(event.created_at) >= since && Date.parse(event.created_at) <= until));
  };
  const view = (range: MonitorRange) => (
    <I18nextProvider i18n={i18n}>
      <MemoryRouter><ServiceLogStream deploymentId={DEPLOYMENT_ID} logInstances={[REPLICA_A]} liveInstances={[REPLICA_A]} range={range} /></MemoryRouter>
    </I18nextProvider>
  );
  const { container, rerender } = render(view(customRange(from, to)));
  await waitFor(() => assert.ok(screen.getByText(/State changed to Running/)));
  // Booleans, not the elements: a failing assertion would print a whole DOM node.
  assert.ok(!screen.queryByText(/State changed to Failed/), "an entry after the range is not shown");
  assert.ok(!screen.queryByText(/State changed to Starting/), "an entry before the range is not shown");
  assert.equal(preText(container).split("\n").length, 1);
  assert.deepEqual(asked, [{ since: new Date(from).toISOString(), until: new Date(to).toISOString() }]);
  assert.deepEqual(logWindows, [{ from, to }], "the logs and the events are read in the same window");

  rerender(view(customRange(from - 120_000, to)));
  await waitFor(() => assert.ok(screen.getByText(/State changed to Starting/)));
  assert.ok(!screen.queryByText(/State changed to Failed/), "an entry after the new range is not shown either");
  assert.deepEqual(asked[1], { since: new Date(from - 120_000).toISOString(), until: new Date(to).toISOString() }, "a new range reads its own events");
});

test("an instance entry names its instance and node and opens the instance; a deployment entry stands unlabelled", async () => {
  stubLogs({ items: [] });
  stubEvents([
    { id: 3, instance_uuid: REPLICA_A, node_uuid: "node-a", node_name: "gpu-a", kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(3000).toISOString() },
    { id: 2, instance_uuid: REPLICA_B, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "starting" }, created_at: new Date(2000).toISOString() },
    { id: 1, kind: "lifecycle", code: "REPLICA_REBUILT", params: { replica: 1 }, created_at: new Date(1000).toISOString() },
  ]);
  const { container } = renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.equal(preText(container).split("\n").length, 3));

  const [withNode, withoutNode, deploymentLine] = preText(container).split("\n");
  assert.match(withNode, new RegExp(`\\[${SHORT_A} · gpu-a\\] State changed to Running`));
  assert.match(withoutNode, new RegExp(`\\[${SHORT_B}\\] State changed to Starting`));
  assert.ok(!deploymentLine.includes("[" + SHORT_A) && !deploymentLine.includes("[" + SHORT_B), `deployment entry is unlabelled: ${deploymentLine}`);

  const instanceLink = screen.getByRole("link", { name: `[${SHORT_A} · gpu-a]` });
  assert.equal(instanceLink.getAttribute("href"), `/deployments?deployment=${DEPLOYMENT_ID}&instance=${REPLICA_A}`);
  // A current replica's label keeps its own tint: the first replica's colour,
  // read back through the DOM so both sides are normalised the same way.
  const tint = document.createElement("span");
  tint.style.color = logReplicaColors[0];
  assert.notEqual(tint.style.color, "");
  assert.equal((instanceLink as HTMLElement).style.color, tint.style.color);
  assert.ok(screen.getByRole("link", { name: `[${SHORT_B}]` }));
  // The deployment's own line opens neither an instance nor a replica's console.
  const rows = [...container.querySelectorAll(".log-line")];
  assert.equal(rows[2].querySelectorAll("a").length, 0);
});

test("an entry of a replica since replaced is labelled but opens no instance, only its logs", async () => {
  const GONE = "9999aaaa8888bbbb7777cccc6666dddd";
  stubLogs({ items: [] });
  stubEvents([{ id: 1, instance_uuid: GONE, node_name: "gpu-old", kind: "residency", code: "INSTANCE_REMOVED", params: { gpus: [0] }, created_at: new Date(1000).toISOString() }]);
  const { container } = renderStream([REPLICA_A]);
  await waitFor(() => assert.ok(preText(container).includes("[9999aaaa · gpu-old]")));
  // The deployments page would quietly open a current replica for an
  // instance it no longer has, so the label is not a link there.
  assert.equal(screen.queryByRole("link", { name: "[9999aaaa · gpu-old]" }), null);
  const label = [...container.querySelectorAll("pre span")].find((el) => el.textContent === "[9999aaaa · gpu-old]") as HTMLElement;
  assert.equal(label.style.color, "", "no replica tint: it reads in the line's own color");
  // The line's own link still opens the replaced replica's logs.
  const logs = screen.getByRole("link", { name: "Open in log console (9999aaaa)" });
  assert.equal(new URL(logs.getAttribute("href") ?? "", "http://localhost").searchParams.get("instance"), GONE);
});

test("a removed replica whose logs are in the range is labelled but opens no instance", async () => {
  // A wide range: the server lists the removed replica in log_instances
  // (its logs are in the range) but not in live_instances.
  const GONE = "9999aaaa8888bbbb7777cccc6666dddd";
  stubLogs({ items: [entry(GONE, 500, "last words")] });
  stubEvents([
    { id: 2, instance_uuid: REPLICA_A, node_name: "gpu-a", kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(2000).toISOString() },
    { id: 1, instance_uuid: GONE, node_name: "gpu-old", kind: "residency", code: "INSTANCE_REMOVED", params: { gpus: [0] }, created_at: new Date(1000).toISOString() },
  ]);
  const { container } = renderStream([REPLICA_A, GONE], "1h", [REPLICA_A]);
  await waitFor(() => assert.ok(preText(container).includes("[9999aaaa · gpu-old]")));
  // Booleans, not the elements: a failing assertion would print a whole DOM node.
  assert.ok(!screen.queryByRole("link", { name: "[9999aaaa · gpu-old]" }), "the deployments page has no such instance to open");
  const label = [...container.querySelectorAll("pre span")].find((el) => el.textContent === "[9999aaaa · gpu-old]") as HTMLElement;
  assert.ok(label && label.style.color === "", "a plain label with no replica tint: it reads in the line's own color");
  assert.ok(!!screen.queryByRole("link", { name: `[${SHORT_A} · gpu-a]` }), "the replica that exists still opens");
  // Its logs and its filter chip stay: it is still in the range.
  assert.ok(preText(container).includes("last words"), "its log line stays");
  assert.ok(!!screen.queryByText("9999aaaa"), "its filter chip stays");
});

test("a deployment the scheduler could not place says why, never the bare code", async () => {
  stubLogs({ items: [] });
  stubEvents([
    { id: 2, kind: "schedule", code: "DEPLOYMENT_UNSCHEDULABLE", params: { scheduler: { code: "pool_no_fit", params: { tried: 1, candidates: 1, node: "gpu-a", first: "no_free_gpu", first_reason: { code: "no_free_gpu" } } } }, created_at: new Date(2000).toISOString() },
    // An entry with no reason still reads by its name.
    { id: 1, kind: "schedule", code: "DEPLOYMENT_UNSCHEDULABLE", params: {}, created_at: new Date(1000).toISOString() },
  ]);
  const { container } = renderStream([REPLICA_A]);
  await waitFor(() => assert.equal(preText(container).split("\n").length, 2));
  const [withReason, withoutReason] = preText(container).split("\n");
  assert.ok(withReason.includes("Cannot be placed: None of the 1 best of 1 candidate nodes has room for a replica. The best, gpu-a, refused: The selected node has no free GPUs. Stop or sleep another deployment, or select another node."), withReason);
  assert.ok(withoutReason.includes("Cannot be placed"), withoutReason);
  assert.equal(preText(container).includes("DEPLOYMENT_UNSCHEDULABLE"), false);
  assert.equal(preText(container).includes("no_free_gpu"), false);
});

test("a replica's filter chip hides its entries but not the deployment's own", async () => {
  stubLogs({ items: [] });
  stubEvents([
    { id: 2, instance_uuid: REPLICA_B, kind: "state", code: "INSTANCE_STATE_CHANGED", params: { state: "running" }, created_at: new Date(2000).toISOString() },
    { id: 1, kind: "lifecycle", code: "REPLICA_REBUILT", params: { replica: 1 }, created_at: new Date(1000).toISOString() },
  ]);
  const { container } = renderStream([REPLICA_A, REPLICA_B]);
  await waitFor(() => assert.equal(preText(container).split("\n").length, 2));

  fireEvent.click(screen.getByText(SHORT_B));
  await waitFor(() => assert.equal(preText(container).split("\n").length, 1));
  assert.equal(preText(container).includes(SHORT_B), false);
});

test("a failed timeline read leaves the log lines on their own", async () => {
  stubLogs({ items: [entry(REPLICA_A, 1000, "only the log")] });
  api.deploymentEvents = async () => { throw new Error("timeline down"); };
  const { container } = renderStream([REPLICA_A]);
  await waitFor(() => assert.ok(preText(container).includes("only the log")));
  assert.equal(preText(container).split("\n").length, 1);
  assert.equal(screen.queryByText("Failed to load logs"), null, "the timeline is secondary: its failure is not the logs' error");
});
