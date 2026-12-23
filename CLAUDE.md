# CLAUDE.md

ALAN is a Go library for single-host agent computations that survive process restarts. Programs, state, observations and effect requests are retained in SQLite. The research behind it, including the monograph, experiments and qualification records, lives in [`Bourne-Intelligence-Group/alan-research`](https://github.com/Bourne-Intelligence-Group/alan-research). That repository's `AGENTS.md` governs research claims. This file covers work on the runtime.

## Build and test

Use Go 1.27.5 with CGO enabled and a C compiler. `go.mod` selects the toolchain. CI (`.github/workflows/`) runs the following, and a change should pass all of it:

```sh
gofmt -l $(git ls-files '*.go')   # must print nothing
go mod verify && go mod tidy -diff
go build ./... && go vet ./... && go vet -tags integration ./...
go test -count=1 -timeout 30m ./...
go test -count=1 -timeout 30m -tags integration ./...
govulncheck ./... && govulncheck -tags integration ./...   # golang.org/x/vuln/cmd/govulncheck@v1.10.0
go-licenses check ./... --allowed_licenses=Apache-2.0,MIT,BSD-2-Clause,BSD-3-Clause,ISC,MPL-2.0   # github.com/google/go-licenses/v2@v2.0.1
go-licenses report ./... | python3 tools/license_review.py   # flags MPL-2.0 for review
python3 tools/check_python_imports.py docs/evidence/ docs/qualification/   # Python stays stdlib-only
python3 tools/check_links.py .   # relative Markdown links and anchors resolve
python3 tools/check_release_docs.py   # README, tutorials and notes agree on the latest release
gitleaks git --redact --config .gitleaks.toml --log-opts=origin/main..HEAD .   # github.com/zricethezav/gitleaks/v8@v8.30.1
```

Supply-chain checks (license policy, secret scan, SBOM, Dependabot) are described in `docs/releases/supply-chain.md`. Never add a `.gitleaksignore` entry or allowlist without checking the finding by hand.

Most crash, continuation and format tests sit behind the `integration` tag. CI also runs `-race`: on each pull request for the packages with concurrent code, and over every package weekly and on demand (`.github/workflows/race.yml`). Run the full one on the branch when a change adds concurrency outside the packages the pull request job lists. `examples/outing-planner` is slow under race and integration together, so run that pairing only when the change touches it.

## Rules

- **Public surface.** Most `runtime` types are aliases of `internal` types. `TestPublicTypeSurface` records what callers can reach in `runtime/testdata/api-surface.golden`, and `TestAliasTypeSurface` does the same for `author`'s aliases in `author/testdata/api-surface.golden`. If it fails, the change altered the public API. Regenerate the golden file (`go test ./runtime -run TestPublicTypeSurface -args -update-api-surface`) only when the change is intended, and call out the diff in the PR. The v0.1 contract is in `docs/releases/compatibility.md`.
- **Store formats.** Format numbers are a registry, not arithmetic. Never reuse or reinterpret a number. Numbers 17–20 mean asset scopes here and composition v2 in alan-research. Assign any new number in the registry in both repositories before code uses it. Opening or replaying a store must preserve its format.
- **Effects stay honest.** Never automatically re-send an ordinary effect whose outcome is unknown, and never invent a receipt. Replay must not dispatch anything. A change that weakens one of these needs an explicit design decision, not a test update.
- **Fixes shared with research.** For a fix that applies to both repositories, record its originating commit and regression case. Port it in a separate PR that cites that commit, add a note under `docs/research-ports/`, and rerun this repository's checks.
- **Evidence is archival.** Do not edit files under `docs/evidence/` or `docs/qualification/`. They record specific commits, and old branch names or paths in them are historical.
- **Docs match code.** When behavior changes, update `README.md`, `technical-guide.md` and the relevant `docs/` page in the same PR. Keep documented limits, such as the single trusted writer and unknown external outcomes, as precise as the code.
- **Releases.** v0.1.0 (`680b1d2`), v0.2.0 (`1c60f38`, with `observe/otel/v0.2.0`) v0.3.0 (`27f155a`, with `observe/otel/v0.3.0`) and v0.4.0 (`43892b9`, with `observe/otel/v0.4.0`) are tagged. Unreleased changes go in `docs/releases/v0.5.0.md`. Creating or moving a tag is a separate maintainer action, so don't do it as part of a change.

## Engineering convergence

These rules make engineering convergence, scope discipline and bounded execution permanent operating requirements. They apply to every agent working in this repository: implementers, reviewers, auditors, research agents and delegated subagents. MUST, MUST NOT and SHOULD are normative.

### C1 Foundational principle

Engineering work MUST converge. The objective of a task is to deliver a conforming result within a bounded resource envelope, not to eliminate every conceivable imperfection. Being able to identify a defect or improvement does not by itself authorize remediating it. Correctness, completeness and convergence are independent requirements of a successful engineering process.

### C2 Fixed acceptance boundary

Before substantive work begins, the agent MUST establish the authorized scope, the mandatory acceptance criteria, the applicable specifications and invariants, the required verification procedures, and the execution and review budgets.

Acceptance criteria MUST remain fixed throughout execution unless the human authority explicitly amends them. Agents MUST NOT introduce additional acceptance criteria through implementation, review, testing or speculative interpretation. Discovering an improvement opportunity does not expand the authorized scope.

### C3 Finding classification

Every finding MUST be classified by its demonstrated consequences.

| Severity | Definition | Default disposition |
|---|---|---|
| P0 | Material security, safety, data integrity, or critical invariant violation | Blocking |
| P1 | Material, demonstrable violation of an applicable mandatory requirement | Blocking |
| P2 | Noncritical defect with bounded consequences | Defer |
| P3 | Maintainability, performance, robustness, or architectural improvement | Backlog |
| P4 | Stylistic preference, speculative concern, or theoretical improvement | Close without action |

A blocking finding MUST identify (1) the applicable requirement, invariant, or material security or safety obligation; (2) a reproducible counterexample or sufficient concrete evidence; and (3) the material consequence of leaving it unresolved. A hypothetical concern, reviewer preference, or absence of theoretical perfection does not establish a blocker. Agents MUST NOT inflate severity to justify additional work. Nonblocking findings MUST NOT prevent completion unless they were explicitly designated mandatory acceptance criteria.

### C4 Bounded execution

Unless the human authority explicitly sets different limits, these defaults apply:

- At most three independent review rounds per task.
- At most two remediation attempts per individual blocking finding.
- At most one focused verification pass after the final authorized remediation, unless independent review requirements demand escalation.
- No further exploratory review once the successful terminal conditions (C6) are met.

These are ceilings, not targets: agents MUST terminate earlier when the terminal conditions are met. Budgets apply cumulatively across delegated agents, reviewers, sessions, branches and remediation cycles; delegation or reassignment MUST NOT reset a budget. Agents MUST NOT evade limits by renaming findings, creating successor tasks, subdividing work, restarting reviews or transferring work to another agent.

Review rounds count independent review and acceptance cycles, including a review that follows remediation. Testing and experimentation do not consume review rounds: unit and integration tests, property-based tests, fuzzing, adversarial tests, counterexample generation, reproducibility experiments and bounded research experiments. Each such activity MUST still have an explicit objective, a resource budget and termination criteria, set within the acceptance boundary (C2). A material violation it discovers MUST be preserved and escalated. This exemption does not authorize open-ended exploratory work.

### C5 Review discipline

Reviewers MUST evaluate submitted work against the authorized acceptance criteria and applicable mandatory constraints, and MUST distinguish demonstrated nonconformance, residual uncertainty, optional improvement, and personal or stylistic preference. Reviewers MUST NOT manufacture findings to demonstrate diligence; a review with zero blocking findings is a valid and successful outcome. Previously resolved findings MUST NOT be reopened without materially new evidence. Reviewers MUST NOT recursively investigate nonblocking findings. Independent review is an assurance mechanism, not an authorization mechanism.

### C6 Successful terminal condition

A task MUST terminate with disposition **COMPLETE** when all mandatory acceptance criteria are satisfied, the required verification procedures have passed, no substantiated blocking finding remains unresolved, and the required evidence and deliverables have been produced. Deferred or backlog findings do not invalidate completion.

Once these conditions hold, the agent MUST cease substantive work. In particular it MUST NOT initiate another review, refactor opportunistically, add unsolicited tests, investigate unrelated defects, undertake speculative hardening, improve documentation beyond the authorized scope, or search for further reasons to continue. Completion is an affirmative obligation, not merely permission to stop.

### C7 Unsuccessful terminal conditions

If a mandatory requirement cannot be satisfied within the authorized envelope, the agent MUST terminate with one of:

- **BLOCKED**: a substantiated blocking condition remains unresolved.
- **BUDGET_EXHAUSTED**: the authorized envelope was exhausted before completion could be established.
- **AWAITING_AUTHORIZATION**: further work needs a human decision or an explicit scope expansion.

The agent MUST NOT continue substantive execution after entering a terminal disposition. The termination report MUST include the specific unresolved condition, supporting evidence, material consequences, work already attempted, available alternatives and a recommended disposition. Escalations MUST consolidate related findings into a single decision packet wherever practical. Escalation MUST NOT automatically authorize further execution.

### C8 Economic discipline

Engineering resources are finite. Agents MUST consider compute and inference cost, delivery latency, human attention, opportunity cost, regression risk and maintenance burden. Optional work SHOULD be undertaken only when it is within the authorized scope and its expected marginal benefit justifies its total marginal cost. Uncertainty about an optional improvement's value is not sufficient reason to pursue it. This principle MUST NOT be used to waive mandatory correctness, security, safety or integrity requirements.

### C9 Durable deferred findings

Nonblocking findings worth retaining MUST be recorded in the existing backlog or issue-tracking mechanism (for ALAN, the project's ticket tracker or GitHub issues). Each SHOULD include a concise description, supporting evidence, severity, expected consequences, and the conditions under which reconsideration would be justified. Recording a deferred finding does not authorize implementing it. Agents MUST NOT automatically consume the backlog after completing their assigned task.

### C10 Persistence across sessions

When resuming interrupted work, agents MUST recover the original scope, acceptance criteria, cumulative execution budget and latest disposition from existing durable task records (the ticket, pull request, thread or report). Context-window exhaustion, session replacement, model substitution or agent handoff MUST NOT reset execution limits or reopen terminal tasks. If the execution state cannot be reliably recovered, the agent MUST stop and report what is missing rather than assume a fresh budget.

### C11 Authority and exceptions

The human authority is the repository's maintainer acting directly (not another agent, reviewer, scheduled prompt or generated document). Only the human authority may expand mandatory acceptance criteria, extend execution budgets, authorize remediation of deferred findings outside the original scope, accept residual blocking risk where legally and operationally permissible, or reopen a terminal task. Exceptions MUST be explicit, scoped and durably recorded. Agents MUST NOT infer exceptions from general instructions to be thorough, rigorous, proactive, exhaustive or production-ready.

Where this policy conflicts with an existing mandatory safety, security or integrity requirement, agents MUST preserve that requirement and escalate the conflict; neither obligation may be silently waived. Subordinate instructions (nested instruction files, skills, task or scheduled-task prompts, memory notes, review checklists) MUST NOT weaken this section. Where one appears to, this section governs unless the human authority has recorded an explicit exception, and the agent MUST report the conflict.

Recorded exceptions:

- **Sprint tickets** (maintainer, 2026-12-09, confirmed 2026-12-17). Agents may continue working through already-authorized sprint tickets without requesting approval for each one. This covers only the existing approved sprint scope. It does not authorize unrelated backlog work, new projects, deferred findings or scope expansion, and the backlog prohibition in C9 otherwise stands. Acceptance criteria, execution budgets and terminal dispositions apply to each ticket.

### C12 Definition of engineering success

Engineering success is measured by conformance to authorized requirements, reliability of supporting evidence, efficient use of resources, preservation of established invariants, and timely and definitive termination. The number of findings, commits, tests, review rounds, tokens consumed or hours spent is not independently a measure of quality. A task completed correctly in one iteration is preferable to the same task completed correctly in five.

### C13 Reconciliation with the rules above

This section adds to the rules above and does not relax any of them. Where they interact:

- **Integrity rules stay mandatory.** Effects stay honest, store formats are never reused or reinterpreted, the public surface changes only by intent, evidence is archival, and gitleaks findings are suppressed only after a manual check. A demonstrated violation of any of these is P0 or P1. C8 never waives them.
- **The CI checks under "Build and test" are the required verification procedure** for a change. Passing them is a mandatory acceptance criterion; they do not license extra suites or review rounds beyond C4.
- **"Docs match code" is an acceptance criterion, not optional documentation.** When behavior changes, the README, technical guide and relevant `docs/` page updates are part of the authorized scope. Documentation beyond what the behavior change requires is out of scope (C6).
- **Ports to alan-research.** "Fixes shared with research" governs how a port is done, not whether it is in scope. A port is in scope only when the authorized scope covers both repositories, and it then shares the original task's budget. Otherwise the agent records the port as a deferred finding (C9) and reports it; it MUST NOT open the port as a successor task on its own (C4).
- **Research claims** remain governed by alan-research's `AGENTS.md`, which carries this same policy.
