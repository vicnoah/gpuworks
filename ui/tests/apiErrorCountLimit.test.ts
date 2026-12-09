import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { APIError, apiErrorText } from "../src/apiError.ts";
import { scheduleText } from "../src/pages/deploy/deploySchedule.ts";

// The server names what a count limit counts by its code (ADR 0102); the
// reader sees the word in their language, the model when the limit is one
// model's cards, and the figures the server computed.

async function translator(lng: "en" | "zh") {
  const i18n = createInstance();
  const read = (ns: string) => JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/${ns}.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common: read("common"), deploy: read("deploy") } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return i18n;
}

async function refusal(lng: "en" | "zh", params: Record<string, unknown>) {
  const i18n = await translator(lng);
  return apiErrorText((key, options) => i18n.t(key, options), new APIError("LIMIT_EXCEEDED", params, "fallback", 409));
}

test("a refusal past a count limit names the dimension and the figures", async () => {
  const cards = { dimension: "cards", level: "tenant", limit: 4, used: 3, asked: 2, notice: { code: "ACME_PLAN", params: { plan: "basic" } } };
  assert.equal(await refusal("en", cards), "This passes the tenant's limit of 4 GPU cards: 3 held, 2 more asked.");
  assert.equal(await refusal("zh", cards), "超出租户上限：GPU 卡数最多 4，已占用 3，本次还需 2。");
  const model = { dimension: "cards", gpu_model: "A100", level: "tenant", limit: 1, used: 1, asked: 1 };
  assert.equal(await refusal("en", model), "This passes the tenant's limit of 1 A100 GPU cards: 1 held, 1 more asked.");
  const memory = { dimension: "gpu_memory_mib", level: "tenant", limit: 81920, used: 40960, asked: 81920 };
  assert.equal(await refusal("zh", memory), "超出租户上限：显存（MiB）最多 81920，已占用 40960，本次还需 81920。");
  assert.equal(await refusal("en", { dimension: "future_dimension", limit: 1, used: 1, asked: 1 }), "This passes the tenant's limit of 1 future_dimension: 1 held, 1 more asked.");
});

test("a replica waiting on a count limit says so with the figures", async () => {
  const i18n = await translator("en");
  const t = ((key: string, options: Record<string, unknown>) => i18n.t(key, { ns: "deploy", ...options })) as never;
  assert.equal(
    scheduleText(t, { code: "count_limit_reached", params: { dimension: "deployments", level: "tenant", limit: 2, used: 2, asked: 1 } }),
    "Waiting: the tenant's limit of 2 deployments is reached (2 held, 1 more needed). Replicas start once the usage drops or the limit is raised; nothing running is stopped.",
  );
});
