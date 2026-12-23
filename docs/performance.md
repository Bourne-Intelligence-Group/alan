# Execution and performance evidence

These measurements apply to the workloads, source revisions and hosts in the
linked reports. Each report records the timing window and checks that accompanied
the measurement.

| Work | Result and evidence |
| --- | --- |
| Finite observation series | The [series qualification](bounded-series-qualification.md) records an eight-observation run, process recovery, independent review and measured scaling. The [authoring guide](bounded-series.md) describes the finite declaration. |
| Profile decoding | The controlled 256-operation median fell from 347.99 s to 105.52 s with the same authorization and recovery checks. [Execution scaling, raw provenance and memory results](series-scaling.md) |
| Membership lookups | Report-local reuse reduced the 256-operation median from 104.63 s to 57.75 s and SQL statements from 11.77 million to 3.38 million in a paired single-host campaign. Cumulative allocation fell and peak memory rose slightly. [Comparison and recovery qualification](https://github.com/Bourne-Intelligence-Group/alan/blob/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence/performance-p2/results.md) |
| Readiness | Reuse of validated unbound programs within one readiness call reduced the 256-operation median from 60.56 s to 47.19 s against a separate integrated baseline. Per-run checks remained. Allocation fell and peak memory rose slightly. [Source qualification and decision](https://github.com/Bourne-Intelligence-Group/alan/blob/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence/performance-p3/decision.md) |
| Bounded execution work | The campaign measured guarded owner discovery, grouped full reports and a separately tested targeted continuation-basis read. [Recovery qualification and remaining full-report costs](https://github.com/Bourne-Intelligence-Group/alan/blob/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence/execution-scaling/results.md) |
| Full reports | Report-local batching reduced median Execute elapsed time from 7.031 s to 4.613 s on a frozen 256-operation series. [SQL work, allocation, peak RSS, compatibility and recovery](https://github.com/Bourne-Intelligence-Group/alan/blob/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence/report-scaling/results.md) |
| Execution progress | On the same frozen candidate as full Run, the opt-in progress call reduced median execution-window time from 4.585 s to 1.298 s at 256 operations. The lifecycle included a final full report, inspection, reopen and Replay. [Progress scaling results](https://github.com/Bourne-Intelligence-Group/alan/blob/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence/progress-scaling/results.md) |
| Retained history insertion | The P7 pilot missed its latency threshold at 256 operations. Production runtime stayed unchanged. [Retained-query scaling results](https://github.com/Bourne-Intelligence-Group/alan/blob/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence/retained-query-scaling/results.md) |
| Scheduler candidate discovery | With 64 runs and 64 observations, one fallback selection checked 4,096 observation IDs. The first round with 64 immediately ready guarded receivers materialized 4,096 ordered ranks across 64 selections. [Work counts and controls](https://github.com/Bourne-Intelligence-Group/alan/blob/e1f4dfc209befc8bd13d20ab03d9450d2a483f32/docs/evidence/scheduler-readiness/results.md) |

## Growth-ratio guards

[`author/growth_guard_test.go`](../author/growth_guard_test.go) runs in the ordinary `go test ./...` job (it skips under `-short`). It answers audit findings CX-20261201-2 and CX-20261201-3, which recorded execution growth with no automated bound. Each guard runs one workload at size n and 2n and fails if the ratio of Go heap allocations exceeds a fixed bound.

| Guard | Workload | Sizes | Ratio when set | Bound |
| --- | --- | --- | --- | --- |
| Series Execute (CX-20261201-2) | Approve and run every position of a bounded series, as `BenchmarkSeriesRuntime/Execute` does | 16 → 32 | 3.30 | 4.0 |
| Runner rescans (CX-20261201-3) | One `Run` that finishes n independent local runs of four steps | 32 → 64 | 2.36 | 3.0 |
| Tool loop bytes (CX-20261215-1) | One `Run` of an n-turn `author.ToolLoop` with 128-byte tool results; heap bytes allocated, not allocation counts ([`toolloop_growth_guard_test.go`](../author/toolloop_growth_guard_test.go)) | 16 → 32 | 4.04 | 4.35 |

Ratios were measured on 2026-12-12 at alan `6c6c775` with go1.27.5 on linux/amd64, and were the same within 0.02 under `-race`. Over more sizes, series Execute rose 3.00, 3.31 and 3.57 per doubling from 8 to 64, and the independent-run workload rose 2.20, 2.36, 2.62 and 2.94 from 16 to 256. Both are superlinear: the runner's per-step cost grows with the store, as CX-20261201-3 found from the source. The guards bound that growth. They do not establish it as acceptable.

**Assumptions.** Allocation counts are deterministic for a fixed workload, toolchain and dependency set, so the bound does not depend on CI hardware or load. Repeated runs differed by less than 0.02%. The count covers Go allocations only. Work inside SQLite's C code, such as a table scan that allocates nothing in Go, is not counted, and wall time is not measured. A Go or `go-sqlite3` upgrade can move the ratio. If one does, re-measure and record the new ratio here before changing a bound.

**What a failure means.** Each bound sits below the next growth order: 4 per doubling for a per-step cost that grows linearly with the store, 8 for cubic Execute. A deliberately inserted full `history` read on every runner loop iteration raised the runner ratio to 3.16 and failed the guard. The same mutation moved series Execute only from 3.30 to 3.34, because a series run makes few loop iterations. The series guard catches a change in Execute's growth order, not every added scan. The tool-loop guard was set on 2026-12-15 with go1.27.5 on linux/amd64; repeated runs differed by less than 0.01%. Its workload stays quadratic by design, because every step still processes the whole transcript in memory, so its bound sits just above 4. It measures bytes allocated during the run, not bytes stored, which grow about linearly in the default [list-segment](list-segments.md) form. With the runner's old full decode of every retained intent on each loop iteration restored, the ratio was 4.69 and the guard failed.
