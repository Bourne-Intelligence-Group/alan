# Upgrading a running agent

A run that has not ended can move to a new version of its program and keep its place, its messages and its open calls. The store checks that the new version fits what the run has already done and refuses the upgrade otherwise. (Since v0.5)

```go
provision.Upgrades = true // when the store is created

// Later, with the store open:
artifact, err := author.Compile(newDefinition)
if err != nil {
	return err
}
state, err := store.UpgradeRun(ctx, runtime.RunID{Subject: "agent", Generation: 1}, artifact.Program())
var refusal *runtime.UpgradeRefusal
if errors.As(err, &refusal) {
	fmt.Println(refusal.Reason, refusal.Detail) // nothing changed
}
```

There is no migration code to write. The store runs the new version again from the run's recorded start, over the messages and results the run has consumed, and takes the state that comes out. Nothing is sent while it does this.

An upgrade takes effect in one transaction. If the process dies, the run is either on the old version or on the new one. Upgrading to the version already in force does nothing, so a caller that does not know whether the upgrade was committed can ask again. It is safe to call while `Run` is active.

## What can change

**The past is fixed.** Given the same messages and results, the new version must have made exactly the same requests in the same order, with the same inputs. Steps in between that only compute may differ.

**What others see is fixed.** The messages the run can still send, the messages and inputs it accepts, and how its outcome is decided must stay the same, and so must every value they depend on.

What remains is the run's own future work: calls it has not made yet, what it computes and keeps from them, and its declared outputs. For example, an agent that has served two of ten jobs can serve the others with new instructions. `Repeat` is a shorthand for writing the steps out, so the new version repeats the old steps for the jobs already served:

```go
// was: jobs(10, "Be brief.")
Steps: []author.Step{jobs(2, "Be brief."), jobs(8, "Cite sources."), author.Success()}
```

Here `jobs(n, instructions)` is an `author.Repeat` of a receive, a model call and its await. `jobs(10, "Cite sources.")` would be refused, because the two calls already made had other instructions. [Executable version](../runtime/upgrade_test.go)

**A call whose result decides a message or the outcome counts as something others see.** Its instructions cannot change. This covers most agents built with [`ToolLoop`](tool-loop.md): the model's answer decides when the loop ends and how, so an open tool loop cannot get another system prompt. Start a new run for that.

## What an upgrade promises

Other agents, and whoever reads the outcome, never see the new version contradict the old one: as far as both versions get, they show the same things in the same order. One of them may stop where the other would have gone on, because one of its own calls stays unanswered or one of its own steps fails. The store cannot rule that out, so test the new version.

This holds under assumptions the store does not check:

- a program treats the name of a request (the handle that `Request` stores) only as something to await, and never sends it or compares it;
- the answers to calls and messages do not depend on which version is running. A new call that changes something in the world, which a later unchanged call then reads, breaks this;
- no version runs into a size limit that the other avoids.

The check is one-sided. It can refuse an upgrade that would have been harmless. A refusal changes nothing.

Open calls stay open and are not sent again, whether they are waiting, in flight or [unknown](dispatch-admissions.md). The new version receives their results. An upgrade is not a way past a call whose outcome is unknown.

## Refusals

`UpgradeRefusal.Reason` is one of these. The error matches `runtime.ErrUpgradeRefused`.

| Reason | Meaning |
| --- | --- |
| `run_missing`, `run_not_current` | There is no such run, or it has ended, was retired or was replaced by a retry. |
| `unsupported_program` | One version supervises other agents, waits on time, or starts agents from templates. |
| `start_invalid` | The new version cannot start from the run's inputs, for example because it declares another one. |
| `history_differs` | The new version would have done something else in the past. The detail names the step. |
| `declaration_changed` | An effect the run has already requested has another capability, input or output. |
| `result_abandoned` | A call is open that the old version may wait for, and the new version has dropped its handle. |
| `protocol_changed` | Others could see something else. The detail names the first steps that differ. |
| `state_differs` | A message or the outcome would depend on another value. |
| `ports_changed` | The new version accepts other messages or inputs. |
| `effect_not_granted` | The new version can request an effect that the store's permissions do not cover. Permissions are fixed when the store is created. |
| `limit` | The new version's state exceeds a store limit. |

Any other error is a failure of the call. `ErrVersion` means that the store was not created with `Provision.Upgrades`.

## New adapters

The new version can request an effect the old one never reached. If the process has no adapter for it, a run with `RunOptions.RequireAdapters`, as `host` uses, stops before its next external call and names it, also when the upgrade commits while the run is active. [Missing adapters](host.md#missing-adapters)

## Which stores

`Provision.Upgrades` creates format 166, or 168 with assets or `AssetScopes`. It is off by default, and other stores do not change.

- It is a form of the ordinary store. With `Composition` (which sub-agents need), `Reconciliation`, `TemplateAdmission`, `UnknownRelease`, `PeerSettlement`, `Protocol`, `WithoutAdmissionLog`, `WithoutListSegments` or a program with a [deadline or sleep](deadlines.md), `Create` returns `ErrVersion`.
- An existing store cannot be converted.
- alan v0.4 and earlier reject these formats with `ErrVersion`.

## Records, replay and retries

A run keeps its identity, and its program becomes part of its history. Each upgrade is a retained record with its own place in the [admission log](admission-log.md): between which two steps it happened, both versions, the messages and results that were pending, and the state it produced. `Replay` and `Open` run every derivation and every check again and report a record that does not follow as `ErrCorrupt`. All versions stay in the store, because replay needs them.

`ExecutionRun.Upgrades` lists a run's upgrades, and `ExecutionRun.ProgramID` is the version in force ([inspection](inspection.md)).

A supervisor's `Retry` starts the next generation from the beginning, as always, with the version in force.

An upgrade reads the whole history of its run, so it takes about as long as replaying that run, and `Replay` repeats that for each upgrade. Each record also holds the run's whole state once.

The rules and their proofs are in alan-research's [production design](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5a/04-production-design.md) and [proofs](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5a/06-proofs.md).
