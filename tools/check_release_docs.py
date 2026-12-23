#!/usr/bin/env python3
"""Check that the documentation agrees on the latest release.

A tag keeps its documentation for good, and v0.1.0 to v0.4.0 each shipped a
README or release notes that called an older version the latest or their own
version unreleased. VERSION in tools/qualify_consumer.py names the latest
release. This script requires that:

- the README calls VERSION the latest release, and the tutorials say they use it;
- every install command (`go get`) in the current documentation installs the
  module root (or observe/otel) at VERSION, and `go mod tidy` follows it;
- the release notes for VERSION say "Status: released";
- observe/otel requires VERSION.

With --tag, VERSION must also be the version being tagged, so a commit whose
documentation was not prepared for the release fails. Run it that way before
creating a tag (docs/releases/consumer.md).

Usage: python3 tools/check_release_docs.py [--tag vX.Y.Z] [ROOT]
Exits 1 and lists each problem when any is found.
"""
import argparse
from pathlib import Path
import re

MODULE = "github.com/Bourne-Intelligence-Group/alan"
# Archives, and docs/releases, whose notes name the versions they describe.
SKIP = ("docs/evidence/", "docs/qualification/", "docs/history/", "docs/research-ports/", "docs/releases/")
TUTORIALS = ("docs/getting-started.md", "docs/first-agent.md")
FENCE = re.compile(r"^```\w*\n(.*?)^```", re.DOTALL | re.MULTILINE)
INSTALL = re.compile(re.escape(MODULE) + r"((?:/[\w./-]+)?)(?:@([\w.-]+))?")


def problems(root, tag=None):
    found = []

    def read(name):
        path = root / name
        if path.is_file():
            return path.read_text(encoding="utf-8")
        found.append(f"{name}: missing")
        return ""

    match = re.search(r'^VERSION = "(v\d+\.\d+\.\d+)"$', read("tools/qualify_consumer.py"), re.MULTILINE)
    if not match:
        return found + ["tools/qualify_consumer.py: no VERSION"]
    version = match[1]
    if tag and tag.removeprefix("observe/otel/") != version:
        found.append(f"tools/qualify_consumer.py: VERSION is {version}, but the tag is {tag}")

    latest = re.findall(r"\*\*The latest release is \[([^\]]+)\]\(([^)]+)\)", read("README.md"))
    if latest != [(version, f"docs/releases/{version}.md")]:
        found.append(f"README.md: should say once that the latest release is [{version}](docs/releases/{version}.md)")
    for name in TUTORIALS:
        if not re.search(r"The tutorial uses " + re.escape(version) + r"(?![\w-])", read(name)):
            found.append(f"{name}: should say 'The tutorial uses {version}'")

    installs = {}
    for path in sorted(root.rglob("*.md")):
        name = path.relative_to(root).as_posix()
        if name.startswith(SKIP) or name.startswith("."):
            continue
        text = path.read_text(encoding="utf-8")
        for fence in FENCE.finditer(text):
            for line in fence[1].splitlines():
                if "go get " not in line:
                    continue
                for package, at in INSTALL.findall(line):
                    installs[name] = installs.get(name, 0) + 1
                    if package not in ("", "/observe/otel"):
                        found.append(f"{name}: install {MODULE}, not its package {package[1:]}")
                    if at != version:
                        found.append(f"{name}: installs {at or 'no version'}, not {version}")
                    if "go mod tidy" not in text[fence.start() + fence[0].index(line):]:
                        found.append(f"{name}: no `go mod tidy` after `go get`")
    for name in ("README.md", *TUTORIALS):
        if name not in installs:
            found.append(f"{name}: no install command")

    notes = f"docs/releases/{version}.md"
    text = read(notes)
    if not re.search(r"^Status: released\b", text, re.MULTILINE):
        found.append(f"{notes}: no line that starts with 'Status: released'")
    if "unreleased" in text.split("\n", 1)[0]:
        found.append(f"{notes}: the title still says unreleased")

    otel = re.search(r"^(?:require )?\s*" + re.escape(MODULE) + r" (v\S+)", read("observe/otel/go.mod"), re.MULTILINE)
    if not otel or otel[1] != version:
        found.append(f"observe/otel/go.mod: requires alan {otel[1] if otel else 'nothing'}, not {version}")
    return found


def main():
    p = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    p.add_argument("--tag", metavar="vX.Y.Z", help="the tag about to be created, or just pushed")
    p.add_argument("root", nargs="?", type=Path, default=Path("."))
    args = p.parse_args()
    found = problems(args.root, args.tag)
    for problem in found:
        print(problem)
    if found:
        raise SystemExit(1)
    print("release documentation agrees" + (f" with {args.tag}" if args.tag else ""))


if __name__ == "__main__":
    main()
