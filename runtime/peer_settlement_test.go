package runtime_test

// Settling a send between two stores (port of alan-research ALN-83 and
// ALN-84; see docs/research-ports/peer-settlement.md). Store A sends one
// message to store B through an adapter that admits it into B. When the reply
// is lost, a later owner of A asks B for fence-if-absent and adopts B's
// statement. The same flow runs on the line of v0.3 and v0.4, which adopts an
// unchecked answer.
// Research's TCP and fault-proxy experiment (research/crosshost) is not
// ported; these tests use the public API in one process.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// peerLink is A's adapter. It admits the send into B under the send's key.
// deliver=false loses the request; reply=false loses B's answer. Either way
// A sees an unknown outcome.
type peerLink struct {
	b              *runtime.Store
	deliver, reply bool
	attempts       bool // pass the attempt, which only a v0.5 receiver records
	sent           []string
	keys           map[string]string // request ID -> key
}

func (p *peerLink) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: r, Protocol: "test/peer", Endpoint: "b", MaxResponseBytes: 1024}, nil
}

func (p *peerLink) Execute(ctx context.Context, pr effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: pr.Request.ID, Key: pr.Request.Key, Disposition: "unknown"}
	p.sent = append(p.sent, pr.Request.Key)
	if p.keys == nil {
		p.keys = map[string]string{}
	}
	p.keys[pr.Request.ID] = pr.Request.Key
	if !p.deliver {
		return c
	}
	in := runtime.Input{TransportID: pr.Request.Key, LogicalID: pr.Request.Key, Target: "receiver", Obligation: "inbox", Payload: map[string]schema.Value{"text": pr.Request.Payload["text"]}}
	if p.attempts {
		in.Attempt = effects.Attempt(ctx)
	}
	res, err := p.b.AdmitInput(ctx, in)
	if err != nil || !res.Accepted || !p.reply {
		return c
	}
	c.Disposition = "validated"
	c.Payload = in.Payload
	return c
}

type peerPair struct {
	t            *testing.T
	aPath, bPath string
	b            *runtime.Store
	link         *peerLink
	earlier      bool // A is on the line of v0.3 and v0.4
}

// eachPeerLine runs a flow on both peer settlement lines.
func eachPeerLine(t *testing.T, flow func(*testing.T, *peerPair)) {
	t.Run("statement", func(t *testing.T) { flow(t, newPeerPair(t, false)) })
	t.Run("earlier line", func(t *testing.T) { flow(t, newPeerPair(t, true)) })
}

// newPeerPair creates A, which sends "hello" and, when the send does not bind
// valid=true, sends the byte-identical message once more, and B, which
// receives one message.
func newPeerPair(t *testing.T, earlier bool) *peerPair {
	t.Helper()
	dir := t.TempDir()
	pp := &peerPair{t: t, aPath: filepath.Join(dir, "a.db"), bPath: filepath.Join(dir, "b.db"), earlier: earlier}
	var steps []author.Step
	retry := []author.Step{author.Failure()}
	for n := 2; n >= 1; n-- {
		id := fmt.Sprint("send", n)
		steps = []author.Step{
			author.Request(id, "deliver", map[string]author.Expr{"text": author.String("hello")}, nil),
			author.Await("deliver", id, map[string]string{"text": "text" + id, "valid": "valid" + id, "disposition": "disposition" + id}),
			author.IfEqual(author.Var("valid"+id), author.Boolean(true), []author.Step{author.Success()}, retry),
		}
		retry = steps
	}
	sender, err := author.Compile(author.Definition{
		Name:    "sender",
		Effects: map[string]author.Effect{"deliver": {Capability: "peer", Input: schema.Record{"text": {Kind: "string", MaxBytes: 20}}, Output: schema.Record{"text": {Kind: "string", MaxBytes: 20}}}},
		Steps:   steps,
	})
	if err != nil {
		t.Fatal(err)
	}
	pa, err := (author.Application{"sender": {Artifact: sender}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	pa.PeerSettlement = true
	receiver, err := author.Compile(author.Definition{
		Name:  "receiver",
		Ports: map[string]author.Port{"inbox": {Local: true, Peer: "local", Obligation: "inbox", Receive: schema.Record{"text": {Kind: "string", MaxBytes: 20}}}},
		Steps: []author.Step{author.Receive("inbox", map[string]string{"text": "text"}), author.Success()},
	})
	if err != nil {
		t.Fatal(err)
	}
	pb, err := (author.Application{"receiver": {Artifact: receiver}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if pp.b, err = runtime.Create(ctx, pp.bPath, pb, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pp.b.Close() })
	if earlier {
		pa.WithoutAdmissionLog = true
	} else {
		pa.PeerRoutes = map[string]runtime.PeerRoute{"peer": {Namespace: pp.b.Namespace(), Subject: "receiver", Obligation: "inbox"}}
	}
	a, err := runtime.Create(ctx, pp.aPath, pa, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	a.Close()
	pp.link = &peerLink{b: pp.b, deliver: true, reply: true, attempts: !earlier}
	return pp
}

// runA runs a new owner of A to quiescence.
func (pp *peerPair) runA() runtime.RunReport {
	pp.t.Helper()
	a, err := runtime.Open(pp.t.Context(), pp.aPath, runtime.DefaultLimits())
	if err != nil {
		pp.t.Fatal(err)
	}
	defer a.Close()
	rep, err := a.Run(pp.t.Context(), runtime.RunOptions{Adapters: map[string]effects.Adapter{"peer": pp.link}, MaxSteps: 50, MaxDispatch: 50})
	if err != nil {
		pp.t.Fatal(err)
	}
	return rep
}

// settle opens a new owner of A, fences each unknown send's key at B and
// adopts B's answer. It returns the answers in send order.
func (pp *peerPair) settle() []string {
	pp.t.Helper()
	ctx := pp.t.Context()
	a, err := runtime.Open(ctx, pp.aPath, runtime.DefaultLimits())
	if err != nil {
		pp.t.Fatal(err)
	}
	defer a.Close()
	bases, err := a.UnknownBases(ctx)
	if err != nil {
		pp.t.Fatal(err)
	}
	var answers []string
	for _, basis := range bases {
		key := pp.keyOf(basis.Operation)
		if !pp.earlier {
			st, err := pp.b.FenceStatement(ctx, key)
			if err != nil {
				pp.t.Fatal(err)
			}
			if _, err = a.AdoptStatement(ctx, basis, st); err != nil {
				pp.t.Fatalf("adopt %+v: %v", st, err)
			}
			answers = append(answers, st.Answer)
			continue
		}
		f, err := pp.b.FenceInput(ctx, key)
		if err != nil {
			pp.t.Fatal(err)
		}
		ev := runtime.PeerEvidence{Key: key, Answer: f.State}
		if f.State == runtime.PeerAdmitted {
			ev.Payload = map[string]schema.Value{"text": schema.Text("hello")}
		}
		if _, err = a.AdoptPeerAnswer(ctx, basis, ev); err != nil {
			pp.t.Fatalf("adopt %s: %v", f.State, err)
		}
		answers = append(answers, f.State)
	}
	return answers
}

func (pp *peerPair) keyOf(operation string) string {
	pp.t.Helper()
	k, ok := pp.link.keys[operation]
	if !ok {
		pp.t.Fatalf("no send for %s in %v", operation, pp.link.keys)
	}
	return k
}

func (pp *peerPair) status(path string) string {
	pp.t.Helper()
	rep, err := runtime.Replay(pp.t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		pp.t.Fatalf("replay %s: %v", filepath.Base(path), err)
	}
	return rep.Runs[0].Projection.Status
}

// B admitted the send and the reply was lost. B's fence answers admitted,
// A adopts it, and A's run succeeds without sending again.
func TestPeerSettlementAdoptsAdmitted(t *testing.T) {
	eachPeerLine(t, testPeerSettlementAdoptsAdmitted)
}

func testPeerSettlementAdoptsAdmitted(t *testing.T, pp *peerPair) {
	pp.link.reply = false
	if rep := pp.runA(); len(rep.OpenRuns) != 1 {
		t.Fatalf("first run %+v", rep)
	}
	if got := pp.settle(); len(got) != 1 || got[0] != runtime.PeerAdmitted {
		t.Fatalf("answers %v", got)
	}
	pp.link.reply = true
	if rep := pp.runA(); len(rep.OpenRuns) != 0 || len(pp.link.sent) != 1 {
		t.Fatalf("run %+v sent %v", rep, pp.link.sent)
	}
	if a := pp.status(pp.aPath); a != "succeeded" {
		t.Fatalf("sender %s", a)
	}
	if _, err := pp.b.Run(t.Context(), runtime.RunOptions{MaxSteps: 50, MaxDispatch: 1}); err != nil {
		t.Fatal(err)
	}
	pp.b.Close()
	if b := pp.status(pp.bPath); b != "succeeded" {
		t.Fatalf("receiver %s", b)
	}
	cut, err := runtime.InspectExecution(t.Context(), pp.aPath, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(cut.Effects) != 1 || cut.Effects[0].Consequence != runtime.ConsequencePeerAdopted {
		t.Fatalf("effects %+v", cut.Effects)
	}
}

// The request was lost. B fences the key and A adopts "fenced" as known not
// applied, so the program's byte-identical retry is sent and admitted. The
// lost original, arriving late, is refused by the fence. B receives the
// message once.
func TestPeerSettlementFenceThenIdenticalRetry(t *testing.T) {
	eachPeerLine(t, testPeerSettlementFenceThenIdenticalRetry)
}

func testPeerSettlementFenceThenIdenticalRetry(t *testing.T, pp *peerPair) {
	pp.link.deliver = false
	pp.runA()
	if got := pp.settle(); len(got) != 1 || got[0] != runtime.PeerFenced {
		t.Fatalf("answers %v", got)
	}
	original := pp.link.sent[0]
	pp.link.deliver = true
	if rep := pp.runA(); len(rep.OpenRuns) != 0 || len(pp.link.sent) != 2 {
		t.Fatalf("retry run %+v sent %v", rep, pp.link.sent)
	}
	_, err := pp.b.AdmitInput(t.Context(), runtime.Input{TransportID: original, LogicalID: original, Target: "receiver", Obligation: "inbox", Payload: map[string]schema.Value{"text": schema.Text("hello")}})
	if !errors.Is(err, runtime.ErrInputFenced) || !errors.Is(err, runtime.ErrConflict) {
		t.Fatalf("late original: %v", err)
	}
	if a := pp.status(pp.aPath); a != "succeeded" {
		t.Fatalf("sender %s", a)
	}
	in, err := runtime.Inspect(t.Context(), pp.bPath, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(in.InputFences) != 1 || in.InputFences[0].TransportID != original {
		t.Fatalf("fences %+v", in.InputFences)
	}
	if _, err := pp.b.Run(t.Context(), runtime.RunOptions{MaxSteps: 50, MaxDispatch: 1}); err != nil {
		t.Fatal(err)
	}
	pp.b.Close()
	if b := pp.status(pp.bPath); b != "succeeded" {
		t.Fatalf("receiver %s", b)
	}
}
