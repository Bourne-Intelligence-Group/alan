package protocol

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"
)

const vectorDir = "../../conformance/alan-protocol/v0.1.1/vectors"

type encodingCase struct {
	Name string
	Op   string
	Args struct {
		Document string
		Value    jsontext.Value
		Bytes    struct{ UTF8, Hex *string }

		Type, Subject, Kind, Namespace string
		Generation, Sequence, Ordinal  int64
		LogicalID                      string `json:"logical_id"`
		IntentIdentity                 string `json:"intent_identity"`
	}
	Expect struct {
		Error  string
		Result struct {
			UTF8     string
			Length   int
			Identity string
			Accepted bool
		}
	}
}

// The approved encoding vectors of alan-protocol 0.1.1.
func TestEncodingVectors(t *testing.T) {
	files, err := filepath.Glob(vectorDir + "/encoding/*.json")
	if err != nil || len(files) != 6 {
		t.Fatalf("%d encoding vectors: %v", len(files), err)
	}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var v struct{ Cases []encodingCase }
		if err = json.Unmarshal(raw, &v); err != nil {
			t.Fatal(err)
		}
		if len(v.Cases) == 0 {
			t.Fatalf("%s has no cases", file)
		}
		for _, c := range v.Cases {
			t.Run(strings.TrimSuffix(filepath.Base(file), ".json")+"/"+c.Name, func(t *testing.T) { runEncodingCase(t, c) })
		}
	}
}

func runEncodingCase(t *testing.T, c encodingCase) {
	want := c.Expect.Result
	switch c.Op {
	case "write":
		// The value lists its members in no particular order, so it is read as
		// a canonical document and written back by this package's own encoder.
		sorted := jsontext.Value(bytes.Clone(c.Args.Value))
		if err := sorted.Canonicalize(); err != nil {
			t.Fatal(err)
		}
		got, err := rewrite(c.Args.Document, sorted)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want.UTF8 || len(got) != want.Length {
			t.Fatalf("wrote %d bytes %s\nwant %d bytes %s", len(got), got, want.Length, want.UTF8)
		}
		if c.Args.Document == "program" && ProgramIdentity(got) != want.Identity {
			t.Fatalf("identity %s, want %s", ProgramIdentity(got), want.Identity)
		}
	case "read":
		var raw []byte
		if c.Args.Bytes.UTF8 != nil {
			raw = []byte(*c.Args.Bytes.UTF8)
		} else {
			var err error
			if raw, err = hex.DecodeString(*c.Args.Bytes.Hex); err != nil {
				t.Fatal(err)
			}
		}
		before := bytes.Clone(raw)
		got, err := rewrite(c.Args.Document, raw)
		if !bytes.Equal(raw, before) {
			t.Fatal("reading changed the submitted bytes")
		}
		if !want.Accepted {
			if c.Expect.Error != "invalid" || !errors.Is(err, ErrInvalid) {
				t.Fatalf("error %v, want %s", err, c.Expect.Error)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatalf("read %s but wrote %s", raw, got)
		}
		if c.Args.Document == "program" && ProgramIdentity(raw) != want.Identity {
			t.Fatalf("identity %s, want %s", ProgramIdentity(raw), want.Identity)
		}
	case "identity":
		var got string
		var err error
		switch a := c.Args; a.Type {
		case "intent":
			got, err = IntentIdentity(a.Subject, a.Generation, a.Sequence, a.Ordinal)
		case "observation":
			got, err = ObservationIdentity(a.Kind, a.LogicalID)
		case "external_key":
			got, err = ExternalKey(a.Namespace, a.IntentIdentity)
		default:
			t.Fatalf("unknown identity %q", a.Type)
		}
		if err != nil || got != want.UTF8 {
			t.Fatalf("%s %v\nwant %s", got, err, want.UTF8)
		}
	default:
		t.Fatalf("unknown operation %q", c.Op)
	}
}

// rewrite reads a document and encodes what it read.
func rewrite(document string, raw []byte) ([]byte, error) {
	switch document {
	case "program":
		p, err := DecodeProgram(raw)
		if err != nil {
			return nil, err
		}
		return EncodeProgram(p)
	case "payload":
		values, err := DecodeValues(raw, MaxPayloadBytes)
		if err != nil {
			return nil, err
		}
		return EncodeValues(values, MaxPayloadBytes)
	}
	return nil, errors.New("unknown document " + document)
}

func TestProgramLimits(t *testing.T) {
	end := Instruction{Op: "end", Outcome: "succeeded"}
	record := func(fields int) Record {
		r := Record{}
		for i := range fields {
			r[strings.Repeat("f", i+1)] = FieldType{Kind: IntKind}
		}
		return r
	}
	allowed := func(n int) Program {
		var list []string
		for i := range n {
			list = append(list, strings.Repeat("a", i))
		}
		return Program{Output: Record{"f": {Kind: StrKind, MaxBytes: 300, Allowed: list}}, Code: []Instruction{end}}
	}
	named := func(n int) Program {
		return Program{Inputs: map[string]Record{strings.Repeat("n", n): {}}, Code: []Instruction{end}}
	}
	sized := func(n int) Program {
		p := Program{Code: []Instruction{{Op: "set", Dst: "x", A: Operand{Lit: Str("")}}, end}}
		b, err := p.append(nil)
		if err != nil {
			t.Fatal(err)
		}
		p.Code[0].A.Lit.Str = strings.Repeat("s", n-len(b))
		return p
	}
	bound := func(n int) Program {
		return Program{Output: Record{"f": {Kind: StrKind, MaxBytes: n}}, Code: []Instruction{end}}
	}
	for name, c := range map[string]struct {
		make   func(int) Program
		limit  int
		atMost bool // the limit is a maximum
	}{
		"fields":            {func(n int) Program { return Program{Output: record(n), Code: []Instruction{end}} }, MaxFields, true},
		"allowed":           {allowed, MaxAllowed, true},
		"name":              {named, MaxIdentifierBytes, true},
		"name minimum":      {named, 1, false},
		"instructions":      {func(n int) Program { return Program{Code: slices.Repeat([]Instruction{{Op: "jump"}}, n)} }, MaxInstructions, true},
		"code minimum":      {func(n int) Program { return Program{Code: slices.Repeat([]Instruction{{Op: "jump"}}, n)} }, 1, false},
		"bytes":             {sized, MaxProgramBytes, true},
		"max_bytes":         {bound, MaxStringBytes, true},
		"max_bytes minimum": {bound, 1, false},
	} {
		past := c.limit + 1
		if !c.atMost {
			past = c.limit - 1
		}
		if b, err := EncodeProgram(c.make(c.limit)); err != nil {
			t.Errorf("%s at the limit: %v", name, err)
		} else if name == "bytes" && len(b) != MaxProgramBytes {
			t.Errorf("%s: the fixture has %d bytes", name, len(b))
		}
		if _, err := EncodeProgram(c.make(past)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s past the limit: %v", name, err)
		}
	}
}

func TestValueLimits(t *testing.T) {
	overhead := len(`{"a":{"str":""}}`)
	for _, limit := range []int{MaxPayloadBytes, MaxDataBytes} {
		at := map[string]Value{"a": Str(strings.Repeat("s", limit-overhead))}
		b, err := EncodeValues(at, limit)
		if err != nil || len(b) != limit {
			t.Fatalf("%d bytes: %v", len(b), err)
		}
		if got, err := DecodeValues(b, limit); err != nil || !maps.Equal(got, at) {
			t.Fatalf("at the limit: %v", err)
		}
		if _, err = EncodeValues(at, limit-1); !errors.Is(err, ErrInvalid) {
			t.Errorf("encode past the limit: %v", err)
		}
		if _, err = DecodeValues(b, limit-1); !errors.Is(err, ErrInvalid) {
			t.Errorf("decode past the limit: %v", err)
		}
	}
}

// Rules that relate one part of a program to another (PROG-4).
func TestIllFormedPrograms(t *testing.T) {
	end := Instruction{Op: "end", Outcome: "succeeded"}
	program := func(in Instruction) Program {
		return Program{
			Inputs:  map[string]Record{"in": {"x": {Kind: IntKind}, "y": {Kind: IntKind}}},
			Effects: map[string]Effect{"e": {Capability: "c", Input: Record{"x": {Kind: IntKind}}, Output: Record{"z": {Kind: IntKind}}}},
			Code:    []Instruction{in, end},
		}
	}
	one := Operand{Lit: Int(1)}
	for name, c := range map[string]struct {
		in Instruction
		ok bool
	}{
		"last target":          {Instruction{Op: "jump", Target: 1}, true},
		"target out of range":  {Instruction{Op: "jump", Target: 2}, false},
		"otherwise":            {Instruction{Op: "branch", A: one, B: one, Otherwise: 2}, false},
		"request":              {Instruction{Op: "request", Effect: "e", Dst: "d", Payload: map[string]Operand{"x": one}}, true},
		"request undeclared":   {Instruction{Op: "request", Effect: "f", Dst: "d", Payload: map[string]Operand{"x": one}}, false},
		"request field":        {Instruction{Op: "request", Effect: "e", Dst: "d", Payload: map[string]Operand{"w": one}}, false},
		"request no field":     {Instruction{Op: "request", Effect: "e", Dst: "d"}, false},
		"receive":              {Instruction{Op: "receive", Obligation: "in", Bind: map[string]string{"x": "a", "y": "b"}}, true},
		"receive undeclared":   {Instruction{Op: "receive", Obligation: "out"}, false},
		"receive field":        {Instruction{Op: "receive", Obligation: "in", Bind: map[string]string{"valid": "a"}}, false},
		"receive one variable": {Instruction{Op: "receive", Obligation: "in", Bind: map[string]string{"x": "a", "y": "a"}}, false},
		"await":                {Instruction{Op: "await", Effect: "e", Request: "d", Bind: map[string]string{"z": "a", "valid": "b", "disposition": "c"}}, true},
		"await undeclared":     {Instruction{Op: "await", Effect: "f", Request: "d"}, false},
		"await field":          {Instruction{Op: "await", Effect: "e", Request: "d", Bind: map[string]string{"x": "a"}}, false},
		"outcome":              {Instruction{Op: "end", Outcome: "done"}, false},
		"operation":            {Instruction{Op: "halt"}, false},
	} {
		_, err := EncodeProgram(program(c.in))
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// compareNames against the definition: the UTF-16 code units, in order.
func TestCompareNames(t *testing.T) {
	alphabet := []rune{'a', 'b', 0xE9, 0xD7FF, 0xE000, 0xFFFD, 0xFFFF, 0x10000, 0x103FF, 0x10400, 0x10FFFF}
	r := rand.New(rand.NewPCG(1, 2))
	word := func() string {
		s := make([]rune, r.IntN(4))
		for i := range s {
			s[i] = alphabet[r.IntN(len(alphabet))]
		}
		return string(s)
	}
	for range 100_000 {
		a, b := word(), word()
		if got, want := compareNames(a, b), slices.Compare(utf16.Encode([]rune(a)), utf16.Encode([]rune(b))); got != want {
			t.Fatalf("compare %q and %q: %d, want %d", a, b, got, want)
		}
	}
}

// Whatever DecodeProgram accepts, the encoder writes back byte for byte.
func FuzzDecodeProgram(f *testing.F) {
	files, err := filepath.Glob(vectorDir + "/*/*.json")
	if err != nil {
		f.Fatal(err)
	}
	seeds := 0
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			f.Fatal(err)
		}
		var v struct{ Programs map[string]jsontext.Value }
		if err = json.Unmarshal(raw, &v); err != nil {
			f.Fatal(err)
		}
		for _, p := range v.Programs {
			if err = p.Canonicalize(); err != nil {
				f.Fatal(err)
			}
			if _, err = DecodeProgram(p); err == nil {
				seeds++
				f.Add([]byte(p))
			}
		}
	}
	if seeds < 50 {
		f.Fatalf("only %d valid programs in the vectors", seeds)
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		p, err := DecodeProgram(raw)
		if err != nil {
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("unclassified: %v", err)
			}
			return
		}
		if got, err := EncodeProgram(p); err != nil || !bytes.Equal(got, raw) {
			t.Fatalf("read %s but wrote %s: %v", raw, got, err)
		}
	})
}

// ENC-24: an external key may be longer than an identifier when the
// identifiers it is made of are not, and only in its canonical spelling.
func TestCheckTransportIdentity(t *testing.T) {
	at := strings.Repeat("a", MaxIdentifierBytes)
	key := func(namespace, subject string) string {
		id, err := IntentIdentity(subject, 1, 2, 0)
		if err != nil {
			t.Fatal(err)
		}
		k, err := ExternalKey(namespace, id)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	long := key(at, at)
	for name, tc := range map[string]struct {
		id string
		ok bool
	}{
		"identifier at the limit":       {at, true},
		"identifier over the limit":     {at + "a", false},
		"empty":                         {"", false},
		"external key":                  {long, true},
		"external key, long namespace":  {key(at+"a", at), false},
		"external key, long subject":    {key(at, at+"a"), false},
		"external key, trailing space":  {long + " ", false},
		"external key, escaped letter":  {strings.Replace(long, "aaa", `\u0061aa`, 1), false},
		"external key, another tag":     {strings.Replace(long, "enc-1", "enc-2", 1), false},
		"external key, negative number": {strings.Replace(long, ",2,0]", ",-2,0]", 1), false},
		"external key, fraction":        {strings.Replace(long, ",2,0]", ",2.0,0]", 1), false},
	} {
		if err := CheckTransportIdentity(tc.id); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
	for n, ok := range map[int64]bool{-1: false, 0: true, 1<<53 - 1: true, 1 << 53: false} {
		if err := CheckStructural(n); (err == nil) != ok {
			t.Errorf("%d: %v", n, err)
		}
	}
}
