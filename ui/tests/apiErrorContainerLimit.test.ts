import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { APIError, apiErrorText } from "../src/apiError.ts";

// The server names the limited resource by its code (deploy.ResourceCPU,
// deploy.ResourceMemory); the reader sees the word in their language, never
// the code.

async function textFor(lng: "en" | "zh", params: Record<string, unknown>) {
  const i18n = createInstance();
  const read = (ns: string) => JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/${ns}.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common: read("common"), deploy: read("deploy") } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return apiErrorText((key, options) => i18n.t(key, options), new APIError("CONTAINER_LIMIT_INVALID", params, "fallback", 400));
}

test("an invalid container limit names the resource in the reader's words", async () => {
  assert.equal(await textFor("en", { resource: "memory", value: -5 }), "The memory limit -5 is not valid. Use 0 to inherit, -1 for no limit, or a positive amount.");
  assert.equal(await textFor("zh", { resource: "memory", value: -5 }), "内存上限的值 -5 无效。0 表示沿用，-1 表示不限，其余填正数。");
  assert.equal(await textFor("en", { resource: "cpu", value: -2 }), "The CPU limit -2 is not valid. Use 0 to inherit, -1 for no limit, or a positive amount.");
  assert.equal(await textFor("zh", { resource: "cpu", value: -2 }), "CPU 上限的值 -2 无效。0 表示沿用，-1 表示不限，其余填正数。");
});
