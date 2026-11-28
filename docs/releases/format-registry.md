# Store format number registry

**Draft.** This registry records every store format number `alan` allocates, the Go constant that defines it, and the arithmetic invariants that relate the numbers. It exists so that a second implementation — the runtime port of research Phase 2E, or any other writer — can allocate a new number without colliding with one of these, and so that a store written by either implementation is recognizable by the other.

A number is written to `metadata.schema_version` and to SQLite's `PRAGMA user_version`; the two must agree. [Compatibility policy and format matrix](compatibility.md) is the consumer-facing contract; this file is the allocation ledger behind it.

## Allocated numbers

| Format | Meaning | Defining expression | Band |
| --- | --- | --- | --- |
| 1 | Unsupported. Rejected by every reader. | — | — |
| 2 | Unsupported. Rejected by every reader. | — | — |
| 3 | Ordinary computation | `SchemaVersion` | unscoped |
| 4 | Finite composition | `compositionSchemaVersion` | unscoped |
| 5 | Controlled receipt reconciliation | `reconciliationSchemaVersion` | unscoped |
| 6 | Ordinary computation, conflicting receipt evidence retained | `SchemaVersion + receiptConflictSchemaOffset` | unscoped |
| 7 | Finite composition, conflicting receipt evidence retained | `compositionSchemaVersion + receiptConflictSchemaOffset` | unscoped |
| 8 | Controlled receipt reconciliation, conflicting receipt evidence retained | `reconciliationSchemaVersion + receiptConflictSchemaOffset` | unscoped |
| 9 | Local dispatch admission evidence | `dispatchAdmissionSchema` | unscoped |
| 10 | 9 with conflicting receipt evidence retained | `dispatchAdmissionConflictSchema` | unscoped |
| 11 | Protected continuation | `continuationSchema` | unscoped |
| 12 | 11 with conflicting receipt evidence retained | `continuationConflictSchema` | unscoped |
| 13 | Request authority v1 | `requestAuthoritySchema` | unscoped |
| 14 | 13 with conflicting receipt evidence retained | `requestAuthorityConflictSchema` | unscoped |
| 15 | Exact request binding v2 | `requestAuthorityBindingSchema` | unscoped |
| 16 | 15 with conflicting receipt evidence retained | `requestAuthorityBindingConflictSchema` | unscoped |
| 17–30 | Asset-scoped counterpart of 3–16, in order | *unscoped* `+ assetScopeFormatOffset` | scoped |

Expanded, the scoped band is 17←3, 18←4, 19←5, 20←6, 21←7, 22←8, 23←9, 24←10, 25←11, 26←12, 27←13, 28←14, 29←15, 30←16.

**31 is the first unallocated number.**

## Invariants

1. **Unscoped band is exactly 3–16.** Every protocol without an asset scope has a number in this closed range.
2. **Scoped band is exactly 17–30**, and `scoped = unscoped + assetScopeFormatOffset` with `assetScopeFormatOffset = 14`. `hasAssetScopeFormat` tests the range; `unscopedFormat` subtracts the offset. These fourteen numbers are **frozen**: published stores carry them, so the offset cannot change without renumbering existing stores.
3. **The two bands are disjoint**, and the scoped band begins one past the highest unscoped number. There is therefore **no headroom**: an unscoped protocol numbered 17 would be read as the scoped encoding of 3, and `unscopedFormat(17)` would silently return 3.
4. **Conflict variants use two different encodings.** For 3, 4 and 5 the variant is base `+ receiptConflictSchemaOffset` (`= 3`), giving 6, 7 and 8. From 9 onward the variant is the next consecutive number (`+ 1`): 9→10, 11→12, 13→14, 15→16. New protocols follow the consecutive form; `receiptConflictSchemaOffset` applies only to the original trio and must not be generalized.
5. **Promotion preserves the protocol.** The first retained losing receipt offer promotes a store from a base number to its conflict variant inside the recording transaction. `protocolSchemaNumber` maps any number back to its governing protocol.
6. **Reopen and replay preserve the number.** There is no migration or downgrade path.

Invariant 3 is enforced at compile time in `internal/executor/asset_scopes.go`. That assertion stops the build if the highest unscoped number reaches the bottom of the scoped band — it is what makes a collision a build failure rather than a misread store. It cannot see numbers allocated in another repository, which is why this registry exists.

## Allocating a protocol after 16

Invariant 2 freezes 17–30, so the offset cannot be raised and a new unscoped protocol cannot take a number in that band. Two schemes allocate above it without renumbering anything.

### Option A — explicit table (recommended)

Replace the arithmetic in `hasAssetScopeFormat`, `unscopedFormat` and `protocolSchemaNumber` with a literal registry keyed by format number, each entry naming its protocol, whether it is asset-scoped, and the unscoped number it corresponds to. The existing 3–30 entries are transcribed from the table above, so no store is renumbered.

- Collisions become impossible to express: a duplicate constant key in a Go map literal is a compile error.
- A new protocol takes the next free number with no arithmetic relationship to anything, so there is no band to exhaust and no offset to keep consistent.
- The table is the registry, so this document and the decoder cannot drift, and a second implementation can consume one list rather than reimplementing three functions' arithmetic.
- Cost: every number must be written down once. That is the point.

### Option B — periodic bands

Keep `assetScopeFormatOffset = 14` and treat the numbers as generations of 28: generation 0 is the frozen 3–16 / 17–30, generation 1 is 31–44 / 45–58, generation 2 is 59–72 / 73–86. `hasAssetScopeFormat(v)` becomes `(v - SchemaVersion) mod 28 >= 14`, and `unscopedFormat` still subtracts 14.

- No renumbering, and the decoder keeps its current shape.
- Each generation is capped at fourteen unscoped protocols. Generation 0 is already full, which is the present problem deferred rather than removed, and a fifteenth protocol in any generation is unrepresentable.
- The period-28 rule is implicit in modular arithmetic. A reader who does not know the rule cannot derive it from a single number, and a second implementation must reproduce it exactly.

### Recommendation

Option A. The cross-repository requirement is that one list of numbers be authoritative for two implementations; a table satisfies that directly, while Option B requires both sides to agree on arithmetic that neither store nor document carries. Option A also removes the headroom problem permanently instead of moving it to generation 1.

Either option is a change to format decoding and belongs behind its own qualification, after the v0.1.0 tag.
