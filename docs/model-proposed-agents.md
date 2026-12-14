# Agents a model proposes

A planner can have a model design the helper it needs for a subtask (which tools it holds, what it is told) and start it, in a store created with `Provision.TemplateAdmission` ([dynamic templates](dynamic-templates.md)). This page is the recipe. The design and its failed alternatives are in alan-research's [Phase 4K report](https://github.com/Bourne-Intelligence-Group/alan-research/blob/7892e323a8cad03f75718f4af3188cc0cc103a27/docs/foundational/phase4k/00-report.md). The complete example is [`examples/specialists`](../examples/specialists/main.go).

## Why the model does not write the template

An admission bundle carries each member program as the exact bytes `author.AdmissionBundle` produces, and the template's ID is their SHA-256. A model that writes the same program with keys in another order, or `<` where Go's encoder writes `\u003c`, is refused (`template_invalid`), even with a correct hash. And a bundle must read literally as what it decodes to: no repeated or case-variant keys.

So the model answers with a small closed record, and code the operator wrote turns it into a template.

## The three parts

1. **A spec record** the model answers with, for example one flag per tool and an instruction string. Keep it closed: enums, booleans and bounded strings.
2. **A build function** (`author.ProposalBuilder`) from a validated spec to an `author.Template`. Make it deterministic: the same spec must give the same template, so that a helper proposed twice has one ID. Put the model's text in data positions (for example `author.String`), never in program structure.
3. **`author.ProposalCompiler(model, spec, build)`** wraps the model's adapter. The planner declares its proposal effect with `Output: author.ProposalOutput(maxBytes)`. The wrapper asks the model with the spec as the output record, checks the answer, runs build, and returns the bundle and the template ID as the observation. A spec that build refuses becomes the known disposition `author.ProposalRejected`. A refused or unknown model call passes through unchanged; an unknown one is never re-sent.

On the planner's side, `author.SpawnProposed` writes the steps: ask, try to spawn the proposed template, and only if it is not yet known (`template_missing`) admit it and spawn again. A helper proposed twice is admitted, and charged to `MaxAdmissions`, once. A refused spawn of an unknown template is not charged.

```go
steps := author.SpawnProposed(author.ProposedSpawn{
	Effect:     "propose",               // Output: author.ProposalOutput(schema.MaxStringBytes)
	Input:      map[string]author.Expr{"task": author.Var("task")},
	Admission:  "helper",                // in Definition.Admissions
	Invocation: "run",                   // in Definition.DynamicInvocations
	Values:     map[string]author.Expr{"task": author.Var("task")},
	Outcome:    author.InvocationOutcomeBindings{Status: "status", Reason: "reason", ResponsePresent: "present", Response: map[string]string{"answer": "response"}},
	Prefix:     "h_",
})
```

## What still protects you

The build function is trusted code, but it is not trusted with authority. Whatever it builds, the admission is checked against the planner's ceiling (F3), and every spawn against the spawning run's ceiling (F4). In the example, a model that gives a helper the `payments` tool, which the planner's root was not granted, gets a compiled template that the runtime refuses with `authority_denied`; the tool is never called.

## Limits

- The bundle travels in an observation, so it is bounded by the adapter's response limit: `MaxObservationBytes/8`, 128 KiB under `runtime.DefaultLimits`. A one-tool helper in the example is a few KiB.
- Re-admitting identical bytes is charged again; `SpawnProposed` avoids that by spawning first. Within one store, a run can tell from `template_missing` that a template was never admitted.
- The model's spec is not retained, only the compiled bundle. To audit a helper, read its admitted template with `InspectExecution`.
