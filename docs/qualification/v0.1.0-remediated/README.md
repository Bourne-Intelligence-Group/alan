# v0.1.0 remediated release gate

The proposed release source is [`f8226e352fe5ef7f0c29a9e36821c25ad3ac1542`](https://github.com/JakeFAU/alan/commit/f8226e352fe5ef7f0c29a9e36821c25ad3ac1542), tree `095ceb5b85f91eaca29f169af0ce4875237f00ac`. It is the merge of [#34](https://github.com/JakeFAU/alan/pull/34) onto the previously qualified `57c230f`. The proposed tag is still `v0.1.0`. [Integrated gate for 57c230f](../v0.1.0-integrated/README.md) · [Proposed release notes](../../releases/v0.1.0.md)

## Why this revision needs its own gate

The integrated report requires that a different release commit "establish tree equivalence and retain a passing consumer manifest for the exact new SHA before tagging." The trees are **not** equivalent: #34 changes seven production Go files (+173/−53) to remediate findings from a full-repository review. The `57c230f` consumer manifest therefore cannot authorize this revision, and this directory supplies the replacement.

| Change at this revision | Effect on qualification |
| --- | --- |
| `prepareAdapterWork` released `mu` on each error path before its deferred rollback ran, leaving the pinned connection inside an open transaction unlocked. The transaction moved into `reserveAdapterAttempt`, which owns `mu` through rollback. | Touches the adapter reservation transaction, which the acknowledged SIGKILL schedules and dispatch recovery exercise. Both suites rerun. Behaviour-preserving extraction: same order of operations, same error values, same commit point. |
| Named `maxUnscopedProtocolSchema` and asserted the asset-scope band at compile time. | Compile-time only; `hasAssetScopeFormat` reads the new constant so the assertion is load-bearing. No format behaviour changes. Verified to stop compiling when the bands would overlap. |
| Every `runtime.Store` method refuses a zero or nil receiver with `sql.ErrConnDone` instead of faulting. | Public API addition only; no initialized store changes behaviour. Recorded in the compatibility contract. |
| Reported in-flight attempts are sorted. | Boundary evidence ordering. No committed evidence in this repository records a multi-element value, and sorting a nil or single-element slice is byte-identical, so re-recording is unaffected. |
| Adapter settlement surfaces its three previously discarded marshal errors; two `sql.ErrNoRows` comparisons use `errors.Is`. | Error paths only; both are unreachable on well-formed input. |
| CI runs the integration-tagged suites. | Workflow only. Landed **after** this revision and is not covered by the suite runs recorded here; see `later_commits_not_covered_by_suites` in [gates.json](gates.json). |

## Qualification at the proposed source

Nine of the ten public API documents hash identically to the integrated gate. Only `github.com/JakeFAU/alan/runtime` changed, from `05c2302d…` to `bf13e789…`; the delta is two doc comments on `Limits` and `RunOptions.ExternalTimeout` with no signature, added symbol or removed symbol.

| Verification | Result |
| --- | --- |
| Integration | 3,148 named tests and subtests passed, 1 skipped, 0 failed, 457 s. |
| Race-enabled integration | 3,148 named tests and subtests passed, 1 skipped, 0 failed, 4,533 s summed across packages. |
| Build and static analysis | The integrated gate's eight commands — module checksums, tidy diff, gofmt, build, ordinary and integration vet, and both Staticcheck passes — returned a combined exit of 0 on Darwin/arm64, Go 1.27.4, CGO, Apple clang 21. |
| Store formats | The historical 3–16 matrix and both frozen old readers were rebuilt from Git with `tools/prepare_release_stores.py` and supplied to the suites. Their digests are in [inputs.json](inputs.json). |
| Packaged consumer | Candidate mode on Darwin/arm64 from empty caches. The four README processes produced output byte-identical to the integrated manifest, and the exported symbol and `go doc` target lists are unchanged. |

Both suites used `-count=1 -timeout=60m`; the race run additionally used `GOFLAGS=-p=2 GOMAXPROCS=4 GOGC=200` and `GORACE=atexit_sleep_ms=0`, matching the integrated gate. The single skip in each run is `TestPhase3B3BaselineS2CompletionExpectedFailure`, the opt-in historical expected-failure falsifier — the same sole skip the integrated gate recorded. The integrated gate reported 3,147 passed; the extra pass here is `TestUninitializedStoreRefusesWithoutFaulting`, added by #34. [Full commands, counts and per-package verdicts](gates.json)

The distributable ZIP contains **490 files, 2,698,782 bytes**, two more than the integrated gate: `.github/workflows/go.yml` and `runtime/store_uninitialized_test.go`. `docs/qualification/` is a nested module and is excluded from the parent module archive, so this directory does not enter the distribution.

| Identity | Value |
| --- | --- |
| ZIP SHA-256 | `7ac9d59136d4661e04cadd848e1e26c6492e33172bc9941e989f66a5b371ca7d` |
| Go module | `h1:H59Glr+5y85Iw19FUyKFpvawezuj82Uiw2zZCkG1+dU=` |
| go.mod | `h1:bcCHLYgenqOFuEiadL70fQjYGYCi7XaIwZXW7y69Iy0=` (unchanged — `go.mod` is untouched) |

[Darwin candidate manifest](candidate-consumer.json)

## Not revalidated at this revision

These carry over from the integrated gate and were **not** rerun here. Each is recorded so the publication decision can weigh it rather than assume coverage.

| Gate | Why it is carried over |
| --- | --- |
| **Independent review** | The integrated review covers `57c230f` and records "Public-tag delivery awaits authorization". It has **not** been repeated at this revision, so no reviewer disposition applies to #34, and `production_go_diff` is no longer empty. This gate is open. |
| Hosted Linux consumer manifest | Darwin only here. The integrated gate's Linux run covers `57c230f`. |
| Paired cross-version crash recovery | The 12 acknowledged SIGKILL schedules against three older binaries. The in-tree crash schedules under `internal/durabletest` did rerun, with the integration tag, in both suites above. |
| Scheduler workload reproduction | No scheduling code changed. |
| Performance campaign | No measurement rerun; `reserveAdapterAttempt` holds `mu` marginally longer on error paths than the previous code did on its success path. |
| Research-pin comparison | No dependency changed; `go.mod` and `go.sum` are untouched. |
| Full race pass on `examples/outing-planner` in CI | Runs here locally (3,033 s with the integration tag) but is excluded from the CI race shard that carries the tag, because a hosted runner measured ~2.2× slower would need roughly two hours. CI runs that package untagged. |

**Not ready for the publication decision.** The mechanical gates above pass at this revision, but the independent review is open. Creating a public tag requires explicit authorization for a named commit, and a correction after publication requires a separately qualified patch version. After publication, verify with the manifest for the authorized tag target:

```sh
python3 tools/qualify_consumer.py --published docs/qualification/v0.1.0-remediated/candidate-consumer.json --output published-v0.1.0.json
```
