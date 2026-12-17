import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { openLiveStream, retryAfterMs, LIVE_STREAM_NETWORK_RETRY_MS, type LiveStreamState } from "../src/liveStream.ts";
import { ReplayOverlap } from "../src/pages/logStream.ts";
import { sseServer, agentAwayRefusal } from "./helpers/sseServer.ts";

const originalFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = originalFetch; });

const until = async (check: () => boolean, ms = 4000) => {
  const end = Date.now() + ms;
  while (!check()) {
    if (Date.now() > end) throw new Error("condition not reached");
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
};

test("Retry-After is read as seconds or an HTTP date, capped, and absent or unreadable gives null", () => {
  assert.equal(retryAfterMs("2"), 2000);
  assert.equal(retryAfterMs(" 5 "), 5000);
  assert.equal(retryAfterMs("0"), 500, "zero still waits a moment");
  assert.equal(retryAfterMs("86400"), 60_000);
  const now = Date.parse("2026-12-05T10:00:00Z");
  assert.equal(retryAfterMs("Sat, 05 Dec 2026 10:00:03 GMT", now), 3000);
  assert.equal(retryAfterMs("Sat, 05 Dec 2026 09:59:00 GMT", now), 500, "a past date still waits a moment");
  assert.equal(retryAfterMs(null), null);
  assert.equal(retryAfterMs(""), null);
  assert.equal(retryAfterMs("soon"), null);
  assert.equal(retryAfterMs("-1"), null);
});

test("ReplayOverlap drops the longest repeat of what is shown and passes everything after it", () => {
  const overlap = new ReplayOverlap(["a", "b", "c"]);
  assert.deepEqual(overlap.push("b"), []);
  assert.deepEqual(overlap.push("c"), [], "b, c reached the end of what is shown: the repeat so far");
  assert.deepEqual(overlap.push("d"), ["d"]);
  assert.equal(overlap.comparing, false);
  assert.deepEqual(overlap.push("e"), ["e"]);
  assert.deepEqual(overlap.flush(), []);
});

test("ReplayOverlap passes a replay that repeats nothing at once, and an empty view compares nothing", () => {
  const fresh = new ReplayOverlap(["a", "b"]);
  assert.deepEqual(fresh.push("q"), ["q"]);
  assert.equal(fresh.comparing, false);
  const empty = new ReplayOverlap([]);
  assert.equal(empty.comparing, false);
  assert.deepEqual(empty.push("a"), ["a"]);
});

test("ReplayOverlap holds an ambiguous start until it is decided, by the next line or by flush", () => {
  const shown = ["x", "y", "x"];
  const decided = new ReplayOverlap(shown);
  assert.deepEqual(decided.push("x"), [], "x repeats the last line and may also begin x, y, x");
  assert.deepEqual(decided.push("z"), ["z"], "z ends the comparison; the x was the repeat");
  const whole = new ReplayOverlap(shown);
  for (const line of ["x", "y"]) assert.deepEqual(whole.push(line), []);
  assert.deepEqual(whole.push("x"), [], "x, y, x is the whole of what is shown");
  assert.equal(whole.comparing, false);
  assert.deepEqual(whole.push("new"), ["new"]);
  const flushed = new ReplayOverlap(shown);
  flushed.push("x");
  flushed.push("y");
  assert.deepEqual(flushed.flush(), ["y"], "quiet after x, y: only x reached the end, y is new");
});

test("openLiveStream follows a stream, reconnects after a drop, and stops when closed", async () => {
  const server = sseServer("/s");
  globalThis.fetch = server.fetch;
  const events: string[] = [];
  const states: LiveStreamState[] = [];
  let opens = 0;
  const stream = openLiveStream({ url: "/s", onEvent: (event, data) => events.push(`${event}:${data}`), onState: (state) => states.push(state), onOpen: () => opens++ });
  await until(() => server.connections.length === 1);
  server.latest().send("one");
  server.latest().send("two", "named");
  await until(() => events.length === 2);
  assert.deepEqual(events, ["message:one", "named:two"]);
  server.latest().end();
  await until(() => states.at(-1) === "retrying");
  const ended = Date.now();
  await until(() => server.connections.length === 2);
  const waited = Date.now() - ended;
  assert.ok(waited >= LIVE_STREAM_NETWORK_RETRY_MS * 0.8 - 20 && waited < LIVE_STREAM_NETWORK_RETRY_MS + 500, `reconnected after ${waited} ms`);
  await until(() => states.at(-1) === "open");
  assert.equal(opens, 2);
  stream.close();
  await until(() => server.latest().aborted);
  await new Promise((resolve) => setTimeout(resolve, LIVE_STREAM_NETWORK_RETRY_MS + 200));
  assert.equal(server.requests.length, 2, "a closed stream is not asked again");
});

test("openLiveStream waits Retry-After on a 503 or 429, then opens; a network failure retries too", async () => {
  const server = sseServer("/s", [{ kind: "network" }, { kind: "refuse", status: 429, headers: { "Retry-After": "1" } }, agentAwayRefusal()]);
  globalThis.fetch = server.fetch;
  const states: LiveStreamState[] = [];
  const stream = openLiveStream({ url: "/s", onEvent: () => {}, onState: (state) => states.push(state) });
  await until(() => server.connections.length === 1, 8000);
  const gaps = server.requests.slice(1).map((request, i) => request.at - server.requests[i].at);
  assert.ok(gaps[0] >= LIVE_STREAM_NETWORK_RETRY_MS * 0.8 - 20, `after the network failure: ${gaps[0]} ms`);
  assert.ok(gaps[1] >= 1000, `after 429 Retry-After 1: ${gaps[1]} ms`);
  assert.ok(gaps[2] >= 2000, `after 503 Retry-After 2: ${gaps[2]} ms`);
  assert.deepEqual(states, ["retrying", "open"]);
  stream.close();
});

test("openLiveStream gives up on a refusal without Retry-After, hands it over, and retryNow opens it again", async () => {
  const server = sseServer("/s", [{ kind: "refuse", status: 503, body: "member business service is not ready\n" }]);
  globalThis.fetch = server.fetch;
  const states: Array<[LiveStreamState, number | undefined]> = [];
  const stream = openLiveStream({ url: "/s", onEvent: () => {}, onState: (state, refusal) => states.push([state, refusal?.status]) });
  await until(() => states.length === 1);
  assert.deepEqual(states, [["failed", 503]]);
  await new Promise((resolve) => setTimeout(resolve, LIVE_STREAM_NETWORK_RETRY_MS + 200));
  assert.equal(server.requests.length, 1);
  stream.retryNow();
  await until(() => server.connections.length === 1);
  await until(() => states.at(-1)?.[0] === "open");
  assert.deepEqual(states, [["failed", 503], ["retrying", undefined], ["open", undefined]]);
  stream.retryNow();
  assert.equal(server.requests.length, 2, "retryNow on an open stream does nothing");
  stream.close();
});

test("openLiveStream asks refusedDelay about refusals without Retry-After and gives up when it says so", async () => {
  const refuse = { kind: "refuse" as const, status: 502, body: "bad gateway" };
  const server = sseServer("/s", [refuse, refuse, refuse]);
  globalThis.fetch = server.fetch;
  const asked: number[] = [];
  const states: LiveStreamState[] = [];
  const stream = openLiveStream({
    url: "/s", onEvent: () => {}, onState: (state) => states.push(state),
    refusedDelay: (n) => { asked.push(n); return n < 3 ? 50 : null; },
  });
  await until(() => states.at(-1) === "failed");
  assert.deepEqual(asked, [1, 2, 3]);
  assert.equal(server.requests.length, 3);
  stream.close();
});

test("openLiveStream reads the server's end event: retry false stops with the reason, retry true follows again with it", async () => {
  const server = sseServer("/s");
  globalThis.fetch = server.fetch;
  const events: string[] = [];
  const states: Array<[LiveStreamState, string | undefined]> = [];
  const stream = openLiveStream({
    url: "/s", endEvent: "end",
    onEvent: (event, data) => events.push(`${event}:${data}`),
    onState: (state, _refusal, end) => states.push([state, end?.code]),
  });
  await until(() => server.connections.length === 1);
  server.latest().send("line");
  server.latest().send(JSON.stringify({ code: "LOG_FOLLOW_UNAVAILABLE", error: "the container's log could not be opened through docker", params: { runtime: "docker" }, retry: true }), "end");
  server.latest().end();
  await until(() => server.connections.length === 2);
  assert.deepEqual(events, ["message:line"], "the end event is not a line");
  assert.deepEqual(states.slice(0, 2), [["open", undefined], ["retrying", "LOG_FOLLOW_UNAVAILABLE"]]);
  server.latest().send(JSON.stringify({ code: "LOG_FOLLOW_CONTAINER_STOPPED", error: "the instance's container is not running", retry: false }), "end");
  server.latest().end();
  await until(() => states.at(-1)?.[0] === "ended");
  assert.deepEqual(states.at(-1), ["ended", "LOG_FOLLOW_CONTAINER_STOPPED"]);
  await new Promise((resolve) => setTimeout(resolve, LIVE_STREAM_NETWORK_RETRY_MS + 200));
  assert.equal(server.requests.length, 2, "a stream the server ended is not asked again by itself");
  stream.retryNow();
  await until(() => server.connections.length === 3);
  stream.close();
});

test("openLiveStream follows again after an end event it cannot read, like a stream that ended without one", async () => {
  const server = sseServer("/s");
  globalThis.fetch = server.fetch;
  const states: Array<[LiveStreamState, string | undefined]> = [];
  const stream = openLiveStream({ url: "/s", endEvent: "end", onEvent: () => {}, onState: (state, _refusal, end) => states.push([state, end?.code]) });
  await until(() => server.connections.length === 1);
  server.latest().send("{not json", "end");
  server.latest().end();
  await until(() => server.connections.length === 2);
  assert.deepEqual(states.slice(0, 2), [["open", undefined], ["retrying", undefined]]);
  stream.close();
});
