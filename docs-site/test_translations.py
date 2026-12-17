import io
import hashlib
import subprocess
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path
from unittest.mock import patch
from urllib.parse import urljoin

import stage_docs
import check_translations
import translation_markers


class TranslationTest(unittest.TestCase):
    def test_adr_index_rejects_a_different_number_before_recording_review(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            name = "adr/README.md"
            source, translated = root / "docs" / name, root / "docs-en" / name
            for page in (source, translated):
                page.parent.mkdir(parents=True)
            for chinese, english in (("ADR 0091", "ADR 0091"),
                                     ("[ADR 0091](a.md)", "[ADR 0091](b.md)"),
                                     ("ADR 0091", "ADR [0091](b.md)")):
                with self.subTest(chinese=chinese, english=english):
                    source.write_text(f"# 索引\n\n## {chinese}\n提议中\n\n## 编号沿革\n")
                    translated.write_text(f"# Index\n\n## {english}\nProposed\n\n## Numbering history\n")
                    with redirect_stderr(io.StringIO()):
                        check_translations.write(root, [name])
                    self.assertEqual(check_translations.inspect(root)["errors"], [])
                    wrong = translated.read_text().replace("0091", "0092", 1)
                    translated.write_text(wrong)
                    errors = check_translations.inspect(root)["errors"]
                    self.assertEqual(len(errors), 1)
                    self.assertRegex(errors[0], "ADR number mismatch:.*0091.*0092")
                    with self.assertRaisesRegex(SystemExit, "0091.*0092"):
                        check_translations.write(root, [name])
                    self.assertEqual(translated.read_text(), wrong)

    def test_adr_write_normalizes_the_page_path_before_updating_the_english_file(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            source = root / "docs/adr/README.md"
            translated = root / "docs-en/adr/README.md"
            for page in (source, translated):
                page.parent.mkdir(parents=True)
            source.write_text("# 索引\n\n## ADR 0091\n")
            wrong = "# Index\n\n## ADR 0092\n"
            translated.write_text(wrong)
            for path in ("docs/adr/../adr/README.md", "docs-en/adr/../adr/README.md",
                         "adr/../adr/README.md", translated.parent / ".." / "adr" / "README.md"):
                with self.subTest(path=path):
                    with self.assertRaisesRegex(SystemExit, "0091.*0092"):
                        check_translations.write(root, [path])
                    self.assertEqual(translated.read_text(), wrong)

    def test_source_changes_and_modified_commands_require_translation_review(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for name in ("docs", "docs-en", "docs-site"):
                (root / name).mkdir()
            source = root / "docs/guide.md"
            translated = root / "docs-en/guide.md"
            source.write_text("# 指南\n\n```bash\ncurl --fail /healthz\n```\n")
            translated.write_text(translation_markers.render(
                "# Guide\n\n```bash\ncurl --fail /healthz\n```\n",
                translation_markers.section_digests(source.read_text()), {}))
            self.assertEqual(check_translations.inspect(root)["errors"], [])
            source.write_text(source.read_text() + "\n新增的前提条件。\n")
            self.assertIn("source changed", check_translations.inspect(root)["errors"][0])
            translated.write_text(translated.read_text().replace("curl --fail", "curl"))
            self.assertTrue(any("code blocks differ" in error for error in check_translations.inspect(root)["errors"]))

    def test_page_without_marker_is_reported_and_write_records_the_source(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for name in ("docs/how-to", "docs-en/how-to"):
                (root / name).mkdir(parents=True)
            (root / "docs/how-to/install.md").write_text("# 安装\n\n```bash\n# 安装 server\nmake build\n```\n")
            (root / "docs-en/how-to/install.md").write_text("# Install\n\n```bash\n# Install the server\nmake build\n```\n")
            (root / "docs/extra.md").write_text("# 额外\n")
            result = check_translations.inspect(root)
            self.assertEqual(result["missing"], ["extra.md"])
            self.assertEqual(result["errors"], [
                'how-to/install.md: section "# Install": translation source changed or review hash missing',
                "how-to/install.md: code blocks differ",
            ])
            with redirect_stderr(io.StringIO()):
                check_translations.write(root, ["docs/how-to/install.md"])
            self.assertEqual(check_translations.inspect(root)["errors"], ["how-to/install.md: code blocks differ"])
            with redirect_stderr(io.StringIO()):
                check_translations.write(root, ["how-to/install.md"], approve_code_blocks=True)
            self.assertEqual(check_translations.inspect(root)["errors"], [])
            page = (root / "docs-en/how-to/install.md").read_text()
            self.assertTrue(page.startswith(
                "# Install\n\n```bash\n# Install the server\nmake build\n```\n\n<!-- translation-source-sha256: "))
            self.assertIn(" # Install -->\n\n<!-- translation-localized-code-block: ", page)
            # A comment line in a code block is not a heading, so it opens no section.
            self.assertEqual(page.count("translation-source-sha256"), 1)
            self.assertEqual(page.count("translation-localized-code-block"), 1)
            # Rewriting keeps one marker block and leaves the body unchanged.
            with redirect_stderr(io.StringIO()):
                check_translations.write(root, ["docs-en/how-to/install.md"])
            self.assertEqual((root / "docs-en/how-to/install.md").read_text(), page)
            with self.assertRaises(SystemExit):
                check_translations.write(root, ["extra.md"])

    def test_markers_are_validated_and_only_the_trailing_block_counts(self):
        digest = "a" * 64
        stray = "<!-- translation-source-sha256: " + "b" * 64 + " # Guide -->"
        body = f"# Guide\n\n{stray}\n\nProse.\n\n```markdown\n{stray}\n```\n"
        text = translation_markers.render(body, [digest], {}) + "\n"
        self.assertTrue(text.endswith("\n\n<!-- translation-source-sha256: " + digest + " # Guide -->\n\n"))
        self.assertEqual(translation_markers.strip(text), body)
        self.assertEqual(translation_markers.parse(text).section_sha256, [digest])
        # A marker line left in the body, typically by resolving a merge conflict on the
        # block, is reported; the same line inside a code block is page content.
        self.assertEqual(translation_markers.parse(text).problems,
                         ["translation marker on line 3 is outside the trailing block"])
        broken = translation_markers.parse(
            "# Guide\n<!-- translation-source-sha256: xyz -->\n"
            "<!-- translation-localized-code-block: " + digest + " -->\n"
            "<!-- translation-reviewer: someone -->\n")
        self.assertEqual(broken.problems, [
            "malformed translation-source-sha256 marker",
            "malformed translation-localized-code-block marker",
            "unknown translation-reviewer marker",
        ])

    def test_write_settles_a_conflict_in_the_marker_block_and_refuses_one_in_the_text(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for name in ("docs", "docs-en"):
                (root / name).mkdir()
            source, translated = root / "docs/guide.md", root / "docs-en/guide.md"
            source.write_text("# 指南\n\n```bash\n# 检查\nmake test\n```\n\n两个分支各加了一句。\n")
            body = "# Guide\n\n```bash\n# Check\nmake test\n```\n\nBoth branches added a sentence.\n"
            code = "<!-- translation-localized-code-block: " + "c" * 64 + " " + "d" * 64 + " comment -->\n"
            ours = "<!-- translation-source-sha256: " + "a" * 64 + " # Guide -->\n" + code
            theirs = "<!-- translation-source-sha256: " + "b" * 64 + " # Guide -->\n" + code
            base = "<!-- translation-source-sha256: " + "e" * 64 + " # Guide -->\n" + code
            digest = hashlib.sha256(source.read_bytes()).hexdigest()
            for conflict in (
                "<<<<<<< HEAD\n" + ours + "=======\n" + theirs + ">>>>>>> feature\n",
                "<<<<<<< HEAD\n" + ours + "||||||| 4a0f5b4ae\n" + base + "=======\n" + theirs + ">>>>>>> feature\n",
            ):
                translated.write_text(body + "\n" + conflict)
                with redirect_stderr(io.StringIO()):
                    check_translations.write(root, ["guide.md"])
                self.assertEqual(translated.read_text(),
                                 body + "\n<!-- translation-source-sha256: " + digest + " # Guide -->\n\n" + code)
            # The marker block is the only place a conflict is settled for the author.
            for page, text in (
                (translated, "# Guide\n\n<<<<<<< HEAD\nOurs.\n=======\nTheirs.\n>>>>>>> feature\n\n" + ours),
                (translated, "# Guide\n\n<<<<<<< HEAD\nOurs.\n\n" + ours + "=======\nTheirs.\n\n" + theirs + ">>>>>>> feature\n"),
                (source, "# 指南\n\n<<<<<<< HEAD\n我们的。\n=======\n他们的。\n>>>>>>> feature\n"),
            ):
                translated.write_text(body + "\n" + ours)
                page.write_text(text)
                before = translated.read_text()
                with self.assertRaises(SystemExit) as refused:
                    check_translations.write(root, ["guide.md"])
                self.assertIn("merge conflict", str(refused.exception))
                self.assertEqual(translated.read_text(), before)
            # A heading underline is not a conflict.
            self.assertFalse(translation_markers.has_conflict("Title\n=======\n"))
            page = "Title\n=======\n\n" + ours
            self.assertEqual(translation_markers.without_marker_conflict(page), page)

    def test_each_section_records_its_own_review_so_edits_elsewhere_do_not_touch_it(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for name in ("docs", "docs-en"):
                (root / name).mkdir()
            source, translated = root / "docs/guide.md", root / "docs-en/guide.md"
            source.write_text("# 指南\n\n简介。\n\n## 安装\n\n步骤。\n\n### 验证\n\n检查。\n\n#### 细节\n\n细节。\n")
            translated.write_text("# Guide\n\nIntro.\n\n## Install\n\nSteps.\n\n### Verify\n\nCheck.\n\n#### Details\n\nDetails.\n")
            with redirect_stderr(io.StringIO()):
                check_translations.write(root, ["guide.md"])
            reviewed = translated.read_text().splitlines()
            # The page body is untouched; level 4 headings stay inside their level 3 section.
            self.assertEqual(translation_markers.strip(translated.read_text()),
                             "# Guide\n\nIntro.\n\n## Install\n\nSteps.\n\n### Verify\n\nCheck.\n\n#### Details\n\nDetails.\n")
            self.assertEqual(sum("translation-source-sha256" in line for line in reviewed), 3)
            source.write_text(source.read_text().replace("细节。", "更多细节。"))
            self.assertEqual(check_translations.inspect(root)["errors"], [
                'guide.md: section "### Verify": translation source changed or review hash missing',
            ])
            with redirect_stderr(io.StringIO()):
                check_translations.write(root, ["guide.md"])
            rewritten = translated.read_text().splitlines()
            # Only the edited section's line in the block changes, so a merge request editing
            # a section further away changes a different line and merges without conflict.
            changed = [new for old, new in zip(reviewed, rewritten) if old != new]
            self.assertEqual(len(reviewed), len(rewritten))
            self.assertEqual(len(changed), 1)
            self.assertTrue(changed[0].endswith(" ### Verify -->"))
        self.assertNotEqual(translation_markers.section_digests("前言。\n# 指南\n"),
                            translation_markers.section_digests("# 指南\n"))

    def test_blocks_of_two_branches_merge_unless_they_reviewed_the_same_section(self):
        """git merges the blocks of branches that re-reviewed different sections,
        neighbours included; the same section on both sides still conflicts."""
        body = "# Guide\n\n## One\n\nA.\n\n## Two\n\nB.\n\n## Three\n\nC.\n"
        base = ["0" * 64, "1" * 64, "2" * 64, "3" * 64]

        def merge(ours_at, theirs_at):
            with tempfile.TemporaryDirectory() as tmp:
                files = {}
                for name, at in (("base", None), ("ours", ours_at), ("theirs", theirs_at)):
                    digests = list(base)
                    if at is not None:
                        digests[at] = {"ours": "a", "theirs": "b"}[name] * 64
                    files[name] = Path(tmp) / name
                    files[name].write_text(translation_markers.render(body, digests, {}))
                done = subprocess.run(["git", "merge-file", "-p", str(files["ours"]), str(files["base"]),
                                       str(files["theirs"])], capture_output=True, text=True)
                return done.returncode, done.stdout

        for ours_at, theirs_at in ((1, 2), (0, 1), (2, 3), (0, 3)):
            with self.subTest(ours=ours_at, theirs=theirs_at):
                code, merged = merge(ours_at, theirs_at)
                self.assertEqual(code, 0, merged)
                self.assertEqual(translation_markers.parse(merged).section_sha256[ours_at], "a" * 64)
                self.assertEqual(translation_markers.parse(merged).section_sha256[theirs_at], "b" * 64)
        code, merged = merge(1, 1)
        self.assertGreater(code, 0)
        self.assertTrue(translation_markers.has_conflict(merged))

    def test_pages_whose_sections_cannot_be_matched_are_not_recorded_as_reviewed(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            for name in ("docs", "docs-en"):
                (root / name).mkdir()
            (root / "docs/note.md").write_text("没有标题的页面。\n")
            (root / "docs-en/note.md").write_text("A page without headings.\n")
            (root / "docs/guide.md").write_text("# 指南\n\n## 安装\n")
            (root / "docs-en/guide.md").write_text("# Guide\n")
            self.assertEqual(check_translations.inspect(root)["errors"], [
                "guide.md: heading structure changed",
                "note.md: no heading of level 1-3 to record the review under",
            ])
            with self.assertRaises(SystemExit), redirect_stderr(io.StringIO()):
                check_translations.write(root, ["guide.md"])
            self.assertEqual((root / "docs-en/guide.md").read_text(), "# Guide\n")
            # Dropping the last section from both pages leaves every remaining hash
            # valid; the leftover line in the block must still be reported.
            (root / "docs-en/guide.md").write_text("# Guide\n\n## Install\n")
            with redirect_stderr(io.StringIO()):
                check_translations.write(root, ["guide.md"])
            (root / "docs/guide.md").write_text("# 指南\n\n")
            text = (root / "docs-en/guide.md").read_text()
            (root / "docs-en/guide.md").write_text(text.replace("## Install\n", "", 1))
            self.assertEqual(check_translations.inspect(root)["errors"], [
                "guide.md: 2 section review hashes for 1 sections",
                "note.md: no heading of level 1-3 to record the review under",
            ])

    def test_staged_english_pages_drop_the_review_markers(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            source, english, output = root / "docs", root / "docs-en", root / "content"
            for directory, title in ((source, "安装"), (english, "Install")):
                (directory / "how-to").mkdir(parents=True)
                (directory / "README.md").write_text(
                    "# Docs\n### Guides (how-to)\n**Setup**\n- [Install](how-to/install.md)\n")
                (directory / "how-to/install.md").write_text(f"# {title}\n\nGPUWorks.\n")
            page = english / "how-to/install.md"
            page.write_text(translation_markers.render(
                page.read_text(), ["c" * 64], {("d" * 64, "e" * 64): "Reviewed."}))
            with patch.multiple(stage_docs, SOURCE=source, DEST=output, STATIC_ASSETS=root / "assets"), \
                    redirect_stdout(io.StringIO()):
                stage_docs.main()
            staged = (output / "how-to/install.en.md").read_text()
            self.assertIn("GPUWorks.", staged)
            self.assertNotIn("translation-", staged)

    def test_download_stays_in_shared_assets_from_english_page(self):
        body = stage_docs.rewrite_asset_links(
            "[Download](../assets/examples/prompts.jsonl)", Path("tutorials/start.md"), "en"
        )
        href = body.split("](")[1][:-1]
        self.assertEqual(urljoin("https://example.com/docs/en/tutorials/start/", href),
                         "https://example.com/docs/assets/examples/prompts.jsonl")

    def test_display_block_localization_only_accepts_the_reviewed_content(self):
        source = '```mermaid\nflowchart LR\nA["用户"] --> B["server"]\n```'
        translated = source.replace("用户", "User")
        self.assertFalse(check_translations.code_blocks_match(source, translated))
        approved = {(hashlib.sha256(source.encode()).hexdigest(),
                     hashlib.sha256(translated.encode()).hexdigest()): ""}
        self.assertTrue(check_translations.code_blocks_match(source, translated, approved))
        self.assertFalse(check_translations.code_blocks_match(
            source, translated.replace("-->", "---"), approved))
        self.assertFalse(check_translations.code_blocks_match(
            source, translated + "\n```bash\nrm example\n```", approved))

    def test_translated_headings_retain_existing_cross_reference_targets(self):
        source = "# 原文\n\n## 1. 配置 `model`\n\n```bash\n# 注释\n```\n"
        translated = "# Original\n\n## 1. Configure `model`\n\n```bash\n# 注释\n```\n"
        result = stage_docs.preserve_heading_ids(source, translated)
        self.assertIn("## 1. Configure `model` {#1-配置-model}", result)
        self.assertIn("```bash\n# 注释\n```", result)

    def test_omitted_sections_cannot_silently_break_anchor_alignment(self):
        with self.assertRaisesRegex(ValueError, "heading structure"):
            stage_docs.preserve_heading_ids("# 文档\n## 前置条件\n## 安装\n", "# Guide\n## Install\n")

    def test_staging_pairs_languages_without_modifying_chinese_or_inventing_translations(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            source, english, output = root / "docs", root / "docs-en", root / "content"
            for directory in (source, english):
                (directory / "how-to").mkdir(parents=True)
                (directory / "README.md").write_text(
                    "# Docs\n### Guides (how-to)\n**Setup**\n- [Install](how-to/install.md)\n- [Offline](how-to/offline.md)\n"
                )
            (source / "how-to/install.md").write_text("# 安装\n## 准备\n正文。\n")
            (english / "README.md").write_text(
                "# Documentation\n### Tutorials\n- [Start](tutorials/start.md)\n"
                "### How-To Guides\n**Setup**\n- [Install](how-to/install.md)\n- [Offline](how-to/offline.md)\n"
            )
            self.assertEqual(stage_docs.tutorial_weights(english), {"tutorials/start.md": 1})
            (source / "how-to/offline.md").write_text("# 离线\n中文。\n")
            (english / "how-to/install.md").write_text("# Install\n## Prepare\nInstructions.\n")
            for directory, title in ((source, "开始"), (english, "Start")):
                (directory / "tutorials").mkdir()
                (directory / "tutorials/start.md").write_text(f"# {title}\n\nGPUWorks.\n")
            before = {p: p.read_bytes() for p in source.rglob("*.md")}
            with patch.multiple(stage_docs, SOURCE=source, DEST=output, STATIC_ASSETS=root / "assets"), redirect_stdout(io.StringIO()):
                stage_docs.main()
            self.assertTrue((output / "how-to/install.md").exists())
            translated = (output / "how-to/install.en.md").read_text()
            self.assertIn('source_path: "how-to/install.md"', translated)
            self.assertIn("## Prepare {#准备}", translated)
            self.assertFalse((output / "how-to/offline.en.md").exists())
            english_index = (output / "how-to/_index.en.md").read_text()
            self.assertIn("[Install](install/)", english_index)
            self.assertIn('"to": "docs-en/README.md"', english_index)
            self.assertNotIn("[Offline]", english_index)
            for language in ("", ".en"):
                section = (output / f"tutorials/_index{language}.md").read_text()
                self.assertEqual(section.split("---\n", 2)[2], "")
            self.assertEqual(before, {p: p.read_bytes() for p in source.rglob("*.md")})
