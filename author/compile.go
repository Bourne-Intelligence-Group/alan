package author

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

type compiler struct {
	program  executor.Program
	labels   map[string]int
	jumps    map[int]string
	records  map[int]schema.Record
	requests map[int]string
	await    map[int]string
	sources  [][]uintptr // who built the step of each instruction
	building []uintptr   // who built the step being lowered
	visits   int
	fields   map[string]schema.Field
	follow   bool // FollowGenerations: peer receives match any generation

	// loopEmptiness records snapshots whose length was statically known.
	loopEmptiness map[int]bool
}

// Compile validates and lowers a definition. Its result retains all recovery inputs.
func Compile(d Definition) (Artifact, error) {
	c := compiler{program: executor.Program{Semantics: SemanticVersion}, labels: map[string]int{}, jumps: map[int]string{}, records: map[int]schema.Record{}, requests: map[int]string{}, await: map[int]string{}, fields: map[string]schema.Field{}}
	m := &executor.ProgramMetadata{Compiler: CompilerVersion, Name: d.Name, Templates: map[string]string{}, Effects: map[string]executor.EffectDeclaration{}, Ports: map[string]executor.PortDeclaration{}, Receives: map[int]schema.Retained{}}
	for name, value := range d.Templates {
		m.Templates[name] = value
	}
	m.Labels = c.labels
	c.program.Author = m
	catalogue, err := retainInvocations(d, m)
	if err != nil {
		return Artifact{}, err
	}
	if m.Inputs, err = d.Inputs.Retain(); err != nil {
		return Artifact{}, fmt.Errorf("inputs: %w", err)
	}
	if m.Outputs, err = d.Outputs.Retain(); err != nil {
		return Artifact{}, fmt.Errorf("outputs: %w", err)
	}
	for _, name := range keys(d.Effects) {
		e := d.Effects[name]
		if name == "" || e.Capability == "" {
			return Artifact{}, fmt.Errorf("effect %q: missing capability: set Effect.Capability to the name its adapter is registered under", name)
		}
		input, err := e.Input.Retain()
		if err != nil {
			return Artifact{}, fmt.Errorf("effect %q input: %w", name, err)
		}
		_, err = schema.ResultRecord(e.Output)
		if err != nil {
			return Artifact{}, fmt.Errorf("effect %q output: %w", name, err)
		}
		output, err := e.Output.Retain()
		if err != nil {
			return Artifact{}, fmt.Errorf("effect %q output: %w", name, err)
		}
		m.Effects[name] = executor.EffectDeclaration{Capability: e.Capability, Input: input, Output: output}
	}
	for _, name := range keys(d.Ports) {
		p := d.Ports[name]
		if name == "" || p.Peer == "" || p.Obligation == "" || p.Local && (p.Peer != "local" || len(p.Send) > 0) {
			return Artifact{}, fmt.Errorf("port %q: invalid boundary: a port needs a Peer and an Obligation, and a Local port has Peer \"local\" and no Send record", name)
		}
		send, err := p.Send.Retain()
		if err != nil {
			return Artifact{}, fmt.Errorf("port %q send: %w", name, err)
		}
		receive, err := p.Receive.Retain()
		if err != nil {
			return Artifact{}, fmt.Errorf("port %q receive: %w", name, err)
		}
		m.Ports[name] = executor.PortDeclaration{Peer: p.Peer, Obligation: p.Obligation, Send: send, Receive: receive, Local: p.Local}
	}
	usesCollections, err := definitionHasCollections(d)
	if err != nil {
		return Artifact{}, err
	}
	if usesCollections || len(d.Invocations) > 0 {
		c.program.Semantics = executor.CollectionSemanticVersion
		m.Compiler = executor.CollectionCompilerVersion
	}
	if len(d.Supervises) > 0 {
		m.Supervises = map[string]executor.SupervisionDeclaration{}
		for _, name := range keys(d.Supervises) {
			v := d.Supervises[name]
			if err := schema.CheckIdentifier(name); err != nil {
				return Artifact{}, fmt.Errorf("supervision: %w", err)
			}
			if v.Worker == "" || v.Obligation == "" {
				return Artifact{}, fmt.Errorf("supervision %q: missing worker or obligation", name)
			}
			ops := slices.Clone(v.Operations)
			slices.Sort(ops)
			if len(ops) == 0 {
				ops = nil
			}
			m.Supervises[name] = executor.SupervisionDeclaration{Worker: v.Worker, Obligation: v.Obligation, Operations: ops}
		}
		c.program.Semantics = executor.SupervisionSemanticVersion
		m.Compiler = executor.SupervisionCompilerVersion
	}
	if d.FollowGenerations {
		c.follow = true
		c.program.Semantics = executor.GenerationSemanticVersion
		m.Compiler = executor.GenerationCompilerVersion
	}
	if len(d.Admissions) > 0 || len(d.DynamicInvocations) > 0 {
		// AdmissionSemanticVersion extends GenerationSemanticVersion.
		c.program.Semantics = executor.AdmissionSemanticVersion
		m.Compiler = executor.AdmissionCompilerVersion
		admissions := slices.Clone(d.Admissions)
		slices.Sort(admissions)
		for i, name := range admissions {
			if err := schema.CheckIdentifier(name); err != nil || i > 0 && admissions[i-1] == name {
				return Artifact{}, fmt.Errorf("admission %q: invalid or repeated", name)
			}
		}
		if len(admissions) > 0 {
			m.Admissions = admissions
		}
		for _, name := range keys(d.DynamicInvocations) {
			if err := schema.CheckIdentifier(name); err != nil {
				return Artifact{}, err
			}
			if _, clash := d.Invocations[name]; clash {
				return Artifact{}, fmt.Errorf("invocation %q declared twice", name)
			}
			b := d.DynamicInvocations[name]
			input, err := b.Input.Retain()
			if err != nil {
				return Artifact{}, err
			}
			output, err := b.Output.Retain()
			if err != nil {
				return Artifact{}, err
			}
			if m.Invocations == nil {
				m.Invocations = map[string]executor.InvocationDeclaration{}
			}
			m.Invocations[name] = executor.InvocationDeclaration{Dynamic: true, Input: input, Output: output}
		}
	}
	usesTimers, timesCalls, err := definitionHasTimers(d)
	if err != nil {
		return Artifact{}, err
	}
	if usesTimers {
		if len(d.Invocations) > 0 || len(d.DynamicInvocations) > 0 || len(d.Admissions) > 0 {
			return Artifact{}, fmt.Errorf("Sleep, ReceiveWithin, AwaitWithin, Matching and Token cannot be used in a definition with invocations or admissions: stores with sub-agents do not support timers yet")
		}
		// TimedSemanticVersion extends GenerationSemanticVersion.
		c.program.Semantics = executor.TimedSemanticVersion
		m.Compiler = executor.TimedCompilerVersion
		if timesCalls {
			// CallTimerSemanticVersion extends TimedSemanticVersion.
			c.program.Semantics = executor.CallTimerSemanticVersion
			m.Compiler = executor.CallTimerCompilerVersion
		}
	}
	if len(d.Collections) > 0 {
		m.Collections = map[string]schema.Field{}
	}
	for _, name := range keys(d.Collections) {
		if err := schema.CheckIdentifier(name); err != nil {
			return Artifact{}, err
		}
		f, err := d.Collections[name].Retain()
		if err != nil || f.Kind != "list" {
			return Artifact{}, fmt.Errorf("collection %q: invalid list declaration: %v", name, err)
		}
		if _, ok := d.Inputs[name]; ok {
			return Artifact{}, fmt.Errorf("collection duplicates input %q", name)
		}
		m.Collections[name] = f
		if _, ok := d.Values[name]; !ok {
			if err := c.append(executor.Instruction{Op: "set", Dst: name, A: executor.Lit(schema.List())}, "collection:"+name); err != nil {
				return Artifact{}, err
			}
		}
	}
	for _, name := range keys(d.Values) {
		if err := schema.CheckIdentifier(name); err != nil {
			return Artifact{}, fmt.Errorf("value: %w", err)
		}
		if _, exists := d.Inputs[name]; exists {
			return Artifact{}, fmt.Errorf("value %q duplicates input", name)
		}
		if err := c.append(executor.Instruction{Op: "set", Dst: name, A: executor.Lit(d.Values[name])}, "value:"+name); err != nil {
			return Artifact{}, err
		}
	}
	if err = c.expand(d.Steps, "steps", nil, 0); err != nil {
		return Artifact{}, err
	}
	for pc, label := range c.jumps {
		target, ok := c.labels[label]
		if !ok {
			return Artifact{}, c.err(pc, "missing label %q: a Goto reaches a Label in its own step list or in one around it", label)
		}
		if target <= pc {
			return Artifact{}, c.err(pc, "unbounded backward branch to %q: a Goto can only go to a later Label. Use Repeat or ForEach to repeat steps", label)
		}
		if target >= len(c.program.Code) {
			return Artifact{}, c.err(pc, "label %q has no step after it. Add one, such as Success or Failure", label)
		}
		c.program.Code[pc].Target = target
	}
	if err = c.validate(); err != nil {
		return Artifact{}, err
	}
	if err = c.checkMatching(); err != nil {
		return Artifact{}, err
	}
	if err = c.checkInvocationHandles(); err != nil {
		return Artifact{}, err
	}
	raw, id, err := executor.EncodeProgram(c.program)
	if err != nil {
		return Artifact{}, err
	}
	if len(raw) > executor.DefaultLimits().MaxProgramBytes {
		return Artifact{}, fmt.Errorf("compiled artifact byte limit")
	}
	return Artifact{id: id, raw: string(raw), catalogue: catalogue}, nil
}
func keys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
func (c *compiler) err(pc int, format string, args ...any) error {
	return withSource(fmt.Errorf("%s: %s", c.program.Author.Positions[pc], fmt.Sprintf(format, args...)), c.sources[pc])
}
func (c *compiler) append(in executor.Instruction, name string) error {
	if len(c.program.Code) >= MaxInstructions {
		return fmt.Errorf("instruction limit: the program has more than %d instructions after Repeat is unrolled. Use ForEach over a list, or a smaller Repeat", MaxInstructions)
	}
	c.program.Code = append(c.program.Code, in)
	c.program.Author.Positions = append(c.program.Author.Positions, name)
	c.sources = append(c.sources, c.building)
	return nil
}
func (c *compiler) expand(steps []Step, path string, scopes []map[string]string, depth int) (err error) {
	outer := c.building
	defer func() {
		err = withSource(err, c.building)
		c.building = outer
	}()
	if depth > MaxNesting {
		return fmt.Errorf("nesting limit: steps are nested more than %d deep", MaxNesting)
	}
	local := map[string]string{}
	for _, s := range steps {
		if s.kind == "label" {
			c.building = s.callers
			if err := schema.CheckIdentifier(s.name); err != nil {
				return fmt.Errorf("%s label: %w", path, err)
			}
			if s.name == "" || local[s.name] != "" {
				return fmt.Errorf("%s: duplicate or empty label %q", path, s.name)
			}
			local[s.name] = path + ":" + s.name
		}
	}
	scopes = append(slices.Clone(scopes), local)
	c.building = outer
	for i, s := range steps {
		c.building = s.callers
		c.visits++
		if c.visits > MaxInstructions*10 {
			return fmt.Errorf("author expansion limit")
		}
		name := fmt.Sprintf("%s/%d:%s", path, i, s.kind)
		if err := checkStepIdentifiers(s); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if s.matching != nil && s.kind != "receive" && s.kind != "receive-within" {
			return fmt.Errorf("%s: only Receive and ReceiveWithin can use Matching", name)
		}
		if s.hasSent && s.kind != "await-within" {
			return fmt.Errorf("%s: only AwaitWithin can use Sent", name)
		}
		switch s.kind {
		case "receive-within", "await-within":
			if err := c.waitWithin(s, name, scopes, depth); err != nil {
				return err
			}
		case "label":
			c.labels[local[s.name]] = len(c.program.Code)
		case "goto":
			label := s.name
			for j := len(scopes) - 1; j >= 0; j-- {
				if resolved := scopes[j][s.name]; resolved != "" {
					label = resolved
					break
				}
			}
			c.jumps[len(c.program.Code)] = label
			if err := c.append(executor.Instruction{Op: "jump"}, name+":"+s.name); err != nil {
				return err
			}
		case "repeat":
			if s.count < 0 {
				return fmt.Errorf("%s: negative repeat", name)
			}
			if s.count > MaxInstructions {
				return fmt.Errorf("%s: repeat limit", name)
			}
			for n := 0; n < s.count; n++ {
				c.visits++
				if c.visits > MaxInstructions*10 {
					return fmt.Errorf("author expansion limit")
				}
				if err := c.expand(s.yes, fmt.Sprintf("%s/%d", name, n), scopes, depth+1); err != nil {
					return err
				}
			}
		case "foreach":
			start := len(c.program.Code)
			if err := c.append(executor.Instruction{Op: "foreach", A: s.a.operand}, name); err != nil {
				return err
			}
			if err := c.append(executor.Instruction{Op: "next", Target: start, Bind: maps.Clone(s.bindings)}, name+"/next"); err != nil {
				return err
			}
			if err := c.expand(s.yes, name+"/body", scopes, depth+1); err != nil {
				return err
			}
			if err := c.append(executor.Instruction{Op: "loop", Target: start}, name+"/loop"); err != nil {
				return err
			}
			c.program.Code[start].Otherwise = len(c.program.Code)
		case "if":
			pc := len(c.program.Code)
			if err := c.append(executor.Instruction{Op: "branch", A: s.a.operand, B: s.b.operand, Target: pc + 1}, name); err != nil {
				return err
			}
			if err := c.expand(s.yes, name+"/then", scopes, depth+1); err != nil {
				return err
			}
			jump := -1
			if c.reachesBoundary(pc+1, len(c.program.Code)) {
				jump = len(c.program.Code)
				if err := c.append(executor.Instruction{Op: "jump"}, name+"/join"); err != nil {
					return err
				}
			}
			c.program.Code[pc].Otherwise = len(c.program.Code)
			if err := c.expand(s.no, name+"/else", scopes, depth+1); err != nil {
				return err
			}
			if jump >= 0 {
				c.program.Code[jump].Target = len(c.program.Code)
			}
		default:
			if err := c.step(s, name); err != nil {
				return err
			}
		}
	}
	return nil
}
func operands(m map[string]Expr) map[string]executor.Operand {
	r := map[string]executor.Operand{}
	for k, v := range m {
		r[k] = v.operand
	}
	return r
}
func (c *compiler) step(s Step, name string) error {
	in := executor.Instruction{Op: s.kind, Dst: s.destination, A: s.a.operand, B: s.b.operand}
	pc := len(c.program.Code)
	switch s.kind {
	case "set", "add":
	case "append":
		f, ok := c.program.Author.Collections[s.destination]
		if !ok {
			return fmt.Errorf("%s: append needs declared collection %q; %s", name, s.destination, undeclared(s.destination, keys(c.program.Author.Collections)))
		}
		in.Updates = operands(s.values)
		c.records[pc] = f.Element
	case "end":
		in.Outcome = s.name
	case "token":
	case "sleep":
		c.sleep(&in, s.a.operand)
	case "send", "receive":
		p, ok := c.program.Author.Ports[s.declaration]
		if !ok {
			return fmt.Errorf("%s: unknown port %q; %s", name, s.declaration, undeclared(s.declaration, keys(c.program.Author.Ports)))
		}
		if s.kind == "send" {
			p.SendUsed = true
			c.program.Author.Ports[s.declaration] = p
			if p.Local {
				return fmt.Errorf("%s: cannot send on local input port", name)
			}
			generation := executor.Lit(executor.Int(1))
			if s.generation {
				if !c.supervises(p.Peer) && !c.follow {
					return fmt.Errorf("%s: SendTo needs a supervised peer or FollowGenerations, not %q", name, p.Peer)
				}
				generation = s.a.operand
			}
			in.Op = "emit"
			in.Effect = &executor.Effect{Kind: "message", Target: executor.Lit(executor.Text(p.Peer)), Generation: generation, Obligation: executor.Lit(executor.Text(p.Obligation)), Payload: operands(s.values)}
			c.records[pc] = p.Send.Record
		} else {
			p.ReceiveUsed = true
			c.program.Author.Ports[s.declaration] = p
			kind, provenance := "message", "ordinary-message"
			if p.Local {
				kind, provenance = "input", "local-input"
			}
			in.Op = "receive"
			generation := executor.Lit(executor.Int(1))
			if c.follow && !p.Local {
				// A1: an omitted generation matches any generation of the peer.
				generation = executor.Operand{}
			}
			if _, ok := s.bindings[SourceGeneration]; ok && (!c.follow || p.Local) {
				return fmt.Errorf("%s: binding %s needs FollowGenerations and a peer port", name, SourceGeneration)
			}
			in.Match = &executor.Match{Kind: kind, Provenance: provenance, Source: executor.Lit(executor.Text(p.Peer)), Generation: generation, Obligation: executor.Lit(executor.Text(p.Obligation)), Operation: executor.Lit(executor.Text(""))}
			in.Bind = maps.Clone(s.bindings)
			if s.matching != nil {
				in.Where = operands(s.matching)
			}
			c.records[pc] = p.Receive.Record
			c.program.Author.Receives[pc] = p.Receive
		}
	case "await-terminal", "request-lifecycle", "await-lifecycle":
		d, ok := c.program.Author.Supervises[s.declaration]
		if !ok {
			return fmt.Errorf("%s: unknown supervision %q; %s", name, s.declaration, undeclared(s.declaration, keys(c.program.Author.Supervises)))
		}
		worker, obligation := executor.Lit(executor.Text(d.Worker)), executor.Lit(executor.Text(d.Obligation))
		switch s.kind {
		case "await-terminal":
			record := NewTerminalRecord()
			retained, err := record.Retain()
			if err != nil {
				return err
			}
			in.Op = "receive"
			in.Match = &executor.Match{Kind: "terminal", Provenance: "runtime-terminal", Source: worker, Generation: s.a.operand, Obligation: obligation, Operation: executor.Lit(executor.Text(""))}
			in.Bind = maps.Clone(s.bindings)
			c.records[pc] = record
			c.program.Author.Receives[pc] = retained
		case "request-lifecycle":
			if s.destination == "" {
				return fmt.Errorf("%s: lifecycle request requires name", name)
			}
			if !slices.Contains(d.Operations, s.name) {
				return fmt.Errorf("%s: supervision %q does not declare %q", name, s.declaration, s.name)
			}
			in.Op = "emit"
			in.Effect = &executor.Effect{Kind: "lifecycle", Target: worker, Generation: s.a.operand, Obligation: obligation,
				Payload: map[string]executor.Operand{"operation": executor.Lit(executor.Text(s.name)), "revision": executor.Lit(executor.Int(1))}}
			in.Updates = operands(s.updates)
			c.records[pc] = schema.Record{"operation": {Kind: "string", MaxBytes: 16}, "revision": {Kind: "int"}}
			c.requests[pc] = "lifecycle:" + s.declaration
		default:
			record := NewLifecycleRecord()
			retained, err := record.Retain()
			if err != nil {
				return err
			}
			in.Op = "receive"
			in.Match = &executor.Match{Kind: "lifecycle", Provenance: "runtime-lifecycle", Source: worker, Generation: s.a.operand, Obligation: obligation, Operation: executor.Ref(s.request)}
			in.Bind = maps.Clone(s.bindings)
			c.records[pc] = record
			c.program.Author.Receives[pc] = retained
			c.await[pc] = "lifecycle:" + s.declaration
		}
	case "invoke", "await-invocation":
		e, ok := c.program.Author.Invocations[s.declaration]
		if !ok {
			return fmt.Errorf("%s: unknown invocation %q; %s", name, s.declaration, undeclared(s.declaration, keys(c.program.Author.Invocations)))
		}
		if e.Dynamic != s.generation {
			return fmt.Errorf("%s: invocation %q needs InvokeTemplate and AwaitTemplate exactly when declared dynamic", name, s.declaration)
		}
		target := executor.Lit(executor.Text(e.TemplateID))
		if e.Dynamic {
			if s.a.operand.Literal != nil {
				return fmt.Errorf("%s: a dynamic invocation names its template by a value", name)
			}
			target = s.a.operand
		}
		if s.kind == "invoke" {
			in.Op = "emit"
			in.Effect = &executor.Effect{Kind: "invocation", Target: target, Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text(s.declaration)), Payload: operands(s.values)}
			in.Updates = operands(s.updates)
			c.records[pc] = e.Input.Record
			c.requests[pc] = "invocation:" + s.declaration
		} else {
			in.Op = "receive"
			in.Match = &executor.Match{Kind: "invocation", Provenance: "runtime-invocation", Source: target, Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text(s.declaration)), Operation: executor.Ref(s.request)}
			in.Bind = maps.Clone(s.bindings)
			record := executor.InvocationOutcomeRecord(e.Output.Record)
			retained, err := record.Retain()
			if err != nil {
				return err
			}
			c.records[pc] = record
			c.program.Author.Receives[pc] = retained
			c.await[pc] = "invocation:" + s.declaration
		}
	case "admit", "await-admission":
		if !slices.Contains(c.program.Author.Admissions, s.declaration) {
			return fmt.Errorf("%s: undeclared admission %q; %s", name, s.declaration, undeclared(s.declaration, c.program.Author.Admissions))
		}
		obligation := executor.Lit(executor.Text(s.declaration))
		if s.kind == "admit" {
			if s.destination == "" {
				return fmt.Errorf("%s: admit requires a request name", name)
			}
			in.Op = "emit"
			in.Effect = &executor.Effect{Kind: "admission", Target: executor.Lit(executor.Text(executor.AdmissionTarget)), Generation: executor.Lit(executor.Int(1)), Obligation: obligation, Payload: operands(s.values)}
			c.records[pc] = admissionPayload
			c.requests[pc] = "admission:" + s.declaration
		} else {
			in.Op = "receive"
			in.Match = &executor.Match{Kind: "admission", Provenance: "runtime-admission", Source: executor.Lit(executor.Text(executor.AdmissionTarget)), Generation: executor.Lit(executor.Int(1)), Obligation: obligation, Operation: executor.Ref(s.request)}
			in.Bind = maps.Clone(s.bindings)
			record := NewAdmissionRecord()
			retained, err := record.Retain()
			if err != nil {
				return err
			}
			c.records[pc] = record
			c.program.Author.Receives[pc] = retained
			c.await[pc] = "admission:" + s.declaration
		}
	case "request", "await":
		e, ok := c.program.Author.Effects[s.declaration]
		if !ok {
			if _, swapped := c.program.Author.Effects[s.request]; swapped && s.kind == "await" {
				return fmt.Errorf("%s: unsupported effect %q: Await takes the effect first and then the request, so this is Await(%q, %q, ...)", name, s.declaration, s.request, s.declaration)
			}
			if _, swapped := c.program.Author.Effects[s.destination]; swapped && s.kind == "request" {
				return fmt.Errorf("%s: unsupported effect %q: Request takes the request first and then the effect, so this is Request(%q, %q, ...)", name, s.declaration, s.declaration, s.destination)
			}
			return fmt.Errorf("%s: unsupported effect %q; %s", name, s.declaration, undeclared(s.declaration, keys(c.program.Author.Effects)))
		}
		if s.kind == "request" {
			if s.destination == "" {
				return fmt.Errorf("%s: request requires name: the first argument is the variable that Await reads", name)
			}
			in.Op = "emit"
			in.Effect = &executor.Effect{Kind: "adapter", Target: executor.Lit(executor.Text(e.Capability)), Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text(s.declaration)), Payload: operands(s.values)}
			in.Updates = operands(s.updates)
			c.records[pc] = e.Input.Record
			c.requests[pc] = s.declaration
		} else {
			in.Op = "receive"
			in.Match = &executor.Match{Kind: "adapter", Provenance: "runtime-adapter", Source: executor.Lit(executor.Text(e.Capability)), Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text(s.declaration)), Operation: executor.Ref(s.request)}
			in.Bind = maps.Clone(s.bindings)
			result, err := schema.ResultRecord(e.Output.Record)
			if err != nil {
				return err
			}
			retained, err := result.Retain()
			if err != nil {
				return err
			}
			c.records[pc] = result
			c.program.Author.Receives[pc] = retained
			c.await[pc] = s.declaration
		}
	default:
		return fmt.Errorf("%s: unsupported step", name)
	}
	return c.append(in, name+":"+s.declaration+s.destination)
}

// validate computes definite assignment over the forward-only control-flow graph.
// At joins a value is available only when every reachable predecessor defines it.
func (c *compiler) validate() error {
	if len(c.program.Code) == 0 {
		return fmt.Errorf("missing terminal step: the definition has no steps. End every path with Success or Failure")
	}
	incoming := make([]map[string]string, len(c.program.Code))
	incoming[0] = map[string]string{}
	// A known-empty loop still needs type checking and collection annotations
	// in its lowered body. Only executable paths contribute string constraints.
	executable := make([]bool, len(c.program.Code))
	executable[0] = true
	consts := make([]map[string]schema.Value, len(c.program.Code))
	consts[0] = map[string]schema.Value{}
	declFields := make([]map[string]stringBounds, len(c.program.Code))
	declFields[0] = map[string]stringBounds{}
	guards := make([]map[guardKey]bool, len(c.program.Code))
	guards[0] = map[guardKey]bool{}
	immutableGuards := c.immutableBoolGuards()
	rowGuards := c.singleRowBoolBindings()
	loopSnapshots := map[int][]map[string]schema.Value{}
	c.loopEmptiness = map[int]bool{}
	immutableStrings := c.immutableStringInputs()
	types := map[string]string{}
	for name, f := range c.program.Author.Inputs.Record {
		incoming[0][name] = c.kind(f)
		types[name] = c.kind(f)
		if f.Kind == "string" {
			declFields[0][name] = stringBounds{{}: f}
		}
	}
	for pc, in := range c.program.Code {
		state := incoming[pc]
		if state == nil {
			continue
		}
		cstate := consts[pc]
		fstate := declFields[pc]
		var currentGuard boolGuard
		for key, value := range guards[pc] {
			if currentGuard.key.name == "" || key.name < currentGuard.key.name || key.name == currentGuard.key.name && (key.literal < currentGuard.key.literal || key.literal == currentGuard.key.literal && !key.stringEquality && currentGuard.key.stringEquality) {
				currentGuard = boolGuard{key: key, value: value}
			}
		}
		next := maps.Clone(state)
		nextConst := maps.Clone(cstate)
		nextField := maps.Clone(fstate)
		evalConst := func(m map[string]schema.Value, o executor.Operand) (schema.Value, bool) {
			if (o.Ref == "") == (o.Literal == nil) {
				return schema.Value{}, false
			}
			var v schema.Value
			if o.Literal != nil {
				if !o.Literal.Valid() {
					return schema.Value{}, false
				}
				v = o.Literal.Clone()
			} else {
				var ok bool
				v, ok = m[o.Ref]
				if !ok {
					return schema.Value{}, false
				}
				v = v.Clone()
			}
			if o.Offset != nil {
				if v.Kind != "int" {
					return schema.Value{}, false
				}
				b := *o.Offset
				a := v.Number
				if (b > 0 && a+b < a) || (b < 0 && a+b > a) {
					return schema.Value{}, false
				}
				v.Number += b
			}
			return v, true
		}
		checkOperand := func(mConst map[string]schema.Value, mField map[string]stringBounds, o executor.Operand, want schema.Field) error {
			if !executable[pc] && want.Kind == "string" {
				return nil
			}
			if v, ok := evalConst(mConst, o); ok {
				return want.Validate(v)
			}
			if o.Ref != "" && o.Offset == nil && want.Kind == "string" && !mField[o.Ref].fits(want) {
				return fmt.Errorf("source string schema exceeds destination bound or enum: %s", tooWide(mField[o.Ref], want))
			}
			return nil
		}
		assignMeta := func(dst string, o executor.Operand) {
			delete(nextField, dst)
			if v, ok := evalConst(cstate, o); ok {
				nextConst[dst] = v
				if v.Kind == "string" {
					nextField[dst] = literalStringBounds(v.Text, currentGuard)
				}
				return
			} else {
				delete(nextConst, dst)
			}
			if o.Ref != "" && o.Literal == nil && o.Offset == nil {
				if f, ok := fstate[o.Ref]; ok {
					nextField[dst] = f
				}
			}
		}
		read := func(o executor.Operand) (string, error) {
			if (o.Ref == "") == (o.Literal == nil) {
				return "", c.err(pc, "invalid expression")
			}
			var kind string
			if o.Ref != "" {
				kind = state[o.Ref]
				if kind == "" {
					return "", c.err(pc, "value %q is not definitely available: %s", o.Ref, c.unavailable(o.Ref))
				}
			} else {
				if !o.Literal.Valid() {
					return "", c.err(pc, "invalid literal")
				}
				kind = o.Literal.Kind
				if kind == "list" {
					f, ok := c.program.Author.Collections[in.Dst]
					if !ok {
						f, ok = c.fields[state[in.Dst]]
					}
					if !ok {
						return "", c.err(pc, "list literal requires declared collection or typed destination")
					}
					if err := f.Validate(*o.Literal); err != nil {
						return "", c.err(pc, "list literal: %v", err)
					}
					kind = c.kind(f)
				}
			}
			if o.Offset != nil && kind != "int" {
				return "", c.err(pc, "offset requires int, and %q has type %s", o.Ref, kindText(kind))
			}
			return kind, nil
		}
		readAs := func(o executor.Operand, f schema.Field) (string, error) {
			if o.Literal != nil && o.Literal.Kind == "list" && f.Kind == "list" {
				if o.Ref != "" || o.Offset != nil {
					return "", c.err(pc, "invalid list expression")
				}
				if err := f.Validate(*o.Literal); err != nil {
					return "", c.err(pc, "list literal: %v", err)
				}
				return c.kind(f), nil
			}
			kind, err := read(o)
			// Operation identities use the string wire schema. The invocation
			// provenance check follows them separately through data flow.
			if f.Kind == "string" && strings.HasPrefix(kind, "request:") {
				kind = "string"
			}
			return kind, err
		}
		// A generation operand must be a defined integer variable or literal.
		checkGeneration := func(o executor.Operand) error {
			kind, err := read(o)
			if err != nil {
				return err
			}
			if kind != "int" {
				return c.err(pc, "generation must be an integer, not %s", kind)
			}
			return nil
		}
		write := func(name, kind string) error {
			if name == "" {
				return c.err(pc, "empty value name")
			}
			base := func(s string) string {
				if strings.HasPrefix(s, "request:") {
					return "string"
				}
				return s
			}
			if old := types[name]; old != "" && base(old) != base(kind) {
				return c.err(pc, "value %q type changes from %s to %s. A variable keeps one type; use another name", name, kindText(old), kindText(kind))
			}
			types[name] = kind
			next[name] = kind
			return nil
		}
		switch in.Op {
		case "set", "add":
			kind, err := read(in.A)
			if err != nil {
				return err
			}
			if in.Op == "add" {
				other, err := read(in.B)
				if err != nil {
					return err
				}
				if kind != "int" || other != "int" {
					return c.err(pc, "add requires int, and this adds %s and %s", kindText(kind), kindText(other))
				}
				a, okA := evalConst(cstate, in.A)
				b, okB := evalConst(cstate, in.B)
				if okA && okB && a.Kind == "int" && b.Kind == "int" && !((b.Number > 0 && a.Number+b.Number < a.Number) || (b.Number < 0 && a.Number+b.Number > a.Number)) {
					nextConst[in.Dst] = schema.Int(a.Number + b.Number)
				} else {
					delete(nextConst, in.Dst)
				}
				delete(nextField, in.Dst)
			} else {
				if f, ok := c.program.Author.Collections[in.Dst]; ok {
					if err := checkOperand(cstate, fstate, in.A, f); err != nil {
						return c.err(pc, "collection %q: %v", in.Dst, err)
					}
				}
				assignMeta(in.Dst, in.A)
			}
			if f, ok := c.program.Author.Collections[in.Dst]; ok && kind != c.kind(f) {
				return c.err(pc, "collection assignment schema mismatch")
			}
			if f, ok := c.fields[kind]; ok {
				field := f
				c.program.Code[pc].Collection = &field
			}
			if err := write(in.Dst, kind); err != nil {
				return err
			}
		case "foreach":
			kind, err := read(in.A)
			if err != nil {
				return err
			}
			f, ok := c.fields[kind]
			if !ok {
				return c.err(pc, "foreach requires typed list, and this has type %s", kindText(kind))
			}
			field := f
			c.program.Code[pc].Collection = &field
			if snapshot, ok := evalConst(cstate, in.A); ok && snapshot.Kind == "list" {
				if rows, err := snapshot.Records(); err == nil {
					loopSnapshots[pc] = rows
					c.loopEmptiness[pc] = len(rows) == 0
				}
			}
			invariants := c.loopStringInvariants(pc, in.Otherwise, state, fstate)
			forgetWritten := func(name string) {
				delete(nextConst, name)
				if state[name] == "string" {
					if bound, ok := invariants[name]; ok {
						nextField[name] = bound
					} else {
						nextField[name] = stringBounds{{}: {Kind: "string", MaxBytes: schema.MaxStringBytes}}
					}
				} else {
					delete(nextField, name)
				}
			}
			for i := pc + 1; i < in.Otherwise && i < len(c.program.Code); i++ {
				bodyIn := c.program.Code[i]
				if bodyIn.Dst != "" {
					forgetWritten(bodyIn.Dst)
				}
				for _, dst := range bodyIn.Bind {
					forgetWritten(dst)
				}
				if bodyIn.Sent != "" {
					forgetWritten(bodyIn.Sent)
				}
				if bodyIn.Op == "emit" {
					for dst := range bodyIn.Updates {
						forgetWritten(dst)
					}
				}
			}
		case "next":
			f := c.program.Code[in.Target].Collection
			if f == nil {
				return c.err(pc, "missing loop schema")
			}
			seen := map[string]bool{}
			var rowBoolField, rowBoolName string
			for _, name := range keys(in.Bind) {
				if f.Element[name].Kind == "bool" && rowGuards[in.Bind[name]] {
					rowBoolField, rowBoolName = name, in.Bind[name]
					break
				}
			}
			for _, field := range keys(in.Bind) {
				name := in.Bind[field]
				bound, ok := f.Element[field]
				if !ok {
					return c.err(pc, "unknown or duplicate loop binding: the element has no field %q; %s", field, undeclared(field, keys(f.Element)))
				}
				if seen[name] {
					return c.err(pc, "unknown or duplicate loop binding: two fields are bound to %q", name)
				}
				seen[name] = true
				delete(nextConst, name)
				if bound.Kind == "string" {
					nextField[name] = stringBounds{{guard: currentGuard, row: true}: bound}
					if rows := loopSnapshots[in.Target]; len(rows) > 0 {
						alternatives := stringBounds{}
						for _, row := range rows {
							guard := currentGuard
							if rowBoolName != "" {
								guard = boolGuard{key: guardKey{name: rowBoolName}, value: row[rowBoolField].Flag}
							}
							for source, field := range literalStringBounds(row[field].Text, guard) {
								joinStringBound(alternatives, source, field)
							}
						}
						nextField[name] = alternatives
					}
				} else {
					delete(nextField, name)
				}
				if err := write(name, c.kind(bound)); err != nil {
					return err
				}
			}
		case "append":
			kind, err := read(executor.Ref(in.Dst))
			if err != nil {
				return err
			}
			f := c.program.Author.Collections[in.Dst]
			if kind != c.kind(f) {
				return c.err(pc, "append schema mismatch")
			}
			if len(in.Updates) != len(f.Element) {
				return c.err(pc, "append fields differ: %s", fieldsDiffer(f.Element, in.Updates))
			}
			for field, o := range in.Updates {
				want, ok := f.Element[field]
				if !ok {
					return c.err(pc, "unknown append field: %s", fieldsDiffer(f.Element, in.Updates))
				}
				got, err := readAs(o, want)
				if err != nil {
					return err
				}
				if got != c.kind(want) {
					return c.err(pc, "append field type mismatch: %q must be %s, and the value is %s", field, want.Kind, kindText(got))
				}
				if err := checkOperand(cstate, fstate, o, want); err != nil {
					return c.err(pc, "append field %q: %v", field, err)
				}
			}
			delete(nextConst, in.Dst)
		case "loop":
			// The body is analyzed with conservative loop-carried inputs. Its
			// exit accounts for a completed iteration separately from zero iterations.
		case "branch":
			expected := c.fields[state[in.B.Ref]]
			a, err := readAs(in.A, expected)
			if err != nil {
				return err
			}
			b, err := readAs(in.B, c.fields[a])
			if err != nil {
				return err
			}
			if a != b {
				return c.err(pc, "branch type mismatch: %s and %s%s", kindText(a), kindText(b), mismatchHint(in, a, b))
			}
		case "emit":
			if t := in.Effect.Target; in.Effect.Kind == "invocation" && t.Literal == nil {
				kind, err := read(t)
				if err != nil {
					return err
				}
				if kind != "string" {
					return c.err(pc, "template must be a string")
				}
			}
			if err := checkGeneration(in.Effect.Generation); err != nil {
				return err
			}
			record := c.records[pc]
			if len(record) != len(in.Effect.Payload) {
				return c.err(pc, "payload fields differ from schema: %s", fieldsDiffer(record, in.Effect.Payload))
			}
			for _, name := range keys(in.Effect.Payload) {
				o := in.Effect.Payload[name]
				f, ok := record[name]
				if !ok {
					return c.err(pc, "unknown payload field %q: %s", name, fieldsDiffer(record, in.Effect.Payload))
				}
				kind, err := readAs(o, f)
				if err != nil {
					return err
				}
				if kind != c.kind(f) {
					return c.err(pc, "payload %q expects %s, and the value is %s", name, f.Kind, kindText(kind))
				}
				if err = checkOperand(cstate, fstate, o, f); err != nil {
					return c.err(pc, "payload %q: %v", name, err)
				}
			}
			for _, name := range keys(in.Updates) {
				if name == in.Dst {
					return c.err(pc, "update conflicts with request %q: the step stores the request in that variable. Use another name", name)
				}
				kind, err := readAs(in.Updates[name], c.fields[state[name]])
				if err != nil {
					return err
				}
				if f, ok := c.program.Author.Collections[name]; ok && kind != c.kind(f) {
					return c.err(pc, "collection update schema mismatch")
				}
				if f, ok := c.program.Author.Collections[name]; ok {
					if err := checkOperand(cstate, fstate, in.Updates[name], f); err != nil {
						return c.err(pc, "update %q: %v", name, err)
					}
				}
				assignMeta(name, in.Updates[name])
				if err = write(name, kind); err != nil {
					return err
				}
			}
			if in.Dst != "" {
				delete(nextConst, in.Dst)
				delete(nextField, in.Dst)
				if err := write(in.Dst, "request:"+c.requests[pc]); err != nil {
					return err
				}
			}
		case "receive":
			if in.Within != nil {
				kind, err := read(*in.Within)
				if err != nil {
					return err
				}
				if kind != "int" {
					return c.err(pc, "a duration must be an integer number of milliseconds, not %s", kind)
				}
				if v, ok := evalConst(cstate, *in.Within); ok && (v.Number < 0 || v.Number > executor.MaxWait.Milliseconds()) {
					return c.err(pc, "duration of %d ms is outside 0 to 3650 days", v.Number)
				}
			}
			for _, field := range keys(in.Where) {
				o := in.Where[field]
				f, ok := c.records[pc][field]
				if !ok {
					return c.err(pc, "unknown field %q in Matching; %s", field, undeclared(field, keys(c.records[pc])))
				}
				kind, err := readAs(o, f)
				if err != nil {
					return err
				}
				if kind != c.kind(f) {
					return c.err(pc, "Matching %q expects %s, and the value is %s", field, f.Kind, kindText(kind))
				}
				if err = checkOperand(cstate, fstate, o, f); err != nil {
					return c.err(pc, "Matching %q: %v", field, err)
				}
			}
			if in.Match.Kind == "timer" {
				break // a sleep has no source, generation or bindings
			}
			if c.follow && in.Match.Kind == "message" && in.Match.Generation == (executor.Operand{}) {
				// Any generation: nothing to read.
			} else if err := checkGeneration(in.Match.Generation); err != nil {
				return err
			}
			if effect := c.await[pc]; effect != "" {
				kind, err := read(in.Match.Operation)
				if err != nil {
					return err
				}
				if kind != "request:"+effect && !(kind == "string" && strings.HasPrefix(effect, "invocation:")) {
					return c.err(pc, "await requires request for effect %q: %s", effect, notItsRequest(in.Match.Operation.Ref, kind))
				}
			}
			seen := map[string]bool{}
			for _, field := range keys(in.Bind) {
				name := in.Bind[field]
				f, ok := c.records[pc][field]
				if field == SourceGeneration && in.Match.Kind == "message" && c.follow {
					f, ok = schema.Field{Kind: "int"}, true
				}
				if !ok {
					return c.err(pc, "unknown binding field %q; %s", field, undeclared(field, keys(c.records[pc])))
				}
				if seen[name] {
					return c.err(pc, "duplicate binding %q: two fields are bound to one variable", name)
				}
				seen[name] = true
				delete(nextConst, name)
				if f.Kind == "string" {
					nextField[name] = stringBounds{{guard: currentGuard}: f}
					if in.Match.Kind == "adapter" && field != schema.ResultDisposition {
						// Invalid replies bind a typed default outside the success schema.
						valid := in.Bind[schema.ResultValid]
						onValid, onInvalid := currentGuard, currentGuard
						if immutableGuards[valid] || rowGuards[valid] {
							onValid, onInvalid = boolGuard{key: guardKey{name: valid}, value: true}, boolGuard{key: guardKey{name: valid}, value: false}
						}
						bound := literalStringBounds(schema.Default(f).Text, onInvalid)
						joinStringBound(bound, stringSource{guard: onValid}, f)
						nextField[name] = bound
					}
				} else {
					delete(nextField, name)
				}
				if err := write(name, c.kind(f)); err != nil {
					return err
				}
			}
		case "token":
			delete(nextConst, in.Dst)
			nextField[in.Dst] = stringBounds{{guard: currentGuard}: {Kind: "string", MaxBytes: TokenBytes}}
			if err := write(in.Dst, "string"); err != nil {
				return err
			}
		case "end":
			if in.Outcome == "succeeded" {
				for _, name := range keys(c.program.Author.Outputs.Record) {
					want := c.program.Author.Outputs.Record[name]
					if next[name] == "" {
						return c.err(pc, "output %q missing or wrong type: %s", name, c.unavailable(name))
					}
					if next[name] != c.kind(want) {
						return c.err(pc, "output %q missing or wrong type: it is declared %s, and the variable is %s", name, want.Kind, kindText(next[name]))
					}
					if err := checkOperand(nextConst, nextField, executor.Ref(name), want); err != nil {
						return c.err(pc, "output %q: %v", name, err)
					}
				}
			}
			continue
		}
		successors := []int{pc + 1}
		empty, knownLength := c.loopEmptiness[pc]
		if in.Op == "foreach" {
			// The lexical body still needs its collection annotations when
			// its snapshot is known empty.
			if !knownLength || empty {
				successors = append(successors, in.Otherwise)
			}
		}
		if in.Op == "loop" {
			successors = []int{c.program.Code[in.Target].Otherwise}
		}
		if in.Op == "jump" {
			successors = []int{in.Target}
		}
		if in.Op == "branch" {
			successors = []int{in.Target, in.Otherwise}
		}
		if in.Within != nil {
			successors = []int{pc + 1, in.Otherwise}
			if in.Match.Kind == "timer" {
				successors = []int{in.Otherwise}
			}
		}
		for edge, target := range successors {
			if target <= pc || target >= len(incoming) {
				return c.err(pc, "control requires later terminal step: a path goes on after this step and ends without Success or Failure. End every path with one of them")
			}
			edgeExecutable := executable[pc] && !(empty && target == pc+1)
			// Structural-only paths cannot contribute values at an executable join.
			if executable[target] && !edgeExecutable {
				continue
			}
			edgeFields := maps.Clone(nextField)
			edgeConst := nextConst
			edgeState := next
			if in.Within != nil && target == in.Otherwise {
				// A timeout binds nothing except whether the call was sent.
				edgeFields, edgeConst, edgeState = maps.Clone(fstate), cstate, state
				if in.Sent != "" {
					edgeState, edgeConst = maps.Clone(state), maps.Clone(cstate)
					next = edgeState
					if err := write(in.Sent, "bool"); err != nil {
						return err
					}
					delete(edgeConst, in.Sent)
					delete(edgeFields, in.Sent)
				}
			}
			if in.Op == "foreach" && target == in.Otherwise {
				// A zero-iteration path retains the incoming values.
				edgeFields = maps.Clone(fstate)
				edgeConst = cstate
			}
			edgeGuards := maps.Clone(guards[pc])
			// A row predicate is local to its current snapshot iteration. Any
			// control-flow edge leaving that loop drops the association.
			forget := map[string]bool{}
			for start, loop := range c.program.Code {
				if loop.Op == "foreach" && pc > start && pc < loop.Otherwise && target >= loop.Otherwise {
					for pos := start + 1; pos < loop.Otherwise; pos++ {
						for _, name := range c.program.Code[pos].Bind {
							forget[name] = true
						}
					}
				}
			}
			if len(forget) > 0 {
				for key := range edgeGuards {
					if forget[key.name] {
						delete(edgeGuards, key)
					}
				}
				for name, bound := range edgeFields {
					edgeFields[name] = bound.forget(forget)
				}
			}
			if in.Op == "branch" {
				if name, lit, ok := comparedLiteral(in, "bool"); ok && (immutableGuards[name] || rowGuards[name]) {
					guard := boolGuard{key: guardKey{name: name}, value: (edge == 0) == lit.Flag}
					edgeGuards[guard.key] = guard.value
					for variable, bound := range edgeFields {
						edgeFields[variable] = bound.under(guard)
					}
				}
				if name, lit, ok := comparedLiteral(in, "string"); ok {
					if immutableStrings[name] {
						guard := boolGuard{key: guardKey{name: name, literal: lit.Text, stringEquality: true}, value: edge == 0}
						edgeGuards[guard.key] = guard.value
						for variable, bound := range edgeFields {
							edgeFields[variable] = bound.under(guard)
						}
					}
					if edge == 0 && edgeFields[name].mayEqual(lit) {
						edgeFields[name] = literalStringBounds(lit.Text, currentGuard)
					}
				}
			}
			if incoming[target] == nil || edgeExecutable && !executable[target] {
				executable[target] = edgeExecutable
				incoming[target] = maps.Clone(edgeState)
				consts[target] = maps.Clone(edgeConst)
				declFields[target] = edgeFields
				guards[target] = edgeGuards
			} else {
				for name, kind := range incoming[target] {
					if edgeState[name] != kind {
						delete(incoming[target], name)
					}
				}
				for name, val := range consts[target] {
					if nv, ok := edgeConst[name]; !ok || !val.Equal(nv) {
						delete(consts[target], name)
					}
				}
				for name, bound := range edgeFields {
					joined := maps.Clone(declFields[target][name])
					if joined == nil {
						joined = stringBounds{}
					}
					for source, field := range bound {
						joinStringBound(joined, source, field)
					}
					declFields[target][name] = joined
				}
				for name, value := range guards[target] {
					if other, ok := edgeGuards[name]; !ok || value != other {
						delete(guards[target], name)
					}
				}
			}
		}
	}
	return nil
}

// reachesBoundary asks whether the lexical body can continue at its end. A
// trailing label can reach that boundary even when the last emitted instruction
// is a jump or terminal. Nested bodies are fully lowered before this traversal;
// unresolved labels outside the body are exits, not lexical fallthrough.
func (c *compiler) reachesBoundary(start, end int) bool {
	pending := []int{start}
	seen := map[int]bool{}
	for len(pending) > 0 {
		pc := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if pc == end {
			return true
		}
		if pc < start || pc > end || seen[pc] {
			continue
		}
		seen[pc] = true
		in := c.program.Code[pc]
		switch in.Op {
		case "end":
		case "jump":
			target := in.Target
			if label, ok := c.jumps[pc]; ok {
				var exists bool
				target, exists = c.labels[label]
				if !exists {
					continue
				}
			}
			pending = append(pending, target)
		case "branch":
			pending = append(pending, in.Target, in.Otherwise)
		default:
			pending = append(pending, pc+1)
			if in.Within != nil {
				pending = append(pending, in.Otherwise)
			}
		}
	}
	return false
}

func (c *compiler) kind(f schema.Field) string {
	if f.Kind != "list" {
		return f.Kind
	}
	retained, _ := (schema.Record{"value": f}).Retain()
	key := "list:" + retained.ID
	c.fields[key] = f
	return key
}
func definitionHasCollections(d Definition) (bool, error) {
	if len(d.Collections) > 0 || d.Inputs.HasCollections() || d.Outputs.HasCollections() {
		return true, nil
	}
	for _, v := range d.Values {
		if v.Kind == "list" {
			return true, nil
		}
	}
	for _, e := range d.Effects {
		if e.Input.HasCollections() || e.Output.HasCollections() {
			return true, nil
		}
	}
	for _, p := range d.Ports {
		if p.Send.HasCollections() || p.Receive.HasCollections() {
			return true, nil
		}
	}
	visits := 0
	var walk func([]Step, int) (bool, error)
	walk = func(steps []Step, depth int) (bool, error) {
		if depth > MaxNesting {
			return false, fmt.Errorf("nesting limit: steps are nested more than %d deep", MaxNesting)
		}
		for _, s := range steps {
			visits++
			if visits > MaxInstructions*10 {
				return false, fmt.Errorf("author expansion limit")
			}
			if s.kind == "append" || s.kind == "foreach" || s.a.operand.Literal != nil && s.a.operand.Literal.Kind == "list" {
				return true, nil
			}
			for _, body := range [][]Step{s.yes, s.no} {
				found, err := walk(body, depth+1)
				if err != nil || found {
					return found, err
				}
			}
		}
		return false, nil
	}
	return walk(d.Steps, 0)
}

func (c *compiler) supervises(worker string) bool {
	for _, d := range c.program.Author.Supervises {
		if d.Worker == worker {
			return true
		}
	}
	return false
}
