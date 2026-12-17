import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { APIError, apiErrorText } from "../src/apiError.ts";

// A sleep refused because the instances are still waking says so, and how
// long ago their wake was ordered when the server tells (waited_sec).

async function textFor(lng: "en" | "zh", params: Record<string, unknown>) {
  const i18n = createInstance();
  const read = (ns: string) => JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/${ns}.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common: read("common"), deployments: read("deployments") } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return apiErrorText((key, options) => i18n.t(key, options), new APIError("SLEEP_WAKE_IN_FLIGHT", params, "fallback", 409));
}

test("a sleep of instances still waking says how long their wake has waited", async () => {
  assert.equal(
    await textFor("en", { instances: ["a"], waited_sec: 95 }),
    "The instances to be put to sleep are still waking from sleep (the wake was ordered 2 min ago). Try again in a moment, once they are awake.",
  );
  assert.equal(await textFor("zh", { instances: ["a"], waited_sec: 40 }), "要休眠的实例还在从休眠中唤醒（唤醒已下达 40 秒）。请稍后待它们醒来后再试。");
  // A yielding wake's refusal carries the occupants too; the wording is the same.
  assert.equal(
    await textFor("en", { occupants: ["qwen"], woken: [], waited_sec: 30 }),
    "The instances to be put to sleep are still waking from sleep (the wake was ordered 30 s ago). Try again in a moment, once they are awake.",
  );
});

test("without waited_sec the refusal still says to try again once they are awake", async () => {
  assert.equal(await textFor("en", { instances: ["a"] }), "The instances to be put to sleep are still waking from sleep. Try again in a moment, once they are awake.");
  assert.equal(await textFor("zh", { instances: ["a"] }), "要休眠的实例还在从休眠中唤醒。请稍后待它们醒来后再试。");
});

test("with the server's limit the refusal says how long a wake may take before the sleep goes ahead", async () => {
  assert.equal(
    await textFor("en", { instances: ["a"], limit_sec: 600, waited_sec: 95 }),
    "The instances are still waking (ordered 2 min ago). Try again once they are awake; past 10 min the sleep goes ahead anyway.",
  );
  assert.equal(
    await textFor("zh", { occupants: ["qwen"], woken: [], limit_sec: 600 }),
    "实例还在唤醒。醒来后再试，超过 10 分钟仍未醒就照常休眠。",
  );
});
