# Dynamic templates: spawning agents written at run time

A composition normally starts sub-agents only from templates provisioned with the store. A store created with `Provision.TemplateAdmission` also lets a running program **admit** a new template, for example one a planner model wrote, and then spawn it like any other template. The runtime checks authority twice: when the template is admitted, and again every time a run spawns it.

The design is research's [Phase 4F contract](https://github.com/Bourne-Intelligence-Group/alan-research/blob/c2313f1287e7d38c6a49efb4a61f9387cacfb2e2/docs/foundational/phase4f/00-contract.md). This page describes this repository's port ([port note](research-ports/template-admission.md)).

## Declaring and using it

A definition opts in with two fields. Either one compiles it to `author.AdmissionSemanticVersion` (`alan/1l/v1`), which also carries the [generation-following](supervision.md) rules and accepts `Supervises`.

- `Admissions` names admission obligations. A program may admit only under a declared name (the allowance, F1).
- `DynamicInvocations` declares invocation sites whose template is named by a value at run time. Each site fixes its `Boundary`: the template's entry port must receive `Input` and send `Output` exactly.

```go
planner, err := author.Compile(author.Definition{
	Inputs:             schema.Record{"bundle": {Kind: "string", MaxBytes: schema.MaxStringBytes}},
	Admissions:         []string{"specialist"},
	DynamicInvocations: map[string]author.Boundary{"run": {Input: schema.Record{}, Output: schema.Record{"result": {Kind: "string", MaxBytes: 20}}}},
	Steps: []author.Step{
		author.Admit("req", "specialist", author.Var("bundle")),
		author.AwaitAdmission("specialist", "req", map[string]string{"accepted": "ok", "reason": "why", "template": "id"}),
		author.IfEqual(author.Var("ok"), author.Boolean(true), []author.Step{
			author.InvokeTemplate("pending", "run", author.Var("id"), nil, nil),
			author.AwaitTemplate("run", "pending", author.Var("id"), author.InvocationOutcomeBindings{Status: "status"}),
		}, nil),
		author.Success(),
	},
})
```

`author.AdmissionBundle(t)` encodes a `Template` as the text `Admit` sends: its descriptor and its member programs. Child templates are not included; each must already be provisioned or admitted under the same root.

The store must be a `alan/composition/v2` composition created with `Provision.TemplateAdmission`, and the root's `ResourceLimits` must set `MaxAdmissions` and `MaxAdmissionBytes`. `Run` decides each admission and delivers the decision to `AwaitAdmission`.

To have a model design the template, see [agents a model proposes](model-proposed-agents.md): the model answers with a small spec and operator code builds the template.

## What the runtime checks

- **Identity (F2).** A template's ID is the digest of its canonical bytes, including its member programs and its children's IDs. The runtime recomputes it and refuses a bundle that claims another ID (`template_invalid`). The same bytes always name the same template, and no ID can be rebound.
- **One reading of the bundle.** The bundle text must read literally as what it decodes to: valid UTF-8, no lone surrogate escape, no key repeated exactly or in another case, and every key spelled exactly as its field. Otherwise it is refused (`template_invalid`). Whitespace and key order do not matter for the descriptor; member program bytes must be exactly `author.AdmissionBundle`'s. A bundle written by a model rarely meets that, so build it in trusted code ([research Phase 4K](https://github.com/Bourne-Intelligence-Group/alan-research/blob/7892e323a8cad03f75718f4af3188cc0cc103a27/docs/foundational/phase4k/00-report.md)).
- **Authority at admission (F3).** Let eff(T) be T's capabilities together with those of all its children, transitively. The admission commits only if eff(T) is within the admitting run's *ceiling* (`authority_denied` otherwise). A root run's ceiling is the root's capabilities. A run started over a provisioned edge has eff of its template. Any other run has the ceiling of the run that started it, so dynamic edges never widen authority.
- **Authority at every spawn (F4).** An admitted template is visible to every run under the same root. A spawn over an edge the provisioned catalogue did not approve commits only if the template is visible (`template_denied`), the site's boundary matches (`schema_invalid`) and eff(T) is within the spawning run's ceiling (`authority_denied`). Provisioned edges keep the usual catalogue and capability rules.
- **Budget (F5).** An admission is charged to the root when it commits, whether or not anything spawns it: one of `MaxAdmissions`, and its canonical template bytes plus member program bytes against `MaxAdmissionBytes` (`admission_limit`, `admission_bytes_limit`). A refused admission charges nothing. Spawns are charged as invocations and created runs, as usual.
- **Replay (F7).** The admission retains the template and program bytes, not the model observation that proposed them. `Replay` and `Inspect` recompute every digest, rerun the validator under the version each admission recorded (`alan/template-validator/v1` before v0.3, `v2` since), recheck F3 and the charge, and check every spawn against the admissions committed before it. Replay dispatches nothing.

Other refusal reasons are `source_closed`, `scope_closed`, `declaration_denied` and `child_missing`. `Inspection.TemplateAdmissions` lists every decision.

## Limits

- Template admission is available only on the composition drain line: formats 57 and 59, with receipt-conflict promotions 58 and 60 ([format registry](releases/format-registry.md)). It cannot be combined with dispatch admissions, continuations, request authority, reconciliation or unknown release.
- Replay accepts the `source_closed` and `scope_closed` refusals as recorded rather than re-deriving them. The retained template rows are checked against the admissions that created them, not against an independent log.
- Authority never shrinks: there is no revocation. A dynamic agent can do anything its ceiling allows, as a provisioned one can. The allowance limits who may admit, not whether a written program is useful.
- One store has one trusted writer, as everywhere in this runtime.
