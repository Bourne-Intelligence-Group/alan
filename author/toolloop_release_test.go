package author_test

// ALN-56: a tool loop continues past an unknown tool outcome only through an
// operator release (formats 47-50). Ported from research 657722cc
// (research/toolchoice/release_test.go, witnesses M4, M7 and M8). See
// docs/research-ports/unknown-release.md.

import (
	"errors"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

func releasable(p *runtime.Provision) { p.UnknownRelease = true }

// unknownSearch runs the loop until its first search ends unknown, which
// leaves the run open at the search's Await.
func unknownSearch(t *testing.T, script []move) *loopFixture {
	t.Helper()
	f := newLoop(t, script, releasable)
	f.search.disposition = "unknown"
	report, err := f.run(f.adapters(), 500)
	if err != nil {
		t.Fatal(err)
	}
	f.search.disposition = ""
	if !report.Quiescent || len(report.OpenRuns) != 1 || f.search.n() != 1 {
		t.Fatalf("report=%+v search=%d", report, f.search.n())
	}
	return f
}

// release opens a later owner and releases the single unknown operation.
func (f *loopFixture) release(reason string) runtime.UnknownRelease {
	f.t.Helper()
	s, err := runtime.Open(f.t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		f.t.Fatal(err)
	}
	defer s.Close()
	bases, err := s.UnknownBases(f.t.Context())
	if err != nil || len(bases) != 1 {
		f.t.Fatalf("bases=%+v err=%v", bases, err)
	}
	r, err := s.ReleaseUnknown(f.t.Context(), bases[0], reason)
	if err != nil {
		f.t.Fatalf("release: %v", err)
	}
	return r
}

// M7: after an unknown search, a later owner releases the await. The model
// sees released_unknown on its next turn and the loop finishes. The search is
// sent once, and Replay and Inspect accept the store.
func TestToolLoopReleaseLetsLoopFinish(t *testing.T) {
	f := unknownSearch(t, []move{{tool: "search", query: "reading room opening"}, {tool: "finish", text: "The search result is unknown."}})
	r := f.release("search service lost the connection; the query has no side effects")
	run := f.finish()
	if run.Projection.Status != "succeeded" || f.search.n() != 1 || f.model.n() != 2 {
		t.Fatalf("status=%s search=%d model=%d", run.Projection.Status, f.search.n(), f.model.n())
	}
	if !strings.Contains(f.model.seen[1], `"text":"released_unknown"`) {
		t.Fatalf("model did not see the release: %s", f.model.seen[1])
	}
	in, err := runtime.Inspect(t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Releases) != 1 || in.Releases[0].Release != r || !in.Releases[0].Consumed || in.Releases[0].LateResult {
		t.Fatalf("releases=%+v", in.Releases)
	}
	cut, err := runtime.InspectExecution(t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatalf("typed inspection: %v", err)
	}
	// The release changes what the program saw, not what is known: the
	// search stays reserved with an unresolved consequence.
	for _, e := range cut.Effects {
		if e.Capability == "corpus" && (e.OperationID != r.Basis.Operation || e.State != runtime.EffectReservedUnknown || e.Consequence != runtime.ConsequenceUnresolved) {
			t.Fatalf("released search %s: state=%s consequence=%s", e.OperationID, e.State, e.Consequence)
		}
	}
	released := 0
	for _, o := range cut.Observations {
		if o.Origin == "release" {
			released++
			if o.SourceOperationID != r.Basis.Operation || o.SelectedAt == nil {
				t.Fatalf("release observation %+v", o)
			}
		}
	}
	if released != 1 {
		t.Fatalf("release observations=%d", released)
	}
}

// M8: after the release the model proposes the identical search. The runtime
// refuses it as unresolved_duplicate before any send, and the model sees that.
// A rephrased search is sent: the fence is not business deduplication.
func TestToolLoopReleaseFencesIdenticalCall(t *testing.T) {
	f := unknownSearch(t, []move{
		{tool: "search", query: "reading room opening"},
		{tool: "search", query: "reading room opening"},
		{tool: "search", query: "reading room hours"},
		{tool: "finish", text: "It opens at nine."},
	})
	f.release("operator accepts the unknown search")
	run := f.finish()
	if run.Projection.Status != "succeeded" || f.search.n() != 2 || f.model.n() != 4 {
		t.Fatalf("status=%s search=%d model=%d", run.Projection.Status, f.search.n(), f.model.n())
	}
	if !strings.Contains(f.model.seen[2], `"text":"unresolved_duplicate"`) {
		t.Fatalf("model did not see the fence: %s", f.model.seen[2])
	}
	if !strings.Contains(f.model.seen[3], `"text":"search ok"`) {
		t.Fatalf("rephrased search was not sent: %s", f.model.seen[3])
	}
}

// M4: the owner that gated the call cannot release it, even after its
// transport ended, because the gate is not the send. Only a later owner can.
func TestToolLoopReleaseRefusedToGatingOwner(t *testing.T) {
	f := newLoop(t, researchScript, releasable)
	f.search.disposition = "unknown"
	s, err := runtime.Open(t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: 500, MaxDispatch: 50, Adapters: f.adapters()}); err != nil {
		t.Fatal(err)
	}
	bases, err := s.UnknownBases(t.Context())
	if err != nil || len(bases) != 1 {
		t.Fatalf("bases=%+v err=%v", bases, err)
	}
	if _, err = s.ReleaseUnknown(t.Context(), bases[0], "same owner"); !errors.Is(err, runtime.ErrReleaseRefused) || !strings.Contains(err.Error(), "gate_owner_current") {
		t.Fatalf("gating owner released: %v", err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	f.release("later owner")
}

// A store created without Provision.UnknownRelease refuses releases, and the
// release line cannot be combined with composition or reconciliation.
func TestToolLoopReleaseNeedsReleaseFormat(t *testing.T) {
	f := newLoop(t, researchScript, nil)
	s, err := runtime.Open(t.Context(), f.path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.UnknownBases(t.Context()); !errors.Is(err, runtime.ErrVersion) {
		t.Fatalf("bases on an ordinary store: %v", err)
	}
	if _, err = s.ReleaseUnknown(t.Context(), runtime.ReleaseBasis{}, "r"); !errors.Is(err, runtime.ErrVersion) {
		t.Fatalf("release on an ordinary store: %v", err)
	}
}
