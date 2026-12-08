"""Shared browser actions and response checks for image catalog scenarios."""
import json
import re
from urllib.parse import urlsplit

from playwright.sync_api import expect
from local_browser_fixture import ROOT
from platform_token_read_revoke import check, collection


def button(scope, label):
    return scope.get_by_role("button", name=label, exact=True)


def strings(locale):
    return json.loads((ROOT / f"ui/src/i18n/locales/{locale}/images.json").read_text())


def select(control, label):
    control.click()
    expect(control).to_have_attribute("aria-expanded", "true")
    control.page.get_by_role("option", name=label, exact=True).click()
    expect(control).to_have_attribute("aria-expanded", "false")


def archive_method(dialog, form):
    select(dialog.get_by_role("combobox", name=form["method"], exact=True), form["url"]["title"])


def close_button(drawer):
    return drawer.get_by_role("button", name=re.compile(r"^(Close|关闭)$"))


def open_custom(page, text):
    expect(page.get_by_role("heading", name=text["page"]["title"], exact=True)).to_be_visible()
    page.get_by_role("tab", name=text["page"]["tab"]["custom"], exact=True).click()


def imported_series(response):
    check(response.status == 200, f"image import HTTP {response.status}")
    body = response.json()
    check(set(body) == {"items", "total", "ignored_keys"}, "unexpected image import result")
    check(body["ignored_keys"] == [], "catalog fixture imported with ignored fields")
    items = body["items"]
    check(isinstance(items, list) and type(body["total"]) is int and body["total"] == len(items),
          "incorrect image import total")
    return items


def read_detail(page, base, series_id):
    response = page.request.get(f"{base}/api/v1/images/{series_id}")
    check(response.status == 200, "image series detail must return 200")
    body = response.json()
    check(body["id"] == series_id and isinstance(body["versions"], list), "invalid series detail envelope")
    return body


def cleanup(page, base, series_id, report):
    response = page.request.delete(f"{base}/api/v1/image-series/{series_id}")
    check(response.status == 204, "owned series cleanup failed")
    check(not any(s["id"] == series_id for s in collection(page.request.get(base + "/api/v1/images"))), "series leaked")
    check(not any(v["series_id"] == series_id for v in collection(page.request.get(base + "/api/v1/images/versions"))), "version leaked")
    report["evidence"].append({"layer": "cleanup", "series_id": series_id, "remaining_owned_series": 0, "remaining_owned_versions": 0})


def observe(page):
    errors, failures, mutations = [], [], []
    page.on("pageerror", lambda e: errors.append(str(e)))
    page.on("console", lambda m: errors.append(m.text) if m.type == "error" else None)
    page.on("response", lambda r: failures.append({"path": urlsplit(r.url).path, "status": r.status}) if r.status >= 400 else None)
    page.on("request", lambda r: mutations.append({"method": r.method, "path": urlsplit(r.url).path})
        if r.method in {"POST", "PATCH", "PUT", "DELETE"} and urlsplit(r.url).path.startswith(("/api/v1/images", "/api/v1/image-series")) else None)
    return errors, failures, mutations
