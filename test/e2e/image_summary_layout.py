#!/usr/bin/env python3
"""Image summary strip layout on the real server, embedded UI and isolated SQLite.

E2E standard: test/e2e/browser-e2e-testing-standard.md
Build and run both languages: make test-e2e-image-summary-layout
After building the server: python3 test/e2e/image_summary_layout.py --case summary-layout --locale en
Repeat with --locale zh. --server-bin and --artifact-dir use image_catalog_runner.
No management API mocks, agent, registry or container; setup imports three
metadata-only custom versions. The runner retains evidence under secrets/e2e.
"""
from pathlib import Path
from urllib.parse import urlsplit

from playwright.sync_api import expect

from image_catalog_helpers import cleanup, observe, open_custom, read_detail, strings
from image_catalog_runner import run
from platform_token_read_revoke import check, collection


KEYS = ("series", "images", "distributed")


def items(page):
    return [page.get_by_test_id("image-summary-" + key) for key in KEYS]


def assert_layout(page, report, width):
    report["last_step"] = f"summary-layout-{width}"
    page.set_viewport_size({"width": width, "height": 900})
    measured = []
    for key, item in zip(KEYS, items(page)):
        expect(item).to_be_visible()
        expect(item.get_by_text(strings(report["locale"])["page"]["summary"][key], exact=True)).to_be_visible()
        measured.append(item.evaluate("""el => {
          const r = el.getBoundingClientRect();
          return {width:r.width, height:r.height, top:r.top, bottom:r.bottom,
            left:r.left, right:r.right, overflow:el.scrollWidth > el.clientWidth};
        }"""))
    report.setdefault("layout", []).append({"viewport": width, "items": measured})
    check(not any(r["overflow"] for r in measured), f"summary item overflow: {measured}")
    check(all(r["right"] <= width + 1 for r in measured), f"summary item exceeds viewport {width}: {measured}")
    if width >= 1024:
        check(max(r["top"] for r in measured) - min(r["top"] for r in measured) < 1,
              f"desktop summary items are not in one row: {measured}")
        tablist = page.get_by_role("tablist").first.bounding_box()
        check(tablist and abs(measured[0]["top"] - tablist["y"]) <= tablist["height"],
              f"summary strip does not share the tab row at {width}: {tablist} vs {measured}")
    expect(page.get_by_test_id("image-summary-catalogSize")).to_have_count(0)
    expect(page.get_by_test_id("image-summary-localSize")).to_have_count(0)


# Contract: gpuworks/image-catalog/summary-layout
# Mainline: 真实API准备三个自定义版本 → 浏览器刷新并切换来源 → 校验页签同行内联摘要（目录系列/目录版本/节点副本）与三种视口布局 → 刷新回读不变 → 删除自有系列并验证零值空态。
def test_image_summary_layout(page, server, artifacts, report, locale):
    text = strings(locale)
    prefix = "e2e-" + report["run_id"]
    versions = [{"image_ref": f"registry.example/{prefix}:v{i}", "engine_version": str(i),
                 "framework_version": "12.8", "arch": "amd64", "source": "custom"} for i in range(3)]
    report["last_step"] = "seed-three-versions"
    report["fixture_name"] = prefix
    seeded = collection(page.request.post(server.base + "/api/v1/images/import", data={"series": [
        {"name": prefix, "engine": "vllm", "framework": "cuda", "source": "custom", "versions": versions}]}))
    report["remaining_resources"] = [{"series_id": row["id"], "name": row["name"],
        "cleanup": f"DELETE /api/v1/image-series/{row['id']}"} for row in seeded]
    check(len(seeded) == 1, "expected exactly one owned series")
    identity = seeded[0]["id"]
    original = read_detail(page, server.base, identity)
    check(original["version_count"] == 3 and original["present_nodes"] == 0, "fixture counts differ")
    check({v["image_ref"] for v in original["versions"]} == {v["image_ref"] for v in versions}, "fixture refs differ")
    errors, failures, mutations = observe(page)

    def reload_and_verify():
        report["last_step"] = "browser-refresh-custom-summary"
        with page.expect_response(lambda r: urlsplit(r.url).path == "/api/v1/images" and r.request.method == "GET") as series_read, \
             page.expect_response(lambda r: urlsplit(r.url).path == "/api/v1/images/versions" and r.request.method == "GET") as versions_read:
            page.reload()
        listed = [r for r in collection(series_read.value) if r["source"] == "custom"]
        observed = [r for r in collection(versions_read.value) if r["source"] == "custom"]
        check([r["id"] for r in listed] == [identity] and len(observed) == 3, "browser source response differs")
        check({r["image_ref"] for r in observed} == {v["image_ref"] for v in versions}, "browser versions differ")
        open_custom(page, text)
        for item, value in zip(items(page), ["1", "3", "0"]):
            expect(item.get_by_test_id("image-summary-value")).to_have_text(value)
        report["evidence"].append({"layer": "request", "method": "GET", "paths": ["/api/v1/images", "/api/v1/images/versions"],
            "status": [series_read.value.status, versions_read.value.status], "custom_series": 1, "custom_versions": 3})

    with page.expect_response(lambda r: urlsplit(r.url).path == "/api/v1/images/versions" and r.request.method == "GET"):
        page.reload()
    open_custom(page, text)
    for width in (1440, 1024, 390):
        assert_layout(page, report, width)
    reload_and_verify()
    check(read_detail(page, server.base, identity) == original, "read-only summary changed persisted metadata")
    check(not errors and not failures and not mutations, f"unexpected browser errors/HTTP failures/mutations: {errors}, {failures}, {mutations}")
    report["evidence"].extend([{"layer": "persistence", "series_id": identity, "versions": 3, "unchanged_after_reload": True},
        {"layer": "ui", "counts": [1, 3, 0], "layout": report["layout"]}])
    cleanup(page, server.base, identity, report)
    report["remaining_resources"] = []
    with page.expect_response(lambda r: urlsplit(r.url).path == "/api/v1/images/versions" and r.request.method == "GET"):
        page.reload()
    open_custom(page, text)
    for item, value in zip(items(page), ["0", "0", "0"]):
        expect(item.get_by_test_id("image-summary-value")).to_have_text(value)
    assert_layout(page, report, 1440)
    check(not errors and not failures, f"unexpected errors after empty-source check: {errors}, {failures}")
    report["last_step"] = "empty-summary-and-cleanup-verified"
    page.screenshot(path=artifacts.directory / "summary-empty.png")


if __name__ == "__main__":
    raise SystemExit(run({"summary-layout": test_image_summary_layout}, entry_path=Path(__file__),
        product_sources=("ui/src/pages/ImagesPage.tsx", "ui/src/pages/images/ImagesPageOverview.tsx",
                         "ui/src/pages/images/ImageSummaryCards.tsx", "ui/src/pages/images/imageSummary.css",
                         "ui/src/styles.css"), metadata_offline=True))
