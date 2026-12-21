package executor_test

// Go characterization vectors (docs/protocol-conformance.md). They record what
// this implementation does and are not normative: expected outcomes for
// conformance come from the protocol specification, not from this file.
//
// TestGoCharacterization computes every vector in characterization/go from this
// Go implementation and fails if the committed files differ. Regenerate the
// JSON with
//
//	go test ./internal/executor -run TestGoCharacterization -args -update-characterization
//
// and review the diff: a changed vector means Go's observable behavior
// changed.
// The store fixtures are made once and kept: a store has a random namespace,
// so remaking it changes every byte. Make them again only on purpose, with
// -update-characterization-stores (which implies -update-characterization).

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var (
	updateCharacterization       = flag.Bool("update-characterization", false, "rewrite characterization/go from this implementation")
	updateCharacterizationStores = flag.Bool("update-characterization-stores", false, "remake the characterization store fixtures (changes every byte)")
)

// characterizationNotice is written into every file so that no copy of it can
// be read as conformance evidence.
const characterizationNotice = "NOT NORMATIVE. Records what the Go runtime did when generated; computed from it, not reviewed. Not conformance vectors and not evidence of protocol conformance. The protocol and its normative vectors are in alan-protocol."

const (
	characterizationDir    = "../../characterization/go"
	characterizationFormat = "alan-go-characterization/v1"
)

func TestGoCharacterization(t *testing.T) {
	if *updateCharacterizationStores {
		makeConformanceStores(t)
	}
	reducePrograms = programTable{}
	suites := []struct {
		name    string
		vectors []map[string]any
	}{
		{"values", valueVectors(t)},
		{"programs", programVectors(t)},
		{"reduce", reduceVectors(t)},
		{"stores", storeVectors(t)},
	}
	manifest := map[string]any{"format": characterizationFormat, "normative": false, "notice": characterizationNotice, "implementation": "github.com/Bourne-Intelligence-Group/alan", "suites": []any{}}
	for _, s := range suites {
		body := map[string]any{"format": characterizationFormat, "normative": false, "notice": characterizationNotice, "suite": s.name, "vectors": s.vectors}
		if s.name == "reduce" {
			body["programs"] = reducePrograms
		}
		raw := encodeVectors(t, body)
		file := s.name + ".json"
		checkConformanceFile(t, file, raw)
		sum := sha256.Sum256(raw)
		manifest["suites"] = append(manifest["suites"].([]any), map[string]any{"suite": s.name, "file": file, "vectors": len(s.vectors), "sha256": hex.EncodeToString(sum[:])})
	}
	checkConformanceFile(t, "manifest.json", encodeVectors(t, manifest))
}

func checkConformanceFile(t *testing.T, name string, raw []byte) {
	t.Helper()
	path := filepath.Join(characterizationDir, name)
	if *updateCharacterization || *updateCharacterizationStores {
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v (regenerate with -args -update-characterization)", name, err)
	}
	if !bytes.Equal(have, raw) {
		t.Fatalf("%s no longer matches this implementation; review the change and regenerate with -args -update-characterization", name)
	}
}

// encodeVectors writes indented JSON without HTML escaping, so the canonical
// strings inside vectors stay readable. Map keys are sorted by encoding/json.
func encodeVectors(t *testing.T, v any) []byte {
	t.Helper()
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	e.SetIndent("", "  ")
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func canonical(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// errorClasses names every sentinel the error matches. Messages are not part
// of the contract; the set of classes is.
func errorClasses(err error) []string {
	out := []string{}
	for _, c := range []struct {
		name string
		err  error
	}{
		{"closed", executor.ErrClosed},
		{"corrupt", executor.ErrCorrupt},
		{"ineligible", executor.ErrIneligible},
		{"limit", executor.ErrLimit},
		{"version", executor.ErrVersion},
	} {
		if errors.Is(err, c.err) {
			out = append(out, c.name)
		}
	}
	if len(out) == 0 {
		out = append(out, "invalid")
	}
	return out
}

// bytesField puts input bytes in "input" when they are valid UTF-8 and in
// "input_hex" otherwise.
func bytesField(v map[string]any, raw []byte) {
	if utf8.Valid(raw) {
		v["input"] = string(raw)
	} else {
		v["input_hex"] = hex.EncodeToString(raw)
	}
}

// valueVectors: decoding one schema.Value from JSON bytes, and its canonical
// re-encoding. Most cases pin a behavior of Go's encoding/json that another
// language's JSON library does differently.
func valueVectors(t *testing.T) []map[string]any {
	list := schema.List(
		map[string]schema.Value{"id": schema.Int(1), "name": schema.Text("a")},
		map[string]schema.Value{"id": schema.Int(2), "name": schema.Text("b")},
	)
	listJSON := canonical(t, list)
	cases := []struct {
		id, note string
		raw      []byte
	}{
		{"int/canonical", "canonical integer", []byte(`{"Kind":"int","Number":42,"Text":"","Flag":false}`)},
		{"int/max", "int64 maximum survives exactly", []byte(`{"Kind":"int","Number":9223372036854775807,"Text":"","Flag":false}`)},
		{"int/min", "int64 minimum survives exactly", []byte(`{"Kind":"int","Number":-9223372036854775808,"Text":"","Flag":false}`)},
		{"int/overflow", "one past int64 maximum is rejected", []byte(`{"Kind":"int","Number":9223372036854775808,"Text":"","Flag":false}`)},
		{"int/fraction", "a JSON number with a fraction is rejected for an integer", []byte(`{"Kind":"int","Number":1.0,"Text":"","Flag":false}`)},
		{"int/exponent", "a JSON number with an exponent is rejected for an integer", []byte(`{"Kind":"int","Number":1e2,"Text":"","Flag":false}`)},
		{"int/quoted", "a quoted number is rejected", []byte(`{"Kind":"int","Number":"1","Text":"","Flag":false}`)},
		{"int/missing-fields", "absent fields take zero values; the value is still valid", []byte(`{"Kind":"int","Number":7}`)},
		{"int/field-order", "field order does not matter; the canonical form orders by declaration", []byte(`{"Flag":false,"Text":"","Number":3,"Kind":"int"}`)},
		{"keys/lowercase", "field names match case-insensitively", []byte(`{"kind":"int","number":5,"text":"","flag":false}`)},
		{"keys/case-twins", "two spellings of one field are not duplicates to the strict check; the later one wins", []byte(`{"Kind":"string","kind":"int","Number":9,"Text":"","Flag":false}`)},
		{"keys/duplicate", "an exactly repeated key is rejected", []byte(`{"Kind":"int","Kind":"int","Number":1,"Text":"","Flag":false}`)},
		{"keys/unknown", "an unknown field is rejected", []byte(`{"Kind":"int","Number":1,"Text":"","Flag":false,"Extra":1}`)},
		{"null/field", "null leaves a field at its zero value", []byte(`{"Kind":"int","Number":null,"Text":"","Flag":false}`)},
		{"null/kind", "a null Kind decodes, but the value is not valid", []byte(`{"Kind":null,"Number":0,"Text":"","Flag":false}`)},
		{"string/html", "<, > and & are written as \\u003c, \\u003e and \\u0026", []byte(`{"Kind":"string","Number":0,"Text":"a<b>&c","Flag":false}`)},
		{"string/line-separators", "U+2028 and U+2029 are written escaped", []byte("{\"Kind\":\"string\",\"Number\":0,\"Text\":\"x\u2028y\u2029z\",\"Flag\":false}")},
		{"string/escapes", "escaped input is written with the shortest escapes Go uses", []byte(`{"Kind":"string","Number":0,"Text":"\u0041\/\t\u00e9\ud83d\ude00","Flag":false}`)},
		{"string/control", "control characters other than \\n \\r \\t are written as \\u00XX", []byte(`{"Kind":"string","Number":0,"Text":"\u0001\u001f\b\f","Flag":false}`)},
		{"string/lone-surrogate", "a lone surrogate escape decodes to U+FFFD", []byte(`{"Kind":"string","Number":0,"Text":"\ud800","Flag":false}`)},
		{"string/invalid-utf8", "raw bytes that are not UTF-8 are rejected", []byte("{\"Kind\":\"string\",\"Number\":0,\"Text\":\"\xff\",\"Flag\":false}")},
		{"string/with-number", "a string with a nonzero Number decodes but is not valid", []byte(`{"Kind":"string","Number":1,"Text":"x","Flag":false}`)},
		{"bool/true", "boolean", []byte(`{"Kind":"bool","Number":0,"Text":"","Flag":true}`)},
		{"kind/unknown", "an unknown kind decodes but is not valid", []byte(`{"Kind":"float","Number":0,"Text":"","Flag":false}`)},
		{"list/canonical", "a list of flat records", []byte(listJSON)},
		{"json/trailing", "a second JSON value after the first is rejected", []byte(`{"Kind":"int","Number":1,"Text":"","Flag":false} {}`)},
		{"json/whitespace", "surrounding whitespace is accepted", []byte(" \n{\"Kind\":\"int\",\"Number\":1,\"Text\":\"\",\"Flag\":false}\t")},
	}
	out := []map[string]any{}
	for _, c := range cases {
		v := map[string]any{"id": "value/" + c.id, "note": c.note}
		bytesField(v, c.raw)
		var value schema.Value
		expect := map[string]any{}
		if err := json.Unmarshal(c.raw, &value); err != nil {
			expect["decoded"] = false
		} else {
			expect["decoded"] = true
			expect["valid"] = value.Valid()
			expect["canonical"] = canonical(t, value)
		}
		v["go_observed"] = expect
		out = append(out, v)
	}
	return out
}

// askProgram is a raw alan/1d/v1 program that uses every scalar opcode:
// set, add, branch, emit, receive (correlated by the emitted intent's ID),
// jump-free fallthrough and both end outcomes.
func askProgram() executor.Program {
	return executor.Program{Semantics: executor.SemanticVersion, Code: []executor.Instruction{
		{Op: "set", Dst: "x", A: executor.Lit(executor.Int(1))},
		{Op: "add", Dst: "x", A: executor.Ref("x"), B: executor.Ref("inc")},
		{Op: "branch", A: executor.Ref("x"), B: executor.Lit(executor.Int(42)), Target: 3, Otherwise: 7},
		{Op: "emit", Dst: "req", Effect: &executor.Effect{Kind: "message", Target: executor.Lit(executor.Text("peer")), Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text("ask")), Payload: map[string]executor.Operand{"q": executor.Ref("x"), "who": executor.Lit(executor.Text("<me>"))}}},
		{Op: "receive", Match: &executor.Match{Kind: "message", Provenance: "response", Source: executor.Lit(executor.Text("peer")), Generation: executor.Lit(executor.Int(1)), Obligation: executor.Lit(executor.Text("ask")), Operation: executor.Ref("req")}, Bind: map[string]string{"answer": "a"}},
		{Op: "jump", Target: 6},
		{Op: "end", Outcome: "failed"},
		{Op: "end", Outcome: "succeeded"},
	}}
}

func programBytes(t *testing.T, p executor.Program) []byte {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func programID(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// programVectors: decoding and validating retained program bytes.
func programVectors(t *testing.T) []map[string]any {
	ask := programBytes(t, askProgram())
	welcome := welcomeArtifact(t).Bytes()
	badOp := askProgram()
	badOp.Code[0].Op = "nop"
	badTarget := askProgram()
	badTarget.Code[2].Target = 99
	badEnd := askProgram()
	badEnd.Code[6].Outcome = "maybe"
	version := askProgram()
	version.Semantics = "alan/0z/v1"
	empty := executor.Program{Semantics: executor.SemanticVersion, Code: []executor.Instruction{}}
	reordered := []byte(`{"Code":[{"Outcome":"succeeded","Op":"end","Dst":"","A":{"Ref":"","Literal":null,"Offset":null},"B":{"Ref":"","Literal":null,"Offset":null},"Target":0,"Otherwise":0,"Match":null,"Bind":null,"Effect":null,"Updates":null}],"Semantics":"alan/1d/v1"}`)
	minimal := []byte(`{"Semantics":"alan/1d/v1","Code":[{"Op":"end","Outcome":"succeeded"}]}`)
	cases := []struct {
		id, note string
		raw      []byte
	}{
		{"raw/ask", "raw program using every scalar opcode", ask},
		{"author/welcome", "the getting-started welcomer as author.Compile writes it", welcome},
		{"raw/minimal", "omitted fields take zero values; the program ID is the hash of these bytes, not of the canonical form", minimal},
		{"raw/reordered", "field order does not matter to decoding", reordered},
		{"reject/unknown-opcode", "unknown opcode", programBytes(t, badOp)},
		{"reject/branch-target", "branch target outside the program", programBytes(t, badTarget)},
		{"reject/end-outcome", "end outcome other than succeeded or failed", programBytes(t, badEnd)},
		{"reject/semantics", "unsupported semantics string", programBytes(t, version)},
		{"reject/empty", "a program needs at least one instruction", programBytes(t, empty)},
		{"reject/unknown-field", "unknown field", []byte(`{"Semantics":"alan/1d/v1","Code":[{"Op":"end","Outcome":"succeeded"}],"Extra":true}`)},
		{"reject/trailing", "a second JSON value after the program", append(append([]byte{}, minimal...), []byte(" {}")...)},
		{"reject/duplicate-instruction-key", "a repeated key: unlike values, programs do not reject it, the later one wins", []byte(`{"Semantics":"alan/1d/v1","Code":[{"Op":"set","Op":"end","Outcome":"succeeded"}]}`)},
	}
	out := []map[string]any{}
	for _, c := range cases {
		v := map[string]any{"id": "program/" + c.id, "note": c.note}
		bytesField(v, c.raw)
		expect := map[string]any{"program_id": programID(c.raw)}
		p, err := executor.DecodeProgramForCharacterization(c.raw)
		if err != nil {
			expect["accepted"] = false
			expect["errors"] = errorClasses(err)
		} else {
			expect["accepted"] = true
			expect["semantics"] = p.Semantics
			expect["canonical"] = canonical(t, p)
		}
		v["go_observed"] = expect
		out = append(out, v)
	}
	return out
}

type reduceCase struct {
	id, note    string
	raw         []byte // retained program bytes; the encoding of program when nil
	program     executor.Program
	projection  executor.Projection
	observation *executor.Observation
	run         executor.RunID
	sequence    int64
	limits      executor.Limits
}

// programTable collects the program bytes that reduce vectors name by ID.
type programTable map[string]string

func (m programTable) add(raw []byte) string {
	id := programID(raw)
	m[id] = string(raw)
	return id
}

var reducePrograms = programTable{}

func reduceVector(t *testing.T, c reduceCase) (map[string]any, executor.Reduction, error) {
	t.Helper()
	if c.raw == nil {
		c.raw = programBytes(t, c.program)
	}
	v := map[string]any{
		"id":         "reduce/" + c.id,
		"note":       c.note,
		"program_id": reducePrograms.add(c.raw),
		"projection": canonical(t, c.projection),
		"run":        map[string]any{"subject": c.run.Subject, "generation": c.run.Generation},
		"sequence":   c.sequence,
		"limits":     map[string]any{"max_program_bytes": c.limits.MaxProgramBytes, "max_data_bytes": c.limits.MaxDataBytes, "max_observation_bytes": c.limits.MaxObservationBytes, "max_output_bytes": c.limits.MaxOutputBytes},
	}
	if c.observation != nil {
		v["observation"] = canonical(t, *c.observation)
	} else {
		v["observation"] = nil
	}
	r, err := executor.Reduce(c.program, c.projection, c.observation, c.run, c.sequence, c.limits)
	if err != nil {
		v["go_observed"] = map[string]any{"ok": false, "errors": errorClasses(err)}
	} else {
		v["go_observed"] = map[string]any{"ok": true, "successor": canonical(t, r.Projection), "intents": canonical(t, r.Intents)}
	}
	return v, r, err
}

// trace reduces from an initial projection until the run closes, answering
// each receive with respond(projection). Every step is one vector.
func trace(t *testing.T, name, note string, p executor.Program, initial executor.Projection, run executor.RunID, respond func(executor.Projection) *executor.Observation) []map[string]any {
	t.Helper()
	out := []map[string]any{}
	s := initial
	for seq := int64(1); s.Status == "open"; seq++ {
		if seq > 64 {
			t.Fatalf("%s: trace does not terminate", name)
		}
		var o *executor.Observation
		if p.Code[s.PC].Op == "receive" {
			o = respond(s)
		}
		v, r, err := reduceVector(t, reduceCase{id: fmt.Sprintf("%s/%d", name, seq), note: note, program: p, projection: s, observation: o, run: run, sequence: seq, limits: executor.DefaultLimits()})
		if err != nil {
			t.Fatalf("%s step %d: %v", name, seq, err)
		}
		out = append(out, v)
		s = r.Projection
	}
	return out
}

func reduceVectors(t *testing.T) []map[string]any {
	run := executor.RunID{Subject: "asker", Generation: 1}
	answer := func(s executor.Projection) *executor.Observation {
		return &executor.Observation{ID: "obs-1", Run: run, Kind: "message", Provenance: "response", Source: "peer", SourceGeneration: 1, Obligation: "ask", Operation: s.Data["req"].Text, Payload: map[string]executor.Value{"answer": executor.Text("forty-two <&>")}}
	}
	p := askProgram()
	out := trace(t, "ask/succeeds", "raw program, branch taken, message answered", p,
		executor.Projection{PC: 0, Status: "open", Data: map[string]executor.Value{"inc": executor.Int(41)}}, run, answer)
	out = append(out, trace(t, "ask/fails", "raw program, branch not taken", p,
		executor.Projection{PC: 0, Status: "open", Data: map[string]executor.Value{"inc": executor.Int(0)}}, run, answer)...)

	// Single-step cases, mostly rejections. The waiting projection is the
	// state at the receive in ask/succeeds.
	waiting := executor.Projection{PC: 4, Status: "open", Data: map[string]executor.Value{"inc": executor.Int(41), "x": executor.Int(42), "req": executor.Text(`["asker",1,4,0]`)}}
	good := answer(waiting)
	with := func(f func(*executor.Observation)) *executor.Observation {
		o := *good
		o.Payload = map[string]executor.Value{"answer": good.Payload["answer"]}
		f(&o)
		return &o
	}
	limits := func(f func(*executor.Limits)) executor.Limits { l := executor.DefaultLimits(); f(&l); return l }
	version := askProgram()
	version.Semantics = "alan/0z/v1"
	d := executor.DefaultLimits()
	cases := []reduceCase{
		{id: "accept/extra-payload", note: "payload fields that are not bound are ignored", program: p, projection: waiting, observation: with(func(o *executor.Observation) { o.Payload["extra"] = schema.Bool(true) }), run: run, sequence: 5, limits: d},
		{id: "accept/offset", note: "an operand offset adds to an integer", program: executor.Program{Semantics: executor.SemanticVersion, Code: []executor.Instruction{{Op: "set", Dst: "y", A: executor.Operand{Ref: "x", Offset: ptr(int64(-50))}}, {Op: "end", Outcome: "succeeded"}}}, projection: executor.Projection{PC: 0, Status: "open", Data: map[string]executor.Value{"x": executor.Int(8)}}, run: run, sequence: 1, limits: d},
		{id: "reject/closed", note: "a closed run does not reduce", program: p, projection: executor.Projection{PC: 7, Status: "succeeded", Data: map[string]executor.Value{}}, run: run, sequence: 9, limits: d},
		{id: "reject/observation-not-receiving", note: "an observation offered to a non-receive instruction", program: p, projection: executor.Projection{PC: 0, Status: "open", Data: map[string]executor.Value{"inc": executor.Int(41)}}, observation: good, run: run, sequence: 1, limits: d},
		{id: "reject/receive-without-observation", note: "a receive needs an observation", program: p, projection: waiting, run: run, sequence: 5, limits: d},
		{id: "reject/wrong-run", note: "an observation for another generation", program: p, projection: waiting, observation: with(func(o *executor.Observation) { o.Run.Generation = 2 }), run: run, sequence: 5, limits: d},
		{id: "reject/wrong-operation", note: "an answer correlated to another request", program: p, projection: waiting, observation: with(func(o *executor.Observation) { o.Operation = `["asker",1,3,0]` }), run: run, sequence: 5, limits: d},
		{id: "reject/wrong-provenance", note: "provenance must match", program: p, projection: waiting, observation: with(func(o *executor.Observation) { o.Provenance = "request" }), run: run, sequence: 5, limits: d},
		{id: "reject/unbound-field", note: "a bound field missing from the payload", program: p, projection: waiting, observation: with(func(o *executor.Observation) { delete(o.Payload, "answer") }), run: run, sequence: 5, limits: d},
		{id: "reject/add-overflow", note: "integer overflow is a limit error", program: p, projection: executor.Projection{PC: 1, Status: "open", Data: map[string]executor.Value{"x": executor.Int(1), "inc": executor.Int(math.MaxInt64)}}, run: run, sequence: 2, limits: d},
		{id: "reject/missing-reference", note: "a reference to absent data", program: p, projection: executor.Projection{PC: 1, Status: "open", Data: map[string]executor.Value{"x": executor.Int(1)}}, run: run, sequence: 2, limits: d},
		{id: "reject/type-mismatch", note: "add needs integers", program: p, projection: executor.Projection{PC: 1, Status: "open", Data: map[string]executor.Value{"x": executor.Int(1), "inc": executor.Text("1")}}, run: run, sequence: 2, limits: d},
		{id: "reject/sequence-zero", note: "sequences start at 1", program: p, projection: executor.Projection{PC: 0, Status: "open", Data: map[string]executor.Value{}}, run: run, sequence: 0, limits: d},
		{id: "reject/pc-range", note: "program counter outside the program", program: p, projection: executor.Projection{PC: 8, Status: "open", Data: map[string]executor.Value{}}, run: run, sequence: 1, limits: d},
		{id: "reject/semantics", note: "unsupported semantics", program: version, projection: executor.Projection{PC: 0, Status: "open", Data: map[string]executor.Value{}}, run: run, sequence: 1, limits: d},
		{id: "reject/observation-bytes", note: "an observation over MaxObservationBytes is ineligible", program: p, projection: waiting, observation: good, run: run, sequence: 5, limits: limits(func(l *executor.Limits) { l.MaxObservationBytes = 64 })},
		{id: "reject/output-bytes", note: "intents over MaxOutputBytes", program: p, projection: executor.Projection{PC: 3, Status: "open", Data: map[string]executor.Value{"x": executor.Int(42)}}, run: run, sequence: 4, limits: limits(func(l *executor.Limits) { l.MaxOutputBytes = 64 })},
		{id: "reject/data-bytes", note: "a projection over MaxDataBytes", program: p, projection: waiting, observation: good, run: run, sequence: 5, limits: limits(func(l *executor.Limits) { l.MaxDataBytes = 96 })},
		{id: "reject/program-bytes", note: "a program over MaxProgramBytes", program: p, projection: waiting, observation: good, run: run, sequence: 5, limits: limits(func(l *executor.Limits) { l.MaxProgramBytes = 128 })},
	}
	for _, c := range cases {
		v, _, _ := reduceVector(t, c)
		out = append(out, v)
	}
	out = append(out, storeTraces(t)...)
	return out
}

func ptr[T any](v T) *T { return &v }

// The store fixtures run the getting-started welcomer (docs/getting-started.md)
// in a default store: one input, one adapter call, a branch on its result.
var (
	welcomeSignup = schema.Record{"email": {Kind: "string", MaxBytes: 128}, "name": {Kind: "string", MaxBytes: 64}}
	welcomeSent   = schema.Record{"message_id": {Kind: "string", MaxBytes: 160}}
	welcomeRun    = runtime.RunID{Subject: "welcomer", Generation: 1}
)

func welcomeArtifact(t *testing.T) author.Artifact {
	t.Helper()
	a, err := author.Compile(author.Definition{
		Name:    "welcome",
		Outputs: welcomeSent,
		Ports:   map[string]author.Port{"signups": {Peer: "local", Local: true, Obligation: "signup", Receive: welcomeSignup}},
		Effects: map[string]author.Effect{"send_welcome": {Capability: "mail", Input: welcomeSignup, Output: welcomeSent}},
		Steps: []author.Step{
			author.Receive("signups", map[string]string{"email": "email", "name": "name"}),
			author.Request("welcome", "send_welcome", map[string]author.Expr{"email": author.Var("email"), "name": author.Var("name")}, nil),
			author.Await("send_welcome", "welcome", map[string]string{"message_id": "message_id", schema.ResultValid: "delivered"}),
			author.IfEqual(author.Var("delivered"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// characterizationStores names each fixture and how its adapter answers.
var characterizationStores = []struct {
	name, note string
	answer     func(context.Context, effects.Request) (map[string]schema.Value, error)
}{
	{"welcome-delivered", "the call returns a result; the run succeeds", func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"message_id": schema.Text("welcome/" + r.Payload["email"].Text)}, nil
	}},
	{"welcome-unknown", "the call fails after it may have sent; the outcome is unknown and the run waits at its await", func(context.Context, effects.Request) (map[string]schema.Value, error) {
		return nil, errors.New("connection reset after write")
	}},
	{"welcome-refused", "the adapter reports a known outcome without a result; the run fails", func(context.Context, effects.Request) (map[string]schema.Value, error) {
		return nil, effects.Known("outbox_unavailable")
	}},
}

func makeConformanceStores(t *testing.T) {
	ctx := executor.ProductionFormatsForCharacterization(context.Background())
	for _, s := range characterizationStores {
		dir := t.TempDir()
		path := filepath.Join(dir, "store.sqlite")
		p, err := author.Application{"welcomer": {Artifact: welcomeArtifact(t)}}.Provision()
		if err != nil {
			t.Fatal(err)
		}
		store, err := runtime.Create(ctx, path, p, runtime.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		if _, err = store.AdmitInput(ctx, runtime.Input{TransportID: "signup:ada", LogicalID: "signup:ada", Target: welcomeRun.Subject, Generation: welcomeRun.Generation, Obligation: "signup",
			Payload: map[string]schema.Value{"email": schema.Text("ada@example.org"), "name": schema.Text("Ada <Lovelace>")}}); err != nil {
			t.Fatal(err)
		}
		adapter := effects.Func("conformance/mail/v1", map[string]effects.ToolFunc{"send_welcome": s.answer})
		if _, err = store.Run(ctx, runtime.RunOptions{Adapters: map[string]effects.Adapter{"mail": adapter}, MaxSteps: 32, MaxDispatch: 8}); err != nil {
			t.Fatal(err)
		}
		if err = store.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(path + "-wal"); err == nil {
			t.Fatalf("%s: WAL left after close", s.name)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		z := gzip.NewWriter(&b) // zero header time and no name: same bytes for the same store
		if _, err = z.Write(raw); err != nil {
			t.Fatal(err)
		}
		if err = z.Close(); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(characterizationDir, "stores", s.name+".sqlite.gz"), b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// openFixture unpacks a fixture into a fresh directory and returns its path.
func openFixture(t *testing.T, name string) string {
	t.Helper()
	f, err := os.Open(filepath.Join(characterizationDir, "stores", name+".sqlite.gz"))
	if err != nil {
		t.Fatalf("%v (make the fixtures with -args -update-characterization-stores)", err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "store.sqlite")
	if err = os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// storeMutations are SQL edits applied to a copy of a fixture. Each is run
// against every fixture; one that matches no row is left out of that
// fixture's vectors, so each WHERE clause selects only rows it changes.
var storeMutations = []struct{ id, note, sql string }{
	{"observation-payload", "an admitted input's payload is edited", `UPDATE observations SET descriptor = CAST(replace(CAST(descriptor AS TEXT), 'ada@example.org', 'eve@example.org') AS BLOB) WHERE instr(CAST(descriptor AS TEXT), 'ada@example.org') > 0`},
	{"history-delete-last", "the last committed step is deleted", `DELETE FROM history WHERE rowid = (SELECT rowid FROM history ORDER BY sequence DESC LIMIT 1)`},
	{"history-epoch", "a committed step's epoch is changed", `UPDATE history SET epoch = epoch + 1 WHERE sequence = 1`},
	{"run-sequence", "the run's current sequence is advanced", `UPDATE runs SET sequence = sequence + 1`},
	{"program-bytes", "the retained program bytes are changed", `UPDATE programs SET bytes = CAST(CAST(bytes AS TEXT) || ' ' AS BLOB)`},
	{"format-number", "the format number is set to one no implementation knows", `UPDATE metadata SET schema_version = 9999`},
	{"admission-head", "the admission log head is removed", `DELETE FROM admission_head`},
	{"adapter-result", "a retained adapter result is edited", `UPDATE adapter_results SET descriptor = CAST(replace(CAST(descriptor AS TEXT), 'welcome/', 'forged/') AS BLOB) WHERE instr(CAST(descriptor AS TEXT), 'welcome/') > 0`},
	{"intent-delete", "a committed intent is deleted", `DELETE FROM intents WHERE rowid = (SELECT min(rowid) FROM intents)`},
}

func replayVerdict(t *testing.T, path string) map[string]any {
	t.Helper()
	r, err := runtime.Replay(context.Background(), path, runtime.DefaultLimits())
	if err != nil {
		return map[string]any{"accepted": false, "errors": errorClasses(err)}
	}
	runs := []any{}
	for _, run := range r.Runs {
		runs = append(runs, map[string]any{"subject": run.ID.Subject, "generation": run.ID.Generation, "program_id": run.ProgramID, "epoch": run.Epoch, "sequence": run.Sequence, "revision": run.Revision, "projection": canonical(t, run.Projection)})
	}
	v := map[string]any{"accepted": true, "history_count": r.HistoryCount, "intent_count": r.IntentCount, "runs": runs}
	if r.AdmissionLog != nil {
		v["admission_log"] = map[string]any{"length": r.AdmissionLog.Length, "migration_boundary": r.AdmissionLog.MigrationBoundary, "anchors": r.AdmissionLog.Anchors, "unconsumed_closed": r.AdmissionLog.UnconsumedClosed}
	}
	return v
}

func storeFormat(t *testing.T, path string) int64 {
	t.Helper()
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int64
	if err = db.QueryRow("SELECT schema_version FROM metadata").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func storeVectors(t *testing.T) []map[string]any {
	out := []map[string]any{}
	for _, s := range characterizationStores {
		path := openFixture(t, s.name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		fixture := "stores/" + s.name + ".sqlite.gz"
		base := replayVerdict(t, path)
		if base["accepted"] != true {
			t.Fatalf("%s: fixture is not accepted: %v", s.name, base)
		}
		out = append(out, map[string]any{"id": "store/" + s.name, "note": s.note, "fixture": fixture, "sqlite_sha256": programID(raw), "format": storeFormat(t, path), "mutation": nil, "go_observed": base})
		for _, m := range storeMutations {
			copyPath := openFixture(t, s.name)
			db, err := sql.Open("sqlite3", copyPath)
			if err != nil {
				t.Fatal(err)
			}
			res, err := db.Exec(m.sql)
			if err != nil {
				db.Close()
				t.Fatalf("%s/%s: %v", s.name, m.id, err)
			}
			n, _ := res.RowsAffected()
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if n == 0 {
				continue
			}
			out = append(out, map[string]any{"id": "store/" + s.name + "/" + m.id, "note": m.note, "fixture": fixture, "mutation": m.sql, "go_observed": replayVerdict(t, copyPath)})
		}
	}
	return out
}

// storeTraces turns each fixture's committed history into reduce vectors:
// the same Reduce calls Replay makes, with the program, initial projection
// and selected observations read from the store.
func storeTraces(t *testing.T) []map[string]any {
	out := []map[string]any{}
	for _, s := range characterizationStores {
		path := openFixture(t, s.name)
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		var programRaw, initialRaw []byte
		if err = db.QueryRow(`SELECT p.bytes, r.initial FROM runs r JOIN programs p ON p.id = r.program_id WHERE r.subject = ? AND r.generation = ?`, welcomeRun.Subject, welcomeRun.Generation).Scan(&programRaw, &initialRaw); err != nil {
			t.Fatal(err)
		}
		p, err := executor.DecodeProgramForCharacterization(programRaw)
		if err != nil {
			t.Fatal(err)
		}
		var s0 executor.Projection
		if err = json.Unmarshal(initialRaw, &s0); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(`SELECT h.sequence, o.descriptor FROM history h LEFT JOIN observations o ON o.id = h.selected_observation WHERE h.subject = ? AND h.generation = ? ORDER BY h.sequence`, welcomeRun.Subject, welcomeRun.Generation)
		if err != nil {
			t.Fatal(err)
		}
		type step struct {
			seq int64
			obs []byte
		}
		steps := []step{}
		for rows.Next() {
			var st step
			if err = rows.Scan(&st.seq, &st.obs); err != nil {
				t.Fatal(err)
			}
			steps = append(steps, st)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		db.Close()
		sort.Slice(steps, func(i, j int) bool { return steps[i].seq < steps[j].seq })
		state := s0
		for _, st := range steps {
			var o *executor.Observation
			if st.obs != nil {
				o = new(executor.Observation)
				if err = json.Unmarshal(st.obs, o); err != nil {
					t.Fatal(err)
				}
			}
			v, r, err := reduceVector(t, reduceCase{id: fmt.Sprintf("store/%s/%d", s.name, st.seq), note: "step " + fmt.Sprint(st.seq) + " of fixture " + s.name + "; Replay makes this call", raw: programRaw, program: p, projection: state, observation: o, run: executor.RunID(welcomeRun), sequence: st.seq, limits: executor.DefaultLimits()})
			if err != nil {
				t.Fatalf("%s step %d: %v", s.name, st.seq, err)
			}
			out = append(out, v)
			state = r.Projection
		}
	}
	return out
}
