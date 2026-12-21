package executor

// Loading protocol vectors and translating protocol 0.1 programs and values
// into this runtime's program and value types.

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

type pVector struct {
	Path     string
	ID       string
	Level    string
	Programs map[string]map[string]any
	Answers  []map[string]any
	Steps    []map[string]any
}

// loadProtocolVector reads a vector and expands the vector-file generators
// $text and $list (alan-protocol schema/README.md, "Generated text and lists").
func loadProtocolVector(t *testing.T, path string) pVector {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	m := pExpand(doc).(map[string]any)
	v := pVector{Path: path, ID: m["vector"].(string), Level: m["level"].(string), Programs: map[string]map[string]any{}}
	for name, p := range m["programs"].(map[string]any) {
		v.Programs[name] = p.(map[string]any)
	}
	if w, ok := m["world"].(map[string]any); ok {
		for _, a := range w["answers"].([]any) {
			v.Answers = append(v.Answers, a.(map[string]any))
		}
	}
	for _, s := range m["steps"].([]any) {
		v.Steps = append(v.Steps, s.(map[string]any))
	}
	return v
}

func pExpand(x any) any {
	switch v := x.(type) {
	case map[string]any:
		if len(v) == 1 {
			if parts, ok := v["$text"].([]any); ok {
				var b strings.Builder
				for _, p := range parts {
					pair := p.([]any)
					b.WriteString(strings.Repeat(pair[0].(string), int(pair[1].(float64))))
				}
				return b.String()
			}
			if parts, ok := v["$list"].([]any); ok {
				out := []any{}
				for _, p := range parts {
					pair := p.([]any)
					for i := 0; i < int(pair[1].(float64)); i++ {
						out = append(out, pExpand(pair[0]))
					}
				}
				return out
			}
		}
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = pExpand(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = pExpand(e)
		}
		return out
	}
	return x
}

// pValue converts a protocol value ({"int": "5"}, {"str": "x"}, {"bool": b})
// into a Go value.
func pValue(x any) (Value, error) {
	m, ok := x.(map[string]any)
	if !ok || len(m) != 1 {
		return Value{}, fmt.Errorf("not a protocol value: %v", x)
	}
	for k, e := range m {
		switch k {
		case "int":
			s, _ := e.(string)
			var n int64
			if _, err := fmt.Sscan(s, &n); err != nil || fmt.Sprint(n) != s {
				return Value{}, fmt.Errorf("integer %q", s)
			}
			return Int(n), nil
		case "str":
			s, ok := e.(string)
			if !ok {
				return Value{}, fmt.Errorf("string %v", e)
			}
			return Text(s), nil
		case "bool":
			b, ok := e.(bool)
			if !ok {
				return Value{}, fmt.Errorf("bool %v", e)
			}
			return recordschema.Bool(b), nil
		}
	}
	return Value{}, fmt.Errorf("unknown value kind in %v", x)
}

// pFromValue converts a Go value back into the protocol form.
func pFromValue(v Value) any {
	switch v.Kind {
	case "int":
		return map[string]any{"int": fmt.Sprint(v.Number)}
	case "string":
		return map[string]any{"str": v.Text}
	case "bool":
		return map[string]any{"bool": v.Flag}
	}
	return map[string]any{"go-kind": v.Kind}
}

func pPayload(x any) (map[string]Value, error) {
	out := map[string]Value{}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("payload is not an object")
	}
	for k, e := range m {
		v, err := pValue(e)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func pRecord(x any) (recordschema.Record, error) {
	r := recordschema.Record{}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("record schema is not an object")
	}
	for name, ft := range m {
		f := ft.(map[string]any)
		var field recordschema.Field
		switch f["kind"] {
		case "int":
			field.Kind = "int"
		case "bool":
			field.Kind = "bool"
		case "str":
			field.Kind = "string"
			if n, ok := f["max_bytes"].(float64); ok {
				field.MaxBytes = int(n)
			}
			if a, ok := f["allowed"].([]any); ok {
				for _, s := range a {
					field.Enum = append(field.Enum, s.(string))
				}
			}
		default:
			return nil, fmt.Errorf("field %q kind %v", name, f["kind"])
		}
		r[name] = field
	}
	return r, nil
}

func pOperand(x any) (Operand, error) {
	m, ok := x.(map[string]any)
	if !ok {
		return Operand{}, fmt.Errorf("operand %v", x)
	}
	var o Operand
	if r, ok := m["ref"].(string); ok {
		o.Ref = r
	}
	if l, ok := m["lit"]; ok {
		v, err := pValue(l)
		if err != nil {
			return Operand{}, err
		}
		o.Literal = &v
	}
	if off, ok := m["offset"].(string); ok {
		var n int64
		if _, err := fmt.Sscan(off, &n); err != nil {
			return Operand{}, err
		}
		o.Offset = &n
	}
	return o, nil
}

func pIndex(x any) int {
	n, _ := x.(float64)
	return int(n)
}

// pProgram translates a protocol 0.1 program document into a Go program,
// instruction for instruction, so that program counters and history sequence
// numbers coincide:
//
//	set, add, branch, jump, end -> the same Go instruction
//	request                     -> emit of an adapter effect (target = capability, obligation = effect name)
//	receive                     -> receive of a local input
//	await                       -> receive of the adapter result whose operation is the request variable
//
// The declarations become the program's author metadata, as author.Compile
// would write them.
//
// This runtime declares the initial data of a program's runs as the closed
// record Inputs; a protocol program has no such declaration. The harness
// declares the variables of the initial data the vector gives (initial, the
// union over the program's runs in one store), each string bounded by the
// longest value given.
func pProgram(doc map[string]any, initial map[string]Value) (Artifact, error) {
	if doc["semantics"] != "alan-protocol/program/0.1" {
		return Artifact{}, ErrVersion
	}
	empty, _ := recordschema.Record{}.Retain()
	declared := recordschema.Record{}
	for name, v := range initial {
		f := recordschema.Field{Kind: v.Kind}
		if v.Kind == "string" {
			f.MaxBytes = max(len(v.Text), 1)
		}
		declared[name] = f
	}
	initialRecord, err := declared.Retain()
	if err != nil {
		return Artifact{}, err
	}
	meta := &ProgramMetadata{Compiler: AuthorCompilerVersion, Name: "protocol", Inputs: initialRecord, Templates: map[string]string{},
		Effects: map[string]EffectDeclaration{}, Ports: map[string]PortDeclaration{}, Receives: map[int]recordschema.Retained{}, Labels: map[string]int{}}
	inputs := map[string]recordschema.Retained{}
	if m, ok := doc["inputs"].(map[string]any); ok {
		names := make([]string, 0, len(m))
		for name := range m {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			r, err := pRecord(m[name])
			if err != nil {
				return Artifact{}, err
			}
			retained, err := r.Retain()
			if err != nil {
				return Artifact{}, err
			}
			inputs[name] = retained
			meta.Ports[name] = PortDeclaration{Peer: "local", Local: true, Obligation: name, Receive: retained, ReceiveUsed: true, Send: empty}
		}
	}
	results := map[string]recordschema.Retained{}
	if m, ok := doc["effects"].(map[string]any); ok {
		for name, e := range m {
			em := e.(map[string]any)
			in, err := pRecord(em["input"])
			if err != nil {
				return Artifact{}, err
			}
			out, err := pRecord(em["output"])
			if err != nil {
				return Artifact{}, err
			}
			rin, err := in.Retain()
			if err != nil {
				return Artifact{}, err
			}
			rout, err := out.Retain()
			if err != nil {
				return Artifact{}, err
			}
			result, err := recordschema.ResultRecord(out)
			if err != nil {
				return Artifact{}, err
			}
			rres, err := result.Retain()
			if err != nil {
				return Artifact{}, err
			}
			capability, _ := em["capability"].(string)
			meta.Effects[name] = EffectDeclaration{Capability: capability, Input: rin, Output: rout}
			results[name] = rres
		}
	}
	out, err := pRecord(doc["output"])
	if err != nil {
		return Artifact{}, err
	}
	if meta.Outputs, err = out.Retain(); err != nil {
		return Artifact{}, err
	}
	code, _ := doc["code"].([]any)
	var p Program
	p.Semantics = AuthorSemanticVersion
	for pc, x := range code {
		in := x.(map[string]any)
		op, _ := in["op"].(string)
		var g Instruction
		switch op {
		case "set", "add":
			g = Instruction{Op: op, Dst: fmt.Sprint(in["dst"])}
			if g.A, err = pOperand(in["a"]); err != nil {
				return Artifact{}, err
			}
			if op == "add" {
				if g.B, err = pOperand(in["b"]); err != nil {
					return Artifact{}, err
				}
			}
		case "branch":
			g = Instruction{Op: op, Target: pIndex(in["target"]), Otherwise: pIndex(in["otherwise"])}
			if g.A, err = pOperand(in["a"]); err != nil {
				return Artifact{}, err
			}
			if g.B, err = pOperand(in["b"]); err != nil {
				return Artifact{}, err
			}
		case "jump":
			g = Instruction{Op: op, Target: pIndex(in["target"])}
		case "end":
			g = Instruction{Op: op, Outcome: fmt.Sprint(in["outcome"])}
		case "request":
			name := fmt.Sprint(in["effect"])
			// An undeclared effect is passed through for the runtime to reject.
			decl := meta.Effects[name]
			payload := map[string]Operand{}
			if m, ok := in["payload"].(map[string]any); ok {
				for f, o := range m {
					if payload[f], err = pOperand(o); err != nil {
						return Artifact{}, err
					}
				}
			}
			g = Instruction{Op: "emit", Dst: fmt.Sprint(in["dst"]), Effect: &Effect{Kind: "adapter", Target: Lit(Text(decl.Capability)), Generation: Lit(Int(1)), Obligation: Lit(Text(name)), Payload: payload}}
		case "receive":
			name := fmt.Sprint(in["obligation"])
			retained, ok := inputs[name]
			if !ok {
				retained = empty
			}
			g = Instruction{Op: "receive", Match: &Match{Kind: "input", Provenance: "local-input", Source: Lit(Text("local")), Generation: Lit(Int(1)), Obligation: Lit(Text(name)), Operation: Lit(Text(""))}, Bind: pBind(in["bind"])}
			meta.Receives[pc] = retained
		case "await":
			name := fmt.Sprint(in["effect"])
			decl := meta.Effects[name]
			g = Instruction{Op: "receive", Match: &Match{Kind: "adapter", Provenance: "runtime-adapter", Source: Lit(Text(decl.Capability)), Generation: Lit(Int(1)), Obligation: Lit(Text(name)), Operation: Ref(fmt.Sprint(in["request"]))}, Bind: pBind(in["bind"])}
			meta.Receives[pc] = results[name]
		default:
			return Artifact{}, fmt.Errorf("instruction %d: op %q", pc, op)
		}
		p.Code = append(p.Code, g)
		meta.Positions = append(meta.Positions, fmt.Sprintf("code/%d:%s", pc, op))
	}
	p.Author = meta
	raw, id, err := EncodeProgram(p)
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{ID: id, Semantics: AuthorSemanticVersion, Bytes: raw}, nil
}

func pBind(x any) map[string]string {
	out := map[string]string{}
	if m, ok := x.(map[string]any); ok {
		for k, v := range m {
			out[k] = fmt.Sprint(v)
		}
	}
	return out
}
