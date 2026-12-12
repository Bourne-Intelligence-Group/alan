# Supply-chain checks

These run in CI (`.github/workflows/go.yml`, `release.yml`) and were added in
December 2026 (Zoho Sprints ALN-37 to ALN-40).

## Dependency licenses

`go-licenses` (v2.0.1) classifies every module the build links, with and
without the `integration` tag.

| Result | Licenses |
| --- | --- |
| Pass | MIT, BSD-2-Clause, BSD-3-Clause, Apache-2.0, ISC |
| Pass, flagged for review | MPL-2.0 |
| Fail | anything else, including a license go-licenses cannot identify |

`tools/license_review.py` reads the `go-licenses report` CSV, writes the
inventory to the job summary and turns each MPL-2.0 module into a CI warning.
A flagged license does not fail the build: a maintainer reviews it before the
next release. CI also proves both halves of the policy can fail (an allow-list
without MIT rejects go-sqlite3; the review script rejects GPL-3.0).

Python in this repository is tooling and must use only the standard library
(`tools/check_python_imports.py`), so there is no Python dependency for
pip-licenses to inspect. Add one only together with a pip-licenses step.

Today the inventory is `github.com/mattn/go-sqlite3` (MIT). It bundles the
SQLite amalgamation, which is public domain and which go-licenses reports as
uninspectable C source.

The optional OpenTelemetry adapter, `observe/otel`, is a separate module with
its own `go.mod` and `LICENSE`, so none of its dependencies reach the root
module. The "OpenTelemetry adapter" CI job applies the same license policy,
`govulncheck` and module checks to it. Its inventory is the OpenTelemetry Go
modules (Apache-2.0, with BSD-3-Clause notices), `go-logr` (Apache-2.0) and
`cespare/xxhash` (MIT).

## Secret scanning

`gitleaks` (v8.30.1, default rules) scans the commits each pull request or
push adds, and CI first proves it catches a GitHub token generated at run
time. `.gitleaks.toml` and `.gitleaksignore` suppress only findings checked by
hand. The full-history scan on 2026-12-09 (176 commits) found 8, all rule
`generic-api-key`, none a credential:

| Findings | What they are | Suppressed by |
| --- | --- | --- |
| 6 | SHA-256 file digests in three source manifests under `docs/qualification/phase3b3/` (two commits each) | `.gitleaks.toml`: values that are exactly 64 lowercase hex digits |
| 1 | A barrier token in crash-recovery evidence (`docs/evidence/report-scaling/qualification-data/recovery.jsonl`) | `.gitleaksignore` fingerprint |
| 1 | Prose ("wrong/missing/duplicate keys") in a plan now under `docs/history/agent-plans/plans/` | `.gitleaksignore` fingerprint |

The `.gitleaks.toml` token-name allowlist (`Test...`, `fault-...`,
`phaseN-...`) matches no finding here. It is shared with alan-research, whose
qualification evidence uses those barrier-token names.

## SBOM

When a release is published, `release.yml` runs Syft (v1.57.2) over the
tagged source, leaving out `docs/` and the govulncheck fixture, and attaches
`alan-<tag>.spdx.json` and `alan-<tag>.cdx.json` to the release. It never
creates or moves a tag. For an existing release, run the workflow by hand with
its tag. This relies on release immutability being off, which it is today:
immutability forbids adding assets to a published release. Turning it on
means moving the SBOM before publication, as alan-research's release script
does (draft, upload, publish). The SBOM lists Go modules and pinned actions; the bundled SQLite C
source is not a Go module and does not appear in it.

## Dependency updates

Dependabot (`.github/dependabot.yml`) opens at most one grouped pull request a
week for the root Go module, one for `observe/otel` and one for GitHub
Actions. It skips
`tools/govulncheck-fixture`, which must stay vulnerable. Tools installed with
`go install ...@version` in workflows are not tracked and are bumped by hand.
