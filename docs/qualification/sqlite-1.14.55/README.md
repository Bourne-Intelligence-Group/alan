# Public runtime SQLite qualification: v1.14.53 to v1.14.55

On December 18, 2026, we tested the change from `github.com/mattn/go-sqlite3 v1.14.53` to `v1.14.55` with the [v1.14.53 recipe](../sqlite-1.14.53/README.md). Dependabot made the change on `main` (PR #94, merged with the `observe/otel` tidy as PR #103) before any qualification. The 2026-12-18 dependency audit recorded that gap as DEP-20261218-1, and the maintainer chose to qualify the new binding rather than pin back. The root module selects the binding directly, and `observe/otel` follows it. The update changes Go/C binding behavior and the bundled SQLite engine. [Upstream release](https://github.com/mattn/go-sqlite3/releases/tag/v1.14.55) · [Upstream support policy](https://github.com/mattn/go-sqlite3/security/policy)

| Binding | Verified upstream commit | Bundled SQLite | Go module checksum |
| --- | --- | --- | --- |
| v1.14.53 | `93c7e0a2ec6762a38ab371755d49a2b3f4a12e67` | 3.54.1 | `h1:mnTM0owzUMrKuLo+0w51NUiB0ir2Fo7kFXlPt/l3BGs=` |
| v1.14.55 | `b6d58bda59ecdf82b18cb99f23cdc8ddbf9e870f` | 3.55.0 | `h1:U2ipyCnQu8LPVzG8ukhA10DbSje3G/Dr9NOV4oGd31g=` |

The v1.14.55 engine reports source ID `2026-12-07 14:18:39 c63252be05c68d554991a6c822b67595ea358916c16f2c27d1c611000e56a985`. The upstream range `v1.14.53..v1.14.55` also adds an opt-in per-connection statement cache (`_stmt_cache_size`, default 0), discards pinned connections after a failed transaction cleanup, and reports SQL error offsets. ALAN does not set `_stmt_cache_size`, so the cache stays off.

The baseline was `43bda473bf9c93c29e39b02b651aa6fa26f95576`, the last `main` commit on v1.14.53. The candidate was `b48d03170ea763a8a37df45b84cd7ab06f3332de`, the `main` commit that the audit found on v1.14.55. The two trees differ only in `go.mod` and `go.sum` of the root module and of `observe/otel`. The host was Linux 6.18 x86_64 with Go 1.27.5, CGO, GCC 13.3.0 and an ext4 local filesystem with SQLite WAL, running the tests on loopback endpoints.

## What survived the binding change

| Exercise | Observed result |
| --- | --- |
| Both writer/reader directions, immediately before and after an acknowledged nested execution commit | Four SIGKILL cases. Each opposite binary resumed the stopped store, and the writer resumed an identical stopped copy. Every case recovered 26 commits and four intents with identical run reports and retained output, and each binary rejected the subsequent corrupted history record. |
| Ten existing old-writer formats 3–12 | 80 reader/API cases. All 60 paired exports matched after the check of the two engine identity fields. Only the open-run epochs changed in the ten typed Open comparisons. The original fixture checksums matched before and after. |
| Public K01/K02 and promoted conflicts, formats 13–16 | Each binding produced both authored parents, and the internal conflict writer promoted copies to 14 and 16. Both CLIs inspected and replayed all eight retained states. |
| Pinned historical readers | The pre-authority CLI at `af6943a5805a9a6c0e8fe77f804264f4765d07ec` accepted its own format-3 fixture and rejected formats 13 and 14 through Inspect and Replay. The pre-binding owner at `d59eaf2976849e450635d252c7bca62eeccbef2e` (built with v1.14.52) opened the v1.14.55-written format-13 K01 and preserved its cut. |
| Native statement trace | `TestSQLiteReadinessStatementCounts` gave the same counts on both engines: reference selector `{runs:2 loads:2 bindings:2}` VM starts and `{runs:4 loads:2 bindings:4}` authorizations, optimized selector `{runs:2 loads:1 bindings:2}` and `{runs:4 loads:1 bindings:4}`. SQLite 3.55.0 keeps 3.54.1's double authorization and adds nothing. |
| Physical integrity | Python's SQLite 3.53.1 reported `ok` for `PRAGMA integrity_check` and zero rows for `foreign_key_check` on all 18 disposable fixture copies. |

Unlike the 3.54.1 change, no existing test failed and no test or runtime code changed.

## Harness change

The [comparator](compare.py) is the v1.14.53 script with the engine table moved to v1.14.53 and v1.14.55, the pre-binding owner still checked against its own v1.14.52 checksum, the historical-owner control run on the candidate's format-13 K01, and the shared native trace fixture read from `../sqlite-1.14.53/`. Its first run failed before any comparison of the legacy matrix: the archived overlay `legacy_matrix_test.go.txt` imports `github.com/JakeFAU/alan`, the module path before the organization move, so `go test -mod=readonly` could not build it. The archive checksum is still verified. The script now rewrites that import path in the extracted copy only, and the second run passed. The four SIGKILL cases had already passed in the first run.

## Verification

| Check | Result |
| --- | --- |
| `go mod verify`, `go mod tidy -diff`, `gofmt -l`, `go build ./...` | Pass |
| `go vet ./...` and `go vet -tags=integration ./...` | Pass |
| Staticcheck 2026.2.2, both modes | One finding in both modes, `internal/executor/template_admission.go:637:6: func errNoSuchTable is unused (U1000)`. It is unrelated to the binding: it has been on `main` since ALN-63 and shipped in v0.3.0 (audit finding DEP-20261204-3). |
| Format gate (`docs/qualification/phase3b3/qualify-old-reader.py`) | Pass: the historical reader accepted format 3 and rejected 13 and 14 through Inspect and Replay. |
| Ordinary suite, `go test -count=1 -timeout=60m ./...` | 29 packages passed, 2,515 tests/subtests passed. Skips: the two opt-in live conformance tests and `TestReleaseHistoricalStores`, whose matrix the cross-binding script supplies. |
| Integration suite, the same with `-tags=integration` and the reader variables from the recipe | 29 packages passed, 3,984 tests/subtests passed. The same skips plus the opt-in `TestPhase3B3BaselineS2CompletionExpectedFailure`. |
| Race-enabled integration suite, the same with `-race` | 29 packages passed, 3,984 tests/subtests passed, the same four skips, exit 0. Outing-planner passed all 54 top-level tests in 4,906.8 seconds, which is past the recipe's 60-minute package timer, so this run used `-timeout=90m`. The host had 4 cores and ran nothing else. |

govulncheck was not run here: the session's network does not reach `vuln.go.dev`. CI runs it on every push, and it does not cover the bundled native SQLite anyway.

## Reproduction

Use a clean checkout with full history, Go 1.27.5, a C compiler, Git, tar, Python 3 and local loopback. Follow the [v1.14.53 reproduction](../sqlite-1.14.53/README.md#reproduction) with these changes:

```sh
base=43bda473bf9c93c29e39b02b651aa6fa26f95576
go mod download -json github.com/mattn/go-sqlite3@v1.14.53 github.com/mattn/go-sqlite3@v1.14.55
python3 -B docs/qualification/sqlite-1.14.55/compare.py "$work/baseline" "$candidate" "$work/cross"
export ALAN_PHASE3B4_PUBLIC_PARENTS="$work/cross/v1.14.53/parents"
```

The SIGKILL evidence covers one host and the specified process boundaries. Power loss, other filesystems and engine builds, performance, and general storage equivalence remain outside the qualification.
