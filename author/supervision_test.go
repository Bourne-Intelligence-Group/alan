package author_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var modeRecord = schema.Record{"mode": {Kind: "string", MaxBytes: 16}}

// supervisionWorker succeeds when told "ok" and fails otherwise. Each
// generation receives its own message.
func supervisionWorker(t *testing.T) author.Artifact {
	t.Helper()
	a, err := author.Compile(author.Definition{
		Ports: map[string]author.Port{"work": {Peer: "supervisor", Obligation: "job", Receive: modeRecord}},
		Steps: []author.Step{
			author.Receive("work", map[string]string{"mode": "mode"}),
			author.IfEqual(author.Var("mode"), author.String("ok"), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// supervisorDefinition tells generation 1 to fail, then retries the worker at
// most once, telling the successor the mode given in the "second" input.
func supervisorDefinition(operations []string) author.Definition {
	retry := []author.Step{
		author.RequestLifecycle("req", "w", "Retry", author.Var("expected"), map[string]author.Expr{"retries": author.Offset("retries", 1)}),
		author.AwaitLifecycle("w", "req", author.Var("expected"), map[string]string{"accepted": "accepted", "successor": "successor", "reason": "reason"}),
		author.IfEqual(author.Var("accepted"), author.Boolean(false), []author.Step{author.Failure()}, nil),
		author.Set("expected", author.Var("successor")),
		author.SendTo("work", author.Var("expected"), map[string]author.Expr{"mode": author.Var("second")}),
	}
	return author.Definition{
		Inputs:     schema.Record{"second": {Kind: "string", MaxBytes: 16}},
		Ports:      map[string]author.Port{"work": {Peer: "worker", Obligation: "job", Send: modeRecord}},
		Supervises: map[string]author.Supervision{"w": {Worker: "worker", Obligation: "outcome", Operations: operations}},
		Steps: []author.Step{
			author.Set("expected", author.Integer(1)),
			author.Set("retries", author.Integer(0)),
			author.SendTo("work", author.Var("expected"), map[string]author.Expr{"mode": author.String("fail")}),
			author.Repeat(2,
				author.AwaitTerminal("w", author.Var("expected"), map[string]string{"outcome": "outcome"}),
				author.IfEqual(author.Var("outcome"), author.String("succeeded"), []author.Step{author.Success()}, nil),
				author.IfEqual(author.Var("retries"), author.Integer(1), []author.Step{author.Failure()}, retry),
			),
			author.Failure(),
		},
	}
}

func supervisionStore(t *testing.T, second string, edit func(*runtime.Provision)) string {
	t.Helper()
	sup, err := author.Compile(supervisorDefinition([]string{"Retry"}))
	if err != nil {
		t.Fatal(err)
	}
	p, err := author.Application{
		"supervisor": {Artifact: sup, Inputs: map[string]schema.Value{"second": schema.Text(second)}},
		"worker":     {Artifact: supervisionWorker(t)},
	}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(&p)
	}
	path := filepath.Join(t.TempDir(), "supervision.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func runSupervision(t *testing.T, path string, steps int) error {
	t.Helper()
	s, err := runtime.Open(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: steps, MaxDispatch: 10})
	return err
}

type supervisionResult struct {
	supervisor runtime.Projection
	workers    map[int64]string
	history    int
}

func finishSupervision(t *testing.T, path string) supervisionResult {
	t.Helper()
	if err := runSupervision(t, path, 500); err != nil {
		t.Fatalf("run: %v", err)
	}
	rep, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	r := supervisionResult{workers: map[int64]string{}, history: rep.HistoryCount}
	for _, run := range rep.Runs {
		switch run.ID.Subject {
		case "supervisor":
			r.supervisor = run.Projection
		case "worker":
			r.workers[run.ID.Generation] = run.Projection.Status
		}
	}
	return r
}

func TestSupervisorRetriesFailedWorkerOnce(t *testing.T) {
	r := finishSupervision(t, supervisionStore(t, "ok", nil))
	if r.supervisor.Status != "succeeded" || r.supervisor.Data["retries"].Number != 1 || r.supervisor.Data["expected"].Number != 2 {
		t.Fatalf("supervisor %+v", r.supervisor)
	}
	if len(r.workers) != 2 || r.workers[1] != "failed" || r.workers[2] != "succeeded" {
		t.Fatalf("workers %v", r.workers)
	}
}

func TestSupervisorStopsAfterOneRetry(t *testing.T) {
	r := finishSupervision(t, supervisionStore(t, "fail", nil))
	if r.supervisor.Status != "failed" || r.supervisor.Data["retries"].Number != 1 {
		t.Fatalf("supervisor %+v", r.supervisor)
	}
	if len(r.workers) != 2 || r.workers[1] != "failed" || r.workers[2] != "failed" {
		t.Fatalf("workers %v", r.workers)
	}
}

// Stop the owner after every possible number of steps and let a fresh owner
// finish. A physical restart is not a terminal outcome, so it never charges
// the retry budget: every boundary ends with exactly one retry.
func TestSupervisionResumesAtEveryStepBoundary(t *testing.T) {
	total := finishSupervision(t, supervisionStore(t, "ok", nil)).history
	for k := 1; k < total; k++ {
		path := supervisionStore(t, "ok", nil)
		if err := runSupervision(t, path, k); err != nil && !errors.Is(err, runtime.ErrLimit) {
			t.Fatalf("k=%d: %v", k, err)
		}
		r := finishSupervision(t, path)
		if r.supervisor.Status != "succeeded" || r.supervisor.Data["retries"].Number != 1 || len(r.workers) != 2 || r.workers[2] != "succeeded" {
			t.Fatalf("k=%d supervisor=%+v workers=%v", k, r.supervisor, r.workers)
		}
	}
	t.Logf("resumed after each of %d step boundaries", total-1)
}

func TestSupervisionWithoutLifecycleGrantIsRefused(t *testing.T) {
	path := supervisionStore(t, "ok", func(p *runtime.Provision) {
		kept := p.Permissions[:0]
		for _, g := range p.Permissions {
			if g.Kind != "lifecycle" {
				kept = append(kept, g)
			}
		}
		p.Permissions = kept
	})
	r := finishSupervision(t, path)
	if r.supervisor.Status != "failed" || r.supervisor.Data["reason"].Text != "grant_denied" || len(r.workers) != 1 {
		t.Fatalf("supervisor %+v workers %v", r.supervisor, r.workers)
	}
}

func TestSupervisionCompileChecks(t *testing.T) {
	if _, err := author.Compile(supervisorDefinition(nil)); err == nil || !strings.Contains(err.Error(), "Retry") {
		t.Fatalf("observe-only declaration accepted a Retry request: %v", err)
	}
	d := supervisorDefinition([]string{"Retry"})
	d.Supervises = nil
	if _, err := author.Compile(d); err == nil {
		t.Fatal("supervision steps compiled without a declaration")
	}
	d = supervisorDefinition([]string{"Retry"})
	d.Supervises["w"] = author.Supervision{Worker: "worker", Obligation: "outcome", Operations: []string{"Restart"}}
	if _, err := author.Compile(d); err == nil {
		t.Fatal("unknown lifecycle operation compiled")
	}
	// A worker that is not part of the application cannot be supervised.
	sup, err := author.Compile(supervisorDefinition([]string{"Retry"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (author.Application{"supervisor": {Artifact: sup, Inputs: map[string]schema.Value{"second": schema.Text("ok")}}}).Provision(); err == nil {
		t.Fatal("provisioned a supervisor without its worker")
	}
	// Definitions that do not supervise keep their earlier profile.
	if w := supervisionWorker(t); !strings.Contains(string(w.Bytes()), author.SemanticVersion) {
		t.Fatalf("plain program changed profile: %s", w.Bytes())
	}
	if !strings.Contains(string(sup.Bytes()), author.SupervisionSemanticVersion) {
		t.Fatalf("supervisor profile: %s", sup.Bytes())
	}
}

var lineRecord = schema.Record{"text": {Kind: "string", MaxBytes: 64}}

func exchangeStore(t *testing.T, asker, responder []author.Step) string {
	t.Helper()
	compile := func(peer string, steps []author.Step) author.Artifact {
		a, err := author.Compile(author.Definition{
			Ports: map[string]author.Port{
				"ask":   {Peer: peer, Obligation: "question", Send: lineRecord, Receive: lineRecord},
				"reply": {Peer: peer, Obligation: "answer", Send: lineRecord, Receive: lineRecord},
			},
			Steps: steps,
		})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	p, err := author.Application{"a": {Artifact: compile("b", asker)}, "b": {Artifact: compile("a", responder)}}.Provision()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "exchange.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func exchangeRuns(t *testing.T, path string) map[string]runtime.Projection {
	t.Helper()
	if err := runSupervision(t, path, 500); err != nil {
		t.Fatalf("run: %v", err)
	}
	rep, err := runtime.Replay(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]runtime.Projection{}
	for _, r := range rep.Runs {
		out[r.ID.Subject] = r.Projection
	}
	return out
}

// Two author peers exchange a question and an answer with Send and Receive.
func TestTwoPeersExchangeMessages(t *testing.T) {
	path := exchangeStore(t,
		[]author.Step{
			author.Send("ask", map[string]author.Expr{"text": author.String("opening hours?")}),
			author.Receive("reply", map[string]string{"text": "answer"}),
			author.Success(),
		},
		[]author.Step{
			author.Receive("ask", map[string]string{"text": "question"}),
			author.Send("reply", map[string]author.Expr{"text": author.String("9 to 5")}),
			author.Success(),
		})
	runs := exchangeRuns(t, path)
	if runs["a"].Status != "succeeded" || runs["a"].Data["answer"].Text != "9 to 5" || runs["b"].Data["question"].Text != "opening hours?" {
		t.Fatalf("runs %+v", runs)
	}
}

// The reciprocal serial wait: two peers that each ask and then wait for the
// reply, without serving the other's question while they wait, both stay
// open. The runtime does not break the cycle (Phase 4G decision B4), but
// BlockedRuns reports both runs and the chain each waits on (B1).
func TestReciprocalSerialWaitIsReported(t *testing.T) {
	both := []author.Step{
		author.Send("ask", map[string]author.Expr{"text": author.String("you first")}),
		author.Receive("reply", map[string]string{"text": "answer"}),
		author.Receive("ask", map[string]string{"text": "question"}),
		author.Send("reply", map[string]author.Expr{"text": author.String("after you")}),
		author.Success(),
	}
	path := exchangeStore(t, both, both)
	runs := exchangeRuns(t, path)
	if runs["a"].Status != "open" || runs["b"].Status != "open" {
		t.Fatalf("runs %+v", runs)
	}
	report, err := runtime.BlockedRuns(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Blocked) != 2 {
		t.Fatalf("blocked %+v", report.Blocked)
	}
	for _, b := range report.Blocked {
		peer := map[string]string{"a": "b", "b": "a"}[b.Run.Subject]
		if b.Wait != "message" || b.Source != peer || b.Obligation != "answer" || len(b.Chain) != 1 || b.Chain[0].Run.Subject != peer || !b.Chain[0].Blocked {
			t.Fatalf("blocked run %+v", b)
		}
	}
	// A served exchange reports nothing.
	served := exchangeStore(t,
		[]author.Step{author.Send("ask", map[string]author.Expr{"text": author.String("q")}), author.Receive("reply", map[string]string{"text": "answer"}), author.Success()},
		[]author.Step{author.Receive("ask", map[string]string{"text": "question"}), author.Send("reply", map[string]author.Expr{"text": author.String("a")}), author.Success()})
	exchangeRuns(t, served)
	if report, err = runtime.BlockedRuns(t.Context(), served, runtime.DefaultLimits()); err != nil || len(report.Blocked) != 0 {
		t.Fatalf("served exchange %+v %v", report, err)
	}
}

// The runtime checks supervision itself rather than trusting the compiler:
// tampered program bytes with a correct hash are refused at Create.
func TestRuntimeRefusesTamperedSupervision(t *testing.T) {
	sup, err := author.Compile(supervisorDefinition([]string{"Retry"}))
	if err != nil {
		t.Fatal(err)
	}
	for name, edit := range map[string][2]string{
		"undeclared operation":       {`"Text":"Retry"`, `"Text":"RetireSubject"`},
		"supervision on 1g":          {`"Semantics":"alan/1h/v1"`, `"Semantics":"alan/1g/v1"`},
		"observe-only declaration":   {`"Operations":["Retry"]`, `"Operations":null`},
		"wait on another obligation": {`"Text":"outcome"`, `"Text":"elsewhere"`},
	} {
		t.Run(name, func(t *testing.T) {
			raw := string(sup.Bytes())
			if !strings.Contains(raw, edit[0]) {
				t.Fatalf("fixture lacks %s", edit[0])
			}
			p, err := author.Application{
				"supervisor": {Artifact: sup, Inputs: map[string]schema.Value{"second": schema.Text("ok")}},
				"worker":     {Artifact: supervisionWorker(t)},
			}.Provision()
			if err != nil {
				t.Fatal(err)
			}
			for i, a := range p.Programs {
				if a.ID == sup.ID() {
					b := []byte(strings.ReplaceAll(raw, edit[0], edit[1]))
					sum := sha256.Sum256(b)
					id := hex.EncodeToString(sum[:])
					var head struct{ Semantics string }
					if err := json.Unmarshal(b, &head); err != nil {
						t.Fatal(err)
					}
					p.Programs[i] = runtime.Artifact{ID: id, Semantics: head.Semantics, Bytes: b}
					for j := range p.Runs {
						if p.Runs[j].ProgramID == a.ID {
							p.Runs[j].ProgramID = id
						}
					}
				}
			}
			if _, err := runtime.Create(t.Context(), filepath.Join(t.TempDir(), "s.sqlite"), p, runtime.DefaultLimits()); err == nil {
				t.Fatal("tampered supervisor accepted")
			} else {
				t.Log(err)
			}
		})
	}
}
