package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
)

func rvAsk(dst, q string) Instruction {
	in := ask(dst)
	in.Effect.Payload = map[string]Operand{"input": Lit(Text(q))}
	return in
}

// random program: calls with two possible payloads, timed/plain/zero waits on any
// earlier call, timed messages, sleeps; timeouts may skip later non-ask steps.
func rvProgram(r *rand.Rand) ([]Instruction, map[string]string) {
	code := []Instruction{start()}
	var names []string
	q := map[string]string{}
	n := 5 + r.Intn(10)
	for len(code) < n {
		k := r.Intn(10)
		if len(names) == 0 || k < 3 && len(names) < 6 {
			d := string(rune('a' + len(names)))
			q[d] = []string{"x", "x", "y"}[r.Intn(3)]
			names = append(names, d)
			code = append(code, rvAsk(d, q[d]))
			continue
		}
		pc := len(code)
		switch {
		case k == 9:
			code = append(code, question(pc, int64(r.Intn(3)), int64(50+r.Intn(200))))
		case k == 8:
			code = append(code, sleepFor(pc, int64(r.Intn(150))))
		default:
			ms := int64([]int{0, 60, 120, 200, 300, 400, -1}[r.Intn(7)])
			code = append(code, await(names[r.Intn(len(names))], ms, pc+1))
		}
	}
	last := end()
	if r.Intn(3) == 0 {
		last.Outcome = "failed"
	}
	code = append(code, last)
	// some timeouts skip the next wait
	for pc := range code {
		if code[pc].Op == "receive" && code[pc].Within != nil && code[pc].Match.Kind != timerKind && code[pc+1].Op == "receive" && r.Intn(3) == 0 {
			code[pc].Otherwise = pc + 2
		}
	}
	return code, q
}

type rvCall struct {
	run  RunID
	name string
	seq  int64
}

func TestReviewRandomPrograms(t *testing.T) {
	seeds, base := 150, 0
	if v := os.Getenv("RV_SEEDS"); v != "" {
		seeds, _ = strconv.Atoi(v)
	}
	if v := os.Getenv("RV_BASE"); v != "" {
		base, _ = strconv.Atoi(v)
	}
	stats := map[string]int{}
	for seed := base; seed < base+seeds; seed++ {
		rvSeed(t, int64(seed), stats)
	}
	t.Log(stats)
}

func rvSeed(t *testing.T, seed int64, stats map[string]int) {
	r := rand.New(rand.NewSource(seed))
	code, q := rvProgram(r)
	life := r.Intn(2) == 0
	tick := os.Getenv("RV_TICK") != ""
	f := newCall(t, code, func(p *Provision) {
		if r.Intn(3) == 0 {
			p.AssetScopes = map[string][]string{}
		}
		if !life {
			return
		}
		emit := func(op string, g int64) Instruction {
			return Instruction{Op: "emit", Dst: "pending", Effect: &Effect{Kind: "lifecycle", Target: Lit(Text("r")), Generation: Lit(Int(g)), Obligation: Lit(Text("obligation")), Payload: map[string]Operand{"operation": Lit(Text(op)), "revision": Lit(Int(1))}}}
		}
		ops := []string{"CancelRun", "Retry", "RetireSubject", "AbandonRun"}
		addProgram(t, p, "requester", []Instruction{emit(ops[[]int{0, 3}[r.Intn(2)]], 1), emit("Retry", 1), emit(ops[r.Intn(4)], 2), end()}, map[string]Value{})
		for _, op := range ops {
			p.Permissions = append(p.Permissions, Permission{Kind: "lifecycle", Source: "requester", Target: "r", Operation: op, Revision: 1})
		}
	})
	if os.Getenv("RV_DEBUG") != "" {
		b, _ := json.Marshal(code)
		t.Log(string(b))
	}
	if tick { // time passes between two readings of one transaction
		tr := rand.New(rand.NewSource(seed + 7))
		f.ctx = storeclock.With(withAdmissionOrderForTest(t.Context()), func() int64 {
			f.clock.now += int64(tr.Intn(3) * tr.Intn(40))
			return f.clock.now
		})
		f.restart()
	}
	fail := func(step string, err any) { t.Fatalf("seed %d %s: %v", seed, step, err) }
	sent := map[string]int{}
	info := map[string]rvCall{}
	var open []adapterCompletion
	inputs := 0
	reg := func(d string) map[string]effects.Adapter {
		return map[string]effects.Adapter{"model": releaseAdapter{d}}
	}
	// waitState: the wait the run is in (from its projection), its deadline and whether it has fired
	waiting := func(id RunID) (call string, deadline int64, fired bool) {
		st, err := f.s.Snapshot(f.ctx, id)
		if err != nil || st.Projection.Status != "open" {
			return
		}
		in := code[st.Projection.PC]
		if in.Op != "receive" || in.Match.Kind != "adapter" || in.Within == nil {
			return
		}
		call = st.Projection.Data[in.Match.Operation.Ref].Text
		if err = f.s.conn.QueryRowContext(f.ctx, "SELECT deadline FROM timed_waits WHERE subject=? AND generation=? AND sequence=?", id.Subject, id.Generation, st.Sequence).Scan(&deadline); err != nil {
			fail("deadline", err)
		}
		fired = count(t, f.s, "observations WHERE id='"+strings.ReplaceAll(firingFor(id, st.Sequence).ID, "'", "''")+"'") != 0
		return
	}
	debug := os.Getenv("RV_DEBUG") != ""
	for n := 0; n < 70; n++ {
		if debug {
			st, _ := f.s.Snapshot(f.ctx, RunID{"r", 1})
			t.Logf("%d clock %d gen1 seq %d pc %d %s open %d deadlines %v", n, f.clock.now, st.Sequence, st.Projection.PC, st.Projection.Status, len(open), f.deadlines())
		}
		step := ""
		switch k := r.Intn(16); {
		case k < 3:
			step = "clock"
			f.clock.now += int64(r.Intn(150))
		case k == 3:
			step = "back"
			f.clock.now -= int64(r.Intn(100))
		case k == 4:
			step = "restart"
			f.restart()
			open = nil
		case k == 5:
			step = "crash"
			dst := filepath.Join(t.TempDir(), "crash.sqlite")
			for _, sfx := range []string{"", "-wal"} {
				if b, err := os.ReadFile(f.path + sfx); err == nil {
					if err = os.WriteFile(dst+sfx, b, 0o600); err != nil {
						fail(step, err)
					}
				}
			}
			f.s.Close()
			f.path = dst
			var err error
			if f.s, err = Open(f.ctx, f.path, DefaultLimits()); err != nil {
				fail(step, err)
			}
			open = nil
		case k == 6 || k == 7:
			if len(open) == 0 {
				continue
			}
			step = "answer"
			i := r.Intn(len(open))
			id := open[i].attempt.Intent.ID
			call, deadline, fired := waiting(info[id].run)
			pre := count(t, f.s, "observations WHERE json_extract(CAST(descriptor AS TEXT),'$.Kind')='timer'")
			var err error
			if r.Intn(2) == 0 {
				_, err = f.s.recordAdapterResult(f.ctx, open[i].attempt, open[i].candidate) // as recordAbandonedResult, on the test clock
			} else {
				err = f.s.accountAdapter(f.ctx, open[i])
			}
			if err != nil {
				fail(step, err)
			}
			post := count(t, f.s, "observations WHERE json_extract(CAST(descriptor AS TEXT),'$.Kind')='timer'")
			if call == id && !fired {
				rel := count(t, f.s, "unknown_releases WHERE intent_id='"+id+"'") != 0
				read := false
				if !tick && !rel && !read && (post > pre) != (f.clock.now >= deadline) {
					fail(step, fmt.Sprintf("cutoff: %s %+v clock %d deadline %d fired %v", id, info[id], f.clock.now, deadline, post > pre))
				}
				stats["cutoff-checked"]++
			}
			open = append(open[:i], open[i+1:]...)
		case k == 8:
			step = "release"
			bases, err := f.s.UnknownBases(f.ctx)
			if err != nil {
				fail(step, err)
			}
			for _, b := range bases {
				if _, err = f.s.ReleaseUnknown(f.ctx, b, "t"); err == nil {
					stats["releases"]++
				} else if !errors.Is(err, ErrReleaseRefused) {
					fail(step, err)
				} else if strings.Contains(err.Error(), "timed_out") {
					stats["release-timed-out"]++
				}
			}
		case k == 9:
			step = "input"
			inputs++
			id := fmt.Sprintf("i%d", inputs)
			if _, err := f.s.AdmitInput(f.ctx, Input{TransportID: id, LogicalID: id, Target: "r", Obligation: "work", Payload: map[string]Value{"question": Int(int64(r.Intn(3))), "text": Text(id)}}); err != nil {
				fail(step, err)
			}
		case k < 13:
			step = "send"
			pending, err := f.s.pendingDeliveries(f.ctx)
			if err != nil {
				fail(step, err)
			}
			for _, d := range pending {
				if r.Intn(3) == 0 {
					continue
				}
				if d.kind != "adapter" {
					if err = f.s.deliverOrdinary(f.ctx, d); err != nil {
						fail("deliver "+d.kind, err)
					}
					stats[d.kind]++
					continue
				}
				if r.Intn(4) == 0 { // only authorize: a later step races it
					if _, err = f.s.AuthorizeIntent(f.ctx, d.intent); err != nil {
						fail("authorize", err)
					}
					continue
				}
				i, err := loadIntent(f.ctx, f.s.conn, d.intent)
				if err != nil {
					fail(step, err)
				}
				call, deadline, fired := waiting(i.Run)
				w, err := f.s.prepareAdapterWork(f.ctx, d.intent, reg([]string{"validated", "validated", "refused"}[r.Intn(3)]), time.Second)
				if err != nil {
					fail(step, err)
				}
				if w == nil {
					continue
				}
				if !tick && call == d.intent && (fired || f.clock.now >= deadline) {
					fail(step, "gated at or after its deadline")
				}
				op, err := f.s.admitDispatch(f.ctx, w.event)
				if err != nil {
					fail(step, err)
				}
				if op == nil {
					stats["source-refused"]++
					continue
				}
				f.s.finishDispatch(op, nil)
				sent[d.intent]++
				info[d.intent] = rvCall{run: i.Run, seq: i.Sequence}
				open = append(open, transportAdapter(f.ctx, *w))
			}
		default:
			step = "commit"
			if r.Intn(4) > 0 {
				if _, _, err := f.s.fireDue(f.ctx); err != nil {
					fail(step, err)
				}
			}
			ready, err := f.s.selectReady(f.ctx, nil)
			if err != nil {
				fail(step, err)
			}
			if ready != nil {
				if _, err = f.s.Commit(f.ctx, ready.authority, ready.observation); err != nil {
					fail(step, err)
				}
			}
		}
		if n%3 == int(seed)%3 || n > 66 {
			if err := f.replay(); err != nil {
				fail(fmt.Sprint(n, step, " replay"), err)
			}
			if _, err := InspectExecution(f.ctx, f.path, DefaultLimits()); err != nil {
				fail(fmt.Sprint(n, step, " inspect"), err)
			}
		}
	}
	for id, n := range sent {
		if n != 1 {
			fail("end", id+" sent twice")
		}
	}
	rvOracle(f, q, sent, fail, stats)
	f.s.Close()
}

// rvOracle walks every run's retained states only (no runtime rule): "sent=false"
// must be the truth forever, and a request is refused as a duplicate exactly
// when an identical one was, to the run's knowledge, unknown.
func rvOracle(f *timedFixture, q map[string]string, sent map[string]int, fail func(string, any), stats map[string]int) {
	rows, err := f.s.conn.QueryContext(f.ctx, "SELECT generation,sequence,successor FROM history WHERE subject='r' ORDER BY generation,sequence")
	if err != nil {
		fail("oracle", err)
	}
	type st struct {
		gen  int64
		data map[string]Value
	}
	var states []st
	for rows.Next() {
		var g, s int64
		var raw []byte
		var p Projection
		if err = errors.Join(rows.Scan(&g, &s, &raw), json.Unmarshal(raw, &p)); err != nil {
			fail("oracle", err)
		}
		states = append(states, st{g, p.Data})
	}
	rows.Close()
	unknown, gen, seen := map[string]string{}, int64(0), map[string]bool{}
	prev := map[string]Value{}
	for _, s := range states {
		if s.gen != gen {
			unknown, gen, prev = map[string]string{}, s.gen, map[string]Value{}
			seen = map[string]bool{}
		}
		for name := range q {
			call, ok := s.data[name]
			if !ok {
				continue
			}
			// knowledge before this commit decides
			if !seen[name] {
				seen[name] = true
				want := false
				for other, u := range unknown {
					want = want || u != "" && q[other] == q[name]
				}
				var raw []byte
				if f.s.conn.QueryRowContext(f.ctx, "SELECT descriptor FROM adapter_attempts WHERE intent_id=?", call.Text).Scan(&raw) == nil {
					a, err := loadAdapterAttempt(f.ctx, f.s.conn, call.Text)
					if err != nil {
						fail("oracle", err)
					}
					if a.Allowed && want || a.Reason == duplicateDisposition && !want {
						fail("oracle", fmt.Sprintf("%s: allowed %v reason %q, unknown repeat %v", call.Text, a.Allowed, a.Reason, want))
					}
					if want && a.Reason == duplicateDisposition {
						stats["fenced"]++
					} else if a.Allowed {
						stats["allowed"]++
					}
				}
			}
			sv, had := s.data["sent."+name]
			pv, phad := prev["sent."+name]
			if had && (!phad || !pv.Equal(sv)) {
				if sv.Flag {
					stats["sent-true"]++
					if sent[call.Text] == 0 && count(f.T, f.s, "dispatch_gates WHERE intent_id='"+call.Text+"'") == 0 {
						fail("oracle", call.Text+" said to be sent and was not")
					}
				} else {
					stats["sent-false"]++
					if sent[call.Text] != 0 {
						fail("oracle", call.Text+" said to be unsent and was sent")
					}
				}
			}
			if d, ok := s.data["disposition."+name]; ok {
				if d.Text == releasedDisposition {
					unknown[name] = "released"
				} else if unknown[name] != "released" {
					unknown[name] = ""
				}
			} else if had && sv.Flag {
				unknown[name] = "timed_out"
			}
		}
		prev = s.data
	}
	stats["withdrawn"] += count(f.T, f.s, "withdrawn_calls")
	stats["commits"] += len(states)
}

// b is requested while a's outcome is unknown and sent only after a's result was read.
func TestReviewFenceDecidesAtTheRequest(t *testing.T) {
	f := newCall(t, oneCall(ask("b"), await("a", -1, 0), await("b", -1, 0)))
	f.commit(2)
	sent := gateWith(t, f.ctx, f.s, callID, "validated")
	f.clock.now = 1500
	next := func() {
		r, err := f.s.selectReady(f.ctx, nil)
		if err != nil || r == nil {
			t.Fatal(r, err)
		}
		if _, err = f.s.Commit(f.ctx, r.authority, r.observation); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := f.s.fireDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	next()
	next() // b
	f.account(sent)
	next() // reads a
	f.run(f.answering())
	f.ends("disposition.b", Text(duplicateDisposition))
	f.valid()
}

// Awaiting again after every kind of end of a call.
func TestReviewWaitAgain(t *testing.T) {
	// withdrawn, read, then waited for a third time
	f := newCall(t, oneCall(await("a", -1, 0), await("a", 100, 6)))
	f.commit(2)
	f.clock.now = 1500
	f.run(f.silent())
	f.valid()
	f.clock.now = 1700
	f.run(f.silent())
	f.ends("sent.a", Value{Kind: "bool"})
	f.ends("disposition.a", Text("withdrawn"))
	f.valid()
	// released, then waited for with a deadline, a late result in between
	f = newCall(t, oneCall(await("a", -1, 0), await("a", 100, 6), ask("b"), await("b", -1, 0)))
	f.commit(2)
	gateWith(t, f.ctx, f.s, callID, "validated")
	f.clock.now = 1500
	f.run(f.silent())
	f.restart()
	basis, err := f.s.UnknownBasis(f.ctx, callID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.ReleaseUnknown(f.ctx, basis, "x"); err != nil {
		t.Fatal(err)
	}
	f.run(f.silent())
	a, err := loadAdapterAttempt(f.ctx, f.s.conn, callID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.recordAdapterResult(f.ctx, a, effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: "received", Payload: map[string]Value{"answer": Text("late")}}); err != nil {
		t.Fatal(err)
	}
	f.valid()
	f.clock.now += 200
	f.run(f.answering())
	f.ends("sent.a", Value{Kind: "bool", Flag: true})
	f.ends("disposition.b", Text(duplicateDisposition))
	f.valid()
}

// The host status fix: repeats of a released call, on both release lines, twice,
// with a late result, and after an unrelated different request.
func TestReviewInspectRepeats(t *testing.T) {
	for name, adjust := range map[string]func(*Provision){
		"146": func(*Provision) {}, "47": func(p *Provision) { p.WithoutListSegments = true },
		"no log": func(p *Provision) { p.WithoutAdmissionLog = true }, "peer": func(p *Provision) { p.PeerSettlement = true; p.PeerRoutes = nil },
	} {
		for _, late := range []bool{false, true} {
			t.Run(fmt.Sprint(name, late), func(t *testing.T) {
				code := []Instruction{start(), ask("a"), await("a", -1, 0), rvAsk("z", "other"), await("z", -1, 0), ask("b"), await("b", -1, 0), ask("c"), await("c", -1, 0), end()}
				p := callProvision(t, code)
				prog := Program{}
				if err := json.Unmarshal(p.Programs[0].Bytes, &prog); err != nil {
					t.Fatal(err)
				}
				prog.Semantics, prog.Author.Compiler = AuthorSemanticVersion, AuthorCompilerVersion
				b, id, err := EncodeProgram(prog)
				if err != nil {
					t.Fatal(err)
				}
				p.Programs[0] = Artifact{ID: id, Semantics: AuthorSemanticVersion, Bytes: b}
				p.Runs[0].ProgramID, p.UnknownRelease = id, true
				adjust(&p)
				f := &timedFixture{T: t, clock: &testClock{now: 1000}, path: filepath.Join(t.TempDir(), "x.sqlite")}
				f.ctx = f.clock.context(t.Context())
				if f.s, err = Create(f.ctx, f.path, p, DefaultLimits()); err != nil {
					t.Skip("create: ", err)
				}
				defer func() { f.s.Close() }()
				schema, _ := schemaPairAt(t, f.path)
				f.run(f.silent())
				f.restart()
				basis, err := f.s.UnknownBasis(f.ctx, callID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = f.s.ReleaseUnknown(f.ctx, basis, "x"); err != nil {
					t.Fatal(err)
				}
				if late {
					a, _ := loadAdapterAttempt(f.ctx, f.s.conn, callID)
					r, err := f.s.recordAdapterResult(f.ctx, a, effects.Candidate{ID: a.Intent.ID, Key: a.Prepared.Request.Key, Disposition: "received", Payload: map[string]Value{"answer": Text("late")}})
					if err != nil {
						t.Fatal(err)
					}
					if err = f.s.settleAdapter(f.ctx, a, r); err != nil {
						t.Fatal(err)
					}
				}
				f.run(f.answering())
				f.ends("disposition.b", Text(duplicateDisposition))
				f.ends("disposition.c", Text(duplicateDisposition))
				f.ends("disposition.z", Text("validated"))
				f.valid()
				t.Log("format", schema)
			})
		}
	}
}

func TestReviewCost(t *testing.T) {
	for _, n := range []int{50, 100, 200} {
		code := []Instruction{start()}
		for i := range n {
			d := fmt.Sprint("v", i)
			code = append(code, rvAsk(d, fmt.Sprint("q", i)), await(d, 1000, len(code)+2))
		}
		f := newCall(t, append(code, end()))
		began := time.Now()
		for current(t, f.s, "r").Projection.Status == "open" {
			f.run(RunOptions{MaxSteps: 5000, MaxDispatch: 5000, Adapters: f.silent().Adapters})
			f.clock.now += 1000
		}
		ran := time.Since(began)
		began = time.Now()
		f.valid()
		t.Log(n, "timed-out calls: run", ran, "replay+inspect", time.Since(began), "gates", count(t, f.s, "dispatch_gates"))
	}
}

func TestReviewWriteStore(t *testing.T) {
	if os.Getenv("RV_STORE") == "" {
		t.Skip()
	}
	f := newCall(t, oneCall(await("a", -1, 0)))
	f.run(f.silent())
	f.s.Close()
	b, err := os.ReadFile(f.path)
	if err != nil || os.WriteFile(os.Getenv("RV_STORE"), b, 0o600) != nil {
		t.Fatal(err)
	}
}

// The deadline passes between the two clock readings of the transaction that
// refuses a call: cutOffDispatch reads 1499, the refusal's admission reads 1500.
func TestReviewRefusalAcrossTheDeadline(t *testing.T) {
	for name, c := range map[string]struct {
		code   []Instruction
		at     int64
		commit int
		adjust func(*Provision)
	}{
		"no grant": {oneCall(), 1500, 2, func(p *Provision) { p.Permissions = p.Permissions[1:] }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newCall(t, c.code, c.adjust)
			f.commit(c.commit)
			reads := 0
			ctx := storeclock.With(withAdmissionOrderForTest(t.Context()), func() int64 {
				reads++
				return c.at - 2 + int64(reads)
			})
			if _, err := f.s.prepareAdapterWork(ctx, callID, map[string]effects.Adapter{"model": releaseAdapter{"validated"}}, time.Second); err != nil {
				t.Fatal(err)
			}
			_, inspect := InspectExecution(f.ctx, f.path, DefaultLimits())
			t.Log("clock readings:", reads, "firings:", f.firings())
			t.Log("replay: ", f.replay())
			t.Log("inspect:", inspect)
			f.s.Close()
			_, err := Open(f.ctx, f.path, DefaultLimits())
			t.Log("open:   ", err)
			if err != nil {
				t.Error("a store written only by the runtime can no longer be opened")
			}
		})
	}
	// the same through the fence
	f := newCall(t, oneCall(ask("b"), await("b", 500, 6)))
	f.commit(2)
	gateWith(t, f.ctx, f.s, callID, "validated")
	f.clock.now = 1500
	if _, _, err := f.s.fireDue(f.ctx); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		r, err := f.s.selectReady(f.ctx, nil)
		if err != nil || r == nil {
			t.Fatal(r, err)
		}
		if _, err = f.s.Commit(f.ctx, r.authority, r.observation); err != nil {
			t.Fatal(err)
		}
	}
	id := current(t, f.s, "r").Projection.Data["b"].Text
	reads := int64(0)
	ctx := storeclock.With(withAdmissionOrderForTest(t.Context()), func() int64 { reads++; return 1998 + reads })
	if _, err := f.s.prepareAdapterWork(ctx, id, map[string]effects.Adapter{"model": releaseAdapter{"validated"}}, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.replay(); err != nil {
		t.Error("identical repeat:", err)
	}
}
