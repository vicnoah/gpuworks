#!/usr/bin/env python3
"""Check translation coverage and the source revision actually reviewed."""

import argparse
import hashlib
import json
import re
import sys
from pathlib import Path

import translation_markers
from markdown_headings import headings


ROOT = Path(__file__).resolve().parents[1]


def code_blocks(text):
    blocks = []
    current = []
    fence = ""
    for line in text.splitlines():
        marker = re.match(r"^\s*(`{3,}|~{3,})(.*)$", line)
        if not fence and marker:
            fence = marker[1]
            current = [line]
        elif fence:
            current.append(line)
            if marker and marker[1][0] == fence[0] and len(marker[1]) >= len(fence) and not marker[2].strip():
                blocks.append("\n".join(current))
                fence = ""
    if fence:
        raise ValueError("unclosed code fence")
    return blocks


def code_block_pairs(original, translated):
    """Yield the sha256 pairs of code blocks the translation changed."""
    for source, target in zip(code_blocks(original), code_blocks(translated)):
        if source != target:
            yield tuple(hashlib.sha256(block.encode()).hexdigest() for block in (source, target))


def code_blocks_match(original, translated, approved=()):
    """Code blocks must be identical unless the pair is approved on the page."""
    if len(code_blocks(original)) != len(code_blocks(translated)):
        return False
    return all(pair in approved for pair in code_block_pairs(original, translated))


def stale_sections(original, translated, reviewed):
    """Yield the English heading of each section whose Chinese source is not the reviewed one."""
    titles = [title for _, title in translation_markers.section_headings(translated)]
    digests = translation_markers.section_digests(original)
    recorded = list(reviewed[:len(digests)]) + [""] * (len(digests) - len(reviewed))
    for title, digest, review in zip(titles, digests, recorded):
        if digest != review:
            yield title


def adr_number_mismatch(name, original, translated):
    if name != "adr/README.md":
        return None
    # The link label can contain the whole heading or just its number.
    number = re.compile(r"^\[?(?:ADR\s+\[?)?([0-9]{4})\b")
    for (_, _, chinese), (_, _, english) in zip(headings(original), headings(translated)):
        if number.findall(chinese) != number.findall(english):
            return f'ADR number mismatch: Chinese "{chinese}", English "{english}"'
    return None


def inspect(root):
    source = root / "docs"
    english = root / "docs-en"
    originals = {p.relative_to(source).as_posix(): p for p in source.rglob("*.md")}
    translations = {p.relative_to(english).as_posix(): p for p in english.rglob("*.md")}
    errors = []
    for name, target in sorted(translations.items()):
        if name not in originals:
            errors.append(f"{name}: missing Chinese source")
            continue
        original = originals[name]
        text = target.read_text()
        markers = translation_markers.parse(text)
        errors.extend(f"{name}: {problem}" for problem in markers.problems)
        old, new = original.read_text(), translation_markers.strip(text)
        sections = len(translation_markers.section_starts(old))
        if [h[1] for h in headings(old)] != [h[1] for h in headings(new)]:
            errors.append(f"{name}: heading structure changed")
        elif mismatch := adr_number_mismatch(name, old, new):
            errors.append(f"{name}: {mismatch}")
        elif not sections:
            errors.append(f"{name}: no heading of level 1-{translation_markers.SECTION_LEVEL} to record the review under")
        else:
            if len(markers.section_sha256) > sections:
                errors.append(f"{name}: {len(markers.section_sha256)} section review hashes for {sections} sections")
            errors.extend(f'{name}: section "{section}": translation source changed or review hash missing'
                          for section in stale_sections(old, new, markers.section_sha256))
        if not code_blocks_match(old, new, markers.code_blocks):
            errors.append(f"{name}: code blocks differ")
    return {"source_pages": len(originals), "translated_pages": len(translations),
            "missing": sorted(originals.keys() - translations.keys()), "errors": errors}


def page_name(argument, root):
    """Accept docs/<path>, docs-en/<path> or <path> (relative to docs/)."""
    path = Path(argument)
    if not path.is_absolute() and path.parts[:1] not in (("docs",), ("docs-en",)):
        path = Path("docs") / path
    path = (root / path).resolve()
    for edition in ("docs", "docs-en"):
        directory = (root / edition).resolve()
        if path.is_relative_to(directory):
            return path.relative_to(directory).as_posix()
    raise SystemExit(f"{argument}: expected a page under docs/ or docs-en/")


def write(root, names, approve_code_blocks=False):
    """Record the current Chinese section hashes in each matching docs-en page."""
    for argument in names:
        name = page_name(argument, root)
        original, target = root / "docs" / name, root / "docs-en" / name
        if not original.is_file():
            raise SystemExit(f"{name}: no Chinese source at docs/{name}")
        if not target.is_file():
            raise SystemExit(f"{name}: no translation at docs-en/{name}")
        if translation_markers.has_conflict(original.read_text()):
            raise SystemExit(f"{name}: docs/{name} still has merge conflict lines; resolve them first")
        # A merge of two edits to this page conflicts in the marker block
        # whatever else it does; that part is settled by recording again.
        text = translation_markers.without_marker_conflict(target.read_text())
        if translation_markers.has_conflict(text):
            raise SystemExit(f"{name}: docs-en/{name} still has merge conflict lines in its text; resolve them first")
        markers = translation_markers.parse(text)
        body = translation_markers.strip(text)
        source = original.read_text()
        approved = markers.code_blocks
        if approve_code_blocks:
            approved = {pair: markers.code_blocks.get(pair, "")
                        for pair in code_block_pairs(source, body)}
        digests = translation_markers.section_digests(source)
        if len(translation_markers.section_starts(body)) != len(digests):
            raise SystemExit(f"{name}: docs-en/{name} needs the same level 1-{translation_markers.SECTION_LEVEL} "
                             f"headings as docs/{name}")
        if mismatch := adr_number_mismatch(name, source, body):
            raise SystemExit(f"{name}: {mismatch}")
        target.write_text(translation_markers.render(body, digests, approved))
        print(f"recorded docs-en/{name}: {len(digests)} section source hashes", file=sys.stderr)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--require-complete", action="store_true")
    parser.add_argument("--write", nargs="+", metavar="PAGE",
                        help="record the current docs/ section hashes in the matching docs-en/ page "
                             "(docs/<path>, docs-en/<path> or <path>), after reviewing the translation")
    parser.add_argument("--approve-code-blocks", action="store_true",
                        help="with --write, also approve every code block the translation currently "
                             "changes and drop approvals that no longer apply")
    args = parser.parse_args()
    if args.approve_code_blocks and not args.write:
        parser.error("--approve-code-blocks requires --write")
    if args.write:
        write(ROOT, args.write, args.approve_code_blocks)
    result = inspect(ROOT)
    print(json.dumps(result, ensure_ascii=False, indent=2))
    return bool(result["errors"] or (args.require_complete and result["missing"]))


if __name__ == "__main__":
    raise SystemExit(main())
