// The vendor namespace (src/i18n/locales/<language>/vendor.json) is the
// console's one table of vendor display names. The vendors are the ones the
// server's dictionary lists: the fixture is that endpoint's wire JSON,
// written from internal/accelerator's definitions by
// TestAcceleratorVendorsWireJSONIsTheConsoleFixture, so a vendor added there
// fails here until it has a name in every language.
import assert from "node:assert/strict";
import fs from "node:fs";
import { test } from "node:test";

const localesRoot = new URL("../src/i18n/locales/", import.meta.url);
const fixture = JSON.parse(fs.readFileSync(new URL("./fixtures/accelerator-vendors.json", import.meta.url), "utf8")) as { items: Array<{ id: string }> };
const dictionaryIds = fixture.items.map((entry) => entry.id);
// Words the vendor namespace keeps besides the dictionary's vendors: the
// card of a vendor the server does not list, and an image whose framework
// names no vendor.
const sentinels = ["unknown", "unknownFramework"];

const languages = fs.readdirSync(localesRoot, { withFileTypes: true }).filter((entry) => entry.isDirectory()).map((entry) => entry.name).sort();

function readLocale(language: string, file: string): Record<string, unknown> {
  return JSON.parse(fs.readFileSync(new URL(`${language}/${file}`, localesRoot), "utf8"));
}

// Every string leaf as its path of key segments; a dotted key ("vendor.nvidia")
// splits the same way i18next reads it, so a table cannot hide in a flat key.
function leafPaths(value: Record<string, unknown>, prefix: string[] = []): string[][] {
  return Object.entries(value).flatMap(([key, child]) => {
    const path = [...prefix, ...key.split(".")];
    return child && typeof child === "object" ? leafPaths(child as Record<string, unknown>, path) : [path];
  });
}

/** Leaves of a locale file keyed by a vendor id of the dictionary, as dotted paths. */
function vendorKeyedLeaves(locale: Record<string, unknown>, ids: readonly string[]): string[] {
  return leafPaths(locale).filter((path) => ids.includes(path[path.length - 1])).map((path) => path.join("."));
}

test("the server's dictionary lists vendors, so the guard below has something to check", () => {
  assert.ok(dictionaryIds.length >= 2, `fixture lists ${dictionaryIds.length} vendors`);
  assert.deepEqual(languages, ["en", "zh"]);
});

test("every vendor the server lists has a name in every language, and the vendor namespace names nothing else", () => {
  for (const language of languages) {
    const names = readLocale(language, "vendor.json");
    for (const id of [...dictionaryIds, ...sentinels]) {
      const name = names[id];
      assert.ok(typeof name === "string" && name.trim() !== "", `${language}/vendor.json has no name for ${id}`);
    }
    const extra = Object.keys(names).filter((key) => !dictionaryIds.includes(key) && !sentinels.includes(key));
    assert.deepEqual(extra, [], `${language}/vendor.json names what the server's dictionary does not list`);
  }
});

// The test is the leaf key: a vendor's id as the last key segment of a
// string, in any namespace but vendor. No such leaf exists outside it, so the
// check is exact rather than a guess from values: a page's own copy of the
// names, or any other vendor-keyed table, would grow with every vendor and
// belongs in a namespace named after the enumeration, never in common or a
// page namespace.
test("no namespace but vendor keys text by vendor id", () => {
  for (const language of languages) {
    const files = fs.readdirSync(new URL(`${language}/`, localesRoot)).filter((name) => name.endsWith(".json") && name !== "vendor.json").sort();
    assert.ok(files.includes("common.json"), `${language} has no common.json to check`);
    for (const file of files) {
      assert.deepEqual(vendorKeyedLeaves(readLocale(language, file), dictionaryIds), [], `${language}/${file} keys text by vendor id; vendor names live in vendor.json`);
    }
  }
});

test("the vendor-keyed check finds nested and dotted tables and ignores other keys", () => {
  const ids = ["nvidia", "ascend"];
  assert.deepEqual(vendorKeyedLeaves({ basic: { vendor: { nvidia: "NVIDIA", ascend: "Ascend" } } }, ids), ["basic.vendor.nvidia", "basic.vendor.ascend"]);
  assert.deepEqual(vendorKeyedLeaves({ "vendor.ascend": "昇腾" }, ids), ["vendor.ascend"]);
  assert.deepEqual(vendorKeyedLeaves({ column: { vendor: "Vendor" }, nvidiaDriver: "Driver", note: "NVIDIA cards" }, ids), []);
});
