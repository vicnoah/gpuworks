import assert from "node:assert/strict";
import { after, afterEach, beforeEach, test } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";
import { createI18n, dom } from "./helpers/dom.ts";
import { list } from "./helpers/listPage.ts";
import type { DeploymentListItem, DeploymentPage, ListQuery } from "../src/api";

const { i18n, locale } = await createI18n(["deployments"]);
const batch = locale.deployments.batch;
const tt = (key: string, options?: Record<string, unknown>) => i18n.t(key, options);
class Events { addEventListener() {} removeEventListener() {} close() {} }
Object.defineProperty(globalThis, "EventSource", { value: Events, configurable: true });
Object.defineProperty(globalThis, "localStorage", { value: dom.window.localStorage, configurable: true });
// A visible page, so a visibilitychange makes the list poll again.
Object.defineProperty(dom.window.document, "hidden", { value: false, configurable: true });

const { MemoryRouter } = await import("react-router-dom");
const { act, cleanup, render, screen, waitFor, within } = await import("@testing-library/react");
const userEvent = (await import("@testing-library/user-event")).default;
const { api } = await import("../src/api.ts");
const { notifySessionAuthenticated } = await import("../src/session.ts");
const { FeedbackHost, message } = await import("../src/ui-kit/feedback");
const { default: DeploymentsPage } = await import("../src/pages/DeploymentsPage.tsx");

// 25 deployments, newest first, so the list has a second page. Most run;
// 19 to 22 are asleep, being deleted, failed and stopped, with the state
// fields a server list gives such rows (desired_state, runtime_state, state).
const states: Record<number, Pick<DeploymentListItem, "desired_state" | "runtime_state" | "state">> = {
  19: { desired_state: "active", runtime_state: "running", state: "asleep" },
  20: { desired_state: "deleting", runtime_state: "running", state: "deleting" },
  21: { desired_state: "active", runtime_state: "failed", state: "failed" },
  22: { desired_state: "stopped", runtime_state: "stopped", state: "stopped" },
};
const fleet: DeploymentListItem[] = Array.from({ length: 25 }, (_, i) => {
  const id = 25 - i;
  return {
    id, name: `svc-${id}`, model_id: 1, model_name: "org/model", served_name: `api-${id}`, runtime_nodes: [],
    engine: "vllm", node_uuid: "node-1", node_name: "gpu3", desired_state: "active", runtime_state: "running", state: "running",
    sleepable: false, replicas: 1, ready_replicas: 1, template_deviated: false, created_at: "2026-10-03T00:00:00Z", operations: [],
    ...states[id],
  };
});

// The answers are the server's own (internal/server/api/deployments.go and
// deployments_lifecycle.go): start 200 with the deployment, stop 200
// {"status":"stopping"}, restart 202 with the deployment, delete 202
// {"status":"deleting"} or, forced, 200 {"status":"deleted"}; a deployment
// that is gone 404 with the generic NOT_FOUND code; a refusal 409 with its
// code, its params and the English fallback in "error".
function served(method: string, path: string): Answer {
  const row = fleet.find((d) => d.id === Number(/deployments\/(\d+)/.exec(path)?.[1]));
  if (method === "DELETE") return path.endsWith("?force=true") ? { status: 200, body: { status: "deleted" } } : { status: 202, body: { status: "deleting" } };
  if (path.endsWith("/stop")) return { status: 200, body: { status: "stopping" } };
  if (path.endsWith("/start")) return { status: 200, body: { ...row, desired_state: "active" } };
  if (path.endsWith("/restart")) return { status: 202, body: row };
  throw new Error(`no server answer for ${method} ${path}`);
}
type Answer = { status: number; body: unknown };
const gone = { status: 404, body: { error: "not found", code: "NOT_FOUND" } };
const deleting = { status: 409, body: { error: "the deployment is being deleted", code: "DEPLOYMENT_DELETING" } };
let sent: Array<{ method: string; path: string; body?: unknown }> = [];
let answers: Record<string, Answer> = {};
// While set, every order's answer waits for it.
let hold: Promise<void> | null = null;
const originals = { deploymentsPage: api.deploymentsPage, routingPolicies: api.routingPolicies };
const originalFetch = globalThis.fetch;
beforeEach(() => {
  localStorage.clear();
  sent = []; answers = {}; hold = null;
  api.routingPolicies = async () => list([]);
  api.deploymentsPage = async (query: ListQuery): Promise<DeploymentPage> => {
    const start = (query.page - 1) * query.page_size;
    return { node_options: [], items: fleet.slice(start, start + query.page_size), page: query.page, page_size: query.page_size, total: fleet.length };
  };
  // The orders go through the real client: method, path and body are what
  // the server reads.
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost/");
    if (!url.pathname.startsWith("/api/v1/deployments/")) return originalFetch(input, init);
    const path = url.pathname + url.search;
    sent.push({ method: init?.method ?? "GET", path, ...(init?.body ? { body: JSON.parse(String(init.body)) } : {}) });
    if (hold) await hold;
    const answer = answers[`${init?.method} ${path}`] ?? served(init?.method ?? "GET", path);
    return new Response(JSON.stringify(answer.body), { status: answer.status, headers: { "Content-Type": "application/json" } });
  }) as typeof fetch;
});
afterEach(async () => {
  await act(async () => { message.destroy(); cleanup(); });
  Object.assign(api, originals);
  globalThis.fetch = originalFetch;
});
after(() => dom.window.close());

function renderPage() {
  render(<I18nextProvider i18n={i18n}><FeedbackHost /><MemoryRouter initialEntries={["/deployments"]}><DeploymentsPage /></MemoryRouter></I18nextProvider>);
}

const targetsOf = (dialog: HTMLElement) => within(within(dialog).getByRole("list", { name: batch.targets })).getAllByRole("listitem");
const typeToConfirm = tt("deployments:batch.delete.typeToConfirm", { word: "delete" });

const checkbox = (name: string) => screen.getByRole("checkbox", { name: tt("deployments:batch.selectDeployment", { name }) });

async function select(user: ReturnType<typeof userEvent.setup>, names: string[]) {
  await screen.findByText(names[0]);
  for (const name of names) await user.click(checkbox(name));
  return screen.getByRole("group", { name: batch.aria });
}

for (const action of ["Start", "Stop", "Restart", "Delete"]) {
  test(`English ${action} confirmation uses the singular for one deployment and the plural for two`, async () => {
    renderPage();
    const user = userEvent.setup();
    const starting = action === "Start";
    const bar = await select(user, [starting ? "svc-22" : "svc-25"]);
    for (const count of [1, 2]) {
      if (count === 2) {
        if (starting) await listRefresh(fleet.map((row) => row.id === 24 ? { ...row, ...states[22] } : row));
        await user.click(checkbox("svc-24"));
      }
      await user.click(within(bar).getByRole("button", { name: action }));
      const quantity = count === 1 ? "1 deployment" : "2 deployments";
      const dialog = await screen.findByRole("dialog", { name: `${action} ${quantity}?` });
      within(dialog).getByRole("button", { name: `${action} ${quantity}` });
      if (action === "Delete") {
        within(dialog).getByText(count === 1
          ? "1 deployment is still in use. Deleting it interrupts its service."
          : "2 of these deployments are still in use; deleting them interrupts their service.");
        await user.click(within(dialog).getByRole("checkbox", { name: tt("deployments:delete.force") }));
        within(dialog).getByRole("button", { name: `Force delete ${quantity}` });
      }
      await user.keyboard("{Escape}");
      await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
    }
  });
}

test("checked deployments are stopped one by one, and every one that did not stop says why", async () => {
  renderPage();
  const user = userEvent.setup();
  await screen.findByText("svc-25");
  await user.click(checkbox("svc-25"));
  // The keyboard checks a row too.
  checkbox("svc-23").focus();
  await user.keyboard(" ");
  await user.click(checkbox("svc-24"));
  const bar = screen.getByRole("group", { name: batch.aria });
  within(bar).getByText(tt("deployments:batch.selected", { count: 3 }));

  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  await screen.findByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 3 }) });
  // Escape leaves without stopping anything; the selection stays.
  await user.keyboard("{Escape}");
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
  assert.equal(sent.length, 0);

  answers["POST /api/v1/deployments/23/stop"] = gone;
  answers["POST /api/v1/deployments/24/stop"] = deleting;
  answers["POST /api/v1/deployments/25/stop"] = { status: 200, body: { status: "stopping" } };
  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 3 }) });
  within(dialog).getByText(batch.stop.body);
  // The confirmation names every target with the state the list shows.
  // The served name tells apart two deployments of one display name.
  assert.deepEqual(targetsOf(dialog).map((item) => item.textContent), [23, 24, 25].map((id) => `svc-${id}api-${id}` + tt("common:states.running")));
  assert.ok(targetsOf(dialog).every((item) => !item.hasAttribute("data-in-use")), "only a delete marks the ones in use");
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.stop.action", { count: 3 }) }));

  const results = await screen.findByRole("dialog", { name: batch.stop.result });
  // One order per deployment, the drawer's own, in id order.
  assert.deepEqual(sent, [23, 24, 25].map((id) => ({ method: "POST", path: `/api/v1/deployments/${id}/stop` })));
  within(results).getByText(tt("deployments:batch.summary", { done: 1, skipped: 0, notFound: 1, failed: 1 }));
  const failed = within(results).getByRole("list", { name: batch.failedList });
  assert.equal(within(failed).getAllByRole("listitem").length, 1, "a deployment already gone is not a failure");
  within(failed).getByText("svc-24");
  within(failed).getByText("api-24");
  within(failed).getByText(tt("common:apiError.DEPLOYMENT_DELETING"));
  // The selection went with the orders.
  assert.ok(screen.queryByRole("group", { name: batch.aria }) === null, "the selection is cleared");
  await user.keyboard("{Escape}");
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the results closed"));
});

test("an expired session stops further orders and reports the authentication error for each affected deployment", async (t) => {
  t.after(notifySessionAuthenticated);
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-24", "svc-23"]);
  answers["POST /api/v1/deployments/23/stop"] = { status: 401, body: { error: "authentication required", code: "AUTHENTICATION_REQUIRED" } };
  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 3 }) });
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.stop.action", { count: 3 }) }));

  const results = await screen.findByRole("dialog", { name: batch.stop.result });
  assert.deepEqual(sent, [{ method: "POST", path: "/api/v1/deployments/23/stop" }]);
  within(results).getByText(tt("deployments:batch.summary", { done: 0, skipped: 0, notFound: 0, failed: 3 }));
  const failed = within(results).getByRole("list", { name: batch.failedList });
  assert.deepEqual(within(failed).getAllByRole("listitem").map((item) => item.textContent),
    [23, 24, 25].map((id) => `svc-${id}api-${id}` + tt("common:apiError.AUTHENTICATION_REQUIRED")));
});

test("a restart sends the strategy chosen, and a batch that all went through only says so", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-24"]);
  await user.click(within(bar).getByRole("button", { name: batch.restart.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.restart.confirm", { count: 2 }) });
  // Rolling is the default, as for one deployment.
  within(dialog).getByText(tt("deployments:detail.restart.rollingDescription"));
  await user.click(within(dialog).getByRole("radio", { name: tt("deployments:detail.restart.strategyAll") }));
  within(dialog).getByText(tt("deployments:detail.restart.confirmDescription"));
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.restart.action", { count: 2 }) }));

  await screen.findByText(tt("deployments:batch.summary", { done: 2, skipped: 0, notFound: 0, failed: 0 }));
  assert.deepEqual(sent, [24, 25].map((id) => ({ method: "POST", path: `/api/v1/deployments/${id}/restart`, body: { strategy: "all" } })));
  assert.ok(screen.queryByRole("dialog", { name: batch.restart.result }) === null, "nothing failed, so no results to read");
});

test("a refusal carries its params into the reason, as for one deployment", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25"]);
  answers["POST /api/v1/deployments/25/restart"] = { status: 409, body: { error: "only an active deployment can be restarted", code: "DEPLOYMENT_NOT_ACTIVE", params: { state: "stopped" } } };
  await user.click(within(bar).getByRole("button", { name: batch.restart.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.restart.confirm", { count: 1 }) });
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.restart.action", { count: 1 }) }));
  const results = await screen.findByRole("dialog", { name: batch.restart.result });
  within(results).getByText(tt("common:apiError.DEPLOYMENT_NOT_ACTIVE", { state: "stopped" }));
  assert.deepEqual(sent[0].body, { strategy: "rolling" });
});

test("start and delete send the drawer's orders, and a forced delete says so on its button", async () => {
  renderPage();
  const user = userEvent.setup();
  let bar = await select(user, ["svc-22"]);
  await user.click(within(bar).getByRole("button", { name: batch.start.button }));
  let dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.start.confirm", { count: 1 }) });
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.start.action", { count: 1 }) }));
  await screen.findByText(tt("deployments:batch.summary", { done: 1, skipped: 0, notFound: 0, failed: 0 }));
  assert.deepEqual(sent, [{ method: "POST", path: "/api/v1/deployments/22/start" }]);

  sent = [];
  answers["DELETE /api/v1/deployments/24?force=true"] = { status: 200, body: { status: "deleted" } };
  answers["DELETE /api/v1/deployments/25?force=true"] = { status: 200, body: { status: "deleted" } };
  bar = await select(user, ["svc-25", "svc-24"]);
  await user.click(within(bar).getByRole("button", { name: batch.delete.button }));
  dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.delete.confirm", { count: 2 }) });
  within(dialog).getByText(tt("deployments:delete.description"));
  await user.click(within(dialog).getByRole("checkbox", { name: tt("deployments:delete.force") }));
  within(dialog).getByText(tt("deployments:delete.forceWarning"));
  await user.type(within(dialog).getByRole("textbox", { name: typeToConfirm }), "delete");
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.delete.forceAction", { count: 2 }) }));
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
  assert.deepEqual(sent, [24, 25].map((id) => ({ method: "DELETE", path: `/api/v1/deployments/${id}?force=true` })));
});

test("while the orders are under way the confirmation cannot be sent again or left", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-24"]);
  let answer = () => {};
  hold = new Promise((resolve) => { answer = resolve; });
  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 2 }) });
  const confirm = within(dialog).getByRole("button", { name: tt("deployments:batch.stop.action", { count: 2 }) });
  await user.click(confirm);
  await waitFor(() => assert.equal(sent.length, 1));
  within(dialog).getByText(tt("deployments:batch.progress", { done: 0, total: 2 }));
  assert.ok((confirm as HTMLButtonElement).disabled, "the pending confirmation is disabled");
  assert.ok((within(dialog).getByRole("button", { name: tt("deployments:delete.cancel") }) as HTMLButtonElement).disabled, "and so is leaving it");
  await user.keyboard("{Escape}");
  assert.ok(screen.getByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 2 }) }), "Escape does not leave it either");
  await act(async () => { confirm.click(); });
  assert.equal(sent.length, 1, "a second click sends nothing");
  await act(async () => { answer(); });
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
  assert.equal(sent.length, 2);
});

test("a start goes only to the stopped deployments; the rest are skipped with their reason", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-22", "svc-21", "svc-20"]);
  await user.click(within(bar).getByRole("button", { name: batch.start.button }));
  // The drawer offers Start to a stopped deployment only.
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.start.confirm", { count: 1 }) });
  assert.deepEqual(targetsOf(dialog).map((item) => item.textContent), ["svc-22api-22" + tt("common:states.stopped")]);
  const skippedList = within(dialog).getByRole("list", { name: tt("deployments:batch.skipped", { count: 3 }) });
  assert.deepEqual(within(skippedList).getAllByRole("listitem").map((item) => item.textContent), [
    "svc-20api-20" + batch.skip.deleting,
    "svc-21api-21" + batch.skip.notStopped,
    "svc-25api-25" + batch.skip.notStopped,
  ]);
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.start.action", { count: 1 }) }));
  await screen.findByText(tt("deployments:batch.summary", { done: 1, skipped: 3, notFound: 0, failed: 0 }));
  assert.deepEqual(sent, [{ method: "POST", path: "/api/v1/deployments/22/start" }], "a skipped deployment is sent nothing");
});

test("a stop with nothing to stop says so and sends nothing", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-22", "svc-20"]);
  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  const dialog = await screen.findByRole("dialog", { name: batch.none });
  const skippedList = within(dialog).getByRole("list", { name: tt("deployments:batch.skipped", { count: 2 }) });
  assert.deepEqual(within(skippedList).getAllByRole("listitem").map((item) => item.textContent), ["svc-20api-20" + batch.skip.deleting, "svc-22api-22" + batch.skip.stopped]);
  assert.ok(within(dialog).queryByRole("list", { name: batch.targets }) === null, "no target list when there is nothing to stop");
  const confirm = within(dialog).getByRole("button", { name: tt("deployments:batch.stop.action", { count: 0 }) });
  assert.ok((confirm as HTMLButtonElement).disabled, "the stop cannot be sent");
  await act(async () => { confirm.click(); });
  assert.equal(sent.length, 0);
});

test("another page clears the selection", async () => {
  renderPage();
  const user = userEvent.setup();
  await select(user, ["svc-25"]);
  await user.click(screen.getByRole("button", { name: tt("common:resourceTable.nextPage") }));
  await screen.findByText("svc-5");
  assert.ok(screen.queryByRole("group", { name: batch.aria }) === null, "the selection is cleared");
});

test("a delete puts the deployments still in use first, says how many, and waits for the word typed", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-22", "svc-21", "svc-20", "svc-19"]);
  await user.click(within(bar).getByRole("button", { name: batch.delete.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.delete.confirm", { count: 5 }) });

  // Asleep and running are in use; failed, stopped and being deleted serve nothing.
  within(dialog).getByText(tt("deployments:batch.delete.inUse", { count: 2 }));
  const items = targetsOf(dialog);
  assert.deepEqual(items.map((item) => item.textContent), [
    "svc-19api-19" + tt("common:states.asleep"),
    "svc-25api-25" + tt("common:states.running"),
    "svc-20api-20" + tt("common:states.deleting"),
    "svc-21api-21" + tt("common:states.failed"),
    "svc-22api-22" + tt("common:states.stopped"),
  ]);
  assert.deepEqual(items.map((item) => item.hasAttribute("data-in-use")), [true, true, false, false, false]);

  // Nothing goes until the word is typed as shown.
  const confirm = within(dialog).getByRole("button", { name: tt("deployments:batch.delete.action", { count: 5 }) });
  const word = within(dialog).getByRole("textbox", { name: typeToConfirm });
  assert.ok((confirm as HTMLButtonElement).disabled, "the delete waits for the word");
  await user.type(word, "Delete{Enter}");
  assert.ok((confirm as HTMLButtonElement).disabled, "another spelling does not count");
  assert.equal(sent.length, 0, "Enter sends nothing before the word matches");
  await user.clear(word);
  await user.type(word, "delete");
  assert.ok(!(confirm as HTMLButtonElement).disabled, "the word typed opens the delete");
  await user.keyboard("{Enter}");
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
  // The orders still go in id order, whatever the list shows first.
  assert.deepEqual(sent, [19, 20, 21, 22, 25].map((id) => ({ method: "DELETE", path: `/api/v1/deployments/${id}` })));
});

test("a delete opened again asks for the word again", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-22"]);
  await user.click(within(bar).getByRole("button", { name: batch.delete.button }));
  let dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.delete.confirm", { count: 1 }) });
  assert.ok(within(dialog).queryByText(tt("deployments:batch.delete.inUse", { count: 1 })) === null, "a stopped deployment is not in use, so no warning");
  await user.type(within(dialog).getByRole("textbox", { name: typeToConfirm }), "delete");
  await user.keyboard("{Escape}");
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
  await user.click(within(bar).getByRole("button", { name: batch.delete.button }));
  dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.delete.confirm", { count: 1 }) });
  assert.equal((within(dialog).getByRole("textbox", { name: typeToConfirm }) as HTMLInputElement).value, "");
  assert.ok((within(dialog).getByRole("button", { name: tt("deployments:batch.delete.action", { count: 1 }) }) as HTMLButtonElement).disabled);
  assert.equal(sent.length, 0);
});

// listRefresh makes the list poll again, as the page does when it becomes
// visible, and serves it rows from then on.
async function listRefresh(rows: DeploymentListItem[]) {
  api.deploymentsPage = async (query: ListQuery): Promise<DeploymentPage> => ({ node_options: [], items: rows.slice(0, query.page_size), page: query.page, page_size: query.page_size, total: rows.length });
  await act(async () => { document.dispatchEvent(new dom.window.Event("visibilitychange")); });
}

test("what was confirmed is what runs and shows, whatever the list refreshes to meanwhile", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-24"]);
  let answer = () => {};
  hold = new Promise((resolve) => { answer = resolve; });
  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 2 }) });
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.stop.action", { count: 2 }) }));
  await waitFor(() => assert.equal(sent.length, 1));
  // The list reports the first one stopped while the batch runs.
  await listRefresh(fleet.map((row) => row.id === 24 ? { ...row, ...states[22] } : row));
  await waitFor(() => assert.ok(screen.queryByText(tt("deployments:batch.progress", { done: 0, total: 2 })) !== null, "the total stays the two confirmed"));
  assert.ok(screen.queryByRole("list", { name: tt("deployments:batch.skipped", { count: 1 }) }) === null, "nothing confirmed turns skipped");
  assert.ok(screen.getByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 2 }) }), "the title keeps the count confirmed");
  await act(async () => { answer(); });
  await waitFor(() => assert.ok(screen.queryByRole("dialog") === null, "the confirmation closed"));
  assert.deepEqual(sent.map(({ path }) => path), ["/api/v1/deployments/24/stop", "/api/v1/deployments/25/stop"]);
});

test("checking another deployment after a refresh keeps the off-page selection and skips its order", async () => {
  renderPage();
  const user = userEvent.setup();
  const bar = await select(user, ["svc-25", "svc-6"]);
  // A new deployment pushes svc-6 onto the next page.
  await listRefresh([{ ...fleet[0], id: 26, name: "svc-26", served_name: "api-26" }, ...fleet]);
  await screen.findByText("svc-26");
  await user.click(checkbox("svc-26"));
  within(bar).getByText(tt("deployments:batch.selected", { count: 3 }));
  await user.click(within(bar).getByRole("button", { name: batch.stop.button }));
  const dialog = await screen.findByRole("dialog", { name: tt("deployments:batch.stop.confirm", { count: 2 }) });
  const skippedList = within(dialog).getByRole("list", { name: tt("deployments:batch.skipped", { count: 1 }) });
  assert.deepEqual(within(skippedList).getAllByRole("listitem").map((item) => item.textContent), ["svc-6api-6" + batch.skip.notOnPage]);
  await user.click(within(dialog).getByRole("button", { name: tt("deployments:batch.stop.action", { count: 2 }) }));
  await screen.findByText(tt("deployments:batch.summary", { done: 2, skipped: 1, notFound: 0, failed: 0 }));
  assert.deepEqual(sent.map(({ path }) => path), ["/api/v1/deployments/25/stop", "/api/v1/deployments/26/stop"]);
});
