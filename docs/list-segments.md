# List segments: linear storage for growing lists

A tool loop's transcript is a list that gains a row every turn, and every committed step retains the run's whole projection. In the admission-log formats (110–119) each history row therefore holds a full copy of the transcript so far, and so do the model intent and its attempt records. Retained bytes grow with the square of the turns ([tool loop limits](tool-loop.md#limits), audit finding CX-20261215-1).

Since v0.5, `Create` makes the list-segment form of the same store instead, wherever it would make an admission-log store. Each list value is stored once, as append-only items, and every row that contained it keeps a reference to a prefix of those items. Retained bytes then grow about linearly with the turns.

A provision needs no option for it:

```go
p, err := app.Provision()
if err != nil {
	return err
}
owner, err := runtime.Create(ctx, path, p, runtime.DefaultLimits()) // format 136, or 142 with asset scopes
```

Set `p.WithoutListSegments = true` to keep the admission-log format (110–119), or `p.ListSegments = true` to make `Create` fail with `ErrVersion` when the segment form is unavailable. From v0.3 to v0.4 the form was opt-in through `ListSegments`, in formats 126–135. Since v0.5 `Create` makes 136–145, which store lists the same way and also consume pending observations in [admission order](admission-log.md#admission-order). Stores that already exist keep their format.

## What stays the same

- **Every row reads back byte for byte.** Inside the runtime, a history row, intent, attempt or adapter attempt of a list-segment store is rebuilt before any code reads it, and the rebuilt bytes are exactly what the admission-log twin stores. Reduction, `Replay`, `Inspect` and run outcomes are the same. A test runs one tool loop in both formats and compares every reconstructed table, and another does the same with the owner closed and reopened after every step.
- **The admission log hashes the rebuilt row.** A list-segment store keeps the admission log of its twin, and each `commit` record hashes the reconstructed successor and intents. The only record that differs from the twin's is the `store` record, which names the format.
- **Nothing is dropped.** Every item of every list stays in the store. There is no truncation, summarization, eviction or compaction, and a run's final transcript holds every tool result in full.
- **Effects stay honest.** Segments change how rows are stored, not when or whether an effect is sent. Replay dispatches nothing.
- **What does not shrink.** `runs.projection` and `terminal_obligations` keep the current projection in full (one copy per run, not one per step). The model's request still carries the whole transcript each turn, so tokens sent to the model are unchanged.

## Formats

Each format is the twin of an admission-log format, with the same body, rules and receipt-conflict promotion ([registry](releases/format-registry.md#list-segments-126135-assigned-2026-12-15-aln-104)):

| Segment format | Twin | Line |
| --- | --- | --- |
| 126 | 110 | ordinary |
| 127 | 111 | composition v2 |
| 128 | 112 | reconciliation v2 |
| 129 | 113 | 126 after a conflicting receipt |
| 130 | 114 | 127 after a conflicting receipt |
| 131 | 115 | 128 after a conflicting receipt |
| 132 | 116 | asset-scoped ordinary |
| 133 | 117 | 132 after a conflicting receipt |
| 134 | 118 | asset-scoped composition v2 |
| 135 | 119 | 134 after a conflicting receipt |

Formats 136–145 are the admission-order twins of 126–135, in the same order (136 for 126, through 145 for 135), with the same three tables. Everything on this page applies to both ranges, and to the release and peer settlement stores that `Create` makes in 146–157 since v0.5, to protocol stores (158–161), and to the stores with [timed waits](deadlines.md) in 162–165 and 170–173 or [upgrades](agent-upgrades.md) in 166–169.

The segment form needs the admission log. With `WithoutAdmissionLog`, or on a line without a log form, `Create` makes the store without segments, as before; with `ListSegments` set it fails with `ErrVersion` instead, and so does setting both `ListSegments` and `WithoutListSegments`. Opening or replaying a store keeps its format, and there is no migration from 110–119: an existing store keeps growing as before. alan v0.2 and earlier cannot open 126–135, and v0.4 and earlier cannot open 136–173.

## How it is stored

Three tables hold the lists:

- `list_segments(segment, subject, generation, name)`: one append-only sequence of items for a run and a list name. The name is the last non-numeric element of the list's path, so the transcript in the projection and the transcript in the model request share one segment.
- `list_items(segment, idx, item, chain)`: the items, numbered from 0. `chain` is a running SHA-256: `chain_i = SHA-256("alan/list-chain/v1" ‖ chain_{i-1} ‖ uint64 length ‖ item)`, starting from `SHA-256("alan/list-chain/v1")`.
- `list_refs(doc, ordinal, segment, length, chain)`: the *ordinal*-th list of a stored document is the first *length* items of *segment*, and their chain ends at *chain*.

In the row itself, each list value keeps its other fields and an empty `"List":[]`, so the stored skeleton is still valid JSON and scalar fields stay readable with `json_extract`. A write extends the run's current segment for that name when the new list starts with the segment's items (checked by chain), and starts a new segment when it does not. A list that shrinks references a prefix.

## What Replay checks

Every reconstruction recomputes the chain of the items it reads and compares it with each stored chain and with the reference, and checks that the skeleton has exactly one empty list per reference. `Replay` also checks the tables as a whole: each segment's items are numbered without gaps, the longest reference to a segment covers all its items (no orphan items or unreferenced segments), no item lies outside a segment, every reference belongs to a retained row, and the segment tables are present exactly on 126–173. Any mismatch fails with `ErrCorrupt`, or `ErrVersion` for missing tables. The tests edit an item, a chain, a reference's length, segment or chain, a skeleton, delete an item, a segment or a reference, and add an orphan segment, item or reference; `Replay` refuses each one.

Like the admission log, the chains detect an out-of-band edit that leaves them alone. They do not detect a consistent rewrite of items, chains and the log together, or a rollback of the whole file: the store still assumes a single trusted writer ([admission log limits](admission-log.md#what-the-log-does-not-detect)).

## Cost

Measured on a tool loop with 128-byte tool results, counting the bytes of history, intents and attempts (and the segment tables):

| Turns | 110 | 126 | 110 file | 126 file |
| ---: | ---: | ---: | ---: | ---: |
| 16 | 1.79 MB | 0.29 MB | 2.5 MB | 0.96 MB |
| 32 | 6.86 MB | 0.60 MB | 8.1 MB | 1.7 MB |
| 64 | 26.8 MB | 1.21 MB | 29.2 MB | 3.2 MB |

With 1 KiB tool results and 64 turns (765 commits, a 106 KB final transcript; the storage study's `fixed:64:1024` case with `-study.segments`), the file is 5.0 MB instead of 61.9 MB: 48 bytes kept per transcript byte instead of 585. History successors drop from 41.8 MB to 1.5 MB of skeletons plus 0.1 MB of items, and intent, attempt and adapter-attempt descriptors from 17.2 MB to 0.3 MB. The run took 87 s against 83 s, `Open` 16 s against 17 s and `Replay` 16 s against 17 s, peaking at 12 MiB of heap against 10 MiB: both still re-run every step, so their time is unchanged.

Each doubling of the turns multiplies the 126 bytes by about 2.0, against 3.8–3.9 for 110. `TestListSegmentsStoredBytesGrowLinearly` holds the ratio under 2.4.
