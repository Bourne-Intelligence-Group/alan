//go:build integration

package executor

// Classifications alan-protocol 0.1.0 fixes and the store owns: reserved
// adapter dispositions (EFF-5, EFF-8; ALN-138), the refusal reason of an
// undeclared input obligation (OP-ADMIT-1; ALN-140), and the error class of a
// store with a missing row (REPLAY-4, CORRUPT-2; ALN-140).

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

func answering(disposition string) callbackAdapter {
	return callbackAdapter{execute: func(_ context.Context, p effects.Prepared) effects.Candidate {
		return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: disposition, RequestID: "req-1"}
	}}
}

func TestAdapterCannotClaimARuntimeDisposition(t *testing.T) {
	for _, tc := range []struct{ answer, want string }{
		{"released_unknown", "protocol_invalid"},
		{"unresolved_duplicate", "protocol_invalid"},
		{"peer_not_applied", "protocol_invalid"},
		{"grant_denied", "protocol_invalid"},
		{"protocol_invalid", "protocol_invalid"},
		{"schema_invalid", "schema_invalid"}, // an adapter that checked its own output
		{"no_such_document", "no_such_document"},
	} {
		t.Run(tc.answer, func(t *testing.T) {
			s, path, id := committedAdapter(t)
			w, err := s.prepareAdapterWork(t.Context(), id, map[string]effects.Adapter{"model": answering(tc.answer)}, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			c := transportAdapter(t.Context(), *w)
			for range 2 { // recording the same answer again is idempotent
				r, err := s.recordAdapterResult(t.Context(), w.attempt, c.candidate)
				if err != nil {
					t.Fatal(err)
				}
				if r.Disposition != tc.want || r.Values["disposition"] != Text(tc.want) || r.Values["valid"] != recordschema.Bool(false) || r.Candidate.Disposition != tc.want || r.Candidate.RequestID != "req-1" {
					t.Fatalf("recorded %+v, want disposition %s", r, tc.want)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Stores written before the check hold such answers. They keep them.
func TestRecordedRuntimeDispositionStillReplays(t *testing.T) {
	s, path, id := committedAdapter(t)
	w, err := s.prepareAdapterWork(t.Context(), id, map[string]effects.Adapter{"model": answering("no_such_document")}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c := transportAdapter(t.Context(), *w)
	r, err := s.recordAdapterResult(t.Context(), w.attempt, c.candidate)
	if err != nil {
		t.Fatal(err)
	}
	r.Candidate.Disposition, r.Disposition = releasedDisposition, releasedDisposition
	r.Values["disposition"] = Text(releasedDisposition)
	r.Digest = adapterResultDigest(r)
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.conn.ExecContext(t.Context(), "UPDATE adapter_results SET descriptor=? WHERE intent_id=?", raw, id); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal("historical result refused", err)
	}
	reopened, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal("historical result refused", err)
	}
	reopened.Close()
}

// declaredInputs has one run whose program declares the obligations "work" and
// "extra". Only "work" is granted.
func declaredInputs(t *testing.T) Provision {
	t.Helper()
	empty, _ := recordschema.Record{}.Retain()
	number, _ := (recordschema.Record{"number": {Kind: "int"}}).Retain()
	code := append([]Instruction{}, inputProgram()...)
	extra := inputProgram()[0]
	match := *extra.Match
	match.Obligation = Lit(Text("extra"))
	extra.Match = &match
	code = append([]Instruction{code[0], extra}, code[1])
	port := func(obligation string) PortDeclaration {
		return PortDeclaration{Peer: "local", Local: true, Obligation: obligation, Receive: number, ReceiveUsed: true, Send: empty}
	}
	metadata := &ProgramMetadata{Compiler: AuthorCompilerVersion, Inputs: empty, Outputs: empty, Positions: make([]string, len(code)),
		Ports:    map[string]PortDeclaration{"work": port("work"), "extra": port("extra")},
		Receives: map[int]recordschema.Retained{0: number, 1: number}}
	raw, id, err := EncodeProgram(Program{Semantics: AuthorSemanticVersion, Code: code, Author: metadata})
	if err != nil {
		t.Fatal(err)
	}
	return Provision{
		Programs:    []Artifact{{ID: id, Semantics: AuthorSemanticVersion, Bytes: raw}},
		Subjects:    []Subject{{ID: "r", Generation: 1, Revision: 1, Owner: "owner:r"}},
		Runs:        []InitialRun{{ID: RunID{"r", 1}, ProgramID: id, Projection: Projection{Status: "open", Data: map[string]Value{}}}},
		Permissions: []Permission{{Kind: "input", Source: "local", Target: "r", Operation: "input", Obligation: "work"}},
	}
}

func TestUndeclaredObligationRefusal(t *testing.T) {
	for _, tc := range []struct {
		name       string
		ctx        context.Context
		obligation string
		want       string
		tampered   string // an impossible reason for the same admission
	}{
		{"undeclared", withAdmissionOrderForTest(t.Context()), "other", "schema_invalid", "target_retired"},
		{"declared without a grant", withAdmissionOrderForTest(t.Context()), "extra", "route_denied", "schema_invalid"},
		{"earlier format", withListSegmentsForTest(t.Context()), "other", "route_denied", "schema_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "refusal.sqlite")
			s, err := Create(tc.ctx, path, declaredInputs(t), DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			a, err := s.AdmitInput(t.Context(), Input{TransportID: "t", LogicalID: "l", Target: "r", Obligation: tc.obligation, Payload: map[string]Value{"number": Int(1)}})
			if err != nil || a.Accepted || a.Reason != tc.want || a.ObservationID != "" {
				t.Fatalf("admission %+v %v, want refusal %s", a, err, tc.want)
			}
			if _, err = Replay(t.Context(), path, DefaultLimits()); err != nil {
				t.Fatal("genuine refusal", err)
			}
			if _, err = InspectExecution(t.Context(), path, DefaultLimits()); err != nil {
				t.Fatal("genuine refusal", err)
			}
			// The transport check itself, below the admission log's digest.
			a.Reason = tc.tampered
			if _, err = s.conn.ExecContext(t.Context(), "UPDATE admissions SET result=CAST(? AS BLOB)", compositionJSON(a)); err != nil {
				t.Fatal(err)
			}
			if err = validateMessaging(t.Context(), s.conn, DefaultLimits()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("accepted %s: %v", a.Reason, err)
			}
			if _, err = InspectExecution(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("inspection accepted %s: %v", a.Reason, err)
			}
		})
	}
}

func TestMissingIntentIsCorrupt(t *testing.T) {
	s, path, id := committedAdapter(t)
	if _, err := s.prepareAdapterWork(t.Context(), id, map[string]effects.Adapter{"model": callbackAdapter{}}, time.Second); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"PRAGMA foreign_keys=OFF", "DELETE FROM intents", "PRAGMA foreign_keys=ON"} {
		if _, err := s.conn.ExecContext(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := Replay(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrCorrupt) {
		t.Errorf("Replay: %v, want ErrCorrupt", err)
	}
	reopened, err := Open(t.Context(), path, DefaultLimits())
	if reopened != nil {
		reopened.Close()
	}
	if !errors.Is(err, ErrCorrupt) {
		t.Errorf("Open: %v, want ErrCorrupt", err)
	}
}
