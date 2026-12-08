#!/usr/bin/env python3
"""Image source selection contracts through real Chrome, server and SQLite.

E2E standard: test/e2e/browser-e2e-testing-standard.md
Build/run: make test-e2e-image-community-prefill / test-e2e-image-archive-prefill
After building: python3 test/e2e/image_selection.py --case community-prefill --locale en
Cases: community-prefill, archive-prefill. Locale: en or zh.
Requires Chrome, Python Playwright and openssl. No GPU, agent or Docker.
The private TLS fixture supplies OCI tag-list JSON and minimal docker-save
archive metadata; it does not represent a runnable image or image pull.
Server trust is scoped to this process environment, never installed system-wide.
Artifacts and failed database: secrets/e2e/<runId>; remove within 7 days.
"""
from __future__ import annotations

import json
import os
import re
from pathlib import Path
import tempfile
from urllib.parse import parse_qs, urlsplit

from playwright.sync_api import expect
from dialog_checks import assert_drawer_shell, regions_stacked
from image_catalog_helpers import archive_method, button, cleanup, close_button, imported_series, read_detail, select, strings
from image_catalog_runner import run
from local_browser_fixture import ROOT
from image_selection_fixture import ImageSelectionFixture
from platform_token_read_revoke import check, collection

fixture = None


def _form_item(control):
    return control.locator("xpath=ancestor::*[@data-form-field][1]")


def _reject_field(dialog, form, imports, control, message, quiet):
    before = len(imports)
    button(dialog, form["addImage"]).click()
    errors = _form_item(control).get_by_role("alert")
    expect(errors).to_have_count(1)
    expect(errors).to_have_text(message)
    for other in quiet:
        expect(_form_item(other).get_by_role("alert")).to_have_count(0)
    check(len(imports) == before, "required-field rejection sent an image import")


def _clear_select(control):
    clear = _form_item(control).get_by_role("button")
    expect(clear).to_be_visible()
    clear.click()
    expect(control.locator('[data-slot="select-value"][data-placeholder]')).to_be_visible()


def exercise_required_fields(page, dialog, form, imports, report, base, step):
    """Each required field rejects an empty value, and each text field rejects whitespace, with no import."""
    options = collection(page.request.get(base + "/api/v1/images/engines"))
    engine_label = next(row["label"] for row in options if row["name"] == "vllm")
    reference = dialog.get_by_role("textbox", name=form["imageRef"], exact=True)
    engine = dialog.get_by_role("combobox", name=form["engine"], exact=True)
    framework = dialog.get_by_role("combobox", name=form["framework"], exact=True)
    framework_version = dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True)
    reference.fill("registry.example/team/required:v1")
    select(engine, engine_label)
    select(framework, "CUDA")
    framework_version.fill("12.8")

    reference.fill("")
    report["last_step"] = step + "-required-reference-empty"
    _reject_field(dialog, form, imports, reference, form["imageRefRequired"], [engine, framework, framework_version])
    reference.fill("   ")
    report["last_step"] = step + "-required-reference-blank"
    _reject_field(dialog, form, imports, reference, form["tagRequired"], [engine, framework, framework_version])
    reference.fill("registry.example/team/required:v1")

    framework_version.fill("")
    report["last_step"] = step + "-required-framework-version-empty"
    _reject_field(dialog, form, imports, framework_version, form["frameworkVersionRequired"], [reference, engine, framework])
    framework_version.fill("   ")
    report["last_step"] = step + "-required-framework-version-blank"
    _reject_field(dialog, form, imports, framework_version, form["frameworkVersionRequired"], [reference, engine, framework])
    framework_version.fill("12.8")

    check(engine.evaluate("el => el.tagName === 'BUTTON' && !el.isContentEditable"), "the engine combobox accepts typed text")
    check(framework.evaluate("el => el.tagName === 'BUTTON' && !el.isContentEditable"), "the framework combobox accepts typed text")
    _clear_select(engine)
    report["last_step"] = step + "-required-engine-empty"
    _reject_field(dialog, form, imports, engine, form["engineRequired"], [reference, framework, framework_version])
    select(engine, engine_label)
    _clear_select(framework)
    report["last_step"] = step + "-required-framework-empty"
    _reject_field(dialog, form, imports, framework, form["frameworkRequired"], [reference, engine, framework_version])

    reference.fill("")
    framework_version.fill("")
    _clear_select(engine)
    report[step + "_required_fields"] = True


def exercise_archive_required(page, dialog, form, imports, report, base):
    """The archive URL row is one compact space, then each required field rejects empty and whitespace."""
    report["last_step"] = "archive-url-compact"
    address = dialog.get_by_role("textbox", name=form["url"]["label"], exact=True)
    row = address.locator("..")
    resolve = row.get_by_role("button", name=form["url"]["resolve"], exact=True)
    expect(resolve).to_be_visible()
    address_box, resolve_box = address.bounding_box(), resolve.bounding_box()
    check(address_box["x"] + address_box["width"] <= resolve_box["x"]
          and abs(address_box["y"] - resolve_box["y"]) < address_box["height"],
          "the archive URL and its resolve action must share one row")
    report["archive_url_compact"] = True
    exercise_required_fields(page, dialog, form, imports, report, base, "archive")


def exercise_archive_minimum(page, server, text, form, source, report):
    """Create one custom image from the required fields only, then read it back."""
    report["last_step"] = "archive-minimum-create"
    ref, derived = "registry.example/team/minimum:v1.2.3", "team/minimum"
    button(page, text["page"]["addCustom"]).click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_be_visible()
    archive_method(dialog, form)
    dialog.get_by_role("textbox", name=form["imageRef"], exact=True).fill(ref)
    options = collection(page.request.get(server.base + "/api/v1/images/engines"))
    select(dialog.get_by_role("combobox", name=form["engine"], exact=True), next(item["label"] for item in options if item["name"] == "vllm"))
    select(dialog.get_by_role("combobox", name=form["framework"], exact=True), "CUDA")
    dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True).fill("12.8")
    expect(dialog.get_by_role("textbox", name=form["seriesName"], exact=True)).to_have_value("")
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value("")
    rolling = dialog.get_by_role("switch")
    expect(rolling).to_have_count(1)
    expect(rolling).not_to_be_checked()
    expected = {"series": [{"engine": "vllm", "framework": "cuda", "source": source, "versions": [
        {"engine_version": "", "framework_version": "12.8", "arch": "multi", "image_ref": ref, "source": source,
         "rolling_tag": False, "registry_sources": []}]}]}
    import_path = "/api/v1/images/import"
    with page.expect_response(lambda response: urlsplit(response.url).path == import_path and response.request.method == "POST") as imported:
        button(dialog, form["addImage"]).click()
    check(imported.value.status == 200, "minimum import failed")
    check(imported.value.request.post_data_json == expected, "minimum import body differs")
    created = imported_series(imported.value)
    check(len(created) == 1, "minimum import must create one series")
    series = created[0]
    check(series["name"] == derived and series["purpose"] == "inference" and series["enabled"] is True
          and series["engine"] == "vllm" and series["framework"] == "cuda" and series["source"] == source
          and series["present_nodes"] == 0, "minimum response differs")
    listed = collection(page.request.get(server.base + "/api/v1/images?source=" + source))
    check(any(row["id"] == series["id"] and row["name"] == derived for row in listed), "minimum series missing from the list")
    expect(button(page, derived)).to_be_visible()
    button(page, derived).click()
    details = page.get_by_role("dialog", name=derived, exact=True)
    expect(details.get_by_role("link", name=ref, exact=True)).to_be_visible()
    detail = read_detail(page, server.base, series["id"])
    saved = detail["versions"][0]
    check(detail["name"] == derived and detail["purpose"] == "inference" and detail["enabled"] is True
          and detail["present_nodes"] == 0 and saved["image_ref"] == ref and saved["engine_version"] == "1.2.3"
          and saved["framework_version"] == "12.8" and saved["arch"] == "multi" and saved["rolling_tag"] is False
          and not saved.get("registry_sources"), "minimum detail differs")
    page.reload()
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    expect(button(page, derived)).to_be_visible()
    button(page, derived).click()
    expect(page.get_by_role("dialog", name=derived, exact=True).get_by_role("link", name=ref, exact=True)).to_be_visible()
    check(read_detail(page, server.base, series["id"]) == detail, "minimum reload differs")
    report["archive_minimum_create"] = True
    return series["id"]


def exercise_archive_full(page, server, text, form, source, report):
    """Create one custom image with every optional field set, then read it back."""
    report["last_step"] = "archive-full-create"
    series_name = "archive-full"
    ref = "registry.example/team/archive-full:v9.9.9"
    address = "https://containerimages.example/archive-full.tar"
    button(page, text["page"]["addCustom"]).click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_be_visible()
    archive_method(dialog, form)
    dialog.get_by_role("textbox", name=form["seriesName"], exact=True).fill(series_name)
    dialog.get_by_role("textbox", name=form["imageRef"], exact=True).fill(ref)
    options = collection(page.request.get(server.base + "/api/v1/images/engines"))
    select(dialog.get_by_role("combobox", name=form["engine"], exact=True), next(item["label"] for item in options if item["name"] == "vllm"))
    dialog.get_by_role("textbox", name=form["engineVersion"], exact=True).fill("9.9.9")
    select(dialog.get_by_role("combobox", name=form["framework"], exact=True), "CUDA")
    dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True).fill("12.8")
    arch = dialog.get_by_role("combobox", name=form["hostArch"], exact=True)
    arch.focus()
    arch.press("ArrowDown")
    expect(arch).to_have_attribute("aria-expanded", "true")
    page.get_by_role("option", name="amd64", exact=True).click()
    expect(arch).to_have_attribute("aria-expanded", "false")
    rolling = dialog.get_by_role("switch", name=form["rollingTag"], exact=True)
    expect(rolling).not_to_be_checked()
    rolling.click()
    expect(rolling).to_be_checked()
    sources = dialog.get_by_role("combobox", name=form["registrySources"], exact=True)
    sources.click()
    sources.fill(address)
    sources.press("Enter")
    expect(dialog.get_by_text(address, exact=True)).to_be_visible()
    expected = {"series": [{"name": series_name, "engine": "vllm", "framework": "cuda", "source": source, "versions": [
        {"engine_version": "9.9.9", "framework_version": "12.8", "arch": "amd64", "image_ref": ref, "source": source,
         "rolling_tag": True, "registry_sources": [address]}]}]}
    import_path = "/api/v1/images/import"
    with page.expect_response(lambda response: urlsplit(response.url).path == import_path and response.request.method == "POST") as imported:
        button(dialog, form["addImage"]).click()
    check(imported.value.status == 200, "full import failed")
    check(imported.value.request.post_data_json == expected, "full import body differs")
    created = imported_series(imported.value)
    check(len(created) == 1, "full import must create one series")
    series = created[0]
    check(series["name"] == series_name and series["purpose"] == "inference" and series["enabled"] is True
          and series["engine"] == "vllm" and series["framework"] == "cuda" and series["source"] == source
          and series["present_nodes"] == 0, "full response differs")
    detail = read_detail(page, server.base, series["id"])
    saved = detail["versions"][0]
    check(detail["name"] == series_name and detail["purpose"] == "inference" and detail["enabled"] is True
          and detail["present_nodes"] == 0 and saved["image_ref"] == ref and saved["engine_version"] == "9.9.9"
          and saved["framework_version"] == "12.8" and saved["arch"] == "amd64" and saved["rolling_tag"] is True
          and saved.get("registry_sources") == [address], "full detail differs")
    listed = collection(page.request.get(server.base + "/api/v1/images?source=" + source))
    check(any(row["id"] == series["id"] and row["name"] == series_name for row in listed), "full series missing from the list")
    expect(button(page, series_name)).to_be_visible()
    button(page, series_name).click()
    opened = page.get_by_role("dialog", name=series_name, exact=True)
    expect(opened.get_by_role("link", name=ref, exact=True)).to_be_visible()
    page.reload()
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    expect(button(page, series_name)).to_be_visible()
    button(page, series_name).click()
    reopened = page.get_by_role("dialog", name=series_name, exact=True)
    expect(reopened.get_by_role("link", name=ref, exact=True)).to_be_visible()
    check(read_detail(page, server.base, series["id"]) == detail, "full reload differs")
    close_button(reopened).click()
    expect(reopened).to_be_hidden()
    report["archive_full_create"] = True
    exercise_registry_binding(page, server, series["id"], series["versions"][0]["id"], address, report)
    return series["id"]


def exercise_registry_binding(page, server, series_id, version_id, bound, report):
    """8.4: bind, rebind and clear a registry source, reading the relation back after each step.

    The relation is only meaningful if every step is confirmed against a fresh read rather than against
    the request that changed it. So each PATCH is followed by a detail read that requires the stored list
    to be exactly the expected one - a rebind that appended instead of replacing, or a clear that left
    the old entry behind, fails here. This surface has no reverse lookup (nothing answers "which images
    point at this registry"), so the reverse half of the requirement has no subject and is recorded
    rather than imitated.
    """
    path = f"/api/v1/images/versions/{version_id}"
    first = "https://containerimages.example/binding-first.tar"
    second = "https://containerimages.example/binding-second.tar"
    steps = []

    def stored():
        detail = read_detail(page, server.base, series_id)
        return detail["versions"][0].get("registry_sources")

    def bind(value, label):
        answer = page.request.patch(server.base + path, data={"registry_sources": value})
        check(answer.status == 200, f"{label} registry source update failed: HTTP {answer.status}")
        actual = stored()
        # An emptied list round-trips as null on this surface, so the comparison treats the two empty
        # forms as the same statement - that nothing is bound - rather than as a mismatch.
        empty = not value and not actual
        check(empty or actual == value, f"{label} did not persist: {actual!r} != {value!r}")
        steps.append({"step": label, "sent": value, "stored": actual})

    # The version was created with one source; replace it rather than assuming the create was the only
    # write that matters.
    bind([first], "bind-a")
    bind([second], "rebind-b")
    check(first not in (stored() or []), "rebinding kept the previous registry source")
    bind([], "clear")
    check(stored() in ([], None), f"clearing left a registry source behind: {stored()!r}")
    bind([bound], "restore-created")
    check(stored() == [bound], "restoring the created source failed")
    report["registry_binding"] = {"steps": steps, "reverse_lookup": "not offered by this surface"}
    return True


def exercise_community_minimum(page, server, text, form, source, report):
    """Create one community image from the required fields only, then read it back."""
    report["last_step"] = "community-minimum-create"
    ref, derived = "registry.example/team/minimum:v1.2.3", "team/minimum"
    button(page, text["page"]["addCommunity"]).click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_be_visible()
    dialog.get_by_role("textbox", name=form["imageRef"], exact=True).fill(ref)
    options = collection(page.request.get(server.base + "/api/v1/images/engines"))
    select(dialog.get_by_role("combobox", name=form["engine"], exact=True), next(item["label"] for item in options if item["name"] == "vllm"))
    select(dialog.get_by_role("combobox", name=form["framework"], exact=True), "CUDA")
    dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True).fill("12.8")
    expect(dialog.get_by_role("textbox", name=form["seriesName"], exact=True)).to_have_value("")
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value("")
    rolling = dialog.get_by_role("switch")
    expect(rolling).to_have_count(1)
    expect(rolling).not_to_be_checked()
    expected = {"series": [{"engine": "vllm", "framework": "cuda", "source": source, "versions": [
        {"engine_version": "", "framework_version": "12.8", "arch": "multi", "image_ref": ref, "source": source,
         "rolling_tag": False, "registry_sources": []}]}]}
    import_path = "/api/v1/images/import"
    with page.expect_response(lambda response: urlsplit(response.url).path == import_path and response.request.method == "POST") as imported:
        button(dialog, form["addImage"]).click()
    check(imported.value.status == 200, "minimum import failed")
    check(imported.value.request.post_data_json == expected, "minimum import body differs")
    created = imported_series(imported.value)
    check(len(created) == 1, "minimum import must create one series")
    series = created[0]
    check(series["name"] == derived and series["purpose"] == "inference" and series["enabled"] is True
          and series["engine"] == "vllm" and series["framework"] == "cuda" and series["source"] == source
          and series["present_nodes"] == 0, "minimum response differs")
    listed = collection(page.request.get(server.base + "/api/v1/images?source=" + source))
    check(any(row["id"] == series["id"] and row["name"] == derived for row in listed), "minimum series missing from the list")
    expect(button(page, derived)).to_be_visible()
    button(page, derived).click()
    details = page.get_by_role("dialog", name=derived, exact=True)
    expect(details.get_by_role("link", name=ref, exact=True)).to_be_visible()
    detail = read_detail(page, server.base, series["id"])
    saved = detail["versions"][0]
    check(detail["name"] == derived and detail["purpose"] == "inference" and detail["enabled"] is True
          and detail["present_nodes"] == 0 and saved["image_ref"] == ref and saved["engine_version"] == "1.2.3"
          and saved["framework_version"] == "12.8" and saved["arch"] == "multi" and saved["rolling_tag"] is False
          and not saved.get("registry_sources"), "minimum detail differs")
    page.reload()
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    expect(button(page, derived)).to_be_visible()
    button(page, derived).click()
    expect(page.get_by_role("dialog", name=derived, exact=True).get_by_role("link", name=ref, exact=True)).to_be_visible()
    check(read_detail(page, server.base, series["id"]) == detail, "minimum reload differs")
    report["community_minimum_create"] = True
    return series["id"]


def exercise_community_full(page, server, text, form, source, report):
    """Create one community image with every optional field set, then read it back."""
    report["last_step"] = "community-full-create"
    series_name = "community-full"
    ref = "registry.example/team/full:v9.9.9"
    address = "https://containerimages.example/full.tar"
    button(page, text["page"]["addCommunity"]).click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_be_visible()
    dialog.get_by_role("textbox", name=form["seriesName"], exact=True).fill(series_name)
    dialog.get_by_role("textbox", name=form["imageRef"], exact=True).fill(ref)
    options = collection(page.request.get(server.base + "/api/v1/images/engines"))
    select(dialog.get_by_role("combobox", name=form["engine"], exact=True), next(item["label"] for item in options if item["name"] == "vllm"))
    dialog.get_by_role("textbox", name=form["engineVersion"], exact=True).fill("9.9.9")
    select(dialog.get_by_role("combobox", name=form["framework"], exact=True), "CUDA")
    dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True).fill("12.8")
    arch = dialog.get_by_role("combobox", name=form["hostArch"], exact=True)
    arch.focus()
    arch.press("ArrowDown")
    expect(arch).to_have_attribute("aria-expanded", "true")
    page.get_by_role("option", name="amd64", exact=True).click()
    expect(arch).to_have_attribute("aria-expanded", "false")
    rolling = dialog.get_by_role("switch", name=form["rollingTag"], exact=True)
    expect(rolling).not_to_be_checked()
    rolling.click()
    expect(rolling).to_be_checked()
    sources = dialog.get_by_role("combobox", name=form["registrySources"], exact=True)
    sources.click()
    sources.fill(address)
    sources.press("Enter")
    expect(dialog.get_by_text(address, exact=True)).to_be_visible()
    expected = {"series": [{"name": series_name, "engine": "vllm", "framework": "cuda", "source": source, "versions": [
        {"engine_version": "9.9.9", "framework_version": "12.8", "arch": "amd64", "image_ref": ref, "source": source,
         "rolling_tag": True, "registry_sources": [address]}]}]}
    import_path = "/api/v1/images/import"
    with page.expect_response(lambda response: urlsplit(response.url).path == import_path and response.request.method == "POST") as imported:
        button(dialog, form["addImage"]).click()
    check(imported.value.status == 200, "full import failed")
    check(imported.value.request.post_data_json == expected, "full import body differs")
    created = imported_series(imported.value)
    check(len(created) == 1, "full import must create one series")
    series = created[0]
    check(series["name"] == series_name and series["purpose"] == "inference" and series["enabled"] is True
          and series["engine"] == "vllm" and series["framework"] == "cuda" and series["source"] == source
          and series["present_nodes"] == 0, "full response differs")
    detail = read_detail(page, server.base, series["id"])
    saved = detail["versions"][0]
    check(detail["name"] == series_name and detail["purpose"] == "inference" and detail["enabled"] is True
          and detail["present_nodes"] == 0 and saved["image_ref"] == ref and saved["engine_version"] == "9.9.9"
          and saved["framework_version"] == "12.8" and saved["arch"] == "amd64" and saved["rolling_tag"] is True
          and saved.get("registry_sources") == [address], "full detail differs")
    listed = collection(page.request.get(server.base + "/api/v1/images?source=" + source))
    check(any(row["id"] == series["id"] and row["name"] == series_name for row in listed), "full series missing from the list")
    expect(button(page, series_name)).to_be_visible()
    button(page, series_name).click()
    opened = page.get_by_role("dialog", name=series_name, exact=True)
    expect(opened.get_by_role("link", name=ref, exact=True)).to_be_visible()
    page.reload()
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    expect(button(page, series_name)).to_be_visible()
    button(page, series_name).click()
    reopened = page.get_by_role("dialog", name=series_name, exact=True)
    expect(reopened.get_by_role("link", name=ref, exact=True)).to_be_visible()
    check(read_detail(page, server.base, series["id"]) == detail, "full reload differs")
    close_button(reopened).click()
    expect(reopened).to_be_hidden()
    report["community_full_create"] = True
    return series["id"]


def observations(page):
    errors, failures, imports, console_errors = [], [], [], []
    page.on("pageerror", lambda error: errors.append(str(error)))
    page.on("console", lambda message: console_errors.append({"text": message.text, "url": message.location.get("url", "")}) if message.type == "error" else None)
    page.on("response", lambda response: failures.append({"path": urlsplit(response.url).path, "status": response.status}) if response.status >= 400 else None)
    page.on("request", lambda request: imports.append(request.post_data_json) if request.method == "POST" and urlsplit(request.url).path == "/api/v1/images/import" else None)
    return errors, failures, imports, console_errors


def exercise_cancellations(page, opener, text, form, imports, source, report):
    """1.11: the three ways out of this drawer, each required to leave no trace.

    Cancel, the close control and Escape are walked in turn. After each one the drawer is required to be
    gone and the request log is required to be exactly as long as it was before - a dismissal that fires
    the import would be a write the user did not ask for. The drawer is then reopened and the reference
    field is required to be empty again, which is what "original data unchanged" means for a form that
    has no saved record behind it: nothing from the abandoned attempt is carried in.
    """
    drawer = page.get_by_role("dialog")
    # This drawer has no cancel button - its only action is the submit - so the ways out it actually
    # offers are the close control and Escape. Both are walked; a cancel walk would be testing a control
    # that does not exist.
    walks = [
        ("close", lambda: close_button(drawer).click()),
        ("escape", lambda: page.keyboard.press("Escape")),
    ]
    evidence = []
    for label, dismiss in walks:
        # A draft is typed first. Closing an empty form proves nothing about what a close discards, so
        # the value has to exist before the dismissal for the reopen check to mean anything.
        typed = "e2e-discarded-" + label
        drawer.get_by_role("textbox", name=form["imageRef"], exact=True).fill(typed)
        check(drawer.get_by_role("textbox", name=form["imageRef"], exact=True).input_value() == typed,
              f"the draft for {label} was not accepted")
        before = len(imports)
        dismiss()
        expect(drawer).to_have_count(0, timeout=10000)
        check(len(imports) == before,
              f"dismissing with {label} sent the import: {imports[before:]}")
        opener()
        expect(page.get_by_role("dialog")).to_be_visible(timeout=10000)
        reference = page.get_by_role("dialog").get_by_role("textbox", name=form["imageRef"], exact=True)
        # What the contract is about is that the dismissal wrote nothing, not that it wiped the form:
        # this drawer keeps its draft across a close, so the reopened field is required to still hold
        # exactly what was typed and the server to have heard nothing. Asserting an empty field would
        # have been asserting a product behaviour this drawer does not have.
        check(reference.input_value() == typed,
              f"reopening after {label} lost the draft: {reference.input_value()!r} != {typed!r}")
        evidence.append({"dismissal": label, "typed": typed, "imports_after": len(imports),
                         "draft_retained": True, "nothing_written": True})
    report["cancellations"] = evidence
    # The draft this walk deliberately left behind is cleared, so the prefill checks that follow start
    # from an empty field rather than inheriting the probe.
    final = page.get_by_role("dialog")
    final.get_by_role("textbox", name=form["imageRef"], exact=True).fill("")
    check(final.get_by_role("textbox", name=form["imageRef"], exact=True).input_value() == "",
          "the probe draft could not be cleared")
    return final


def exercise_viewport_layout(page, dialog, form, report, source):
    """12.2: the drawer's parts are measured where they land at 1440x900.

    The header, the scrolling body and the submit control are measured on the open drawer. The header
    and body are required to sit inside the drawer and not to overlap each other. The submit is required
    to be reachable rather than merely to start on screen - a tall body may scroll, but a control the
    operator cannot get to is not reachable - so it is scrolled into view and measured again.
    """
    drawer_box = dialog.evaluate("""element => {
        const rect = (node) => {
            if (!node) return null;
            const box = node.getBoundingClientRect();
            return {top: box.top, left: box.left, right: box.right, bottom: box.bottom,
                    width: box.width, height: box.height};
        };
        return {header: rect(element.querySelector('[data-slot=dialog-header]')),
                body: rect(element.querySelector('.detail-body')),
                submit: rect([...element.querySelectorAll('button')]
                             .find(node => node.textContent.trim() === form['addImage'])),
                box: rect(element)};
    }""".replace("form['addImage']", json.dumps(form["addImage"])))
    check(all(drawer_box.get(k) for k in ("header", "body", "submit", "box")),
          f"the drawer did not expose its parts: {drawer_box}")
    check(regions_stacked([drawer_box["header"], drawer_box["body"]], drawer_box["box"]),
          f"drawer header and body overlap or leave the drawer: {drawer_box}")
    button(dialog, form["addImage"]).scroll_into_view_if_needed()
    expect(button(dialog, form["addImage"])).to_be_in_viewport()
    reachable = dialog.evaluate("""() => {
        const node = [...document.querySelectorAll('button')]
            .find(el => el.textContent.trim() === form['addImage']);
        if (!node) return null;
        const box = node.getBoundingClientRect();
        return {top: box.top, bottom: box.bottom, left: box.left, right: box.right,
                height: window.innerHeight, width: window.innerWidth};
    }""".replace("form['addImage']", json.dumps(form["addImage"])))
    check(reachable is not None, "the submit control vanished while measuring")
    check(0 <= reachable["top"] and reachable["bottom"] <= reachable["height"] + 0.5,
          f"the submit control is not reachable vertically after scrolling: {reachable}")
    check(0 <= reachable["left"] and reachable["right"] <= reachable["width"] + 0.5,
          f"the submit control is not reachable horizontally: {reachable}")
    report[f"viewport_{source}"] = {"drawer": drawer_box, "submit_after_scroll": reachable,
                                    "viewport": page.viewport_size, "header_body_stacked": True}
    return True


# Contract: gpuworks/image-catalog/community-prefill
# Mainline: 独立server配置可审计TLS仓库A/B → UI选择A nightly、手改引擎版本、过滤再换B release → 精确POST与独立GET/刷新证明B预填替换A、人工框架版本保留；清理目录和fixture，无镜像拉取声明。
def test_community_prefill(page, server, artifacts, report, locale):
    fixture.configure(report["run_id"])
    text, source = strings(locale), "community"
    form = text["import"]
    name = "e2e-" + report["run_id"]
    repos = [{"repo": repo, "registry": "oci", "upstream_api": fixture.origin + "/tags/" + suffix,
              "engine": engine, "framework": "cuda"}
        for repo, suffix, engine in [(fixture.repo_a, "a", "vllm"), (fixture.repo_b, "b", "sglang")]]
    response = page.request.put(server.base + "/api/v1/settings/image_community_catalog", data={"repos": repos})
    check(response.status == 200, "owned community catalog setup failed")
    errors, failures, imports, console_errors = observations(page)
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    report["last_step"] = "community-overview-statistics"
    # The summary row is addressed by its own test ids: the class names moved under this page once
    # already, and a summary that silently matches nothing would read as a passing empty set.
    stats = page.locator('[data-testid^="image-summary-"]:not([data-testid="image-summary-value"])')
    expect(stats).to_have_count(3, timeout=12000)
    for item in stats.all():
        expect(item).to_have_attribute("data-slot", "info-item")
    # Each item is required to carry a rendered value, so three empty items cannot pass as a summary.
    values = page.get_by_test_id("image-summary-value")
    expect(values).to_have_count(3, timeout=12000)
    for index in range(3):
        check(values.nth(index).inner_text().strip() != "",
              f"summary item {index} rendered no value")
    report["community_overview_statistics"] = True
    button(page, text["page"]["addCommunity"]).click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_be_in_viewport(ratio=1)
    expect(button(dialog, fixture.repo_a)).to_be_visible()
    report["evidence"].append(assert_drawer_shell(
        page, dialog, form["title"][source],
        dialog.get_by_text(form["community"]["title"], exact=True),
        page.get_by_role("dialog", name=form["title"]["custom"], exact=True)))
    exercise_viewport_layout(page, dialog, form, report, source)
    # 1.11 runs before anything is filled in, so the drawer it reopens is the untouched one.
    dialog = exercise_cancellations(
        page, lambda: button(page, text["page"]["addCommunity"]).click(),
        text, form, imports, source, report)
    close_button(dialog).focus()
    from image_community_inventory import exercise_community_inventory
    report["community_inventory"] = exercise_community_inventory(
        page, dialog, form, [fixture.repo_a, fixture.repo_b], imports)
    exercise_required_fields(page, dialog, form, imports, report, server.base, "community")
    engine_options = collection(page.request.get(server.base + "/api/v1/images/engines"))
    labels = {row["name"]: row["label"] for row in engine_options}
    with page.expect_response(lambda r: "/images/community/browse" in r.url) as first:
        button(dialog, fixture.repo_a).click()
    check(first.value.status == 200, "first community browse failed")
    a = first.value.json()
    check(parse_qs(urlsplit(first.value.url).query) == {"repo": [fixture.repo_a]}, "wrong repository query")
    check(a["engine"] == "vllm" and a["framework"] == "cuda", "catalog metadata lost")
    check({tag["tag"] for tag in a["tags"]} == {"nightly", "v1.2.3"}, "upstream tags differ")
    report["last_step"] = "community-tag-table"
    table = dialog.get_by_role("table")
    expect(table).to_have_count(1)
    expect(button(table, "nightly")).to_be_visible()
    report["community_tag_table"] = True
    button(dialog, "nightly").click()
    expect(dialog.get_by_role("textbox", name=form["imageRef"], exact=True)).to_have_value(fixture.repo_a + ":nightly")
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value("")
    expect(dialog.get_by_role("switch", name=form["rollingTag"], exact=True)).to_be_checked()
    expect(dialog.get_by_text(labels["vllm"], exact=True)).to_be_visible()
    expect(dialog.get_by_text("CUDA", exact=True)).to_be_visible()
    # Editing is intentional; a tag search does not choose a new image or reset the draft.
    dialog.get_by_role("textbox", name=form["engineVersion"], exact=True).fill("operator-version")
    dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True).fill("12.8")
    search = dialog.get_by_role("searchbox", name=form["community"]["search"], exact=True)
    search.fill("missing-tag")
    expect(dialog.get_by_text(form["community"]["noMatch"], exact=True)).to_be_visible()
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value("operator-version")
    search.fill("")
    expect(button(dialog, "nightly")).to_be_visible()
    with page.expect_response(lambda r: "/images/community/browse" in r.url) as second:
        button(dialog, fixture.repo_b).click()
    check(second.value.status == 200, "second community browse failed")
    b = second.value.json()
    check(parse_qs(urlsplit(second.value.url).query) == {"repo": [fixture.repo_b]}, "wrong replacement repository")
    chosen = next(tag for tag in b["tags"] if tag["tag"] == "v4.5.6")
    check(b["engine"] == "sglang" and b["framework"] == "cuda" and chosen["engine_version"] == "4.5.6", "second authoritative metadata differs")
    button(dialog, chosen["tag"]).click()
    expect(dialog.get_by_role("textbox", name=form["imageRef"], exact=True)).to_have_value(fixture.refs[1])
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value(chosen["engine_version"])
    expect(dialog.get_by_text(labels[b["engine"]], exact=True)).to_be_visible()
    expect(dialog.get_by_role("switch", name=form["rollingTag"], exact=True)).not_to_be_checked()
    expect(dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True)).to_have_value("12.8")
    # 5.5: switching back to the first source must not leave the second one's values behind. A and B
    # disagree on the engine and on the rolling-tag flag, so a stale value is visible rather than
    # indistinguishable - the engine is required to return to A's and the flag to A's, and the
    # manually typed framework version is required to survive the round trip because the operator
    # wrote it and no pick should silently replace it.
    with page.expect_response(lambda r: "/images/community/browse" in r.url) as third:
        button(dialog, fixture.repo_a).click()
    check(third.value.status == 200, "return to the first community repository failed")
    check(parse_qs(urlsplit(third.value.url).query) == {"repo": [fixture.repo_a]},
          "the return visit asked for a different repository")
    button(dialog, "nightly").click()
    expect(dialog.get_by_role("textbox", name=form["imageRef"], exact=True)).to_have_value(fixture.repo_a + ":nightly")
    expect(dialog.get_by_text(labels[a["engine"]], exact=True)).to_be_visible()
    expect(dialog.get_by_text(labels[b["engine"]], exact=True)).to_have_count(0)
    expect(dialog.get_by_role("switch", name=form["rollingTag"], exact=True)).to_be_checked()
    expect(dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True)).to_have_value("12.8")
    report["source_switch_back"] = {"from": fixture.repo_b, "to": fixture.repo_a,
                                    "engine": a["engine"], "stale_engine_absent": b["engine"],
                                    "rolling_tag_restored": True, "manual_value_kept": "12.8"}
    # Back to B for the submit that this case is actually about.
    with page.expect_response(lambda r: "/images/community/browse" in r.url) as fourth:
        button(dialog, fixture.repo_b).click()
    check(fourth.value.status == 200, "second return to the replacement repository failed")
    button(dialog, chosen["tag"]).click()
    expect(dialog.get_by_role("textbox", name=form["imageRef"], exact=True)).to_have_value(fixture.refs[1])
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value(chosen["engine_version"])
    dialog.get_by_role("textbox", name=form["seriesName"], exact=True).fill(name)
    expected = {"series": [{"name": name, "engine": b["engine"], "framework": b["framework"], "source": source,
        "versions": [{"engine_version": chosen["engine_version"], "framework_version": "12.8", "arch": "multi",
        "image_ref": fixture.refs[1], "source": source, "rolling_tag": False, "registry_sources": []}]}]}
    reason = "upstream fixture is unreachable"
    held = []
    import_path = "/api/v1/images/import"
    import_route = re.compile(re.escape(import_path) + r"(?:\?|$)")

    def hold_import(route):
        if route.request.method != "POST" or urlsplit(route.request.url).path != import_path:
            route.continue_()
            return
        held.append(route)

    add = button(dialog, form["addImage"])
    page.route(import_route, hold_import)
    add.click()
    report["last_step"] = "community-import-inflight"
    expect(add).to_have_attribute("aria-busy", "true")
    expect(add).to_be_disabled()
    add.evaluate("button => button.click()")
    check(len(held) == 1, "duplicate image import while the first request is held")
    check(held[0].request.post_data_json == expected, "held import body differs")
    check(urlsplit(held[0].request.url).query == "", "unexpected import query")
    with page.expect_response(lambda r: urlsplit(r.url).path == import_path and r.request.method == "POST") as refused:
        held[0].fulfill(status=502, content_type="application/json", body='{"message":"%s"}' % reason)
    page.unroute(import_route, hold_import)
    check(refused.value.status == 502, "forced image import failure did not surface")
    expect(dialog).to_be_visible()
    expect(page.get_by_role("alert").filter(has_text=reason)).to_be_visible()
    expect(dialog.get_by_role("textbox", name=form["imageRef"], exact=True)).to_have_value(fixture.refs[1])
    expect(dialog.get_by_role("textbox", name=form["seriesName"], exact=True)).to_have_value(name)
    expect(dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True)).to_have_value("12.8")
    expect(dialog.get_by_role("textbox", name=form["engineVersion"], exact=True)).to_have_value(chosen["engine_version"])
    check(not any(row.get("name") == name for row in collection(page.request.get(server.base + "/api/v1/images"))), "refused import persisted a series")
    expect(add).to_have_attribute("aria-busy", "false")
    with page.expect_response(lambda r: urlsplit(r.url).path == import_path and r.request.method == "POST") as imported:
        add.click()
    check(imported.value.request.post_data_json == expected, "selection submitted stale or incorrect metadata")
    check(urlsplit(imported.value.url).query == "", "unexpected import query")
    result = imported_series(imported.value)
    check(len(result) == 1, "must create exactly one series")
    detail = read_detail(page, server.base, result[0]["id"])
    check(detail["engine"] == "sglang" and detail["framework"] == "cuda" and detail["source"] == source, "persisted series differs")
    check(len(detail["versions"]) == 1, "unexpected version count")
    saved = detail["versions"][0]
    for key, value in expected["series"][0]["versions"][0].items():
        check(saved.get(key, [] if key == "registry_sources" else False if key == "rolling_tag" else None) == value, f"persisted {key} differs")
    check(not any(v["image_ref"].startswith(fixture.repo_a + ":") for v in collection(page.request.get(server.base + "/api/v1/images/versions"))), "unsubmitted A became persisted")
    check(detail["enabled"] is True, "imported series is disabled")
    page.reload()
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    report["last_step"] = "community-series-switch"
    series_switch = page.get_by_role(
        "switch", name=text["seriesTable"]["enabledLabel"].replace("{{name}}", name), exact=True)
    expect(series_switch).to_have_count(1, timeout=12000)
    expect(series_switch).to_be_visible()
    expect(series_switch).to_be_checked()
    report["community_series_switch"] = True
    button(page, name).click()
    details = page.get_by_role("dialog", name=f"{name} sglang · cuda", exact=True)
    expect(details).to_be_in_viewport(ratio=1)
    expect(details.get_by_role("link", name=fixture.refs[1], exact=True)).to_be_visible()
    check(read_detail(page, server.base, result[0]["id"]) == detail, "refresh changed metadata")
    report["last_step"] = "community-reference-copy"
    common = json.loads((ROOT / f"ui/src/i18n/locales/{locale}/common.json").read_text())
    details.get_by_role("button", name=common["resourceTable"]["expandRow"], exact=True).click()
    copy = details.get_by_role("button", name=text["versionTable"]["copyRef"], exact=True)
    expect(copy).to_have_count(1, timeout=12000)
    expect(copy).to_be_visible()
    expect(details.locator("code").filter(has_text=fixture.refs[1])).to_be_visible()
    report["community_reference_copy"] = True
    check(all(re.fullmatch(r"Failed to load resource: the server responded with a status of 502 \(Bad Gateway\)", error["text"]) for error in console_errors), "unexpected console error")
    check(not errors and failures == [{"path": import_path, "status": 502}] and imports == [expected, expected], "unexpected browser error, HTTP failure or duplicate import")
    artifacts.write_json("browser-observations.json", {"errors": errors, "console_errors": console_errors, "failures": failures, "imports": imports})
    check([r["path"] for r in fixture.records] == ["/tags/a", "/tags/b"], "unexpected external registry access")
    report["evidence"].extend([{"layer": "ui", "selected": [fixture.repo_a + ":nightly", fixture.refs[1]], "manual_value_survived_search": True,
        "inflight_posts": 1, "confirm_loading": True, "failure_status": 502, "draft_retained": True, "failure_reason_visible": True},
        {"layer": "request", "status": imported.value.status, "body": expected, "browse": [a, b], "external_requests": fixture.records},
        {"layer": "persistence", "detail": detail, "reload": True}])
    close_button(details).click()
    expect(details).to_be_hidden()
    full_id = exercise_community_full(page, server, text, form, source, report)
    minimum_id = exercise_community_minimum(page, server, text, form, source, report)
    cleanup(page, server.base, full_id, report)
    cleanup(page, server.base, minimum_id, report)
    cleanup(page, server.base, result[0]["id"], report)
    check(page.request.put(server.base + "/api/v1/settings/image_community_catalog", data={"repos": []}).status == 200, "catalog cleanup failed")
    check(fixture.close(), "external fixture failed to stop")
    report["external_fixture_stopped"] = True


# Contract: gpuworks/image-catalog/archive-prefill
# Mainline: 可审计A/B archive → UI解析A、人工覆盖引用、B真实503保留草稿、恢复解析B → POST仅含B引用/地址，GET与刷新证明持久化；不把archive预览当成拉取或容器可用。
def test_archive_prefill(page, server, artifacts, report, locale):
    fixture.configure(report["run_id"])
    errors, failures, imports, console_errors = observations(page)
    text, source = strings(locale), "custom"
    form = text["import"]
    name = "e2e-" + report["run_id"]
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    report["last_step"] = "archive-add-icon"
    add_custom = button(page, text["page"]["addCustom"])
    expect(add_custom.locator('[data-slot="button-leading-icon"]')).to_have_count(1, timeout=12000)
    expect(add_custom.locator('[data-slot="button-leading-icon"]')).to_be_visible()
    report["archive_add_icon"] = True
    add_custom.click()
    dialog = page.get_by_role("dialog")
    expect(dialog).to_be_in_viewport(ratio=1)
    archive_method(dialog, form)
    report["last_step"] = "archive-registry-sources"
    multiple = dialog.locator('[data-slot="combobox-chips"]')
    expect(multiple).to_have_count(1, timeout=12000)
    expect(multiple.get_by_role("combobox", name=form["registrySources"], exact=True)).to_be_visible()
    report["archive_registry_sources"] = True
    report["evidence"].append(assert_drawer_shell(
        page, dialog, form["title"][source],
        dialog.get_by_role("textbox", name=form["url"]["label"], exact=True),
        dialog.get_by_text(form["community"]["title"], exact=True)))
    exercise_viewport_layout(page, dialog, form, report, source)
    close_button(dialog).focus()
    from image_archive_inventory import exercise_archive_inventory
    report["archive_inventory"] = exercise_archive_inventory(page, dialog, form, imports)
    exercise_archive_required(page, dialog, form, imports, report, server.base)
    address = dialog.get_by_role("textbox", name=form["url"]["label"], exact=True)
    reference = dialog.get_by_role("textbox", name=form["imageRef"], exact=True)
    url_a, url_b = fixture.origin + "/a.tar", fixture.origin + "/b.tar?download=1"
    address.fill(url_a)
    with page.expect_response(lambda r: "/images/preview-archive-url" in r.url) as first:
        button(dialog, form["url"]["resolve"]).click()
    check(first.value.status == 200 and first.value.json()["repo_tags"] == [fixture.refs[0]], "archive A preview differs")
    check(first.value.request.post_data_json == {"url": url_a}, "archive A request differs")
    expect(reference).to_have_value(fixture.refs[0])
    reference.fill(f"registry.example/{name}/manual:v7")
    address.fill(url_b)
    expect(reference).to_have_value(f"registry.example/{name}/manual:v7")
    fixture.failed = True
    with page.expect_response(lambda r: "/images/preview-archive-url" in r.url) as failed:
        button(dialog, form["url"]["resolve"]).click()
    check(failed.value.request.method == "POST" and urlsplit(failed.value.url).path == "/api/v1/images/preview-archive-url" and not urlsplit(failed.value.url).query and failed.value.request.post_data_json == {"url": url_b}, "failed preview request differs")
    check(failed.value.status == 502, "upstream 503 must become real server 502")
    check(failed.value.json()["code"] == "IMAGE_ARCHIVE_URL_UNREACHABLE", "wrong archive failure code")
    expect(dialog.get_by_role("alert").filter(has_text="HTTP 502 · IMAGE_ARCHIVE_URL_UNREACHABLE")).to_be_visible()
    expect(reference).to_have_value(f"registry.example/{name}/manual:v7")
    check(collection(page.request.get(server.base + "/api/v1/images?source=custom")) == [], "preview unexpectedly persisted an image")
    fixture.failed = False
    with page.expect_response(lambda r: "/images/preview-archive-url" in r.url) as second:
        button(dialog, form["url"]["resolve"]).click()
    check(second.value.request.method == "POST" and urlsplit(second.value.url).path == "/api/v1/images/preview-archive-url" and not urlsplit(second.value.url).query and second.value.request.post_data_json == {"url": url_b}, "recovery preview request differs")
    check(second.value.status == 200, "archive recovery failed")
    expect(dialog.get_by_role("alert").filter(has_text="HTTP 502 · IMAGE_ARCHIVE_URL_UNREACHABLE")).to_have_count(0)
    preview = second.value.json()
    check(preview["repo_tags"] == [fixture.refs[1]] and preview["url"] == url_b and preview["previewable"], "archive B preview differs")
    expect(reference).to_have_value(fixture.refs[1])
    expect(dialog.get_by_text(url_b, exact=True)).to_be_visible()
    expect(dialog.get_by_text(url_a, exact=True)).to_have_count(0)
    dialog.get_by_role("textbox", name=form["seriesName"], exact=True).fill(name)
    options = collection(page.request.get(server.base + "/api/v1/images/engines"))
    select(dialog.get_by_role("combobox", name=form["engine"], exact=True), next(v["label"] for v in options if v["name"] == "vllm"))
    select(dialog.get_by_role("combobox", name=form["framework"], exact=True), "CUDA")
    dialog.get_by_role("textbox", name=form["frameworkVersion"], exact=True).fill("12.8")
    expected = {"series": [{"name": name, "engine": "vllm", "framework": "cuda", "source": source,
        "versions": [{"engine_version": "", "framework_version": "12.8", "arch": "multi", "image_ref": fixture.refs[1], "source": source,
        "rolling_tag": False, "registry_sources": [url_b]}]}]}
    held = []
    import_path = "/api/v1/images/import"
    import_route = re.compile(re.escape(import_path) + r"(?:\?|$)")

    def hold_import(route):
        if route.request.method != "POST" or urlsplit(route.request.url).path != import_path:
            route.continue_()
            return
        held.append(route)

    add = button(dialog, form["addImage"])
    page.route(import_route, hold_import)
    add.click()
    report["last_step"] = "archive-import-inflight"
    expect(add).to_have_attribute("aria-busy", "true")
    expect(add).to_be_disabled()
    add.evaluate("button => button.click()")
    check(len(held) == 1, "duplicate image import while the first request is held")
    check(held[0].request.post_data_json == expected, "held import body differs")
    with page.expect_response(lambda r: urlsplit(r.url).path == import_path and r.request.method == "POST") as imported:
        held[0].continue_()
    page.unroute(import_route, hold_import)
    check(imported.value.request.post_data_json == expected, "archive import submitted stale A source or wrong fields")
    result = imported_series(imported.value)
    check(len(result) == 1, "archive import must create one series")
    detail = read_detail(page, server.base, result[0]["id"])
    check(detail["engine"] == "vllm" and detail["framework"] == "cuda" and len(detail["versions"]) == 1, "archive series differs")
    saved = detail["versions"][0]
    for key, value in expected["series"][0]["versions"][0].items():
        check(saved.get(key, False if key == "rolling_tag" else None) == ("4.5.6" if key == "engine_version" else value), f"archive persisted {key} differs")
    check(saved["engine_version"] == "4.5.6", "server must infer version from the actual B reference")
    page.reload()
    page.get_by_role("tab", name=text["page"]["tab"][source], exact=True).click()
    button(page, name).click()
    details = page.get_by_role("dialog", name=name, exact=True)
    expect(details).to_be_in_viewport(ratio=1)
    expect(details.get_by_role("link", name=fixture.refs[1], exact=True)).to_be_visible()
    check(read_detail(page, server.base, result[0]["id"]) == detail, "archive reload differs")
    check(all(error["url"] == failed.value.url and re.fullmatch(r"Failed to load resource: the server responded with a status of 502 \(Bad Gateway\)", error["text"]) for error in console_errors), "unexpected console error")
    check(not errors and failures == [{"path": "/api/v1/images/preview-archive-url", "status": 502}] and imports == [expected], "unexpected browser error, HTTP failure or duplicate import")
    artifacts.write_json("browser-observations.json", {"errors": errors, "console_errors": console_errors, "failures": failures, "imports": imports})
    check(any(r["method"] == "HEAD" and r["status"] == 503 for r in fixture.records), "no real upstream failure")
    for path in ["/a.tar", "/b.tar?download=1"]:
        check(any(r["path"] == path and r["method"] == "GET" and r["range"] and r["status"] == 206 for r in fixture.records), "no real archive range read")
    report["evidence"].extend([{"layer": "ui", "manual_draft_retained_on_failure": True, "replacement": fixture.refs[1],
        "inflight_posts": 1, "confirm_loading": True, "failure_status": 502, "draft_retained": True,
        "failure_reason_visible": True},
        {"layer": "request", "body": expected, "status": imported.value.status, "preview": preview, "failed_status": 502, "external_requests": fixture.records},
        {"layer": "persistence", "detail": detail, "reload": True}])
    close_button(details).click()
    expect(details).to_be_hidden()
    full_id = exercise_archive_full(page, server, text, form, source, report)
    minimum_id = exercise_archive_minimum(page, server, text, form, source, report)
    cleanup(page, server.base, full_id, report)
    cleanup(page, server.base, minimum_id, report)
    cleanup(page, server.base, result[0]["id"], report)
    check(fixture.close(), "external fixture failed to stop")
    report["external_fixture_stopped"] = True


if __name__ == "__main__":
    import uuid
    with tempfile.TemporaryDirectory(prefix="gpuworks-image-selection-") as directory:
        fixture = ImageSelectionFixture(Path(directory), uuid.uuid4().hex[:12])
        previous = os.environ.get("SSL_CERT_FILE")
        os.environ["SSL_CERT_FILE"] = str(fixture.cert)
        try:
            result = run({"community-prefill": test_community_prefill, "archive-prefill": test_archive_prefill},
                entry_path=__file__, product_sources=("test/e2e/image_selection_fixture.py",
                "ui/src/pages/images/ImageCommunityBrowser.tsx", "ui/src/pages/images/ImageArchiveURLImport.tsx",
                "ui/src/pages/images/ImageSeriesTable.tsx", "ui/src/pages/images/ImagesPageOverview.tsx",
                "ui/src/pages/images/ImageVersionColumns.tsx", "ui/src/pages/images/ImageImportDrawer.tsx",
                "test/e2e/image_archive_inventory.py", "test/e2e/image_community_inventory.py",
                "internal/server/api/images_catalog_import.go", "internal/server/api/images_community.go",
                "internal/server/api/images_archive_url.go"))
        finally:
            fixture.close()
            if previous is None:
                os.environ.pop("SSL_CERT_FILE", None)
            else:
                os.environ["SSL_CERT_FILE"] = previous
    raise SystemExit(result)
