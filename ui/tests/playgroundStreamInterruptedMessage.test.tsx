import { createI18n } from './helpers/dom.ts';
import React from 'react';
import assert from 'node:assert/strict';
import { afterEach, test } from 'node:test';
import { I18nextProvider } from 'react-i18next';
import { STREAM_INTERRUPTED_ERROR } from '../src/pages/playground/api';
import { ABORTED_ERROR } from '../src/pages/playground/conversations/streams';

const { render, screen, cleanup } = await import('@testing-library/react');
const { default: MessageBubble } = await import('../src/pages/playground/MessageBubble.tsx');
afterEach(cleanup);

for (const lng of ['en', 'zh'] as const) {
  test(`unexpected stream EOF uses localized error and retains partial text (${lng})`, async () => {
    const { i18n, locale } = await createI18n(['playground'], lng);
    render(<I18nextProvider i18n={i18n}><MessageBubble message={{ id: 'partial', role: 'assistant',
      content: 'partial answer', streaming: false, error: STREAM_INTERRUPTED_ERROR }} /></I18nextProvider>);
    assert.ok(screen.getByText('partial answer'));
    assert.equal(screen.getByRole('alert').textContent, locale.playground.pane.streamInterrupted);
    assert.equal(document.body.textContent?.includes(STREAM_INTERRUPTED_ERROR), false);
    assert.equal(document.body.textContent?.includes(locale.playground.pane.generationStopped), false);
    assert.equal(document.body.textContent?.includes(locale.playground.pane.interrupted), false);
  });
  test(`user abort keeps its distinct localized status (${lng})`, async () => {
    const { i18n, locale } = await createI18n(['playground'], lng);
    render(<I18nextProvider i18n={i18n}><MessageBubble message={{ id: 'stopped', role: 'assistant',
      content: 'partial answer', streaming: false, error: ABORTED_ERROR }} /></I18nextProvider>);
    assert.equal(screen.getByRole('alert').textContent, locale.playground.pane.generationStopped);
    assert.equal(document.body.textContent?.includes(locale.playground.pane.streamInterrupted), false);
  });
}

// A reply kept without metrics (cut off by a reload, or saved by an older
// version) still closes with its copy action under the text; an empty one
// has nothing to copy and no row.
test('a reply without metrics still ends with its copy action', async () => {
  const { i18n, locale } = await createI18n(['playground'], 'en');
  const { rerender } = render(<I18nextProvider i18n={i18n}><MessageBubble message={{ id: 'kept', role: 'assistant',
    content: 'partial answer', streaming: false, interrupted: true }} /></I18nextProvider>);
  const copy = screen.getByRole('button', { name: locale.playground.pane.copyReply });
  assert.ok(document.querySelector('.playground-metrics')?.contains(copy));
  assert.equal(document.querySelector('.playground-message-meta button'), null);
  rerender(<I18nextProvider i18n={i18n}><MessageBubble message={{ id: 'empty', role: 'assistant',
    content: '', streaming: false, interrupted: true }} /></I18nextProvider>);
  assert.equal(document.querySelector('.playground-metrics'), null);
});
