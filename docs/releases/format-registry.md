# Store format number registry (runtime half)

**Rule.** Across `Bourne-Intelligence-Group/alan` and `Bourne-Intelligence-Group/alan-research`, each store format number has one recorded meaning per repository, and no number gains a new meaning after it is assigned. This file is the runtime's half. The research half is [`docs/format-registry.md` in alan-research](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/format-registry.md). Assign a new number in both halves before code uses it.

- **Not cross-recognition.** Neither implementation opens the other's stores, apart from the shared lineage 3–8 that both inherited from the research split. See [compatibility](compatibility.md#sqlite-and-history).
- **Where the number lives.** A store carries its number in `metadata.schema_version` and in SQLite's `PRAGMA user_version`, and the two must agree.
- **New numbers are explicit.** Every number assigned after 30 is a named constant looked up in a table. It is not derived by offset from another number. The existing offset code for 6–8 and 17–30 is frozen and listed below for each number it produces.

Constants are in `internal/executor` at the commit that adds this file.

## Assigned numbers

| Format | Meaning | Defining expression | Band | Research meaning |
| --- | --- | --- | --- | --- |
| 1, 2 | Pre-protocol schemas. Every reader rejects them. | — | — | Same. Retired. |
| 3 | Ordinary computation | `SchemaVersion` (`store.go`) | unscoped | Shared lineage |
| 4 | Finite composition (`alan/composition/v1`) | `compositionSchemaVersion` (`composition_types.go`) | unscoped | Shared lineage |
| 5 | Controlled receipt reconciliation | `reconciliationSchemaVersion` (`reconciliation_profile.go`) | unscoped | Shared lineage |
| 6 | 3 with conflicting receipt evidence retained | `SchemaVersion + receiptConflictSchemaOffset` | unscoped | Shared lineage |
| 7 | 4 with conflicting receipt evidence retained | `compositionSchemaVersion + receiptConflictSchemaOffset` | unscoped | Shared lineage |
| 8 | 5 with conflicting receipt evidence retained | `reconciliationSchemaVersion + receiptConflictSchemaOffset` | unscoped | Shared lineage |
| 9 | Local dispatch admission evidence | `dispatchAdmissionSchema` (`receipt_conflict.go`) | unscoped | Not used |
| 10 | 9 with conflicting receipt evidence retained | `dispatchAdmissionConflictSchema` | unscoped | Not used |
| 11 | Protected continuation | `continuationSchema` | unscoped | Not used |
| 12 | 11 with conflicting receipt evidence retained | `continuationConflictSchema` | unscoped | Not used |
| 13 | Request authority v1 | `requestAuthoritySchema` (`request_authority.go`) | unscoped | Not used |
| 14 | 13 with conflicting receipt evidence retained | `requestAuthorityConflictSchema` | unscoped | Not used |
| 15 | Exact request binding v2 | `requestAuthorityBindingSchema` | unscoped | Not used |
| 16 | 15 with conflicting receipt evidence retained | `requestAuthorityBindingConflictSchema` | unscoped | Not used |
| 17–20 | Asset-scoped 3, 4, 5, 6 | unscoped `+ assetScopeFormatOffset` (`asset_scopes.go`) | scoped | **Collision.** Composition drain v2 (`alan/composition/v2`) and its promotions. See "Collision". |
| 21–30 | Asset-scoped 7–16, in order | unscoped `+ assetScopeFormatOffset` | scoped | Not used |
| 31 | Composition drain (`alan/composition/v2`) on the tables of 4 | `compositionDrainSchema` (`composition_drain_formats.go`) | unscoped | Not used |
| 32 | Reconciliation drain (`alan/composition/v2`) on the tables of 5 | `reconciliationDrainSchema` | unscoped | Not used |
| 33 | 31 with conflicting receipt evidence retained | `compositionDrainConflictSchema` | unscoped | Not used |
| 34 | 32 with conflicting receipt evidence retained | `reconciliationDrainConflictSchema` | unscoped | Not used |
| 35 | Asset-scoped 31 | `scopedCompositionDrainSchema` | scoped | Not used |
| 36 | Asset-scoped 32 | `scopedReconciliationDrainSchema` | scoped | Not used |
| 37 | Asset-scoped 33 | `scopedCompositionDrainConflictSchema` | scoped | Not used |
| 38 | Asset-scoped 34 | `scopedReconciliationDrainConflictSchema` | scoped | Not used |
| 39 | Dispatch admission with descendant draining (`alan/composition/v2`) on the tables of 9 | `dispatchDrainSchema` (`composition_drain_formats.go`) | unscoped | Not used |
| 40 | 39 with conflicting receipt evidence retained | `dispatchDrainConflictSchema` | unscoped | Not used |
| 41 | Protected continuation with descendant draining on the tables of 11 | `continuationDrainSchema` | unscoped | Not used |
| 42 | 41 with conflicting receipt evidence retained | `continuationDrainConflictSchema` | unscoped | Not used |
| 43 | Asset-scoped 39 | `scopedDispatchDrainSchema` | scoped | Not used |
| 44 | Asset-scoped 40 | `scopedDispatchDrainConflictSchema` | scoped | Not used |
| 45 | Asset-scoped 41 | `scopedContinuationDrainSchema` | scoped | Not used |
| 46 | Asset-scoped 42 | `scopedContinuationDrainConflictSchema` | scoped | Not used |
| 47 | Release line: the ordinary computation of 3 plus operator release of unknown adapter awaits (`Provision.UnknownRelease`) | `releaseSchema` (`release_formats.go`) | unscoped | Not used |
| 48 | 47 with conflicting receipt evidence retained | `releaseConflictSchema` | unscoped | Not used |
| 49 | Asset-scoped 47 | `scopedReleaseSchema` | scoped | Not used |
| 50 | Asset-scoped 48 | `scopedReleaseConflictSchema` | scoped | Not used |
| 51 | Peer settlement line: the release line 47 plus adoption of a peer's answer for an unknown adapter call (`Provision.PeerSettlement`), tables `peer_adoptions`, `peer_adoption_conflicts`, `peer_late_results` | `peerSettlementSchema` (`release_formats.go`) | unscoped | Not used |
| 52 | 51 with conflicting receipt evidence retained | `peerSettlementConflictSchema` | unscoped | Not used |
| 53 | Asset-scoped 51 | `scopedPeerSettlementSchema` | scoped | Not used |
| 54 | Asset-scoped 52 | `scopedPeerSettlementConflictSchema` | scoped | Not used |
| 55–56 | **Reserved** for further release lines (Phase 4E) | explicit constants | — | Not used |
| 57 | Template admission (Phase 4F) on the composition drain line 31: `alan/composition/v2` plus the tables `template_admissions` and `admitted_templates` (`Provision.TemplateAdmission`) | `templateAdmissionSchema` (`template_admission_formats.go`) | unscoped | Not used |
| 58 | 57 with conflicting receipt evidence retained | `templateAdmissionConflictSchema` | unscoped | Not used |
| 59 | Asset-scoped 57 | `scopedTemplateAdmissionSchema` | scoped | Not used |
| 60 | Asset-scoped 58 | `scopedTemplateAdmissionConflictSchema` | scoped | Not used |
| 100–109 | Research's Phase 2E admission-log formats | — | — | Research only. Never used here. |
| 110 | Ordinary computation (3) with the admission log (`alan/ordinary/log-v1`) | `ordinaryLogSchema` (`admission.go`) | unscoped | Not used |
| 111 | Composition drain (31) with the admission log (`alan/composition-v2/log-v1`) | `compositionDrainLogSchema` | unscoped | Not used |
| 112 | Reconciliation drain (32) with the admission log (`alan/reconciliation-v2/log-v1`) | `reconciliationDrainLogSchema` | unscoped | Not used |
| 113 | 110 with conflicting receipt evidence retained (body 6) | `ordinaryLogConflictSchema` | unscoped | Not used |
| 114 | 111 with conflicting receipt evidence retained (body 33) | `compositionDrainLogConflictSchema` | unscoped | Not used |
| 115 | 112 with conflicting receipt evidence retained (body 34) | `reconciliationDrainLogConflictSchema` | unscoped | Not used |
| 116 | Asset-scoped ordinary (17) with the admission log (`alan/scoped-ordinary/log-v1`) | `scopedOrdinaryLogSchema` | scoped | Not used |
| 117 | 116 with conflicting receipt evidence retained (body 20) | `scopedOrdinaryLogConflictSchema` | scoped | Not used |
| 118 | Asset-scoped composition drain (35) with the admission log (`alan/scoped-composition-v2/log-v1`) | `scopedCompositionDrainLogSchema` | scoped | Not used |
| 119 | 118 with conflicting receipt evidence retained (body 37) | `scopedCompositionDrainLogConflictSchema` | scoped | Not used |
| 120, 121 | Research's Phase 4E release line: ordinary computation with the admission log and operator release of unknown adapter awaits, and its receipt-conflict promotion | — | — | Research only. Never used here. |
| 122, 123 | Research's Phase 4F template-admission line: composition drain v2 with the admission log and templates admitted at run time, and its receipt-conflict promotion | — | — | Research only. Never used here. |
| 124, 125 | Research's Phase 4I peer settlement line: its release line 120 plus adoption of a peer's answer, and its receipt-conflict promotion | — | — | Research only. Never used here. |
| 126 | List-segment twin of 110 (`alan/ordinary/log-v1/segments-v1`, `Provision.ListSegments`) | `ordinarySegmentSchema` (`segments.go`) | unscoped | Not used |
| 127 | List-segment twin of 111 | `compositionDrainSegmentSchema` | unscoped | Not used |
| 128 | List-segment twin of 112 | `reconciliationDrainSegmentSchema` | unscoped | Not used |
| 129 | List-segment twin of 113 (126 promoted) | `ordinarySegmentConflictSchema` | unscoped | Not used |
| 130 | List-segment twin of 114 (127 promoted) | `compositionDrainSegmentConflictSchema` | unscoped | Not used |
| 131 | List-segment twin of 115 (128 promoted) | `reconciliationDrainSegmentConflictSchema` | unscoped | Not used |
| 132 | List-segment twin of 116 | `scopedOrdinarySegmentSchema` | scoped | Not used |
| 133 | List-segment twin of 117 (132 promoted) | `scopedOrdinarySegmentConflictSchema` | scoped | Not used |
| 134 | List-segment twin of 118 | `scopedCompositionDrainSegmentSchema` | scoped | Not used |
| 135 | List-segment twin of 119 (134 promoted) | `scopedCompositionDrainSegmentConflictSchema` | scoped | Not used |
| 136 | Admission-order twin of 126 (`alan/ordinary/log-v1/segments-v1/admission-order-v1`, the `Create` default) | `ordinaryOrderedSchema` (`admission_order.go`) | unscoped | Not used |
| 137 | Admission-order twin of 127 | `compositionDrainOrderedSchema` | unscoped | Not used |
| 138 | Admission-order twin of 128 | `reconciliationDrainOrderedSchema` | unscoped | Not used |
| 139 | Admission-order twin of 129 (136 promoted) | `ordinaryOrderedConflictSchema` | unscoped | Not used |
| 140 | Admission-order twin of 130 (137 promoted) | `compositionDrainOrderedConflictSchema` | unscoped | Not used |
| 141 | Admission-order twin of 131 (138 promoted) | `reconciliationDrainOrderedConflictSchema` | unscoped | Not used |
| 142 | Admission-order twin of 132 | `scopedOrdinaryOrderedSchema` | scoped | Not used |
| 143 | Admission-order twin of 133 (142 promoted) | `scopedOrdinaryOrderedConflictSchema` | scoped | Not used |
| 144 | Admission-order twin of 134 | `scopedCompositionDrainOrderedSchema` | scoped | Not used |
| 145 | Admission-order twin of 135 (144 promoted) | `scopedCompositionDrainOrderedConflictSchema` | scoped | Not used |
| 146 | Release line 47 with the admission log, list segments and admission order (`Provision.UnknownRelease`) | `releaseOrderedSchema` (`settlement_formats.go`) | unscoped | Not used |
| 147 | 146 with conflicting receipt evidence retained | `releaseOrderedConflictSchema` | unscoped | Not used |
| 148 | Asset-scoped 146 | `scopedReleaseOrderedSchema` | scoped | Not used |
| 149 | Asset-scoped 147 | `scopedReleaseOrderedConflictSchema` | scoped | Not used |
| 150 | Peer settlement without release (`Provision.PeerSettlement`): the tables of 51 plus `peer_routes`, the admission log, list segments and admission order | `statementOrderedSchema` (`settlement_formats.go`) | unscoped | Not used |
| 151 | 150 with conflicting receipt evidence retained | `statementOrderedConflictSchema` | unscoped | Not used |
| 152 | Asset-scoped 150 | `scopedStatementOrderedSchema` | scoped | Not used |
| 153 | Asset-scoped 151 | `scopedStatementOrderedConflictSchema` | scoped | Not used |
| 154 | Peer settlement with release (both options): 150 plus operator release | `statementReleaseOrderedSchema` (`settlement_formats.go`) | unscoped | Not used |
| 155 | 154 with conflicting receipt evidence retained | `statementReleaseOrderedConflictSchema` | unscoped | Not used |
| 156 | Asset-scoped 154 | `scopedStatementReleaseOrderedSchema` | scoped | Not used |
| 157 | Asset-scoped 155 | `scopedStatementReleaseOrderedConflictSchema` | scoped | Not used |
| 158 | Protocol store for alan-protocol 0.1 (`Provision.Protocol`): the ordinary line with the admission log, list segments, admission order and the conflicting-receipt table | `protocolSchema` (`protocol_store.go`) | unscoped | Not used |
| 159 | 158 with operator release | `protocolReleaseSchema` | unscoped | Not used |
| 160 | 158 with peer settlement and no release | `protocolStatementSchema` | unscoped | Not used |
| 161 | 158 with both | `protocolStatementReleaseSchema` | unscoped | Not used |
| 162 | 136 with timed waits (a program with `alan/1m/v1`) | `ordinaryTimedSchema` (`timed_formats.go`) | unscoped | Not used |
| 163 | 162 with conflicting receipt evidence retained | `ordinaryTimedConflictSchema` | unscoped | Not used |
| 164 | Asset-scoped 162 | `scopedOrdinaryTimedSchema` | scoped | Not used |
| 165 | Asset-scoped 163 | `scopedOrdinaryTimedConflictSchema` | scoped | Not used |
| 166 | 136 with agent upgrades (`Provision.Upgrades`) | `ordinaryUpgradeSchema` (`upgrade_formats.go`) | unscoped | Not used |
| 167 | 166 with conflicting receipt evidence retained | `ordinaryUpgradeConflictSchema` | unscoped | Not used |
| 168 | Asset-scoped 166 | `scopedOrdinaryUpgradeSchema` | scoped | Not used |
| 169 | Asset-scoped 167 | `scopedOrdinaryUpgradeConflictSchema` | scoped | Not used |
| 170 | 146 with timed waits, also on adapter calls (a program with `alan/1n/v1`, or `alan/1m/v1` with `Provision.UnknownRelease`) | `callTimerSchema` (`timed_formats.go`) | unscoped | Not used |
| 171 | 170 with conflicting receipt evidence retained | `callTimerConflictSchema` | unscoped | Not used |
| 172 | Asset-scoped 170 | `scopedCallTimerSchema` | scoped | Not used |
| 173 | Asset-scoped 171 | `scopedCallTimerConflictSchema` | scoped | Not used |

The scoped band, expanded: 17←3, 18←4, 19←5, 20←6, 21←7, 22←8, 23←9, 24←10, 25←11, 26←12, 27←13, 28←14, 29←15, 30←16.

**61 is the first unreserved number.** Numbers 61–99 and from 174 up are free. 170–173 were assigned on 2026-12-23 for deadlines on calls (ALN-154); see "Deadlines on calls" below. 166–169 were assigned on 2026-12-23 for agent upgrades (ALN-151); see "Agent upgrades" below. 162–165 were assigned on 2026-12-22 for timed waits (ALN-146); see "Timed waits" below. 158–161 were assigned on 2026-12-22 for protocol stores (ALN-139); see "Protocol stores" below. 146–157 were assigned on 2026-12-22 for settlement (ALN-137); see "Settlement" below. 136–145 were assigned on 2026-12-22 for admission order (ALN-136); see "Admission order" below. 126–135 were assigned on 2026-12-15 for list segments (ALN-104); see "List segments" below. 51–54 were assigned on 2026-12-14 for peer settlement (ALN-83, ALN-84) and 124–125 recorded; see "Phase 4I peer settlement" below. 110–119 were assigned on 2026-12-13 for the admission log (ALN-81); see "Admission log" below. 57–60 were assigned on 2026-12-12 for template admission (ALN-63); see "Phase 4F template admission" below. 47–56 were reserved and 120–121 recorded on 2026-12-11 for Phase 4E (ALN-55), and 47–50 assigned the same day by the port (ALN-56); see "Phase 4E release" below. 39–46 were assigned on 2026-12-11 for ALN-52; request authority (13–16) has no v2 line because it admits no templates and so has no descendant to drain. Take a new number from them only by adding a row here and in the research half first.

## Admission log (110–119), assigned 2026-12-13 (ALN-81)

The port of research's Phase 2E admission log (research `fe78de10`, [port note](../research-ports/admission-log.md)) takes the whole reserved block. Each number is a row of `admissionLines` in `internal/executor/admission.go`, looked up and never computed by offset, with its lineage marker in `metadata.lineage`. The reader requires the marker exactly on 110–119, and requires the column and the admission tables to be absent on every other number.

- **Body.** Each row names its body, the format without the log: 110→3, 111→31, 112→32, 113→6, 114→33, 115→34, 116→17, 117→20, 118→35, 119→37. The decoder reads a log store as its body; only the log, the version gate and promotion read the number on disk.
- **Promotion** is looked up in the row and logged as a `format` record: 110→113, 111→114, 112→115, 116→117, 118→119.
- **Defaults.** `Create` gives each of the five unpromoted bodies its log form unless `Provision.WithoutAdmissionLog` is set. `MigrateAdmissionLog` maps all ten bodies to their log form.
- **Which lines.** The lines a new deployment most often gets: ordinary and composition drain v2, each unscoped and asset-scoped, and the reconciliation drain. Ten numbers cannot cover more. Composition v1 (4, 5), dispatch admission and continuation (9–12, 39–46), request authority (13–16), asset-scoped reconciliation drain (36), release (47–50) and template admission (57–60) have no log form. A log form for any of them needs a new block, reserved in both halves first.
- **Not research's numbers.** Research's 100–109 are the same protocol on research's lines, with markers `alan-research/<line>/log-v1`. Neither repository reads the other's.

## List segments (126–135), assigned 2026-12-15 (ALN-104)

From audit finding CX-20261215-1 (quadratic tool-loop history), design approved by Jake on 2026-12-15; recorded in alan-research's registry in the same block. Each number is a row of `admissionLines`, added by `segments.go` from its twin in `segmentTwins`, with the twin's lineage plus `/segments-v1` (before any `+receipt-conflict`). [List segments](../list-segments.md)

- **Body and rules** are the twin's: 126→110, 127→111, 128→112, 129→113, 130→114, 131→115, 132→116, 133→117, 134→118, 135→119. Only the physical form of history rows and intent, attempt and adapter-attempt descriptors differs: lists are stored once in the tables `list_segments`, `list_items` and `list_refs`, which exist exactly on these numbers.
- **Promotion** follows the twin: 126→129, 127→130, 128→131, 132→133, 134→135.
- **Creation.** From v0.3 to v0.4, `Provision.ListSegments` made these numbers on request. During v0.5 development they were the `Create` default (ALN-119). From v0.5 `Create` makes their admission-order twins 136–145 instead, and this runtime still opens, runs and replays 126–135. `Create` needs the log for them, and there is no migration into or out of these numbers.
- **Lines without twins.** Release, peer settlement and template admission (47–60) and every line without a log form.

## Admission order (136–145), assigned 2026-12-22 (ALN-136)

From [alan #112](https://github.com/Bourne-Intelligence-Group/alan/issues/112), found by the alan-protocol 0.1.0 conformance harness. Recorded in alan-research's registry in the same block. Each number is a row of `admissionLines`, added by `admission_order.go` from its twin in `orderedTwins`, with the twin's lineage plus `/admission-order-v1` (before any `+receipt-conflict`).

- **What differs from 126–135.** One rule: a receive consumes the eligible pending observation admitted first, where every other format consumes the one whose ID sorts first. Admission order is the position of the observation's record in the admission log. `Commit` refuses a selection that passes over an earlier eligible observation, and `Replay` checks every retained selection (alan-protocol OP-RUN-3, REPLAY-10, INV-14).
- **Refusal reason (ALN-140, before any release made these numbers).** An input under an obligation the target's program does not declare is refused as `schema_invalid`, where every other format says `route_denied` (alan-protocol OP-ADMIT-1). A reader accepts `route_denied` there too, so a store made by a development build between the two changes still replays.
- **Admissions and attempts (ALN-137, before any release made these numbers; approved by the maintainer on 2026-12-22).** The log also covers every input admission, refusals and fences included, as `admission` records, and an admission may carry the sender's attempt epoch (`Attempt` in its descriptor). The record tag in `admission_profile` is `alan/admission-record/v2`, and every digest binds it. A store that a development build made before this has the tag `alan/admission-record/v1`: it still opens, runs and replays with its original coverage, and refuses an attempt with `ErrVersion`.
- **Program text (ALN-139, before any release made these numbers; approved by the maintainer on 2026-12-22).** 136–157 refuse a program whose bytes can be read two ways: invalid UTF-8, a lone surrogate escape, a repeated key, or a key not spelled as its field. `Create` refuses it, and `Open` and `Replay` report it as `ErrCorrupt` (`program_text.go`). A development store that holds such a program no longer opens. Every other number keeps the lenient reading.
- **Why new numbers.** The rule decides which history a store computes. A store in 126–135 may already hold selections made in ID order, and an older reader would continue a new store in ID order. The number keeps the two apart.
- **Tables** are the twin's, plus the partial index `observations_pending`.
- **Promotion** follows the twin: 136→139, 137→140, 138→141, 142→143, 144→145.
- **Created by default** wherever `Create` makes a list-segment store. There is no migration into or out of these numbers.
- **Lines without twins** keep ID order: 110–119, every line without a log form, and the release and peer settlement stores in 47–54. New release and peer settlement stores use 146–157 (below).

## Timed waits (162–165), assigned 2026-12-22 (ALN-146)

From alan-research's Phase 5B [production design](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5b/02-production-design.md), approved by the maintainer on 2026-12-22. Recorded in alan-research's registry in the same block. Each number is a row of `admissionLines`, added by `timed_formats.go` from its twin in `timedTwins`, with the twin's lineage plus `/timers-v1` (before any `+receipt-conflict`). [Sleeps and deadlines](../deadlines.md)

- **Twins and body.** 162→136, 163→139, 164→142, 165→143. The rules of 136–157 for admission order, refusal reasons, input admissions, attempts and program text apply. The first tag `alan/admission-record/v1` is refused here.
- **What they add.** The tables `timed_waits` (run, position, reading, deadline) and `observation_readings`, which exist exactly on these numbers; the log record kind `wait`; and the reading in every `observation` record. The record tag is `alan/admission-record/v3`.
- **A new observation.** Kind `timer`, provenance `runtime-timer`, with an ID derived from the run and the position of its wait. No transport admits it, and nothing else may have that provenance in a store with these numbers.
- **Program semantics.** `alan/1m/v1` (`alan/author/v8`) is `alan/1j/v1` plus `Within`, `Where` and the opcode `token`. It is valid only in 162–165 and 170–173; every other number refuses it with `ErrVersion`.
- **Promotion.** 162→163, 164→165.
- **Creation.** `Create` makes 162 or 164 exactly when a provisioned program has `alan/1m/v1`, none has `alan/1n/v1` and `Provision.UnknownRelease` is not set. Any option that would leave the ordinary line, its log, its segments or its admission order is `ErrVersion`. There is no migration into or out of these numbers.
- **Lines without a timed form.** All others: composition, reconciliation, template admission and peer settlement. The release line has 170–173.

## Agent upgrades (166–169), assigned 2026-12-23 (ALN-151)

From alan-research's Phase 5A [production design](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5a/04-production-design.md). The maintainer approved the build on 2026-12-23. Recorded in alan-research's registry in the same block. Each number is a row of `admissionLines`, added by `upgrade_formats.go` from its twin in `upgradeTwins`, with the twin's lineage plus `/upgrades-v1` (before any `+receipt-conflict`). [Upgrading a running agent](../agent-upgrades.md)

- **Twins and body.** 166→136, 167→139, 168→142, 169→143. The rules of 136–157 for admission order, refusal reasons, input admissions, attempts and program text apply.
- **What they add.** The table `run_transitions` (run, place in its history, both versions, owner epoch, the observations pending at it, the rules it was admitted under, the state it produced), which exists exactly on these numbers, and the log record kind `upgrade`. The record tag is `alan/admission-record/v4`.
- **Meaning of `runs.program_id`.** The version the run started with. The last transition names the version in force. In every other format the two are the same.
- **Rules.** `guard` is `alan/upgrade-guard/v1`: the preconditions, D1 to D3 and R1 to R3 of the design, as `checkUpgrade` applies them. A change to what is admitted needs a new name, and replay keeps the old rules for the old name.
- **Program semantics.** Those of 136–145. `alan/1m/v1` (timed waits) is refused with `ErrVersion`.
- **Promotion.** 166→167, 168→169.
- **Creation.** `Create` makes 166 or 168 exactly when `Provision.Upgrades` is set. Any option that would leave the ordinary line, its log, its segments or its admission order is `ErrVersion`. There is no migration into or out of these numbers.
- **Lines without an upgrade form.** All others: composition, reconciliation, release, peer settlement, template admission, protocol stores and timed waits.

## Deadlines on calls (170–173), assigned 2026-12-23 (ALN-154)

From alan-research's Phase 5B [design for calls](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5b/03-call-deadlines-design.md), approved by the maintainer on 2026-12-23. Recorded in alan-research's registry in the same block. Each number is a row of `admissionLines` and of `settlementLines`, added by `timed_formats.go` from its twin in `timedTwins`, with the twin's lineage plus `/call-timers-v1` (before any `+receipt-conflict`). [Deadlines on calls](../deadlines.md#deadlines-on-calls)

- **Twins and body.** 170→146, 171→147, 172→148, 173→149. All rules of the twin apply, and all of 162–165 above: the tables `timed_waits` and `observation_readings`, the record kind `wait` and the observation of kind `timer`.
- **What they add.** Three tables, which exist exactly on these numbers: `call_waits` (the call each wait for a call is for), `gate_readings` (the clock when a call was sent under a deadline) and `withdrawn_calls` (a call that a timeout withdrew, that wait, and the call's known result). The `wait` record also covers the call, the `gate` record its reading, and `withdraw` is a new record kind. The record tag is `alan/admission-record/v5`.
- **A timeout of a wait for a call** has the payload `sent`. If the call had not been sent, the log continues with the observation of its known result (`valid=false`, disposition `withdrawn`, typed defaults) and its `withdraw` record, in the same transaction. An adapter's own answer `withdrawn` is recorded as `protocol_invalid` here, and only here.
- **One commit.** A result is retained with its observation, and a refused attempt with its result and observation. In every other format they are two commits.
- **Repeats.** `unresolved_duplicate` also refuses a byte-identical request that the run committed after it had consumed a timeout with `sent` true and before it had read a result of that call.
- **Program semantics.** `alan/1n/v1` (`alan/author/v9`) is `alan/1m/v1` plus `Within` and `Sent` on a receive of an adapter result. It is valid only on these numbers.
- **Release.** `ReleaseUnknown` is permitted on all of them, and refused with `timed_out` for a wait that has timed out or is due to.
- **Promotion.** 170→171, 172→173.
- **Creation.** `Create` makes 170 or 172 exactly when a provisioned program has `alan/1n/v1`, or has `alan/1m/v1` and `Provision.UnknownRelease` is set. Any option that would leave the release line, its log, its segments or its admission order is `ErrVersion`. There is no migration into or out of these numbers.

## Settlement (146–157), assigned 2026-12-22 (ALN-137)

From [alan #113](https://github.com/Bourne-Intelligence-Group/alan/issues/113), found by the alan-protocol 0.1.0 conformance harness; design approved by the maintainer on 2026-12-22. Recorded in alan-research's registry in the same block. Each number is a row of `settlementLines` in `settlement_formats.go`, looked up and never computed by offset, with its own lineage marker `alan/<line>/log-v1/segments-v1/admission-order-v1`.

- **Body.** 146–149 → 47–50. 150–153 and 154–157 → 51–54. The body gives the tables; the rules below come from the number on disk.
- **Two independent options.** 146–149 permit `ReleaseUnknown` only, 150–153 `AdoptStatement` only, 154–157 both. In 150–153 the release tables exist and stay empty.
- **Log coverage.** That of 136–145 with record tag `alan/admission-record/v2`, plus one record kind per settlement row: `gate`, `release`, `late`, `adoption`, `conflict`, `peer-late`. A late record also binds the late result. The `store` record of 150–157 binds every route.
- **Routes.** 150–157 have the table `peer_routes`, written at creation and never changed. The reader requires it exactly on these numbers.
- **What an adoption retains.** 150–157 retain the peer's whole statement (`Statement`) where 51–54 retain an unchecked answer (`Evidence`). `Replay` checks every retained statement against the call, its route and its dispatch gate.
- **Promotion.** 146→147, 148→149, 150→151, 152→153, 154→155, 156→157.
- **Creation.** `Provision.UnknownRelease` makes 146 or 148, `Provision.PeerSettlement` 150 or 152, and both 154 or 156. `WithoutAdmissionLog` or `WithoutListSegments` keeps 47–54. There is no migration into or out of these numbers.

## Protocol stores (158–161), assigned 2026-12-22 (ALN-139)

From [alan #115](https://github.com/Bourne-Intelligence-Group/alan/issues/115); design approved by the maintainer on 2026-12-22. Recorded in alan-research's registry in the same block. Each number is a row of `settlementLines`, with lineage marker `alan/<line>/log-v1/segments-v1/admission-order-v1`. [Protocol stores](../protocol-conformance.md#protocol-stores)

- **Body.** 158 → 6, 159 → 48, 160 and 161 → 52. 160 and 161 also have `peer_routes`. The log coverage and rules are those of 139 (158), 147 (159), 151 (160) and 155 (161).
- **Programs.** `programs.artifact` holds the canonical `enc-1` bytes of a protocol program document, `programs.semantics` is `alan-protocol/program/0.1`, and the ID is `program:enc-1:sha256:<hex>`.
- **Identities.** `metadata.semantics` is `alan-protocol/0.1` and `metadata.key_version` is 3: intent, observation and external-key identities are those of alan-protocol chapter 7. A store that names another protocol version is refused with `ErrVersion`.
- **Limits.** The object limits of alan-protocol 0.1 (ENC-22) apply where an object enters, and `Replay` checks them again. The caller's `Limits` do not apply.
- **What stays.** Rows other than programs keep this runtime's JSON. The table layout is not part of the protocol.
- **Promotion.** None. The conflicting-receipt table exists from creation.
- **Creation.** `Provision.Protocol`, with `UnknownRelease`, `PeerSettlement` or both. There are no asset-scoped forms, and no migration into or out of these numbers.

## Phase 4F template admission (122–123 research), 2026-12-12 (ALN-62)

- **Research 122 and 123.** alan-research assigned 122 (`alan-research/composition-v2/log-v1/template-admission-v1`) and its receipt-conflict promotion 123 for the research implementation of the [Phase 4F contract](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase4f/00-contract.md): a run admits a content-addressed template at run time, checked against its authority at admission and against the spawning run's authority at every spawn, and charged to a new admission dimension of the root envelope. They are research only and are never used here. Research also assigned program semantics `alan/1k/v1` (compiler `alan/author/v6`) for its `author` package.
- **The port (ALN-63)** takes its own numbers and, if it adds these rules to `alan/1j/v1`, its own semantics string. Each is added here and in the research half before code uses it. No block is reserved now, because the port decides which composition lines (31–46 and their scoped forms) gain an admission form.
- **Assigned 57–60 (ALN-63, 2026-12-12).** Only the composition drain line 31 gains an admission form, with its asset-scoped form 35 and the receipt-conflict promotion of each: 57 (template admission on the tables of 31), 58 (57 promoted), 59 (asset-scoped 57), 60 (59 promoted). They are rows of `drainFormats`, looked up like the other drain rows and never computed by offset. `Provision.TemplateAdmission` creates 57, or 59 when the provision has assets or an asset scope. `Create` refuses it with reconciliation, dispatch admissions, continuations, request authority or unknown release (`ErrVersion`), so v1 composition, 32, 39–46 and the release line have no admission form. Programs with admission declarations or dynamic invocation sites use program semantics `alan/1l/v1` (compiler `alan/author/v7`): `alan/1j/v1` plus the admission rules. Research's registry records 57–60 and `alan/1l/v1` as runtime only.

## Invariants of 3–30

1. **The unscoped band is exactly 3–16.**
2. **The scoped band is exactly 17–30**, with `scoped = unscoped + assetScopeFormatOffset` and `assetScopeFormatOffset = 14`. `hasAssetScopeFormat` tests the range, and `unscopedFormat` subtracts the offset. These numbers are **frozen** (see "Decision").
3. **The bands are disjoint and adjacent.** The scoped band begins one past the highest unscoped number, so it has no headroom: an unscoped protocol numbered 17 would be read as scoped 3.
4. **Conflict variants use two encodings.** For 3, 4 and 5 the variant is base `+ receiptConflictSchemaOffset` (`= 3`), giving 6, 7 and 8. From 9 on it is the next number: 9→10, 11→12, 13→14, 15→16 (`ensureReceiptConflictSchema`). `receiptConflictSchemaOffset` must not be generalized. Promotion keeps the scope offset, so 20 is promoted 17.
5. **Promotion keeps the protocol.** The first retained losing receipt promotes a store to its conflict variant inside the recording transaction. `protocolSchemaNumber` maps a number back to its governing protocol.
6. **Reopen and replay keep the number.** There is no migration or downgrade.

**Enforced at compile time** in `internal/executor/asset_scopes.go`:
- Invariant 3: the build fails if the highest unscoped number reaches the scoped band.
- Invariant 2: both ends of the band are pinned by equality assertions. The build fails if `assetScopeFormatOffset`, `SchemaVersion` or `maxUnscopedProtocolSchema` changes in a way that would renumber 17–30.

No assertion can see numbers assigned in the other repository. That is why this registry exists.

## Collision (17–20)

Research assigned 17–20 to composition drain v2 on 2026-11-16 (research `3d1d63fa`). This repository assigned 17–30 to its scoped band on 2026-11-24 (`3fc4c4c`). Neither ancestry contains the other's assignment.

| Number | Runtime meaning | Research meaning |
| --- | --- | --- |
| 17 | asset-scoped 3 (ordinary) | composition drain v2 |
| 18 | asset-scoped 4 (composition v1) | reconciliation drain v2 |
| 19 | asset-scoped 5 (reconciliation v1) | 17 + receipt conflict |
| 20 | asset-scoped 6 (ordinary + receipt conflict) | 18 + receipt conflict |

- **The version gate does not tell them apart.** Both repositories use `metadata.semantics = "alan/1d/v1"`.
- **What a cross read did on 2026-11-28.** The research cross-open witness opened each repository's 17–20 stores with the other and rejected all 24 cross reads. This runtime rejects research stores with `ErrVersion`, because the metadata asset-scope column is missing. Research rejects this runtime's 18 and 19 with `ErrVersion`, and its 17 and 20 with a SQLite "no such table" error.
- **Why that is not a guarantee.** Each rejection rests on an incidental structural difference, not on a check of lineage.
- **Obligation.** Re-run the witness (research `docs/foundational/phase2e/witness/xopen/run.sh`) whenever either repository changes what it numbers 17–20.

## Decision (2026-12-09, ALN-1)

**Neither repository renumbers.** This runtime keeps 17–30 as its scoped band, and v0.1.0 ships with them. Research keeps 17–20 as composition drain v2. The decision was made by Claude (Opus 5.5) on Jake's delegation, and Jake accepted it by merging alan-research #75.

**No retained store in either repository is 17–30.** Every SQLite header in tracked files of both repositories, including archive members, was read for `user_version`. That was at alan `82bcb65` and research `9277c9eb`. So the decision does not rest on retained evidence. It rests on four points:
- **Moving the band is a decoder change.** It is computed (`+14`), so moving it changes the decoder, every scoped fixture and the storage qualification campaigns.
- **Scoped stores already exist in the field.** The documented quickstart writes a scoped store (`store.go`, `version += assetScopeFormatOffset`). A renumbered reader would still have to read 17–30 as scoped, so the collision would stay on the read side.
- **Research names these numbers too.** Its manuscript and its Phase 2E line table name 17–18 for composition v2.
- **The benefit is small.** The implementations do not open each other's stores, and every later number is explicit.

**Composition v2 in this runtime** takes numbers from 31–46, not 17–20. (Assigned 31–38 on 2026-12-10, ALN-11, and 39–46 on 2026-12-11, ALN-52; see the sections below.)
- **Count.** The expected need is eight: composition and reconciliation v2, each with its conflict variant, each unscoped and scoped.
- **Form.** Each number is a named constant in a lookup table, not an offset from 3–16 or 17–20. Each carries a lineage marker of the form `alan/<line>` that its reader checks, as research's Phase 2E formats do.
- **No shared lineage.** These stores do not share lineage with research 17–20, unlike 3–8, so the same protocol has different numbers in the two repositories.

The lookup-table refactor of 3–30 that PR #40 proposed is not part of this decision. It is a decoder change that needs its own qualification after the tag.

## Composition drain (31–38), assigned 2026-12-10 (ALN-11)

The port of research `3d1d63fa` takes eight numbers, as the decision above expected. They live in the table `drainFormats` in `internal/executor/composition_drain_formats.go`.

- **Lineage marker.** The composition profile's version string is the marker. `readCompositionProfile` and execution inspection require `alan/composition/v2` exactly on 31–38 and `alan/composition/v1` everywhere else, so changing the number or the profile alone is refused.
- **Shared tables.** `protocolSchemaNumber` maps 31, 33, 35 and 37 to 4 and 32, 34, 36 and 38 to 5. The rest of the decoder reads their tables as it reads 4 and 5. Only scope closure differs.
- **Scope and promotion.** `hasAssetScopeFormat`, `unscopedFormat` and conflict promotion consult the table before the frozen 17–30 arithmetic. Promotion keeps the scope: 31→33, 32→34, 35→37, 36→38. The compile-time assertions of 3–30 are unchanged, and new ones keep 31–38 inside the reserved block.
- **No v2 for 9–16 at first.** Dispatch admission, continuation and request-authority stores had no drain line in ALN-11. See the next section.
- **Research half.** Research's registry records these numbers as runtime-only in the same change set.

## Drain for dispatch admission and continuation (39–46), assigned 2026-12-11 (ALN-52)

Eight more rows in the same table. Each row now also names `Line`, the unscoped v1 number whose features the store has (9, 10, 11 or 12), so `hasDispatchAdmissionSchema` and `hasContinuationSchema` read a v2 store as they read its v1 line.

- **Shared tables.** `protocolSchemaNumber` maps all eight to 4, as it maps 9–12. The admission journal and continuation facts are those of 9 and 11. Only scope closure differs, exactly as for 31–38.
- **Promotion** keeps scope and line: 39→40, 41→42, 43→44, 45→46.
- **Defaults.** `Create` gives these compositions v2 when no version is named. Naming `alan/composition/v1` still creates 9, 11, 23 or 25.
- **Request authority has no v2 line**, by design rather than omission. A request-authority composition admits no templates (`Create` and the reader both require it), so no invocation can be accepted and there is no descendant for v2 to drain. v1 and v2 would be observably identical. `Create` keeps refusing an explicit v2 for it.
- **Research half.** Research's registry records 39–46 as runtime-only. The research executor has no dispatch-admission or continuation protocol, so the qualification is this repository's tests; research holds the contract (Phase 4C).

## Phase 4E release (120–121 research, 47–56 reserved here), 2026-12-11 (ALN-55)

- **Research 120 and 121.** alan-research assigned 120 (`alan-research/ordinary/log-v1/release-v1`) and its receipt-conflict promotion 121 for the research implementation of the [Phase 4E contract](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase4e/00-contract.md): an operator release of one settled unknown adapter await, a run fence that refuses byte-identical actions, and the tables `dispatch_gates`, `unknown_releases` and `late_results`. They are research only and are never used here.
- **Reserved 47–56.** The runtime port (ALN-56) takes its numbers from this block. Which of the runtime's lines gain a release form (ordinary 3, dispatch admission 9, the asset-scoped band) is the port's decision, so the block is reserved rather than assigned. Each number it takes will be an explicit constant with a row above and a row in the research half, added before code uses it.
- **Assigned 47–50 (ALN-56).** Only the ordinary line 3 gains a release form, with its asset-scoped form 17 and the receipt-conflict promotion of each: 47 (release on the tables of 3), 48 (47 promoted), 49 (asset-scoped 47), 50 (49 promoted). They are rows of `releaseFormats` in `release_formats.go`, looked up like the drain rows and never computed by offset. `Provision.UnknownRelease` creates 47, or 49 when the provision has assets or an asset scope.
- **Not combined with composition or reconciliation.** `Create` refuses `UnknownRelease` together with `Composition` or `Reconciliation` with `ErrVersion`. Research's 120 has the same exclusion. A release form of the dispatch-admission, continuation or reconciliation lines would need its own contract for how a release interacts with drains, reserved roots and receipt reads, so 51–56 stay reserved for that. (On 2026-12-14, 51–54 went to peer settlement on the release line; 55–56 stay reserved.)
- **Not research's numbers.** 47–50 implement the protocol of research 120/121 on this repository's ordinary line, which has no admission log. Research's registry records 47–50 as runtime-only.

## Phase 4I peer settlement (51–54 here, 124–125 research), 2026-12-14 (ALN-83, ALN-84)

- **Research 124 and 125.** alan-research assigned 124 (`alan-research/ordinary/log-v1/release-v1/peer-settlement-v1`) and its receipt-conflict promotion 125: its release line 120 plus the adoption tables. They are research only and are never used here.
- **Assigned 51–54.** Taken from the block reserved for release lines. Only the release line 47 gains an adoption form, with its asset-scoped form 49 and the receipt-conflict promotion of each: 51 (adoption on the tables of 47), 52 (51 promoted), 53 (asset-scoped 51), 54 (53 promoted). They are rows of `releaseFormats` in `release_formats.go`, looked up and never computed. `Provision.PeerSettlement` creates 51, or 53 when the provision has assets or an asset scope; it implies `UnknownRelease`, so the release line's exclusions apply. 55–56 stay reserved.
- **The receiver's fence needs no number.** `Store.FenceInput` writes a refused admission to the reserved subject `alan/input-fence` in the existing admission tables, so every format with input admissions can hold fences. [Port note](../research-ports/peer-settlement.md)
