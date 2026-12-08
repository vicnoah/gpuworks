import { readSSE } from "./sse";

/** What a live stream is doing now: delivering, waiting to reconnect, or given up. */
export type LiveStreamState = "open" | "retrying" | "failed";

export interface LiveStreamOptions {
  url: string;
  onEvent: (event: string, data: string) => void;
  /** Every change of state. A refusal that ends the stream comes with its response. */
  onState: (state: LiveStreamState, refusal?: Response) => void;
  /** Each time the stream (re)opens, before its first event. */
  onOpen?: () => void;
  /**
   * How long to wait after a refusal that carries no Retry-After, by the
   * number of such refusals in a row (1 for the first); null gives up. By
   * default such a refusal ends the stream.
   */
  refusedDelay?: (refusals: number) => number | null;
  /**
   * A connection that has delivered an `event` frame (the server's keepalive)
   * and then delivers no frame for idleMs is dropped and asked again at once,
   * reporting "retrying" as a break does. A connection that never sends one
   * is not watched.
   */
  keepalive?: { event: string; idleMs: number };
}

export interface LiveStream {
  close: () => void;
  /** Reconnect at once instead of at the scheduled time (or after giving up). */
  retryNow: () => void;
}

/**
 * The wait before asking again after the connection itself failed (no
 * answer, a reset, the stream ended). A native EventSource waits about 3 s;
 * 2 s keeps a stream within 3 s of its server answering again.
 */
export const LIVE_STREAM_NETWORK_RETRY_MS = 2_000;
const MAX_RETRY_AFTER_MS = 60_000;
// A Retry-After of 0 (or a date already past) still waits this long, so a
// proxy that answers so cannot drive a tight loop.
const MIN_RETRY_AFTER_MS = 500;

/** Retry-After in milliseconds (delta seconds or an HTTP date), or null when absent or unreadable. */
export function retryAfterMs(header: string | null, now = Date.now()): number | null {
  if (!header) return null;
  const value = header.trim();
  if (/^\d+$/.test(value)) return Math.min(MAX_RETRY_AFTER_MS, Math.max(MIN_RETRY_AFTER_MS, Number(value) * 1000));
  // An HTTP date has a weekday and a month name; a bare number that is not
  // delta seconds (a negative one) is unreadable, not a year.
  if (!/[A-Za-z]/.test(value)) return null;
  const at = Date.parse(value);
  if (Number.isNaN(at)) return null;
  return Math.min(MAX_RETRY_AFTER_MS, Math.max(MIN_RETRY_AFTER_MS, at - now));
}

const jitter = (ms: number) => ms * (0.8 + 0.2 * Math.random());
// Never earlier than the server said: spread later, not sooner.
const notBefore = (ms: number) => ms * (1 + 0.2 * Math.random());

/**
 * openLiveStream reads a GET text/event-stream like an EventSource, but sees
 * the server's answer: a 503 or 429 with Retry-After means "ask again then",
 * which an EventSource cannot read (it closes on any refusal). The server
 * decides whether a refusal passes by itself by giving Retry-After or not.
 * A connection that fails or ends is asked again after
 * LIVE_STREAM_NETWORK_RETRY_MS, as an EventSource would.
 */
export function openLiveStream(options: LiveStreamOptions): LiveStream {
  let closed = false;
  let controller: AbortController | null = null;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let state: LiveStreamState | null = null;
  let refusals = 0;
  // The silence watchdog of the current connection.
  let idle: ReturnType<typeof setTimeout> | undefined;

  const set = (next: LiveStreamState, refusal?: Response) => {
    if (next === state && !refusal) return;
    state = next;
    options.onState(next, refusal);
  };
  const schedule = (ms: number) => {
    clearTimeout(timer);
    timer = setTimeout(() => { timer = undefined; void connect(); }, ms);
  };
  const again = () => {
    if (closed) return;
    set("retrying");
    schedule(jitter(LIVE_STREAM_NETWORK_RETRY_MS));
  };

  async function connect() {
    if (closed) return;
    clearTimeout(idle);
    idle = undefined;
    controller?.abort();
    const current = new AbortController();
    controller = current;
    let response: Response;
    try {
      response = await fetch(options.url, { credentials: "include", headers: { Accept: "text/event-stream" }, signal: current.signal });
    } catch {
      if (controller === current) again();
      return;
    }
    if (controller !== current || closed) return;
    if (!response.ok || !response.body) {
      const wait = response.status === 503 || response.status === 429 ? retryAfterMs(response.headers.get("Retry-After")) : null;
      if (wait !== null) {
        set("retrying");
        schedule(notBefore(wait));
        return;
      }
      refusals++;
      const delay = options.refusedDelay?.(refusals) ?? null;
      if (delay === null) {
        set("failed", response);
        return;
      }
      set("retrying", response);
      schedule(delay);
      return;
    }
    refusals = 0;
    set("open");
    options.onOpen?.();
    const keepalive = options.keepalive;
    let watched = false;
    // Silence after a keepalive: drop this connection and open the next at
    // once (connect aborts this read, so it schedules nothing more).
    const stale = () => {
      if (controller !== current || closed) return;
      set("retrying");
      void connect();
    };
    try {
      await readSSE(response.body, (event, data) => {
        if (controller !== current || closed) return;
        if (keepalive) {
          watched ||= event === keepalive.event;
          if (watched) {
            clearTimeout(idle);
            idle = setTimeout(stale, keepalive.idleMs);
          }
        }
        options.onEvent(event, data);
      });
    } catch {
      // A reset or an abort ends the read like the end of the body.
    }
    if (controller === current) {
      clearTimeout(idle);
      idle = undefined;
      again();
    }
  }

  void connect();
  return {
    close() {
      closed = true;
      clearTimeout(timer);
      clearTimeout(idle);
      controller?.abort();
      controller = null;
    },
    retryNow() {
      if (closed || state === "open") return;
      clearTimeout(timer);
      timer = undefined;
      refusals = 0;
      set("retrying");
      void connect();
    },
  };
}
