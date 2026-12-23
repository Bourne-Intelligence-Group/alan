package runtime_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// A result with a string that is not UTF-8 breaks the declared output: a
// string is a sequence of Unicode scalar values (alan-protocol VAL-1, EFF-5).
// It used to be judged once before and once after a JSON copy that replaces
// the bad byte, so nothing was retained and the call stayed unknown for good.
func TestResultThatIsNotUTF8IsSchemaInvalid(t *testing.T) {
	for name, payload := range map[string]map[string]schema.Value{
		"byte in a field":   {"seat": schema.Text("Caf\xe9")},
		"only the byte":     {"seat": schema.Text("\xff")},
		"cut-off character": {"seat": schema.Text("\xe2\x82")},
		"over the bound":    {"seat": schema.Text(strings.Repeat("\xff", 9))},
		"field name":        {"seat": schema.Text("1A"), "x\xff": schema.Int(1)},
	} {
		t.Run(name, func(t *testing.T) {
			path := newBooker(t)
			order(t, path, "o1", "1A")
			calls := 0
			for range 2 { // a second owner has nothing left to do
				s, err := runtime.Open(t.Context(), path, runtime.DefaultLimits())
				if err != nil {
					t.Fatal(err)
				}
				report, err := s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 100, Adapters: map[string]effects.Adapter{
					"booking": effects.Func("test/booking/v1", map[string]effects.ToolFunc{
						"book": func(context.Context, effects.Request) (map[string]schema.Value, error) { calls++; return payload, nil },
					})}})
				if err != nil || len(report.UnknownAdapters) != 0 || len(report.OpenRuns) != 0 {
					t.Fatalf("run: %+v %v", report, err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if calls != 1 {
				t.Errorf("%d calls", calls)
			}
			if _, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
				t.Fatalf("replay: %v", err)
			}
			snap, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if len(snap.Effects) != 1 {
				t.Fatalf("%d effects", len(snap.Effects))
			}
			r := snap.Effects[0].AdapterResult
			if r == nil || r.Disposition != "schema_invalid" || r.Values[schema.ResultValid] != schema.Bool(false) || r.Values["seat"] != schema.Text("") {
				t.Fatalf("retained %+v", r)
			}
			if c := snap.Effects[0].Consequence; c != runtime.ConsequenceUnresolved {
				t.Errorf("consequence %s: an invalid result does not say what the call did", c)
			}
			// The provider's bytes cannot be retained as they were, and a
			// repaired copy must not be shown as what it sent.
			if r.Candidate.Payload != nil {
				t.Errorf("retained an altered payload %+v", r.Candidate.Payload)
			}
		})
	}
	// U+FFFD itself is an ordinary character.
	if s := schema.Text("Caf\ufffd"); !s.Valid() {
		t.Error("U+FFFD refused")
	}
}

// readerProvision is one run that asks for a text of at most size bytes and
// succeeds if the result is valid, without keeping the text in its own data.
func readerProvision(t *testing.T, output schema.Record) runtime.Provision {
	t.Helper()
	program, err := author.Compile(author.Definition{
		Name:    "reader",
		Effects: map[string]author.Effect{"read": {Capability: "files", Input: schema.Record{}, Output: output}},
		Steps: []author.Step{
			author.Request("request", "read", map[string]author.Expr{}, nil),
			author.Await("read", "request", map[string]string{schema.ResultValid: "ok"}),
			author.IfEqual(author.Var("ok"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := (author.Application{"reader": {Artifact: program}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// readText runs p with a tool that returns payload, under the given bound.
func readText(t *testing.T, p runtime.Provision, bound int, payload map[string]schema.Value) (*runtime.ExecutionEffect, error) {
	t.Helper()
	limits := runtime.DefaultLimits()
	limits.MaxObservationBytes = bound
	path := filepath.Join(t.TempDir(), "agent.sqlite")
	s, err := runtime.Create(t.Context(), path, p, limits)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, runErr := s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 100, Adapters: map[string]effects.Adapter{
		"files": effects.FuncWith(effects.FuncOptions{Protocol: "test/files/v1", MaxResponseBytes: 1024, Effects: map[string]effects.ToolFunc{
			"read": func(context.Context, effects.Request) (map[string]schema.Value, error) { return payload, nil },
		}})}})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Replay(t.Context(), path, limits); err != nil {
		t.Fatalf("replay: %v", err)
	}
	snap, err := runtime.InspectExecution(t.Context(), path, limits)
	if err != nil || len(snap.Effects) != 1 {
		t.Fatalf("inspect: %+v %v", snap, err)
	}
	return snap.Effects[0], runErr
}

// The bound on a retained result counts its JSON, in which the payload occurs
// twice. A result of exactly the bound is retained whole; one byte less room
// leaves the call unresolved, with an error that says why.
func TestRetainedResultBoundary(t *testing.T) {
	for _, c := range []struct {
		name, unit string
		perUnit    int // retained bytes for each unit, over both copies
	}{
		{"plain text", "x", 2},
		{"newline", "\n", 4},
		{"quotation mark", `"`, 4},
		{"angle bracket", "<", 12},
		{"control character", "\x01", 12},
		{"two-byte character", "é", 4},
		{"three-byte character", "€", 6},
		{"four-byte character", "🙂", 8},
		{"line separator", "\u2028", 12},
	} {
		t.Run(c.name, func(t *testing.T) {
			const units = 6000
			text := strings.Repeat(c.unit, units)
			output := schema.Record{"text": {Kind: "string", MaxBytes: len(text) + len(c.unit)}}
			p := readerProvision(t, output)
			payload := map[string]schema.Value{"text": schema.Text(text)}
			size := func(e *runtime.ExecutionEffect) int {
				b, err := json.Marshal(e.AdapterResult)
				if err != nil {
					t.Fatal(err)
				}
				return len(b)
			}
			e, err := readText(t, p, 1<<20, payload)
			if err != nil {
				t.Fatal(err)
			}
			exact := size(e)
			longer, err := readText(t, p, 1<<20, map[string]schema.Value{"text": schema.Text(text + c.unit)})
			if err != nil {
				t.Fatal(err)
			}
			// The namespace is random, so only the payload may differ in length.
			if got := size(longer) - exact; got != c.perUnit {
				t.Errorf("one more unit takes %d retained bytes, want %d", got, c.perUnit)
			}
			e, err = readText(t, p, exact, payload)
			if err != nil || e.AdapterResult == nil || e.AdapterResult.Values["text"].Text != text {
				t.Fatalf("at the bound: %v", err)
			}
			e, err = readText(t, p, exact-1, payload)
			if !errors.Is(err, runtime.ErrLimit) || !errors.Is(err, runtime.ErrAdapterOutput) {
				t.Fatalf("over the bound: %v", err)
			}
			for _, part := range []string{`effect "read"`, `capability "files"`, fmt.Sprintf("%d bytes", exact), fmt.Sprintf("bound of %d", exact-1), "may have acted"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("error does not say %q: %v", part, err)
				}
			}
			if e.AdapterResult != nil || e.Consequence != runtime.ConsequenceUnresolved {
				t.Errorf("over the bound retained %+v (%s)", e.AdapterResult, e.Consequence)
			}
			// The advice covers what just happened.
			limits := runtime.DefaultLimits()
			limits.MaxObservationBytes = exact - 1
			w, err := runtime.OversizedResults(p, limits)
			if err != nil || len(w) != 1 || w[0].Effect != "read" || w[0].Capability != "files" || w[0].EscapedBytes < exact {
				t.Errorf("advice %+v %v", w, err)
			}
		})
	}
}

func TestOversizedResults(t *testing.T) {
	text := func(n int) schema.Record { return schema.Record{"text": {Kind: "string", MaxBytes: n}} }
	for _, c := range []struct {
		name          string
		output        schema.Record
		listed, plain bool // listed at all; too large even without escapes
	}{
		{"small", text(1 << 10), false, false},
		{"80 KiB", text(80 << 10), false, false},
		{"90 KiB, if all escaped", text(90 << 10), true, false},
		{"500 KiB, if some escaped", text(500 << 10), true, false},
		{"600 KiB of anything", text(600 << 10), true, true},
		{"long bound, short enum", schema.Record{"state": {Kind: "string", MaxBytes: 1 << 20, Enum: []string{"open", "shut"}}}, false, false},
		{"list bound counts escapes", schema.Record{"rows": {Kind: "list", MaxItems: 10, MaxBytes: 256 << 10, Element: text(64)}}, false, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := runtime.OversizedResults(readerProvision(t, c.output), runtime.DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if (len(got) == 1) != c.listed || c.listed && (got[0].PlainBytes > got[0].Limit) != c.plain {
				t.Errorf("got %+v", got)
			}
		})
	}
}
