import assert from "node:assert/strict";
import { after, afterEach, test } from "node:test";
import React, { useState } from "react";
import { JSDOM } from "jsdom";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://localhost/" });
for (const name of ["window", "document", "navigator", "HTMLElement", "Element", "Node", "MutationObserver"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
const { act, cleanup, render, screen } = await import("@testing-library/react");
const { useEvents, useEventPayload } = await import("../src/api.ts");
const { getPlaygroundCatalog, streamChat } = await import("../src/pages/playground/api.ts");
const { terminalPreflight } = await import("../src/terminal.ts");
const { notifySessionExpired, notifySessionAuthenticated, subscribeSessionChanges } = await import("../src/session.ts");

class EventSourceFixture extends dom.window.EventTarget {
  static sources: EventSourceFixture[] = [];
  static OPEN = 1;
  static CLOSED = 2;
  readyState = 0;
  onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
  closeCount = 0;
  constructor(readonly url: string) {
    super();
    EventSourceFixture.sources.push(this);
  }
  close() { this.closeCount++; }
  emit(topic: string, payload: unknown) {
    if (this.closeCount) return;
    this.dispatchEvent(new dom.window.MessageEvent(topic, { data: JSON.stringify(payload) }));
  }
  fail() { this.onerror?.(); }
}
const originalFetch = globalThis.fetch;
const originalEventSource = globalThis.EventSource;
Object.defineProperty(globalThis, "EventSource", { configurable: true, writable: true, value: EventSourceFixture });
afterEach(() => {
  cleanup();
  globalThis.fetch = originalFetch;
  notifySessionAuthenticated();
  EventSourceFixture.sources = [];
});

function RefetchSubscriber() {
  const [count, setCount] = useState(0);
  useEvents("node", () => setCount((current) => current + 1));
  return <output aria-label="Refreshes">{count}</output>;
}
function PayloadSubscriber() {
  const [payload, setPayload] = useState("none");
  useEventPayload("node", (event) => setPayload(event.key || event.reason || "empty"));
  return <output aria-label="Node payload">{payload}</output>;
}
function Subscribers({ payload = true }: { payload?: boolean }) {
  return <><RefetchSubscriber />{payload && <PayloadSubscriber />}</>;
}
const text = (label: string) => screen.getByLabelText(label).textContent;
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

test("shared SSE subscriptions deliver topic payloads, close on expiry and restore both listeners without remounting", async () => {
  const view = render(<Subscribers />);
  assert.equal(EventSourceFixture.sources.length, 1);
  const first = EventSourceFixture.sources[0];
  assert.equal(first.url, "/api/v1/events");
  act(() => first.emit("deployment", { key: "unrelated" }));
  assert.equal(text("Refreshes"), "0");
  assert.equal(text("Node payload"), "none");
  act(() => first.emit("node", { key: "node-before-expiry" }));
  assert.equal(text("Refreshes"), "1");
  assert.equal(text("Node payload"), "node-before-expiry");
  act(() => { notifySessionExpired(); notifySessionExpired(); });
  assert.equal(first.closeCount, 1);
  act(() => first.emit("node", { key: "closed-source" }));
  assert.equal(text("Refreshes"), "1");
  assert.equal(text("Node payload"), "node-before-expiry");
  act(() => notifySessionAuthenticated());
  assert.equal(EventSourceFixture.sources.length, 2);
  const restored = EventSourceFixture.sources[1];
  assert.equal(text("Refreshes"), "2");
  assert.equal(text("Node payload"), "session-restored");
  act(() => restored.emit("node", { key: "node-after-login" }));
  assert.equal(text("Refreshes"), "3");
  assert.equal(text("Node payload"), "node-after-login");
  view.rerender(<Subscribers payload={false} />);
  assert.equal(restored.closeCount, 0);
  act(() => restored.emit("node", { key: "one-listener-remains" }));
  assert.equal(text("Refreshes"), "4");
  assert.equal(screen.queryByLabelText("Node payload"), null);
  view.unmount();
  assert.equal(first.closeCount, 1);
  assert.equal(restored.closeCount, 1);
  act(() => notifySessionAuthenticated());
  assert.equal(EventSourceFixture.sources.length, 2);
});

test("subscribers mounted after expiry wait for login before creating a source and receiving events", () => {
  notifySessionExpired();
  const view = render(<Subscribers />);
  assert.equal(EventSourceFixture.sources.length, 0);
  assert.equal(text("Refreshes"), "0");
  assert.equal(text("Node payload"), "none");
  act(() => notifySessionAuthenticated());
  assert.equal(EventSourceFixture.sources.length, 1);
  const source = EventSourceFixture.sources[0];
  assert.equal(text("Refreshes"), "1");
  assert.equal(text("Node payload"), "session-restored");
  act(() => source.emit("node", { key: "node-after-delayed-login" }));
  assert.equal(text("Refreshes"), "2");
  assert.equal(text("Node payload"), "node-after-delayed-login");
  view.unmount();
  assert.equal(source.closeCount, 1);
});

test("SSE error validates management auth once, preserves transport on network and 503, and deduplicates expiry", async () => {
  render(<Subscribers />);
  const source = EventSourceFixture.sources[0];
  let calls = 0;
  let finish: ((response: Response) => void) | undefined;
  globalThis.fetch = async (url, options) => {
    assert.equal(url, "/api/v1/auth/me");
    assert.equal(options?.credentials, "include");
    calls++;
    if (calls === 1) throw new Error("offline");
    if (calls === 2) return new Response(null, { status: 503 });
    return new Promise((resolve) => { finish = resolve; });
  };
  const changes: string[] = [];
  const stop = subscribeSessionChanges((change) => changes.push(change));
  try {
    await act(async () => { source.fail(); await settle(); });
    assert.equal(source.closeCount, 0);
    act(() => source.emit("node", { key: "after-network-error" }));
    assert.equal(text("Node payload"), "after-network-error");
    await act(async () => { source.fail(); await settle(); });
    assert.equal(source.closeCount, 0);
    act(() => source.emit("node", { key: "after-service-error" }));
    assert.equal(text("Node payload"), "after-service-error");
    assert.deepEqual(changes, []);
    act(() => { source.fail(); source.fail(); source.fail(); });
    assert.equal(calls, 3);
    await act(async () => {
      finish!(Response.json({ code: "AUTHENTICATION_REQUIRED", error: "Authentication is required" }, { status: 401 }));
      await settle();
    });
    assert.deepEqual(changes, ["expired"]);
    assert.equal(source.closeCount, 1);
    assert.equal(text("Refreshes"), "2");
    assert.equal(text("Node payload"), "after-service-error");
  } finally { stop(); }
});

test("Playground catalog and chat preserve sessions for upstream errors and report management auth expiry", async () => {
  const changes: string[] = [];
  const stop = subscribeSessionChanges((change) => changes.push(change));
  const output: string[] = [];
  const callbacks = { onContent: (delta: string) => output.push(delta), onReasoning() {}, onUsage() {}, onDelta() {} };
  const chat = () => streamChat("tiny-model", [{ role: "user", content: "hello" }], { enabled: {}, values: {}, extraJSON: "" }, [], callbacks, new AbortController().signal);
  const paths: string[] = [];
  let payload: unknown = { error: { message: "Upstream API key is invalid", code: "invalid_api_key" } };
  let status = 401;
  globalThis.fetch = async (url, options) => {
    paths.push(String(url));
    assert.equal(options?.credentials, "include");
    return Response.json(payload, { status });
  };
  try {
    await assert.rejects(getPlaygroundCatalog(), /Upstream API key is invalid/);
    await assert.rejects(chat(), /Upstream API key is invalid/);
    assert.deepEqual(changes, []);
    assert.deepEqual(output, []);
    status = 503;
    payload = { code: "AUTHENTICATION_REQUIRED", error: "Service unavailable" };
    await assert.rejects(chat(), /Service unavailable/);
    assert.deepEqual(changes, []);
    status = 401;
    payload = { code: "AUTHENTICATION_REQUIRED", error: "Management session expired" };
    await Promise.all([
      assert.rejects(getPlaygroundCatalog(), /Management session expired/),
      assert.rejects(chat(), /Management session expired/),
    ]);
    assert.deepEqual(changes, ["expired"]);
    assert.deepEqual(paths.slice(0, 2), ["/api/v1/playground/models", "/api/v1/playground/v1/chat/completions"]);
  } finally { stop(); }
});

test("terminal preflight propagates management expiry while retaining non-authentication failures", async () => {
  const changes: string[] = [];
  const stop = subscribeSessionChanges((change) => changes.push(change));
  let status = 403;
  let payload = { code: "ADMINISTRATOR_REQUIRED", error: "Administrator permission is required" };
  globalThis.fetch = async (url, options) => {
    assert.equal(url, "/api/v1/nodes/node%2Fone/terminal/settings");
    assert.equal(options?.credentials, "include");
    return Response.json(payload, { status });
  };
  try {
    await assert.rejects(terminalPreflight("node/one"), /Administrator permission/);
    assert.deepEqual(changes, []);
    status = 401;
    payload = { code: "AUTHENTICATION_REQUIRED", error: "Sign in again" };
    await assert.rejects(terminalPreflight("node/one"), /Sign in again/);
    assert.deepEqual(changes, ["expired"]);
  } finally { stop(); }
});

after(() => { globalThis.EventSource = originalEventSource; });

test("a new login switches active worker subscriptions without an intervening expiry, and worker failure keeps topics live", async (t) => {
  const { openChangeStream } = await import("../src/events/changeStream.ts");
  class WorkerFixture {
    static all: WorkerFixture[] = [];
    onopen: (() => void) | null = null;
  onerror: (() => void) | null = null;
    sent: { topics?: string[]; close?: boolean }[] = [];
    closed = false;
    port = {
      onmessage: null as ((event: { data: unknown }) => void) | null,
      postMessage: (msg: { topics?: string[]; close?: boolean }) => this.sent.push(msg),
      close: () => { this.closed = true; },
    };
    constructor(_url: URL, readonly options: { name: string }) { WorkerFixture.all.push(this); }
  }
  const original = Object.getOwnPropertyDescriptor(globalThis, "SharedWorker");
  Object.defineProperty(globalThis, "SharedWorker", { configurable: true, value: WorkerFixture });
  const intervals = new Map<number, () => void>();
  let nextTimer = 0;
  t.mock.method(window, "setInterval", (callback: () => void) => {
    intervals.set(++nextTimer, callback);
    return nextTimer;
  });
  t.mock.method(window, "clearInterval", (id: number) => intervals.delete(id));
  let errors = 0;
  const stream = openChangeStream(() => { errors++; });
  try {
    const seen: string[] = [];
    stream.addEventListener("node", event => seen.push((event as MessageEvent<string>).data));
    stream.addEventListener("deployment", event => seen.push((event as MessageEvent<string>).data));
    const first = WorkerFixture.all[0];
    assert.deepEqual(first.sent.at(-1), { topics: ["node", "deployment"] });
    assert.equal(intervals.size, 1);
    const messagesBeforeRenewal = first.sent.length;
    for (const renew of intervals.values()) renew();
    assert.equal(first.sent.length, messagesBeforeRenewal + 1);
    assert.deepEqual(first.sent.at(-1), { topics: ["node", "deployment"] });
    first.port.onmessage?.({ data: { topic: "node", data: "before" } });
    notifySessionAuthenticated();
    const current = WorkerFixture.all.at(-1)!;
    assert.ok(first.closed);
    assert.equal(intervals.size, 1);
    assert.notEqual(current.options.name, first.options.name);
    assert.deepEqual(current.sent.at(-1), { topics: ["node", "deployment"] });
    first.port.onmessage?.({ data: { topic: "node", data: "stale" } });
    current.port.onmessage?.({ data: { topic: "deployment", data: "after" } });
    current.port.onmessage?.({ data: { error: true, status: 401, code: "AUTHENTICATION_REQUIRED" } });
    assert.equal(errors, 1);
    window.dispatchEvent(new dom.window.Event("pagehide"));
    window.dispatchEvent(new dom.window.PageTransitionEvent("pageshow", { persisted: true }));
    const restored = WorkerFixture.all.at(-1)!;
    assert.deepEqual(restored.sent.at(-1), { topics: ["node", "deployment"], resume: true });
    restored.onerror?.();
    assert.equal(intervals.size, 0);
    EventSourceFixture.sources.at(-1)!.emit("node", { key: "native" });
    assert.deepEqual(seen, ["before", "after", '{"key":"native"}']);
    stream.close();
    notifySessionExpired();
    const waiting = render(<Subscribers />);
    const beforeLogin = WorkerFixture.all.length;
    try {
      act(() => notifySessionAuthenticated());
      assert.equal(WorkerFixture.all.length, beforeLogin + 1, "one worker connection for the restored page");
    } finally { waiting.unmount(); }
  } finally {
    stream.close();
    if (original) Object.defineProperty(globalThis, "SharedWorker", original);
    else Reflect.deleteProperty(globalThis, "SharedWorker");
  }
});

test("without a shared worker, a stream a refusal closed is reopened after a growing wait, retryNow reopens it at once, and state reaches the page", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.mock.method(Math, "random", () => 0.5);
  const { openChangeStream } = await import("../src/events/changeStream.ts");
  const original = Object.getOwnPropertyDescriptor(globalThis, "SharedWorker");
  Reflect.deleteProperty(globalThis, "SharedWorker");
  const states: string[] = [];
  let errors = 0;
  const stream = openChangeStream(() => { errors++; }, (state) => states.push(state));
  try {
    const seen: string[] = [];
    stream.addEventListener("node", (event) => seen.push((event as MessageEvent<string>).data));
    const first = EventSourceFixture.sources.at(-1)!;
    first.readyState = EventSourceFixture.OPEN;
    first.onopen?.();
    first.emit("node", { key: "one" });
    // A dropped connection: the browser retries it itself (CONNECTING).
    first.readyState = 0;
    first.fail();
    t.mock.timers.tick(60_000);
    assert.equal(EventSourceFixture.sources.at(-1), first, "a CONNECTING stream is left to the browser");
    // A refusal closes it: reopened after 2.7 s (3 s x 0.9), then 5.4 s.
    first.readyState = EventSourceFixture.CLOSED;
    first.fail();
    t.mock.timers.tick(2_699);
    assert.equal(EventSourceFixture.sources.at(-1), first);
    t.mock.timers.tick(1);
    const second = EventSourceFixture.sources.at(-1)!;
    assert.notEqual(second, first);
    assert.equal(first.closeCount, 1);
    second.readyState = EventSourceFixture.CLOSED;
    second.fail();
    t.mock.timers.tick(5_399);
    assert.equal(EventSourceFixture.sources.at(-1), second);
    // The page's "Reconnect now" does not wait.
    stream.retryNow();
    const third = EventSourceFixture.sources.at(-1)!;
    assert.notEqual(third, second);
    t.mock.timers.tick(10_000);
    assert.equal(EventSourceFixture.sources.at(-1), third, "the scheduled reopen was replaced by the retry");
    third.readyState = EventSourceFixture.OPEN;
    third.onopen?.();
    third.emit("node", { key: "two" });
    assert.deepEqual(seen, ['{"key":"one"}', '{"key":"two"}'], "subscriptions move to the new stream");
    assert.deepEqual(states, ["open", "down", "down", "down", "open"]);
    assert.equal(errors, 3);
    stream.retryNow();
    assert.equal(EventSourceFixture.sources.at(-1), third, "retryNow on an open stream does nothing");
    stream.close();
    assert.equal(third.closeCount, 1);
  } finally {
    stream.close();
    if (original) Object.defineProperty(globalThis, "SharedWorker", original);
  }
});

test("two console tabs share one server connection and receive only their subscribed changes", async (t) => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  t.mock.method(Math, "random", () => 0.5);
  const { sseServer } = await import("./helpers/sseServer.ts");
  const flush = async () => { for (let i = 0; i < 8; i++) await new Promise((resolve) => setImmediate(resolve)); };
  const authMe = { answer: Response.json({ name: "admin" }) as Response, checks: 0 };
  const server = sseServer("/api/v1/events", [], (async (input: RequestInfo | URL) => {
    assert.equal(String(input), "/api/v1/auth/me");
    authMe.checks++;
    return authMe.answer.clone();
  }) as typeof fetch);
  globalThis.fetch = server.fetch;
  const worker = new dom.window.EventTarget();
  const original = Object.getOwnPropertyDescriptor(globalThis, "self");
  Object.defineProperty(globalThis, "self", { configurable: true, value: worker });
  try {
    await import("../src/events/sharedWorker.ts");
    function connectTab() {
      const messages: unknown[] = [];
      const port = Object.assign(new dom.window.EventTarget(), {
        postMessage(message: unknown) { messages.push(message); },
        onmessage: null as null | ((event: { data: { topics?: string[]; close?: boolean; retry?: boolean } }) => void),
        close() {},
      });
      worker.dispatchEvent(Object.assign(new dom.window.Event("connect"), { ports: [port] }));
      assert.ok(port.onmessage);
      return { messages, subscribe: (...topics: string[]) => port.onmessage!({ data: { topics } }),
        retry: () => port.onmessage!({ data: { retry: true } }),
        close: () => port.onmessage!({ data: { close: true } }) };
    }
    const changes = (messages: unknown[]) => messages.filter((m) => (m as { topic?: string }).topic);
    const states = (messages: unknown[]) => messages.flatMap((m) => (m as { stream?: string }).stream ?? []);

    const list = connectTab();
    list.subscribe("network");
    await flush();
    assert.equal(server.connections.length, 1);
    assert.deepEqual(server.requests.map(({ url, accept, credentials }) => ({ url, accept, credentials })),
      [{ url: "/api/v1/events", accept: "text/event-stream", credentials: "include" }]);
    const detail = connectTab();
    detail.subscribe("network", "node");
    await flush();
    assert.equal(server.connections.length, 1, "a second tab shares the open stream");
    assert.deepEqual(changes(detail.messages), [{ topic: "node", data: '{"reason":"connected"}' }]);
    server.latest().send('{"id":3}', "network");
    await flush();
    assert.deepEqual(changes(list.messages), [{ topic: "network", data: '{"id":3}' }]);
    assert.deepEqual(changes(detail.messages).slice(1), changes(list.messages));
    detail.subscribe("node");
    server.latest().send('{"id":4}', "network");
    await flush();
    assert.equal(changes(detail.messages).length, 2, "an unsubscribed topic is not delivered");
    list.close();
    assert.equal(server.latest().aborted, false);
    server.latest().send('{"id":6}', "node");
    await flush();
    assert.deepEqual(changes(detail.messages).at(-1), { topic: "node", data: '{"id":6}' });
    detail.close();
    await flush();
    assert.equal(server.latest().aborted, true, "the last tab leaving closes the stream");

    // A dropped stream: pages hear "down" at once, the stream is asked again
    // after 2 s (here 1.8 s with the jitter), and on reopen pages that missed
    // changes are told to refetch.
    const live = connectTab();
    live.subscribe("network");
    await flush();
    const first = server.latest();
    first.reset();
    await flush();
    assert.deepEqual(states(live.messages), ["open", "down"]);
    assert.equal(authMe.checks, 1, "a break checks the login once");
    const peer = connectTab();
    peer.subscribe("instance");
    assert.deepEqual(states(peer.messages), ["down"], "a tab joining a down stream hears it at once");
    t.mock.timers.tick(1_799);
    await flush();
    assert.equal(server.connections.length, 2);
    t.mock.timers.tick(1);
    await flush();
    assert.equal(server.connections.length, 3);
    assert.deepEqual(states(live.messages), ["open", "down", "open"]);
    assert.deepEqual(changes(live.messages).at(-1), { topic: "network", data: '{"reason":"resync"}' });
    peer.close();

    // A member that is not serving: 503 with Retry-After is asked again after it,
    // never before (here 2.2 s with the jitter).
    const refusals = sseServer("/api/v1/events", [{ kind: "refuse", status: 503, headers: { "Retry-After": "2" }, body: "member business service is not ready\n" }]);
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/api/v1/events") return refusals.fetch(input, init);
      return server.fetch(input, init);
    }) as typeof fetch;
    server.latest().end();
    await flush();
    t.mock.timers.tick(1_800);
    await flush();
    assert.equal(refusals.requests.length, 1);
    t.mock.timers.tick(2_199);
    await flush();
    assert.equal(refusals.requests.length, 1, "not before the server's Retry-After");
    t.mock.timers.tick(1);
    await flush();
    assert.equal(refusals.connections.length, 1);

    // Refusals without Retry-After (a proxy's 502, a lost login) back off 3 s,
    // 6 s, 12 s, 24 s, 30 s (times 0.9 here); a page's retry asks at once.
    authMe.answer = Response.json({ code: "AUTHENTICATION_REQUIRED" }, { status: 401 });
    const refuse = { kind: "refuse" as const, status: 502, body: "bad gateway" };
    const gateway = sseServer("/api/v1/events", [refuse, refuse, refuse, refuse, refuse, refuse]);
    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input) === "/api/v1/events") return gateway.fetch(input, init);
      return server.fetch(input, init);
    }) as typeof fetch;
    refusals.latest().reset();
    await flush();
    t.mock.timers.tick(1_800);
    await flush();
    assert.equal(gateway.requests.length, 1);
    assert.deepEqual(live.messages.filter((m) => (m as { error?: boolean }).error).at(-1), { error: true, status: 401, code: "AUTHENTICATION_REQUIRED" });
    for (const delay of [2_700, 5_400, 10_800, 21_600, 27_000]) {
      const asked = gateway.requests.length;
      t.mock.timers.tick(delay - 1);
      await flush();
      assert.equal(gateway.requests.length, asked, `not before ${delay} ms`);
      t.mock.timers.tick(1);
      await flush();
      assert.equal(gateway.requests.length, asked + 1, `asked again after ${delay} ms`);
    }
    live.retry();
    await flush();
    assert.equal(gateway.connections.length, 1, "a page's retry reconnects at once");
    assert.equal(states(live.messages).at(-1), "open");

    // A tab that stops renewing is forgotten; the stream closes with the last one.
    const abandoned = connectTab();
    abandoned.subscribe("deployment");
    for (let i = 0; i < 12; i++) {
      t.mock.timers.tick(30_000);
      live.subscribe("network");
    }
    await flush();
    gateway.latest().send('{"id":8}', "deployment");
    await flush();
    assert.deepEqual(changes(abandoned.messages), [], "discard a tab that never sent close");
    abandoned.subscribe("deployment", "instance");
    const refreshed = ["deployment", "instance"].map(topic => ({ topic, data: '{"reason":"resync"}' }));
    assert.deepEqual(changes(abandoned.messages), refreshed, "resuming a lease refreshes every subscribed topic");
    abandoned.subscribe("deployment", "instance");
    assert.deepEqual(changes(abandoned.messages), refreshed, "ordinary heartbeat does not refetch");
    abandoned.close();
    const last = gateway.latest();
    t.mock.timers.tick(360_000);
    await flush();
    assert.equal(last.aborted, true, "close the stream when the last page stops renewing");
    const atClose = gateway.requests.length;
    t.mock.timers.tick(60_000);
    await flush();
    assert.equal(gateway.requests.length, atClose, "no reconnect after the last page left");
  } finally {
    if (original) Object.defineProperty(globalThis, "self", original);
    else Reflect.deleteProperty(globalThis, "self");
  }
});
