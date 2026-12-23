package effects_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// These tests are the evidence for docs/writing-adapters.md. The function
// between the markers is the page's example, word for word.

// begin docs/writing-adapters.md
var (
	bookingInput  = schema.Record{"seat": {Kind: "string", MaxBytes: 8}}
	bookingOutput = schema.Record{"ref": {Kind: "string", MaxBytes: 32}}
)

func bookSeat(client *http.Client, url string) effects.ToolFunc {
	return func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
		seat := r.Payload["seat"].Text
		body, err := json.Marshal(map[string]string{"seat": seat})
		if err != nil {
			return nil, effects.Known("bad_request") // nothing was sent
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			return nil, effects.Known("bad_request") // nothing was sent
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			return nil, err // unknown: the request may have arrived
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		if err != nil {
			return nil, err // unknown: the answer was cut off
		}
		var answer struct{ Ref, Seat, State, Error string }
		if err := json.Unmarshal(raw, &answer); err != nil {
			return nil, fmt.Errorf("HTTP %d without a readable answer: %w", resp.StatusCode, err) // unknown
		}
		switch {
		case resp.StatusCode == http.StatusConflict && answer.Error == "sold_out":
			return nil, effects.Known("sold_out") // this service documents that it booked nothing
		case resp.StatusCode == http.StatusOK && answer.State == "confirmed" && answer.Ref != "" && answer.Seat == seat:
			return map[string]schema.Value{"ref": schema.Text(answer.Ref)}, nil
		}
		return nil, fmt.Errorf("HTTP %d does not say whether seat %s is booked", resp.StatusCode, seat) // unknown
	}
}

// end docs/writing-adapters.md

func TestWritingAdaptersPageMatches(t *testing.T) {
	src, err := os.ReadFile("writing_adapters_test.go")
	if err != nil {
		t.Fatal(err)
	}
	_, code, _ := strings.Cut(string(src), "// begin docs/writing-adapters.md\n")
	code, _, _ = strings.Cut(code, "\n// end docs/writing-adapters.md")
	page, err := os.ReadFile("../docs/writing-adapters.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(page), "```go\n"+code+"```") {
		t.Error("the example in docs/writing-adapters.md differs from bookSeat in this file")
	}
}

// bookOnce runs a program that books one seat with f and reports what the
// store retained. Replay must accept every one of these stores.
func bookOnce(t *testing.T, output schema.Record, f effects.ToolFunc) string {
	t.Helper()
	program, err := author.Compile(author.Definition{
		Name:    "booker",
		Outputs: schema.Record{"why": {Kind: "string", MaxBytes: 128}},
		Effects: map[string]author.Effect{"book": {Capability: "booking", Input: bookingInput, Output: output}},
		Steps: []author.Step{
			author.Request("booking", "book", map[string]author.Expr{"seat": author.String("1A")}, nil),
			author.Await("book", "booking", map[string]string{schema.ResultValid: "booked", schema.ResultDisposition: "why"}),
			author.IfEqual(author.Var("booked"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	p, err := (author.Application{"booker": {Artifact: program}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "agent.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	report, err := host.Run(t.Context(), path, runtime.DefaultLimits(), runtime.RunOptions{
		ExternalTimeout: 200 * time.Millisecond,
		Adapters: map[string]effects.Adapter{
			"booking": effects.Func("test/booking/v1", map[string]effects.ToolFunc{"book": f}),
		}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if len(report.UnknownAdapters) != 0 {
		return "unknown"
	}
	snap, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	r, _ := snap.Run(runtime.RunID{Subject: "booker", Generation: 1})
	return r.Projection.Status + " " + r.Projection.Data["why"].Text
}

func TestWritingAdaptersExample(t *testing.T) {
	const good = `{"ref":"BK-1","seat":"1A","state":"confirmed"}`
	for _, c := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"confirmed", 200, good, "succeeded validated"},
		{"refused", 409, `{"error":"sold_out"}`, "failed sold_out"},
		{"success with an error inside", 200, `{"error":"overloaded"}`, "unknown"},
		{"empty object", 200, `{}`, "unknown"},
		{"empty body", 200, ``, "unknown"},
		{"no reference", 200, `{"seat":"1A","state":"confirmed"}`, "unknown"},
		{"pending", 200, `{"ref":"BK-1","seat":"1A","state":"pending"}`, "unknown"},
		{"another seat", 200, `{"ref":"BK-1","seat":"9F","state":"confirmed"}`, "unknown"},
		{"server error", 500, `{"error":"internal"}`, "unknown"},
		{"conflict for another reason", 409, `{"error":"busy"}`, "unknown"},
	} {
		t.Run(c.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(c.status)
				io.WriteString(w, c.body)
			}))
			defer server.Close()
			if got := bookOnce(t, bookingOutput, bookSeat(server.Client(), server.URL)); got != c.want {
				t.Errorf("retained %q, want %q", got, c.want)
			}
		})
	}
}

// The call is cut off, and the service books the seat all the same.
func TestCancelledCallStillActs(t *testing.T) {
	booked := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		<-r.Context().Done() // the caller has gone
		close(booked)
	}))
	defer server.Close()
	if got := bookOnce(t, bookingOutput, bookSeat(server.Client(), server.URL)); got != "unknown" {
		t.Errorf("retained %q, want unknown", got)
	}
	<-booked
}

// A field that does not fit the declared output is schema_invalid, although
// the seat is booked.
func TestSchemaInvalidBookingExists(t *testing.T) {
	booked := 0
	got := bookOnce(t, bookingOutput, func(context.Context, effects.Request) (map[string]schema.Value, error) {
		booked++
		return map[string]schema.Value{"ref": schema.Text(strings.Repeat("R", 33))}, nil
	})
	if got != "failed schema_invalid" || booked != 1 {
		t.Errorf("retained %q with %d bookings", got, booked)
	}
}

// A lookup finds nothing because the request is still queued. An adapter that
// reports that as known makes a false history, and Replay accepts it.
func TestNegativeLookupThenBooked(t *testing.T) {
	queued, booked := 0, 0
	lookup := func() bool { return booked > 0 }
	got := bookOnce(t, bookingOutput, func(context.Context, effects.Request) (map[string]schema.Value, error) {
		queued++ // accepted for later; the answer is lost
		if !lookup() {
			return nil, effects.Known("not_booked") // wrong: not found is not "never will be"
		}
		return nil, errors.New("unknown")
	})
	booked += queued // the queue drains
	if got != "failed not_booked" || booked != 1 {
		t.Errorf("retained %q with %d bookings", got, booked)
	}
}
