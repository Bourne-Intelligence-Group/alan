# Public readiness assessment (2026-12-17)

Status: planning record. Nothing in it is authorized work. Each finding below
needs the maintainer's approval before anyone acts on it, as its own ticket
with its own acceptance boundary.

This assessment asks what must be true before ALAN is introduced publicly, and
what should follow before wider adoption. It reuses existing evidence where it
exists (release manifests, the scheduled audits, CI) and adds one bounded
clean-environment run. It did not change code, the API, dependencies or the
platform matrix, and it did not repeat a completed audit.

- Assessed commit: `main` at `145d383` (v0.3.0 is `27f155a`). Open pull
  requests at the time: #99 (sub-agent tutorial chapter, CI running) and #94
  (Dependabot go-sqlite3 bump).
- Existing evidence reused: the v0.3.0 candidate, tutorial and published
  consumer checks on `27f155a`; the audit reports in `alan-audits` (doc-drift
  2026-12-16, public-api 2026-12-13, failure-recovery 2026-12-12,
  test-effectiveness 2026-12-17).
- Priority scale: P0/P1 genuine correctness, security or critical release
  blocker; P2 material usability or adoption deficiency; P3 can follow public
  introduction; P4 optional or speculative.

**Summary.** No P0 or P1 finding. ALAN v0.3.0 can be introduced publicly once
four small items are done (about half a day of documentation and one
maintainer action on GitHub): the GitHub release pages, a stale security
policy, and an explicit exactly-once boundary next to the refund demo. The
existing first-agent tutorial already demonstrates the intended refund story
end to end and reproduced from a clean module in this run. Sub-agents are not
released; they need v0.4.0, whose checklist is in section 3. Nothing in the
deferred list blocks the current proposition.

## 1. Current release status

| Capability | Released in | Evidence |
| --- | --- | --- |
| Retained programs, SQLite stores, `Replay`, `InspectExecution`, unknown outcomes never resent | v0.1.0 | [v0.1.0 notes](v0.1.0.md) |
| `host` commands, `author.ToolLoop` (model chooses tools), supervision in `author`, observers, long-lived agent patterns, `Provision.UnknownRelease` (ordinary stores only), refused connection is known | v0.2.0 | [v0.2.0 notes](v0.2.0.md) |
| Tool-call approval by a person (`Tool.Approval`, `approve`/`deny`), `effects.Func`, `alantest` (`CheckRestarts`, scripted `Model`), MCP tools (stdio and Streamable HTTP), list arguments, structured results, OpenAI and compatible endpoints, admission log by default, list segments, peer settlement, model-proposed agents, first-agent tutorial | v0.3.0 | [v0.3.0 notes](v0.3.0.md); tag on `27f155a` |
| Tools that hand a task to a sub-agent (`Tool.Agent`, `ToolLoopAgent`), `Application.Root`, `host` status naming sub-agent runs, `CheckRestarts` matching created runs | **unreleased** (main) | [v0.4.0 notes](v0.4.0.md); commits `c3f2f75`, `4305949`, `a91523d` |
| Tutorial chapter "Hand a task to a sub-agent" | **unreleased** (PR #99) | marks itself unreleased and points at `@main` |

Version clarity on the public surfaces:

- README and the first-agent tutorial pin `@v0.3.0` and say that `main` may be
  ahead ([README](../../README.md), [tutorial](../first-agent.md)). Good.
- The sub-agent chapter in PR #99 tells readers to install `@main` until
  v0.4.0 is tagged. That is accurate but is a development-branch reference;
  it goes away with the v0.4.0 tag (PRA-05).
- The GitHub Releases page lists only v0.1.0, and GitHub marks it Latest; the
  v0.2.0 and v0.3.0 tags have no release page (PRA-01).
- `SECURITY.md` still says v0.1.0 is an untagged release candidate (PRA-02).
- The API compatibility page is still titled and worded for v0.1.x (PRA-06,
  existing audit finding DOC-20261216-3).

## 2. Public introduction blockers

None is a correctness or security defect. They are classified P2 because each
makes a public statement wrong or leaves the one claim most likely to be
misread at the moment of introduction without its boundary. Together they are
about half a day.

| ID | Finding | Evidence | Next action | Effort |
| --- | --- | --- | --- | --- |
| PRA-01 | GitHub shows v0.1.0 as the latest release; v0.2.0 and v0.3.0 have tags but no release page. | `gh api repos/.../releases` returns only `v0.1.0`; `releases/latest` is `v0.1.0`; tags `v0.2.0`, `v0.3.0` exist. | Maintainer publishes release pages for v0.2.0 and v0.3.0 from the existing notes and marks v0.3.0 Latest. Cloud sessions get 403 on release edits, so this runs on the maintainer's machine. | 15–30 min |
| PRA-02 | `SECURITY.md` is stale: "v0.1.0 is an untagged release candidate", and it says out-of-band observation edits are "tracked publicly in issue 75", which is closed and fixed by the v0.3.0 admission log for new stores. | [SECURITY.md](../../SECURITY.md); issue #75 state `closed`. | Restate which versions receive fixes (a maintainer decision, see section 10) and replace the issue-75 sentence with the admission-log limit as the README states it. | 15 min |
| PRA-03 | The exactly-once boundary is not stated where the demo invites the inference. No document claims exactly-once, but the README and tutorial no longer say plainly that ALAN does not provide it, and neither says how to get provider-side deduplication. | Only [v0.1.0 notes](v0.1.0.md) say "ALAN gives no universal exactly-once guarantee for external effects". `effects.Request.Key` is stable per request, but [Writing a tool](../tool-loop.md#writing-a-tool) does not say to pass it as the provider's idempotency key; the tutorial's refund appends to a file with no key. | Add one sentence to README "Guarantees and limits" and one paragraph to the tutorial's tool section: ALAN dispatches an approved call at most once by itself and never resends an unknown one; that the provider applied it exactly once needs the provider to deduplicate on `Request.Key` or a reconciliation step. See the matrix in section 5. | 1 h |
| PRA-04 | Introduce on v0.3.0, not on sub-agents. If the announcement shows sub-agents, v0.4.0 must be tagged first (section 3). | Section 1. | Decide the headline (section 10). | none |

## 3. v0.4.0 release readiness

Sub-agent composition is complete enough to tag once the checklist below
holds. It adds no store format and no new step kind; it reuses invocation
steps and composition formats that already have process-kill tests
(`internal/durabletest`, `examples/outing-planner`).

Coverage found (all in `author/toolloop_agent_test.go`, `examples/sub-agent`,
`host/subagent_test.go`, each run through `alantest.CheckRestarts`, which also
requires `Replay` to accept both stores and no call to run twice):

| Concern | Test | Adequate for the tag |
| --- | --- | --- |
| Delegation and result | `TestToolLoopDelegatesToSubAgent` | yes |
| Child lifecycle: failed, rejected, open on unknown | `TestToolLoopSubAgentFailureIsAResult`, `...RefusedIsAResult`, `...UnknownKeepsLeadWaiting` | yes |
| Resource-root enforcement | `TestToolLoopSubAgentSharesTheRootBudget` (MaxEffects across lead and child), `TestApplicationRootCoversNestedSubAgents`, `TestDerivedRoot` | yes |
| Restart after every committed step | `TestRestartAfterEveryStep` (example) and every test above | yes |
| Replay | via `CheckRestarts` | yes |
| Kill during an in-flight child call | none sub-agent-specific; covered at the composition level | acceptable (PRA-08, P3) |

Checklist (mandatory for the v0.4.0 tag):

1. PR #99 merged with CI green.
2. [v0.4.0 notes](v0.4.0.md) gain the Compatibility and Known limits sections
   the earlier notes have. Known limits must say that operator release of an
   unknown call (`Provision.UnknownRelease`) exists only for ordinary stores,
   so in a sub-agent (composition) store a child stuck on an unknown call keeps
   its lead waiting with no release path (PRA-07). The v0.2.0 notes state the
   composition restriction; the sub-agent section of the tool-loop guide does
   not connect it.
3. The API-surface diff for the new `author` names is called out (the notes
   already list them).
4. Candidate qualification on the merge commit: `tools/qualify_consumer.py`
   and `tools/qualify_tutorial.py`, manifests kept as for v0.3.0.
5. Install references move from `@main` to `@v0.4.0` (tutorial chapter 8,
   README "latest release") in the docs-released change after the tag
   (PRA-05).
6. Maintainer tags `v0.4.0` and `observe/otel/v0.4.0`; published consumer
   check; GitHub release page (PRA-01).

## 4. Demonstration readiness

The intended nine-step refund story is already the first-agent tutorial
([docs/first-agent.md](../first-agent.md), [example](../../examples/first-agent/main.go)).
No new demonstration is needed.

| Step | Shown by | Verdict |
| --- | --- | --- |
| 1 Customer asks for a refund | `init ... "My order A-17 arrived broken..."` | yes |
| 2 Agent retrieves the order | `turn 0 proposal lookup A-17` / result | yes |
| 3 Agent proposes a refund | `turn 1 proposal refund A-17` | yes |
| 4 Proposal retained, waits for a person | `open waiting for approval of refund` | yes |
| 5 Process terminated | each command is a new process; Ctrl-C paragraph | yes, but implicit |
| 6 New process resumes | second `run` | yes |
| 7 Person approves the exact pending action | `approve` names turn and tool; mismatch is used up without a call | yes |
| 8 Refund executes once | `agent.sqlite.refunds` holds one line (stated, not printed) | yes, but not visible in output |
| 9 Replay without calling tools | `replay: ... no calls made` | yes |

Reproducibility: reproduced from a clean module against the published v0.3.0
in this run (section 6), output identical to the tutorial; a further `run`
after success makes no call and the ledger still has one line.

Optional improvements (P3, PRA-09): print the ledger (`cat
agent.sqlite.refunds`) in the run block so step 8 is visible, and show one
explicit `kill -9` during the first `run`. A 60–90 second terminal recording of
the run block would help an announcement more than a new example would; it
needs no code.

## 5. Guarantees and non-guarantees

| Topic | Where it is stated | State | Proposed correction |
| --- | --- | --- | --- |
| Durable committed execution state | README "Guarantees and limits" first bullet; technical guide §2 | clear, precise (single trusted writer, fault model, lock-loss detection is not exclusion) | none |
| Success, known and unknown outcomes | [Writing a tool](../tool-loop.md#writing-a-tool) table; tutorial step 2; `effects.ToolFunc` doc | clear | none |
| No automatic redispatch of unresolved effects | README opening paragraph and guarantees; tutorial intro; tool-loop Limits | clear | none |
| Exactly-once external execution | only v0.1.0 notes disclaim it | **gap** (PRA-03) | state "at most once dispatched by ALAN; exactly-once at the provider needs provider idempotency on `Request.Key` or reconciliation" in README and tutorial |
| Human authorization of consequential actions | [Approving a call](../tool-loop.md#approving-a-call); tutorial | clear; approval binds turn and tool of one retained proposal | none |
| Validated tool requests vs correctness of model decisions | README ("only the retained program decides what is requested"); tool-loop "The model is untrusted"; tutorial `deny` note | mostly clear; nowhere says in one line that a schema-valid proposal can still be a wrong decision, which is what approval is for | one sentence in the tutorial's approval paragraph (part of PRA-03) |
| Replay vs re-execution | README quickstart and guarantees; inspection docs | clear ("no calls made") | none |
| Bounded delegation vs unrestricted autonomy | README composition bullet; tool-loop sub-agents (root limits, depth); dynamic templates | clear for v0.4.0 content; v0.3.0 users see only model-proposed agents | none |
| Durable internal state vs external system state | README attempt-reservation bullet; INTRODUCTION §3 "What durability cannot tell you" | clear | none |

## 6. Clean-clone developer experience

Bounded verification, run 2026-12-17 16:16–16:19 UTC with fresh `GOPATH`,
module cache and build cache, `GOWORK=off`:

- Linux 6.18 x86_64, gcc 13.3.0, Python 3.13.18. The system Go was 1.24.7;
  with the default `GOTOOLCHAIN=auto`, `go get` upgraded the module to `go
  1.27.5` and downloaded that toolchain.
- A. Published v0.3.0 in a new module: `go mod init`, `go get
  github.com/Bourne-Intelligence-Group/alan@v0.3.0` (9 s), copy the example's
  `main.go` and `main_test.go` (what the tutorial assembles), build before
  tidy fails with `missing go.sum entry` for go-sqlite3 as the tutorial says,
  `go mod tidy`, build, the seven run-block commands. Output equal to the
  tutorial's; ledger one line; a further `run` reports `steps=0
  dispatched=0`; `go test ./...` ok (5.1 s); `go mod verify`: all modules
  verified.
- B. Fresh `git clone` of `main` (`145d383`): `go build ./...` (11 s cold) and
  `go test -count=1` of `examples/first-agent`, `examples/sub-agent`,
  `examples/research-agent`, `alantest`, `host`: all ok (20 s).
- C. `CGO_ENABLED=0 go build ./examples/quickstart` fails with
  `undefined: sqlite3.ErrConstraint` and two similar lines, with no hint that
  CGO is required.
- Not run here: macOS (Go disables CGO when no C compiler is found, which
  gives the error in C), live providers, the integration and race suites
  (CI runs them on every pull request).

Onboarding checklist (reproducible):

1. Go 1.27.5 or later, or an older Go with `GOTOOLCHAIN=auto` (the default).
2. A C compiler and `CGO_ENABLED=1` (Linux: gcc; macOS: Xcode command line
   tools).
3. A local Unix filesystem (not a network filesystem).
4. Follow [docs/first-agent.md](../first-agent.md) steps 1–7 with `--offline`;
   expect the tutorial-output block verbatim.
5. Optional: `ANTHROPIC_API_KEY` or `OPENAI_API_KEY` and `--model`, or a local
   OpenAI-compatible endpoint with `--endpoint`.

DX findings:

| ID | Finding | Priority | Blocks | Next action | Effort |
| --- | --- | --- | --- | --- | --- |
| PRA-10 | No prerequisites or troubleshooting section: the CGO failure is cryptic (C above), the platform matrix is implicit (CI is Linux only; macOS is checked by hand at release; Windows is unsupported but not said), and `GOTOOLCHAIN=local` users get a version error. | P2 | wider adoption | One short "Requirements and troubleshooting" section linked from README and tutorial. States the existing matrix; does not change it. | 1 h |
| PRA-06 | Compatibility contract stated only for v0.1.x (existing DOC-20261216-3). | P2 | wider adoption | Restate for the current minor line or make it version-generic (maintainer decision on the v0.x policy). | 30 min |
| PRA-11 | Core authoring DSL lacks doc comments (`Definition`, `Await`, `Set`, `Send`, ...), so `go doc` is thin exactly where a new user starts (existing API-20261129-4, re-checked with `go doc ./author Await` at `145d383`). | P2 | wider adoption | Doc comments only, no API change. | 2–3 h |
| PRA-12 | Authoring errors have no matchable identity (existing API-20261129-5). | P3 | none | Keep in backlog. | — |
| PRA-13 | Smaller drift already recorded: asset-scopes format range (DOC-20261216-2), INTRODUCTION quickstart pointer (DOC-20261216-4). | P3 | none | Keep in backlog. | — |

## 7. Architectural explanation and positioning

The README's first paragraph states the proposition accurately: the program,
its next instruction, data, proposals and tool requests are retained; the
model proposes but the program decides; a lost outcome is reported, not
resent; state can be inspected, resumed or replayed. The INTRODUCTION
explains the "process, not a sequence of model calls" idea well (physical
recovery vs logical retry, what durability cannot tell you), but it is long,
research-voiced and cites research phases, so a newcomer rarely reaches it.

Gaps (PRA-14, P2, wider adoption; fold into the existing README ticket
ALN-50 rather than a new rewrite):

- No short "what ALAN is not" list near the top (not a workflow engine, not
  distributed, not a model framework, not exactly-once, single trusted writer).
- "Guarantees and limits" carries store-format numbers and protocol detail
  that belong in the compatibility page; the newcomer-relevant guarantees are
  buried in it.
- About a dozen top-level sections compete; the first-agent tutorial is the right
  entry, the rest could be one table.

Proposed information architecture for the README (input to ALN-50, not a
rewrite in this task):

1. What ALAN is (two sentences) and is not (five bullets).
2. The refund demo: the run block and its output.
3. How it works in one diagram-sized paragraph: program and state in SQLite;
   model observations validated; effects requested, authorized, dispatched,
   settled; approvals as inputs; replay checks history without calls;
   composition under a resource root.
4. Guarantees and non-guarantees: the table in section 5, newcomer wording.
5. Install, requirements, troubleshooting (PRA-10).
6. Where to go next: tutorial, tool loop, testing, host, examples table.
7. Compatibility, formats, research link.

## 8. Independent adoption plan

Adoption readiness: the tutorial, `alantest`, `effects.Func`, `host` and the
research-agent and sub-agent examples are enough to build a small real
application. Extension points (tools via `effects.Func` or `effects.Adapter`,
model adapters, `host.App` hooks, observers) are documented but scattered.
`CONTRIBUTING.md` sends contributors to `CLAUDE.md` for the CI commands; that
file is mostly agent policy. There are no issue templates and Discussions are
off (PRA-15, P2 for the exercise only).

Proposed exercise (not started; no outreach in this task):

- Two or three Go developers who have not seen ALAN; at least one on macOS.
- Session 1 (60 min): follow the tutorial from a clean machine, offline.
- Session 2 (2–4 h, own time): build an agent with one real tool of their
  choice that has a consequential action behind approval; kill it once
  mid-run; resume; replay.
- Collected: time to first successful run; every point where they needed help
  or undocumented steps (with OS, Go version, error text); their answer to
  "the process died during the refund call; what happened to the refund and
  what does ALAN do next?"; which APIs they looked for and could not find;
  whether they would use it, and for what.
- Success evidence: at least two of three finish the tutorial in under 60
  minutes with no undocumented intervention; at least one builds their own
  agent with a real tool; every participant answers the unknown-outcome
  question correctly (no exactly-once belief).
- Channel: a GitHub issue template "Onboarding report" (or Discussions),
  PRA-15.

## 9. Deferred opportunities

All DEFER. None blocks the single-host proposition, the public introduction or
the adoption exercise; the README already says distributed ownership and
PostgreSQL are unimplemented.

| Item | Disposition | Reason |
| --- | --- | --- |
| Multi-host distributed execution | DEFER | Out of the stated single-host scope; research (phase 4I) studies cross-host settlement separately. |
| PostgreSQL backend | DEFER | No evidence that SQLite blocks the target users; would change the fault model. |
| Managed control plane | DEFER | Contrary to the library proposition. |
| Unrestricted dynamic spawning | DEFER | Bounded spawning under a root is the design; unrestricted spawning would remove a guarantee. |
| Expanded formal verification of composition | DEFER | Research track; not an adoption prerequisite. |
| Additional provider integrations | DEFER | Claude, OpenAI and OpenAI-compatible endpoints (including local Ollama) and MCP tools already exist. |
| Graphical agent builder | DEFER | No evidence of need. |

## 10. Roadmap and acceptance criteria

The findings join the existing plan: the "Usable by outside developers"
epic (G6) in the project tracker, ALN-50 (README) and the v0.4.0 notes. Each
proposed ticket below is proposed only.

| ID | Priority | Blocks | Depends on | Acceptance criterion |
| --- | --- | --- | --- | --- |
| PRA-01 | P2 | public introduction | — | GitHub Releases shows v0.3.0 as Latest; v0.2.0 and v0.3.0 pages exist. |
| PRA-02 | P2 | public introduction | support-policy decision | `SECURITY.md` names the supported versions correctly and no longer cites issue 75 as open. |
| PRA-03 | P2 | public introduction | — | README and tutorial state the at-most-once/exactly-once boundary and point to `Request.Key` as the provider idempotency key; `check_links.py` passes. |
| PRA-04 | — | public introduction | — | Maintainer chooses the headline release. |
| PRA-05 | P3 | v0.4.0 | v0.4.0 tag | No install instruction references `@main`. |
| PRA-07 | P2 | v0.4.0 | PR #99 | v0.4.0 notes have Compatibility and Known limits, including the composition release limit. |
| PRA-08 | P3 | none | — | Backlog: process-kill test during an in-flight child call. |
| PRA-09 | P3 | none | — | Optional: ledger shown in the run block; terminal recording. |
| PRA-06 | P2 | wider adoption | v0.x policy decision | Compatibility page states the contract for the current minor line. |
| PRA-10 | P2 | wider adoption | — | Requirements and troubleshooting section covering CGO, compiler, toolchain, platforms. |
| PRA-11 | P2 | wider adoption | — | Every exported `author` DSL identifier has a doc comment. |
| PRA-14 | P2 | wider adoption | PRA-03, PRA-10 | ALN-50 delivers the README structure in section 7. |
| PRA-15 | P2 | adoption exercise | — | Feedback channel exists; CONTRIBUTING lists the human-relevant checks directly. |
| PRA-12, PRA-13 | P3 | none | — | Already recorded by the audits; no new action. |

**MUST COMPLETE BEFORE PUBLIC INTRODUCTION**

- PRA-01 GitHub release pages for v0.2.0 and v0.3.0 (maintainer action).
- PRA-02 Correct `SECURITY.md`.
- PRA-03 State the exactly-once boundary in README and tutorial.
- PRA-04 Choose the headline: v0.3.0 now, or tag v0.4.0 first (section 3
  checklist) if sub-agents are in the announcement.

**SHOULD COMPLETE BEFORE WIDER ADOPTION**

- v0.4.0 per the section 3 checklist (PRA-05, PRA-07).
- PRA-10 Requirements and troubleshooting.
- PRA-06 Compatibility contract for the current minor line.
- PRA-11 Doc comments on the authoring DSL.
- PRA-14 README structure through ALN-50.
- PRA-15 Feedback channel and contributor checks; then run the section 8
  exercise.

**DEFERRED WITHOUT CURRENT COMMITMENT**

- PRA-08, PRA-09, PRA-12, PRA-13.
- Every item in section 9.

Decisions for the maintainer: (1) headline release (PRA-04); (2) which
versions receive security fixes (PRA-02); (3) the v0.x compatibility promise
(PRA-06); (4) approval of any ticket above; (5) whether to run the adoption
exercise.

## 11. Revalidation and public-introduction workplan (2026-12-17, 16:30 UTC)

Rechecked against GitHub, `main` at `145d383`, open pull requests and the
project tracker. Nothing has changed since the assessment: no finding is
resolved or superseded, and no ticket duplicates another. The proposed
tickets are ALN-112 (PRA-01 to PRA-03), ALN-113 (v0.4.0), ALN-114 (PRA-10,
PRA-06), ALN-115 (PRA-11) and ALN-116 (PRA-15). PRA-14 is input to ALN-50.

| ID | Disposition | Evidence (16:30 UTC) | Work state |
| --- | --- | --- | --- |
| PRA-01 | OPEN, external GitHub action | `releases` lists only `v0.1.0`; `releases/latest` is `v0.1.0` | Release text and commands prepared; maintainer publishes |
| PRA-02 | OPEN, NEEDS DECISION (support policy) | `SECURITY.md` line 3 calls v0.1.0 untagged; the last line cites issue 75, which is closed | Proposed diff keeps today's policy (fixes on `main` only) |
| PRA-03 | OPEN | v0.1.0 notes are the only place that disclaims exactly-once; `Request.Key` is not mentioned as an idempotency key | Proposed diff to README and tutorial |
| PRA-04 | NEEDS DECISION | v0.4.0 untagged; PR #99 open | Recommendation: introduce v0.3.0 first |
| PRA-05 | OPEN (v0.4.0) | PR #99 points at `@main` | Resolves at the v0.4.0 docs-released step |
| PRA-06 | OPEN, NEEDS DECISION (v0.x promise) | `compatibility.md` is still titled "v0.1 compatibility" | ALN-114 |
| PRA-07 | OPEN (v0.4.0) | `v0.4.0.md` has only Added, Changed and Fixed | ALN-113 |
| PRA-08 | DEFERRED | composition crash tests cover the reused steps | backlog |
| PRA-09 | DEFERRED (optional) | — | backlog |
| PRA-10 | OPEN | no requirements or troubleshooting section; the CGO error is reproduced | ALN-114 |
| PRA-11 | OPEN | `go doc ./author Await` has no comment | ALN-115 |
| PRA-12, PRA-13 | DEFERRED | existing audit findings API-20261129-5, DOC-20261216-2 and DOC-20261216-4 | backlog |
| PRA-14 | OPEN | ALN-50 is in progress; it depends on PRA-03 and PRA-10 | comment on ALN-50 |
| PRA-15 | OPEN | no issue templates; Discussions are off | ALN-116 |

**Public-introduction checklist.**

1. Maintainer publishes the v0.2.0 and v0.3.0 release pages, and v0.3.0 is
   Latest (PRA-01).
2. The PRA-02 and PRA-03 documentation diff is merged after review.
3. Headline decided (PRA-04).

**v0.4.0 checklist.** Unchanged from section 3. One new item: Dependabot
PR #94 (go-sqlite3 1.14.53 to 1.14.55) fails the OpenTelemetry job, because
`observe/otel/go.mod` and `go.sum` still name 1.14.53 (`go mod tidy -diff`).
It does not block v0.4.0. Decide whether the bump goes in before the tag,
which needs the otel module updated too, or waits.

**New blockers.** None for the public introduction or for v0.4.0.
