import assert from 'node:assert/strict';
import { mkdtemp, rm, writeFile } from 'node:fs/promises';
import { basename, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { chromium } from 'playwright-core';
import { createServer } from 'vite';

const root = fileURLToPath(new URL('../../', import.meta.url));
const fixture = await mkdtemp(join(root, '.deploy-edit-review-'));
let server, browser;
try {
  await writeFile(join(fixture, 'index.html'), `<!doctype html><meta name="viewport" content="width=device-width, initial-scale=1">
<div id="root"></div><script type="module">
import { createElement as h } from 'react';
import { createRoot } from 'react-dom/client';
import { ConfigProvider } from 'antd';
import { StyleProvider } from '@ant-design/cssinjs';
import { consoleLanguageReady } from '/src/i18n';
import { themeConfig } from '/src/theme/tokens';
import Modal from '/src/pages/deploy/DeployEditConfirmModal';
import '/src/app.css';
import '/src/theme/layers.css';
import '/src/pages/deploy/deployEdit.css';
await consoleLanguageReady;
// deploymentChanges emits node_requirements as the JSON of a map of string lists.
const pools = Array.from({length: 40}, (_, i) => 'compute-pool-' + i);
const changes = [
  { field: 'node_requirements', layer: 'live',
    from: JSON.stringify({pool: pools}), to: JSON.stringify({pool: [...pools, 'x'.repeat(530)]}) },
  { field: 'quick_params.gpu_memory_utilization', layer: 'restart', from: '0.8', to: '0.9' },
];
const plan = { changes, restart: true, apply_options: ['none'], default_apply: 'none' };
createRoot(document.getElementById('root')).render(h(StyleProvider, {layer: true},
  h(ConfigProvider, {theme: themeConfig}, h(Modal, {review: {plan, body: {}}}))));
</script>`);
  server = await createServer({ root, server: { host: '127.0.0.1', port: 0 } });
  await server.listen();
  browser = await chromium.launch({ channel: 'chrome', headless: true });
  for (const locale of ['zh', 'en']) {
    const page = await browser.newPage({ locale, reducedMotion: 'reduce' });
    await page.goto(server.resolvedUrls.local[0] + basename(fixture) + '/index.html');
    const dialog = page.getByRole('dialog');
    await dialog.getByText('node_requirements').waitFor();
    for (const width of [1440, 1024, 768, 390, 320]) {
      await page.setViewportSize({ width, height: 900 });
      const layout = await dialog.evaluate(element => {
        const cells = element.querySelector('tbody tr').cells;
        const field = document.createRange();
        field.selectNodeContents(cells[0].querySelector('code'));
        const setting = element.querySelector('[data-row-key="quick_params.gpu_memory_utilization"] code');
        const textNodes = document.createTreeWalker(setting, NodeFilter.SHOW_TEXT);
        let splitSegment = false;
        while (textNodes.nextNode()) {
          const node = textNodes.currentNode;
          for (const match of node.textContent.matchAll(/[^.]+/g)) {
            const segment = document.createRange();
            segment.setStart(node, match.index);
            segment.setEnd(node, match.index + match[0].length);
            if (segment.getClientRects().length > 1) splitSegment = true;
          }
        }
        const labelLines = [...element.querySelectorAll('tbody .deploy-edit-layer')].map(label => {
          const range = document.createRange();
          range.selectNodeContents(label);
          return range.getClientRects().length;
        });
        const containers = element.querySelectorAll('.ant-modal-body, .ant-table-content, td, pre, .ant-tag');
        return {
          width: element.clientWidth,
          fieldLines: field.getClientRects().length,
          fieldName: setting.textContent,
          splitSegment,
          labelLines,
          valueWidths: [cells[1].clientWidth, cells[2].clientWidth],
          overflow: [...containers].some(node => node.scrollWidth > node.clientWidth + 1),
        };
      });
      const context = locale + ' at ' + width + 'px';
      assert.equal(layout.overflow, false, 'horizontal overflow: ' + context);
      assert.ok(Math.abs(layout.valueWidths[0] - layout.valueWidths[1]) <= 1, 'unequal value columns: ' + context);
      if (width >= 1024) {
        assert.ok(layout.width > 900, 'dialog too narrow: ' + context);
        assert.equal(layout.fieldLines, 1, 'wrapped field: ' + context);
        assert.equal(layout.fieldName, 'quick_params.gpu_memory_utilization', 'field text: ' + context);
        assert.equal(layout.splitSegment, false, 'split field path segment: ' + context);
        assert.deepEqual(layout.labelLines, [1, 1], 'wrapped effect label: ' + context);
      }
    }
    await page.close();
  }
  console.log('Deployment edit review fits all 10 locale and viewport combinations.');
} finally {
  await browser?.close();
  await server?.close();
  await rm(fixture, { recursive: true, force: true });
}
