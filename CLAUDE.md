# CLAUDE.md

ALAN is a Go library for single-host agent computations that survive process restarts. Programs, state, observations and effect requests are retained in SQLite. The research behind it, including the monograph, experiments and qualification records, lives in [`Bourne-Intelligence-Group/alan-research`](https://github.com/Bourne-Intelligence-Group/alan-research). That repository's `AGENTS.md` governs research claims. This file covers work on the runtime.

## Build and test

Use Go 1.27.4 with CGO enabled and a C compiler. `go.mod` selects the toolchain. CI (`.github/workflows/`) runs the following, and a change should pass all of it:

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
gitleaks git --redact --config .gitleaks.toml --log-opts=origin/main..HEAD .   # github.com/zricethezav/gitleaks/v8@v8.30.1
```

Supply-chain checks (license policy, secret scan, SBOM, Dependabot) are described in `docs/releases/supply-chain.md`. Never add a `.gitleaksignore` entry or allowlist without checking the finding by hand.

Most crash, continuation and format tests sit behind the `integration` tag. CI also runs `-race` in shards. `examples/outing-planner` is slow under race and integration together, so run that pairing only when the change touches it.

## Rules

- **Public surface.** Most `runtime` types are aliases of `internal` types. `TestPublicTypeSurface` records what callers can reach in `runtime/testdata/api-surface.golden`. If it fails, the change altered the public API. Regenerate the golden file (`go test ./runtime -run TestPublicTypeSurface -args -update-api-surface`) only when the change is intended, and call out the diff in the PR. The v0.1 contract is in `docs/releases/compatibility.md`.
- **Store formats.** Format numbers are a registry, not arithmetic. Never reuse or reinterpret a number. Numbers 17–20 mean asset scopes here and composition v2 in alan-research. Assign any new number in the registry in both repositories before code uses it. Opening or replaying a store must preserve its format.
- **Effects stay honest.** Never automatically re-send an ordinary effect whose outcome is unknown, and never invent a receipt. Replay must not dispatch anything. A change that weakens one of these needs an explicit design decision, not a test update.
- **Fixes shared with research.** For a fix that applies to both repositories, record its originating commit and regression case. Port it in a separate PR that cites that commit, add a note under `docs/research-ports/`, and rerun this repository's checks.
- **Evidence is archival.** Do not edit files under `docs/evidence/` or `docs/qualification/`. They record specific commits, and old branch names or paths in them are historical.
- **Docs match code.** When behavior changes, update `README.md`, `technical-guide.md` and the relevant `docs/` page in the same PR. Keep documented limits, such as the single trusted writer and unknown external outcomes, as precise as the code.
- **Releases.** v0.1.0 is an untagged candidate. Creating or moving a tag is a separate maintainer action, so don't do it as part of a change.

## Sprint tickets and data capture

Planned work is tracked in Zoho Sprints, project **ALAN** (item prefix `ALN`), with goals in Zoho Projects (`TH-7`). Jake is running an experiment on agent estimation and delivery. When your work belongs to an `ALN` ticket, add item comments with these exact headers at these times. The project description in Zoho Sprints has the full protocol.

| When | Header | What it records |
| --- | --- | --- |
| The ticket is estimated or re-estimated, before work starts | `[DATA:ESTIMATE]` | The original ticket specification, the commit SHA of each repository at estimation time, the estimating model's name and version, the time estimate and the reasoning behind it |
| You pick the ticket up | `[DATA:START]` | Your model's name and version, the commit SHAs at start, the start time, and whether the description changed since estimation |
| You hand the work over for acceptance | `[DATA:COMPLETION]` | Actual elapsed time, inference spend (or "not observable"), each human intervention, and any rework and why |
| The ticket is closed | `[DATA:ACCEPTANCE]` | Evidence for acceptance (PR links and merge SHAs, CI runs, test or qualification output) and who accepted it |

Never edit or delete an earlier `DATA` comment. Add `[DATA:CORRECTION]` instead, or `[DATA:SPEC-CHANGE]` with the old description pasted in before you change it. A ticket missing any of the four is not done.
