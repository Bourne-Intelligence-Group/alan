package author

// Agents a model proposes (alan-research Phase 4K, design D4).
//
// A model cannot write an admission bundle: member program bytes must be
// exactly what AdmissionBundle produces, and the IDs are their SHA-256. What
// works is for the model to answer with a small closed record (which tools a
// helper gets, what it is told) and for trusted code, written by the
// operator, to turn that record into a Template. ProposalCompiler runs that
// code inside the model's adapter, so the observation the planner receives
// already carries the compiled bundle and its template ID. The runtime then
// checks the admission as usual: whatever the operator's code builds, the
// planner's ceiling bounds it (F3), and every spawn is checked against the
// spawning run's ceiling (F4).
//
// SpawnProposed writes the planner's side: ask, try to spawn the proposed
// template, and admit it only when it is not yet visible, so that the same
// specialist proposed twice is admitted and charged once.

import (
	"context"
	"errors"
	"fmt"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Field names of the record a compiled proposal is delivered as.
const (
	ProposalBundle   = "bundle"
	ProposalTemplate = "template"
)

// ProposalRejected is the known disposition a ProposalCompiler returns when
// the model answered with a valid spec that the operator's builder refused.
// The model was asked; nothing was admitted.
const ProposalRejected = "proposal_rejected"

// ProposalOutput is the Output record of the effect a ProposalCompiler
// serves. maxBundleBytes bounds the bundle text; the adapter's response bound
// (MaxObservationBytes/8 under runtime.DefaultLimits) is usually smaller.
func ProposalOutput(maxBundleBytes int) schema.Record {
	return schema.Record{
		ProposalBundle:   {Kind: "string", MaxBytes: maxBundleBytes},
		ProposalTemplate: {Kind: "string", MaxBytes: 64},
	}
}

// ProposalBuilder is the operator's instantiator: from a model's validated
// spec to the template it stands for. It must be deterministic (the same spec
// gives the same template) so that a specialist proposed twice has one ID.
type ProposalBuilder func(spec map[string]schema.Value) (Template, error)

type proposalCompiler struct {
	inner effects.Adapter
	spec  schema.Record
	build ProposalBuilder
}

// ProposalCompiler wraps the model adapter that serves a planner's proposal
// effect. The planner declares that effect with Output ProposalOutput(...).
// The wrapper asks the inner adapter with the same request but with spec as
// its output record, checks the answer against spec, runs build, and returns
// the bundle and template ID. A refusal or unknown outcome of the inner call
// passes through unchanged. A spec that build refuses becomes the known
// disposition ProposalRejected.
func ProposalCompiler(inner effects.Adapter, spec schema.Record, build ProposalBuilder) (effects.Adapter, error) {
	if inner == nil || build == nil {
		return nil, errors.New("author: ProposalCompiler needs an adapter and a builder")
	}
	if err := spec.Check(); err != nil {
		return nil, fmt.Errorf("author: proposal spec: %w", err)
	}
	return proposalCompiler{inner: inner, spec: cloneSchemaRecord(spec), build: build}, nil
}

func (c proposalCompiler) innerRequest(r effects.Request) (effects.Request, error) {
	retained, err := c.spec.Retain()
	if err != nil {
		return effects.Request{}, err
	}
	in := effects.Copy(r)
	in.Output = retained
	return in, nil
}

func (c proposalCompiler) Prepare(r effects.Request) (effects.Prepared, error) {
	if err := schema.Record(r.Output.Record).Check(); err != nil {
		return effects.Prepared{}, err
	}
	for _, name := range []string{ProposalBundle, ProposalTemplate} {
		if f, ok := r.Output.Record[name]; !ok || f.Kind != "string" {
			return effects.Prepared{}, fmt.Errorf("author: proposal effect %q must declare Output ProposalOutput", r.Effect)
		}
	}
	in, err := c.innerRequest(r)
	if err != nil {
		return effects.Prepared{}, err
	}
	p, err := c.inner.Prepare(in)
	if err != nil {
		return effects.Prepared{}, err
	}
	p.Request = effects.Copy(r)
	p.Digest = ""
	return p, nil
}

func (c proposalCompiler) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	in, err := c.innerRequest(p.Request)
	if err != nil {
		return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	}
	ip, err := c.inner.Prepare(in)
	if err != nil {
		// Prepare is pure; it accepted this request a moment ago.
		return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	}
	out := c.inner.Execute(ctx, ip)
	out.ID, out.Key = p.Request.ID, p.Request.Key
	if out.Disposition != "validated" {
		out.Payload = nil
		return out
	}
	reject := func() effects.Candidate {
		out.Disposition, out.Payload = ProposalRejected, nil
		return out
	}
	if c.spec.Validate(out.Payload) != nil {
		return reject()
	}
	tpl, err := c.build(effects.Copy(out.Payload))
	if err != nil {
		return reject()
	}
	bundle, err := AdmissionBundle(tpl)
	if err != nil {
		return reject()
	}
	out.Payload = map[string]schema.Value{ProposalBundle: schema.Text(bundle), ProposalTemplate: schema.Text(tpl.ID())}
	return out
}

func cloneSchemaRecord(r schema.Record) schema.Record {
	out := make(schema.Record, len(r))
	for k, v := range r {
		out[k] = v
	}
	return effects.Copy(out)
}

// ProposedSpawn describes one ask-and-spawn of a model-proposed agent.
type ProposedSpawn struct {
	// Effect is the proposal effect, declared with Output ProposalOutput and
	// served by a ProposalCompiler; Input is its request payload.
	Effect string
	Input  map[string]Expr
	// Admission is a site in Definition.Admissions and Invocation a site in
	// Definition.DynamicInvocations.
	Admission, Invocation string
	// Values is the spawned agent's input; Outcome binds its outcome as
	// AwaitTemplate does.
	Values  map[string]Expr
	Outcome InvocationOutcomeBindings
	// Prefix names the variables the steps use: Prefix+"bundle",
	// Prefix+"template", Prefix+"valid", Prefix+"admitted",
	// Prefix+"admission_reason". Declare none of them yourself.
	Prefix string
}

// SpawnProposed returns the steps that ask Effect for a proposal and run it.
// They spawn the proposed template first; only if that spawn did not succeed
// because the template is not visible under the root (template_missing) do
// they admit the bundle and spawn again. An identical proposal later in the
// run therefore reuses the admitted template and is not charged again
// (alan-research Phase 4K, E5). A refused spawn of an unknown template is not
// charged. An invalid proposal ends the run with Failure.
//
// Outcome.Reason must name a variable: the steps read it to decide whether to
// admit. Response fields are bound only when the helper answered, so read
// them only when Outcome.ResponsePresent is true.
//
// After the steps, Outcome's bindings hold the last spawn's outcome, and
// Prefix+"admitted" is true when an admission was needed and accepted;
// Prefix+"admission_reason" holds its decision.
func SpawnProposed(p ProposedSpawn) []Step {
	v := func(name string) string { return p.Prefix + name }
	spawn := []Step{
		InvokeTemplate(v("pending"), p.Invocation, Var(v("template")), p.Values, nil),
		AwaitTemplate(p.Invocation, v("pending"), Var(v("template")), p.Outcome),
	}
	admit := []Step{
		Admit(v("request"), p.Admission, Var(v("bundle"))),
		AwaitAdmission(p.Admission, v("request"), map[string]string{"accepted": v("admitted"), "reason": v("admission_reason"), "template": v("admitted_template")}),
		IfEqual(Var(v("admitted")), Boolean(true), spawn, nil),
	}
	steps := []Step{
		Request(v("ask"), p.Effect, p.Input, nil),
		Await(p.Effect, v("ask"), map[string]string{ProposalBundle: v("bundle"), ProposalTemplate: v("template"), "valid": v("valid")}),
		IfEqual(Var(v("valid")), Boolean(false), []Step{Failure()}, nil),
	}
	steps = append(steps, spawn...)
	steps = append(steps, IfEqual(Var(p.Outcome.Reason), String("template_missing"), admit, nil))
	return steps
}
