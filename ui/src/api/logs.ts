import type { CursorPage, List, MemberCoverage } from "./http";

export interface LogEntry {
  id: number;
  instance: string;
  node: string;
  level: string;
  source: string;
  time_ms: number;
  line: string;
  // member names the control-plane member that keeps the line (absent on
  // a single server); its context window is read from that member.
  member?: string;
}

export interface LogsFilter {
  q?: string;
  instance?: string;
  // instances is the service page's merged log stream: a comma-separated
  // list on the wire (max 64), mutually exclusive with `instance` - the
  // server rejects both being set at once.
  instances?: string[];
  node?: string;
  level?: string;
  source?: string;
  from?: number;
  to?: number;
  cursor_ts?: number;
  cursor_id?: number;
  // cursor is the previous page's cursor: where it left each member.
  cursor?: string;
  limit?: number;
  with_total?: boolean;
}

// LogsPage is one newest-first page of GET /logs/search; total,
// total_capped and truncated are omitted when zero/false. cursor asks for
// the next page and is absent when there is none; a page can hold fewer
// lines than asked for and still have a next one.
export interface LogsPage extends CursorPage<LogEntry>, MemberCoverage {
  total?: number;
  total_capped?: boolean;
  truncated?: boolean;
  cursor?: string;
}

export interface LogsBucket {
  start_ms: number;
  counts: Record<string, number>;
}

export type LogsBuckets = List<LogsBucket> & MemberCoverage;

export interface LogsWindow extends MemberCoverage {
  items: LogEntry[];
  // Index of the anchor row in items, or -1 when the anchor is gone from
  // that partition (pruned by retention, or ts from another day). The
  // surrounding rows are still real, so compare against the index for
  // highlighting and never use it to index items without a >= 0 check.
  match_index: number;
}
