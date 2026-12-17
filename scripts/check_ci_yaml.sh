#!/bin/sh
set -eu

# A YAML folded scalar ("- >") joins its lines with single spaces, so a '#'
# written inside the block is not a YAML comment: it survives into the
# assembled one-line shell command and comments out everything after it. That
# silently truncated the Ascend L4 docker invocation past its options, leaving
# "docker run" with no image (job 152755). The failure only appears when the
# job actually runs, which for a manual L4 lane can be weeks later, so keep the
# check mechanical here.
#
# Both CI definitions are checked for that: .gitlab-ci.yml (the L4 lanes) and
# the GitHub workflows. The stage-order check further down is GitLab's alone.
python3 - "$@" <<'PY'
import pathlib
import sys

def folded_comment_violations(path):
    lines = path.read_text().splitlines()
    found = []
    index = 0
    while index < len(lines):
        line = lines[index]
        stripped = line.strip()
        # Folded scalars only: "|" keeps newlines, so '#' there is a real comment.
        if stripped == "- >" or stripped.endswith(": >") or stripped == ">":
            indent = len(line) - len(line.lstrip())
            index += 1
            while index < len(lines):
                body = lines[index]
                if body.strip() and (len(body) - len(body.lstrip())) <= indent:
                    break
                if body.lstrip().startswith("#"):
                    found.append((path, index + 1, body.strip()))
                index += 1
            continue
        index += 1
    return found

path = pathlib.Path(".gitlab-ci.yml")
workflows = sorted(pathlib.Path(".github/workflows").glob("*.y*ml"))
violations = []
for ci_file in ([path] if path.exists() else []) + workflows:
    violations += folded_comment_violations(ci_file)

if violations:
    print("'#' comment inside a folded (>) scalar; it becomes a shell", file=sys.stderr)
    print("comment in the joined command and swallows the rest of the line.", file=sys.stderr)
    print("Move the note above the '- >' instead.", file=sys.stderr)
    for ci_file, number, text in violations:
        print("  %s:%d: %s" % (ci_file, number, text), file=sys.stderr)
    raise SystemExit(1)

# The HA guards (make test-ha-guards) run in GitHub's merge queue only, on
# self-hosted runners with the helper fetched by protocol version
# (.github/workflows/ha-guards.yml). Nothing else runs them, so the job must
# keep its trigger, runner label, both parts, the fetch and the target, and
# may not be made optional.
def ha_guard_errors(path):
    if not path.exists():
        return ["missing: the HA guards run nowhere else"]
    text = path.read_text()
    errors = []
    on = re.search(r"(?ms)^on:\n(.*?)(?=^\S)", text)
    if not on or not re.search(r"(?m)^  merge_group:", on.group(1)):
        errors.append("must run on merge_group")
    job = re.search(r"(?ms)^  ha-guards:\n(.*?)(?=^  \S|\Z)", text)
    if not job:
        return errors + ["has no ha-guards job"]
    body = job.group(1)
    runs_on = re.search(r"(?m)^    runs-on:\s*\[([^\]]*)\]", body)
    labels = [label.strip() for label in runs_on.group(1).split(",")] if runs_on else []
    if "self-hosted" not in labels or "ha-helper" not in labels:
        errors.append("ha-guards must run on runs-on [self-hosted, ..., ha-helper]")
    parts = re.search(r"(?m)^        part:\s*\[([^\]]*)\]", body)
    if not parts or sorted(x.strip() for x in parts.group(1).split(",")) != ["matrix", "rest"]:
        errors.append("ha-guards must run the parts matrix and rest")
    if "python3 -B scripts/ha_guards.py fetch " not in body:
        errors.append("ha-guards must fetch the helper with scripts/ha_guards.py fetch")
    if not re.search(r"(?m)^        run: make test-ha-guards HA_GUARDS_PART=\$\{\{ matrix\.part \}\}$", body):
        errors.append("ha-guards must run make test-ha-guards HA_GUARDS_PART=${{ matrix.part }}")
    if re.search(r"(?m)^    if:", body) or "continue-on-error" in body:
        errors.append("ha-guards may not be conditional or allowed to fail")
    return errors

# ci.yml's gates must also run in the merge queue: a check the queue
# requires that no workflow runs on merge_group never reports, and the
# queue waits on it until it times out. A required job the queue skips
# counts as passed, so no condition may single out an event, and the change
# scope gets a base (which can skip suites) on pull requests only.
CHANGE_BASE = ('          if [ "$EVENT" = pull_request ]; then\n'
               '            base=$(git merge-base HEAD "origin/$BASE_REF")\n')
CHANGE_SCOPE_CALL = 'python3 -B scripts/ci_change_scope.py "$base" | tee -a "$GITHUB_OUTPUT"'
# What a condition reads to tell a queue run from a pull request's.
EVENT_MARKERS = ("github.event", "event_name", "github.ref", "head_ref", "base_ref")
SKIPPED_BY_EVENT = "a job or step may not be skipped by event"
QUEUE_BASE = 'the change scope may get a base only under [ "$EVENT" = pull_request ]'
SCOPE_CALL = 'the change scope must be called once, as ci_change_scope.py "$base"'

def conditions(lines):
    """Each if: of a workflow, a folded or literal block joined onto it."""
    found = []
    for i, line in enumerate(lines):
        match = re.match(r"(\s*)(- )?if:\s*(.*)$", line)
        if not match:
            continue
        indent = len(match.group(1)) + len(match.group(2) or "")
        parts = [match.group(3)]
        for later in lines[i + 1:]:
            if later.strip() and len(later) - len(later.lstrip()) <= indent:
                break
            parts.append(later.strip())
        found.append(" ".join(parts))
    return found

def ci_merge_queue_errors(path):
    if not path.exists():
        return ["missing"]
    text = path.read_text()
    errors = []
    on = re.search(r"(?ms)^on:\n(.*?)(?=^\S)", text)
    if not on or not re.search(r"(?m)^  merge_group:", on.group(1)):
        errors.append("must run on merge_group")
    code = [line for line in text.splitlines() if not line.lstrip().startswith("#")]
    if any("merge_group" in line for line in code if line != "  merge_group:"):
        errors.append("may not single out merge_group outside the trigger")
    if any(marker in condition for condition in conditions(code) for marker in EVENT_MARKERS):
        errors.append(SKIPPED_BY_EVENT)
    if CHANGE_BASE not in text or len(re.findall(r"(?m)^\s*base=", text)) != 2:
        errors.append(QUEUE_BASE)
    calls = [line.strip() for line in code if "ci_change_scope.py" in line]
    if calls != [CHANGE_SCOPE_CALL]:
        errors.append(SCOPE_CALL)
    return errors

import re
guards = pathlib.Path(".github/workflows/ha-guards.yml")
ci = pathlib.Path(".github/workflows/ci.yml")
if pathlib.Path(".github/workflows").is_dir():
    failed = [(ci, error) for error in ci_merge_queue_errors(ci)]
    failed += [(guards, error) for error in ha_guard_errors(guards)]
    for workflow, error in failed:
        print("%s: %s" % (workflow, error), file=sys.stderr)
    if failed:
        raise SystemExit(1)

if not path.exists():
    print("ci yaml check passed (%d workflows, no .gitlab-ci.yml)" % len(workflows))
    raise SystemExit(0)
lines = path.read_text().splitlines()

# GitLab 14.0 (the instance's version) only lets needs name a job of an
# earlier stage; a job in the same stage fails the whole pipeline at creation
# with "need X is not defined in prior stages" (MR !344). Read stages, stage,
# extends and needs with the file's own layout: two-space job keys, needs as a
# "- job: X" or "- X" list, or an inline list.
import re

stages = []
jobs = {}
current = None
section = None
for line in lines:
    if not line.strip() or line.lstrip().startswith("#"):
        continue
    top = re.match(r"^([A-Za-z0-9_.-]+):\s*(.*)$", line)
    if top:
        current = None if top.group(1) in ("stages", "default", "workflow", "variables", "include") else top.group(1)
        section = "stages" if top.group(1) == "stages" else None
        if current:
            jobs[current] = {}
        continue
    if section == "stages":
        item = re.match(r"^\s+-\s+(\S+)\s*$", line)
        if item:
            stages.append(item.group(1))
        continue
    if current is None:
        continue
    key = re.match(r"^  ([a-z_]+):\s*(.*?)\s*$", line)
    if key:
        name, value = key.group(1), key.group(2)
        section = name
        if name in ("stage", "extends", "when", "allow_failure") and value:
            jobs[current][name] = value
        elif name == "rules":
            jobs[current][name] = value
        elif name == "needs":
            inline = value.strip()
            jobs[current]["needs"] = [x.strip() for x in inline.strip("[]").split(",") if x.strip()] if inline else []
        continue
    if section == "needs":
        item = re.match(r"^    -\s+(?:job:\s*)?([A-Za-z0-9_.-]+)\s*$", line)
        if item:
            jobs[current]["needs"].append(item.group(1))

def inherited(job, field):
    seen = set()
    while job in jobs and job not in seen:
        seen.add(job)
        if field in jobs[job]:
            return jobs[job][field]
        job = jobs[job].get("extends")
    return None

order = {stage: i for i, stage in enumerate(stages)}
stage_violations = []
for job in jobs:
    if job.startswith("."):
        continue
    stage = inherited(job, "stage") or "test"
    for need in inherited(job, "needs") or []:
        if need not in jobs:
            continue
        need_stage = inherited(need, "stage") or "test"
        if order.get(need_stage, len(order)) >= order.get(stage, len(order)):
            stage_violations.append((job, stage, need, need_stage))

if stage_violations:
    print("%s: needs must name a job of an earlier stage (GitLab 14.0):" % path, file=sys.stderr)
    for job, stage, need, need_stage in stage_violations:
        print("  %s (stage %s) needs %s (stage %s)" % (job, stage, need, need_stage), file=sys.stderr)
    raise SystemExit(1)

# A needs graph bypasses stage barriers. Keep every real job behind the
# change-record gate, including jobs that override their template's needs.
# In contrast, a job without needs waits for successful earlier stages.
gate = "change-record"
gate_errors = []
if gate not in jobs:
    gate_errors.append("missing change-record job")
else:
    gate_stage = inherited(gate, "stage") or "test"
    if order.get(gate_stage) != 0:
        gate_errors.append("change-record must be in the first stage")
    if inherited(gate, "needs") != []:
        gate_errors.append("change-record must have needs: [] (no UI prerequisite)")
    if "rules" in jobs[gate]:
        gate_errors.append("change-record must exist in every pipeline")
    if inherited(gate, "allow_failure") == "true" or inherited(gate, "when") not in (None, "on_success"):
        gate_errors.append("change-record must be a mandatory on_success job")

    def waits_for_gate(job, visiting=frozenset()):
        if job == gate:
            return True
        if job not in jobs or job in visiting or inherited(job, "when") == "always":
            return False
        needs = inherited(job, "needs")
        if needs is None:
            stage = inherited(job, "stage") or "test"
            return order.get(stage, -1) > order.get(gate_stage, -1)
        return any(waits_for_gate(need, visiting | {job}) for need in needs)

    for job in jobs:
        if not job.startswith(".") and job != gate and not waits_for_gate(job):
            gate_errors.append("%s can start without a successful change-record gate" % job)

if gate_errors:
    print("%s: change-record must finish before builds or tests:" % path, file=sys.stderr)
    for error in gate_errors:
        print("  %s" % error, file=sys.stderr)
    raise SystemExit(1)

print("ci yaml check passed (%d jobs, %d needs)" % (len([j for j in jobs if not j.startswith(".")]), sum(len(inherited(j, "needs") or []) for j in jobs if not j.startswith("."))))
PY
