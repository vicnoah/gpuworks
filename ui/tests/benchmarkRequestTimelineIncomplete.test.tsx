import assert from 'node:assert/strict';
import { after, afterEach, test } from 'node:test';
import { readFileSync } from 'node:fs';
import { JSDOM } from 'jsdom';
import React from 'react';
import { createInstance } from 'i18next';
import { I18nextProvider, initReactI18next } from 'react-i18next';
import type { BenchmarkRequestTimeline as Timeline, BenchmarkTimelineRecord } from '../src/api';
const dom = new JSDOM('<!doctype html><html><body></body></html>', { url: 'http://localhost/' });
for (const name of ['window', 'document', 'navigator', 'HTMLElement', 'SVGElement', 'Element', 'Node', 'MutationObserver', 'ShadowRoot'] as const) Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
Object.defineProperty(globalThis, 'getComputedStyle', { value: (element: Element) => dom.window.getComputedStyle(element), configurable: true });
Object.defineProperty(dom.window, 'matchMedia', { configurable: true, value: () => ({ matches: false, addListener() {}, removeListener() {}, addEventListener() {}, removeEventListener() {}, dispatchEvent: () => false }) });
Object.defineProperty(globalThis, 'MessageChannel', { value: undefined, configurable: true });
Object.defineProperty(globalThis, 'ResizeObserver', { value: class { observe() {} unobserve() {} disconnect() {} }, configurable: true });
// The shipped locale files, so the test reads what a user reads in each language.
const locale = (lng: string) => JSON.parse(readFileSync(new URL(`../src/i18n/locales/${lng}/evaluations.json`, import.meta.url), 'utf8'));
const en = locale('en'), zh = locale('zh');
async function i18nFor(lng: 'en' | 'zh') {
  const i18n = createInstance();
  await i18n.use(initReactI18next).init({ lng, defaultNS: 'evaluations', interpolation: { escapeValue: false }, resources: { en: { evaluations: en }, zh: { evaluations: zh } } });
  return i18n;
}
const english = await i18nFor('en'), chinese = await i18nFor('zh');
const { cleanup, render, screen, fireEvent } = await import('@testing-library/react');
const { default: BenchmarkRequestTimeline } = await import('../src/pages/evaluations/BenchmarkRequestTimeline.tsx');
afterEach(cleanup);
after(() => dom.window.close());
function record(index: number): BenchmarkTimelineRecord {
  return { version: 1, run_id: 1, point_seq: 1, session_id: `session-${index}`, turn: 1, planned_turns: 1, attempt: 1, input_source: '', output_source: '', output_budget: 20, metrics: {
    started_at: '2026-12-03T00:00:00Z', first_output_at: null, first_content_at: null, last_output_at: null, finished_at: '2026-12-03T00:00:01Z', ttft_ms: null, tpot_ms: null, latency_ms: null, completion_ms: 1000, input_tokens: 0, output_tokens: 0,
  } };
}
type Props = { data?: Timeline; loading?: boolean; error?: Error; onRetry?: () => void; attempted?: number; partsMissing?: boolean };
function view(props: Props, i18n = english) {
  return render(<I18nextProvider i18n={i18n}><BenchmarkRequestTimeline data={props.data} loading={props.loading ?? false} error={props.error} onRetry={props.onRetry ?? (() => {})} attempted={props.attempted} partsMissing={props.partsMissing} /></I18nextProvider>);
}

test('incomplete detail names the observed cause, the counts and the rerun path, with nothing to retry', () => {
  let retries = 0;
  view({ data: { status: 'incomplete', records: [] }, attempted: 40, partsMissing: true, onRetry: () => { retries++; } });
  assert.ok(screen.getByText(en.timeline.incomplete));
  const description = screen.getByText((text) => text.includes(en.timeline.incompletePartsMissing));
  assert.ok(description.textContent?.includes('The timeline shows 0 of 40 attempted requests.'));
  assert.ok(description.textContent?.includes(en.timeline.rerunHint));
  assert.ok(en.timeline.rerunHint.includes(en.detail.rerun), 'the hint names the page action');
  assert.equal(screen.queryByRole('button', { name: en.timeline.retry }), null);
  assert.equal(screen.queryByText(en.timeline.unavailable), null);
  assert.equal(screen.queryByText(en.timeline.empty), null, 'missing detail is not shown as no requests');
  assert.equal(retries, 0);
  // Nothing in the notice takes focus: a keyboard user has nothing to retry.
  assert.equal(screen.getByRole('alert').querySelectorAll('button, a[href], [tabindex]:not([tabindex="-1"])').length, 0);
});

test('without the warning the cause stays unknown, and an unknown attempt count is not zero', () => {
  view({ data: { status: 'incomplete', records: [] } });
  const description = screen.getByText((text) => text.includes(en.timeline.incompleteUnknown));
  assert.ok(description.textContent?.includes(`The timeline shows 0 of ${en.timeline.unknown} attempted requests.`));
  assert.equal(description.textContent?.includes(en.timeline.incompletePartsMissing), false);
});

test('truncated detail states shown of attempted, and its records are reachable by keyboard', () => {
  view({ data: { status: 'truncated', records: [record(0), record(1)] }, attempted: 9 });
  assert.ok(screen.getByText(en.timeline.truncated));
  assert.ok(screen.getByText('The timeline shows 2 of 9 attempted requests.'));
  const row = screen.getByRole('button', { name: /session-1/ });
  assert.equal(row.getAttribute('tabindex'), '0');
  row.focus();
  assert.equal(document.activeElement, row);
  fireEvent.keyDown(row, { key: 'Enter' });
  assert.equal(row.getAttribute('aria-pressed'), 'true');
  assert.ok(screen.getByText(en.timeline.requestDetails));
  const other = screen.getByRole('button', { name: /session-0/ });
  fireEvent.keyDown(other, { key: ' ' });
  assert.equal(other.getAttribute('aria-pressed'), 'true');
  assert.equal(row.getAttribute('aria-pressed'), 'false');
});

test('loading, error, empty and complete states are unchanged', () => {
  let retries = 0;
  const loading = view({ loading: true });
  assert.ok(screen.getByLabelText(en.timeline.loading));
  loading.unmount();
  const failed = view({ error: new Error('network down'), onRetry: () => { retries++; } });
  assert.ok(screen.getByText(en.timeline.loadFailed));
  fireEvent.click(screen.getByRole('button', { name: en.timeline.retry }));
  assert.equal(retries, 1);
  failed.unmount();
  const empty = view({ data: { status: 'complete', records: [] } });
  assert.ok(screen.getByText(en.timeline.empty));
  empty.unmount();
  view({ data: { status: 'complete', records: [record(0)] }, attempted: 1 });
  assert.equal(screen.queryByText(/attempted requests/), null, 'complete detail needs no count notice');
  assert.ok(screen.getByRole('button', { name: /session-0/ }));
});

test('the Chinese locale carries the same notice', () => {
  view({ data: { status: 'incomplete', records: [] }, attempted: 40, partsMissing: true }, chinese);
  assert.ok(screen.getByText(zh.timeline.incomplete));
  const description = screen.getByText((text) => text.includes(zh.timeline.incompletePartsMissing));
  assert.ok(description.textContent?.includes('时间线显示 0 条，发起 40 条。'));
  assert.ok(zh.timeline.rerunHint.includes(zh.detail.rerun), 'the hint names the page action');
  assert.equal(screen.queryByRole('button', { name: zh.timeline.retry }), null);
  assert.ok(zh.benchmarkWarning.BENCHMARK_DETAIL_PARTS_MISSING && en.benchmarkWarning.BENCHMARK_DETAIL_PARTS_MISSING);
});
