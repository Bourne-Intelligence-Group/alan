# ToolLoop storage complexity study (CX-20261215-1), Decision Gate 1

Evidence for the Decision Gate 1 report on audit finding CX-20261215-1 (complexity-scaling audit, 2026-12-15): a ToolLoop run retains its whole growing projection on every commit. The study is research only. It changes no runtime code, store format, identity or public contract, and the finding stays open.

Everything here was produced on 2026-12-15 at alan `f762a21` with go1.27.5 linux/amd64 in a 4-vCPU container. Byte counts are deterministic. Times are indicative: the real-runtime grid and the synthetic grid overlapped, so only growth ratios are interpreted.

## Files

| File | What it holds |
| --- | --- |
| `runtime-grid.jsonl` | One line per real-runtime ToolLoop case (`TestStorageStudy`): bytes per retained column, file size, commit latency, allocations, `Open`, `Replay`, model request bytes. Inadmissible cases carry the refusal. |
| `synthetic-scaling.jsonl` | One line per representation and synthetic case (`TestScaling`): stored bytes, commit and read latency, or the reason a case was skipped. |
| `equivalence.log` | The representation tests: byte-exact reconstruction of every row of 17 real stores, adversarial sequences, interrupted writes, duplicate commits, corruption, concurrent readers. |
| `disk-full.log` | `TestStorageStudyDiskFull`: a ToolLoop on a 3 MiB tmpfs, then resumed after the filesystem was enlarged. |
| `admissible.log` | The largest `Turns` `ToolLoop` accepts for each result size. |
| `analyze.py`, `exponents.txt` | Least-squares log-log growth exponents over the two JSONL files. |

## Code

Both harnesses sit behind the `storagestudy` build tag, so ordinary builds, tests and CI never compile them.

- `author/storage_study_test.go`, `author/storage_study_limits_test.go`: the real-runtime harness. A scripted model (`alantest.Model`) and `effects.Func` tools drive `author.ToolLoop` through `runtime.RunProgress`, one step per call, with optional restarts.
- `internal/storagestudy`: isolated prototypes of four history representations, fed either from real stores or from a synthetic ToolLoop-shaped generator. C1 is today's full rows, C1z the same compressed with `compress/flate`, C2 append-only list segments, C3 content-addressed chains, C4 deltas with checkpoints.

## Reproduce

```sh
go test -tags storagestudy -run 'TestStorageStudy$' -v -timeout 0 ./author/ \
  -args -study.out runtime-grid.jsonl -study.dump /tmp/stores \
  -study.cases=fixed:4:1024,fixed:8:1024,fixed:16:1024,fixed:32:1024,fixed:64:1024,fixed:79:1024,fixed:10:128,fixed:32:128,fixed:100:128,fixed:2:10240,fixed:4:10240,fixed:8:10240,variable:32:1024,mixed:32:1024,fixed:16:1024:1,fixed:32:1024:25
go test -tags storagestudy -run TestStorageStudyAdmissible -v ./author/
go test -tags storagestudy -v ./internal/storagestudy/ -args -study.stores='/tmp/stores/*/agent.sqlite'
go test -tags storagestudy -run 'TestScaling$' -v -timeout 0 ./internal/storagestudy/ \
  -args -study.out synthetic-scaling.jsonl -study.ceiling 2147483648 \
  -study.scaling 10:1024,100:1024,500:1024,1000:1024,5000:1024,10000:1024,10:10240,100:10240,500:10240,1000:10240,5000:10240,10000:10240,10:102400,100:102400,500:102400,1000:102400,5000:102400,1000:1024:v
# Needs root and a tmpfs mounted at /tmp/small (size=3m); the test remounts it larger.
go test -tags storagestudy -run TestStorageStudyDiskFull -v -timeout 0 ./author/ -args -study.small=/tmp/small
```

## Ceilings and deviations

- A real-runtime case was capped at 20 minutes. A 200-turn, 128-byte case was started and stopped under that cap; the fitted run-time exponent predicted about 45 minutes. It is not in the data.
- A synthetic representation was skipped when its predicted stored bytes exceeded 2 GiB. C1 above 100 turns is therefore analytic (`FullRowBytes`), labeled so in the report.
- The ceiling's predictions were too low in two places, and those runs wrote more than 2 GiB: C1z at 100 turns with 100 KiB results (5.6 GiB; random filler compresses poorly) and C2 and C3 at 1,000 and 5,000 turns with 100 KiB results (up to 6.5 GiB; every skeleton repeats the last tool result). The disk had 58 GiB free.

## Retained counterexample

The first C3 read walked a node chain with a recursive query that stopped silently at a missing node. With stale writer memory after a rolled-back transaction, 48 of 66 rows reconstructed wrongly and still verified, and deleting one node was detected in only 6 of 66 rows. The fix requires depth to fall by one per link and the walk to end at depth 1. `TestInterruptedWrite` now fails if any row is wrong and undetected, and the node deletion is detected in 45 rows.
