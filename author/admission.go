package author

// Phase 4F template admission in author (docs/dynamic-templates.md).

import (
	"encoding/json"
	"fmt"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// AdmissionSemanticVersion and AdmissionCompilerVersion identify programs that
// declare Admissions or DynamicInvocations.
const AdmissionSemanticVersion = executor.AdmissionSemanticVersion

// AdmissionCompilerVersion is the compiler version of such programs.
const AdmissionCompilerVersion = executor.AdmissionCompilerVersion

// NewAdmissionRecord returns the record AwaitAdmission binds from. template
// is the admitted template's ID, empty when refused; reason names a refusal.
// Each call returns a new map, and Compile does not read it.
func NewAdmissionRecord() schema.Record {
	return schema.Record{
		"accepted": {Kind: "bool"},
		"reason":   {Kind: "string", MaxBytes: 64},
		"template": {Kind: "string", MaxBytes: 64},
	}
}

// AdmissionRecord is a copy of NewAdmissionRecord's record.
//
// Deprecated: Use NewAdmissionRecord. Compile no longer reads this variable,
// so writing to it changes nothing; it will be removed in a later minor release.
var AdmissionRecord = NewAdmissionRecord()

// admissionPayload is the record Admit sends.
var admissionPayload = schema.Record{"template": {Kind: "string", MaxBytes: schema.MaxStringBytes}}

// Boundary is the public schema of a dynamic invocation site. A spawned
// template's entry port must receive Input and send Output exactly.
type Boundary struct{ Input, Output schema.Record }

// Admit submits the template bundle in bundle under the declared admission
// obligation and stores the request identity in request. The store decides
// it; AwaitAdmission receives the decision.
func Admit(request, admission string, bundle Expr) Step {
	return written(Step{kind: "admit", destination: request, declaration: admission, values: map[string]Expr{"template": bundle}})
}

// AwaitAdmission waits for the decision on request and binds fields of
// NewAdmissionRecord.
func AwaitAdmission(admission, request string, bindings map[string]string) Step {
	return written(Step{kind: "await-admission", declaration: admission, request: request, bindings: bindings})
}

// InvokeTemplate spawns the template whose ID is in template through the
// dynamic invocation site invocation. The runtime checks the spawn against
// the spawning run's ceiling (Phase 4F, F4).
func InvokeTemplate(pending, invocation string, template Expr, values, updates map[string]Expr) Step {
	return written(Step{kind: "invoke", destination: pending, declaration: invocation, a: template, values: values, updates: updates, generation: true})
}

// AwaitTemplate waits for the outcome of a spawn by InvokeTemplate. template
// must hold the same ID.
func AwaitTemplate(invocation, pending string, template Expr, b InvocationOutcomeBindings) Step {
	s := AwaitInvocation(invocation, pending, b)
	s.a, s.generation = template, true
	return s
}

// AdmissionBundle encodes t as the text Admit sends: its descriptor and its
// member programs. Child templates are not included; each must already be
// provisioned or admitted under the same root.
func AdmissionBundle(t Template) (string, error) {
	b, err := t.bundle()
	if err != nil {
		return "", err
	}
	members := map[string]bool{}
	for _, m := range b.Descriptor.Members {
		members[m.ProgramID] = true
	}
	out := executor.TemplateBundle{Template: b.Descriptor}
	for _, p := range b.Programs {
		if members[p.ID] {
			out.Programs = append(out.Programs, p)
		}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return "", err
	}
	if len(raw) > schema.MaxStringBytes {
		return "", fmt.Errorf("admission bundle exceeds %d bytes", schema.MaxStringBytes)
	}
	return string(raw), nil
}
