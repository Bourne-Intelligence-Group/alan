package executor

import (
	"fmt"
	"unicode/utf8"

	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

const AuthorSemanticVersion = "alan/1e/v1"
const AuthorCompilerVersion = "alan/author/v1"
const CollectionSemanticVersion = "alan/1g/v1"
const CollectionCompilerVersion = "alan/author/v2"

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
}
type InvocationDeclaration struct {
	TemplateID    string
	Input, Output recordschema.Retained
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
	return s == SemanticVersion || s == AuthorSemanticVersion || s == CollectionSemanticVersion
}
func validateMetadata(p Program) error {
	if p.Semantics == SemanticVersion {
		if p.Author != nil {
			return ErrVersion
		}
		return nil
	}
	m := p.Author
	if m == nil || p.Semantics == AuthorSemanticVersion && m.Compiler != AuthorCompilerVersion || p.Semantics == CollectionSemanticVersion && m.Compiler != CollectionCompilerVersion {
		return ErrVersion
	}
	for name, f := range m.Collections {
		if p.Semantics != CollectionSemanticVersion || recordschema.CheckIdentifier(name) != nil || f.Kind != "list" {
			return ErrVersion
		}
		if _, err := f.Retain(); err != nil {
			return err
		}
	}
	if p.Semantics != CollectionSemanticVersion && metadataHasCollections(m) {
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
		if p.Semantics != CollectionSemanticVersion || recordschema.CheckIdentifier(name) != nil || !digestIdentity(e.TemplateID) {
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
		if !ok || inv.TemplateID != intent.Target || intent.Generation != 1 {
			return fmt.Errorf("undeclared invocation template")
		}
		if err := inv.Input.Record.Validate(intent.Payload); err != nil {
			return fmt.Errorf("invocation input schema: %w", err)
		}
	case "message":
		var matched *PortDeclaration
		for _, port := range p.Author.Ports {
			if port.SendUsed && !port.Local && port.Peer == intent.Target && port.Obligation == intent.Obligation && intent.Generation == 1 {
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
	if p.Semantics != CollectionSemanticVersion {
		for _, v := range d.Payload {
			if v.Kind == "list" || v.List != nil {
				return false
			}
		}
	}
	if p.Author == nil || d.Kind != "input" && d.Kind != "message" {
		return true
	}
	if d.Operation != "" || d.Source.Generation != 1 {
		return false
	}
	for _, port := range p.Author.Ports {
		if port.ReceiveUsed && port.Local == (d.Kind == "input") && port.Peer == d.Source.Subject && port.Obligation == d.Obligation && port.Receive.Record.Validate(d.Payload) == nil {
			return true
		}
	}
	return false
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
