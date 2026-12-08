import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { APIError, apiErrorText } from "../src/apiError.ts";

// A refused wake says who keeps the memory, as the server's held_by says
// (GWKS-686): awake occupants to stop or sleep, other sleepers to stop, or
// nobody to name. It never asks to "stop or sleep" an empty list.

async function textFor(lng: "en" | "zh", params: Record<string, unknown>) {
  const i18n = createInstance();
  const read = (ns: string) => JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/${ns}.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common: read("common"), deployments: read("deployments") } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return apiErrorText((key, options) => i18n.t(key, options), new APIError("WAKE_INSUFFICIENT_GPU_MEMORY", params, "fallback", 409));
}

const base = { node: "gpu3", gpu_indexes: [0], shortfall_gib: "8.4", can_yield: false };

test("awake occupants are named as what to stop or sleep", async () => {
  const params = { ...base, held_by: "occupants", can_yield: true, occupants: ["newcomer"], sleepers: [] };
  assert.equal(await textFor("en", params), "GPU 0 on gpu3 cannot take the sleeping instance back: 8.4 GiB short. Stop or sleep newcomer first.");
  assert.equal(await textFor("zh", params), "节点 gpu3 的 GPU 0 无法容纳休眠实例唤醒，缺少 8.4 GiB。请先停止或休眠 newcomer。");
});

test("other sleepers keeping their residue are named as what to stop", async () => {
  const params = { ...base, held_by: "sleepers", occupants: [], sleepers: ["big", "small"] };
  assert.equal(await textFor("en", params), "GPU 0 on gpu3 cannot take the sleeping instance back: 8.4 GiB short. The sleeping deployments big, small keep part of its memory; stopping them frees it.");
  assert.equal(await textFor("zh", params), "节点 gpu3 的 GPU 0 无法容纳休眠实例唤醒，缺少 8.4 GiB。休眠中的部署 big、small 仍占着这张卡的部分显存，停止它们可以释放。");
});

test("a shortfall nobody on the card explains names nobody", async () => {
  const params = { ...base, held_by: "unknown", occupants: [], sleepers: [] };
  assert.equal(await textFor("en", params), "GPU 0 on gpu3 cannot take the sleeping instance back: 8.4 GiB short.");
  assert.equal(await textFor("zh", params), "节点 gpu3 的 GPU 0 无法容纳休眠实例唤醒，缺少 8.4 GiB。");
});
