"""Exercise scripts/ha_guards.py and make test-ha-guards offline: the helper
bundle fetch and its refusals, the guard selection through a real go list,
the verdict on go test -json output, and the make recipe's exit status."""

import io
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tarfile
import tempfile
import textwrap
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))
import ha_guards  # noqa: E402

PATCHED_GO_MOD = "module github.com/canonical/go-dqlite/v3\n\ngo 1.13\n"


def fake_helper(path, protocol, code=0):
    path.write_text("#!/bin/sh\n[ \"$1\" = version ] || exit 9\necho '{\"protocol\":%d}'\nexit %d\n" % (protocol, code))
    path.chmod(0o755)


def tree(root, protocol=1, client="v3.0.4"):
    """A source tree with just what fetch reads: go.mod and the protocol file."""
    (root / "internal/server/cluster").mkdir(parents=True)
    (root / "internal/server/cluster/database_helper_protocol.go").write_text(
        "package cluster\n\nconst HelperProtocolVersion = %d\n" % protocol)
    (root / "go.mod").write_text("module gpuworks.ai/gpuworks\n\ngo 1.26.11\n\nrequire (\n\tgithub.com/canonical/go-dqlite/v3 %s\n)\n" % client)
    return root


def bundle(path, protocol=1, client="v3.0.4", reports=None, extra=None, manifest=True):
    with tempfile.TemporaryDirectory() as staging:
        staging = pathlib.Path(staging)
        if manifest:
            (staging / "bundle.json").write_text(json.dumps({"protocol": protocol, "go_dqlite": client}))
        fake_helper(staging / "gpuworks-dqlite", protocol if reports is None else reports)
        (staging / "go-dqlite").mkdir()
        (staging / "go-dqlite/go.mod").write_text(PATCHED_GO_MOD)
        with tarfile.open(path, "w:gz") as out:
            for item in sorted(staging.iterdir()):
                out.add(item, arcname=item.name)
            if extra:
                info = tarfile.TarInfo(extra)
                data = b"x"
                info.size = len(data)
                out.addfile(info, io.BytesIO(data))


class ProtocolAndClientTests(unittest.TestCase):
    def test_reads_this_trees_protocol_version(self):
        text = (ROOT / "internal/server/cluster/database_helper_protocol.go").read_text()
        version = ha_guards.helper_protocol()
        self.assertIn("const HelperProtocolVersion = %d\n" % version, text)

    def test_reads_the_go_dqlite_release_go_mod_requires(self):
        self.assertRegex(ha_guards.required_go_dqlite(ROOT / "go.mod"), r"^v3\.\d+\.\d+$")

    def test_refuses_a_go_mod_that_replaces_go_dqlite(self):
        with tempfile.TemporaryDirectory() as directory:
            go_mod = pathlib.Path(directory) / "go.mod"
            go_mod.write_text("module x\n\nrequire github.com/canonical/go-dqlite/v3 v3.0.4\n\nreplace github.com/canonical/go-dqlite/v3 => ./x\n")
            with self.assertRaisesRegex(ha_guards.Refusal, "replaces"):
                ha_guards.required_go_dqlite(go_mod)


class FetchTests(unittest.TestCase):
    def setUp(self):
        self.scratch = pathlib.Path(tempfile.mkdtemp(prefix="ha-guards-test-"))
        self.addCleanup(shutil.rmtree, self.scratch)
        self.root = tree(self.scratch / "src")
        (self.scratch / "store/protocol-1").mkdir(parents=True)
        self.archive = self.scratch / "store/protocol-1/bundle.tar.gz"
        self.env = {"HA_HELPER_URL": (self.scratch / "store").as_uri() + "/protocol-{protocol}/bundle.tar.gz"}
        self.out = self.scratch / "out"

    def fetch(self, **env):
        return ha_guards.fetch(self.out, {**self.env, **env}, self.root)

    def test_fetches_the_bundle_for_this_protocol_and_names_its_parts(self):
        bundle(self.archive)
        lines = self.fetch()
        self.assertEqual(lines, ["GPUWORKS_DQLITE_BIN=%s" % (self.out / "gpuworks-dqlite").resolve(),
                                 "GPUWORKS_DQLITE_CLIENT_MODULE=%s" % (self.out / "go-dqlite").resolve()])

    def test_the_protocol_version_chooses_the_location(self):
        bundle(self.archive)
        (self.root / "internal/server/cluster/database_helper_protocol.go").write_text(
            "package cluster\n\nconst HelperProtocolVersion = 2\n")
        with self.assertRaisesRegex(ha_guards.Refusal, "cannot download the helper bundle for protocol 2: URLError"):
            self.fetch()

    def test_a_failed_download_never_prints_the_url(self):
        secret = "s3cr3t-token"
        with self.assertRaises(ha_guards.Refusal) as caught:
            self.fetch(HA_HELPER_URL=(self.scratch / "nowhere").as_uri() + "/" + secret + "/{protocol}")
        self.assertNotIn(secret, str(caught.exception))

    def test_refusals(self):
        cases = [
            ("no url", {"HA_HELPER_URL": ""}, {}, "HA_HELPER_URL is not set"),
            ("no placeholder", {"HA_HELPER_URL": "file:///x/bundle.tar.gz"}, {}, r"has no \{protocol\}"),
            ("bad header", {"HA_HELPER_HEADER": "no-colon"}, {}, "one 'Name: value' header"),
            ("bundle for another protocol", {}, {"protocol": 2}, "bundle is for helper protocol 2, this tree speaks 1"),
            ("helper speaks another protocol", {}, {"reports": 3}, "helper reports protocol 3"),
            ("client from another release", {}, {"client": "v3.0.5"}, "patched from 'v3.0.5', go.mod requires v3.0.4"),
            ("no manifest", {}, {"manifest": False}, "no bundle.json"),
            ("member outside the directory", {}, {"extra": "../escape"}, ""),
        ]
        for name, env, shape, message in cases:
            with self.subTest(name):
                if self.out.exists():
                    shutil.rmtree(self.out)
                bundle(self.archive, **shape)
                with self.assertRaisesRegex((ha_guards.Refusal, tarfile.TarError), message):
                    self.fetch(**env)
                self.assertFalse((self.scratch / "escape").exists())

    def test_refuses_a_directory_that_is_not_empty(self):
        bundle(self.archive)
        self.out.mkdir()
        (self.out / "left").write_text("x")
        with self.assertRaisesRegex(ha_guards.Refusal, "not empty"):
            self.fetch()


class WorkTests(unittest.TestCase):
    def test_writes_a_workspace_replacing_go_dqlite_with_the_patched_copy(self):
        with tempfile.TemporaryDirectory() as directory:
            directory = pathlib.Path(directory)
            (directory / "sdk").mkdir()
            (directory / "sdk/go.mod").write_text(PATCHED_GO_MOD)
            ha_guards.work(directory / "w/go.work", directory / "sdk")
            go_line = next(l for l in (ROOT / "go.mod").read_text().splitlines() if l.startswith("go "))
            self.assertEqual((directory / "w/go.work").read_text(),
                             "%s\n\nuse %s\n\nreplace github.com/canonical/go-dqlite/v3 => %s\n" % (go_line, ROOT, (directory / "sdk").resolve()))

    def test_refuses_a_directory_that_is_not_go_dqlite(self):
        with tempfile.TemporaryDirectory() as directory:
            directory = pathlib.Path(directory)
            with self.assertRaisesRegex(ha_guards.Refusal, "is missing"):
                ha_guards.work(directory / "go.work", directory)
            (directory / "go.mod").write_text("module example.com/other\n")
            with self.assertRaisesRegex(ha_guards.Refusal, "not a copy"):
                ha_guards.work(directory / "go.work", directory)


FIXTURE = {
    "plain_test.go": "package p\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n",
    "cluster_test.go": "//go:build linux && dqlite\n\npackage p\n\nimport \"testing\"\n\nfunc TestCluster(t *testing.T) {}\n\nfunc TestMain(m *testing.M) {}\n\nfunc FuzzCluster(f *testing.F) {}\n\nfunc helper(t *testing.T) {}\n",
    "matrix_test.go": "//go:build linux && dqlite && hamatrix\n\npackage p\n\nimport \"testing\"\n\nfunc TestMatrix(t *testing.T) {}\n",
    "stub_test.go": "//go:build !linux || !dqlite\n\npackage p\n\nimport \"testing\"\n\nfunc TestStub(t *testing.T) {}\n",
    "mount_test.go": "//go:build linux && dqlite && mounttests\n\npackage p\n\nimport \"testing\"\n\nfunc TestMount(t *testing.T) {}\n",
    "p.go": "package p\n",
}


@unittest.skipUnless(shutil.which("go") and sys.platform == "linux", "needs go on Linux")
class SelectTests(unittest.TestCase):
    def test_a_guard_is_a_test_only_the_dqlite_tag_brings_in(self):
        with tempfile.TemporaryDirectory() as directory:
            directory = pathlib.Path(directory)
            (directory / "go.mod").write_text("module example.com/f\n\ngo 1.22\n")
            (directory / "p").mkdir()
            for name, text in FIXTURE.items():
                (directory / "p" / name).write_text(text)
            env = {**os.environ, "GOWORK": "off", "GOFLAGS": "-mod=mod", "GOTOOLCHAIN": "local"}
            saved = os.getcwd()
            saved_env = dict(os.environ)
            os.chdir(directory)
            os.environ.clear()
            os.environ.update(env)
            try:
                want = {
                    "all": ["example.com/f/p\tFuzzCluster", "example.com/f/p\tTestCluster", "example.com/f/p\tTestMatrix"],
                    "matrix": ["example.com/f/p\tTestMatrix"],
                    "rest": ["example.com/f/p\tFuzzCluster", "example.com/f/p\tTestCluster"],
                }
                for part, guards in want.items():
                    with self.subTest(part):
                        out = directory / ("out-" + part)
                        ha_guards.select(out, part, "dqlite,nosqlite3,tenantguard,hamatrix", ["./..."])
                        self.assertEqual(sorted((out / "guards.tsv").read_text().splitlines()), guards)
                        self.assertEqual((out / "packages.txt").read_text(), "example.com/f/p\n")
                        names = sorted({g.split("\t")[1] for g in guards})
                        self.assertEqual((out / "run.txt").read_text(), "^(%s)$\n" % "|".join(names))
                with self.assertRaisesRegex(ha_guards.Refusal, "must include dqlite"):
                    ha_guards.select(directory / "x", "all", "nosqlite3,hamatrix", ["./..."])
                with self.assertRaisesRegex(ha_guards.Refusal, "no guard"):
                    ha_guards.select(directory / "x", "matrix", "dqlite,nosqlite3", ["./..."])
            finally:
                os.chdir(saved)
                os.environ.clear()
                os.environ.update(saved_env)


def event(action, test="", package="example.com/f/p", output=None, elapsed=0.1):
    record = {"Action": action, "Package": package}
    if test:
        record["Test"] = test
    if output is not None:
        record["Output"] = output
    if action in ("pass", "fail", "skip"):
        record["Elapsed"] = elapsed
    return json.dumps(record)


GUARDS = "example.com/f/p\tTestCluster\nexample.com/f/p\tTestMatrix\n"


class CheckTests(unittest.TestCase):
    def verdict(self, lines):
        with tempfile.TemporaryDirectory() as directory:
            directory = pathlib.Path(directory)
            (directory / "test.json").write_text("\n".join(lines) + "\n")
            (directory / "guards.tsv").write_text(GUARDS)
            out = io.StringIO()
            ok = ha_guards.check(directory / "test.json", directory / "guards.tsv", out)
            return ok, out.getvalue()

    def test_every_guard_passed(self):
        ok, text = self.verdict([event("pass", "TestCluster"), event("pass", "TestMatrix/E1"), event("pass", "TestMatrix"),
                                 "not json", event("pass")])
        self.assertTrue(ok, text)
        self.assertIn("2 guards: 2 passed, 0 skipped, 0 failed, 0 did not report; 0 NO-DATA cells", text)

    def test_a_skipped_guard_fails_the_run(self):
        for name, lines in [
            ("top-level", [event("output", "TestCluster", output="    x_test.go:9: no helper\n"), event("skip", "TestCluster"), event("pass", "TestMatrix")]),
            ("subtest", [event("pass", "TestCluster"), event("skip", "TestMatrix/E1"), event("pass", "TestMatrix")]),
        ]:
            with self.subTest(name):
                ok, text = self.verdict(lines)
                self.assertFalse(ok, text)
                self.assertIn("skipped (a skipped guard is a failure here)", text)
        ok, text = self.verdict([event("output", "TestCluster", output="    x_test.go:9: no helper\n"), event("skip", "TestCluster"), event("pass", "TestMatrix")])
        self.assertIn("no helper", text)

    def test_a_skip_outside_the_guards_does_not_count(self):
        ok, text = self.verdict([event("pass", "TestCluster"), event("pass", "TestMatrix"), event("skip", "TestPlain")])
        self.assertTrue(ok, text)

    def test_a_guard_that_reported_nothing_fails_the_run(self):
        ok, text = self.verdict([event("pass", "TestCluster")])
        self.assertFalse(ok)
        self.assertIn("did not report a result: example.com/f/p TestMatrix", text)

    def test_failures_fail_the_run(self):
        for name, lines in [
            ("guard", [event("fail", "TestCluster"), event("pass", "TestMatrix")]),
            ("package", [event("pass", "TestCluster"), event("pass", "TestMatrix"), event("fail")]),
        ]:
            with self.subTest(name):
                ok, text = self.verdict(lines)
                self.assertFalse(ok, text)

    def test_an_empty_log_fails(self):
        ok, text = self.verdict([])
        self.assertFalse(ok)
        self.assertIn("did not report", text)

    def test_no_data_cells_are_listed_not_failed(self):
        line = "    handover_test.go:301: NO-DATA C4 bare 503 in 2s\n"
        ok, text = self.verdict([event("output", "TestMatrix/E1/C4", output=line), event("pass", "TestMatrix/E1/C4"),
                                 event("pass", "TestMatrix"), event("pass", "TestCluster")])
        self.assertTrue(ok, text)
        self.assertIn("1 NO-DATA cells", text)
        self.assertIn("NO-DATA C4 bare 503 in 2s", text)


class FollowTests(unittest.TestCase):
    def test_prints_top_level_results_and_no_data_lines(self):
        stream = io.StringIO("\n".join([
            event("run", "TestMatrix"),
            event("output", "TestMatrix/E1", output="    a_test.go:3: NO-DATA C4 x\n"),
            event("pass", "TestMatrix/E1"),
            event("pass", "TestMatrix", elapsed=61.25),
            event("fail"),
        ]) + "\n")
        out = io.StringIO()
        ha_guards.follow(stream, out)
        self.assertEqual(out.getvalue().splitlines(), [
            "example.com/f/p TestMatrix/E1: a_test.go:3: NO-DATA C4 x",
            "--- PASS: example.com/f/p TestMatrix (61.2s)",
            "FAIL example.com/f/p",
        ])


@unittest.skipUnless(shutil.which("make"), "needs make")
class MakeTargetTests(unittest.TestCase):
    """make test-ha-guards through a fake go: list answers for the fixture
    package, test prints the events FAKE_EVENTS names and exits FAKE_EXIT."""

    def run_target(self, events, exit_code=0, env_extra=None):
        scratch = pathlib.Path(tempfile.mkdtemp(prefix="ha-guards-make-"))
        self.addCleanup(shutil.rmtree, scratch)
        (scratch / "p").mkdir()
        for name, text in FIXTURE.items():
            (scratch / "p" / name).write_text(text)
        (scratch / "sdk").mkdir()
        (scratch / "sdk/go.mod").write_text(PATCHED_GO_MOD)
        fake_helper(scratch / "gpuworks-dqlite", 1)
        (scratch / "events.json").write_text("\n".join(events) + "\n")
        go = scratch / "go"
        go.write_text("#!" + sys.executable + "\n" + textwrap.dedent("""\
            import json, os, sys
            args = sys.argv[1:]
            log = open(os.environ["FAKE_ARGS"], "a")
            log.write(json.dumps(args) + "\\n")
            if args[0] == "env":
                # The Makefile reads the toolchain version when it is parsed.
                print("go1.26.11")
                sys.exit(0)
            if args[0] == "list":
                tags = next(a for a in args if a.startswith("-tags=")).split("=", 1)[1].split(",")
                files = ["plain_test.go"]
                if "dqlite" in tags:
                    files.append("cluster_test.go")
                    if "hamatrix" in tags:
                        files.append("matrix_test.go")
                else:
                    files.append("stub_test.go")
                print(json.dumps({"ImportPath": "example.com/f/p", "Dir": os.environ["FAKE_DIR"], "TestGoFiles": files}))
                sys.exit(0)
            assert args[0] == "test", args
            assert os.environ["GPUWORKS_TEST_STRICT"] == "1"
            assert os.environ["GPUWORKS_DQLITE_CLIENT"] == ""
            assert os.environ["GOWORK"].endswith("/go.work")
            sys.stdout.write(open(os.environ["FAKE_EVENTS"]).read())
            sys.exit(int(os.environ["FAKE_EXIT"]))
            """))
        go.chmod(0o755)
        env = {**os.environ, "FAKE_ARGS": str(scratch / "args.jsonl"), "FAKE_DIR": str(scratch / "p"),
               "FAKE_EVENTS": str(scratch / "events.json"), "FAKE_EXIT": str(exit_code),
               "GPUWORKS_DQLITE_BIN": str(scratch / "gpuworks-dqlite"),
               "GPUWORKS_DQLITE_CLIENT_MODULE": str(scratch / "sdk"), **(env_extra or {})}
        env.pop("MAKEFLAGS", None)
        result = subprocess.run(["make", "-s", "test-ha-guards", "GO=" + str(go), "HA_GUARDS_DIR=" + str(scratch / "out")],
                                cwd=ROOT, env=env, capture_output=True, text=True, check=False)
        calls = [json.loads(l) for l in (scratch / "args.jsonl").read_text().splitlines()] if (scratch / "args.jsonl").exists() else []
        return result, calls

    def test_passes_when_every_guard_passed(self):
        result, calls = self.run_target([event("pass", "FuzzCluster"), event("pass", "TestCluster"), event("pass", "TestMatrix")])
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        test = next(c for c in calls if c[0] == "test")
        self.assertIn("-tags=dqlite,nosqlite3,tenantguard,hamatrix", test)
        self.assertIn("-json", test)
        self.assertEqual(test[test.index("-run") + 1], "^(FuzzCluster|TestCluster|TestMatrix)$")
        self.assertEqual(test[-1], "example.com/f/p")

    def test_a_skipped_guard_fails_even_when_go_test_passed(self):
        result, _ = self.run_target([event("pass", "FuzzCluster"), event("skip", "TestCluster"), event("pass", "TestMatrix")])
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("a skipped guard is a failure here", result.stdout)

    def test_go_tests_failure_fails_the_target(self):
        events = [event("pass", "FuzzCluster"), event("pass", "TestCluster"), event("pass", "TestMatrix")]
        result, _ = self.run_target(events, exit_code=1)
        self.assertNotEqual(result.returncode, 0)

    def test_a_part_runs_its_own_guards(self):
        result, calls = self.run_target([event("pass", "TestMatrix")], env_extra={"HA_GUARDS_PART": "matrix"})
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        test = next(c for c in calls if c[0] == "test")
        self.assertEqual(test[test.index("-run") + 1], "^(TestMatrix)$")

    def test_refuses_without_the_patched_client(self):
        result, calls = self.run_target([], env_extra={"GPUWORKS_DQLITE_CLIENT_MODULE": ""})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("GPUWORKS_DQLITE_CLIENT_MODULE must name", result.stderr)
        self.assertEqual([c for c in calls if c[0] != "env"], [])


if __name__ == "__main__":
    unittest.main()
