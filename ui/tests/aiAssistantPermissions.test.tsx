// The assistant's permission modes and held changes: the mode the user picks
// goes with every ask, changes the answer proposes wait on a card, and
// "Run these changes" sends exactly those back as a confirmation.
import { dom, pendingFrameCount, createI18n } from "./helpers/dom.ts";
import assert from "node:assert/strict";
import { afterEach, beforeEach, test as nodeTest } from "node:test";
import React from "react";
import { I18nextProvider } from "react-i18next";

for (const name of ["KeyboardEvent", "Document", "AbortController", "AbortSignal"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
// The Zeron select under the mode picker needs the Web Animations API and a box per option, as in zeronSelect.test.tsx.
if (!("getAnimations" in dom.window.Element.prototype)) {
  Object.defineProperty(dom.window.Element.prototype, "getAnimations", { configurable: true, value: () => [] });
}
const proto = dom.window.HTMLElement.prototype;
const hasBox = (el: HTMLElement) => el.hasAttribute("data-proximity-index");
const indexOf = (el: HTMLElement) => Number(el.getAttribute("data-proximity-index"));
Object.defineProperties(proto, {
  offsetTop: { configurable: true, get() { return hasBox(this) ? indexOf(this) * 32 : 0; } },
  offsetLeft: { configurable: true, get() { return 0; } },
  offsetHeight: { configurable: true, get() { return hasBox(this) ? 32 : 0; } },
  offsetWidth: { configurable: true, get() { return hasBox(this) ? 200 : 0; } },
  offsetParent: { configurable: true, get() { return hasBox(this) ? this.parentElement : null; } },
});
Object.defineProperty(globalThis, "FileReader", { value: dom.window.FileReader, configurable: true });
const realStorage = dom.window.localStorage;
Object.defineProperty(globalThis, "localStorage", { value: realStorage, configurable: true, writable: true });

const { i18n, locale } = await createI18n(["common", "ai", "apikeys"], "en");
const { cleanup, fireEvent, render, screen, waitFor, within } = await import("@testing-library/react");
const { default: userEvent } = await import("@testing-library/user-event");
const { resetAnimationFrameScheduler } = await import("@base-ui/utils/useAnimationFrame");
const { default: AssistantPanel } = await import("../src/assistant/AssistantPanel.tsx");
const { AssistantProvider } = await import("../src/assistant/AssistantContext.tsx");
const { memoryThreadDB } = await import("../src/assistant/threads.ts");
const { stepDetail } = await import("../src/components/AIAssistantParts.tsx");
const { APIError, apiErrorText } = await import("../src/apiError.ts");
type ThreadDB = import("../src/assistant/threads.ts").ThreadDB;

const panel = locale.ai.panel as Record<string, string>;
const mode = locale.ai.mode as Record<string, any>;
const change = locale.ai.change as Record<string, any>;
const originalFetch = globalThis.fetch;
beforeEach(() => {
  resetAnimationFrameScheduler();
  realStorage.clear();
});
afterEach(() => {
  cleanup();
  resetAnimationFrameScheduler();
  globalThis.fetch = originalFetch;
  Object.defineProperty(globalThis, "localStorage", { value: realStorage, configurable: true, writable: true });
});
// framer-motion's frame loop is process-wide: let each test's animations finish.
const test = (name: string, fn: () => unknown) => nodeTest(name, async () => {
  try { await fn(); } finally { await waitFor(() => assert.equal(pendingFrameCount(), 0)); }
});

const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });
const frame = (event: string, data: unknown) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`;
const sse = (...frames: string[]) => new Response(frames.join(""), { status: 200, headers: { "Content-Type": "text/event-stream" } });
const done = { calls: 1, usage: { prompt_tokens: 10, completion_tokens: 2 }, first_text_ms: 5, total_ms: 9 };

const MODES = ["read_only", "confirm", "auto_recoverable", "auto_all"];
const available = { available: true, image_input: false, permission_modes: MODES, default_permission_mode: "confirm" };

const stop = { id: 1, method: "POST", path: "/api/v1/deployments/3/stop", effect: "recoverable", reason: "Free the GPUs before redeploying" };
const remove = { id: 2, method: "DELETE", path: "/api/v1/models/9", effect: "irreversible", reason: "Unused copy", body: { force: true } };
const heldAnswer = (...held: object[]) => sse(
  ...held.map((h) => frame("action", h)),
  frame("text", { delta: "I can stop it." }),
  frame("done", done),
);

// fakeServer answers what the panel calls, as the server does, recording every ask.
function fakeServer(answer: (body: Record<string, any>, n: number) => Response, availability: object | null = available) {
  const asked: Record<string, any>[] = [];
  globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (url === "/api/v1/auth/me") return json({ id: 7, username: "alice", role: "admin" });
    if (url === "/api/v1/ai/available") return availability ? json(availability) : json({ error: "no" }, 500);
    if (url === "/api/v1/ai/ask") {
      const body = JSON.parse(String(init?.body));
      asked.push(body);
      return answer(body, asked.length);
    }
    return json({ error: `unexpected ${url}` }, 500);
  }) as typeof fetch;
  return asked;
}

function shell(threadDB: ThreadDB = memoryThreadDB()) {
  render(<I18nextProvider i18n={i18n}><AssistantProvider threadDB={threadDB}><AssistantPanel /></AssistantProvider></I18nextProvider>);
  fireEvent.keyDown(window, { key: "i", ctrlKey: true });
  return threadDB;
}

const question = () => screen.getByRole("textbox", { name: panel.input });
async function ask(text: string) {
  fireEvent.change(question(), { target: { value: text } });
  fireEvent.click(screen.getByRole("button", { name: panel.send }));
}
const picker = () => screen.getByRole("combobox", { name: mode.label });
async function pickMode(label: string) {
  const user = userEvent.setup();
  await user.click(picker());
  await user.click(await screen.findByRole("option", { name: label }));
  await waitFor(() => assert.equal(picker().textContent, label));
  // The popup stays up briefly to acknowledge the choice; the next pick waits for it to go.
  await waitFor(() => assert.equal(picker().getAttribute("aria-expanded"), "false"));
}
const card = () => screen.getByRole("region", { name: /waiting for your confirmation/ });
const run = () => within(card()).getByRole("button", { name: change.run }) as HTMLButtonElement;
const dismiss = () => within(card()).getByRole("button", { name: change.dismiss }) as HTMLButtonElement;

test("the mode picker offers the server's modes, starts on its default, and describes the one in force", async () => {
  fakeServer(() => sse(frame("done", done)));
  shell();
  await waitFor(() => assert.equal(picker().textContent, mode.confirm.label));
  assert.ok(screen.getByText(mode.confirm.hint));
  await userEvent.setup().click(picker());
  const options = (await screen.findAllByRole("option")).map((o) => o.textContent);
  assert.deepEqual(options, [mode.read_only.label, mode.confirm.label, mode.auto_recoverable.label, mode.auto_all.label]);
});

test("the widest mode is styled as a warning", async () => {
  fakeServer(() => sse(frame("done", done)));
  shell();
  await waitFor(() => assert.ok(picker()));
  await pickMode(mode.auto_all.label);
  const hint = screen.getByText(mode.auto_all.hint);
  assert.match(hint.className, /text-fg-warning/);
  await pickMode(mode.confirm.label);
  assert.doesNotMatch(screen.getByText(mode.confirm.hint).className, /text-fg-warning/);
});

test("the chosen mode is sent on every ask, kept in this browser and restored in the next page", async () => {
  const asked = fakeServer((_, n) => sse(frame("text", { delta: `answer ${n}` }), frame("done", done)));
  shell();
  await waitFor(() => assert.ok(picker()));
  await pickMode(mode.auto_recoverable.label);
  assert.equal(realStorage.getItem("gpuworks.assistant.permissionMode"), "auto_recoverable");
  await ask("first");
  await screen.findByText("answer 1");
  await ask("second");
  await screen.findByText("answer 2");
  assert.deepEqual(asked.map((b) => b.permission_mode), ["auto_recoverable", "auto_recoverable"]);

  cleanup();
  shell();
  await waitFor(() => assert.equal(picker().textContent, mode.auto_recoverable.label));
});

test("a retry asks under the mode now in force", async () => {
  const asked = fakeServer((_, n) => (n === 1 ? sse(frame("error", { error: "boom" })) : sse(frame("text", { delta: "fine" }), frame("done", done))));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("why?");
  fireEvent.click(await screen.findByRole("button", { name: locale.ai.retry }));
  await screen.findByText("fine");
  assert.deepEqual(asked.map((b) => b.permission_mode), ["confirm", "confirm"]);
});

test("a task started before the modes are known waits for them and still carries the mode", async () => {
  const asked = fakeServer(() => sse(frame("text", { delta: "ok" }), frame("done", done)));
  realStorage.setItem("gpuworks.assistant.permissionMode", "read_only");
  shell();
  await ask("hello");
  await screen.findByText("ok");
  assert.equal(asked[0].permission_mode, "read_only");
});

test("a server without modes shows no picker and asks without a mode", async () => {
  const asked = fakeServer(() => sse(frame("text", { delta: "ok" }), frame("done", done)), { available: true, image_input: false });
  shell();
  await ask("hello");
  await screen.findByText("ok");
  assert.equal(screen.queryByRole("combobox", { name: mode.label }), null);
  assert.equal("permission_mode" in asked[0], false);
});

test("a browser that refuses storage still gets the default mode and a working picker", async () => {
  const refused = { getItem() { throw new Error("denied"); }, setItem() { throw new Error("denied"); } };
  Object.defineProperty(globalThis, "localStorage", { value: refused, configurable: true, writable: true });
  const asked = fakeServer(() => sse(frame("text", { delta: "ok" }), frame("done", done)));
  shell();
  await waitFor(() => assert.equal(picker().textContent, mode.confirm.label));
  await pickMode(mode.read_only.label);
  await ask("hello");
  await screen.findByText("ok");
  assert.equal(asked[0].permission_mode, "read_only");
});

test("a remembered mode the server no longer offers falls back to its default", async () => {
  realStorage.setItem("gpuworks.assistant.permissionMode", "yolo");
  const asked = fakeServer(() => sse(frame("text", { delta: "ok" }), frame("done", done)));
  shell();
  await waitFor(() => assert.equal(picker().textContent, mode.confirm.label));
  await ask("hello");
  await screen.findByText("ok");
  assert.equal(asked[0].permission_mode, "confirm");
});

test("held changes show on a card only once the answer is done, none of them run", async () => {
  let ctrl!: ReadableStreamDefaultController<Uint8Array>;
  const enc = new TextEncoder();
  const body = new ReadableStream<Uint8Array>({ start(c) { ctrl = c; } });
  fakeServer(() => new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream" } }));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop deployment 3 and delete model 9");
  ctrl.enqueue(enc.encode(frame("action", stop) + frame("action", remove) + frame("text", { delta: "Two changes are ready." })));
  await screen.findByText(/Two changes are ready\./);
  assert.equal(screen.queryByRole("region", { name: /waiting for your confirmation/ }), null);
  ctrl.enqueue(enc.encode(frame("done", done)));
  ctrl.close();
  await waitFor(() => assert.ok(card()));
  const c = within(card());
  assert.ok(c.getByText("2 changes waiting for your confirmation"));
  assert.ok(c.getByText(change.notRun));
  const rows = c.getAllByRole("listitem");
  assert.equal(rows.length, 2);
  assert.ok(within(rows[0]).getByText("POST /api/v1/deployments/3/stop"));
  assert.ok(within(rows[0]).getByText(change.effect.recoverable));
  assert.ok(within(rows[0]).getByText("Free the GPUs before redeploying"));
  assert.equal(within(rows[0]).queryByText(change.body), null, "a change without a body has nothing to unfold");
  assert.ok(within(rows[1]).getByText("DELETE /api/v1/models/9"));
  assert.equal(within(rows[1]).getByText(change.effect.irreversible).closest("[data-status]")?.getAttribute("data-status"), "danger");
  assert.equal(within(rows[0]).getByText(change.effect.recoverable).closest("[data-status]")?.getAttribute("data-status"), "info");
  // The body is folded away until asked for.
  assert.match(within(rows[1]).getByText(/"force": true/).textContent ?? "", /"force": true/);
  assert.equal(within(rows[1]).getByText(change.body).closest("details")?.hasAttribute("open"), false);
  assert.equal(run().disabled, false);
  assert.equal(dismiss().disabled, false);
});

test("Run sends exactly the held changes with the mode and the thread, and the card shows it was confirmed", async () => {
  const asked = fakeServer((body) => (body.confirm_actions
    ? sse(frame("step", { id: 0, tool: "change_api", args: JSON.stringify({ method: "POST", path: stop.path, reason: stop.reason }), status: "done", ms: 40 }), frame("text", { delta: "Stopped." }), frame("done", done))
    : heldAnswer(stop, remove)));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  fireEvent.click(run());
  await screen.findByText("Stopped.");
  assert.equal(asked.length, 2);
  assert.deepEqual(asked[1], {
    task: "ask", locale: "en", permission_mode: "confirm",
    confirm_actions: [
      { method: "POST", path: "/api/v1/deployments/3/stop", reason: "Free the GPUs before redeploying" },
      { method: "DELETE", path: "/api/v1/models/9", body: { force: true }, reason: "Unused copy" },
    ],
    history: [{ role: "user", content: "stop it" }, { role: "assistant", content: "I can stop it." }],
  });
  // The user's side of that turn is a line, not an empty bubble; the executed change reads as METHOD path.
  assert.ok(screen.getByText("Confirmed 2 changes"));
  assert.ok(screen.getByText("POST /api/v1/deployments/3/stop", { selector: "span" }));
  assert.ok(screen.getByText(change.confirmed));
  assert.equal(run().disabled, true);
  assert.equal(dismiss().disabled, true);
  assert.equal(asked.length, 2, "a confirmed card sends nothing more");
});

test("Run is reachable and operable from the keyboard", async () => {
  const asked = fakeServer((body) => (body.confirm_actions ? sse(frame("text", { delta: "Done." }), frame("done", done)) : heldAnswer(stop)));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  const user = userEvent.setup();
  run().focus();
  assert.equal(document.activeElement, run());
  await user.keyboard("{Enter}");
  await screen.findByText("Done.");
  assert.equal(asked[1].confirm_actions.length, 1);

  // And Dismiss, by Space, on a fresh card.
  fireEvent.click(screen.getByRole("button", { name: panel.newThread }));
  await ask("again");
  await waitFor(() => assert.ok(card()));
  dismiss().focus();
  await user.keyboard(" ");
  await waitFor(() => assert.ok(screen.getByText(change.dismissed)));
  assert.equal(asked.length, 3, "dismissing sent nothing");
});

test("Dismiss sends nothing, disables the card, and is remembered with the thread", async () => {
  const asked = fakeServer(() => heldAnswer(stop));
  const db = shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  fireEvent.click(dismiss());
  assert.ok(await screen.findByText(change.dismissed));
  assert.equal(run().disabled, true);
  assert.equal(dismiss().disabled, true);
  assert.equal(asked.length, 1);
  await waitFor(async () => {
    const [thread] = await db.list(7);
    assert.equal(thread.turns[0].heldState, "dismissed");
    assert.equal(thread.turns[0].held?.length, 1);
  });

  // Reopened later, the card is still there, still dismissed.
  fireEvent.click(screen.getByRole("button", { name: panel.newThread }));
  fireEvent.click(screen.getByRole("button", { name: panel.history }));
  const list = await screen.findByRole("list", { name: panel.history });
  fireEvent.click(within(list).getByRole("button", { name: /^stop it/ }));
  assert.ok(await screen.findByText(change.dismissed));
  assert.ok(card());
  assert.equal(run().disabled, true);
});

test("a card kept before it was confirmed is still actionable after the thread is reopened", async () => {
  const db = memoryThreadDB();
  await db.put({ id: "kept", userID: 7, title: "stop it", createdAt: 1, updatedAt: 1, turns: [
    { task: "ask", question: "stop it", status: "done", text: "I can stop it.", reasoning: "", steps: [], held: [stop as never], done },
  ] });
  const asked = fakeServer(() => sse(frame("text", { delta: "Stopped." }), frame("done", done)));
  shell(db);
  fireEvent.click(await screen.findByRole("button", { name: panel.history }));
  fireEvent.click(await screen.findByRole("button", { name: /^stop it/ }));
  await waitFor(() => assert.ok(card()));
  await waitFor(() => assert.equal(run().disabled, false));
  fireEvent.click(run());
  await screen.findByText("Stopped.");
  assert.equal(asked[0].confirm_actions[0].path, "/api/v1/deployments/3/stop");
  assert.deepEqual(asked[0].history, [{ role: "user", content: "stop it" }, { role: "assistant", content: "I can stop it." }]);
});

test("with the mode on never change anything Run is disabled and says why, until another mode is picked", async () => {
  const asked = fakeServer(() => heldAnswer(stop));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  await pickMode(mode.read_only.label);
  assert.equal(run().disabled, true);
  assert.ok(within(card()).getByText(change.readOnly));
  assert.equal(run().getAttribute("aria-describedby"), within(card()).getByText(change.readOnly).id);
  fireEvent.click(run());
  assert.equal(asked.length, 1);
  assert.equal(dismiss().disabled, false, "the card can still be dismissed");

  await pickMode(mode.confirm.label);
  assert.equal(run().disabled, false);
  assert.equal(within(card()).queryByText(change.readOnly), null);
});

test("an irreversible change makes Run a destructive action; recoverable ones keep it primary", async () => {
  fakeServer(() => heldAnswer(stop, remove));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("clean up");
  await waitFor(() => assert.ok(card()));
  assert.match(run().className, /destructive/);
  cleanup();

  fakeServer(() => heldAnswer(stop));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  assert.doesNotMatch(run().className, /destructive/);
});

test("a newer message replaces the held changes: the card can no longer run", async () => {
  const asked = fakeServer((_, n) => (n === 1 ? heldAnswer(stop) : sse(frame("text", { delta: "Sure." }), frame("done", done))));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  await ask("actually, what is on node 2?");
  await screen.findByText("Sure.");
  assert.equal(run().disabled, true);
  assert.equal(dismiss().disabled, true);
  assert.ok(within(card()).getByText(change.superseded));
  assert.equal(asked.length, 2);
});

test("a refused confirmation is explained in the user's words and can be retried", async () => {
  fakeServer((body) => (body.confirm_actions ? json({ error: "read_only", code: "AI_CONFIRM_ACTIONS_INVALID", params: { reason: "too_many", limit: 5 } }, 400) : heldAnswer(stop)));
  shell();
  await waitFor(() => assert.ok(picker()));
  await ask("stop it");
  await waitFor(() => assert.ok(card()));
  fireEvent.click(run());
  assert.ok(await screen.findByText(/at most 5 changes can run at once/));
  assert.ok(screen.getByRole("button", { name: locale.ai.retry }));
});

test("change steps read as METHOD path, not raw JSON", () => {
  assert.equal(stepDetail("change_api", JSON.stringify({ method: "PATCH", path: "/api/v1/deployments/3", body: { replicas: 2 }, reason: "scale" })), "PATCH /api/v1/deployments/3");
  assert.equal(stepDetail("change_api", "{not json"), "{not json");
});

test("the new product errors have their own words", async () => {
  const t = (key: string, options: Record<string, unknown>) => i18n.t(key, options) as string;
  const text = (code: string, params: Record<string, unknown>) => apiErrorText(t, new APIError(code, params, "fallback", 400));
  assert.equal(text("AI_PERMISSION_MODE_INVALID", { mode: "yolo" }), 'Unknown permission mode "yolo".');
  assert.match(text("AI_CONFIRM_ACTIONS_INVALID", { reason: "read_only" }), /never change anything/);
  assert.match(text("AI_CONFIRM_ACTIONS_INVALID", { reason: "too_many", limit: 5 }), /at most 5 changes/);
  for (const reason of ["method", "path", "body"]) assert.doesNotMatch(text("AI_CONFIRM_ACTIONS_INVALID", { reason }), /{{|aiConfirmReason/);
  assert.match(text("PLATFORM_TOKEN_RECOVERABLE_ONLY", { scope: "recoverable", effect: "irreversible" }), /Recoverable changes.*cannot be undone/);
  const zh = (await createI18n(["common", "ai", "apikeys"], "zh")).i18n;
  const zhText = (code: string, params: Record<string, unknown>) => apiErrorText((key, options) => zh.t(key, options) as string, new APIError(code, params, "fallback", 400));
  assert.match(zhText("AI_CONFIRM_ACTIONS_INVALID", { reason: "too_many", limit: 5 }), /一次最多执行 5 项/);
  assert.match(zhText("PLATFORM_TOKEN_RECOVERABLE_ONLY", { scope: "recoverable", effect: "irreversible" }), /可恢复操作.*无法撤销/);
  assert.match(zhText("AI_PERMISSION_MODE_INVALID", { mode: "yolo" }), /yolo/);
});
