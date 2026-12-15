package author_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/anthropic"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

const loopTurns = 4

func str(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

func loopOptions() author.ToolLoopOptions {
	return author.ToolLoopOptions{
		Name:            "researcher",
		Turns:           loopTurns,
		Instructions:    "Choose the next tool. Finish with the answer.",
		ModelCapability: "model",
		TaskBytes:       256,
		AnswerBytes:     256,
		TextBytes:       256,
		Tools: map[string]author.Tool{
			"search": {Capability: "corpus", Input: schema.Record{"query": str(128)}, Output: schema.Record{"text": str(256)}},
			"note":   {Capability: "notebook", Input: schema.Record{"body": str(256)}, Output: schema.Record{"text": str(256)}},
		},
	}
}

func TestToolLoopRejectsAmbiguousDeclarations(t *testing.T) {
	for name, edit := range map[string]func(*author.ToolLoopOptions){
		"zero turns":       func(o *author.ToolLoopOptions) { o.Turns = 0 },
		"no tools":         func(o *author.ToolLoopOptions) { o.Tools = nil },
		"no instructions":  func(o *author.ToolLoopOptions) { o.Instructions = "" },
		"reserved finish":  func(o *author.ToolLoopOptions) { o.Tools["finish"] = o.Tools["search"] },
		"reserved propose": func(o *author.ToolLoopOptions) { o.Tools["propose"] = o.Tools["search"] },
		"reserved argument": func(o *author.ToolLoopOptions) {
			o.Tools["search"] = author.Tool{Capability: "corpus", Input: schema.Record{"tool": str(8)}, Output: schema.Record{"text": str(8)}}
		},
		"conflicting args": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Input: schema.Record{"query": str(64)}, Output: schema.Record{"text": str(8)}}
		},
		"missing text": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"body": str(8)}}
		},
		"text over bound": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(512)}}
		},
		"result named like an argument": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(8), "query": str(128)}}
		},
		"reserved result name": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(8), "kind": str(8)}}
		},
		"conflicting results": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(8), "score": {Kind: "int"}}}
			o.Tools["crawl"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(8), "score": str(8)}}
		},
		"list result element named turn": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(8), "urls": {Kind: "list", MaxItems: 2, MaxBytes: 64, Element: schema.Record{"turn": str(8)}}}}
		},
		"result history over row limit": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Output: schema.Record{"text": str(8), "urls": {Kind: "list", MaxItems: 5000, MaxBytes: 1 << 20, Element: schema.Record{"u": str(8)}}}}
		},
		"list element named turn": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Input: schema.Record{"urls": {Kind: "list", MaxItems: 2, MaxBytes: 64, Element: schema.Record{"turn": str(8)}}}, Output: schema.Record{"text": str(8)}}
		},
		"conflicting list args": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Input: schema.Record{"urls": {Kind: "list", MaxItems: 2, MaxBytes: 64, Element: schema.Record{"u": str(8)}}}, Output: schema.Record{"text": str(8)}}
			o.Tools["crawl"] = author.Tool{Capability: "web", Input: schema.Record{"urls": {Kind: "list", MaxItems: 3, MaxBytes: 64, Element: schema.Record{"u": str(8)}}}, Output: schema.Record{"text": str(8)}}
		},
		"history over row limit": func(o *author.ToolLoopOptions) {
			o.Tools["fetch"] = author.Tool{Capability: "web", Input: schema.Record{"urls": {Kind: "list", MaxItems: 5000, MaxBytes: 1 << 20, Element: schema.Record{"u": str(8)}}}, Output: schema.Record{"text": str(8)}}
		},
		"missing capability": func(o *author.ToolLoopOptions) { o.Tools["fetch"] = author.Tool{Output: schema.Record{"text": str(8)}} },
	} {
		o := loopOptions()
		edit(&o)
		if _, err := author.ToolLoop(o); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	o := loopOptions()
	o.Tools["lookup"] = author.Tool{Capability: "corpus", Input: schema.Record{"query": str(128)}, Output: schema.Record{"text": str(64), "score": {Kind: "int"}}}
	d, err := author.ToolLoop(o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = author.Compile(d); err != nil {
		t.Fatalf("shared identical argument rejected: %v", err)
	}
	if got := d.Effects["propose"].Output["tool"].Enum; strings.Join(got, ",") != "finish,lookup,note,search" {
		t.Fatalf("tool enum %v", got)
	}
}

type move struct {
	tool, text, query, body string
	stop                    string // Messages stop_reason; empty means end_turn
}

// modelServer is a loopback Messages endpoint that answers by transcript length,
// so a repeated request for the same turn shows up as an extra contact.
type modelServer struct {
	*httptest.Server
	mu       sync.Mutex
	contacts int
	seen     []string
}

func newModelServer(t *testing.T, script []move) *modelServer {
	m := &modelServer{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Messages []struct{ Content string } `json:"messages"`
		}
		if err := json.Unmarshal(raw, &body); err != nil || len(body.Messages) != 1 {
			t.Errorf("request %s", raw)
		}
		var user struct {
			Transcript []map[string]any `json:"transcript"`
		}
		if err := json.Unmarshal([]byte(body.Messages[0].Content), &user); err != nil {
			t.Errorf("user turn %s", body.Messages[0].Content)
		}
		m.mu.Lock()
		m.contacts++
		m.seen = append(m.seen, body.Messages[0].Content)
		m.mu.Unlock()
		mv := move{tool: "search", query: "again"}
		if turn := len(user.Transcript) / 2; turn < len(script) {
			mv = script[turn]
		}
		stop := mv.stop
		if stop == "" {
			stop = "end_turn"
		}
		proposal, _ := json.Marshal(map[string]string{"tool": mv.tool, "text": mv.text, "query": mv.query, "body": mv.body})
		text, _ := json.Marshal(string(proposal))
		content := `[{"type":"text","text":` + string(text) + `}]`
		if stop != "end_turn" {
			content = `[]`
		}
		io.WriteString(w, `{"id":"msg","type":"message","role":"assistant","model":"m","content":`+content+`,"stop_reason":"`+stop+`","usage":{"input_tokens":1,"output_tokens":1}}`)
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *modelServer) n() int { m.mu.Lock(); defer m.mu.Unlock(); return m.contacts }

type loopTool struct {
	mu          sync.Mutex
	calls       int
	disposition string
	name        string
}

func (a *loopTool) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "test/" + a.name + "/v1", MaxResponseBytes: 4096}, nil
}
func (a *loopTool) Execute(_ context.Context, p effects.Prepared) effects.Candidate {
	a.mu.Lock()
	a.calls++
	a.mu.Unlock()
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: map[string]schema.Value{"text": schema.Text(a.name + " ok")}}
	if a.disposition != "" {
		c.Disposition, c.Payload = a.disposition, nil
	}
	return c
}
func (a *loopTool) n() int { a.mu.Lock(); defer a.mu.Unlock(); return a.calls }

type loopFixture struct {
	t            *testing.T
	path         string
	model        *modelServer
	search, note *loopTool
}

func newLoop(t *testing.T, script []move, edit func(*runtime.Provision)) *loopFixture {
	t.Helper()
	d, err := author.ToolLoop(loopOptions())
	if err != nil {
		t.Fatal(err)
	}
	a, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"researcher": {Artifact: a, Inputs: map[string]schema.Value{"task": schema.Text("When does the reading room open?")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&p)
	}
	path := filepath.Join(t.TempDir(), "loop.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	return &loopFixture{t: t, path: path, model: newModelServer(t, script), search: &loopTool{name: "search"}, note: &loopTool{name: "note"}}
}

func (f *loopFixture) adapters() map[string]effects.Adapter {
	model, err := anthropic.New(anthropic.Config{APIKey: "test-key", Model: "m", Endpoint: f.model.URL, MaxOutputTokens: 256, MaxResponseBytes: 8192})
	if err != nil {
		f.t.Fatal(err)
	}
	return map[string]effects.Adapter{"model": model, "corpus": f.search, "notebook": f.note}
}

func (f *loopFixture) run(adapters map[string]effects.Adapter, steps int) (runtime.RunReport, error) {
	f.t.Helper()
	s, err := runtime.Open(f.t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		f.t.Fatal(err)
	}
	defer s.Close()
	return s.Run(f.t.Context(), runtime.RunOptions{MaxSteps: steps, MaxDispatch: 50, Adapters: adapters})
}

func (f *loopFixture) finish() runtime.RunState {
	f.t.Helper()
	if _, err := f.run(f.adapters(), 500); err != nil {
		f.t.Fatalf("run: %v", err)
	}
	contacts := f.model.n()
	rep, err := runtime.Replay(f.t.Context(), f.path, runtime.DefaultLimits())
	if err != nil || len(rep.Runs) != 1 || f.model.n() != contacts {
		f.t.Fatalf("replay err=%v runs=%d contacts %d->%d", err, len(rep.Runs), contacts, f.model.n())
	}
	return rep.Runs[0]
}

var researchScript = []move{
	{tool: "search", query: "reading room opening"},
	{tool: "note", body: "opens 2027-01-04"},
	{tool: "finish", text: "It opens on 2027-01-04."},
}

func TestToolLoopRunsThroughMessagesAdapter(t *testing.T) {
	f := newLoop(t, researchScript, nil)
	run := f.finish()
	if run.Projection.Status != "succeeded" || run.Projection.Data["answer"].Text != "It opens on 2027-01-04." {
		t.Fatalf("final %+v", run.Projection)
	}
	if f.model.n() != 3 || f.search.n() != 1 || f.note.n() != 1 {
		t.Fatalf("contacts model=%d search=%d note=%d", f.model.n(), f.search.n(), f.note.n())
	}
	rows, _ := run.Projection.Data["transcript"].Records()
	if len(rows) != 5 || rows[1]["text"].Text != "search ok" || rows[2]["body"].Text != "opens 2027-01-04" {
		t.Fatalf("transcript %+v", rows)
	}
	// The third request carried both earlier turns to the model.
	if !strings.Contains(f.model.seen[2], `"text":"note ok"`) || !strings.Contains(f.model.seen[2], `"query":"reading room opening"`) {
		t.Fatalf("model did not see its transcript: %s", f.model.seen[2])
	}
}

// Stop the owner after every possible number of steps, then let a fresh owner
// finish. Each boundary yields the same answer, with each model turn and each
// tool call made exactly once.
func TestToolLoopResumesAtEveryStepBoundary(t *testing.T) {
	complete := newLoop(t, researchScript, nil)
	complete.finish()
	report, err := runtime.Replay(t.Context(), complete.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	total := report.HistoryCount
	for k := 1; k < total; k++ {
		f := newLoop(t, researchScript, nil)
		if _, err := f.run(f.adapters(), k); err != nil && !errors.Is(err, runtime.ErrLimit) {
			t.Fatalf("k=%d: %v", k, err)
		}
		run := f.finish()
		if run.Projection.Status != "succeeded" || run.Projection.Data["answer"].Text != "It opens on 2027-01-04." || f.model.n() != 3 || f.search.n() != 1 || f.note.n() != 1 {
			t.Fatalf("k=%d status=%s model=%d search=%d note=%d", k, run.Projection.Status, f.model.n(), f.search.n(), f.note.n())
		}
	}
	t.Logf("resumed after each of %d step boundaries", total-1)
}

func TestToolLoopNegativeOutcomes(t *testing.T) {
	t.Run("undeclared tool is schema_invalid and dispatches nothing", func(t *testing.T) {
		f := newLoop(t, []move{{tool: "delete_everything", query: "*"}}, nil)
		run := f.finish()
		if run.Projection.Status != "failed" || f.search.n()+f.note.n() != 0 || f.model.n() != 1 {
			t.Fatalf("status=%s", run.Projection.Status)
		}
	})
	t.Run("refusal fails the run", func(t *testing.T) {
		f := newLoop(t, []move{{stop: "refusal"}}, nil)
		if run := f.finish(); run.Projection.Status != "failed" || f.search.n()+f.note.n() != 0 {
			t.Fatalf("status=%s", run.Projection.Status)
		}
	})
	t.Run("turn budget bounds model calls", func(t *testing.T) {
		f := newLoop(t, nil, nil)
		run := f.finish()
		if run.Projection.Status != "failed" || f.model.n() != loopTurns || f.search.n() != loopTurns {
			t.Fatalf("status=%s model=%d", run.Projection.Status, f.model.n())
		}
	})
	t.Run("known rejection is shown to the model", func(t *testing.T) {
		f := newLoop(t, []move{{tool: "search", query: "x"}, {tool: "finish", text: "not found"}}, nil)
		f.search.disposition = "rejected"
		if run := f.finish(); run.Projection.Status != "succeeded" || !strings.Contains(f.model.seen[1], `"text":"rejected"`) {
			t.Fatalf("status=%s seen=%s", run.Projection.Status, f.model.seen[len(f.model.seen)-1])
		}
	})
	t.Run("withheld grant is denied and shown to the model", func(t *testing.T) {
		f := newLoop(t, []move{{tool: "note", body: "x"}, {tool: "finish", text: "could not save"}}, func(p *runtime.Provision) {
			kept := p.Permissions[:0]
			for _, g := range p.Permissions {
				if g.Target != "notebook" {
					kept = append(kept, g)
				}
			}
			p.Permissions = kept
		})
		run := f.finish()
		if run.Projection.Status != "succeeded" || f.note.n() != 0 || !strings.Contains(f.model.seen[1], `"text":"grant_denied"`) {
			t.Fatalf("status=%s note=%d seen=%v", run.Projection.Status, f.note.n(), f.model.seen)
		}
	})
	t.Run("unknown tool outcome stops the loop", func(t *testing.T) {
		f := newLoop(t, researchScript, nil)
		f.search.disposition = "unknown"
		first, err := f.run(f.adapters(), 500)
		if err != nil {
			t.Fatal(err)
		}
		f.search.disposition = ""
		second, err := f.run(f.adapters(), 500)
		if err != nil {
			t.Fatal(err)
		}
		if f.model.n() != 1 || f.search.n() != 1 || !first.Quiescent || len(second.OpenRuns) != 1 {
			t.Fatalf("model=%d search=%d first=%+v second=%+v", f.model.n(), f.search.n(), first, second)
		}
	})
}

// ALN-54: with the model endpoint down, the dial is refused and the adapter
// reports connect_failed, a known result. The loop fails that turn instead
// of leaving the model call unresolved forever, and no tool is called.
func TestToolLoopEndpointDownFailsInsteadOfStranding(t *testing.T) {
	f := newLoop(t, researchScript, nil)
	f.model.Close()
	run := f.finish()
	if run.Projection.Status != "failed" || f.search.n()+f.note.n() != 0 {
		t.Fatalf("status=%s search=%d note=%d", run.Projection.Status, f.search.n(), f.note.n())
	}
	// The run can only fail here after the model call has a retained,
	// known result; an unknown call would leave the run open.
}
