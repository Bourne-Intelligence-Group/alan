# Strict reading of admission bundles (template validator v2)

The runtime ports alan-research ALN-92 (research PR #117, commit `0d900f2c`),
which fixes Phase 4K finding K1. The finding and its witness are in research's
[Phase 4K report](https://github.com/Bourne-Intelligence-Group/alan-research/blob/7892e323a8cad03f75718f4af3188cc0cc103a27/docs/foundational/phase4k/00-report.md)
(research PR #115, merge `7892e323`). Sprint ticket ALN-93. Based on runtime
main `a144f02`.

## The defect

`decodeBundle` decoded a bundle's descriptor with `encoding/json`, which
matches keys case-insensitively, keeps the last repeated key and replaces
invalid UTF-8 and lone surrogates with U+FFFD. A descriptor carrying
`"Capabilities":["search"],"capabilities":["calendar","search"]` and no ID
was admitted holding calendar, while a literal reading of the payload named
only search. The ceiling check (F3) bounded the result, so no run gained
authority; anything that reviewed or audited the payload text could be
misled. This repository had the same code (it is research's file with the
import path, format numbers and validator name changed).

## What is the same

`internal/executor/template_bundle_strict.go` is research's file with the
validator names changed to `alan/template-validator/v1` and `v2`. The calls
in `template_admission.go` and `template_admission_replay.go` change as in
research: new admissions record v2, `decodeBundle` takes the admission's
validator, and replay accepts v1 or v2 and checks each admission under the
one it recorded. `author/admission_strict_test.go` and
`internal/executor/template_bundle_strict_test.go` are research's tests with
the import path changed. The existing tamper test now edits `v2`.

## What differs

- **Downgrade reading.** Formats 57–60 shipped in v0.2.0, whose reader accepts
  only `alan/template-validator/v1`. A store in which v0.3 decides an
  admission is rejected by v0.2.0 as corrupt rather than with `ErrVersion`.
  No format number was assigned for that: stores keep their number, v0.3
  reads every v0.2.0 store with the same result, and the release notes'
  compatibility section states the downgrade limit. Research stores are not a
  compatibility surface, so research had no such case.

## Checks run

`go test ./author ./internal/executor` (ordinary and `-tags integration`),
`go vet`, `gofmt`, and the repository's CI on the PR.
