package host_test

import (
	"bytes"
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/internal/callhold"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// status shows the deadline of a wait for a call, and afterwards which calls
// timed out and whether they had been sent.
func TestCallDeadlinesAreReported(t *testing.T) {
	text := schema.Record{"text": {Kind: "string", MaxBytes: 16}}
	search := alantest.NoAnswer(effects.Func("test/search/v1", map[string]effects.ToolFunc{"search": func(context.Context, effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"text": schema.Text("found")}, nil
	}}))
	a := host.App{Name: "test", Adapters: func(string, []string) (map[string]effects.Adapter, error) {
		return map[string]effects.Adapter{"corpus": search}, nil
	}, Provision: func([]string) (runtime.Provision, error) {
		d, err := author.Compile(author.Definition{
			Effects: map[string]author.Effect{"search": {Capability: "corpus", Input: text, Output: text}},
			Steps: []author.Step{
				author.Request("call", "search", map[string]author.Expr{"text": author.String("hours")}, nil),
				author.AwaitWithin("search", "call", author.For(time.Hour), nil, nil, nil),
				author.Sleep(author.For(time.Hour)),
				author.Success(),
			},
		})
		if err != nil {
			return runtime.Provision{}, err
		}
		return author.Application{"agent": {Artifact: d}}.Provision()
	}}
	for _, held := range []bool{false, true} {
		now := time.Date(2126, time.March, 1, 9, 0, 0, 0, time.UTC)
		ctx := storeclock.With(t.Context(), func() int64 { return now.UnixMilli() })
		waiting := "  corpus search: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again\n"
		after := "  corpus search: timed out after it was sent; its outcome is unknown and it is never sent again\n"
		run := "run: steps=1 dispatched=1 open=1 unresolved=1 next deadline 2126-03-01 10:00 UTC\n"
		if held {
			ctx = callhold.With(ctx, func(string) bool { return true })
			waiting = "  corpus search: requested, not yet sent\n"
			after = "  corpus search: timed out before it was sent; it is never sent\n"
			run = ""
		}
		store := filepath.Join(t.TempDir(), "s.sqlite")
		expect := func(want string, args ...string) {
			t.Helper()
			var out bytes.Buffer
			if err := a.Execute(ctx, args, &out); err != nil || want != "" && out.String() != want {
				t.Fatalf("%v: %q %v, want %q", args, out.String(), err, want)
			}
		}
		expect("", "init", store)
		expect(run, "run", store)
		expect("agent/1 open waiting for adapter search until 2126-03-01 10:00 UTC\n"+waiting, "status", store)
		now = now.Add(time.Hour)
		expect("", "run", store)
		expect("agent/1 open waiting until 2126-03-01 11:00 UTC\n"+after, "status", store)
		expect("", "replay", store)
	}
}
