"""Exercise the CI change-scope helper offline, in a throwaway git repo, and
hold the premise of its docs-only skip: the suites it skips read nothing
under docs/ or docs-en/."""

import os
import pathlib
import re
import subprocess
import sys
import tempfile
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts" / "ci_change_scope.py"
sys.path.insert(0, str(ROOT / "scripts"))
import ci_change_scope  # noqa: E402

# What a docs-only change skips in ci.yml: the UI tests (ui-test, whose
# first shard also runs these build/ suites) and the L2/L3 Docker suites
# (test/l2, test/l3 and the test environment they start).
SKIPPED_SUITE_DIRS = [
    "ui/src", "ui/tests", "ui/scripts", "test/l2", "test/l3", "internal/testenv",
    "build/host-envs/adapters", "build/runner-images", "build/strata-queue",
]
SKIPPED_SUITE_CONFIG = ["ui/package.json", "ui/vite.config.ts", "ui/vitest.config.ts", "ui/tsconfig.json"]
SOURCE_SUFFIXES = {".go", ".ts", ".tsx", ".js", ".mjs", ".cjs", ".py", ".sh", ".json"}
# A path into the docs trees as code spells it: a relative path climbing out
# to them, a quoted path starting with them, or the bare directory name as an
# argument of a join (filepath.Join(root, "docs"), path.join(root, 'docs')).
# Prose such as "docs/dev/ui.md" in a comment, or a "docs" class name, does
# not read a file and is not matched.
READS_DOCS = re.compile(
    r"""(\.\./)+docs(-en)?(/|["'`])|["'`]docs(-en)?/|[Jj]oin\([^)]*["'`]docs(-en)?["'`]""")


class NeedsCodeSuitesTests(unittest.TestCase):
    def test_docs_pages_and_images_only_skip(self):
        self.assertFalse(ci_change_scope.needs_code_suites(
            ["docs/how-to/a.md", "docs-en/how-to/a.md", "docs/assets/x.png", ""]))

    def test_any_other_file_runs(self):
        for other in ["ui/src/a.tsx", "internal/server/api/x.go", "docs-site/check_translations.py",
                      "docs/reference/data.json", "README.md", "scripts/precheck.sh",
                      "docs-site/a.md", "docsx/a.md", "docs-enx/a.md", "a/docs/b.md"]:
            with self.subTest(other=other):
                self.assertTrue(ci_change_scope.needs_code_suites(["docs/a.md", other]))

    def test_no_files_runs(self):
        self.assertTrue(ci_change_scope.needs_code_suites([]))
        self.assertTrue(ci_change_scope.needs_code_suites([""]))


class WorkflowWiringTests(unittest.TestCase):
    """The ci.yml side of the skip: the suites skip only on an explicit
    code=false from a changes job that succeeded. GitHub prefixes an if
    without a status function with success(), which would skip them when
    changes failed, so the conditions must say !cancelled() and test
    needs.changes.result themselves."""

    def job_if(self, job):
        text = (ROOT / ".github" / "workflows" / "ci.yml").read_text()
        match = re.search(rf"^  {re.escape(job)}:\n(?:(?:    .*|\s*#.*|)\n)*?    if: \$\{{\{{ (.*) \}}\}}$", text, re.M)
        self.assertIsNotNone(match, f"no if: on job {job}")
        return match.group(1)

    def test_skipped_suites_run_when_changes_failed(self):
        scope = "(needs.changes.result != 'success' || needs.changes.outputs.code != 'false')"
        self.assertEqual(self.job_if("ui-test"), f"!cancelled() && !inputs.release_gates && {scope}")
        self.assertEqual(self.job_if("docker-suite"),
                         f"!cancelled() && !inputs.release_gates && needs.ui.result == 'success' && {scope}")


class SkippedSuitesReadNoDocsTests(unittest.TestCase):
    """If this fails, a suite that a docs-only change skips now reads docs/
    or docs-en/: the skip in ci.yml must go (the relaxation's withdrawal
    condition), not this test. The relaxation, its reasons and that
    condition: docs/dev/testing.md, "只改文档的 PR 跳过的套件（门禁放宽）".
    The scan finds paths spelled in the source; a directory name kept in a
    constant and joined elsewhere escapes it."""

    def files(self):
        for rel in SKIPPED_SUITE_DIRS:
            base = ROOT / rel
            if not base.is_dir():
                continue
            for path in base.rglob("*"):
                if "node_modules" in path.parts or not path.is_file():
                    continue
                if path.suffix in SOURCE_SUFFIXES:
                    yield path
        for rel in SKIPPED_SUITE_CONFIG:
            if (ROOT / rel).is_file():
                yield ROOT / rel

    def test_pattern_catches_reads(self):
        for line in ['os.ReadFile(filepath.Join(root, "docs", "a.md"))', "readFileSync('../../docs/a.md')",
                     'open("docs-en/reference/api.md")', 'path.join(root, `docs`)']:
            with self.subTest(line=line):
                self.assertRegex(line, READS_DOCS)
        for line in ["// docs/dev/ui.md keeps such text", "see https://example.invalid/docs/x",
                     'link.classList.contains("docs")', '<a className="docs">']:
            with self.subTest(line=line):
                self.assertNotRegex(line, READS_DOCS)

    def test_skipped_suites_read_no_docs(self):
        hits = []
        scanned = 0
        for path in self.files():
            scanned += 1
            for no, line in enumerate(path.read_text(errors="replace").splitlines(), 1):
                if READS_DOCS.search(line):
                    hits.append(f"{path.relative_to(ROOT)}:{no}: {line.strip()[:120]}")
        self.assertGreater(scanned, 1000, "the skipped suites' sources were not found")
        self.assertEqual(hits, [], "a suite skipped for docs-only changes reads docs/ or docs-en/")


class CLITests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="gpuworks-scope-")
        self.repo = pathlib.Path(self.tmp.name)
        self.env = dict(os.environ, GIT_CONFIG_GLOBAL="/dev/null", GIT_CONFIG_SYSTEM="/dev/null")
        self.git("init", "-q")
        self.write("internal/a.go", "package a\n")
        self.commit("base")
        self.base = self.git("rev-parse", "HEAD").strip()

    def tearDown(self):
        self.tmp.cleanup()

    def git(self, *args):
        return subprocess.run(["git", "-C", str(self.repo), "-c", "user.name=t", "-c", "user.email=t@t",
                               *args], check=True, capture_output=True, text=True, env=self.env).stdout

    def write(self, rel, body):
        path = self.repo / rel
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body)

    def commit(self, msg):
        self.git("add", "-A")
        self.git("commit", "-q", "-m", msg)

    def run_cli(self, *args):
        res = subprocess.run([sys.executable, "-B", str(SCRIPT), *args], cwd=self.repo,
                             capture_output=True, text=True, env=self.env)
        self.assertEqual(res.returncode, 0, res.stderr)
        return res.stdout.split()

    def test_docs_only_branch(self):
        self.write("docs/a.md", "# a\n")
        self.write("docs-en/a.md", "# a\n")
        self.commit("docs")
        self.assertEqual(self.run_cli(self.base), ["code=false"])

    def test_code_branch(self):
        self.write("internal/a.go", "package a\n\nvar X = 1\n")
        self.commit("code")
        self.assertEqual(self.run_cli(self.base), ["code=true"])

    def test_code_and_docs_branch(self):
        self.write("docs/a.md", "# a\n")
        self.write("internal/a.go", "package a\n\nvar X = 1\n")
        self.commit("both")
        self.assertEqual(self.run_cli(self.base), ["code=true"])

    def test_no_base_runs_everything(self):
        self.assertEqual(self.run_cli(), ["code=true"])
        self.assertEqual(self.run_cli(""), ["code=true"])

    def test_unknown_base_runs_everything(self):
        self.assertEqual(self.run_cli("0" * 40), ["code=true"])


if __name__ == "__main__":
    unittest.main()
