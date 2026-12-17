import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { productMessageText, referrerNames } from "../src/apiError.ts";

// A refused deletion lists what still uses the thing by kind, each user
// {id, name}, with how many there are (ADR 0138): a text that names them
// reads their names, and a text that counts them reads the count.

async function textFor(lng: "en" | "zh", code: string, params: Record<string, unknown>) {
  const i18n = createInstance();
  const common = JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/common.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return productMessageText((key, options) => i18n.t(key, options), { code, params, message: "fallback" });
}

const twoDeployments = { deployments: [{ id: 3, name: "chat-a" }, { id: 7, name: "chat-b" }], deployment_count: 2 };

test("a template still used names the deployments and counts them", async () => {
  assert.equal(await textFor("en", "INFERENCE_TEMPLATE_DEPLOYMENT_REFERENCE", twoDeployments),
    "2 deployment(s) still use this template: chat-a, chat-b. Remove those deployments before retrying.");
  assert.equal(await textFor("zh", "INFERENCE_SPEC_DEPLOYMENT_REFERENCE", { ...twoDeployments, spec: "fp8" }),
    "仍有 2 个部署在使用档位「fp8」：chat-a, chat-b。请先移除这些部署，再重试删除。");
});

test("a count above the list is said as the count: the caller sees only its own users", async () => {
  const text = await textFor("en", "INFERENCE_TEMPLATE_DEPLOYMENT_REFERENCE", { deployments: [{ id: 3, name: "chat-a" }], deployment_count: 5 });
  assert.equal(text, "5 deployment(s) still use this template: chat-a. Remove those deployments before retrying.");
});

test("the new refusal codes read in both languages", async () => {
  for (const code of ["PROVIDER_IN_USE", "BENCHMARK_ACTIVE", "CACHE_DELETION_PENDING", "STATE_CHANGED"]) {
    for (const lng of ["en", "zh"] as const) {
      const text = await textFor(lng, code, {});
      assert.notEqual(text, "fallback", `${lng} ${code}`);
      assert.notEqual(text, code, `${lng} ${code}`);
    }
  }
});

test("referrer names skip what is not a named user", () => {
  assert.equal(referrerNames([{ id: 1, name: "a" }, { id: 2 }, null, "x", { id: 3, name: "b" }]), "a, b");
  assert.equal(referrerNames(undefined), "");
  assert.equal(referrerNames("chat-a, chat-b"), "");
});
