# API and store compatibility

## Public Go API

Applications define closed records with `schema`, compile `author.Definition` programs and wire instances with `author.Application.Provision`. Implement a trusted `effects.Adapter` to supply a tool. Hosts operate the local `runtime.Store` through `Create`, `Open`, `AdmitInput`, `Run` or `RunProgress`, continuation approval and `Close`. Readers use `InspectExecution` for typed queries and `Replay` to verify retained history offline. The `host` package wraps those calls in command-line commands for one application; its command output is not part of the contract. The exported APIs in `compose` and the supplied `adapters/*` packages support their documented bounded profiles. See public Go documentation for method signatures and ownership.

ALAN is versioned v0.MINOR.PATCH, and the contract is the same for every minor line:

- **Patch releases** (for example v0.3.0 to v0.3.1) preserve the documented public API: documented calls, error identities and configuration meanings, and the recorded fields and methods below. A patch release may add compatible behavior or correct a violation of a documented invariant.
- **Minor releases** (for example v0.3 to v0.4) may change the API, including breaking changes. Their release notes identify the affected callers and the required source changes, with migration guidance where it helps.
- **Implementation details are not part of the contract:** raw SQLite tables, executor implementation types, internal packages, internal instruction layouts, human-readable error text and example command output outside the documented quickstart.
- **Store compatibility is separate.** API compatibility says nothing about which stores a release can open or create; the [SQLite and history](#sqlite-and-history) section and each release's notes state that explicitly.

There is no v1.0 commitment or deprecation schedule yet. Use keyed struct literals and `errors.Is`, and pin a release in your application.

Most data types in `runtime` are aliases of types defined in internal packages. Tools that compare exported API stop at an alias, so the fields and methods a caller can reach through each exported `runtime` type are recorded in [`runtime/testdata/api-surface.golden`](../../runtime/testdata/api-surface.golden). `TestPublicTypeSurface` fails when an internal change alters that shape, and the change is then reviewed as a diff of the golden file. The recorded fields and methods of the documented types are part of the contract above. `runtime.ExternalRequest` and `runtime.ExternalReceipt` are the wire contract of the built-in external profile, defined in `internal/externalwire`.

`runtime.DefaultLimits()` returns bounds for one `Create`, `Open`, `Inspect` or `Replay` call. They are never retained, so a store may be reopened under different bounds. `RunOptions` requires positive step and dispatch budgets on every call. Zero in-flight and timeout fields select the documented defaults. The default effect timeout is chosen for a local adapter; a model provider needs its own. An empty registry can run local steps and reports an unavailable capability when a request needs a tool. Check the returned error and durable state after interruption or budget exhaustion. [Execution progress](../execution-progress.md)

Only a `runtime.Store` obtained from `Create` or `Open` owns a database. Calling any other method on a zero or nil `Store` is unsupported and returns an error matching `sql.ErrConnDone` rather than faulting. `Namespace` reports an empty namespace and `Close` succeeds.

## SQLite and history

Store formats have a separate version contract. At open, the runtime checks metadata, SQLite's version marker, required structures and ledger invariants before renewing ownership. Inspect and replay can read supported stores without an adapter. An unsupported version returns `runtime.ErrVersion`; inconsistent retained evidence can return `runtime.ErrCorrupt`. Keep operating system and SQLite errors available to the caller.

| Original format | Corresponding asset-scoped format | Protocol |
| --- | --- | --- |
| 3 / 6 | 17 / 20 | Ordinary computation |
| 4 / 7 | 18 / 21 | Finite composition |
| 5 / 8 | 19 / 22 | Controlled receipt reconciliation |
| 9 / 10 | 23 / 24 | Local dispatch admission evidence |
| 11 / 12 | 25 / 26 | Protected continuation |
| 13 / 14 | 27 / 28 | Request authority v1 |
| 15 / 16 | 29 / 30 | Exact request binding v2 |
| 31 / 33 | 35 / 37 | Finite composition with descendant draining (`alan/composition/v2`) |
| 32 / 34 | 36 / 38 | Controlled receipt reconciliation with descendant draining |
| 39 / 40 | 43 / 44 | Local dispatch admission evidence with descendant draining |
| 41 / 42 | 45 / 46 | Protected continuation with descendant draining |
| 47 / 48 | 49 / 50 | Ordinary computation with operator release of unknown adapter calls (`Provision.UnknownRelease`) |
| 51 / 52 | 53 / 54 | 47 plus adoption of a peer's answer for an unknown adapter call (`Provision.PeerSettlement`, from v0.3) |
| 57 / 58 | 59 / 60 | Finite composition with descendant draining and template admission (`Provision.TemplateAdmission`) |
| 110 / 113 | 116 / 117 | Ordinary computation with the admission log (from v0.3) |
| 111 / 114 | 118 / 119 | Finite composition with descendant draining and the admission log (from v0.3) |
| 112 / 115 | — | Controlled receipt reconciliation with descendant draining and the admission log (from v0.3) |
| 126 / 129 | 132 / 133 | 110 with list segments (from v0.3) |
| 127 / 130 | 134 / 135 | 111 with list segments (from v0.3) |
| 128 / 131 | — | 112 with list segments (from v0.3) |
| 136 / 139 | 142 / 143 | 126 with receives in admission order (from v0.5; the `Create` default) |
| 137 / 140 | 144 / 145 | 127 with receives in admission order (from v0.5; the `Create` default) |
| 138 / 141 | — | 128 with receives in admission order (from v0.5; the `Create` default) |
| 146 / 147 | 148 / 149 | 47 with the admission log, list segments and admission order (`Provision.UnknownRelease`, from v0.5) |
| 150 / 151 | 152 / 153 | Ordinary computation with adoption of a peer's checked statement, and no release (`Provision.PeerSettlement`, from v0.5) |
| 154 / 155 | 156 / 157 | 150 plus operator release (both options, from v0.5) |
| 158, 159, 160, 161 | — | Protocol stores: ordinary, with release, with peer settlement, with both (`Provision.Protocol`, from v0.5) |
| 162 / 163 | 164 / 165 | 136 with [sleeps and message deadlines](../deadlines.md) (chosen by a program that uses them, from v0.5) |
| 166 / 167 | 168 / 169 | 136 with [upgrades of open runs](../agent-upgrades.md) (`Provision.Upgrades`, from v0.5) |
| 170 / 171 | 172 / 173 | 146 with sleeps, message deadlines and [deadlines on calls](../deadlines.md#deadlines-on-calls) (chosen by a program that uses them, from v0.5) |

Each pair's second version retains conflicting receipt evidence; 158–161 retain it from creation and never change number. Formats 31–54, 57–60, 110–119 and 126–173 are explicit numbers from a table, not offsets of 3–30. From v0.3, `Create` gives a new store on the ordinary, composition v2 or reconciliation v2 line its admission-log form (110, 111, 112, 116 or 118) unless `Provision.WithoutAdmissionLog` is set; alan v0.2 and earlier reject 110–119 with `ErrVersion` ([admission log](../admission-log.md)). In v0.3 and v0.4, `Provision.ListSegments` selected the list-segment twin (126–135) instead, which alan v0.2 also rejects ([list segments](../list-segments.md)). From v0.5, `Create` keeps list segments and consumes pending observations in [admission order](../admission-log.md#admission-order) by default, so a new store's number changes from 110, 111, 112, 116 or 118 to 136, 137, 138, 142 or 144. Release and peer settlement stores change from 47, 49, 51 or 53 to 146, 148, 150 or 152 (154 or 156 with both options); `Provision.WithoutAdmissionLog` or `Provision.WithoutListSegments` keeps the earlier number, and existing stores keep theirs. In 150–157 a peer settlement store adopts with `Store.AdoptStatement`, needs `Provision.PeerRoutes`, and returns `ErrVersion` from `Store.AdoptPeerAnswer`. **alan v0.4 and earlier reject 136–173 with `ErrVersion`.** A provision with a program that uses `Sleep`, `ReceiveWithin`, `Matching` or `Token` creates 162 or 164, one that uses `AwaitWithin`, or any of these with `Provision.UnknownRelease`, creates 170 or 172, and `Provision.Upgrades` creates 166 or 168. `Create` makes 158–161 only when `Provision.Protocol` is set, and they hold programs, identities and limits of alan-protocol 0.1 ([protocol stores](../protocol-conformance.md#protocol-stores)). `Provision.WithoutListSegments` still makes 110–119, which v0.3 and v0.4 open, and which consume in observation-ID order. This runtime opens 126–135 and continues them in ID order. `Create` gives a composition that names no version `alan/composition/v2` (31, 32, 35, 36, 39, 41, 43 or 45), except one that uses request authority, which keeps `alan/composition/v1`: request authority admits no templates, so it has no accepted descendant to drain. Naming `alan/composition/v1` still creates 4, 5, 9, 11 or their scoped forms. Its first distinct, valid losing receipt promotes the format within the transaction that records it. Existing histories retain their original asset interpretation. New deployments with assets or an explicit asset scope select the matching scoped format. Normal reopen and replay preserve the physical version. Format 1, format 2 and unknown versions are unsupported. The release qualification report identifies the concrete fixture and reader coverage. [Capability-scoped asset selection](../asset-scopes.md)

These numbers are this repository's registry. The `alan-research` executor assigns 17–20 to its own `alan/composition/v2` formats. This runtime implements the same protocol under 31–38, and extends it to dispatch admissions and continuations under 39–46, so the two repositories use different numbers for it, and a number in 17–20 identifies a store only together with the implementation that wrote it. A research reader given a scoped store from this runtime fails on a missing table instead of reporting an unsupported version. Do not open one implementation's stores with the other. Every number either repository assigns, the 17–20 collision and the numbers reserved for later protocols are listed in the [format registry](format-registry.md).

There is no general migration or downgrade operation. The one exception is `runtime.MigrateAdmissionLog`, which adds an admission log to a store in 3, 6, 17, 20, 31–35 or 37, in place and in one transaction; back up the store first, because an older reader cannot open the result. To change an existing application's asset contract, provision a new store and retain the original for its history. A pre-scope reader supporting formats 3–16 rejects the scoped formats. Rolling back after a format promotion requires a compatible reader or restoring a complete earlier backup; a backup predating a dispatch cannot establish whether that dispatch reached its endpoint.

For an upgrade, stop the owner, allow in-flight work to finish when possible, and take a [coherent backup](../store-operations.md#back-up). Preserve the database and any committed WAL frames together. Keep the binary/module version, application and adapter configuration needed to resume. Test `InspectExecution` and `Replay` on a disposable copy, then verify ownership and recovery with `Open` on that copy. Opening an interrupted store advances live epochs. [Storage and WAL behavior](../inspection.md) · [Dispatch and uncertainty](../dispatch-admissions.md)
