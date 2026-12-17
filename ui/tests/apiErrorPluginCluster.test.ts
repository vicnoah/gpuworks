import assert from "node:assert/strict";
import fs from "node:fs";
import test from "node:test";
import { createInstance } from "i18next";

import { productMessageText } from "../src/apiError.ts";

// A control-plane cluster refuses plugin installs and upgrades, and a data
// directory with plugins installed cannot become a cluster (ADR 0120's
// amendment of 2026-12-09); the reader sees the reason and, for the second,
// which plugins to uninstall.

async function textFor(lng: "en" | "zh", code: string, params: Record<string, unknown>) {
  const i18n = createInstance();
  const common = JSON.parse(fs.readFileSync(new URL(`../src/i18n/locales/${lng}/common.json`, import.meta.url), "utf8"));
  await i18n.init({ lng, resources: { [lng]: { common } }, defaultNS: "common", interpolation: { escapeValue: false } });
  return productMessageText((key, options) => i18n.t(key, options), { code, params, message: "fallback" });
}

test("an install or upgrade on a cluster says why it is refused", async () => {
  const params = { action: "upgrade", id: "acme_backup" };
  assert.equal(await textFor("en", "PLUGIN_CLUSTER_UNSUPPORTED", params),
    "Plugins cannot be installed or upgraded on a cluster yet: the package would be on one member only.");
  assert.equal(await textFor("zh", "PLUGIN_CLUSTER_UNSUPPORTED", params), "集群上暂不能安装或升级插件：插件包只会在一个成员上。");
});

test("a data directory with plugins names them and the way out", async () => {
  const params = { plugins: "acme_backup,acme_vault" };
  assert.equal(await textFor("en", "CLUSTER_PLUGINS_INSTALLED", params),
    "The data directory has plugins acme_backup,acme_vault, and a cluster cannot carry plugins yet. Uninstall them with gpuworks plugin uninstall, then run the command again.");
  assert.equal(await textFor("zh", "CLUSTER_PLUGINS_INSTALLED", params),
    "数据目录装有插件 acme_backup,acme_vault，集群暂不支持插件。先用 gpuworks plugin uninstall 卸载，再重新执行。");
});
