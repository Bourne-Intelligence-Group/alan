package protocol

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strconv"
)

// ProgramSemantics is the semantics member of a version 0.1 program (PROG-1).
const ProgramSemantics = "alan-protocol/program/0.1"

// Program is a version 0.1 program document (PROG-1).
type Program struct {
	Inputs  map[string]Record
	Effects map[string]Effect
	Output  Record
	Code    []Instruction
}

// Record is a record schema: field names to field types (VAL-4).
type Record map[string]FieldType

// FieldType is the type of one field. MaxBytes and Allowed belong to strings;
// Allowed is empty when any string within MaxBytes is allowed.
type FieldType struct {
	Kind     Kind
	MaxBytes int
	Allowed  []string
}

// Effect declares one effect a program may request.
type Effect struct {
	Capability    string
	Input, Output Record
}

// Operand is a reference to a variable, or a literal when Ref is empty, plus
// an integer offset (PROG-2).
type Operand struct {
	Ref    string
	Lit    Value
	Offset int64
}

// Instruction is one instruction. Op decides which of the other members are
// meaningful (PROG-3).
type Instruction struct {
	Op                string
	Dst               string
	A, B              Operand
	Target, Otherwise int
	Effect            string
	Payload           map[string]Operand
	Obligation        string
	Request           string
	Bind              map[string]string
	Outcome           string
}

// DecodeProgram reads a program document. It accepts only the canonical bytes
// of a well-formed program within the limits (PROG-4, ENC-6, ENC-22).
func DecodeProgram(raw []byte) (Program, error) {
	doc, err := parse(raw, MaxProgramBytes)
	if err != nil {
		return Program{}, err
	}
	p, err := readProgram(doc)
	if err != nil {
		return Program{}, err
	}
	return p, p.check()
}

// EncodeProgram returns the canonical bytes of a well-formed program within
// the limits.
func EncodeProgram(p Program) ([]byte, error) {
	b, err := p.append(nil)
	if err != nil {
		return nil, err
	}
	// Reading the bytes back applies every rule a reader will apply.
	if _, err = DecodeProgram(b); err != nil {
		return nil, err
	}
	return b, nil
}

// parse checks the canonical form of raw and returns it as maps, slices,
// strings, booleans and json.Numbers.
func parse(raw []byte, limit int) (any, error) {
	if len(raw) > limit {
		return nil, invalid("ENC-22", "%d bytes exceed %d", len(raw), limit)
	}
	if err := checkCanonical(raw); err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var doc any
	if err := d.Decode(&doc); err != nil {
		return nil, invalid("ENC-10", "%v", err)
	}
	return doc, nil
}

// object reads one JSON object. The first fault sticks, and done reports it.
type object struct {
	members map[string]any
	read    int
	err     error
}

func readObject(x any) *object {
	m, ok := x.(map[string]any)
	o := &object{members: m}
	if !ok {
		o.fail(invalid("ENC-2", "expected an object"))
	}
	return o
}

func (o *object) fail(err error) {
	if o.err == nil {
		o.err = err
	}
}

func (o *object) has(name string) bool { _, ok := o.members[name]; return ok }

func (o *object) get(name string) any {
	x, ok := o.members[name]
	if !ok {
		o.fail(invalid("ENC-2", "member %q is missing", name))
		return nil
	}
	o.read++
	return x
}

func (o *object) str(name string) string {
	s, ok := o.get(name).(string)
	if !ok {
		o.fail(invalid("ENC-2", "member %q is not a string", name))
	}
	return s
}

// name reads a string that is an identifier.
func (o *object) name(name string) string {
	s := o.str(name)
	if o.err == nil {
		if err := CheckIdentifier(s); err != nil {
			o.fail(err)
		}
	}
	return s
}

// index reads a structural integer (ENC-18). The document is canonical, so
// digits alone are its only spelling.
func (o *object) index(name string) int {
	number, _ := o.get(name).(json.Number)
	n, err := strconv.ParseUint(number.String(), 10, 64)
	if err != nil || n > maxStructural {
		o.fail(invalid("ENC-18", "member %q is not a structural integer", name))
		return 0
	}
	return int(n)
}

// done reports the first fault, or a member nothing read (ENC-2).
func (o *object) done() error {
	if o.err == nil && o.read != len(o.members) {
		return invalid("ENC-2", "an object has a member its type does not define")
	}
	return o.err
}

// member reads one member with read.
func member[T any](o *object, name string, read func(any) (T, error)) T {
	x := o.get(name)
	var v T
	if o.err == nil {
		var err error
		if v, err = read(x); err != nil {
			o.fail(err)
		}
	}
	return v
}

// readNamed reads an object whose member names are identifiers and whose
// members all have one type.
func readNamed[T any](x any, read func(any) (T, error)) (map[string]T, error) {
	m, ok := x.(map[string]any)
	if !ok {
		return nil, invalid("ENC-2", "expected an object")
	}
	out := make(map[string]T, len(m))
	for name, x := range m {
		if err := CheckIdentifier(name); err != nil {
			return nil, err
		}
		v, err := read(x)
		if err != nil {
			return nil, err
		}
		out[name] = v
	}
	return out, nil
}

func readValues(x any) (map[string]Value, error) { return readNamed(x, readValue) }

func readValue(x any) (Value, error) {
	o := readObject(x)
	var v Value
	switch {
	case o.has("int"):
		v = Int(member(o, "int", readInteger))
	case o.has("str"):
		v = Str(o.str("str"))
	case o.has("bool"):
		b, ok := o.get("bool").(bool)
		if !ok {
			o.fail(invalid("ENC-16", "a bool value is not true or false"))
		}
		v = Bool(b)
	default:
		o.fail(invalid("ENC-16", "a value has no type"))
	}
	return v, o.done()
}

var integerText = regexp.MustCompile(`^(0|-?[1-9][0-9]*)$`)

// readInteger reads the decimal string of a value integer (ENC-17).
func readInteger(x any) (int64, error) {
	s, ok := x.(string)
	if !ok || !integerText.MatchString(s) {
		return 0, invalid("ENC-17", "an integer is not a canonical decimal string")
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, invalid("ENC-17", "integer %.24s is out of range", s)
	}
	return n, nil
}

func readName(x any) (string, error) {
	s, ok := x.(string)
	if !ok {
		return "", invalid("ENC-2", "a name is not a string")
	}
	return s, CheckIdentifier(s)
}

func readProgram(x any) (Program, error) {
	o := readObject(x)
	var p Program
	if s := o.str("semantics"); o.err == nil && s != ProgramSemantics {
		o.fail(invalid("PROG-1", "semantics is not %s", ProgramSemantics))
	}
	p.Inputs = member(o, "inputs", func(x any) (map[string]Record, error) { return readNamed(x, readRecord) })
	p.Effects = member(o, "effects", func(x any) (map[string]Effect, error) { return readNamed(x, readEffect) })
	p.Output = member(o, "output", readRecord)
	p.Code = member(o, "code", readCode)
	return p, o.done()
}

func readRecord(x any) (Record, error) {
	fields, err := readNamed(x, readFieldType)
	if err == nil && len(fields) > MaxFields {
		err = invalid("ENC-22", "a record has %d fields, over %d", len(fields), MaxFields)
	}
	return fields, err
}

func readFieldType(x any) (FieldType, error) {
	o := readObject(x)
	f := FieldType{Kind: Kind(o.str("kind"))}
	switch f.Kind {
	case IntKind, BoolKind:
	case StrKind:
		f.MaxBytes = o.index("max_bytes")
		if o.err == nil && (f.MaxBytes < 1 || f.MaxBytes > MaxStringBytes) {
			o.fail(invalid("ENC-22", "max_bytes %d is not 1 to %d", f.MaxBytes, MaxStringBytes))
		}
		if o.has("allowed") {
			f.Allowed = member(o, "allowed", readAllowed)
		}
	default:
		o.fail(invalid("VAL-4", "unknown field kind"))
	}
	return f, o.done()
}

func readAllowed(x any) ([]string, error) {
	list, ok := x.([]any)
	if !ok || len(list) == 0 || len(list) > MaxAllowed {
		return nil, invalid("ENC-22", "allowed is not a list of 1 to %d strings", MaxAllowed)
	}
	out, seen := make([]string, 0, len(list)), map[string]bool{}
	for _, x := range list {
		s, ok := x.(string)
		if !ok || seen[s] {
			return nil, invalid("VAL-4", "allowed is not a set of strings")
		}
		seen[s] = true
		out = append(out, s)
	}
	return out, nil
}

func readEffect(x any) (Effect, error) {
	o := readObject(x)
	e := Effect{Capability: o.name("capability"), Input: member(o, "input", readRecord), Output: member(o, "output", readRecord)}
	return e, o.done()
}

func readCode(x any) ([]Instruction, error) {
	list, ok := x.([]any)
	if !ok || len(list) == 0 || len(list) > MaxInstructions {
		return nil, invalid("ENC-22", "code is not a list of 1 to %d instructions", MaxInstructions)
	}
	code := make([]Instruction, len(list))
	for i, x := range list {
		var err error
		if code[i], err = readInstruction(x); err != nil {
			return nil, err
		}
	}
	return code, nil
}

func readOperand(x any) (Operand, error) {
	o := readObject(x)
	var a Operand
	if o.has("ref") {
		a.Ref = o.name("ref")
	} else {
		a.Lit = member(o, "lit", readValue)
	}
	if o.has("offset") {
		a.Offset = member(o, "offset", readInteger)
		if o.err == nil && a.Offset == 0 {
			o.fail(invalid("ENC-3", "an offset of zero is written out"))
		}
	}
	return a, o.done()
}

func readInstruction(x any) (Instruction, error) {
	o := readObject(x)
	in := Instruction{Op: o.str("op")}
	names := func(x any) (map[string]string, error) { return readNamed(x, readName) }
	switch in.Op {
	case "set":
		in.Dst, in.A = o.name("dst"), member(o, "a", readOperand)
	case "add":
		in.Dst, in.A, in.B = o.name("dst"), member(o, "a", readOperand), member(o, "b", readOperand)
	case "branch":
		in.A, in.B = member(o, "a", readOperand), member(o, "b", readOperand)
		in.Target, in.Otherwise = o.index("target"), o.index("otherwise")
	case "jump":
		in.Target = o.index("target")
	case "request":
		in.Effect, in.Dst = o.name("effect"), o.name("dst")
		in.Payload = member(o, "payload", func(x any) (map[string]Operand, error) { return readNamed(x, readOperand) })
	case "receive":
		in.Obligation, in.Bind = o.name("obligation"), member(o, "bind", names)
	case "await":
		in.Effect, in.Request, in.Bind = o.name("effect"), o.name("request"), member(o, "bind", names)
	case "end":
		in.Outcome = o.str("outcome")
	default:
		o.fail(invalid("PROG-3", "unknown instruction"))
	}
	return in, o.done()
}

// check applies the rules of PROG-4 that relate one part of a program to
// another.
func (p Program) check() error {
	for i, in := range p.Code {
		bad := func(what string) error { return invalid("PROG-4", "instruction %d: %s", i, what) }
		if in.Target >= len(p.Code) || in.Otherwise >= len(p.Code) {
			return bad("a target is not an instruction")
		}
		switch in.Op {
		case "request":
			e, ok := p.Effects[in.Effect]
			if !ok {
				return bad("the effect is not declared")
			}
			if len(in.Payload) != len(e.Input) {
				return bad("the payload does not have the effect's fields")
			}
			for field := range in.Payload {
				if _, ok := e.Input[field]; !ok {
					return bad("the payload does not have the effect's fields")
				}
			}
		case "receive":
			r, ok := p.Inputs[in.Obligation]
			if !ok {
				return bad("the obligation is not declared")
			}
			if !bindsFields(in.Bind, r, false) {
				return bad("bind does not map declared fields to distinct variables")
			}
		case "await":
			e, ok := p.Effects[in.Effect]
			if !ok {
				return bad("the effect is not declared")
			}
			if !bindsFields(in.Bind, e.Output, true) {
				return bad("bind does not map declared fields to distinct variables")
			}
		case "end":
			if in.Outcome != "succeeded" && in.Outcome != "failed" {
				return bad("the outcome is neither succeeded nor failed")
			}
		}
	}
	return nil
}

// bindsFields checks one bind map. An await also binds the runtime's fields of
// a result record (VAL-6).
func bindsFields(bind map[string]string, r Record, result bool) bool {
	used := make(map[string]bool, len(bind))
	for field, variable := range bind {
		_, ok := r[field]
		if !ok && !(result && (field == "valid" || field == "disposition")) || used[variable] {
			return false
		}
		used[variable] = true
	}
	return true
}
