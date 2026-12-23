package executor

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"unicode/utf8"

	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

const AuthorSemanticVersion = "alan/1e/v1"
const AuthorCompilerVersion = "alan/author/v1"
const CollectionSemanticVersion = "alan/1g/v1"
const CollectionCompilerVersion = "alan/author/v2"

// SupervisionSemanticVersion is CollectionSemanticVersion plus declared
// supervision: terminal waits, lifecycle requests and sends to a later
// generation of a declared worker. Programs without a supervision
// declaration never use it.
const SupervisionSemanticVersion = "alan/1h/v1"
const SupervisionCompilerVersion = "alan/author/v3"

// GenerationSemanticVersion is SupervisionSemanticVersion plus
// generation-following ports (Phase 4G, decisions A1 and A2): a message
// receive with no generation operand admits and matches any generation of
// its declared peer and can bind that generation, and a send may name its
// target generation by a value, so a reply goes to the request's source
// generation. Supervision declarations are optional under it. It is a
// registry entry: never change what it accepts.
const GenerationSemanticVersion = "alan/1j/v1"
const GenerationCompilerVersion = "alan/author/v5"

// SourceGenerationBinding is the receive binding key for the matched
// message's source generation under GenerationSemanticVersion. It is not an
// identifier, so it cannot collide with a payload field.
const SourceGenerationBinding = "@generation"

// AdmissionSemanticVersion is GenerationSemanticVersion plus template
// admission (Phase 4F, the port of research's alan/1k/v1): a declared
// admission obligation may emit an "admission" intent carrying a template
// bundle and await its decision, and an invocation declared Dynamic may name
// its template by a value, such as an admitted template's ID. It is a
// registry entry: never change what it accepts.
const AdmissionSemanticVersion = "alan/1l/v1"
const AdmissionCompilerVersion = "alan/author/v7"

// TimedSemanticVersion is GenerationSemanticVersion plus timed waits: a
// receive may carry a duration (Instruction.Within) and continue at Otherwise
// when it passes, a receive may require field values (Instruction.Where), and
// the token instruction stores an identifier of the step. A program with it
// needs a timed store (formats 162-165, or 170-173 with releases). It is a registry entry: never change
// what it accepts.
const TimedSemanticVersion = "alan/1m/v1"
const TimedCompilerVersion = "alan/author/v8"

// CallTimerSemanticVersion is TimedSemanticVersion plus deadlines on adapter
// calls: a receive of an adapter result may carry a duration, and its timeout
// can store whether the call had been sent (Instruction.Sent). A program with
// it needs a call-deadline store (formats 170-173). It is a registry entry:
// never change what it accepts.
const CallTimerSemanticVersion = "alan/1n/v1"
const CallTimerCompilerVersion = "alan/author/v9"

// AdmissionTarget is the fixed target of every admission intent and the
// source of every admission decision observation.
const AdmissionTarget = "template-admission"

// generationSemantics reports whether a semantics string includes the
// generation-following rules of GenerationSemanticVersion.
func generationSemantics(s string) bool {
	return s == GenerationSemanticVersion || s == AdmissionSemanticVersion || timedSemantics(s)
}

// supervisionProfile reports whether a semantics string includes the
// declared supervision rules of SupervisionSemanticVersion.
func supervisionProfile(s string) bool {
	return s == SupervisionSemanticVersion || generationSemantics(s)
}

// SupervisionDeclaration names one worker that a program supervises: the
// worker's subject, the obligation its terminal outcome is delivered on and
// the lifecycle operations the program may request for it.
type SupervisionDeclaration struct {
	Worker, Obligation string
	Operations         []string
}

// collectionProfile reports whether a semantics string includes the
// forward-only collection rules of CollectionSemanticVersion.
func collectionProfile(s string) bool {
	return s == CollectionSemanticVersion || s == SupervisionSemanticVersion || generationSemantics(s)
}

var supervisionOperations = map[string]bool{"Retry": true, "CancelRun": true, "RetireSubject": true}

// ProgramMetadata is immutable compiler evidence retained in the program bytes.
type ProgramMetadata struct {
	Compiler        string
	Invocations     map[string]InvocationDeclaration `json:",omitempty"`
	Name            string
	Inputs, Outputs recordschema.Retained
	Templates       map[string]string
	Positions       []string
	Labels          map[string]int
	Effects         map[string]EffectDeclaration
	Ports           map[string]PortDeclaration
	Collections     map[string]recordschema.Field `json:",omitempty"`
	Receives        map[int]recordschema.Retained
	Supervises      map[string]SupervisionDeclaration `json:",omitempty"`
	// Admissions lists the declared template-admission obligations (F1),
	// sorted. Only AdmissionSemanticVersion programs carry it.
	Admissions []string `json:",omitempty"`
}
type InvocationDeclaration struct {
	TemplateID    string
	Input, Output recordschema.Retained
	// Dynamic declares a site whose template is named by a value at run time
	// (AdmissionSemanticVersion only). TemplateID is then empty, and the
	// spawn must pass the Phase 4F authority rule (F4) against the spawning
	// run's ceiling.
	Dynamic bool `json:",omitempty"`
}
type EffectDeclaration struct {
	Capability    string
	Input, Output recordschema.Retained
}
type PortDeclaration struct {
	Peer, Obligation      string
	Send, Receive         recordschema.Retained
	Local                 bool
	SendUsed, ReceiveUsed bool
}

func supportedSemantics(s string) bool {
	return s == SemanticVersion || s == AuthorSemanticVersion || s == CollectionSemanticVersion || s == SupervisionSemanticVersion || s == GenerationSemanticVersion || s == AdmissionSemanticVersion || timedSemantics(s)
}
func validateMetadata(p Program) error {
	if p.Semantics == SemanticVersion {
		if p.Author != nil {
			return ErrVersion
		}
		return nil
	}
	m := p.Author
	if m == nil || p.Semantics == AuthorSemanticVersion && m.Compiler != AuthorCompilerVersion || p.Semantics == CollectionSemanticVersion && m.Compiler != CollectionCompilerVersion ||
		p.Semantics == SupervisionSemanticVersion && m.Compiler != SupervisionCompilerVersion ||
		p.Semantics == GenerationSemanticVersion && m.Compiler != GenerationCompilerVersion ||
		p.Semantics == AdmissionSemanticVersion && m.Compiler != AdmissionCompilerVersion ||
		p.Semantics == TimedSemanticVersion && m.Compiler != TimedCompilerVersion ||
		p.Semantics == CallTimerSemanticVersion && m.Compiler != CallTimerCompilerVersion {
		return ErrVersion
	}
	if len(m.Admissions) > 0 && p.Semantics != AdmissionSemanticVersion {
		return ErrVersion
	}
	for i, name := range m.Admissions {
		if recordschema.CheckIdentifier(name) != nil || i > 0 && m.Admissions[i-1] >= name {
			return fmt.Errorf("admission declarations not canonical")
		}
	}
	if p.Semantics == SupervisionSemanticVersion && len(m.Supervises) == 0 || len(m.Supervises) > 0 && !supervisionProfile(p.Semantics) {
		return ErrVersion
	}
	if err := validateSupervision(p); err != nil {
		return err
	}
	for name, f := range m.Collections {
		if !collectionProfile(p.Semantics) || recordschema.CheckIdentifier(name) != nil || f.Kind != "list" {
			return ErrVersion
		}
		if _, err := f.Retain(); err != nil {
			return err
		}
	}
	if !collectionProfile(p.Semantics) && metadataHasCollections(m) {
		return ErrVersion
	}
	if m.Name != "" {
		if err := recordschema.CheckIdentifier(m.Name); err != nil {
			return fmt.Errorf("definition name: %w", err)
		}
	}
	for name, value := range m.Templates {
		if err := recordschema.CheckIdentifier(name); err != nil {
			return fmt.Errorf("template name: %w", err)
		}
		if !utf8.ValidString(name) || !utf8.ValidString(value) {
			return fmt.Errorf("invalid UTF-8 template %q", name)
		}
	}
	if len(m.Positions) != len(p.Code) {
		return fmt.Errorf("author position map length")
	}
	for _, s := range []recordschema.Retained{m.Inputs, m.Outputs} {
		if err := s.Check(); err != nil {
			return err
		}
	}
	for name, e := range m.Invocations {
		if !collectionProfile(p.Semantics) || recordschema.CheckIdentifier(name) != nil || e.Dynamic && (p.Semantics != AdmissionSemanticVersion || e.TemplateID != "") || !e.Dynamic && !digestIdentity(e.TemplateID) {
			return ErrVersion
		}
		if err := e.Input.Check(); err != nil {
			return err
		}
		if err := e.Output.Check(); err != nil {
			return err
		}
	}
	for name, e := range m.Effects {
		for _, id := range []string{name, e.Capability} {
			if err := recordschema.CheckIdentifier(id); err != nil {
				return fmt.Errorf("effect: %w", err)
			}
		}
		if _, err := recordschema.ResultRecord(e.Output.Record); err != nil {
			return err
		}
		if name == "" || e.Capability == "" {
			return fmt.Errorf("invalid effect declaration")
		}
		for _, s := range []recordschema.Retained{e.Input, e.Output} {
			if err := s.Check(); err != nil {
				return err
			}
		}
	}
	for name, port := range m.Ports {
		for _, id := range []string{name, port.Peer, port.Obligation} {
			if err := recordschema.CheckIdentifier(id); err != nil {
				return fmt.Errorf("port: %w", err)
			}
		}
		if name == "" || port.Peer == "" || port.Obligation == "" {
			return fmt.Errorf("invalid port declaration")
		}
		for _, s := range []recordschema.Retained{port.Send, port.Receive} {
			if err := s.Check(); err != nil {
				return err
			}
		}
	}
	contracts := map[string]string{}
	sendContracts := map[string]string{}
	for _, port := range m.Ports {
		if port.ReceiveUsed {
			key := fmt.Sprintf("%t/%q/%q", port.Local, port.Peer, port.Obligation)
			if previous := contracts[key]; previous != "" && previous != port.Receive.ID {
				return fmt.Errorf("ambiguous receive contract")
			}
			contracts[key] = port.Receive.ID
		}
		if port.SendUsed {
			if port.Local {
				return fmt.Errorf("local port cannot send")
			}
			key := fmt.Sprintf("%q/%q", port.Peer, port.Obligation)
			if previous := sendContracts[key]; previous != "" && previous != port.Send.ID {
				return fmt.Errorf("ambiguous send contract")
			}
			sendContracts[key] = port.Send.ID
		}
	}
	for pc, in := range p.Code {
		if in.Op == "receive" {
			if _, ok := m.Receives[pc]; !ok {
				return fmt.Errorf("missing receive schema at %d", pc)
			}
		}
	}
	for pc, s := range m.Receives {
		if pc < 0 || pc >= len(p.Code) || p.Code[pc].Op != "receive" {
			return fmt.Errorf("invalid receive schema position")
		}
		if err := s.Check(); err != nil {
			return err
		}
	}
	return nil
}

func validateAuthorInitial(p Program, projection Projection) error {
	if p.Author == nil {
		return nil
	}
	if p.protocol {
		return nil // a protocol program declares no initial data; validateProjection bounds it
	}
	if projection.PC != 0 {
		return fmt.Errorf("author initial position must be zero")
	}
	return p.Author.Inputs.Record.Validate(projection.Data)
}
func validateAuthorOutput(p Program, data map[string]Value) error {
	if p.Author == nil {
		return nil
	}
	output := map[string]Value{}
	for name := range p.Author.Outputs.Record {
		v, ok := data[name]
		if !ok {
			return fmt.Errorf("missing output %q", name)
		}
		output[name] = v
	}
	return p.Author.Outputs.Record.Validate(output)
}
func validateAuthorIntent(p Program, intent Intent) error {
	if p.Author == nil {
		return nil
	}
	switch intent.Kind {
	case "adapter":
		effect, ok := p.Author.Effects[intent.Obligation]
		if !ok || effect.Capability != intent.Target || intent.Generation != 1 {
			return fmt.Errorf("undeclared adapter capability")
		}
		if err := effect.Input.Record.Validate(intent.Payload); err != nil {
			return fmt.Errorf("adapter input schema: %w", err)
		}
	case "invocation":
		inv, ok := p.Author.Invocations[intent.Obligation]
		if !ok || !inv.Dynamic && inv.TemplateID != intent.Target || inv.Dynamic && !digestIdentity(intent.Target) || intent.Generation != 1 {
			return fmt.Errorf("undeclared invocation template")
		}
		if err := inv.Input.Record.Validate(intent.Payload); err != nil {
			return fmt.Errorf("invocation input schema: %w", err)
		}
	case "admission":
		template, ok := intent.Payload["template"]
		if !slices.Contains(p.Author.Admissions, intent.Obligation) || intent.Target != AdmissionTarget || intent.Generation != 1 || len(intent.Payload) != 1 || !ok || template.Kind != "string" {
			return fmt.Errorf("undeclared template admission")
		}
	case "lifecycle":
		d, ok := supervisionFor(p, intent.Target, intent.Obligation)
		operation := intent.Payload["operation"]
		if !ok || operation.Kind != "string" || !slices.Contains(d.Operations, operation.Text) {
			return fmt.Errorf("undeclared lifecycle request")
		}
		if len(intent.Payload) != 2 || intent.Payload["revision"].Kind != "int" {
			return fmt.Errorf("lifecycle request payload")
		}
	case "message":
		var matched *PortDeclaration
		// A supervisor may address a later generation of its worker, and a
		// generation-following program any later generation of a declared
		// peer, such as a request's source generation (A2).
		laterGeneration := intent.Generation > 1 && (supervisionProfile(p.Semantics) && supervises(p, intent.Target) || generationSemantics(p.Semantics))
		for _, port := range p.Author.Ports {
			if port.SendUsed && !port.Local && port.Peer == intent.Target && port.Obligation == intent.Obligation && (intent.Generation == 1 || laterGeneration) {
				if matched != nil && matched.Send.ID != port.Send.ID {
					return fmt.Errorf("ambiguous send contract")
				}
				cp := port
				matched = &cp
			}
		}
		if matched == nil {
			return fmt.Errorf("undeclared message port")
		}
		if err := matched.Send.Record.Validate(intent.Payload); err != nil {
			return fmt.Errorf("message send schema: %w", err)
		}
	default:
		return fmt.Errorf("undeclared author intent kind %q", intent.Kind)
	}
	return nil
}
func authorAdmissionValid(p Program, d AdmissionDescriptor) bool {
	if !collectionProfile(p.Semantics) {
		for _, v := range d.Payload {
			if v.Kind == "list" || v.List != nil {
				return false
			}
		}
	}
	if p.Author == nil || d.Kind != "input" && d.Kind != "message" {
		return true
	}
	// A1: a generation-following program admits a message from any
	// generation of its declared peer. Only an open run can send, so this is
	// the peer's current generation at admission.
	follow := generationSemantics(p.Semantics) && d.Kind == "message"
	if d.Operation != "" && !p.protocol || d.Source.Generation != 1 && !(follow && d.Source.Generation > 1) {
		return false
	}
	for _, port := range p.Author.Ports {
		if port.ReceiveUsed && port.Local == (d.Kind == "input") && port.Peer == d.Source.Subject && port.Obligation == d.Obligation && port.Receive.Record.Validate(d.Payload) == nil {
			return true
		}
	}
	return false
}

// undeclaredInput reports whether d is an input under an obligation that the
// program's author metadata does not declare. A program without metadata
// declares nothing, so nothing can be said about its inputs.
func undeclaredInput(p Program, d AdmissionDescriptor) bool {
	if p.Author == nil || d.Kind != "input" {
		return false
	}
	for _, port := range p.Author.Ports {
		if port.ReceiveUsed && port.Local && port.Peer == d.Source.Subject && port.Obligation == d.Obligation {
			return false
		}
	}
	return true
}

func metadataHasCollections(m *ProgramMetadata) bool {
	if len(m.Collections) > 0 || m.Inputs.Record.HasCollections() || m.Outputs.Record.HasCollections() {
		return true
	}
	for _, e := range m.Effects {
		if e.Input.Record.HasCollections() || e.Output.Record.HasCollections() {
			return true
		}
	}
	for _, p := range m.Ports {
		if p.Send.Record.HasCollections() || p.Receive.Record.HasCollections() {
			return true
		}
	}
	for _, r := range m.Receives {
		if r.Record.HasCollections() {
			return true
		}
	}
	return false
}

func supervisionFor(p Program, worker, obligation string) (SupervisionDeclaration, bool) {
	if !supervisionProfile(p.Semantics) || p.Author == nil {
		return SupervisionDeclaration{}, false
	}
	for _, d := range p.Author.Supervises {
		if d.Worker == worker && d.Obligation == obligation {
			return d, true
		}
	}
	return SupervisionDeclaration{}, false
}

func supervises(p Program, worker string) bool {
	if p.Author == nil {
		return false
	}
	for _, d := range p.Author.Supervises {
		if d.Worker == worker {
			return true
		}
	}
	return false
}

// validateSupervision checks the declarations of a SupervisionSemanticVersion
// program and that every terminal wait, lifecycle request, lifecycle wait and
// later-generation send in its code matches one of them.
func validateSupervision(p Program) error {
	m := p.Author
	if len(m.Supervises) == 0 {
		return nil
	}
	workers := map[string]bool{}
	for name, d := range m.Supervises {
		for _, id := range []string{name, d.Worker, d.Obligation} {
			if err := recordschema.CheckIdentifier(id); err != nil {
				return fmt.Errorf("supervision: %w", err)
			}
		}
		if d.Worker == "local" || workers[d.Worker] {
			return fmt.Errorf("supervision %q: invalid or repeated worker", name)
		}
		workers[d.Worker] = true
		if !sort.StringsAreSorted(d.Operations) {
			return fmt.Errorf("supervision %q: operations not canonical", name)
		}
		for i, op := range d.Operations {
			if !supervisionOperations[op] || i > 0 && d.Operations[i-1] == op {
				return fmt.Errorf("supervision %q: invalid operation %q", name, op)
			}
		}
	}
	literal := func(o Operand) (string, bool) {
		if o.Ref != "" || o.Literal == nil || o.Literal.Kind != "string" || o.Offset != nil {
			return "", false
		}
		return o.Literal.Text, true
	}
	declared := func(source, obligation Operand) (SupervisionDeclaration, bool) {
		worker, ok1 := literal(source)
		ob, ok2 := literal(obligation)
		if !ok1 || !ok2 {
			return SupervisionDeclaration{}, false
		}
		return supervisionFor(p, worker, ob)
	}
	for pc, in := range p.Code {
		switch {
		case in.Op == "receive" && in.Match != nil && (in.Match.Kind == "terminal" || in.Match.Kind == "lifecycle"):
			if _, ok := declared(in.Match.Source, in.Match.Obligation); !ok {
				return fmt.Errorf("instruction %d: undeclared supervision wait", pc)
			}
		case in.Op == "emit" && in.Effect != nil && in.Effect.Kind == "lifecycle":
			d, ok := declared(in.Effect.Target, in.Effect.Obligation)
			op, lit := literal(in.Effect.Payload["operation"])
			if !ok || !lit || !slices.Contains(d.Operations, op) {
				return fmt.Errorf("instruction %d: undeclared lifecycle request", pc)
			}
		case in.Op == "emit" && in.Effect != nil && in.Effect.Kind == "message" && !reflect.DeepEqual(in.Effect.Generation, Lit(Int(1))) && !generationSemantics(p.Semantics):
			worker, ok := literal(in.Effect.Target)
			if !ok || !supervises(p, worker) {
				return fmt.Errorf("instruction %d: later-generation send to an undeclared worker", pc)
			}
		}
	}
	return nil
}
