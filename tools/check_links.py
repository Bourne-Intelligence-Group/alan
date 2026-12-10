#!/usr/bin/env python3
"""Check relative links in the repository's Markdown.

Every relative link must name a file or directory that exists. A heading
fragment (#some-heading) on a Markdown target must match a heading in that
file, using GitHub's anchor rules. A line fragment (#L10 or #L10-L20) must lie
within the target file. Links to other hosts are not fetched.

Archival trees (docs/evidence, docs/qualification, docs/history) are skipped:
they record specific commits and are not edited.

Usage: python3 tools/check_links.py [ROOT]
Exits 1 and lists each broken link when any is found.
"""
import re
import sys
from pathlib import Path
from urllib.parse import unquote

SKIP = ("docs/evidence/", "docs/qualification/", "docs/history/")
LINK = re.compile(r"(?<!!)\[(?:[^\]\\]|\\.)*\]\(\s*<?([^)\s>]+)>?(?:\s+\"[^\"]*\")?\s*\)")
FENCE = re.compile(r"^\s*(```|~~~)")
HEADING = re.compile(r"^\s{0,3}(#{1,6})\s+(.*?)\s*#*\s*$")
EXPLICIT = re.compile(r"<a\s+(?:name|id)=\"([^\"]+)\"")
LINES = re.compile(r"^L(\d+)(?:-L(\d+))?$")


def slug(text):
    """GitHub's heading anchor: strip markup, lowercase, drop punctuation."""
    text = re.sub(r"`([^`]*)`", r"\1", text)
    text = re.sub(r"\[([^\]]*)\]\([^)]*\)", r"\1", text)
    text = re.sub(r"<[^>]+>", "", text)
    text = text.strip().lower()
    text = re.sub(r"[^\w\- ]", "", text, flags=re.UNICODE)
    return text.replace(" ", "-")


def prose_lines(path):
    """Yield (number, line) outside fenced code blocks."""
    fenced = False
    for number, line in enumerate(path.read_text(encoding="utf-8").splitlines(), 1):
        if FENCE.match(line):
            fenced = not fenced
            continue
        if not fenced:
            yield number, line


def anchors(path, cache={}):
    if path not in cache:
        seen = {}
        found = set()
        for _, line in prose_lines(path):
            found.update(EXPLICIT.findall(line))
            m = HEADING.match(line)
            if not m:
                continue
            base = slug(m.group(2))
            n = seen.get(base, 0)
            seen[base] = n + 1
            found.add(base if n == 0 else f"{base}-{n}")
        cache[path] = found
    return cache[path]


def check(root):
    problems = []
    for md in sorted(root.rglob("*.md")):
        rel = md.relative_to(root).as_posix()
        if rel.startswith(SKIP) or "/testdata/" in f"/{rel}" or rel.startswith(".git/"):
            continue
        for number, line in prose_lines(md):
            for target in LINK.findall(line):
                if re.match(r"^[a-z][a-z0-9+.-]*:", target, re.I):
                    continue  # another scheme: https, mailto, ...
                file_part, _, fragment = target.partition("#")
                dest = md if not file_part else (md.parent / unquote(file_part)).resolve()
                where = f"{rel}:{number}: {target}"
                if not dest.exists():
                    problems.append(f"{where}: no such file")
                    continue
                if not fragment:
                    continue
                lines = LINES.match(fragment)
                if lines:
                    if dest.is_dir():
                        problems.append(f"{where}: line anchor on a directory")
                        continue
                    count = len(dest.read_text(encoding="utf-8", errors="replace").splitlines())
                    last = int(lines.group(2) or lines.group(1))
                    if int(lines.group(1)) < 1 or last > count:
                        problems.append(f"{where}: beyond the file's {count} lines")
                elif dest.suffix == ".md":
                    if unquote(fragment).lower() not in anchors(dest):
                        problems.append(f"{where}: no such heading")
    return problems


def main():
    root = Path(sys.argv[1] if len(sys.argv) > 1 else ".").resolve()
    problems = check(root)
    for p in problems:
        print(p)
    if problems:
        print(f"{len(problems)} broken link(s)", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
