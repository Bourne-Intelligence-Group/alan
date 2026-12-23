package executor

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
)

const SemanticVersion = "alan/1d/v1"

var ErrLimit = errors.New("resource limit")
var ErrIneligible = errors.New("ineligible observation")
var ErrClosed = errors.New("closed run")

type Value = recordschema.Value

func Int(n int64) Value   { return Value{Kind: "int", Number: n} }
func Text(s string) Value { return Value{Kind: "string", Text: s} }

type Operand struct {
	Ref     string
	Literal *Value
	Offset  *int64
}

func Lit(v Value) Operand  { return Operand{Literal: &v} }
func Ref(s string) Operand { return Operand{Ref: s} }

type RunID struct {
	Subject    string
	Generation int64
}
type Program struct {
	Semantics string
	Code      []Instruction
	Author    *ProgramMetadata `json:",omitempty"`
	// protocol marks a program lowered from a protocol document
	// (protocol_program.go), which was checked in full when it was decoded.
	protocol bool
}
type Instruction struct {
	Op                string
	Dst               string
	A, B              Operand
	Target, Otherwise int
	Match             *Match
	Bind              map[string]string
	Effect            *Effect
	Updates           map[string]Operand
	Collection        *recordschema.Field `json:",omitempty"`
	Outcome           string
	// Within makes a receive a timed wait: its duration in milliseconds. When
	// it passes, the run continues at Otherwise. Where lists payload fields a
	// message must carry with these values to be eligible. Both need
	// TimedSemanticVersion. Sent, for a timed wait on an adapter call
	// (CallTimerSemanticVersion), is where a timeout stores whether the call
	// had been sent.
	Within *Operand           `json:",omitempty"`
	Where  map[string]Operand `json:",omitempty"`
	Sent   string             `json:",omitempty"`
}
type Match struct {
	Kind, Provenance                          string
	Source, Generation, Obligation, Operation Operand
}
type Effect struct {
	Authority                      *AuthorityUse `json:",omitempty"`
	Kind                           string
	Target, Generation, Obligation Operand
	Payload                        map[string]Operand
}
type Projection struct {
	PC      int
	Data    map[string]Value
	Status  string
	Cursors map[int]Cursor `json:",omitempty"`
}
type Observation struct {
	ID                       string
	Run                      RunID
	Kind, Provenance, Source string
	SourceGeneration         int64
	Obligation, Operation    string
	Payload                  map[string]Value
}
type Intent struct {
	Authority    *AuthorityUse `json:",omitempty"`
	ID           string
	Run          RunID
	Sequence     int64
	Ordinal      int
	Kind, Target string
	Generation   int64
	Obligation   string
	Payload      map[string]Value
}
type Reduction struct {
	Projection Projection
	Intents    []Intent
	// Within is the duration in milliseconds of the timed wait that
	// Projection has reached, or nil.
	Within *int64
}

// Limits are operational byte bounds. MaxOutputBytes covers the complete JSON
// intent array for one reduction, including descriptor metadata and delimiters.
type Limits struct {
	MaxProgramBytes, MaxDataBytes, MaxObservationBytes, MaxOutputBytes int
	// protocol is set for a protocol store only, by storeLimits and Create.
	protocol *protocolProfile
}

func DefaultLimits() Limits {
	return Limits{MaxProgramBytes: 1 << 20, MaxDataBytes: 1 << 20, MaxObservationBytes: 1 << 20, MaxOutputBytes: 1 << 20}
}

var ErrVersion = errors.New("unsupported version")
var ErrCorrupt = errors.New("corrupt durable state")

// EncodeProgram retains exact canonical bytes separately from the semantic version.
func EncodeProgram(p Program) ([]byte, string, error) {
	if err := validateProgram(p); err != nil {
		return nil, "", err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, "", err
	}
	return b, programHash(b), nil
}
func programHash(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
func decode(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing JSON: %w", ErrCorrupt)
	}
	return nil
}
func validateProgram(p Program) error {
	if p.protocol {
		return nil
	}
	if !supportedSemantics(p.Semantics) {
		return ErrVersion
	}
	if err := validateMetadata(p); err != nil {
		return err
	}
	if len(p.Code) == 0 {
		return fmt.Errorf("empty program")
	}
	for i, in := range p.Code {
		if in.Effect != nil {
			if err := validateAuthorityUse(in.Effect.Authority); err != nil {
				return err
			}
		}
		invocationEffect := in.Effect != nil && in.Effect.Kind == "invocation"
		invocationReceive := in.Match != nil && in.Match.Kind == "invocation"
		if invocationEffect || invocationReceive {
			if !collectionProfile(p.Semantics) || p.Author == nil || len(p.Author.Invocations) == 0 {
				return ErrVersion
			}
		}
		admissionEffect := in.Effect != nil && in.Effect.Kind == "admission"
		admissionReceive := in.Match != nil && in.Match.Kind == "admission"
		if (admissionEffect || admissionReceive) && (p.Semantics != AdmissionSemanticVersion || p.Author == nil || len(p.Author.Admissions) == 0) {
			return ErrVersion
		}
		if err := validateTimed(p, i, in); err != nil {
			return err
		}
		switch in.Op {
		case "token":
			if in.Dst == "" {
				return fmt.Errorf("instruction %d: empty destination", i)
			}
		case "foreach", "next", "loop", "append":
			if !collectionProfile(p.Semantics) {
				return ErrVersion
			}
		case "set", "add":
			if in.Dst == "" {
				return fmt.Errorf("instruction %d: empty destination", i)
			}
		case "branch", "jump":
			if in.Target < 0 || in.Target >= len(p.Code) || in.Op == "branch" && (in.Otherwise < 0 || in.Otherwise >= len(p.Code)) {
				return fmt.Errorf("instruction %d: invalid target", i)
			}
		case "receive":
			if in.Match == nil || in.Match.Kind == "" || in.Match.Provenance == "" {
				return fmt.Errorf("instruction %d: missing receive type/provenance", i)
			}

			seen := map[string]bool{}
			for field, dst := range in.Bind {
				if field == "" || dst == "" || seen[dst] {
					return fmt.Errorf("instruction %d: ambiguous or empty receive binding", i)
				}
				if field == SourceGenerationBinding && (!generationSemantics(p.Semantics) || in.Match.Kind != "message") {
					return ErrVersion
				}
				seen[dst] = true
			}
		case "emit":
			if in.Effect == nil || in.Effect.Kind == "" {
				return fmt.Errorf("instruction %d: missing effect", i)
			}
		case "end":
			if in.Outcome != "succeeded" && in.Outcome != "failed" {
				return fmt.Errorf("instruction %d: invalid outcome", i)
			}
		default:
			return fmt.Errorf("instruction %d: unknown opcode %q", i, in.Op)
		}
	}
	return validateCollections(p)
}

// validateTimed checks the parts of an instruction that only
// TimedSemanticVersion and CallTimerSemanticVersion have.
func validateTimed(p Program, i int, in Instruction) error {
	timer := in.Match != nil && in.Match.Kind == timerKind
	if in.Op != "token" && in.Within == nil && in.Where == nil && in.Sent == "" && !timer {
		return nil
	}
	if !timedSemantics(p.Semantics) {
		return ErrVersion
	}
	if in.Op == "token" {
		if in.Within != nil || in.Where != nil || in.Sent != "" || timer {
			return fmt.Errorf("instruction %d: a token takes no wait", i)
		}
		return nil
	}
	if in.Op != "receive" || in.Match == nil {
		return fmt.Errorf("instruction %d: only a receive can wait", i)
	}
	if in.Match.Kind == "adapter" {
		if p.Semantics != CallTimerSemanticVersion {
			return ErrVersion
		}
		if in.Within == nil || in.Where != nil {
			return fmt.Errorf("instruction %d: invalid timed wait for a call", i)
		}
	} else if in.Sent != "" {
		return fmt.Errorf("instruction %d: only a timed wait for a call says whether it was sent", i)
	} else if !timer && in.Match.Kind != "message" && in.Match.Kind != "input" {
		return fmt.Errorf("instruction %d: only a message can have a deadline or required values", i)
	}
	if timer && (in.Match.Provenance != timerProvenance || in.Within == nil || in.Where != nil || len(in.Bind) != 0) {
		return fmt.Errorf("instruction %d: invalid sleep", i)
	}
	for field := range in.Where {
		if field == "" {
			return fmt.Errorf("instruction %d: empty field name", i)
		}
	}
	if in.Within != nil {
		// Only Commit arms a wait, so no run may start at one.
		if i == 0 {
			return fmt.Errorf("a program cannot start at a timed wait")
		}
		if in.Otherwise <= i || in.Otherwise >= len(p.Code) {
			return fmt.Errorf("instruction %d: invalid timeout target", i)
		}
	}
	return nil
}

// Keep the original untyped scalar reducer's acceptance and comparison rules.
// Native list values and author schemas apply their stricter UTF-8 validation.
func validValue(v Value) bool {
	if v.List != nil || v.Kind == "list" {
		return v.Valid()
	}
	switch v.Kind {
	case "int":
		return v.Text == "" && !v.Flag
	case "string":
		return v.Number == 0 && !v.Flag
	case "bool":
		return v.Number == 0 && v.Text == ""
	}
	return false
}
func eval(o Operand, data map[string]Value) (Value, error) {
	if (o.Ref == "") == (o.Literal == nil) {
		return Value{}, fmt.Errorf("operand must have exactly one reference or literal")
	}
	var v Value
	if o.Ref != "" {
		var ok bool
		v, ok = data[o.Ref]
		if !ok || !validValue(v) {
			return Value{}, fmt.Errorf("missing or invalid data %q", o.Ref)
		}
	} else {
		v = *o.Literal
		if !validValue(v) {
			return Value{}, fmt.Errorf("invalid literal")
		}
	}
	if o.Offset != nil {
		if v.Kind != "int" {
			return Value{}, fmt.Errorf("offset requires integer")
		}
		b := *o.Offset
		a := v.Number
		if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
			return Value{}, fmt.Errorf("integer overflow: %w", ErrLimit)
		}
		v.Number += b
	}
	return v.Clone(), nil
}
func stringOperand(o Operand, d map[string]Value) (string, error) {
	v, e := eval(o, d)
	if e != nil {
		return "", e
	}
	if v.Kind != "string" {
		return "", fmt.Errorf("expected string")
	}
	return v.Text, nil
}
func intOperand(o Operand, d map[string]Value) (int64, error) {
	v, e := eval(o, d)
	if e != nil {
		return 0, e
	}
	if v.Kind != "int" {
		return 0, fmt.Errorf("expected int")
	}
	return v.Number, nil
}
func checkSize(v any, max int) error {
	if max <= 0 {
		return ErrLimit
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if len(b) > max {
		return ErrLimit
	}
	return nil
}
func validProjectionValue(semantics string, v Value) bool {
	if collectionProfile(semantics) {
		return v.Valid()
	}
	return v.Kind != "list" && validValue(v)
}

func validateProjection(s Projection, p Program, l Limits) error {
	if s.PC < 0 || s.PC >= len(p.Code) {
		return fmt.Errorf("invalid program counter")
	}
	switch s.Status {
	case "open", "succeeded", "failed", "abandoned", "cancelled":
	default:
		return fmt.Errorf("invalid status")
	}
	if s.Data == nil {
		return fmt.Errorf("missing data")
	}
	for k, v := range s.Data {
		if k == "" || !validProjectionValue(p.Semantics, v) {
			return fmt.Errorf("invalid data")
		}
	}
	if err := validateCursors(p, s); err != nil {
		return err
	}
	if p.protocol {
		if err := checkProtocolValues(s.Data, protocol.MaxDataBytes); err != nil {
			return err
		}
	}
	return checkSize(s, l.MaxDataBytes)
}

// Reduce is pure and performs exactly one finite instruction. Effects are descriptors,
// never callbacks; all loops yield to a subsequent durable execution commit.
func Reduce(p Program, s Projection, o *Observation, id RunID, seq int64, l Limits) (Reduction, error) {
	if err := validateReductionInput(p, s, id, seq, l); err != nil {
		return Reduction{}, err
	}
	return reduceInstruction(p, s, o, id, seq, l)
}

func validateReductionInput(p Program, s Projection, id RunID, seq int64, l Limits) error {
	if err := validateProgram(p); err != nil {
		return err
	}
	if !p.protocol {
		if err := checkSize(p, l.MaxProgramBytes); err != nil {
			return err
		}
	}
	if err := validateProjection(s, p, l); err != nil {
		return err
	}
	if s.Status != "open" {
		return ErrClosed
	}
	if id.Subject == "" || id.Generation <= 0 || seq <= 0 {
		return fmt.Errorf("invalid execution identity")
	}
	return nil
}

// reduceInstruction assumes the program, current projection and identity passed
// validateReductionInput. The selector can validate them once per receive scan.
func reduceInstruction(p Program, s Projection, o *Observation, id RunID, seq int64, l Limits) (Reduction, error) {
	in := p.Code[s.PC]
	if in.Op != "receive" && o != nil {
		return Reduction{}, ErrIneligible
	}
	next := Projection{PC: s.PC + 1, Status: s.Status, Data: make(map[string]Value, len(s.Data))}
	for k, v := range s.Data {
		next.Data[k] = v.Clone()
	}
	next.Cursors = cloneCursors(s.Cursors)
	result := Reduction{Projection: next, Intents: []Intent{}}
	switch in.Op {
	case "foreach", "next", "loop", "append":
		if err := reduceCollection(p, in, s, &next); err != nil {
			return Reduction{}, err
		}
	case "set":
		v, err := eval(in.A, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		if in.Collection != nil {
			if err := in.Collection.Validate(v); err != nil {
				return Reduction{}, err
			}
		}
		next.Data[in.Dst] = v
	case "add":
		a, err := intOperand(in.A, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		b, err := intOperand(in.B, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		if b > 0 && a > math.MaxInt64-b || b < 0 && a < math.MinInt64-b {
			return Reduction{}, fmt.Errorf("integer overflow: %w", ErrLimit)
		}
		next.Data[in.Dst] = Int(a + b)
	case "branch":
		a, err := eval(in.A, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		b, err := eval(in.B, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		next.PC = in.Otherwise
		if a.Kind != "list" && b.Kind != "list" && a == b || a.Kind == "list" && a.Equal(b) {
			next.PC = in.Target
		}
	case "jump":
		next.PC = in.Target
	case "token":
		next.Data[in.Dst] = Text(token(id, seq))
	case "receive":
		if o == nil || o.Run != id {
			return Reduction{}, ErrIneligible
		}
		if err := checkSize(o, l.MaxObservationBytes); err != nil {
			return Reduction{}, fmt.Errorf("%w: %w", ErrIneligible, err)
		}
		if endsTimedWait(in, *o, id, seq) {
			next.PC = in.Otherwise
			if in.Sent != "" {
				next.Data[in.Sent] = o.Payload["sent"].Clone()
			}
			break
		}
		if p.protocol {
			if err := receiveProtocol(p, in, s, *o, &next); err != nil {
				return Reduction{}, err
			}
			break
		}
		m := in.Match
		if m.Kind == timerKind {
			return Reduction{}, ErrIneligible
		}
		source, err := stringOperand(m.Source, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		// Under alan/1j/v1 a message receive with no generation operand
		// matches any generation of its source (A1).
		anyGeneration := anyGenerationMatch(p, *m)
		var gen int64
		if !anyGeneration {
			if gen, err = intOperand(m.Generation, s.Data); err != nil {
				return Reduction{}, err
			}
		}
		ob, err := stringOperand(m.Obligation, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		op, err := stringOperand(m.Operation, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		if o.Kind != m.Kind || o.Provenance != m.Provenance || o.Source != source || !anyGeneration && o.SourceGeneration != gen || o.Obligation != ob || o.Operation != op {
			return Reduction{}, ErrIneligible
		}
		if p.Author != nil {
			if record, ok := p.Author.Receives[s.PC]; ok {
				var err error
				if in.Match.Kind == "invocation" && in.Match.Obligation.Literal != nil {
					declaration, ok := p.Author.Invocations[in.Match.Obligation.Literal.Text]
					if !ok {
						return Reduction{}, ErrCorrupt
					}
					err = validateInvocationPayload(declaration.Output.Record, o.Payload)
				} else if in.Match.Kind == "adapter" && in.Match.Obligation.Literal != nil {
					effect, ok := p.Author.Effects[in.Match.Obligation.Literal.Text]
					if !ok {
						return Reduction{}, fmt.Errorf("unknown adapter declaration: %w", ErrCorrupt)
					}
					err = recordschema.ValidateResult(effect.Output.Record, o.Payload)
				} else {
					err = record.Record.Validate(o.Payload)
				}
				if err != nil {
					return Reduction{}, fmt.Errorf("%w: receive schema: %w", ErrIneligible, err)
				}
			}
		}
		for _, field := range slices.Sorted(maps.Keys(in.Where)) {
			want, err := eval(in.Where[field], s.Data)
			if err != nil {
				return Reduction{}, err
			}
			if got, ok := o.Payload[field]; !ok || !got.Equal(want) {
				return Reduction{}, ErrIneligible
			}
		}
		for field, dst := range in.Bind {
			if field == SourceGenerationBinding {
				// validateProgram admits this key only for alan/1j/v1 messages.
				next.Data[dst] = Int(o.SourceGeneration)
				continue
			}
			if in.Match.Kind == "invocation" && strings.HasPrefix(field, "response.") && !o.Payload["response_present"].Flag {
				delete(next.Data, dst)
				continue
			}
			v, ok := o.Payload[field]
			if !ok || dst == "" || !validProjectionValue(p.Semantics, v) {
				return Reduction{}, fmt.Errorf("%w: invalid receive binding %q", ErrIneligible, field)
			}
			next.Data[dst] = v.Clone()
		}
	case "emit":
		e := in.Effect
		target, err := stringOperand(e.Target, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		gen, err := intOperand(e.Generation, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		ob, err := stringOperand(e.Obligation, s.Data)
		if err != nil {
			return Reduction{}, err
		}
		key, err := p.intentID(id, seq)
		if err != nil {
			return Reduction{}, err
		}
		intent := Intent{ID: key, Run: id, Sequence: seq, Ordinal: 0, Kind: e.Kind, Target: target, Generation: gen, Obligation: ob, Payload: map[string]Value{}, Authority: e.Authority}
		if e.Authority != nil {
			u := *e.Authority
			intent.Authority = &u
		}
		for k, v := range e.Payload {
			x, err := eval(v, s.Data)
			if err != nil {
				return Reduction{}, err
			}
			intent.Payload[k] = x
		}
		if err := validateAuthorIntent(p, intent); err != nil {
			return Reduction{}, err
		}
		if p.protocol {
			if err := checkProtocolValues(intent.Payload, protocol.MaxPayloadBytes); err != nil {
				return Reduction{}, fmt.Errorf("request payload: %w", err)
			}
		}
		for k, v := range in.Updates {
			if k == "" || k == in.Dst {
				return Reduction{}, fmt.Errorf("invalid update destination")
			}
			x, err := eval(v, s.Data)
			if err != nil {
				return Reduction{}, err
			}
			if p.Author != nil {
				if col, ok := p.Author.Collections[k]; ok {
					if err := col.Validate(x); err != nil {
						return Reduction{}, err
					}
				}
			}
			next.Data[k] = x
		}
		if in.Dst != "" {
			next.Data[in.Dst] = Text(intent.ID)
		}
		result.Intents = append(result.Intents, intent)
	case "end":
		if in.Outcome == "succeeded" {
			if err := validateAuthorOutput(p, s.Data); err != nil {
				return Reduction{}, fmt.Errorf("output schema: %w", err)
			}
		}
		next.PC = s.PC
		next.Status = in.Outcome
	}
	cleanCursors(p, &next)
	if err := checkOutputSize(result.Intents, l.MaxOutputBytes); err != nil {
		return Reduction{}, fmt.Errorf("generated intents: %w", err)
	}
	if err := validateProjection(next, p, l); err != nil {
		if in.Op == "receive" && errors.Is(err, ErrLimit) {
			return Reduction{}, fmt.Errorf("%w: receive projection: %w", ErrIneligible, err)
		}
		return Reduction{}, err
	}
	result.Projection = next
	var err error
	if result.Within, err = waitDuration(p, next); err != nil {
		return Reduction{}, err
	}
	return result, nil
}

// checkOutputSize accounts for exact encoding/json bytes without serializing the
// amplified intent array or payload map. Each temporary encoding is bounded by
// the remaining budget's raw string bytes (at most sixfold JSON escaping plus
// fixed scalar/struct overhead). Repeated references never form one large buffer.
func checkOutputSize(intents []Intent, limit int) error {
	remaining := limit
	take := func(n int) error {
		if n < 0 || n > remaining {
			return ErrLimit
		}
		remaining -= n
		return nil
	}
	if err := take(2); err != nil {
		return err
	} // array brackets
	for i, intent := range intents {
		if i > 0 {
			if err := take(1); err != nil {
				return err
			}
		}
		if !rawStringsFit(remaining, intent.ID, intent.Run.Subject, intent.Kind, intent.Target, intent.Obligation) {
			return ErrLimit
		}
		header := intent
		header.Payload = map[string]Value{}
		encoded, err := json.Marshal(header)
		if err != nil {
			return err
		}
		if err = take(len(encoded)); err != nil {
			return err
		}
		first := true
		for key, value := range intent.Payload {
			if !first {
				if err = take(1); err != nil {
					return err
				}
			}
			first = false
			if !rawStringsFit(remaining, key) {
				return ErrLimit
			}
			encoded, err = json.Marshal(key)
			if err != nil {
				return err
			}
			if err = take(len(encoded)); err != nil {
				return err
			}
			if err = take(1); err != nil {
				return err
			} // key/value colon
			if !rawStringsFit(remaining, value.Kind, value.Text) {
				return ErrLimit
			}
			encoded, err = json.Marshal(value)
			if err != nil {
				return err
			}
			if err = take(len(encoded)); err != nil {
				return err
			}
		}
	}
	return nil
}

func rawStringsFit(remaining int, values ...string) bool {
	for _, value := range values {
		if len(value) > remaining {
			return false
		}
		remaining -= len(value)
	}
	return true
}

func generationOmitted(o Operand) bool { return o.Literal == nil && o.Ref == "" && o.Offset == nil }

// anyGenerationMatch reports an alan/1j/v1 message receive that omits its
// generation and so matches every generation of its source (A1).
func anyGenerationMatch(p Program, m Match) bool {
	return generationSemantics(p.Semantics) && m.Kind == "message" && generationOmitted(m.Generation)
}
