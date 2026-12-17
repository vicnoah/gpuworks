import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { JSDOM } from "jsdom";

// The deployment timeline call as the server's contract spells it: the page
// (limit, before) and the time window (since, until) travel in the query, and
// a parameter the caller does not give is not sent (GWKS-948).

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://localhost/" });
for (const name of ["window", "document", "navigator"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
const { api } = await import("../src/api.ts");
const originalFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = originalFetch; });

function fake() {
  const seen: string[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL) => {
    seen.push(String(input));
    return new Response(JSON.stringify({ items: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
  }) as typeof fetch;
  return seen;
}

test("the deployment timeline sends its page and its time window in the query, and nothing it was not given", async () => {
  const seen = fake();
  await api.deploymentEvents(7);
  await api.deploymentEvents(7, { since: "2026-10-01T08:00:00.000Z", until: "2026-10-01T09:00:00.000Z" });
  await api.deploymentEvents(7, { since: "2026-10-01T08:00:00.000Z" });
  await api.deploymentEvents(7, { until: "2026-10-01T09:00:00.000Z" });
  await api.deploymentEvents(7, { limit: 50, before: 812, since: "2026-10-01T08:00:00.000Z", until: "2026-10-01T09:00:00.000Z" });
  await api.deploymentEvents(7, { limit: 1 });
  assert.deepEqual(seen, [
    "/api/v1/deployments/7/events",
    "/api/v1/deployments/7/events?since=2026-10-01T08%3A00%3A00.000Z&until=2026-10-01T09%3A00%3A00.000Z",
    "/api/v1/deployments/7/events?since=2026-10-01T08%3A00%3A00.000Z",
    "/api/v1/deployments/7/events?until=2026-10-01T09%3A00%3A00.000Z",
    "/api/v1/deployments/7/events?limit=50&before=812&since=2026-10-01T08%3A00%3A00.000Z&until=2026-10-01T09%3A00%3A00.000Z",
    "/api/v1/deployments/7/events?limit=1",
  ]);
});
