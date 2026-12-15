package executor

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

type answerAdapter struct{}

func (answerAdapter) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: r, Protocol: "test/v1", MaxResponseBytes: 4096}, nil
}
func (answerAdapter) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: map[string]recordschema.Value{"answer": Text("ok")}}
}

// sequentialAdapterStore provisions one run that makes n adapter calls in
// turn, each awaited before the next, like a tool loop's model turns.
func sequentialAdapterStore(t *testing.T, n int) (*Store, string) {
	t.Helper()
	empty, _ := recordschema.Record{}.Retain()
	input, _ := (recordschema.Record{"input": {Kind: "string", MaxBytes: 10}}).Retain()
	output, _ := (recordschema.Record{"answer": {Kind: "string", MaxBytes: 20}}).Retain()
	result, _ := recordschema.ResultRecord(output.Record)
	receive, _ := result.Retain()
	metadata := &ProgramMetadata{Compiler: AuthorCompilerVersion, Inputs: empty, Outputs: empty, Effects: map[string]EffectDeclaration{"call": {Capability: "model", Input: input, Output: output}}, Receives: map[int]recordschema.Retained{}}
	var code []Instruction
	for range n {
		code = append(code, Instruction{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "adapter", Target: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Payload: map[string]Operand{"input": Lit(Text("question"))}}})
		metadata.Receives[len(code)] = receive
		code = append(code, Instruction{Op: "receive", Match: &Match{Kind: "adapter", Provenance: "runtime-adapter", Source: Lit(Text("model")), Generation: Lit(Int(1)), Obligation: Lit(Text("call")), Operation: Ref("pending")}, Bind: map[string]string{"answer": "answer", "valid": "valid"}})
	}
	code = append(code, Instruction{Op: "end", Outcome: "succeeded"})
	metadata.Positions = make([]string, len(code))
	raw, id, err := EncodeProgram(Program{Semantics: AuthorSemanticVersion, Code: code, Author: metadata})
	if err != nil {
		t.Fatal(err)
	}
	p := Provision{
		Programs:    []Artifact{{ID: id, Semantics: AuthorSemanticVersion, Bytes: raw}},
		Subjects:    []Subject{{ID: "agent", Generation: 1, Revision: 1, Owner: "owner:agent"}},
		Runs:        []InitialRun{{ID: RunID{"agent", 1}, ProgramID: id, Projection: Projection{Status: "open", Data: map[string]Value{}}}},
		Permissions: []Permission{{Kind: "adapter", Source: "agent", Target: "model", Operation: "call", Revision: 1, Obligation: "call"}},
	}
	return messageStore(t, p)
}

func checkPendingAgainstFullDecode(t *testing.T, s *Store) []pendingDelivery {
	t.Helper()
	got, err := s.pendingDeliveries(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want, err := staticBaselinePendingDeliveries(t.Context(), s.conn)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cached pending deliveries %+v, full decode %+v", got, want)
	}
	return got
}

// CX-20261215-1: the runner used to decode every retained intent on every
// turn. Each intent must now be decoded once per owner, however many turns run.
func TestRunnerDecodesEachIntentOnce(t *testing.T) {
	const n = 24
	s, _ := sequentialAdapterStore(t, n)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	r, err := s.Run(ctx, RunOptions{MaxSteps: 10 * n, MaxDispatch: 10 * n, MaxInFlight: 1, ExternalTimeout: 10 * time.Second, Adapters: map[string]effects.Adapter{"model": answerAdapter{}}})
	if err != nil || len(r.OpenRuns) != 0 || r.Dispatches != n {
		t.Fatalf("run report %+v: %v", r, err)
	}
	if got := count(t, s, "intents"); got != n {
		t.Fatalf("retained intents %d, want %d", got, n)
	}
	if s.intentKinds == nil || s.intentKinds.decoded != n {
		t.Fatalf("decoded %+v intent descriptors for %d intents and %d steps", s.intentKinds, n, r.Steps)
	}
	if pending := checkPendingAgainstFullDecode(t, s); len(pending) != 0 {
		t.Fatalf("pending after quiescence: %+v", pending)
	}
	if s.intentKinds.decoded != n {
		t.Fatalf("an idle turn decoded descriptors again: %d", s.intentKinds.decoded)
	}
}

// The cache is discovery state, never authority: an out-of-band rewrite of a
// descriptor must be seen, never answered from memory.
func TestIntentKindCacheRevalidatesOutOfBandWrites(t *testing.T) {
	const n = 3
	setup := func(t *testing.T) (*Store, string, string) {
		s, path := sequentialAdapterStore(t, n)
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		if _, err := s.Run(ctx, RunOptions{MaxSteps: 10 * n, MaxDispatch: 10 * n, MaxInFlight: 1, ExternalTimeout: 10 * time.Second, Adapters: map[string]effects.Adapter{"model": answerAdapter{}}}); err != nil {
			t.Fatal(err)
		}
		checkPendingAgainstFullDecode(t, s)
		var id string
		if err := s.conn.QueryRowContext(t.Context(), "SELECT id FROM intents ORDER BY sequence LIMIT 1").Scan(&id); err != nil {
			t.Fatal(err)
		}
		return s, path, id
	}
	t.Run("other connection resets the cache", func(t *testing.T) {
		s, path, id := setup(t)
		db, err := sql.Open("sqlite3", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		// Same length, same identity columns: only data_version can reveal it.
		if _, err = db.ExecContext(t.Context(), `UPDATE intents SET descriptor=replace(descriptor,'"Kind":"adapter"','"Kind":"externa"') WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		before := s.intentKinds.decoded
		checkPendingAgainstFullDecode(t, s) // the rewritten intent now has an unknown kind
		if s.intentKinds.decoded != before+n {
			t.Fatalf("decoded %d after an external write, want %d", s.intentKinds.decoded, before+n)
		}
		if _, err = validateLedger(t.Context(), s.conn, DefaultLimits()); err == nil {
			t.Fatalf("replay of rewritten intent: %v", err)
		}
	})
	t.Run("same connection length change is revalidated", func(t *testing.T) {
		s, _, id := setup(t)
		if _, err := s.conn.ExecContext(t.Context(), `UPDATE intents SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'"Kind":"adapter"','"Kind":"adapter","X":1') AS BLOB) WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pendingDeliveries(t.Context()); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("pending deliveries over a rewritten descriptor: %v", err)
		}
	})
	t.Run("same connection identity change is revalidated", func(t *testing.T) {
		s, _, id := setup(t)
		if _, err := s.conn.ExecContext(t.Context(), `UPDATE intents SET ordinal=ordinal+7 WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pendingDeliveries(t.Context()); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("pending deliveries over a moved intent: %v", err)
		}
	})
}
