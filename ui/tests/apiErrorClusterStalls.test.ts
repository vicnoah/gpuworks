import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { productMessageText } from "../src/apiError.ts";

// A member's storage stall warning (ADR 0125) says the problem, the tier that
// covers it and the steps to it; the server sends the steps as a list and
// the reader sees them in order.

async function textFor(lng: "en" | "zh", code: string, params: Record<string, unknown>) {
  const i18n = createInstance();
  const common = JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/common.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return productMessageText((key, options) => i18n.t(key, options), { code, params, message: "fallback" });
}

const base = { tier: "slow-storage", election_timeout_ms: 750, threshold_ms: 600, log_write_max_ms: 2252, loop_late_max_ms: 1580, over_minutes: 12, window_minutes: 15 };

test("a tier to go to is named with the steps to it", async () => {
  const params = { ...base, suggested_tier: "slow-storage@190ms", steps: ["slow-storage@160ms", "slow-storage@190ms"] };
  assert.equal(await textFor("en", "CLUSTER_STALLS_EXCEED_TIER", params),
    "In 12 of the last 15 minutes this member stalled longer than storage tier slow-storage allows (600 ms): log writes up to 2252 ms, main loop up to 1580 ms late. On each member in turn, change the storage tier and restart, going through slow-storage@160ms → slow-storage@190ms.");
  assert.equal(await textFor("zh", "CLUSTER_STALLS_EXCEED_TIER", params),
    "近 15 分钟有 12 分钟停顿超过档位 slow-storage 能容忍的 600 毫秒（写盘最长 2252、主循环晚到 1580 毫秒）。请逐个成员更换存储档位并重启，依次换到 slow-storage@160ms → slow-storage@190ms。");
});

test("a recorded tier that covers the stalls asks for a restart only", async () => {
  const text = await textFor("en", "CLUSTER_STALLS_TIER_RECORDED", { ...base, recorded_tier: "slow-storage@190ms" });
  assert.match(text, /It already records slow-storage@190ms, which covers that: restart this member\.$/);
});

test("stalls longer than any tier name the limit and no tier", async () => {
  const text = await textFor("zh", "CLUSTER_STALLS_TOO_LONG_FOR_ANY_TIER", { ...base, log_write_max_ms: 2543, limit_ms: 2400 });
  assert.equal(text, "近 15 分钟有 12 分钟停顿超过 600 毫秒，最长超过所有档位的上限 2400 毫秒（写盘最长 2543、主循环晚到 1580 毫秒）。请换更快的存储或负载更低的主机。");
});
