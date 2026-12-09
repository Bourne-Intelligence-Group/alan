# Experimental artifact lifecycle

Each experiment has a research owner and campaign ID. Before admission, record which claim or qualification the campaign supports, its source/tree and overlays, tool identities, input and exclusion rules, allowed resume boundaries, and maximum additional storage. Keep this small manifest with the campaign and promote it with its evidence. The local storage manager records the account UID and campaign ID and restricts admission, resume, and collection to its owned layout.

## Retention and custody

| Class | Retention |
|---|---|
| Authoritative | Pin original observations, controls including failures relevant to claims, detached source, logs, binaries used to interpret historical profiles, custody, and replay inputs. |
| Reproducible | Keep the inputs, precise tool environment, and procedure. A new stochastic, live-provider, timing, or crash-schedule run produces new observations. |
| Redundant | Bind the candidate and a retained canonical representation by SHA-256. Preserve historical paths and roles in metadata. |
| Transient | Write through the leased staging API. Clean staging after errors and cancellation. On the next admission, validate ownership and remove abandoned staging while holding the lease. |
| Superseded or unknown | Require the research owner's disposition. For smoke or diagnostic lanes, keep the latest two review-cleared attempts for seven days before review for collection. Keep unique failure evidence and any explicit pins. |

Keep a local authoritative evidence root outside worktrees. Keep compact claim pointers and tooling in Git, with a verified seal and its identity, manifest, checksums, archive tooling, original-path map, review and publication receipts in local custody. Backdated pointers and legacy absolute paths identify historical records. Prefer seal-relative paths for future evidence. Store each SQLite main/WAL/SHM unit with byte and presence information. Use independent scratch copies for readers that may change sidecars. Retain negative fixtures and post-reader observations where bound by the study. Never collect a sidecar separately.

## Storage contract

Use storage.py with one shared root on a single filesystem. Write immutable campaign outputs through `open_campaign` and its `write`, `transient` and `staged_tree` methods. Specify exact byte counts for managed writes and conservative peak reservations per campaign. Keep per-run usage, aggregate reservation and filesystem headroom within their respective limits. The manager charges rounded file and directory allocation, counts temporary replacement bytes until promotion, checks available capacity before writes, and emits a structured `resource_exhausted` outcome on failure. Use `ResourceExhausted.as_dict()` at command boundaries. A campaign attempt that exhausts storage cannot report success.

Defaults are 12 GiB per campaign, 18 GiB aggregate, 16 GiB minimum volume free and 256 MiB control reserve. These fit the observed 8.91 GiB execution campaign provided publishing avoids full-tree copies. The 2 GiB publication/recovery output limit fits the historical 1.67 GiB seal. A shared 2 GiB cache and 16 GiB of independently managed sealed evidence are operational admission targets. Budget those with separate owner-reviewed profiles before provisioning them. Crossing a sealed-evidence target requires more capacity or reviewed retention changes. It never expires evidence. Set a warning near 80% of the agreed reservation during planning and use the hard limit for admission and execution.

A lease spans the active run. Admission serializes reservations across campaigns in the root. Reopening a campaign preserves committed files and cleans its abandoned transient stage. A resume caller must validate the frozen inputs, output receipts, and predecessor ordering before skipping a shard. When an interruption violates the measurement contract, retain the failure and resume only at a boundary that the protocol permits. Select a new campaign ID when the identity changes.

The managed writer can enforce its own writes. Raw subprocesses that write arbitrary files need a verified quota-backed profile. This repository does not provision a filesystem quota. Managed recorder execution refuses such a child before launch. Historical harness entry points remain available to verify their old contracts and must not be described as hard-bounded. Callers must keep Go cache, temp, stdout and all child output on the actual bounded volume when configuring such a profile. On exhaustion, stop starting work, close the managed writer, and retain already committed evidence. A filesystem failure can prevent writing a durable local failure receipt, so command callers must capture structured stderr.

## Archive and gate inventories

The execution-scaling publication tool reads the v2/v3 closed seal format. Verify a known seal with its pinned index digest. Recover a named member into a new destination or use `--sqlite` to recover the indexed main and sidecars together. Recovery scans the seal and materializes only requested files, including independent copies of archive aliases.

Publish from frozen sources with an explicit selection of allowed relative paths. The tool writes compressed TAR into bounded ZIP volumes and verifies the completed seal before promotion. For managed production use, fix one storage root and campaign ID across coordinated writers, use the bounded publication arguments, and retain the frozen input manifest and publish/verify receipts. Repeated publication to the same destination verifies and reuses the seal if its content and identity agree.

New recorder observations refer to canonical `gate-inventories/<sha256>.json` objects. Include that directory whenever archiving its sibling `gates/` directory. Before and after snapshots are independently measured. An input divergence keeps a distinct object and rejects the affected gate. Readers validate the canonical object digest and accept historical inline observations.

## Review and collection

The local manifest-driven collector is for managed campaign scratch. It never recursively removes campaign directories or acts on the historical SDD worktree. Version 1 manifests specify a campaign ID, an exact relative file path under `scratch/`, byte count, SHA-256 and classification. For a redundant artifact, specify an independent canonical member under that campaign's `sealed/`. Use a durable `pin` marker for additional scratch path protection. Other namespaces and SQLite filenames are protected by default.

Run `python3 -B garbage_collect.py ROOT MANIFEST` to print the dry run and its manifest digest. After explicit approval, run the same command with `--apply-sha256 DIGEST`. Under the aggregate lock, the collector validates the campaign owner, skips active leases and pins, checks candidate and canonical bytes, and removes only the matched files. Applying again reports already removed paths as missing. Historical artifact cleanup uses a separately reviewed, exact-path manifest and fresh repository, process and canonical evidence checks.

Superpowers review and resume ledger entries should record ownership, storage settings, scope, evidence pins, interruption or exhaustion outcomes, and seal verification results. Finish the plan only after authoritative evidence has been promoted and independently verified. Never apply a whole-plan scratch cleanup rule to a worktree that still holds original research evidence.

### Local command examples

From the repository root, with an existing campaign identity file, a reviewed JSON selection, and a shared local storage root, publish into a new `sealed/` destination under the managed campaign. The selection's `files` map binds each logical archive member to `origin`, `bytes`, and `sha256`. Its optional `excluded` list records the frozen exclusion policy.

```sh
python3 -B docs/evidence/execution-scaling/publication.py seal \
  "$FROZEN_ORIGINS" "$ARTIFACT_ROOT/campaigns/$CAMPAIGN/files/sealed/p4" \
  --identity "$IDENTITY_FILE" --selection "$SELECTION_FILE" \
  --storage-root "$ARTIFACT_ROOT" --campaign-id "$CAMPAIGN"

python3 -B docs/evidence/execution-scaling/publication.py verify \
  "$SEAL" --index-sha256 "$EXPECTED_INDEX_SHA"

python3 -B docs/evidence/execution-scaling/publication.py recover \
  "$SEAL" "$DATABASE_MEMBER" "$ARTIFACT_ROOT/campaigns/$CAMPAIGN/files/scratch/replay-input" \
  --index-sha256 "$EXPECTED_INDEX_SHA" --sqlite \
  --storage-root "$ARTIFACT_ROOT" --campaign-id "$CAMPAIGN"
```

For the historical P4 seal, use `verify_historical_publication.py PUBLICATION_DIR REVIEW_INDEX --index-sha256 SHA`. The command binds the local seal to the original projection inventory, policy, origins and historical gate/review outcomes and reproduces transport part hashes. It needs neither the projected nor the extracted trees. A logical file path beneath either historical root resolves to the same seal-relative member. The prior check of physically independent extracted inodes remains a historical observation recorded in the retained review.
