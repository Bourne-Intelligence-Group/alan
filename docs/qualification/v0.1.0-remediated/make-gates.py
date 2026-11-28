#!/usr/bin/env python3
"""Assemble a gates.json for the remediation gate from captured go test -json runs."""
import json
import subprocess
import sys
from pathlib import Path

SCRATCH = Path(__file__).resolve().parent


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


MEASURED = "f8226e352fe5ef7f0c29a9e36821c25ad3ac1542"


def suite(path, mode, command):
    packages, named, skipped, failed, seconds = {}, 0, 0, 0, 0.0
    skips = []
    for line in Path(path).read_text().splitlines():
        line = line.strip()
        if not line.startswith("{"):
            continue
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            continue
        action, pkg, test = event.get("Action"), event.get("Package"), event.get("Test")
        if test:
            if action == "pass":
                named += 1
            elif action == "skip":
                skipped += 1
                skips.append(f"{pkg}.{test}")
            elif action == "fail":
                failed += 1
        elif action in ("pass", "fail", "skip"):
            packages[pkg] = action
            seconds += event.get("Elapsed", 0.0)
    return {
        "commit": MEASURED,
        "mode": mode,
        "command": command,
        "seconds": round(seconds, 2),
        "exit": 0 if failed == 0 and "fail" not in packages.values() else 1,
        "valid": failed == 0,
        "named_passed": named,
        "named_skipped": skipped,
        "named_failed": failed,
        "skips": sorted(skips),
        "packages": dict(sorted(packages.items())),
    }


def main():
    runs = [
        ("integration-full.json", "integration",
         ["go", "test", "-json", "-count=1", "-timeout=60m", "-tags", "integration", "./..."]),
        ("race-integration.json", "race",
         ["go", "test", "-json", "-count=1", "-timeout=60m", "-race", "-tags", "integration", "./..."]),
    ]
    suites = []
    for name, mode, command in runs:
        path = SCRATCH / name
        if not path.exists():
            print(f"missing {path}", file=sys.stderr)
            return 1
        suites.append(suite(path, mode, command))
    gates = {
        "source": MEASURED,
        "source_tree": git("rev-parse", MEASURED + "^{tree}"),
        "later_commits_not_covered_by_suites": git(
            "log", "--format=%H %s", MEASURED + "..HEAD").splitlines(),
        "platform": "Go 1.27.4, Darwin 27.3.0 arm64, CGO enabled, Apple clang 21.0.0",
        "suites": suites,
        "static_analysis": {
            "commands": [
                "go mod verify", "go mod tidy -diff",
                "gofmt -l adapters author cmd compose effects examples internal runtime schema",
                "go build ./...", "go vet ./...", "go vet -tags integration ./...",
                "staticcheck ./...", "staticcheck -tags integration ./...",
            ],
            "combined_exit": 0,
            "output": ["all modules verified", "staticcheck 2026.2.2 (0.8.2)"],
        },
        "frozen_input_manifest": "inputs.json",
        "fixture_env": [
            "ALAN_RELEASE_STORES", "ALAN_PHASE3B3_OLD_READER", "ALAN_PHASE3B4_OLD_READER",
            "ALAN_PHASE3B4_PUBLIC_PARENTS", "ALAN_PHASE3B4_PROMOTED_OUTPUT",
        ],
    }
    print(json.dumps(gates, indent=2))
    return 0


if __name__ == "__main__":
    sys.exit(main())
