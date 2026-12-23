package author

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ToolLoopFinish is the reserved tool name a model proposes to end the loop.
const ToolLoopFinish = "finish"

// Tool is one capability a model may propose in a ToolLoop. Input declares the
// tool's arguments. The model proposes a value for each of them, and the loop
// passes exactly those fields to the tool. An argument may be a list of flat
// records (see ToolLoopHistory). Output must contain a plain string field
// "text". It may also contain other scalar fields, which appear in the
// transcript's result rows, and lists of flat records, which the loop keeps
// in result histories (alan-research Phase 4M). The model sees all of them
// on its next turn.
//
// Approval makes the loop ask an operator before every call of this tool. The
// run waits until an operator's decision is admitted (PendingToolCall and
// ToolCall.Decide); the call is requested only if the decision names that
// turn and tool and approves it. Otherwise the row says ToolLoopApprovalDenied or
// ToolLoopApprovalMismatch, with the operator's note, and the model chooses
// again.
//
// A tool with Agent set is a sub-agent: the loop invokes that template with
// the call's arguments instead of requesting an adapter, waits for the child
// to finish, and reads the child's response as the tool's result. Leave
// Capability empty for such a tool. Input and Output may be left nil, and
// then are the template's input and output; if set, they must equal them.
// The child's response needs the plain string field "text", like any tool's
// output. A child that ends without a response (it failed, was cancelled or
// abandoned, or the invocation was refused) gives a result row with its
// status as the disposition ("failed", "cancelled", "abandoned" or
// "rejected"). A child that stays open keeps the loop waiting at that call,
// as an unknown tool outcome does. ToolLoopAgent builds a template from
// another tool loop.
//
// Timeout bounds the wait for each call of this tool (AwaitWithin). When it
// passes, the row says ToolLoopTimedOut if the call had been sent, and
// ToolLoopWithdrawn if it had not and never will be. A timed-out call may have
// taken effect, or may still do so: Instructions should tell the model that
// ToolLoopTimedOut is not a failure. If the model proposes the same call
// again, it is refused with the disposition "unresolved_duplicate". A result
// that arrives later is retained, but the model never sees it.
//
// ApprovalTimeout bounds the wait for an operator's decision. When it passes,
// the call is not made and the row says ToolLoopApprovalTimedOut. In a loop
// where any tool has one, a decision for another turn or tool is passed over
// instead of giving ToolLoopApprovalMismatch, so a late decision cannot
// decide a later call.
//
// Zero means no limit. Timeouts are a whole number of milliseconds, start
// when the run reaches the wait, and work as docs/deadlines.md describes. A
// loop with agent tools cannot have them, and neither can a ToolLoopAgent.
type Tool struct {
	Capability    string
	Input, Output schema.Record
	Approval      bool
	Agent         Template

	Timeout, ApprovalTimeout time.Duration
}

// isAgent reports whether the tool invokes a template.
func (t Tool) isAgent() bool { return t.Agent.raw != "" }

// toolLoopResolve returns o with each agent tool's Input and Output filled in
// from its template, after checking that declared ones match it.
func toolLoopResolve(o ToolLoopOptions) (ToolLoopOptions, error) {
	tools := make(map[string]Tool, len(o.Tools))
	for name, tool := range o.Tools {
		if tool.isAgent() {
			if tool.Capability != "" {
				return o, fmt.Errorf("tool loop: tool %q: an agent tool has no capability", name)
			}
			in, out, err := tool.Agent.Schemas()
			if err != nil {
				return o, fmt.Errorf("tool loop: tool %q: agent template: %w", name, err)
			}
			for _, pair := range []struct {
				what           string
				declared, have schema.Record
			}{{"input", tool.Input, in.Record}, {"output", tool.Output, out.Record}} {
				if pair.declared != nil && !sameRecord(pair.declared, pair.have) {
					return o, fmt.Errorf("tool loop: tool %q: declared %s differs from the agent template's", name, pair.what)
				}
			}
			tool.Input, tool.Output = in.Record, out.Record
		}
		tools[name] = tool
	}
	o.Tools = tools
	return o, nil
}

func sameRecord(a, b schema.Record) bool {
	if len(a) != len(b) {
		return false
	}
	for k, f := range a {
		if g, ok := b[k]; !ok || !sameField(f, g) {
			return false
		}
	}
	return true
}

// ToolLoopOptions declares a bounded loop in which a model proposes the next
// tool call and the retained program decides whether to make it.
//
// Turns bounds the loop: each turn makes one model request and at most one
// tool request. The model effect "propose" uses ModelCapability and receives
// Instructions (sent as its system prompt), the task and the retained
// transcript. TaskBytes, AnswerBytes and TextBytes bound the task input, the
// final answer and each transcript row's text. TranscriptBytes bounds the
// whole transcript. Leave it 0 to use ToolLoopTranscriptBytes, the smallest
// bound that the transcript's worst case always fits. A smaller bound is
// refused: the model writes the rows, so a transcript that can overflow lets
// a model stop the run's progress for good. Every other bound must be positive.
//
// ModelTimeout bounds the wait for each model request; zero means no limit.
// When it passes, the loop asks again, up to ModelAttempts requests per turn
// (0 means 1), and then fails the run. The model's input then has an integer
// field "attempt", counted from 1, so that asking again is a new request. The
// provider may answer, and charge for, both.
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
	ModelTimeout    time.Duration
	ModelAttempts   int
}

// Variable names the generated program uses. Argument fields bind to "arg_" + name.
const (
	toolLoopModelEffect = "propose"
	toolLoopList        = "transcript"
	// ToolLoopHistoryPrefix names the history the loop keeps for each list
	// argument: "history_" + the argument's name.
	ToolLoopHistoryPrefix = "history_"
	// ToolLoopResultPrefix names the history the loop keeps for each list a
	// tool returns: "result_" + the output field's name.
	ToolLoopResultPrefix = "result_"
	// ToolLoopApprovalObligation is the obligation of the local input that
	// carries an operator's decision on a tool call (ToolCall.Decide).
	ToolLoopApprovalObligation = "tool-approval"
	// ToolLoopApprovalNote is the transcript column, present when any tool
	// needs approval, that holds the operator's note on a decided call.
	ToolLoopApprovalNote = "approval_note"
	// ToolLoopApprovalDenied and ToolLoopApprovalMismatch are the result
	// rows of a call that was not made: the operator denied it, or the
	// decision the run received names another turn or tool.
	ToolLoopApprovalDenied   = "approval_denied"
	ToolLoopApprovalMismatch = "approval_mismatch"
	toolLoopApprovalPort     = "approval"
	// ToolLoopApprovalTimedOut is the result row of a call that was not made
	// because no decision on it came within Tool.ApprovalTimeout.
	ToolLoopApprovalTimedOut = "approval_timed_out"
	// ToolLoopTimedOut is the result row of a call that had been sent when
	// Tool.Timeout passed. Its outcome is unknown.
	ToolLoopTimedOut = "timed_out"
	// ToolLoopWithdrawn is the result row of a call that had not been sent
	// when Tool.Timeout passed, and never will be.
	ToolLoopWithdrawn = "withdrawn"
	toolLoopAttempt   = "attempt"
)

// ToolLoopTranscript returns the declared transcript list. Each turn appends a
// "proposal" row, then a "result" row with the tool's text or, for a known
// rejection or refused authorization, its disposition. Both rows carry the
// turn, the tool name, the proposal's text, its scalar argument values and
// the tools' scalar result fields. A result field holds the value the row's
// tool returned on a valid result row, and its typed default (0, false or "")
// everywhere else: on proposal rows, on rows of tools that do not return it,
// and on invalid results. A string result with an enum has a column without
// the enum, since "" is not one of its values. Lists, as arguments or
// results, are kept in histories instead (ToolLoopHistory).
func ToolLoopTranscript(o ToolLoopOptions) (schema.Field, error) {
	args, results, err := toolLoopFields(o)
	if err != nil {
		return schema.Field{}, err
	}
	return toolLoopTranscript(o, args, results)
}

// ToolLoopTranscriptBytes returns the smallest TranscriptBytes that the
// loop's worst-case transcript always fits: 2*Turns rows, each with every
// string at its bound in characters that JSON escapes (see
// schema.WorstListBytes). The options' own TranscriptBytes is ignored.
func ToolLoopTranscriptBytes(o ToolLoopOptions) (int, error) {
	o.TranscriptBytes = 0
	args, results, err := toolLoopFields(o)
	if err != nil {
		return 0, err
	}
	return schema.WorstListBytes(toolLoopElement(o, args, results), 2*o.Turns)
}

func toolLoopTranscript(o ToolLoopOptions, args, results schema.Record) (schema.Field, error) {
	element := toolLoopElement(o, args, results)
	need, err := schema.WorstListBytes(element, 2*o.Turns)
	if err != nil {
		return schema.Field{}, fmt.Errorf("tool loop: %w", err)
	}
	if need > schema.MaxCollectionBytes {
		return schema.Field{}, fmt.Errorf("tool loop: worst-case transcript needs %d bytes, above the %d-byte list limit; lower Turns or the byte bounds", need, schema.MaxCollectionBytes)
	}
	size := o.TranscriptBytes
	if size == 0 {
		size = need
	} else if size < need {
		return schema.Field{}, fmt.Errorf("tool loop: TranscriptBytes %d is below the worst-case transcript of %d bytes; use %d or leave it 0", size, need, need)
	}
	return schema.Field{Kind: "list", MaxItems: 2 * o.Turns, MaxBytes: size, Element: element}, nil
}

// ToolLoopHistory returns the histories the loop keeps, keyed by name: one
// for each list argument (ToolLoopHistoryPrefix + argument) and one for each
// list a tool returns (ToolLoopResultPrefix + output field). A transcript row
// is flat, so it cannot hold a list. Instead, after each proposal the loop
// appends every element of each proposed list to that list's history, and
// after each valid result every element of each returned list to its result
// history, with the turn. A history's element is the list's element plus
// "turn" (an int); it holds Turns × MaxItems rows, and its byte bound covers
// the worst case (schema.WorstListBytes). The model receives every history
// beside the transcript, so it can see the lists it proposed and the lists
// the tools returned. The histories are also outputs of the definition. A
// loop without lists has none.
func ToolLoopHistory(o ToolLoopOptions) (map[string]schema.Field, error) {
	args, results, err := toolLoopFields(o)
	if err != nil {
		return nil, err
	}
	return toolLoopHistories(o, args, results)
}

func toolLoopHistories(o ToolLoopOptions, args, results schema.Record) (map[string]schema.Field, error) {
	out := map[string]schema.Field{}
	lists := map[string]schema.Field{}
	for name, f := range args {
		if f.Kind == "list" {
			lists[ToolLoopHistoryPrefix+name] = f
		}
	}
	for name, f := range results {
		if f.Kind == "list" {
			lists[ToolLoopResultPrefix+name] = f
		}
	}
	for name, f := range lists {
		element := schema.Record{"turn": {Kind: "int"}}
		for k, e := range f.Element {
			element[k] = e
		}
		items := o.Turns * f.MaxItems
		if items > schema.MaxCollectionItems {
			return nil, fmt.Errorf("tool loop: history %q needs %d rows, above the %d-row list limit; lower Turns or MaxItems", name, items, schema.MaxCollectionItems)
		}
		size, err := schema.WorstListBytes(element, items)
		if err != nil {
			return nil, fmt.Errorf("tool loop: history %q: %w", name, err)
		}
		if size > schema.MaxCollectionBytes {
			return nil, fmt.Errorf("tool loop: history %q: worst case needs %d bytes, above the %d-byte list limit; lower Turns, MaxItems or the element's bounds", name, size, schema.MaxCollectionBytes)
		}
		out[name] = schema.Field{Kind: "list", MaxItems: items, MaxBytes: size, Element: element}
	}
	return out, nil
}

func toolLoopElement(o ToolLoopOptions, args, results schema.Record) schema.Record {
	element := schema.Record{
		"turn": {Kind: "int"},
		"kind": {Kind: "string", MaxBytes: 16, Enum: []string{"proposal", "result"}},
		"tool": {Kind: "string", MaxBytes: toolLoopNameBytes(o)},
		"text": {Kind: "string", MaxBytes: max(o.TextBytes, o.AnswerBytes, schema.MaxDispositionBytes)},
	}
	for name, f := range args {
		if f.Kind != "list" {
			element[name] = f
		}
	}
	for name, f := range results {
		if f.Kind != "list" {
			f.Enum = nil // the typed default "" must fit the column
			element[name] = f
		}
	}
	return element
}

func toolLoopNameBytes(o ToolLoopOptions) int {
	n := len(ToolLoopFinish)
	for name := range o.Tools {
		n = max(n, len(name))
	}
	return n
}

// toolLoopFields validates the options and returns the flattened argument
// record, the union of every tool's Input, and the flattened result record,
// the union of every tool's Output without "text". A field shared by two
// tools must be declared identically, no result may share a name with an
// argument, and no field may use a name the loop reserves.
func toolLoopFields(o ToolLoopOptions) (args, results schema.Record, err error) {
	fail := func(format string, a ...any) (schema.Record, schema.Record, error) {
		return nil, nil, fmt.Errorf("tool loop: "+format, a...)
	}
	if o, err = toolLoopResolve(o); err != nil {
		return nil, nil, err
	}
	if o.Turns < 1 || o.TaskBytes < 1 || o.AnswerBytes < 1 || o.TextBytes < 1 || o.TranscriptBytes < 0 {
		return fail("positive turns and byte bounds required")
	}
	if o.Instructions == "" || o.ModelCapability == "" || len(o.Tools) == 0 {
		return fail("instructions, model capability and at least one tool required")
	}
	if o.ModelTimeout < 0 || o.ModelTimeout%time.Millisecond != 0 {
		return fail("ModelTimeout must be a positive whole number of milliseconds, or 0 for no limit")
	}
	if o.ModelAttempts < 0 || o.ModelAttempts > 0 && o.ModelTimeout == 0 {
		return fail("ModelAttempts must be positive and needs ModelTimeout")
	}
	args = schema.Record{}
	for name, tool := range o.Tools {
		if tool.Timeout < 0 || tool.Timeout%time.Millisecond != 0 || tool.ApprovalTimeout < 0 || tool.ApprovalTimeout%time.Millisecond != 0 {
			return fail("tool %q: a timeout must be a positive whole number of milliseconds, or 0 for no limit", name)
		}
		if tool.ApprovalTimeout > 0 && !tool.Approval {
			return fail("tool %q: ApprovalTimeout needs Approval", name)
		}
		if tool.isAgent() && toolLoopTimed(o) {
			return fail("tool %q: a loop with an agent tool cannot have timeouts: stores with sub-agents do not support timers yet", name)
		}
		if err := schema.CheckIdentifier(name); err != nil {
			return fail("tool %q: %v", name, err)
		}
		if name == ToolLoopFinish || name == toolLoopModelEffect {
			return fail("tool name %q is reserved", name)
		}
		if tool.Capability == "" && !tool.isAgent() {
			return fail("tool %q: capability or agent required", name)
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
			if f.Kind == "list" {
				if _, ok := f.Element["turn"]; ok {
					return fail("tool %q: list argument %q: element field \"turn\" is reserved for its history", name, field)
				}
			}
			args[field] = f
		}
	}
	results = schema.Record{}
	for _, name := range slices.Sorted(maps.Keys(o.Tools)) {
		for field, f := range o.Tools[name].Output {
			if field == "text" {
				continue
			}
			switch field {
			case "tool", "turn", "kind", schema.ResultValid, schema.ResultDisposition:
				return fail("tool %q: result name %q is reserved", name, field)
			}
			if _, ok := args[field]; ok {
				return fail("tool %q: result %q has the name of an argument", name, field)
			}
			if prior, ok := results[field]; ok && !sameField(prior, f) {
				return fail("result %q is declared differently by two tools", field)
			}
			if f.Kind == "list" {
				if _, ok := f.Element["turn"]; ok {
					return fail("tool %q: list result %q: element field \"turn\" is reserved for its history", name, field)
				}
			}
			results[field] = f
		}
	}
	if toolLoopGated(o) {
		if _, ok := args[ToolLoopApprovalNote]; ok {
			return fail("argument name %q is reserved when a tool needs approval", ToolLoopApprovalNote)
		}
		if _, ok := results[ToolLoopApprovalNote]; ok {
			return fail("result name %q is reserved when a tool needs approval", ToolLoopApprovalNote)
		}
		results[ToolLoopApprovalNote] = schema.Field{Kind: "string", MaxBytes: o.TextBytes}
	}
	return args, results, nil
}

// toolLoopGated reports whether any tool needs approval.
func toolLoopGated(o ToolLoopOptions) bool {
	for _, tool := range o.Tools {
		if tool.Approval {
			return true
		}
	}
	return false
}

// toolLoopTimed reports whether the loop has any timeout.
func toolLoopTimed(o ToolLoopOptions) bool {
	if o.ModelTimeout > 0 {
		return true
	}
	for _, tool := range o.Tools {
		if tool.Timeout > 0 || tool.ApprovalTimeout > 0 {
			return true
		}
	}
	return false
}

// toolLoopApprovalRecord is the operator's decision on one call: the turn
// and tool it answers, the decision and a note.
func toolLoopApprovalRecord(o ToolLoopOptions) schema.Record {
	var gated []string
	for name, tool := range o.Tools {
		if tool.Approval {
			gated = append(gated, name)
		}
	}
	slices.Sort(gated)
	return schema.Record{
		"turn":     {Kind: "int"},
		"tool":     {Kind: "string", MaxBytes: toolLoopNameBytes(o), Enum: gated},
		"approved": {Kind: "bool"},
		"note":     {Kind: "string", MaxBytes: o.TextBytes},
	}
}

func sameField(a, b schema.Field) bool {
	if a.Kind != b.Kind || a.MaxBytes != b.MaxBytes || !slices.Equal(a.Enum, b.Enum) || a.MaxItems != b.MaxItems || a.UniqueKey != b.UniqueKey || len(a.Element) != len(b.Element) {
		return false
	}
	for k, f := range a.Element {
		if g, ok := b.Element[k]; !ok || !sameField(f, g) {
			return false
		}
	}
	return true
}

// ToolLoop builds a Definition for a bounded tool-choice loop (alan-research
// Phase 4A). The model only proposes: its reply is an ordinary adapter
// observation whose "tool" field is an enum of the declared tools and
// ToolLoopFinish. The program checks the observation, compares the name with
// each declared tool, and requests only the matching tool with the proposed
// arguments. It never dispatches an undeclared name.
//
// A list argument (alan-research Phase 4L) is proposed as a list field of the
// model's reply, checked against its bounds like any other field, and passed
// to the tool unchanged. Its elements are copied into a history the model
// receives on later turns (ToolLoopHistory).
//
// A structured result (alan-research Phase 4M) is awaited with every field of
// the tool's output. Scalar fields go into the result row and lists into
// their result histories. At the start of each turn every result variable is
// reset to its typed default, so a row never shows another call's result.
//
// The definition has input "task" and outputs "answer", "transcript" and one
// history per list argument and per list result. The
// run fails if a proposal is invalid (malformed, refused or outside the enum)
// or if Turns pass without a finish proposal. A tool's known rejection,
// including a refused authorization, is appended as its disposition, so the
// model sees it and can choose again. An unknown tool outcome is not a value:
// the run stays open at that tool's result and the model is not asked again,
// unless the tool has a Timeout.
//
// Compile the result with Compile and provision it like any other definition.
func ToolLoop(o ToolLoopOptions) (Definition, error) {
	return toolLoop(o, false)
}

// ToolLoopAgentPort is the entry port of a ToolLoopAgent template: it
// receives {"task"} and sends {"text"}, the answer.
const ToolLoopAgentPort = "task"

// ToolLoopAgent builds a tool loop as a template that another program can
// invoke, such as a tool loop whose Tool names it in Agent. The child
// receives its task as the invocation's input {"task"} instead of a run
// input, and on a finish proposal sends {"text": answer} as the invocation's
// response before it succeeds. If it fails (an invalid proposal, or Turns
// without a finish) it sends nothing, and the caller sees "failed". Its model
// and tool calls go to the adapters registered for their capabilities in the
// run that executes it, so give the child its own ModelCapability when its
// model should be told apart from the caller's. The child cannot use
// Approval: a template has no local operator port.
func ToolLoopAgent(o ToolLoopOptions) (Template, error) {
	if toolLoopGated(o) {
		return Template{}, fmt.Errorf("tool loop agent: Approval needs an operator port, which a template does not have")
	}
	if toolLoopTimed(o) {
		return Template{}, fmt.Errorf("tool loop agent: timeouts are not available: stores with sub-agents do not support timers yet")
	}
	d, err := toolLoop(o, true)
	if err != nil {
		return Template{}, err
	}
	a, err := Compile(d)
	if err != nil {
		return Template{}, err
	}
	name := o.Name
	if name == "" {
		name = "agent"
	}
	return NewTemplate(Application{name: {Artifact: a}}, name, ToolLoopAgentPort)
}

func toolLoop(o ToolLoopOptions, invocable bool) (Definition, error) {
	args, results, err := toolLoopFields(o)
	if err != nil {
		return Definition{}, err
	}
	if o, err = toolLoopResolve(o); err != nil {
		return Definition{}, err
	}
	transcript, err := toolLoopTranscript(o, args, results)
	if err != nil {
		return Definition{}, err
	}
	histories, err := toolLoopHistories(o, args, results)
	if err != nil {
		return Definition{}, err
	}
	modelInput := schema.Record{"instructions": {Kind: "string", MaxBytes: len(o.Instructions)}, "task": {Kind: "string", MaxBytes: o.TaskBytes}, toolLoopList: transcript}
	modelValues := map[string]Expr{"instructions": String(o.Instructions), "task": Var("task"), toolLoopList: Var(toolLoopList)}
	outputs := schema.Record{"answer": {Kind: "string", MaxBytes: o.AnswerBytes}, toolLoopList: transcript}
	collections := map[string]schema.Field{toolLoopList: transcript}
	if o.ModelTimeout > 0 {
		modelInput[toolLoopAttempt] = schema.Field{Kind: "int"}
	}
	for name, f := range histories {
		modelInput[name], modelValues[name], outputs[name], collections[name] = f, Var(name), f, f
	}
	// Result variables ("out_" + field) start at their typed defaults and are
	// reset to them at the start of every turn (Phase 4M design R). A list
	// result variable is a declared collection so that it has a type before
	// its first Await and can be reset to an empty list.
	initial := map[string]schema.Value{"turn": schema.Int(0)}
	var reset []Step
	for _, name := range slices.Sorted(maps.Keys(results)) {
		f := results[name]
		if f.Kind == "list" {
			collections["out_"+name] = f
		} else {
			initial["out_"+name] = schema.Default(f)
		}
		reset = append(reset, Set("out_"+name, Value(schema.Default(f))))
	}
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
		Input:      modelInput,
		Output:     proposal,
	}}
	invocations := map[string]Template{}
	for name, tool := range o.Tools {
		if tool.isAgent() {
			invocations[name] = tool.Agent
			continue
		}
		effects[name] = Effect{Capability: tool.Capability, Input: tool.Input, Output: tool.Output}
	}
	proposalBindings := map[string]string{"tool": "tool", "text": "draft", schema.ResultValid: "proposal_valid"}
	row := func(kind string, text Expr) Step {
		values := map[string]Expr{"turn": Var("turn"), "kind": String(kind), "tool": Var("tool"), "text": text}
		for name, f := range args {
			if f.Kind != "list" {
				values[name] = Var("arg_" + name)
			}
		}
		for name, f := range results {
			if f.Kind != "list" {
				values[name] = Var("out_" + name)
			}
		}
		return Append(toolLoopList, values)
	}
	// After the proposal row, copy each proposed list into its history, in
	// argument-name order, each element tagged with the turn.
	var record []Step
	for _, name := range slices.Sorted(maps.Keys(args)) {
		f := args[name]
		if f.Kind != "list" {
			continue
		}
		bind := map[string]string{}
		values := map[string]Expr{"turn": Var("turn")}
		for k := range f.Element {
			v := "item_" + name + "_" + k
			bind[k] = v
			values[k] = Var(v)
		}
		record = append(record, ForEach(Var("arg_"+name), bind, Append(ToolLoopHistoryPrefix+name, values)))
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
	matchApprovals := false
	for _, tool := range o.Tools {
		matchApprovals = matchApprovals || tool.ApprovalTimeout > 0
	}
	dispatch := []Step{Failure()}
	for i := len(toolNames) - 1; i >= 0; i-- {
		name := toolNames[i]
		values := map[string]Expr{}
		for field := range o.Tools[name].Input {
			values[field] = Var("arg_" + field)
		}
		bindings := map[string]string{"text": "result", schema.ResultValid: "result_valid", schema.ResultDisposition: "result_disposition"}
		for field := range o.Tools[name].Output {
			if field != "text" {
				bindings[field] = "out_" + field
			}
		}
		call := []Step{
			Request("call", name, values, nil),
			Await(name, "call", bindings),
		}
		if d := o.Tools[name].Timeout; d > 0 {
			call[1] = AwaitWithin(name, "call", For(d), bindings, nil, []Step{
				Set("result_valid", Boolean(false)),
				IfEqual(Var("call_sent"), Boolean(true),
					[]Step{Set("result_disposition", String(ToolLoopTimedOut)), Set("result", String(ToolLoopTimedOut))},
					[]Step{Set("result_disposition", String(ToolLoopWithdrawn)), Set("result", String(ToolLoopWithdrawn))}),
			}).Sent("call_sent")
		}
		if o.Tools[name].isAgent() {
			call = toolLoopInvoke(name, values, bindings)
		}
		// Copy each returned list into its result history, in this tool's
		// branch only. An invalid result binds an empty list, so it adds
		// nothing.
		for _, field := range slices.Sorted(maps.Keys(o.Tools[name].Output)) {
			f := o.Tools[name].Output[field]
			if f.Kind != "list" {
				continue
			}
			bind := map[string]string{}
			rowValues := map[string]Expr{"turn": Var("turn")}
			for k := range f.Element {
				v := "ritem_" + field + "_" + k
				bind[k] = v
				rowValues[k] = Var(v)
			}
			call = append(call, ForEach(Var("out_"+field), bind, Append(ToolLoopResultPrefix+field, rowValues)))
		}
		if o.Tools[name].Approval {
			call = toolLoopApproval(name, call, o.Tools[name].ApprovalTimeout, matchApprovals)
		}
		dispatch = []Step{IfEqual(Var("tool"), String(name), call, dispatch)}
	}
	finish := []Step{Set("answer", Var("draft")), Success()}
	if invocable {
		finish = []Step{Set("answer", Var("draft")), Send(ToolLoopAgentPort, map[string]Expr{"text": Var("draft")}), Success()}
	}
	turn := append(reset, toolLoopAsk(o, modelValues, proposalBindings)...)
	turn = append(turn,
		IfEqual(Var("proposal_valid"), Boolean(false), []Step{Failure()}, nil),
		row("proposal", Var("draft")),
	)
	turn = append(turn, record...)
	turn = append(turn,
		IfEqual(Var("tool"), String(ToolLoopFinish), finish, nil),
	)
	turn = append(turn, dispatch...)
	turn = append(turn,
		IfEqual(Var("result_valid"), Boolean(false), []Step{Set("result", Var("result_disposition"))}, nil),
		row("result", Var("result")),
		Add("turn", Var("turn"), Integer(1)),
	)
	d := Definition{
		Name:        o.Name,
		Inputs:      schema.Record{"task": {Kind: "string", MaxBytes: o.TaskBytes}},
		Outputs:     outputs,
		Collections: collections,
		Values:      initial,
		Effects:     effects,
		Steps:       []Step{Repeat(o.Turns, turn...), Failure()},
	}
	if len(invocations) > 0 {
		d.Invocations = invocations
	}
	if invocable {
		d.Inputs = nil
		d.Ports = map[string]Port{ToolLoopAgentPort: {Peer: "caller", Obligation: ToolLoopAgentPort,
			Receive: schema.Record{"task": {Kind: "string", MaxBytes: o.TaskBytes}},
			Send:    schema.Record{"text": {Kind: "string", MaxBytes: o.AnswerBytes}}}}
		d.Steps = append([]Step{Receive(ToolLoopAgentPort, map[string]string{"task": "task"})}, d.Steps...)
	}
	if toolLoopGated(o) {
		d.Ports = map[string]Port{toolLoopApprovalPort: {Peer: "local", Obligation: ToolLoopApprovalObligation, Receive: toolLoopApprovalRecord(o), Local: true}}
	}
	return d, nil
}

// toolLoopAsk requests a proposal and waits for it. With a ModelTimeout it
// asks again after each one, and fails after the last.
func toolLoopAsk(o ToolLoopOptions, values map[string]Expr, bindings map[string]string) []Step {
	if o.ModelTimeout == 0 {
		return []Step{
			Request("proposal", toolLoopModelEffect, values, nil),
			Await(toolLoopModelEffect, "proposal", bindings),
		}
	}
	var steps []Step
	for attempt := 1; attempt <= max(o.ModelAttempts, 1); attempt++ {
		numbered := maps.Clone(values)
		numbered[toolLoopAttempt] = Integer(int64(attempt))
		steps = append(steps,
			Request("proposal", toolLoopModelEffect, numbered, nil),
			AwaitWithin(toolLoopModelEffect, "proposal", For(o.ModelTimeout), bindings, []Step{Goto("proposed")}, nil))
	}
	return append(steps, Failure(), Label("proposed"))
}

// toolLoopApproval wraps a gated tool's call steps: wait for an operator's
// decision and make the call only if the decision names this turn and this
// tool and approves it. A run proposes once per turn, so the turn and tool
// name one retained proposal. Otherwise the call is not made and the result
// row says why. The note goes into the row's approval_note column either way.
// With match, the wait passes over a decision for another turn or tool, and
// timeout, if any, bounds it.
func toolLoopApproval(name string, call []Step, timeout time.Duration, match bool) []Step {
	notMade := func(disposition string) []Step {
		return []Step{
			Set("result", String(disposition)),
			Set("result_valid", Boolean(false)),
			Set("result_disposition", String(disposition)),
		}
	}
	if match {
		bindings := map[string]string{"approved": "approval_approved", "note": "out_" + ToolLoopApprovalNote}
		decision := []Step{IfEqual(Var("approval_approved"), Boolean(true), call, notMade(ToolLoopApprovalDenied))}
		this := map[string]Expr{"turn": Var("turn"), "tool": String(name)}
		if timeout == 0 {
			return append([]Step{Receive(toolLoopApprovalPort, bindings).Matching(this)}, decision...)
		}
		return []Step{ReceiveWithin(toolLoopApprovalPort, For(timeout), bindings, decision, notMade(ToolLoopApprovalTimedOut)).Matching(this)}
	}
	return []Step{
		Receive(toolLoopApprovalPort, map[string]string{"turn": "approval_turn", "tool": "approval_tool", "approved": "approval_approved", "note": "out_" + ToolLoopApprovalNote}),
		IfEqual(Var("approval_turn"), Var("turn"), []Step{
			IfEqual(Var("approval_tool"), String(name), []Step{
				IfEqual(Var("approval_approved"), Boolean(true), call, notMade(ToolLoopApprovalDenied)),
			}, notMade(ToolLoopApprovalMismatch)),
		}, notMade(ToolLoopApprovalMismatch)),
	}
}

// toolLoopInvoke is an agent tool's call: invoke its template with the
// call's arguments and wait for the child's outcome. A response is a valid
// result, bound like an adapter's; no response is a known result whose
// disposition is the child's status.
func toolLoopInvoke(name string, values map[string]Expr, bindings map[string]string) []Step {
	response := map[string]string{}
	for field, v := range bindings {
		if field != schema.ResultValid && field != schema.ResultDisposition {
			response[field] = v
		}
	}
	return []Step{
		Invoke("call", name, values, nil),
		AwaitInvocation(name, "call", InvocationOutcomeBindings{Status: "agent_status", Reason: "agent_reason", ResponsePresent: "agent_response", Response: response}),
		IfEqual(Var("agent_response"), Boolean(true),
			[]Step{Set("result_valid", Boolean(true)), Set("result_disposition", String(""))},
			[]Step{Set("result_valid", Boolean(false)), Set("result_disposition", Var("agent_status"))}),
	}
}
