import assert from "node:assert/strict";
import { test } from "node:test";
import { createInstance } from "i18next";
import en from "../src/i18n/locales/en/vendor.json";
import zh from "../src/i18n/locales/zh/vendor.json";
import { vendorName } from "../src/vendorName.ts";
import { vendorLabel } from "../src/pages/gpus/gpuFormat.ts";
import { setVendorDictionary, vendorDictionary } from "../src/vendors.ts";

// Every page names a vendor through vendorName, whatever namespace its own t
// is bound to: the key names the vendor namespace.
test("vendorName reads the vendor namespace through any page's translate function", async () => {
  assert.ok(vendorDictionary().length > 0, "the fixture dictionary is loaded");
  for (const [lng, vendor] of Object.entries({ en, zh })) {
    const i18n = createInstance();
    await i18n.init({ lng, resources: { [lng]: { vendor, gpus: {} } }, defaultNS: "gpus", initImmediate: false });
    for (const id of vendorDictionary().map((entry) => entry.id)) {
      assert.equal(vendorName(id, i18n.t), vendor[id as keyof typeof vendor], `${lng} ${id}`);
      assert.equal(vendorName(` ${id.toUpperCase()} `, i18n.t), vendor[id as keyof typeof vendor], `${lng} ${id} as sent in capitals`);
      assert.equal(vendorLabel(id, i18n.t), vendorName(id, i18n.t));
    }
    assert.equal(vendorName("unknown", i18n.t), vendor.unknown);
    assert.equal(vendorName("", i18n.t), "—");
    assert.equal(vendorName(undefined, i18n.t), "—");
  }
});

// A vendor without a line in the vendor namespace is called what the
// server's dictionary calls it, and failing that by its id in capitals.
test("a vendor the console has no name for falls back to the server's name, then its id", async () => {
  const i18n = createInstance();
  await i18n.init({ lng: "zh", resources: { zh: { vendor: zh } }, defaultNS: "vendor", initImmediate: false });
  const listed = vendorDictionary();
  try {
    setVendorDictionary([...listed, { id: "newcard", brand: "NewCard", frameworks: [], runtimes: [], features: [] }]);
    assert.equal(vendorName("newcard", i18n.t), "NewCard");
    assert.equal(vendorName("future-vendor", i18n.t), "FUTURE-VENDOR");
  } finally {
    setVendorDictionary(listed);
  }
});
