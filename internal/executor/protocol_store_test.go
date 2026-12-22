package executor

// Protocol stores beyond the vectors: every vector in every format that has
// the vector's features, the options, and each limit where the runtime's own
// JSON is much larger than the canonical bytes the limit counts.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
)

// A vector's outcome does not depend on a profile feature it does not use, so
// each vector, crash steps included, must also pass with the feature added.
// The exception releases a call in a store without release, to be refused.
func TestProtocolVectorsInEveryFormat(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(protocolRoot, "vectors", "*", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatal(err, len(paths))
	}
	for _, extra := range [][]string{{"release"}, {"peer_settlement"}, {"release", "peer_settlement"}} {
		for _, path := range paths {
			if filepath.Base(filepath.Dir(path)) == "encoding" {
				continue
			}
			v := loadProtocolVector(t, path)
			if v.ID == "v0.1/peer/adopt-admitted" && extra[0] == "release" {
				continue
			}
			t.Run(strings.Join(extra, "+")+"/"+v.ID, func(t *testing.T) {
				if verdict := runProtocolVector(t, v, extra...); verdict.Verdict != "pass" {
					t.Errorf("%s: %s", verdict.Verdict, verdict.Detail)
				}
			})
		}
	}
}

// protocolText is a program document from its JSON text in any layout.
func protocolText(t *testing.T, text string) Artifact {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		t.Fatal(err)
	}
	a, err := pProgram(doc)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// protocolProvision is one run of a program with all its inputs and effects
// permitted.
func protocolProvision(t *testing.T, a Artifact, data map[string]Value) Provision {
	t.Helper()
	p := Provision{Protocol: ProtocolVersion, Programs: []Artifact{a},
		Subjects: []Subject{{ID: "r", Generation: 1, Revision: 1, Owner: "owner"}},
		Runs:     []InitialRun{{ID: RunID{"r", 1}, ProgramID: a.ID, Projection: Projection{Status: "open", Data: data}}}}
	doc, err := protocol.DecodeProgram(a.Bytes)
	if err != nil {
		return p
	}
	for name := range doc.Inputs {
		p.Permissions = append(p.Permissions, Permission{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: name})
	}
	for name, e := range doc.Effects {
		p.Permissions = append(p.Permissions, Permission{Kind: "adapter", Source: "r", Target: e.Capability, Operation: name, Revision: 1, Obligation: name})
	}
	return p
}

const protocolEcho = `{"semantics":"alan-protocol/program/0.1","inputs":{"work":{"text":{"kind":"str","max_bytes":65536}}},
	"effects":{"call":{"capability":"world","input":{"text":{"kind":"str","max_bytes":65536}},"output":{"text":{"kind":"str","max_bytes":65536}}}},
	"output":{},"code":[
	{"op":"receive","obligation":"work","bind":{"text":"text"}},
	{"op":"request","effect":"call","dst":"id","payload":{"text":{"ref":"text"}}},
	{"op":"await","effect":"call","request":"id","bind":{"valid":"ok","text":"answer","disposition":"why"}},
	{"op":"end","outcome":"succeeded"}]}`

type protocolWorld func(effects.Prepared) effects.Candidate

func (w protocolWorld) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "test", MaxResponseBytes: effects.MaxWireBytes}, nil
}
func (w protocolWorld) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	c := w(p)
	c.ID, c.Key = p.Request.ID, p.Request.Key
	return c
}

func answerWith(payload map[string]Value) map[string]effects.Adapter {
	return map[string]effects.Adapter{"world": protocolWorld(func(effects.Prepared) effects.Candidate {
		return effects.Candidate{Disposition: "validated", Payload: payload}
	})}
}

// checkProtocolStore closes s and reads the store back in every way.
func checkProtocolStore(t *testing.T, s *Store, path string) *ExecutionSnapshot {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Limits this small would refuse any other store.
	tiny := Limits{MaxProgramBytes: 1, MaxDataBytes: 1, MaxObservationBytes: 1, MaxOutputBytes: 1}
	if _, err := Replay(t.Context(), path, tiny); err != nil {
		t.Fatal("replay:", err)
	}
	in, err := Inspect(t.Context(), path, tiny)
	if err != nil {
		t.Fatal("inspect:", err)
	}
	if in.KeyVersion != protocolKeyVersion {
		t.Fatalf("key version %d", in.KeyVersion)
	}
	if _, err = BlockedRuns(t.Context(), path, tiny); err != nil {
		t.Fatal("blocked runs:", err)
	}
	snapshot, err := InspectExecution(t.Context(), path, tiny)
	if err != nil {
		t.Fatal("inspect execution:", err)
	}
	again, err := Open(t.Context(), path, tiny)
	if err != nil {
		t.Fatal("open:", err)
	}
	if err = again.Close(); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestProtocolStoreFormats(t *testing.T) {
	for _, tc := range []struct {
		release, peer bool
		want          int
	}{{false, false, 158}, {true, false, 159}, {false, true, 160}, {true, true, 161}} {
		t.Run(fmt.Sprint(tc.want), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.sqlite")
			p := protocolProvision(t, protocolText(t, protocolEcho), map[string]Value{})
			p.UnknownRelease, p.PeerSettlement = tc.release, tc.peer
			// The options of the test binary's other stores do not matter.
			s, err := Create(t.Context(), path, p, Limits{})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.AdmitInput(t.Context(), Input{TransportID: "t", LogicalID: "l", Target: "r", Obligation: "work", Operation: "any <operation>", Payload: map[string]Value{"text": Text("<hello>")}}); err != nil {
				t.Fatal(err)
			}
			report, err := s.Run(t.Context(), RunOptions{Adapters: answerWith(map[string]Value{"text": Text("done")}), MaxSteps: 10, MaxDispatch: 10})
			if err != nil || !report.Quiescent {
				t.Fatal(report, err)
			}
			x := checkProtocolStore(t, s, path)
			run := x.Runs[0]
			if x.StorageVersion != tc.want || run.Projection.Status != "succeeded" || run.Projection.Data["answer"] != Text("done") || run.Projection.Data["id"] != Text(`["r",1,2,0]`) {
				t.Fatalf("format %d, run %+v", x.StorageVersion, run.Projection)
			}
		})
	}
}

func TestProtocolStoreOptions(t *testing.T) {
	a := protocolText(t, protocolEcho)
	for name, edit := range map[string]func(*Provision){
		"unknown version":       func(p *Provision) { p.Protocol = "0.2" },
		"composition":           func(p *Provision) { p.Composition = &CompositionProvision{} },
		"template admission":    func(p *Provision) { p.TemplateAdmission = true },
		"assets":                func(p *Provision) { p.AssetScopes = map[string][]string{} },
		"without admission log": func(p *Provision) { p.WithoutAdmissionLog = true },
		"without list segments": func(p *Provision) { p.WithoutListSegments = true },
		"native program": func(p *Provision) {
			raw, id, err := EncodeProgram(Program{Semantics: SemanticVersion, Code: []Instruction{{Op: "end", Outcome: "succeeded"}}})
			if err != nil {
				t.Fatal(err)
			}
			p.Programs = []Artifact{{ID: id, Semantics: SemanticVersion, Bytes: raw}}
			p.Runs[0].ProgramID = id
		},
		"protocol program in another store": func(p *Provision) { p.Protocol = "" },
	} {
		t.Run(name, func(t *testing.T) {
			p := protocolProvision(t, a, map[string]Value{})
			edit(&p)
			if s, err := Create(t.Context(), filepath.Join(t.TempDir(), "s.sqlite"), p, DefaultLimits()); !errors.Is(err, ErrVersion) {
				t.Fatal(s, err)
			}
		})
	}
	if _, err := ProtocolProgram(append([]byte(" "), a.Bytes...)); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal("program that is not canonical:", err)
	}
	if got, err := ProtocolProgram(a.Bytes); err != nil || got.ID != a.ID || got.Semantics != a.Semantics {
		t.Fatal(got, err)
	}
}

func editStore(t *testing.T, path, query string, args ...any) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if r, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	} else if n, _ := r.RowsAffected(); n == 0 {
		t.Fatal("nothing changed")
	}
}

// A store of a protocol version this runtime does not know is refused by its
// version, not read under the wrong limits.
func TestProtocolStoreUnknownProfile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := Create(t.Context(), path, protocolProvision(t, protocolText(t, protocolEcho), map[string]Value{}), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	editStore(t, path, "UPDATE metadata SET semantics='alan-protocol/0.2'")
	if _, err = Replay(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
	if _, err = Open(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrVersion) {
		t.Fatal(err)
	}
}

// fill is variables whose canonical bytes are exactly size, all of a character
// the runtime's JSON writes in six bytes.
func fill(t *testing.T, size int, names ...string) map[string]Value {
	t.Helper()
	out := map[string]Value{}
	size -= 2 + len(names) - 1 // braces and commas
	for i, name := range names {
		text := size / (len(names) - i)
		size -= text
		out[name] = Text(strings.Repeat("<", text-len(`"":{"str":""}`)-len(name)))
	}
	if raw, err := json.Marshal(out); err != nil || len(raw) < 5*size {
		t.Fatal(len(raw), err)
	}
	return out
}

func TestProtocolRunDataLimit(t *testing.T) {
	// The step adds the variable z, which is {"int":"1"}.
	a := protocolText(t, `{"semantics":"alan-protocol/program/0.1","inputs":{},"effects":{},"output":{},"code":[
		{"op":"set","dst":"z","a":{"lit":{"int":"1"}}},{"op":"end","outcome":"succeeded"}]}`)
	added := len(`,"z":{"int":"1"}`)
	create := func(size int) (*Store, string, error) {
		path := filepath.Join(t.TempDir(), "s.sqlite")
		s, err := Create(t.Context(), path, protocolProvision(t, a, fill(t, size, "a")), DefaultLimits())
		return s, path, err
	}
	if _, _, err := create(protocol.MaxDataBytes + 1); !errors.Is(err, fs.ErrInvalid) || errors.Is(err, ErrLimit) {
		t.Fatal("initial data one byte over:", err)
	}
	s, path, err := create(protocol.MaxDataBytes)
	if err != nil {
		t.Fatal("initial data at the limit:", err)
	}
	report, err := s.Run(t.Context(), RunOptions{MaxSteps: 10, MaxDispatch: 10})
	if !errors.Is(err, errObjectLimit) || errors.Is(err, fs.ErrInvalid) || report.Steps != 0 {
		t.Fatal("successor over the limit:", report, err)
	}
	checkProtocolStore(t, s, path)
	if s, path, err = create(protocol.MaxDataBytes - added); err != nil {
		t.Fatal(err)
	}
	if report, err = s.Run(t.Context(), RunOptions{MaxSteps: 10, MaxDispatch: 10}); err != nil || report.Steps != 2 {
		t.Fatal("successor at the limit:", report, err)
	}
	checkProtocolStore(t, s, path)
}

// Six fields of 65,536 bytes hold more than one payload may.
func protocolWide(t *testing.T) (Artifact, []string) {
	names := []string{"a", "b", "c", "d", "e", "f"}
	var fields, refs, binds []string
	for _, n := range names {
		fields = append(fields, fmt.Sprintf(`%q:{"kind":"str","max_bytes":65536}`, n))
		refs = append(refs, fmt.Sprintf(`%q:{"ref":%q}`, n, n))
		binds = append(binds, fmt.Sprintf(`%q:%q`, n, n))
	}
	record := "{" + strings.Join(fields, ",") + "}"
	return protocolText(t, `{"semantics":"alan-protocol/program/0.1","inputs":{"work":`+record+`},
		"effects":{"call":{"capability":"world","input":`+record+`,"output":`+record+`}},"output":{},"code":[
		{"op":"request","effect":"call","dst":"id","payload":{`+strings.Join(refs, ",")+`}},
		{"op":"await","effect":"call","request":"id","bind":{"disposition":"why"}},
		{"op":"receive","obligation":"work","bind":{`+strings.Join(binds, ",")+`}},
		{"op":"end","outcome":"succeeded"}]}`), names
}

func TestProtocolPayloadLimit(t *testing.T) {
	a, names := protocolWide(t)
	at, over := fill(t, protocol.MaxPayloadBytes, names...), fill(t, protocol.MaxPayloadBytes+1, names...)

	path := filepath.Join(t.TempDir(), "over.sqlite")
	s, err := Create(t.Context(), path, protocolProvision(t, a, over), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if report, err := s.Run(t.Context(), RunOptions{Adapters: answerWith(at), MaxSteps: 10, MaxDispatch: 10}); !errors.Is(err, errObjectLimit) || report.Steps != 0 {
		t.Fatal("request one byte over:", report, err)
	}
	checkProtocolStore(t, s, path)

	for _, tc := range []struct {
		name   string
		answer map[string]Value
		want   string
	}{{"at", at, "validated"}, {"over", over, "schema_invalid"}, {"bad name", map[string]Value{"\xff": Int(1)}, "schema_invalid"}} {
		t.Run("answer "+tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.sqlite")
			s, err := Create(t.Context(), path, protocolProvision(t, a, at), DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			input := Input{TransportID: "t", LogicalID: "l", Target: "r", Obligation: "work", Operation: "o", Payload: over}
			if _, err = s.AdmitInput(t.Context(), input); !errors.Is(err, fs.ErrInvalid) {
				t.Fatal("input one byte over:", err)
			}
			input.Payload = at
			if r, err := s.AdmitInput(t.Context(), input); err != nil || !r.Accepted {
				t.Fatal("input at the limit:", r, err)
			}
			report, err := s.Run(t.Context(), RunOptions{Adapters: answerWith(tc.answer), MaxSteps: 10, MaxDispatch: 10})
			if err != nil || !report.Quiescent {
				t.Fatal(report, err)
			}
			x := checkProtocolStore(t, s, path)
			if got := x.Runs[0].Projection; got.Status != "succeeded" || got.Data["why"] != Text(tc.want) {
				t.Fatalf("%s, why %+v", got.Status, got.Data["why"])
			}
		})
	}
}

// A result record has two fields more than its schema, and they do not count.
func TestProtocolResultFieldLimit(t *testing.T) {
	var fields []string
	payload := map[string]Value{}
	for i := range protocol.MaxFields {
		name := fmt.Sprintf("f%d", i)
		fields = append(fields, fmt.Sprintf(`%q:{"kind":"int"}`, name))
		payload[name] = Int(int64(i))
	}
	a := protocolText(t, `{"semantics":"alan-protocol/program/0.1","inputs":{},"effects":{"call":{"capability":"world","input":{},"output":{`+strings.Join(fields, ",")+`}}},
		"output":{},"code":[{"op":"request","effect":"call","dst":"id","payload":{}},{"op":"await","effect":"call","request":"id","bind":{"f127":"last"}},{"op":"end","outcome":"succeeded"}]}`)
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := Create(t.Context(), path, protocolProvision(t, a, map[string]Value{}), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Run(t.Context(), RunOptions{Adapters: answerWith(payload), MaxSteps: 10, MaxDispatch: 10}); err != nil {
		t.Fatal(err)
	}
	if got := checkProtocolStore(t, s, path).Runs[0].Projection; got.Data["last"] != Int(127) {
		t.Fatalf("%+v", got)
	}
}

// An allowed string longer than its field is legal in a protocol schema and
// can never be used.
func TestProtocolAllowedOverMaxBytes(t *testing.T) {
	for _, tc := range []struct {
		allowed, value string
		accepted       bool
	}{{`["ab","abcdef"]`, "ab", true}, {`["ab","abcdef"]`, "abcdef", false}, {`["abcdef"]`, "abcdef", false}, {`["abcdef"]`, "ab", false}} {
		a := protocolText(t, `{"semantics":"alan-protocol/program/0.1","inputs":{"work":{"x":{"kind":"str","max_bytes":3,"allowed":`+tc.allowed+`}}},"effects":{},"output":{},
			"code":[{"op":"receive","obligation":"work","bind":{}},{"op":"end","outcome":"succeeded"}]}`)
		path := filepath.Join(t.TempDir(), "s.sqlite")
		s, err := Create(t.Context(), path, protocolProvision(t, a, map[string]Value{}), DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		r, err := s.AdmitInput(t.Context(), Input{TransportID: "t", LogicalID: "l", Target: "r", Obligation: "work", Operation: "o", Payload: map[string]Value{"x": Text(tc.value)}})
		if err != nil || r.Accepted != tc.accepted || !r.Accepted && r.Reason != "schema_invalid" {
			t.Fatalf("%s %q: %+v %v", tc.allowed, tc.value, r, err)
		}
		checkProtocolStore(t, s, path)
	}
}

func TestProtocolIdentifiers(t *testing.T) {
	a := protocolText(t, protocolEcho)
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := Create(t.Context(), path, protocolProvision(t, a, map[string]Value{}), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	at, over := strings.Repeat("é", 128), strings.Repeat("é", 128)+"x"
	key := func(namespace, subject string) string {
		id, err := protocol.IntentIdentity(subject, 1, 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		k, err := protocol.ExternalKey(namespace, id)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	base := Input{TransportID: "t", LogicalID: "l", Target: "r", Obligation: "work", Operation: "o", Payload: map[string]Value{"text": Text("x")}}
	for i, tc := range []struct {
		edit  func(*Input)
		valid bool
	}{
		{func(in *Input) { in.TransportID = at }, true},
		{func(in *Input) { in.TransportID = over }, false},
		{func(in *Input) { in.TransportID = key(at, at) }, true},
		{func(in *Input) { in.TransportID = key(over, at) }, false},
		{func(in *Input) { in.TransportID = key(at, over) }, false},
		{func(in *Input) { in.TransportID = key(at, at) + " " }, false},
		{func(in *Input) { in.LogicalID = over }, false},
		{func(in *Input) { in.Target = at }, true},
		{func(in *Input) { in.Target = over }, false},
		{func(in *Input) { in.Obligation = at }, true},
		{func(in *Input) { in.Obligation = over }, false},
		{func(in *Input) { in.Operation = at }, true},
		{func(in *Input) { in.Operation = over }, false},
		{func(in *Input) { in.Operation = "" }, false},
		{func(in *Input) { in.Attempt = 1 << 53 }, false},
	} {
		in := base
		in.TransportID, in.LogicalID = fmt.Sprintf("t%d", i), fmt.Sprintf("l%d", i)
		tc.edit(&in)
		if _, err := s.AdmitInput(t.Context(), in); tc.valid && err != nil || !tc.valid && !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("case %d: %v", i, err)
		}
	}
	if _, err = s.FenceStatement(t.Context(), over); !errors.Is(err, fs.ErrInvalid) {
		t.Error("fence:", err)
	}
	if _, err = s.FenceStatement(t.Context(), key(at, "r")); err != nil {
		t.Error("fence:", err)
	}
	checkProtocolStore(t, s, path)

	for name, edit := range map[string]func(*Provision){
		"subject": func(p *Provision) {
			p.Subjects[0].ID, p.Runs[0].ID.Subject = over, over
			p.Permissions = nil
		},
		"variable": func(p *Provision) { p.Runs[0].Projection.Data[over] = Int(1) },
		"route": func(p *Provision) {
			p.PeerSettlement = true
			p.PeerRoutes = map[string]PeerRoute{"world": {Namespace: "peer", Subject: over, Obligation: "work"}}
		},
	} {
		p := protocolProvision(t, a, map[string]Value{})
		edit(&p)
		if _, err := Create(t.Context(), filepath.Join(t.TempDir(), "s.sqlite"), p, DefaultLimits()); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The admission log finds an out-of-band edit first. A store written with the
// edit is found by the limit itself (REPLAY-13).
func TestProtocolReplayChecksLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := Create(t.Context(), path, protocolProvision(t, protocolText(t, protocolEcho), map[string]Value{}), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.AdmitInput(t.Context(), Input{TransportID: "t", LogicalID: "l", Target: "nobody", Obligation: "work", Operation: "operation", Payload: map[string]Value{}}); err != nil {
		t.Fatal(err)
	}
	if err = validateMessaging(t.Context(), s.conn, s.limits); err != nil {
		t.Fatal(err)
	}
	if _, err = s.conn.ExecContext(t.Context(), "UPDATE admissions SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'operation',?) AS BLOB)", strings.Repeat("x", 257)); err != nil {
		t.Fatal(err)
	}
	if err = validateMessaging(t.Context(), s.conn, s.limits); !errors.Is(err, errObjectLimit) {
		t.Fatal(err)
	}
	if _, err = validateLedger(t.Context(), s.conn, s.limits); !errors.Is(err, ErrCorrupt) {
		t.Fatal(err)
	}
}

// OP-ADMIT-7: a taken observation identity is a conflict before any reason to
// refuse the admission.
func TestProtocolObservationConflictBeforeRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := Create(t.Context(), path, protocolProvision(t, protocolText(t, protocolEcho), map[string]Value{}), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	in := Input{TransportID: "t1", LogicalID: "l", Target: "r", Obligation: "work", Operation: "o", Payload: map[string]Value{"text": Text("x")}}
	if _, err = s.AdmitInput(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	in.TransportID, in.Target = "t2", "nobody"
	if _, err = s.AdmitInput(t.Context(), in); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	in.Target = "r"
	if r, err := s.AdmitInput(t.Context(), in); err != nil || !r.Accepted {
		t.Fatal("the same content under another transport identity:", r, err)
	}
	checkProtocolStore(t, s, path)
}
