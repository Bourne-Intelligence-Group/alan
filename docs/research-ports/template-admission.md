# Template admission (dynamic agent spawning)

The runtime ports Phase 4F from ALAN Research c2313f1287e7d38c6a49efb4a61f9387cacfb2e2 (research PR #103,
implementation commit `92cdf8ac`), based on runtime main `3ff8b77`. The
contract is research's
[Phase 4F](https://github.com/Bourne-Intelligence-Group/alan-research/blob/c2313f1287e7d38c6a49efb4a61f9387cacfb2e2/docs/foundational/phase4f/00-contract.md),
and its bounded model is `research/dynamicspawn`. Sprint ticket ALN-63.
User documentation: [Dynamic templates](../dynamic-templates.md).

## Formats and program semantics

Research implements template admission as formats 122 and 123: composition
drain v2 with its Phase 2E admission log. This repository has no admission
log, so the port takes its own numbers on the composition drain line 31 and
its asset-scoped form 35, each with a receipt-conflict promotion: 57, 58, 59
and 60. They are rows of `drainFormats` (constants in
`internal/executor/template_admission_formats.go`), looked up like the other
drain rows and registered in both registries before use.

Research's program semantics is `alan/1k/v1`, which extends its `alan/1i/v1`.
This repository's generation-following line is `alan/1j/v1`, which includes
supervision, so the port takes its own entry: `alan/1l/v1` (compiler
`alan/author/v7`), `alan/1j/v1` plus the admission rules. A program with
`Admissions` or `DynamicInvocations` compiles to it and is refused
(`ErrVersion`) by any store that is not a template-admission format.

## What is the same

`internal/executor/template_admission.go` and `template_admission_replay.go`
are research's files with the import path, the format numbers and the
validator name (`alan/template-validator/v1`) changed. The admission fact, F1
to F7, the ceiling definition, the refusal reasons, the replay check and the
author helpers (`Admit`, `AwaitAdmission`, `InvokeTemplate`, `AwaitTemplate`,
`AdmissionBundle`) are unchanged.

## What differs

- **Refactored admission rules.** This repository's `AdmitInvocation` and its
  prefix validator share `admissionEligibility` and `admissionAllowance`.
  `admissionEligibility` takes a flag for template-admission stores, and the
  envelope part of `admissionAllowance` is split out as `admissionBudget`,
  which those stores apply after `templateRules.spawnRule`.
- **Narrower provisioning.** `Create` also refuses `TemplateAdmission` with
  dispatch admissions, continuations or request authority, which research
  does not have. The causal reconstruction of those features has not been
  extended to admitted templates.
- **`InspectExecution` returned `ErrVersion`** for formats 57-60 when this
  port landed (alan PR #66). ALN-72 lifted that limit, with no research
  counterpart because research has no execution view: `InspectExecution`
  now runs the F7 check, adds admitted templates to its catalogue,
  re-derives each invocation decision with an in-memory copy of the F4/F6
  spawn rule over the admissions committed before it, and explains each
  admission observation (`Origin` `template_admission`).
- **Table gate.** Research checks its admission tables in its admission-log
  gate. Here they are part of `protocolTables`, so `checkProtocolTables`
  requires them in 57-60 and refuses them in every other number.

## Regression cases

| Research | Here |
| --- | --- |
| `author/admission_test.go` (end to end, M1-M5 witnesses, F3 refusal, 5 replay tampers, format refusal) | Same file, with import paths changed. The end-to-end test also checks `Inspection.TemplateAdmissions`, the stored number 57 and, since ALN-72, that `InspectExecution` explains the spawn and the admission observation. Every witness store must also pass `InspectExecution`, every replay tamper must be refused by it, and a further tamper moves an admission after the spawn that used it |
| — | `runtime/api_surface_test.go`: `TemplateAdmission` and `TemplateBundle` registered; golden regenerated |
