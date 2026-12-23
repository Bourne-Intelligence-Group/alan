package author_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/adapters/httpcall"
	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// The regions between "doc:begin NAME" and "doc:end NAME" are the Go blocks
// of docs/programs.md; TestProgramsDocMatches compares them.

// doc:begin program
var (
	order   = schema.Record{"event": {Kind: "string", MaxBytes: 64}, "email": {Kind: "string", MaxBytes: 128}}
	booking = schema.Record{"seat": {Kind: "string", MaxBytes: 16}}
	message = schema.Record{"email": {Kind: "string", MaxBytes: 128}, "seat": {Kind: "string", MaxBytes: 16}}
	receipt = schema.Record{"message_id": {Kind: "string", MaxBytes: 64}}
)

var bookSeat = author.Definition{
	Name:    "book-seat",
	Outputs: schema.Record{"seat": {Kind: "string", MaxBytes: 16}, "outcome": {Kind: "string", MaxBytes: 32}},
	Ports: map[string]author.Port{
		"orders": {Peer: "local", Local: true, Obligation: "order", Receive: order},
	},
	Effects: map[string]author.Effect{
		"book":    {Capability: "booking", Input: order, Output: booking},
		"confirm": {Capability: "mail", Input: message, Output: receipt},
	},
	Steps: []author.Step{
		author.Receive("orders", map[string]string{"event": "event", "email": "email"}),

		author.Request("booking-1", "book",
			map[string]author.Expr{"event": author.Var("event"), "email": author.Var("email")}, nil),
		author.Await("book", "booking-1",
			map[string]string{"seat": "seat", schema.ResultValid: "booked", schema.ResultDisposition: "why"}),
		author.IfEqual(author.Var("booked"), author.Boolean(false), []author.Step{
			author.IfEqual(author.Var("why"), author.String("sold_out"),
				[]author.Step{author.Set("outcome", author.String("sold out")), author.Success()},
				nil),
			author.IfEqual(author.Var("why"), author.String("released_unknown"),
				[]author.Step{author.Set("outcome", author.String("booking not confirmed"))},
				[]author.Step{author.Set("outcome", author.String("booking failed"))}),
			author.Failure(),
		}, nil),

		author.Request("mail-1", "confirm",
			map[string]author.Expr{"email": author.Var("email"), "seat": author.Var("seat")}, nil),
		author.Await("confirm", "mail-1", map[string]string{schema.ResultValid: "mailed"}),
		author.IfEqual(author.Var("mailed"), author.Boolean(true),
			[]author.Step{author.Set("outcome", author.String("booked and confirmed"))},
			[]author.Step{author.Set("outcome", author.String("booked, not confirmed"))}),
		author.Success(),
	},
}

// doc:end program

// doc:begin tool
func book(url string) effects.ToolFunc {
	return func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
		body := strings.NewReader(r.Payload["event"].Text)
		req, err := http.NewRequestWithContext(ctx, "POST", url, body)
		if err != nil {
			return nil, effects.Known("bad_request") // nothing was sent
		}
		req.Header.Set("Idempotency-Key", r.Key)
		resp, err := httpcall.Do(req, httpcall.Options{})
		if httpcall.NotSent(err) {
			return nil, effects.Known("connect_failed") // no connection was made
		}
		if err != nil {
			return nil, err // unknown: the service may have booked the seat
		}
		switch resp.StatusCode {
		case http.StatusOK:
			seat := resp.Header.Get("Seat")
			if seat == "" {
				return nil, errors.New("200 without a seat") // unknown: not evidence of a booking
			}
			return map[string]schema.Value{"seat": schema.Text(seat)}, nil
		case http.StatusConflict:
			return nil, effects.Known("sold_out") // the service said no
		}
		return nil, fmt.Errorf("status %d", resp.StatusCode) // unknown
	}
}

// doc:end tool

func bookingProvision(t *testing.T) runtime.Provision {
	t.Helper()
	program, err := author.Compile(bookSeat)
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{"booker": {Artifact: program}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	p.UnknownRelease = true
	return p
}

var bookingOrder = runtime.Input{
	TransportID: "order-1", LogicalID: "order-1", Target: "booker", Generation: 1, Obligation: "order",
	Payload: map[string]schema.Value{"event": schema.Text("jazz"), "email": schema.Text("ada@example.org")},
}

func bookingAdapters(url string, mails *int) map[string]effects.Adapter {
	return map[string]effects.Adapter{
		"booking": effects.Func("doc/booking/v1", map[string]effects.ToolFunc{"book": book(url)}),
		"mail": effects.Func("doc/mail/v1", map[string]effects.ToolFunc{
			"confirm": func(context.Context, effects.Request) (map[string]schema.Value, error) {
				if mails != nil {
					*mails++
				}
				return map[string]schema.Value{"message_id": schema.Text("m-1")}, nil
			},
		}),
	}
}

func checkBooking(t *testing.T, snap *runtime.ExecutionSnapshot, status, outcome string) {
	t.Helper()
	r, ok := snap.Run(runtime.RunID{Subject: "booker", Generation: 1})
	if !ok || r.Projection.Status != status || r.Projection.Data["outcome"].Text != outcome {
		t.Fatalf("got %+v, want %s %q", r, status, outcome)
	}
}

func TestProgramsDocKnownOutcomes(t *testing.T) {
	for _, c := range []struct {
		code            int
		status, outcome string
	}{
		{http.StatusOK, "succeeded", "booked and confirmed"},
		{http.StatusConflict, "succeeded", "sold out"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Seat", "A1")
			w.WriteHeader(c.code)
		}))
		snap := alantest.CheckRestarts(t, alantest.Agent{
			Provision: bookingProvision(t), Inputs: []runtime.Input{bookingOrder},
			Adapters: func() map[string]effects.Adapter { return bookingAdapters(server.URL, nil) },
		})
		server.Close()
		checkBooking(t, snap, c.status, c.outcome)
	}
}

// TestProgramsDocShutdown is what docs/programs.md says about Ctrl-C: the run's
// context ends, a request made with it is cut off after the service has acted,
// and the call stays unresolved until a later owner releases it.
func TestProgramsDocShutdown(t *testing.T) {
	ctx, interrupt := context.WithCancel(t.Context())
	booked := 0
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		booked++ // the service acts, then the shutdown arrives before it answers
		interrupt()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	limits := runtime.DefaultLimits()
	s, err := runtime.Create(t.Context(), path, bookingProvision(t), limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Admit(t.Context(), path, limits, bookingOrder); err != nil {
		t.Fatal(err)
	}
	mails := 0
	options := runtime.RunOptions{Adapters: bookingAdapters(server.URL, &mails), ExternalTimeout: time.Minute}
	if _, err := host.Run(ctx, path, limits, options); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted run: %v", err)
	}
	report, err := host.Run(t.Context(), path, limits, options)
	if err != nil || report.Dispatches != 0 || len(report.UnknownAdapters) != 1 || booked != 1 {
		t.Fatalf("next run: %+v %v, booked %d", report, err, booked)
	}

	if s, err = runtime.Open(t.Context(), path, limits); err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	bases, err := s.UnknownBases(t.Context())
	if err != nil || len(bases) != 1 {
		t.Fatalf("%v %v", bases, err)
	}
	if _, err := s.ReleaseUnknown(t.Context(), bases[0], "no answer from the service"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Run(t.Context(), runtime.RunOptions{Adapters: options.Adapters, MaxSteps: 100, MaxDispatch: 10}); err != nil {
		t.Fatal(err)
	}
	snap, err := runtime.InspectExecution(t.Context(), path, limits)
	if err != nil {
		t.Fatal(err)
	}
	checkBooking(t, snap, "failed", "booking not confirmed")
	if booked != 1 || mails != 0 {
		t.Fatalf("booked %d, mails %d", booked, mails)
	}
}

// TestProgramsDocEmptyAnswer: a 200 that names no seat is not a booking. The
// call stays unresolved and no confirmation is sent.
func TestProgramsDocEmptyAnswer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	path := filepath.Join(t.TempDir(), "store.sqlite")
	limits := runtime.DefaultLimits()
	s, err := runtime.Create(t.Context(), path, bookingProvision(t), limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Admit(t.Context(), path, limits, bookingOrder); err != nil {
		t.Fatal(err)
	}
	mails := 0
	report, err := host.Run(t.Context(), path, limits, runtime.RunOptions{Adapters: bookingAdapters(server.URL, &mails)})
	if err != nil || len(report.UnknownAdapters) != 1 || mails != 0 {
		t.Fatalf("%+v %v, mails %d", report, err, mails)
	}
}

func TestProgramsDocMatches(t *testing.T) {
	doc, err := os.ReadFile("../docs/programs.md")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("programs_doc_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"program", "tool"} {
		region := regexp.MustCompile(`(?s)// doc:begin ` + name + `\n(.*?)\n// doc:end ` + name + `\n`).FindSubmatch(source)
		if region == nil {
			t.Fatalf("no region %s", name)
		}
		want := "```go\n" + strings.TrimSpace(string(region[1])) + "\n```"
		if !bytes.Contains(doc, []byte(want)) {
			t.Errorf("docs/programs.md does not contain the %s region:\n%s", name, want)
		}
	}
}
