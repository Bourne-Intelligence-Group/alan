package author

import (
	"context"
	"errors"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

type fixedModel struct {
	disposition string
	payload     map[string]schema.Value
	asked       *effects.Request
}

func (m fixedModel) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "test/model/v1", MaxResponseBytes: 4096}, nil
}

func (m fixedModel) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	if m.asked != nil {
		*m.asked = effects.Copy(p.Request)
	}
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: m.disposition, Payload: effects.Copy(m.payload)}
}

var proposalSpec = schema.Record{"name": {Kind: "string", MaxBytes: 16}}

func proposalRequest(t *testing.T, output schema.Record) effects.Request {
	t.Helper()
	in, err := schema.Record{"task": {Kind: "string", MaxBytes: 16}}.Retain()
	if err != nil {
		t.Fatal(err)
	}
	out, err := output.Retain()
	if err != nil {
		t.Fatal(err)
	}
	return effects.Request{ID: "op", Key: "k", Capability: "model", Effect: "propose", Input: in, Output: out, Payload: map[string]schema.Value{"task": schema.Text("x")}}
}

func TestProposalCompiler(t *testing.T) {
	built := capTemplate(t, nil, nil)
	build := func(spec map[string]schema.Value) (Template, error) {
		if spec["name"].Text != "ok" {
			return Template{}, errors.New("no")
		}
		return built, nil
	}
	want, err := AdmissionBundle(built)
	if err != nil {
		t.Fatal(err)
	}
	r := proposalRequest(t, ProposalOutput(1<<20))
	for name, c := range map[string]struct {
		model          fixedModel
		disposition    string
		bundle, wantID string
	}{
		"compiled":        {fixedModel{disposition: "validated", payload: map[string]schema.Value{"name": schema.Text("ok")}}, "validated", want, built.ID()},
		"builder refuses": {fixedModel{disposition: "validated", payload: map[string]schema.Value{"name": schema.Text("other")}}, ProposalRejected, "", ""},
		"spec invalid":    {fixedModel{disposition: "validated", payload: map[string]schema.Value{"name": schema.Int(3)}}, ProposalRejected, "", ""},
		"model refused":   {fixedModel{disposition: "rejected"}, "rejected", "", ""},
		"model unknown":   {fixedModel{disposition: "unknown"}, "unknown", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var asked effects.Request
			c.model.asked = &asked
			a, err := ProposalCompiler(c.model, proposalSpec, build)
			if err != nil {
				t.Fatal(err)
			}
			p, err := a.Prepare(r)
			if err != nil {
				t.Fatal(err)
			}
			if p.Request.Output.ID != r.Output.ID {
				t.Fatal("prepared request changed")
			}
			out := a.Execute(context.Background(), p)
			if out.Disposition != c.disposition || out.ID != "op" || out.Key != "k" {
				t.Fatalf("%+v", out)
			}
			// The model was asked for the spec, not for a bundle.
			if _, ok := asked.Output.Record["name"]; !ok {
				t.Fatalf("model asked for %v", asked.Output.Record)
			}
			if c.bundle == "" {
				if out.Payload != nil {
					t.Fatalf("payload %v", out.Payload)
				}
				return
			}
			if out.Payload[ProposalBundle].Text != c.bundle || out.Payload[ProposalTemplate].Text != c.wantID {
				t.Fatalf("payload %v", out.Payload)
			}
		})
	}
	a, _ := ProposalCompiler(fixedModel{disposition: "validated"}, proposalSpec, build)
	if _, err := a.Prepare(proposalRequest(t, schema.Record{"other": {Kind: "string", MaxBytes: 8}})); err == nil {
		t.Fatal("prepared an effect without ProposalOutput")
	}
	if _, err := ProposalCompiler(nil, proposalSpec, build); err == nil {
		t.Fatal("accepted a nil adapter")
	}
}
