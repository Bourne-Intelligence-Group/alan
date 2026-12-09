#!/usr/bin/env python3
"""Apply the dependency license policy to a `go-licenses report` CSV.

Reads CSV rows (module,url,license) from the files named on the command
line, or from standard input. Licenses in PASS are accepted. Licenses in
REVIEW are accepted but flagged: each one becomes a GitHub Actions warning
and a line in the job summary, so a maintainer looks at it before a release.
Anything else, including an unknown license, fails.

`go-licenses check` with PASS and REVIEW as its allow-list is the primary
gate; this script adds the review flag and a second, independent reading of
the same policy.
"""
import csv
import os
import sys

PASS = {"MIT", "BSD-2-Clause", "BSD-3-Clause", "Apache-2.0", "ISC"}
REVIEW = {"MPL-2.0"}


def main(paths):
    streams = [open(p, newline="") for p in paths] or [sys.stdin]
    rows = []
    for stream in streams:
        rows += [r for r in csv.reader(stream) if r]
    passed, review, rejected = [], [], []
    for row in rows:
        if len(row) != 3:
            rejected.append((",".join(row), "malformed row"))
            continue
        module, _url, license_id = (field.strip() for field in row)
        if license_id in PASS:
            passed.append((module, license_id))
        elif license_id in REVIEW:
            review.append((module, license_id))
        else:
            rejected.append((module, license_id or "unknown"))

    lines = ["### Dependency licenses", "", "| Module | License | Result |", "| --- | --- | --- |"]
    lines += [f"| {m} | {l} | pass |" for m, l in passed]
    lines += [f"| {m} | {l} | **review** |" for m, l in review]
    lines += [f"| {m} | {l} | **fail** |" for m, l in rejected]
    if review:
        lines += ["", f"**{len(review)} dependency license(s) need maintainer review before release.**"]
    summary = os.environ.get("GITHUB_STEP_SUMMARY")
    if summary:
        with open(summary, "a") as out:
            out.write("\n".join(lines) + "\n")
    print("\n".join(lines))

    for module, license_id in review:
        print(f"::warning title={license_id} needs review::{module} is {license_id}. "
              "It is allowed, but a maintainer must review it before release.")
    for module, license_id in rejected:
        print(f"::error title=Disallowed license::{module}: {license_id}")
    if not rows:
        print("::error::no license rows to check")
        return 1
    return 1 if rejected else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
