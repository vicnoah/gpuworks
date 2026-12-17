import assert from "node:assert/strict";
import { afterEach, test } from "node:test";
import { JSDOM } from "jsdom";
import React from "react";
import { createInstance } from "i18next";
import { I18nextProvider, initReactI18next } from "react-i18next";

const dom = new JSDOM("<!doctype html><html><body></body></html>", { url: "http://localhost/" });
for (const name of ["window", "document", "navigator", "HTMLElement", "SVGElement", "Element", "Node", "MutationObserver", "ShadowRoot"] as const) {
  Object.defineProperty(globalThis, name, { value: dom.window[name], configurable: true });
}
Object.defineProperty(globalThis, "getComputedStyle", { value: (element: Element) => dom.window.getComputedStyle(element), configurable: true });

const i18n = createInstance();
await i18n.use(initReactI18next).init({
  lng: "zh", defaultNS: "monitoring", interpolation: { escapeValue: false },
  resources: {
    zh: { monitoring: (await import("../src/i18n/locales/zh/monitoring.json")).default },
    en: { monitoring: (await import("../src/i18n/locales/en/monitoring.json")).default },
  },
});
const { cleanup, render, screen } = await import("@testing-library/react");
// src/components/MemberCoverageNotice.tsx
const { MemberCoverageNotice } = await import("../src/components/MemberCoverageNotice.tsx");

afterEach(() => cleanup());

function mount(coverages: Parameters<typeof MemberCoverageNotice>[0]["coverages"]) {
  return render(<I18nextProvider i18n={i18n}><MemberCoverageNotice coverages={coverages} /></I18nextProvider>);
}

// ADR 0120 decision 4.2: a read over member-local data names the members
// that did not answer; the notice says so once for every read on the page.
test("names every member that did not answer, once, across the page's reads", () => {
  mount([
    { partial: true, unavailable_members: ["m3:9001"] },
    { partial: true, unavailable_members: ["m2:9001", "m3:9001"] },
    {},
    null,
  ]);
  const alert = screen.getByRole("status");
  assert.equal(alert.textContent, "成员 m2:9001, m3:9001 没有应答，这段时间的数据可能不全；它恢复后刷新即可补上。");
});

test("says the membership is unknown when a partial read names no member", () => {
  mount([{ partial: true }]);
  assert.equal(screen.getByRole("status").textContent, "暂时读不到集群成员，只显示了本成员的数据；稍后刷新。");
});

test("shows nothing when every member answered, on a single server, or before an answer", () => {
  const { container } = mount([{}, { unavailable_members: [] }, undefined, null]);
  assert.equal(container.textContent, "");
  assert.equal(screen.queryByRole("status"), null);
});

test("the English copy names the member too", async () => {
  await i18n.changeLanguage("en");
  try {
    mount([{ partial: true, unavailable_members: ["m3"] }]);
    assert.match(screen.getByRole("status").textContent ?? "", /^Member m3 did not answer/);
  } finally {
    await i18n.changeLanguage("zh");
  }
});
