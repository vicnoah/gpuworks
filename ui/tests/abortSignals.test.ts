import assert from "node:assert/strict";
import { test } from "node:test";
import { timeoutSignal } from "../src/abortSignals.ts";

test("the signal follows its parent's abort and reason", () => {
  const parent = new AbortController();
  const signal = timeoutSignal(parent.signal, 60_000);
  assert.equal(signal.aborted, false);
  parent.abort("navigated away");
  assert.equal(signal.aborted, true);
  assert.equal(signal.reason, "navigated away");
});

test("an already aborted parent gives an aborted signal", () => {
  const parent = new AbortController();
  parent.abort("gone");
  const signal = timeoutSignal(parent.signal, 60_000);
  assert.equal(signal.aborted, true);
  assert.equal(signal.reason, "gone");
});

// Node's AbortSignal.timeout runs on an unref'd timer: it does not keep the
// process alive. Waiting on the abort alone left this test's liveness to
// whatever else happened to be in flight (the reporter's pipe writes), so the
// runner sometimes found the event loop empty first and cancelled it, and the
// case after it with it. abortWithin holds a ref'd timer while it
// waits, which also turns a signal that never aborts into a failure instead
// of a cancellation.
function abortWithin(signal: AbortSignal, milliseconds: number): Promise<void> {
  return new Promise((resolve, reject) => {
    const guard = setTimeout(() => reject(new Error(`the signal did not abort within ${milliseconds} ms`)), milliseconds);
    signal.addEventListener("abort", () => { clearTimeout(guard); resolve(); }, { once: true });
  });
}

test("the signal times out with a TimeoutError while the parent stays open", async () => {
  const parent = new AbortController();
  const signal = timeoutSignal(parent.signal, 10);
  await abortWithin(signal, 10_000);
  assert.equal((signal.reason as DOMException).name, "TimeoutError");
  assert.equal(parent.signal.aborted, false);
});

test("it works where AbortSignal.any is missing, as in Chrome 109", () => {
  const any = Object.getOwnPropertyDescriptor(AbortSignal, "any");
  Reflect.deleteProperty(AbortSignal, "any");
  try {
    const parent = new AbortController();
    const signal = timeoutSignal(parent.signal, 60_000);
    parent.abort();
    assert.equal(signal.aborted, true);
  } finally {
    if (any) Object.defineProperty(AbortSignal, "any", any);
  }
});
