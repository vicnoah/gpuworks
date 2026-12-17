#!/usr/bin/env python3
"""Say which CI suites a change reaches, as a line for $GITHUB_OUTPUT.

code=true|false: whether the UI tests and the L2/L3 Docker suites run.
`false` only when a base is given and every changed file is a Markdown page
or an image under docs/ or docs-en/ (DOCS_ONLY). The Go suite and the checks
run either way, since Go tests read docs/. The suites this skips must not
read those trees; test_ci_change_scope.py fails when one starts to. This is
a gate relaxation: what, why, the guard and when it is withdrawn are in
docs/dev/testing.md, "只改文档的 PR 跳过的套件（门禁放宽）".

With no base (schedule, manual run, release gates, merge queue), or when
git fails, it is `true`: an error never skips anything.

Usage: ci_change_scope.py [<base-sha>]
"""

import re
import subprocess
import sys

DOCS_ONLY = re.compile(r"^(docs|docs-en)/.+\.(md|png|jpg|jpeg|svg|gif|webp)$")


def needs_code_suites(files):
    files = [f for f in files if f]
    if not files:
        return True
    return not all(DOCS_ONLY.match(f) for f in files)


def changed_files(base):
    out = subprocess.run(
        ["git", "diff", "--name-only", "--no-renames", base, "HEAD"],
        check=True, capture_output=True, text=True,
    ).stdout
    return out.splitlines()


def main(argv):
    base = argv[1].strip() if len(argv) > 1 else ""
    code = True
    if base:
        try:
            code = needs_code_suites(changed_files(base))
        except (subprocess.CalledProcessError, OSError) as err:
            print(f"change scope: {err}; running everything", file=sys.stderr)
            code = True
    print(f"code={'true' if code else 'false'}")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
