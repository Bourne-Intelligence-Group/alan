# Consumer release qualification

## Prepare the documentation

A tag keeps its documentation for good, and `go get` and pkg.go.dev show it as it was at that commit. So the commit that is tagged must already describe the new version as released. Merge one preparation pull request that:

1. sets `VERSION` in `tools/qualify_consumer.py` and the alan version in `observe/otel/go.mod` to the new version;
2. names the new version as the latest release in the README, and in every `go get` command and "The tutorial uses" line;
3. starts the status line of the new version's release notes with `Status: released`, and removes "(unreleased)" from their title. The commit and module sum can be added after the tag.

From that merge until the tag exists, `main` names a version that cannot be installed yet, so tag soon after it. On the commit to be tagged, this must pass:

```sh
python3 tools/check_release_docs.py --tag vX.Y.Z
```

Without `--tag` the script checks that the same places agree with each other. CI runs that on every pull request. It also runs the `--tag` form when a tag is pushed, but by then the tag is public: the Go module proxy may have kept it, and a correction needs a new patch version.

## Qualify the candidate

Run on a local Unix filesystem with Go 1.27.5 or newer (the minimum `go.mod` declares; the qualifier itself runs with `GOTOOLCHAIN=local`, so the installed Go must already meet it), a C compiler, CGO, Git and Python 3. The producer needs a verified copy of the SQLite dependency or connectivity to obtain it. From the runtime checkout, select the exact committed revision for the candidate.

```sh
python3 tools/qualify_consumer.py --candidate HEAD --output /tmp/alan-vX.Y.Z-candidate.json
```

The producer resolves the version named by `VERSION` in the qualifier inside a disposable local Git repository, verifies the resolved commit, and asks Go to build the standard distribution ZIP. It serves the module and the pinned SQLite dependency through a directory implementing the Go proxy protocol. The driver ZIP and module descriptor must match the candidate's checked-in go.sum. This local candidate uses those hashes and the local Git revision for provenance. The public checksum database first records the released version after publication.

The consumer starts outside the checkout with empty, private module and build caches, workspace mode off and a new application module. It executes the install, build and the separate process invocations from the packaged README. The application checks the stored state, result and call count. The driver checks actual output, public documentation, imports, absence of replacements, selected module checksums and module verification. CI runs the candidate path for proposed changes. The manifest identifies the commit, Go module sums, selected SQLite binding and checksums, tested platform and application outputs. It records both the compressed ZIP digest and a content inventory covering every shipped file. The inventory is independent of ZIP compression and entry order. License, public source, release notes, the complete example and two historical fixtures are required in the package.

The tutorials in [getting-started.md](../getting-started.md) and [first-agent.md](../first-agent.md) install the module with their own commands, so each gets its own clean-module check. `tools/qualify_tutorial.py` serves a disposable Git repository in which the `VERSION` tag and `main` are the candidate commit, and the SQLite driver from a local proxy. In a new module outside the checkout it runs the selected tutorial's setup commands, writes `main.go` and `main_test.go` from the tutorial's Go blocks, runs the "Run it" commands and compares their output with the tutorial, then runs the tutorial's `go test`. CI runs both next to the consumer check.

```sh
python3 tools/qualify_tutorial.py --tutorial getting-started --candidate HEAD
python3 tools/qualify_tutorial.py --candidate HEAD  # first-agent
```

Pull requests run the race detector only on the packages with concurrent code. Before publishing, run it over every package on the branch whose head is the candidate commit, and check that the run passed and names that commit:

```sh
gh workflow run race.yml --ref main
gh run list --workflow race.yml --limit 1 --json headSha,status,conclusion,url
```

Keep the passing candidate JSON with the release decision. After authorized publication, run the following command with that exact manifest.

```sh
python3 tools/qualify_consumer.py --published /tmp/alan-vX.Y.Z-candidate.json --output /tmp/alan-vX.Y.Z-published.json
```

The published check confirms the Git tag’s commit before downloading that version from the public Go proxy with the public checksum database. It compares the module and go.mod sums, SQLite selection and content inventory from the integrated candidate, then records results from the same clean consumer. Preserve a published tag at its original commit. A correction requires a separately qualified patch version. Tag the commit recorded in the manifest, after `check_release_docs.py --tag` has passed on it. If the intended release commit changes during integration, qualify that revision and retain its manifest before publication. Creating a public tag is a separate maintainer action.

## Release the OpenTelemetry module

`observe/otel` is a nested module with its own tags, `observe/otel/vX.Y.Z`. A consumer's build ignores its `replace`, so it builds against the alan version its `go.mod` requires, and that version must contain package `observe` (v0.2.0 or later). Release both modules from the same commit:

1. Before qualifying, the `require github.com/Bourne-Intelligence-Group/alan` line in `observe/otel/go.mod` names the version being released. The "OpenTelemetry adapter" CI job fails if it differs from `VERSION` in `tools/qualify_consumer.py`, so bump both together when starting the next release.
2. Tag the root module, `vX.Y.Z`, at the qualified commit, as above.
3. Tag the same commit `observe/otel/vX.Y.Z`. Never tag `observe/otel` at a commit whose require names an alan version that is not yet tagged.
4. From an empty directory, check what a consumer gets:

   ```sh
   go mod init example.com/otelcheck
   GOWORK=off GOFLAGS=-mod=mod go get github.com/Bourne-Intelligence-Group/alan/observe/otel@vX.Y.Z
   printf 'package main\n\nimport _ "github.com/Bourne-Intelligence-Group/alan/observe/otel"\n\nfunc main() {}\n' > main.go
   GOWORK=off go build .
   ```

## Evidence distribution

### Reproduce the historical reader gates

The following commands use the same Go toolchain and require local loopback and subprocess support. Supply a fresh path. The preparer builds the historical readers, checks the archive and member hashes for formats 3–12, and generates four authority stores with the pre-release runtime for formats 13–16. Their promoted copies retain conflicting receipt evidence. Generation assigns fresh store namespaces. Each run records its input hashes and checks the same format and replay outcomes. The preparer runs with `GOTOOLCHAIN=local`, so put Go 1.27.5 first on `PATH`. One pinned reader revision (`PRE_BINDING`) is reachable only from a pull-request ref that a plain clone does not fetch; the preparer fetches that commit from `origin` by its hash when it is missing, so the first run needs network access to GitHub.

```sh
inputs=$(mktemp -d)/readers
python3 tools/prepare_release_stores.py "$inputs"
export ALAN_RELEASE_STORES="$inputs/matrix" ALAN_V010_OLD_READER="$inputs/pre-release-reader"
export ALAN_PHASE3B3_OLD_READER="$inputs/old13" ALAN_PHASE3B4_OLD_READER="$inputs/old15"
export ALAN_PHASE3B4_PUBLIC_PARENTS="$inputs/legacy-authority"
export ALAN_PHASE3B4_PROMOTED_OUTPUT="$inputs/new-promotions"
go test -count=1 -tags integration -run 'Test(ReleaseHistoricalStores|ScopedAsset|ScopedContinuation|Phase3B4PromotedPublicParents|RequestAuthorityFormatsConflictPromotionAndOldReader|RequestBindingConflictAndOldReader)' ./runtime ./internal/executor
```

### Archive provenance

The runtime Git repository retains the campaign source, manifests, database fixtures and archives under their original paths. The Go module boundaries in `docs/evidence` and `docs/qualification` exclude those two directories from the library ZIP. Developer reproduction starts from the corresponding Git commit and each campaign's manifest. The fixtures under `internal/storetest/testdata` and `runtime/testdata` still travel with the library. Source-specific historical measurements and review verdicts retain the scope of their original commits. [Original qualification archive](https://github.com/Bourne-Intelligence-Group/alan/tree/64a692b6f82ae10353f50c8741377166bc6cf854/docs/qualification) · [Original performance evidence](https://github.com/Bourne-Intelligence-Group/alan/tree/64a692b6f82ae10353f50c8741377166bc6cf854/docs/evidence)
