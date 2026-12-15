package openai_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// responsesFixture answers a tool loop over the Responses protocol. It finds
// the turn from the transcript in the request, as a model would see it, so it
// gives the same answer after a restart.
func responsesFixture(t *testing.T, turns []map[string]string, requests *atomic.Int32) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Input []struct{ Content string } `json:"input"`
		}
		var user struct {
			Transcript []struct{ Kind string } `json:"transcript"`
		}
		if json.Unmarshal(raw, &body) != nil || len(body.Input) != 1 || json.Unmarshal([]byte(body.Input[0].Content), &user) != nil {
			t.Errorf("unexpected request %s", raw)
			http.Error(w, "bad", 400)
			return
		}
		turn := 0
		for _, row := range user.Transcript {
			if row.Kind == "proposal" {
				turn++
			}
		}
		text, _ := json.Marshal(turns[min(turn, len(turns)-1)])
		out, _ := json.Marshal(map[string]any{"id": "resp", "model": "fixture", "status": "completed",
			"output": []any{map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "output_text", "text": string(text)}}}},
			"usage":  map[string]int{"input_tokens": 10, "output_tokens": 5, "total_tokens": 15}})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(out)
	}))
}

// TestToolLoopWithResponses runs an author.ToolLoop whose model is the
// Responses adapter: the transcript list goes to the provider as JSON, and the
// run survives a restart after every committed step.
func TestToolLoopWithResponses(t *testing.T) {
	keyed := func(url string) openai.Config {
		return openai.Config{APIKey: "fixture-key", Model: "fixture", Endpoint: url, MaxOutputTokens: 256, MaxResponseBytes: 8192}
	}
	// ALN-100: a local server without authentication, named localhost.
	keyless := func(url string) openai.Config {
		return openai.Config{Model: "fixture", Endpoint: strings.Replace(url, "127.0.0.1", "localhost", 1), MaxOutputTokens: 256, MaxResponseBytes: 8192, AllowCustomEndpoint: true}
	}
	t.Run("keyed", func(t *testing.T) { runResponsesLoop(t, keyed) })
	t.Run("keyless-localhost", func(t *testing.T) { runResponsesLoop(t, keyless) })
}

func runResponsesLoop(t *testing.T, config func(url string) openai.Config) {
	text := func(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }
	d, err := author.ToolLoop(author.ToolLoopOptions{
		Name: "openai-loop", Turns: 3, Instructions: "Look the word up, then answer.", ModelCapability: "model",
		TaskBytes: 64, AnswerBytes: 128, TextBytes: 128,
		Tools: map[string]author.Tool{"define": {Capability: "dictionary", Input: schema.Record{"word": text(32)}, Output: schema.Record{"text": text(128)}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	artifact, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"agent": {Artifact: artifact, Inputs: map[string]schema.Value{"task": schema.Text("define durable")}}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	server := responsesFixture(t, []map[string]string{
		{"tool": "define", "text": "", "word": "durable"},
		{"tool": "finish", "text": "Durable means able to last.", "word": ""},
	}, &requests)
	defer server.Close()
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			model, err := openai.New(config(server.URL))
			if err != nil {
				t.Fatal(err)
			}
			dictionary := effects.Func("test/dictionary/v1", map[string]effects.ToolFunc{
				"define": func(context.Context, effects.Request) (map[string]schema.Value, error) {
					return map[string]schema.Value{"text": schema.Text("able to last")}, nil
				},
			})
			return map[string]effects.Adapter{"model": model, "dictionary": dictionary}
		},
	})
	r, _ := snap.Run(runtime.RunID{Subject: "agent", Generation: 1})
	if r == nil || r.Projection.Status != "succeeded" || r.Projection.Data["answer"].Text != "Durable means able to last." {
		t.Fatalf("run %+v", r)
	}
	if n := requests.Load(); n != 4 {
		t.Fatalf("provider saw %d requests over two stores, want 4", n)
	}
}
