package author_test

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// inspectRun inspects path and returns the run id with the store's pending
// receive for it.
func inspectRun(t *testing.T, path string, id runtime.RunID) (*runtime.ExecutionRun, string) {
	t.Helper()
	cut, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	run, ok := cut.Run(id)
	if !ok {
		t.Fatalf("no run %v", id)
	}
	for _, p := range cut.Pending {
		if p.Run == id && (p.Kind == "waiting_message" || p.Kind == "matching_observation" || p.Kind == "unresolved_receive") {
			return run, p.Kind
		}
	}
	return run, ""
}

// Inspection must accept what a FollowGenerations receive accepts: a message
// from any generation of its peer, with the generation bound (ALN-147).
func TestInspectFollowGenerationsReceive(t *testing.T) {
	path, prov := generationApp(t, true)
	s, err := runtime.Create(t.Context(), path, prov, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	x := stepper{t, s}
	p1, p2, w := runtime.RunID{Subject: "P", Generation: 1}, runtime.RunID{Subject: "P", Generation: 2}, runtime.RunID{Subject: "W", Generation: 1}

	run, kind := inspectRun(t, path, w)
	if kind != "waiting_message" || run.Wait == nil || !run.Wait.Resolved || run.Wait.Source != "P" || run.Wait.SourceGeneration != 0 {
		t.Fatalf("wait before any request: %q %+v", kind, run.Wait)
	}
	x.step(p1, "")
	first := x.deliver(intentID("P", 1, 1))
	x.step(p1, x.decide(p1, false))
	x.step(p1, "")
	x.step(p1, "")
	retry := x.step(runtime.RunID{Subject: "S", Generation: 1}, "")
	request, err := s.LoadLifecycleRequest(t.Context(), retry.Projection.Data["pending"].Text)
	if err != nil {
		t.Fatal(err)
	}
	if auth, err := s.AuthorizeIntent(t.Context(), request.Intent.ID); err != nil || !auth.Allowed {
		t.Fatalf("retry authorization %+v %v", auth, err)
	}
	if result, err := s.DecideLifecycle(t.Context(), request); err != nil || !result.Accepted {
		t.Fatalf("retry %+v %v", result, err)
	}
	x.step(p2, "")
	second := x.deliver(intentID("P", 2, 1))
	// One request from each generation of P now matches the same receive.
	if run, kind = inspectRun(t, path, w); kind != "matching_observation" || len(run.Wait.MatchingObservationIDs) != 2 {
		t.Fatalf("requests of both generations: %q %+v", kind, run.Wait)
	}
	x.step(w, first.ObservationID)
	if run, _ = inspectRun(t, path, w); run.Projection.Data["g1"] != executor.Int(1) {
		t.Fatalf("after the first receive: %+v", run.Projection)
	}
	x.step(w, "")
	x.step(w, second.ObservationID)
	if run, _ = inspectRun(t, path, w); run.Projection.Data["g2"] != executor.Int(2) {
		t.Fatalf("after the second receive: %+v", run.Projection)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}

	// A bound generation that differs from the selected message is corruption.
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const old, altered = `"g2":{"Kind":"int","Number":2`, `"g2":{"Kind":"int","Number":1`
	for _, q := range []string{
		`UPDATE history SET successor=CAST(replace(successor,?,?) AS BLOB) WHERE subject='W' AND sequence=3 AND instr(successor,?)>0`,
		`UPDATE runs SET projection=CAST(replace(projection,?,?) AS BLOB) WHERE subject='W' AND instr(projection,?)>0`,
	} {
		r, err := db.Exec(q, old, altered, old)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("altered %d rows: %v", n, err)
		}
	}
	if _, err = runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits()); !errors.Is(err, runtime.ErrCorrupt) || !strings.Contains(err.Error(), "selected observation binding") {
		t.Fatalf("altered generation binding: %v", err)
	}
}
