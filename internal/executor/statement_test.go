//go:build integration

package executor

// The sending side of peer settlement (alan-protocol 0.1.0 EFF-19 to EFF-30,
// ALN-137): formats 146-157, which log admissions and consume in admission
// order, with release and peer settlement as independent options, and adoption
// of a peer's statement in formats 150-157.

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

var statementPeer = strings.Repeat("ab", 32)

var statementRoute = PeerRoute{Namespace: statementPeer, Subject: "bob", Obligation: "mail"}

func routed(p *Provision) {
	p.UnknownRelease, p.PeerSettlement = false, true
	p.PeerRoutes = map[string]PeerRoute{"model": statementRoute}
}

func routedWithRelease(p *Provision) { routed(p); p.UnknownRelease = true }

// statementFixture is peerFixture on a production format with a route.
func statementFixture(t *testing.T, transport string, edit func(*Provision)) (path, id string, s *Store, basis ReleaseBasis, late adapterCompletion) {
	t.Helper()
	path, id = releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, edit)
	s = openRelease(t, path)
	late = gateWith(t, t.Context(), s, id, transport)
	s.Close()
	s = openRelease(t, path)
	t.Cleanup(func() { s.Close() })
	var err error
	if basis, err = s.UnknownBasis(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	return path, id, s, basis, late
}

func admittedStatement(key string, attempt int64) PeerStatement {
	return PeerStatement{Issuer: statementPeer, Key: key, Answer: PeerAdmitted, Subject: "bob", Obligation: "mail", Payload: map[string]Value{"answer": Text("ok")}, Attempt: attempt}
}

func refusedStatement(key string) PeerStatement {
	return PeerStatement{Issuer: statementPeer, Key: key, Answer: PeerRefused, Subject: "bob", Obligation: "mail"}
}

func fencedStatement(key string) PeerStatement {
	return PeerStatement{Issuer: statementPeer, Key: key, Answer: PeerFenced}
}

func inspected(t *testing.T, path string) Inspection {
	t.Helper()
	in, err := Inspect(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = InspectExecution(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("execution inspection: %v", err)
	}
	return in
}

func TestAdoptStatement(t *testing.T) {
	for name, c := range map[string]struct {
		statement   func(key string, attempt int64) PeerStatement
		disposition string
		answer      string
	}{
		"admitted": {admittedStatement, "validated", "ok"},
		"refused":  {func(k string, _ int64) PeerStatement { return refusedStatement(k) }, peerNotAppliedDisposition, ""},
		"fenced":   {func(k string, _ int64) PeerStatement { return fencedStatement(k) }, peerNotAppliedDisposition, ""},
	} {
		t.Run(name, func(t *testing.T) {
			path, id, s, basis, _ := statementFixture(t, "unknown", routed)
			st := c.statement(peerKey(t, s, id), basis.GateEpoch)
			adoption, err := s.AdoptStatement(t.Context(), basis, st)
			if err != nil {
				t.Fatal(err)
			}
			if adoption.Statement == nil || !reflect.DeepEqual(*adoption.Statement, st) || adoption.Applied() != (name == "admitted") {
				t.Fatalf("adoption=%+v", adoption)
			}
			run := runToEnd(t, s)
			if d := run.Projection.Data; d["disposition"].Text != c.disposition || d["answer"].Text != c.answer {
				t.Fatalf("projection=%+v", run.Projection)
			}
			// The first adoption is the record: repeating it changes nothing.
			if again, err := s.AdoptStatement(t.Context(), basis, st); err != nil || !reflect.DeepEqual(again, adoption) {
				t.Fatalf("repeat: %+v %v", again, err)
			}
			s.Close()
			if r := mustReplay(t, path); r.Contested != 0 {
				t.Fatalf("contested=%d", r.Contested)
			}
			in := inspected(t, path)
			if len(in.PeerAdoptions) != 1 || !reflect.DeepEqual(in.PeerAdoptions[0].Adoption, adoption) || in.PeerAdoptions[0].Contested || !reflect.DeepEqual(in.PeerRoutes, map[string]PeerRoute{"model": statementRoute}) {
				t.Fatalf("adoptions=%+v routes=%+v", in.PeerAdoptions, in.PeerRoutes)
			}
		})
	}
}

// EFF-25 and EFF-29: a statement that is malformed, or about something else,
// is invalid. Nothing is recorded, before an adoption or after one.
func TestAdoptStatementInvalid(t *testing.T) {
	other := strings.Repeat("cd", 32)
	edits := map[string]func(*PeerStatement){
		"unknown answer":        func(st *PeerStatement) { st.Answer = "absent" },
		"no issuer":             func(st *PeerStatement) { st.Issuer = "" },
		"no subject":            func(st *PeerStatement) { st.Subject = "" },
		"no obligation":         func(st *PeerStatement) { st.Obligation = "" },
		"no payload":            func(st *PeerStatement) { st.Payload = nil },
		"no attempt":            func(st *PeerStatement) { st.Attempt = 0 },
		"negative attempt":      func(st *PeerStatement) { st.Attempt = -1 },
		"refused with payload":  func(st *PeerStatement) { st.Answer, st.Attempt = PeerRefused, 0 },
		"refused with attempt":  func(st *PeerStatement) { st.Answer, st.Payload = PeerRefused, nil },
		"fenced with subject":   func(st *PeerStatement) { *st = fencedStatement(st.Key); st.Subject = "bob" },
		"fenced with payload":   func(st *PeerStatement) { *st = fencedStatement(st.Key); st.Payload = map[string]Value{} },
		"another key":           func(st *PeerStatement) { st.Key = ExternalKey(other, "x") },
		"another issuer":        func(st *PeerStatement) { st.Issuer = other },
		"another subject":       func(st *PeerStatement) { st.Subject = "carol" },
		"another obligation":    func(st *PeerStatement) { st.Obligation = "memo" },
		"another attempt":       func(st *PeerStatement) { st.Attempt++ },
		"payload type":          func(st *PeerStatement) { st.Payload = map[string]Value{"answer": Int(1)} },
		"payload field missing": func(st *PeerStatement) { st.Payload = map[string]Value{} },
	}
	path, id, s, basis, _ := statementFixture(t, "unknown", routed)
	good := admittedStatement(peerKey(t, s, id), basis.GateEpoch)
	check := func(when string) {
		for name, edit := range edits {
			st := good
			edit(&st)
			if _, err := s.AdoptStatement(t.Context(), basis, st); !errors.Is(err, ErrAdoptionRefused) || !errors.Is(err, fs.ErrInvalid) {
				t.Errorf("%s, %s: %v", when, name, err)
			}
		}
	}
	check("before adoption")
	if _, err := s.AdoptStatement(t.Context(), basis, good); err != nil {
		t.Fatal(err)
	}
	check("after adoption")
	s.Close()
	mustReplay(t, path)
	if in := inspected(t, path); len(in.PeerAdoptions) != 1 || len(in.PeerAdoptions[0].ConflictingStatements) != 0 {
		t.Fatalf("adoptions=%+v", in.PeerAdoptions)
	}
}

// EFF-19: the store, the call or its owner is not in a state that allows an
// adoption. These are not faults of the statement.
func TestAdoptStatementPreconditions(t *testing.T) {
	refused := func(t *testing.T, err error, why string) {
		t.Helper()
		if !errors.Is(err, ErrAdoptionRefused) || errors.Is(err, fs.ErrInvalid) || !strings.Contains(err.Error(), why) {
			t.Fatalf("got %v, want %s", err, why)
		}
	}
	t.Run("gate owner", func(t *testing.T) {
		path, id := releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, routed)
		s := openRelease(t, path)
		defer s.Close()
		_ = gateWith(t, t.Context(), s, id, "unknown")
		basis, err := s.UnknownBasis(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.AdoptStatement(t.Context(), basis, fencedStatement(peerKey(t, s, id)))
		refused(t, err, "gate_owner_current")
	})
	t.Run("no route", func(t *testing.T) {
		_, id, s, basis, _ := statementFixture(t, "unknown", func(p *Provision) {
			routed(p)
			p.PeerRoutes = map[string]PeerRoute{"mailer": statementRoute}
		})
		_, err := s.AdoptStatement(t.Context(), basis, fencedStatement(peerKey(t, s, id)))
		refused(t, err, "no_route")
	})
	t.Run("store without peer settlement", func(t *testing.T) {
		_, id, s, basis, _ := statementFixture(t, "unknown", func(*Provision) {})
		_, err := s.AdoptStatement(t.Context(), basis, fencedStatement(peerKey(t, s, id)))
		refused(t, err, "no_peer_settlement")
	})
	t.Run("released", func(t *testing.T) {
		_, id, s, basis, _ := statementFixture(t, "unknown", routedWithRelease)
		if _, err := s.ReleaseUnknown(t.Context(), basis, "operator"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdoptStatement(t.Context(), basis, fencedStatement(peerKey(t, s, id))); !errors.Is(err, ErrStale) {
			t.Fatalf("adoption after release: %v", err)
		}
	})
	t.Run("earlier line", func(t *testing.T) {
		_, id, s, basis, _ := peerFixture(t, "unknown")
		if _, err := s.AdoptStatement(t.Context(), basis, fencedStatement(peerKey(t, s, id))); !errors.Is(err, ErrVersion) {
			t.Fatalf("statement on format 51: %v", err)
		}
	})
	t.Run("answer without a statement", func(t *testing.T) {
		_, id, s, basis, _ := statementFixture(t, "unknown", routed)
		if _, err := s.AdoptPeerAnswer(t.Context(), basis, PeerEvidence{Key: peerKey(t, s, id), Answer: PeerFenced}); !errors.Is(err, ErrVersion) {
			t.Fatalf("unchecked answer on format 150: %v", err)
		}
	})
}

// Release and peer settlement are independent: neither option enables the
// other.
func TestSettlementOptionsIndependent(t *testing.T) {
	_, id, s, basis, _ := statementFixture(t, "unknown", routed)
	if _, err := s.ReleaseUnknown(t.Context(), basis, "operator"); !errors.Is(err, ErrReleaseRefused) || !strings.Contains(err.Error(), "no_release") {
		t.Fatalf("release without the option: %v", err)
	}
	if _, err := s.AdoptStatement(t.Context(), basis, fencedStatement(peerKey(t, s, id))); err != nil {
		t.Fatal(err)
	}
}

// EFF-22 and EFF-30: the first adoption stands, and evidence against it is
// kept and shown.
func TestAdoptStatementContested(t *testing.T) {
	path, id, s, basis, _ := statementFixture(t, "unknown", routed)
	key := peerKey(t, s, id)
	first, err := s.AdoptStatement(t.Context(), basis, fencedStatement(key))
	if err != nil {
		t.Fatal(err)
	}
	conflict := func(st PeerStatement) {
		t.Helper()
		if got, err := s.AdoptStatement(t.Context(), basis, st); !errors.Is(err, ErrAdoptionConflict) || !reflect.DeepEqual(got, first) {
			t.Fatalf("differing statement: %+v %v", got, err)
		}
	}
	conflict(refusedStatement(key))
	conflict(refusedStatement(key))
	// Statements beyond the bound are still conflicts, but are not retained.
	for i := range maxPeerConflictsPerKey + 3 {
		st := admittedStatement(key, basis.GateEpoch)
		st.Payload = map[string]Value{"answer": Text(strings.Repeat("x", i))}
		conflict(st)
	}
	if run := runToEnd(t, s); run.Projection.Data["disposition"].Text != peerNotAppliedDisposition {
		t.Fatalf("projection=%+v", run.Projection)
	}
	s.Close()
	if r := mustReplay(t, path); r.Contested != 1 {
		t.Fatalf("contested=%d", r.Contested)
	}
	in := inspected(t, path)
	if a := in.PeerAdoptions[0]; !a.Contested || len(a.ConflictingStatements) != maxPeerConflictsPerKey || !reflect.DeepEqual(a.ConflictingStatements[0], refusedStatement(key)) {
		t.Fatalf("adoption=%+v", a)
	}
}

// A late transport result contests an adoption only when it contradicts it.
func TestAdoptStatementLateResult(t *testing.T) {
	for name, c := range map[string]struct {
		transport string
		statement func(key string, attempt int64) PeerStatement
		contested int
	}{
		"applied after fenced": {"validated", func(k string, _ int64) PeerStatement { return fencedStatement(k) }, 1},
		"same output":          {"validated", admittedStatement, 0},
		"other output": {"validated", func(k string, n int64) PeerStatement {
			st := admittedStatement(k, n)
			st.Payload = map[string]Value{"answer": Text("no")}
			return st
		}, 1},
		"no output after a refusal": {"provider_error", func(k string, _ int64) PeerStatement { return refusedStatement(k) }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			path, id, s, basis, late := statementFixture(t, c.transport, routed)
			if _, err := s.AdoptStatement(t.Context(), basis, c.statement(peerKey(t, s, id), basis.GateEpoch)); err != nil {
				t.Fatal(err)
			}
			if err := s.accountAdapter(t.Context(), late); err != nil {
				t.Fatal(err)
			}
			runToEnd(t, s)
			s.Close()
			if r := mustReplay(t, path); r.Contested != c.contested {
				t.Fatalf("contested=%d, want %d", r.Contested, c.contested)
			}
			if a := inspected(t, path).PeerAdoptions[0]; !a.LateResult || a.Contested != (c.contested == 1) {
				t.Fatalf("adoption=%+v", a)
			}
		})
	}
}

// Settlement runs in one direction (decision 4 on ALN-137). A store that
// settles its calls with a peer never answers for that peer's calls, so the
// two can never each wait on the other's statement.
func TestSettlementOneDirection(t *testing.T) {
	path, _ := releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, routed)
	s := openRelease(t, path)
	key := ExternalKey(statementPeer, "call")
	if _, err := s.FenceInput(t.Context(), key); !errors.Is(err, ErrFenceRefused) {
		t.Fatalf("FenceInput for a routed peer: %v", err)
	}
	if _, err := s.FenceStatement(t.Context(), key); !errors.Is(err, ErrFenceRefused) {
		t.Fatalf("FenceStatement for a routed peer: %v", err)
	}
	// Another spelling of the same key is not a way around it.
	if _, err := s.FenceInput(t.Context(), strings.Replace(key, ",", " , ", 1)); !errors.Is(err, ErrFenceRefused) {
		t.Fatalf("respelled key: %v", err)
	}
	for _, free := range []string{ExternalKey(strings.Repeat("cd", 32), "call"), "local-key"} {
		if f, err := s.FenceInput(t.Context(), free); err != nil || f.State != PeerFenced {
			t.Fatalf("fence %s: %+v %v", free, f, err)
		}
	}
	s.Close()
	if in := inspected(t, path); len(in.InputFences) != 2 {
		t.Fatalf("fences=%+v", in.InputFences)
	}
}

func TestPeerRoutesProvision(t *testing.T) {
	base := func() Provision {
		var p Provision
		releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, routed, func(q *Provision) { p = *q })
		return p
	}
	for name, edit := range map[string]func(*Provision){
		"without peer settlement": func(p *Provision) { p.PeerSettlement, p.UnknownRelease = false, true },
		"no capability":           func(p *Provision) { p.PeerRoutes = map[string]PeerRoute{"": statementRoute} },
		"bad namespace":           func(p *Provision) { p.PeerRoutes = map[string]PeerRoute{"model": {"b", "bob", "mail"}} },
		"no subject":              func(p *Provision) { p.PeerRoutes = map[string]PeerRoute{"model": {statementPeer, "", "mail"}} },
		"fence subject": func(p *Provision) {
			p.PeerRoutes = map[string]PeerRoute{"model": {statementPeer, InputFenceTarget, "mail"}}
		},
		"no obligation": func(p *Provision) { p.PeerRoutes = map[string]PeerRoute{"model": {statementPeer, "bob", ""}} },
	} {
		p := base()
		edit(&p)
		if _, err := Create(withAdmissionOrderForTest(t.Context()), filepath.Join(t.TempDir(), "x.sqlite"), p, DefaultLimits()); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	p := base()
	own := context.WithValue(withAdmissionOrderForTest(t.Context()), namespaceTestKey{}, statementPeer)
	if _, err := Create(own, filepath.Join(t.TempDir(), "x.sqlite"), p, DefaultLimits()); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("route to the store itself: %v", err)
	}
	p.WithoutAdmissionLog = true
	if _, err := Create(withAdmissionOrderForTest(t.Context()), filepath.Join(t.TempDir(), "x.sqlite"), p, DefaultLimits()); !errors.Is(err, ErrVersion) {
		t.Errorf("routes in a format that cannot hold them: %v", err)
	}
}

func TestSettlementFormatNumbers(t *testing.T) {
	asset := func(p *Provision) {
		p.AssetScopes = map[string][]string{}
	}
	for _, c := range []struct {
		name         string
		edit         func(*Provision)
		plain        int
		without, old int // the format without the log
	}{
		{"release", func(*Provision) {}, 146, 47, 49},
		{"peer", routed, 150, 51, 53},
		{"both", routedWithRelease, 154, 51, 53},
	} {
		for _, scoped := range []bool{false, true} {
			edits := []func(*Provision){c.edit}
			want, old := c.plain, c.without
			if scoped {
				edits, want, old = append(edits, asset), want+2, c.old
			}
			path, id := releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, edits...)
			if got := storedFormat(t, path); got != want {
				t.Fatalf("%s scoped=%v: format %d, want %d", c.name, scoped, got, want)
			}
			// The first retained losing receipt promotes it to the next number.
			s := openRelease(t, path)
			late := gateWith(t, t.Context(), s, id, "validated")
			if err := s.accountAdapter(t.Context(), late); err != nil {
				t.Fatal(err)
			}
			late.candidate.Payload = map[string]Value{"answer": Text("other")}
			if err := s.accountAdapter(t.Context(), late); err != nil && !errors.Is(err, ErrConflict) {
				t.Fatal(err)
			}
			s.Close()
			if got := storedFormat(t, path); got != want+1 {
				t.Fatalf("%s scoped=%v promoted to %d, want %d", c.name, scoped, got, want+1)
			}
			mustReplay(t, path)
			openRelease(t, path).Close()

			// Without the log, Create keeps the earlier line.
			path, _ = releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, append(edits, func(p *Provision) { p.WithoutAdmissionLog, p.PeerRoutes = true, nil })...)
			if got := storedFormat(t, path); got != old {
				t.Fatalf("%s scoped=%v without the log: format %d, want %d", c.name, scoped, got, old)
			}
		}
	}
}

// A crash before an adoption or a contest commits leaves nothing behind.
func TestAdoptStatementCrashBeforeCommit(t *testing.T) {
	path, id, s, basis, _ := statementFixture(t, "unknown", routed)
	key := peerKey(t, s, id)
	crash := boundary.WithObserver(t.Context(), func(_ context.Context, e boundary.Event) error {
		if e.Boundary == "adoption.staged" || e.Boundary == "contest.staged" {
			return errors.New("crash")
		}
		return nil
	})
	if _, err := s.AdoptStatement(crash, basis, fencedStatement(key)); err == nil {
		t.Fatal("crash not injected")
	}
	s.Close()
	mustReplay(t, path)
	s = openRelease(t, path)
	defer s.Close()
	if bases, err := s.UnknownBases(t.Context()); err != nil || len(bases) != 1 {
		t.Fatalf("bases after crash=%+v err=%v", bases, err)
	}
	if _, err := s.AdoptStatement(t.Context(), basis, admittedStatement(key, basis.GateEpoch)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdoptStatement(crash, basis, fencedStatement(key)); err == nil || errors.Is(err, ErrAdoptionConflict) {
		t.Fatalf("crash before the contest commits: %v", err)
	}
	s.Close()
	if r := mustReplay(t, path); r.Contested != 0 {
		t.Fatalf("contested=%d after a crash", r.Contested)
	}
}

// Two callers with different statements: one is adopted, the other is kept as
// a conflict, in either order.
func TestAdoptStatementRace(t *testing.T) {
	path, id, s, basis, _ := statementFixture(t, "unknown", routed)
	key := peerKey(t, s, id)
	errs := make(chan error, 2)
	for _, st := range []PeerStatement{fencedStatement(key), admittedStatement(key, basis.GateEpoch)} {
		go func() {
			_, err := s.AdoptStatement(t.Context(), basis, st)
			errs <- err
		}()
	}
	a, b := <-errs, <-errs
	if a != nil {
		a, b = b, a
	}
	if a != nil || !errors.Is(b, ErrAdoptionConflict) {
		t.Fatalf("race: %v, %v", a, b)
	}
	s.Close()
	if r := mustReplay(t, path); r.Contested != 1 {
		t.Fatalf("contested=%d", r.Contested)
	}
}

// Every row these formats add is logged: an edit or a deletion of any of them
// is corruption, also where no other check looks.
func TestSettlementTamperRejected(t *testing.T) {
	adopted := func(t *testing.T) string {
		path, id, s, basis, late := statementFixture(t, "validated", routedWithRelease)
		key := peerKey(t, s, id)
		if _, err := s.AdoptStatement(t.Context(), basis, refusedStatement(key)); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdoptStatement(t.Context(), basis, fencedStatement(key)); !errors.Is(err, ErrAdoptionConflict) {
			t.Fatal(err)
		}
		if err := s.accountAdapter(t.Context(), late); err != nil {
			t.Fatal(err)
		}
		runToEnd(t, s)
		s.Close()
		return path
	}
	released := func(t *testing.T) string {
		path, _, s, basis, late := statementFixture(t, "validated", func(*Provision) {})
		if _, err := s.ReleaseUnknown(t.Context(), basis, "operator"); err != nil {
			t.Fatal(err)
		}
		if err := s.accountAdapter(t.Context(), late); err != nil {
			t.Fatal(err)
		}
		runToEnd(t, s)
		s.Close()
		return path
	}
	for _, c := range []struct {
		name  string
		build func(*testing.T) string
		sql   string
	}{
		{"route subject", adopted, `UPDATE peer_routes SET subject='carol'`},
		{"route capability", adopted, `UPDATE peer_routes SET capability='mailer'`},
		{"route added", adopted, `INSERT INTO peer_routes VALUES('mailer',(SELECT namespace FROM peer_routes),'bob','mail')`},
		{"route deleted", adopted, `DELETE FROM peer_routes`},
		{"statement answer", adopted, `UPDATE peer_adoptions SET descriptor=replace(replace(descriptor,'"Answer":"refused"','"Answer":"fenced"'),',"Subject":"bob","Obligation":"mail"','')`},
		{"conflict edited", adopted, `UPDATE peer_adoption_conflicts SET descriptor=replace(replace(descriptor,'"Answer":"fenced"','"Answer":"admitted"'),'}',',"Subject":"bob","Obligation":"mail","Payload":{"answer":{"Kind":"string","Text":"q"}},"Attempt":2}')`},
		{"conflict deleted", adopted, `DELETE FROM peer_adoption_conflicts`},
		{"late mark deleted", adopted, `DELETE FROM peer_late_results`},
		{"late result deleted", adopted, `DELETE FROM adapter_results`},
		{"gate epoch", adopted, `UPDATE dispatch_gates SET epoch=1`},
		{"adoption deleted", adopted, `DELETE FROM peer_adoptions`},
		{"release reason", released, `UPDATE unknown_releases SET descriptor=replace(descriptor,'operator','somebody')`},
		{"release deleted", released, `DELETE FROM unknown_releases`},
		{"release late mark", released, `DELETE FROM late_results`},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := c.build(t)
			mustReplay(t, path)
			db, err := sql.Open("sqlite3", "file:"+path+"?_foreign_keys=off")
			if err != nil {
				t.Fatal(err)
			}
			res, err := db.Exec(c.sql)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				t.Fatal("tamper changed nothing")
			}
			db.Close()
			_, err = Replay(t.Context(), path, DefaultLimits())
			t.Logf("replay: %v", err)
			if !errors.Is(err, ErrCorrupt) {
				t.Fatalf("tampered store replayed: %v", err)
			}
			if s, err := Open(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrCorrupt) {
				if s != nil {
					s.Close()
				}
				t.Fatalf("Open: %v", err)
			}
		})
	}
}

// A store may not carry another line's number or lose its route table.
func TestSettlementFormatGate(t *testing.T) {
	for name, stmt := range map[string]string{
		"peer line as release line": `UPDATE metadata SET schema_version=146, lineage='alan/release/log-v1/segments-v1/admission-order-v1'; PRAGMA user_version=146`,
		"peer line as both":         `UPDATE metadata SET schema_version=154, lineage='alan/peer-settlement+release/log-v1/segments-v1/admission-order-v1'; PRAGMA user_version=154`,
		"no route table":            `DROP TABLE peer_routes`,
	} {
		t.Run(name, func(t *testing.T) {
			path, _ := releaseFixtureIn(t, withAdmissionOrderForTest(t.Context()), false, routed)
			db, err := sql.Open("sqlite3", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			db.Close()
			if _, err = Replay(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrVersion) && !errors.Is(err, ErrCorrupt) {
				t.Fatalf("replay: %v", err)
			}
		})
	}
}

// The release and peer lines consume in admission order too (decision 3).
func TestSettlementLinesUseAdmissionOrder(t *testing.T) {
	p := orderProvision(t, "in")
	p.UnknownRelease = true
	path := filepath.Join(t.TempDir(), "order.sqlite")
	s, err := Create(withAdmissionOrderForTest(t.Context()), path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !s.admissionOrder {
		t.Fatal("a release store consumes in observation-ID order")
	}
}
