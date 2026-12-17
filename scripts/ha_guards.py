"""The steps of `make test-ha-guards` around its go test run.

The HA guards are the tests that exist only in the clustered build: every
test in a file the `dqlite` build tag brings in (for one, the control-plane
handover matrix, which also needs `hamatrix`). They run against the real
database helper and the patched go-dqlite client, strict, and a guard that
skipped proves nothing, so the run fails on any skip of one.

  fetch DIR
      Download the helper bundle for this tree's helper protocol version
      (cluster.HelperProtocolVersion) from HA_HELPER_URL, a URL in which
      "{protocol}" stands for that version; HA_HELPER_HEADER, when set, is one
      "Name: value" request header (a token). The bundle is a .tar.gz of
      bundle.json ({"protocol": N, "go_dqlite": "vX.Y.Z"}), the helper
      gpuworks-dqlite and go-dqlite/, the patched go-dqlite module. It is
      unpacked into DIR (which must not exist or be empty) and checked: the
      protocol it declares and the one the helper reports are this tree's,
      and go_dqlite is the release go.mod requires. Prints
      GPUWORKS_DQLITE_BIN=... and GPUWORKS_DQLITE_CLIENT_MODULE=... lines (the
      CI job appends them to $GITHUB_ENV).
  work OUT MODULE
      Write the Go workspace file OUT: this module, with go-dqlite replaced by
      MODULE (go.mod requires the unmodified release; ADR 0080, decision 6).
  select OUTDIR PART TAGS PKG...
      Work out the guards among PKG built with TAGS (which must include
      dqlite): the test files TAGS brings in that TAGS without dqlite does
      not. PART narrows them: matrix, the ones that also need hamatrix; rest,
      the others; all, both. Writes OUTDIR/guards.tsv (package and test, one
      per line), OUTDIR/packages.txt and OUTDIR/run.txt (the -run pattern).
  follow
      Read go test -json on stdin and print one line per finished top-level
      test and every NO-DATA line, as the run goes.
  check LOG GUARDS
      Judge the go test -json output LOG against GUARDS (guards.tsv): every
      guard must have reported a result, none may have skipped (top-level or
      subtest), none failed, and at least one passed. A handover-matrix cell
      that tells nothing logs a "NO-DATA" line and passes (docs/dev/testing.md);
      those are counted and listed, not failed.

scripts/test_ha_guards.py tests every step (make check-ci-yaml runs it).
"""

import json
import os
import pathlib
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[1]
MODULE = "github.com/canonical/go-dqlite/v3"
PROTOCOL_FILE = ROOT / "internal/server/cluster/database_helper_protocol.go"
TEST_FUNC = re.compile(r"^func ((?:Test|Fuzz)[A-Za-z0-9_]*)\(\w+ \*testing\.[TF]\)", re.M)
NO_DATA = re.compile(r"^\s*\S+:\d+: NO-DATA ")


class Refusal(Exception):
    pass


def helper_protocol(path=PROTOCOL_FILE):
    match = re.search(r"^const HelperProtocolVersion = (\d+)$", path.read_text(), re.M)
    if match is None:
        raise Refusal("%s declares no HelperProtocolVersion" % path)
    return int(match.group(1))


def required_go_dqlite(go_mod):
    text = go_mod.read_text()
    if re.search(r"^replace\s+" + re.escape(MODULE) + r"\b", text, re.M):
        raise Refusal("%s replaces %s; the patched copy replaces the release it requires" % (go_mod, MODULE))
    match = re.search(r"^\s*(?:require\s+)?" + re.escape(MODULE) + r"\s+(v\S+)", text, re.M)
    if match is None:
        raise Refusal("%s does not require %s" % (go_mod, MODULE))
    return match.group(1)


def fetch(directory, env=os.environ, root=ROOT):
    template = env.get("HA_HELPER_URL", "")
    if not template:
        raise Refusal("HA_HELPER_URL is not set")
    if "{protocol}" not in template:
        raise Refusal("HA_HELPER_URL has no {protocol}: the bundle must be chosen by the helper protocol version")
    protocol = helper_protocol(root / PROTOCOL_FILE.relative_to(ROOT))
    want_client = required_go_dqlite(root / "go.mod")
    directory = pathlib.Path(directory)
    if directory.exists() and any(directory.iterdir()):
        raise Refusal("%s is not empty" % directory)
    directory.mkdir(parents=True, exist_ok=True)
    request = urllib.request.Request(template.replace("{protocol}", str(protocol)))
    header = env.get("HA_HELPER_HEADER", "")
    if header:
        name, sep, value = header.partition(":")
        if not sep or not name.strip():
            raise Refusal("HA_HELPER_HEADER must be one 'Name: value' header")
        request.add_header(name.strip(), value.strip())
    with tempfile.TemporaryDirectory(prefix="ha-helper-") as scratch:
        archive = pathlib.Path(scratch) / "bundle.tar.gz"
        try:
            with urllib.request.urlopen(request, timeout=300) as response, archive.open("wb") as out:
                shutil.copyfileobj(response, out)
        except OSError as err:
            # Never print the URL: it may carry a credential.
            raise Refusal("cannot download the helper bundle for protocol %d: %s" % (protocol, type(err).__name__))
        with tarfile.open(archive) as bundle:
            bundle.extractall(directory, filter="data")
    manifest_path = directory / "bundle.json"
    if not manifest_path.is_file():
        raise Refusal("the bundle has no bundle.json")
    manifest = json.loads(manifest_path.read_text())
    if manifest.get("protocol") != protocol:
        raise Refusal("the bundle is for helper protocol %r, this tree speaks %d" % (manifest.get("protocol"), protocol))
    if manifest.get("go_dqlite") != want_client:
        raise Refusal("the bundle's go-dqlite client is patched from %r, go.mod requires %s" % (manifest.get("go_dqlite"), want_client))
    helper = directory / "gpuworks-dqlite"
    client = directory / "go-dqlite"
    if not (helper.is_file() and os.access(helper, os.X_OK)):
        raise Refusal("the bundle has no executable gpuworks-dqlite")
    if not (client / "go.mod").is_file() or not re.search(r"^module\s+" + re.escape(MODULE) + r"\s*$", (client / "go.mod").read_text(), re.M):
        raise Refusal("the bundle's go-dqlite/ is not a copy of %s" % MODULE)
    reported = subprocess.run([str(helper), "version"], capture_output=True, text=True, timeout=30, check=False)
    try:
        spoken = json.loads(reported.stdout).get("protocol")
    except ValueError:
        spoken = None
    if reported.returncode != 0 or spoken != protocol:
        raise Refusal("the bundle's helper reports protocol %r (exit %d), this tree speaks %d" % (spoken, reported.returncode, protocol))
    return ["GPUWORKS_DQLITE_BIN=%s" % helper.resolve(), "GPUWORKS_DQLITE_CLIENT_MODULE=%s" % client.resolve()]


def work(out, module, root=ROOT):
    module = pathlib.Path(module)
    go_mod = module / "go.mod"
    if not go_mod.is_file():
        raise Refusal("%s is missing: name the patched go-dqlite module directory" % go_mod)
    if not re.search(r"^module\s+" + re.escape(MODULE) + r"\s*$", go_mod.read_text(), re.M):
        raise Refusal("%s is not a copy of %s" % (module, MODULE))
    match = re.search(r"^go\s+([0-9.]+)", (root / "go.mod").read_text(), re.M)
    if match is None:
        raise Refusal("%s/go.mod has no go line" % root)
    out = pathlib.Path(out)
    out.parent.mkdir(parents=True, exist_ok=True)
    out.write_text("go %s\n\nuse %s\n\nreplace %s => %s\n" % (match.group(1), root, MODULE, module.resolve()))


def go_list(tags, packages, go="go"):
    result = subprocess.run([go, "list", "-e", "-tags=" + ",".join(tags), "-json=ImportPath,Dir,TestGoFiles,XTestGoFiles,Error", *packages],
                            capture_output=True, text=True, check=False, env={**os.environ, "CGO_ENABLED": "0"})
    if result.returncode != 0:
        raise Refusal("go list failed:\n" + result.stderr)
    decoder = json.JSONDecoder()
    text, index, found = result.stdout, 0, {}
    while index < len(text):
        if text[index].isspace():
            index += 1
            continue
        package, index = decoder.raw_decode(text, index)
        if package.get("Error"):
            raise Refusal("go list: %s: %s" % (package["ImportPath"], package["Error"].get("Err")))
        files = package.get("TestGoFiles", []) + package.get("XTestGoFiles", [])
        found[package["ImportPath"]] = (package["Dir"], set(files))
    return found


def select(outdir, part, tags, packages, go="go"):
    tags = [t for t in tags.split(",") if t]
    if "dqlite" not in tags:
        raise Refusal("the tags must include dqlite")
    if part not in ("all", "matrix", "rest"):
        raise Refusal("part must be all, matrix or rest, not %r" % part)
    with_all = go_list(tags, packages, go)
    without_dqlite = go_list([t for t in tags if t != "dqlite"], packages, go)
    without_matrix = go_list([t for t in tags if t != "hamatrix"], packages, go) if "hamatrix" in tags else with_all
    guards = []
    for path, (directory, files) in sorted(with_all.items()):
        plain = without_dqlite.get(path, ("", set()))[1]
        unmatrixed = without_matrix.get(path, ("", set()))[1]
        for name in sorted(files - plain):
            matrix = name not in unmatrixed
            if (part == "matrix" and not matrix) or (part == "rest" and matrix):
                continue
            for test in TEST_FUNC.findall((pathlib.Path(directory) / name).read_text()):
                guards.append((path, test))
    if not guards:
        raise Refusal("no guard among %s with tags %s (part %s)" % (" ".join(packages), ",".join(tags), part))
    outdir = pathlib.Path(outdir)
    outdir.mkdir(parents=True, exist_ok=True)
    (outdir / "guards.tsv").write_text("".join("%s\t%s\n" % g for g in guards))
    (outdir / "packages.txt").write_text(" ".join(sorted({p for p, _ in guards})) + "\n")
    (outdir / "run.txt").write_text("^(" + "|".join(sorted({t for _, t in guards})) + ")$\n")
    return guards


def events(stream):
    for line in stream:
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            yield json.loads(line)
        except ValueError:
            continue


def follow(stream=sys.stdin, out=sys.stdout):
    for event in events(stream):
        test, action = event.get("Test", ""), event.get("Action")
        if action == "output" and NO_DATA.match(event.get("Output", "")):
            out.write("%s %s: %s\n" % (event.get("Package"), test, event["Output"].strip()))
        elif action in ("pass", "fail", "skip") and test and "/" not in test:
            out.write("--- %s: %s %s (%.1fs)\n" % (action.upper(), event.get("Package"), test, event.get("Elapsed", 0)))
        elif action == "fail" and not test:
            out.write("FAIL %s\n" % event.get("Package"))
        else:
            continue
        out.flush()


def check(log, guards_file, out=sys.stdout):
    guards = set()
    for line in pathlib.Path(guards_file).read_text().splitlines():
        package, _, test = line.partition("\t")
        if test:
            guards.add((package, test))
    results, skipped, failed, nodata, outputs = {}, [], [], [], {}
    failed_packages = []
    with open(log) as stream:
        for event in events(stream):
            package, test, action = event.get("Package", ""), event.get("Test", ""), event.get("Action")
            top = test.split("/", 1)[0]
            if action == "output" and test:
                outputs.setdefault((package, test), []).append(event.get("Output", ""))
                if NO_DATA.match(event.get("Output", "")) and (package, top) in guards:
                    nodata.append("%s %s: %s" % (package, test, event["Output"].strip()))
            elif action in ("pass", "fail", "skip") and test:
                if test == top:
                    results[(package, test)] = action
                if action == "skip" and (package, top) in guards:
                    skipped.append((package, test))
                if action == "fail":
                    failed.append((package, test))
            elif action == "fail" and not test:
                failed_packages.append(package)
    missing = sorted(guards - set(results))
    passed = sum(1 for key, action in results.items() if key in guards and action == "pass")
    out.write("ha_guards: %d guards: %d passed, %d skipped, %d failed, %d did not report; %d NO-DATA cells\n"
              % (len(guards), passed, len(skipped), len(failed), len(missing), len(nodata)))
    for line in nodata:
        out.write("  NO-DATA %s\n" % line)
    problems = []
    for package, test in skipped:
        reason = "".join(l for l in outputs.get((package, test), []) if not l.startswith(("=== ", "--- "))).strip()
        problems.append("skipped (a skipped guard is a failure here): %s %s: %s" % (package, test, reason[-500:]))
    for package, test in failed:
        problems.append("failed: %s %s" % (package, test))
    for package in failed_packages:
        problems.append("package failed: %s" % package)
    for package, test in missing:
        problems.append("did not report a result: %s %s" % (package, test))
    if not problems and passed == 0:
        problems.append("no guard passed: nothing ran")
    for problem in problems:
        out.write("ha_guards: " + problem + "\n")
    return not problems


def main(argv):
    command, args = (argv[0], argv[1:]) if argv else ("", [])
    try:
        if command == "fetch" and len(args) == 1:
            print("\n".join(fetch(args[0])))
        elif command == "work" and len(args) == 2:
            work(args[0], args[1])
        elif command == "select" and len(args) >= 4:
            guards = select(args[0], args[1], args[2], args[3:], os.environ.get("GO", "go"))
            print("ha_guards: %d guards in %d packages" % (len(guards), len({p for p, _ in guards})))
        elif command == "follow" and not args:
            follow()
        elif command == "check" and len(args) == 2:
            return 0 if check(args[0], args[1]) else 1
        else:
            print("usage: ha_guards.py fetch DIR | work OUT MODULE | select OUTDIR PART TAGS PKG... | follow | check LOG GUARDS", file=sys.stderr)
            return 2
    except Refusal as err:
        print("ha_guards: %s" % err, file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
