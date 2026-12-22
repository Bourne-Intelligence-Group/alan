package executor

// Programs of protocol stores. The retained bytes are the canonical protocol
// document. The runtime executes a Program lowered from it, instruction for
// instruction, so that program counters and sequence numbers are the
// protocol's. The lowered form is never retained.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

// ProtocolProgram returns the artifact of a protocol program document for the
// Programs of a protocol store. It accepts only the canonical bytes of a
// well-formed program within the protocol's limits; any other document
// matches fs.ErrInvalid.
func ProtocolProgram(canonical []byte) (Artifact, error) {
	if _, err := lowerProtocolProgram(canonical); err != nil {
		return Artifact{}, invalidArgument(err)
	}
	return Artifact{ID: protocol.ProgramIdentity(canonical), Semantics: protocol.ProgramSemantics, Bytes: append([]byte{}, canonical...)}, nil
}

// protocolArtifact checks one retained or offered artifact and lowers it.
func (p *protocolProfile) protocolArtifact(a Artifact) (Program, error) {
	if p == nil || a.Semantics != protocol.ProgramSemantics {
		return Program{}, ErrVersion
	}
	if a.ID != protocol.ProgramIdentity(a.Bytes) {
		return Program{}, fmt.Errorf("artifact hash: %w", ErrCorrupt)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if program, ok := p.programs[a.ID]; ok {
		return program, nil
	}
	program, err := lowerProtocolProgram(a.Bytes)
	if err != nil {
		return Program{}, err
	}
	p.programs[a.ID] = program
	return program, nil
}

// insertProtocolArtifact retains one program of a new protocol store.
func insertProtocolArtifact(ctx context.Context, tx *sql.Tx, a Artifact, l Limits) error {
	if a.Semantics == protocol.ProgramSemantics && a.ID != protocol.ProgramIdentity(a.Bytes) {
		return errors.New("program ID does not match initial artifact bytes")
	}
	if _, err := l.protocol.protocolArtifact(a); err != nil {
		return err
	}
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM programs WHERE id=?", a.ID).Scan(&n); err != nil || n != 0 {
		return err
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO programs VALUES(?,?,?)", a.ID, a.Semantics, a.Bytes)
	return err
}

func lowerProtocolProgram(raw []byte) (Program, error) {
	doc, err := protocol.DecodeProgram(raw)
	if err != nil {
		return Program{}, objectFault(err)
	}
	empty := retainProtocolRecord(nil)
	meta := &ProgramMetadata{Name: "protocol", Inputs: empty, Outputs: retainProtocolRecord(doc.Output),
		Effects: map[string]EffectDeclaration{}, Ports: map[string]PortDeclaration{}}
	for name, r := range doc.Inputs {
		meta.Ports[name] = PortDeclaration{Peer: "local", Local: true, Obligation: name, Receive: retainProtocolRecord(r), ReceiveUsed: true, Send: empty}
	}
	for name, e := range doc.Effects {
		for _, reserved := range []string{recordschema.ResultValid, recordschema.ResultDisposition} {
			if _, ok := e.Output[reserved]; ok {
				return Program{}, objectFault(fmt.Errorf("effect %q declares the result field %q, which the runtime owns", name, reserved))
			}
		}
		meta.Effects[name] = EffectDeclaration{Capability: e.Capability, Input: retainProtocolRecord(e.Input), Output: retainProtocolRecord(e.Output)}
	}
	p := Program{Semantics: protocol.ProgramSemantics, Code: make([]Instruction, len(doc.Code)), Author: meta, protocol: true}
	for i, in := range doc.Code {
		g := Instruction{Op: in.Op}
		switch in.Op {
		case "set":
			g.Dst, g.A = in.Dst, lowerOperand(in.A)
		case "add":
			g.Dst, g.A, g.B = in.Dst, lowerOperand(in.A), lowerOperand(in.B)
		case "branch":
			g.A, g.B, g.Target, g.Otherwise = lowerOperand(in.A), lowerOperand(in.B), in.Target, in.Otherwise
		case "jump":
			g.Target = in.Target
		case "request":
			payload := make(map[string]Operand, len(in.Payload))
			for field, o := range in.Payload {
				payload[field] = lowerOperand(o)
			}
			g.Op, g.Dst = "emit", in.Dst
			g.Effect = &Effect{Kind: "adapter", Target: Lit(Text(doc.Effects[in.Effect].Capability)), Generation: Lit(Int(1)), Obligation: Lit(Text(in.Effect)), Payload: payload}
		case "receive":
			// The operation is not part of the match (receiveProtocol).
			g.Match = &Match{Kind: "input", Provenance: "local-input", Source: Lit(Text("local")), Generation: Lit(Int(1)), Obligation: Lit(Text(in.Obligation)), Operation: Lit(Text(""))}
			g.Bind = in.Bind
		case "await":
			g.Op = "receive"
			g.Match = &Match{Kind: "adapter", Provenance: "runtime-adapter", Source: Lit(Text(doc.Effects[in.Effect].Capability)), Generation: Lit(Int(1)), Obligation: Lit(Text(in.Effect)), Operation: Ref(in.Request)}
			g.Bind = in.Bind
		case "end":
			g.Outcome = in.Outcome
		default:
			return Program{}, objectFault(fmt.Errorf("instruction %d: unknown opcode %q", i, in.Op))
		}
		p.Code[i] = g
	}
	return p, nil
}

func lowerOperand(o protocol.Operand) Operand {
	var out Operand
	if o.Ref != "" {
		out.Ref = o.Ref
	} else {
		v := lowerValue(o.Lit)
		out.Literal = &v
	}
	if o.Offset != 0 {
		offset := o.Offset
		out.Offset = &offset
	}
	return out
}

func lowerValue(v protocol.Value) Value {
	switch v.Kind {
	case protocol.IntKind:
		return Int(v.Int)
	case protocol.BoolKind:
		return recordschema.Bool(v.Bool)
	}
	return Text(v.Str)
}

// retainProtocolRecord converts a checked protocol schema. Allowed strings
// longer than the field's bound can never be used, and schema.Record refuses
// them, so they are left out. If every allowed string is too long, no value
// satisfies the field; they then stay, and Record.Validate refuses every
// value, which is what the protocol asks for.
func retainProtocolRecord(r protocol.Record) recordschema.Retained {
	record := make(recordschema.Record, len(r))
	for name, f := range r {
		switch f.Kind {
		case protocol.IntKind:
			record[name] = recordschema.Field{Kind: "int"}
		case protocol.BoolKind:
			record[name] = recordschema.Field{Kind: "bool"}
		default:
			field := recordschema.Field{Kind: "string", MaxBytes: f.MaxBytes}
			for _, s := range f.Allowed {
				if len(s) <= f.MaxBytes {
					field.Enum = append(field.Enum, s)
				}
			}
			if len(field.Enum) == 0 && len(f.Allowed) != 0 {
				field.Enum = append(field.Enum, f.Allowed...)
			}
			record[name] = field
		}
	}
	if retained, err := record.Retain(); err == nil {
		return retained
	}
	raw, _ := json.Marshal(record)
	sum := sha256.Sum256(raw)
	return recordschema.Retained{ID: hex.EncodeToString(sum[:]), Record: record}
}

// intentID names the request p makes at sequence seq.
func (p Program) intentID(run RunID, seq int64) (string, error) {
	if !p.protocol {
		return identity(run.Subject, run.Generation, seq, 0), nil
	}
	id, err := protocol.IntentIdentity(run.Subject, run.Generation, seq, 0)
	return id, objectFault(err)
}

// receiveProtocol is the protocol's receive and await (STEP-3). A receive
// matches the obligation and any operation. An await matches the result of the
// call its request variable names; a variable that names no call makes every
// observation ineligible. The observation's addressee is already checked.
func receiveProtocol(p Program, in Instruction, s Projection, o Observation, next *Projection) error {
	name := in.Match.Obligation.Literal.Text
	if o.Kind != in.Match.Kind || o.Provenance != in.Match.Provenance || o.Source != in.Match.Source.Literal.Text || o.SourceGeneration != 1 || o.Obligation != name {
		return ErrIneligible
	}
	var err error
	if in.Match.Kind == "adapter" {
		if call, ok := s.Data[in.Match.Operation.Ref]; !ok || call.Kind != "string" || call.Text != o.Operation {
			return ErrIneligible
		}
		err = validateProtocolResult(p.Author.Effects[name].Output.Record, o.Payload)
	} else if err = p.Author.Ports[name].Receive.Record.Validate(o.Payload); err == nil {
		err = checkProtocolValues(o.Payload, protocol.MaxPayloadBytes)
	}
	if err != nil {
		return fmt.Errorf("%w: receive schema: %v", ErrIneligible, err)
	}
	for field, variable := range in.Bind {
		v, ok := o.Payload[field]
		if !ok {
			return errors.New("bound field is missing")
		}
		next.Data[variable] = v.Clone()
	}
	return nil
}
