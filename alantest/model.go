package alantest

import (
	"context"
	"errors"
	"sync"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Proposal is one scripted model turn in a tool loop: the tool to call (or
// author.ToolLoopFinish), its text and its arguments. Arguments the proposal
// leaves out are sent as the field's zero value, as a model leaves unused
// arguments empty.
type Proposal struct {
	Tool string
	Text string
	Args map[string]schema.Value
	// Unanswered is how many requests for this turn get no answer first, as
	// when a provider hangs. A loop with a ModelTimeout asks again; any other
	// loop waits forever.
	Unanswered int
}

// Call proposes tool with the given arguments.
func Call(tool string, args map[string]schema.Value) Proposal {
	return Proposal{Tool: tool, Args: args}
}

// Finish proposes to end the loop with answer.
func Finish(answer string) Proposal {
	return Proposal{Tool: author.ToolLoopFinish, Text: answer}
}

// ExhaustedDisposition is the known result the scripted model returns for a
// turn beyond its script. The tool loop fails the run on it.
const ExhaustedDisposition = "script_exhausted"

// ScriptedModel is a deterministic model adapter for an author.ToolLoop.
// Register it under the loop's ModelCapability.
type ScriptedModel struct {
	effects.Adapter
	script []Proposal

	mu   sync.Mutex
	seen []effects.Request
}

// Model returns a scripted model that answers turn n with proposals[n]. It
// finds the turn by counting the proposals in the transcript it receives,
// not by counting its own calls, so it gives the same answer to the same
// request in a new process or a second store.
func Model(proposals ...Proposal) *ScriptedModel {
	m := &ScriptedModel{script: append([]Proposal(nil), proposals...)}
	m.Adapter = effects.Func("alantest/scripted-model/v1", map[string]effects.ToolFunc{"propose": m.propose})
	return m
}

// Requests returns a copy of every request the model received, in order. A
// test can read the transcript the program sent on each turn.
func (m *ScriptedModel) Requests() []effects.Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return effects.Copy(m.seen)
}

var errNoAnswer = errors.New("alantest: no answer")

// NoAnswer returns a, except that its calls never give a result: each one is
// made, and its outcome is then unknown. A wait for one lasts until its
// deadline (author.AwaitWithin, author.Tool.Timeout), and the program is told
// that the call had been sent. Agent.Unsent tests the other case.
func NoAnswer(a effects.Adapter) effects.Adapter { return noAnswer{a} }

type noAnswer struct{ effects.Adapter }

func (a noAnswer) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	a.Adapter.Execute(ctx, p)
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
}

func (m *ScriptedModel) propose(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
	m.mu.Lock()
	m.seen = append(m.seen, effects.Copy(r))
	m.mu.Unlock()
	turn := 0
	rows, _ := r.Payload["transcript"].Records()
	for _, row := range rows {
		if row["kind"].Text == "proposal" {
			turn++
		}
	}
	if turn >= len(m.script) {
		return nil, effects.Known(ExhaustedDisposition)
	}
	p := m.script[turn]
	if attempt := max(r.Payload["attempt"].Number, 1); attempt <= int64(p.Unanswered) {
		return nil, errNoAnswer
	}
	out := map[string]schema.Value{}
	for name, f := range r.Output.Record {
		switch name {
		case "tool":
			out[name] = schema.Text(p.Tool)
		case "text":
			out[name] = schema.Text(p.Text)
		default:
			if v, ok := p.Args[name]; ok {
				out[name] = v
			} else {
				out[name] = schema.Default(f)
			}
		}
	}
	return out, nil
}
