// A server-sent-events endpoint as the browser's fetch sees the real server:
// a 200 text/event-stream body that stays open and gets `data:` frames, or a
// refusal with the status, headers and JSON body the server writes (the log
// stream's 503 while the agent is away carries Retry-After: 2 and a
// SERVICE_UNAVAILABLE ProductError; a closed cluster member answers plain
// text). Each request takes the next scripted answer; once the script runs
// out, every request is answered with a live stream.

export type SSEAnswer =
  | { kind: "stream" }
  | { kind: "refuse"; status: number; headers?: Record<string, string>; body?: string }
  | { kind: "network" };

export interface SSEConnection {
  send: (data: string, event?: string) => void;
  /** The server ends the stream (EOF). */
  end: () => void;
  /** The connection breaks (a reset): the reader errors. */
  reset: () => void;
  readonly aborted: boolean;
}

export interface SSEServer {
  fetch: typeof fetch;
  requests: Array<{ url: string; at: number; accept: string | null; credentials?: RequestCredentials }>;
  connections: SSEConnection[];
  latest: () => SSEConnection;
}

export function agentAwayRefusal(): SSEAnswer {
  return {
    kind: "refuse", status: 503,
    headers: { "Content-Type": "application/json", "Retry-After": "2" },
    body: JSON.stringify({ error: "node not connected: node-1", code: "SERVICE_UNAVAILABLE" }),
  };
}

export function sseServer(path: string, script: SSEAnswer[] = [], other?: typeof fetch): SSEServer {
  const encoder = new TextEncoder();
  const requests: SSEServer["requests"] = [];
  const connections: SSEConnection[] = [];
  const answers = [...script];
  const serve = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (!url.startsWith(path)) {
      if (other) return other(input, init);
      return new Response(JSON.stringify({ error: "not found", code: "NOT_FOUND" }), { status: 404, headers: { "Content-Type": "application/json" } });
    }
    const headers = new Headers(init?.headers);
    requests.push({ url, at: Date.now(), accept: headers.get("Accept"), credentials: init?.credentials });
    const answer = answers.shift() ?? { kind: "stream" };
    if (answer.kind === "network") throw new TypeError("Failed to fetch");
    if (answer.kind === "refuse") {
      return new Response(answer.body ?? "", { status: answer.status, headers: answer.headers });
    }
    let controller!: ReadableStreamDefaultController<Uint8Array>;
    let open = true;
    let aborted = false;
    const body = new ReadableStream<Uint8Array>({ start(c) { controller = c; } });
    init?.signal?.addEventListener("abort", () => {
      aborted = true;
      if (open) { open = false; controller.error(new DOMException("aborted", "AbortError")); }
    });
    connections.push({
      send(data, event) {
        if (!open) throw new Error("send on a closed stream");
        controller.enqueue(encoder.encode(`${event ? `event: ${event}\n` : ""}${data.split("\n").map((part) => `data: ${part}`).join("\n")}\n\n`));
      },
      end() { if (open) { open = false; controller.close(); } },
      reset() { if (open) { open = false; controller.error(new TypeError("network error")); } },
      get aborted() { return aborted; },
    });
    return new Response(body, { status: 200, headers: { "Content-Type": "text/event-stream", "Cache-Control": "no-cache" } });
  }) as typeof fetch;
  return {
    fetch: serve,
    requests,
    connections,
    latest() {
      const connection = connections.at(-1);
      if (!connection) throw new Error(`no stream to ${path} was opened`);
      return connection;
    },
  };
}
