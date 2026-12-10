package author

import (
	"fmt"
	"slices"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ToolLoopFinish is the reserved tool name a model proposes to end the loop.
const ToolLoopFinish = "finish"

// Tool is one capability a model may propose in a ToolLoop. Input declares the
// tool's arguments. The model proposes a value for each of them, and the loop
// passes exactly those fields to the tool. Output must contain a string field
// "text", which is what the model sees on its next turn.
type Tool struct {
	Capability    string
	Input, Output schema.Record
}

// ToolLoopOptions declares a bounded loop in which a model proposes the next
// tool call and the retained program decides whether to make it.
//
// Turns bounds the loop: each turn makes one model request and at most one
// tool request. The model effect "propose" uses ModelCapability and receives
// Instructions (sent as its system prompt), the task and the retained
// transcript. TaskBytes, AnswerBytes and TextBytes bound the task input, the
// final answer and each transcript row's text. TranscriptBytes bounds the
// whole transcript. Every bound must be positive.
type ToolLoopOptions struct {
	Name            string
	Turns           int
	Instructions    string
	ModelCapability string
	Tools           map[string]Tool
	TaskBytes       int
	AnswerBytes     int
	TextBytes       int
	TranscriptBytes int
}

// Variable names the generated program uses. Argument fields bind to "arg_" + name.
const (
	toolLoopModelEffect = "propose"
	toolLoopList        = "transcript"
)

// ToolLoopTranscript returns the declared transcript list. Each turn appends a
// "proposal" row, then a "result" row with the tool's text or, for a known
// rejection or refused authorization, its disposition. Both rows carry the
// turn, the tool name, the proposal's text and its argument values.
func ToolLoopTranscript(o ToolLoopOptions) (schema.Field, error) {
	args, err := toolLoopArguments(o)
	if err != nil {
		return schema.Field{}, err
	}
	return toolLoopTranscript(o, args), nil
}

func toolLoopTranscript(o ToolLoopOptions, args schema.Record) schema.Field {
	element := schema.Record{
		"turn": {Kind: "int"},
		"kind": {Kind: "string", MaxBytes: 16, Enum: []string{"proposal", "result"}},
		"tool": {Kind: "string", MaxBytes: toolLoopNameBytes(o)},
		"text": {Kind: "string", MaxBytes: max(o.TextBytes, o.AnswerBytes, schema.MaxDispositionBytes)},
	}
	for name, f := range args {
		element[name] = f
	}
	return schema.Field{Kind: "list", MaxItems: 2 * o.Turns, MaxBytes: o.TranscriptBytes, Element: element}
}

func toolLoopNameBytes(o ToolLoopOptions) int {
	n := len(ToolLoopFinish)
	for name := range o.Tools {
		n = max(n, len(name))
	}
	return n
}

// toolLoopArguments validates the options and returns the flattened argument
// record: the union of every tool's Input. A field shared by two tools must be
// declared identically, and no field may use a name the loop reserves.
func toolLoopArguments(o ToolLoopOptions) (schema.Record, error) {
	fail := func(format string, a ...any) (schema.Record, error) {
		return nil, fmt.Errorf("tool loop: "+format, a...)
	}
	if o.Turns < 1 || o.TaskBytes < 1 || o.AnswerBytes < 1 || o.TextBytes < 1 || o.TranscriptBytes < 1 {
		return fail("positive turns and byte bounds required")
	}
	if o.Instructions == "" || o.ModelCapability == "" || len(o.Tools) == 0 {
		return fail("instructions, model capability and at least one tool required")
	}
	args := schema.Record{}
	for name, tool := range o.Tools {
		if err := schema.CheckIdentifier(name); err != nil {
			return fail("tool %q: %v", name, err)
		}
		if name == ToolLoopFinish || name == toolLoopModelEffect {
			return fail("tool name %q is reserved", name)
		}
		if tool.Capability == "" {
			return fail("tool %q: capability required", name)
		}
		if tool.Input.HasCollections() || tool.Output.HasCollections() {
			return fail("tool %q: scalar input and output required", name)
		}
		text, ok := tool.Output["text"]
		if !ok || text.Kind != "string" || len(text.Enum) != 0 || text.MaxBytes > o.TextBytes {
			return fail("tool %q: output needs a plain string field \"text\" within TextBytes", name)
		}
		for field, f := range tool.Input {
			switch field {
			case "tool", "text", "turn", "kind", schema.ResultValid, schema.ResultDisposition:
				return fail("tool %q: argument name %q is reserved", name, field)
			}
			if prior, ok := args[field]; ok && !sameField(prior, f) {
				return fail("argument %q is declared differently by two tools", field)
			}
			args[field] = f
		}
	}
	return args, nil
}

func sameField(a, b schema.Field) bool {
	return a.Kind == b.Kind && a.MaxBytes == b.MaxBytes && slices.Equal(a.Enum, b.Enum) && a.MaxItems == 0 && b.MaxItems == 0
}

// ToolLoop builds a Definition for a bounded tool-choice loop (alan-research
// Phase 4A). The model only proposes: its reply is an ordinary adapter
// observation whose "tool" field is an enum of the declared tools and
// ToolLoopFinish. The program checks the observation, compares the name with
// each declared tool, and requests only the matching tool with the proposed
// arguments. It never dispatches an undeclared name.
//
// The definition has input "task" and outputs "answer" and "transcript". The
// run fails if a proposal is invalid (malformed, refused or outside the enum)
// or if Turns pass without a finish proposal. A tool's known rejection,
// including a refused authorization, is appended as its disposition, so the
// model sees it and can choose again. An unknown tool outcome is not a value:
// the run stays open at that tool's result and the model is not asked again.
//
// Compile the result with Compile and provision it like any other definition.
func ToolLoop(o ToolLoopOptions) (Definition, error) {
	args, err := toolLoopArguments(o)
	if err != nil {
		return Definition{}, err
	}
	transcript := toolLoopTranscript(o, args)
	names := []string{ToolLoopFinish}
	for name := range o.Tools {
		names = append(names, name)
	}
	slices.Sort(names)
	proposal := schema.Record{
		"tool": {Kind: "string", MaxBytes: toolLoopNameBytes(o), Enum: names},
		"text": {Kind: "string", MaxBytes: o.AnswerBytes},
	}
	for name, f := range args {
		proposal[name] = f
	}
	effects := map[string]Effect{toolLoopModelEffect: {
		Capability: o.ModelCapability,
		Input:      schema.Record{"instructions": {Kind: "string", MaxBytes: len(o.Instructions)}, "task": {Kind: "string", MaxBytes: o.TaskBytes}, toolLoopList: transcript},
		Output:     proposal,
	}}
	for name, tool := range o.Tools {
		effects[name] = Effect{Capability: tool.Capability, Input: tool.Input, Output: tool.Output}
	}
	proposalBindings := map[string]string{"tool": "tool", "text": "draft", schema.ResultValid: "proposal_valid"}
	row := func(kind string, text Expr) Step {
		values := map[string]Expr{"turn": Var("turn"), "kind": String(kind), "tool": Var("tool"), "text": text}
		for name := range args {
			values[name] = Var("arg_" + name)
		}
		return Append(toolLoopList, values)
	}
	for name := range args {
		proposalBindings[name] = "arg_" + name
	}
	// The dispatch chain: one branch per declared tool, in name order, ending
	// in Failure for any name that matches none of them.
	toolNames := names[:0:0]
	for _, name := range names {
		if name != ToolLoopFinish {
			toolNames = append(toolNames, name)
		}
	}
	dispatch := []Step{Failure()}
	for i := len(toolNames) - 1; i >= 0; i-- {
		name := toolNames[i]
		values := map[string]Expr{}
		for field := range o.Tools[name].Input {
			values[field] = Var("arg_" + field)
		}
		call := []Step{
			Request("call", name, values, nil),
			Await(name, "call", map[string]string{"text": "result", schema.ResultValid: "result_valid", schema.ResultDisposition: "result_disposition"}),
		}
		dispatch = []Step{IfEqual(Var("tool"), String(name), call, dispatch)}
	}
	turn := []Step{
		Request("proposal", toolLoopModelEffect, map[string]Expr{"instructions": String(o.Instructions), "task": Var("task"), toolLoopList: Var(toolLoopList)}, nil),
		Await(toolLoopModelEffect, "proposal", proposalBindings),
		IfEqual(Var("proposal_valid"), Boolean(false), []Step{Failure()}, nil),
		row("proposal", Var("draft")),
		IfEqual(Var("tool"), String(ToolLoopFinish), []Step{Set("answer", Var("draft")), Success()}, nil),
	}
	turn = append(turn, dispatch...)
	turn = append(turn,
		IfEqual(Var("result_valid"), Boolean(false), []Step{Set("result", Var("result_disposition"))}, nil),
		row("result", Var("result")),
		Add("turn", Var("turn"), Integer(1)),
	)
	return Definition{
		Name:        o.Name,
		Inputs:      schema.Record{"task": {Kind: "string", MaxBytes: o.TaskBytes}},
		Outputs:     schema.Record{"answer": {Kind: "string", MaxBytes: o.AnswerBytes}, toolLoopList: transcript},
		Collections: map[string]schema.Field{toolLoopList: transcript},
		Values:      map[string]schema.Value{"turn": schema.Int(0)},
		Effects:     effects,
		Steps:       []Step{Repeat(o.Turns, turn...), Failure()},
	}, nil
}
