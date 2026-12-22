package executor

// Phase 4G decision B (docs/foundational/phase4g/00-contract.md): a read-only
// query for open runs that cannot progress without operator or host input.
// It is a least fixpoint of what may still happen. Every rule
// over-approximates, so a reported run has no path on which it steps (B2).
// It is complete for straight-line programs; with branches it takes both arms
// and can miss a run that is dead only because of data (B3). It changes
// nothing (B4).

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// BlockedRun is one open run that cannot take another step unless an operator
// or the host acts (for example CancelRun, RetireSubject or new input).
type BlockedRun struct {
	Run RunID
	PC  int
	// Wait is the receive kind ("message" or "terminal"), Source and
	// Obligation the sender and contract it waits for.
	Wait, Source, Obligation string
	// Chain follows Source: each entry is the run the previous one waits on,
	// until a closed subject or a repeat (a cycle).
	Chain []ChainLink
}

// ChainLink is one step of a blocking chain.
type ChainLink struct {
	Run    RunID
	Status string // the run's projection status
	// Blocked is true when the run is itself reported.
	Blocked bool
}

// BlockedReport lists the blocked runs at one consistent snapshot.
type BlockedReport struct {
	Blocked []BlockedRun
}

// unbounded marks an unbounded count in the fixpoint.
const unbounded = int64(-1)

// widenAfter is the iterate after which growing counts become unbounded, and
// trackLimit the largest finite count the walk tracks per wait. Both only
// make the fixpoint larger, so soundness is unaffected.
const (
	widenAfter = 32
	trackLimit = 64
)

func addBound(a, b int64) int64 {
	if a == unbounded || b == unbounded {
		return unbounded
	}
	return a + b
}
func mulBound(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a == unbounded || b == unbounded {
		return unbounded
	}
	return a * b
}
func moreThan(have, used int64) bool { return have == unbounded || have > used }

type sendKey struct{ src, dst, obligation string }
type waitKey struct{ src, obligation string }

type quiescentSubject struct {
	id      string
	current RunState
	open    bool
	program Program
	root    Program
	// queued counts unconsumed messages for the current run and messages
	// committed to it but not yet admitted.
	queued map[waitKey]int64
	// terminalQueued is set when a terminal notice waits for the current run.
	terminalQueued map[string]bool
}

// BlockedRuns reads one consistent snapshot and returns the open runs that
// cannot progress without operator or host input. Composition stores, with
// or without a reconciliation profile, are not supported (ErrVersion): their
// member bindings are outside the walk.
func BlockedRuns(ctx context.Context, path string, limits Limits) (BlockedReport, error) {
	var report BlockedReport
	real, err := canonicalPath(path, false)
	if err != nil {
		return report, err
	}
	store, err := connect(ctx, real, true)
	if err != nil {
		return report, err
	}
	defer func() { err = joinClose(err, store.Close()) }()
	tx, err := store.conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	if _, _, err = verifyConnection(ctx, tx, true); err != nil {
		return report, err
	}
	n, err := schemaNumber(ctx, tx)
	if err != nil {
		return report, err
	}
	if isCompositionSchema(n) {
		return report, ErrVersion
	}
	q, err := loadQuiescence(ctx, tx, storeLimits(ctx, tx, limits))
	if err != nil {
		return report, err
	}
	report.Blocked = q.solve()
	return report, tx.Commit()
}

type quiescence struct {
	subjects    map[string]*quiescentSubject
	order       []string
	permitted   map[sendKey]bool
	pendingRetr map[string]int64
}

func loadQuiescence(ctx context.Context, q queryer, limits Limits) (*quiescence, error) {
	x := &quiescence{subjects: map[string]*quiescentSubject{}, permitted: map[sendKey]bool{}, pendingRetr: map[string]int64{}}
	rows, err := q.QueryContext(ctx, "SELECT id,generation,retired FROM subjects ORDER BY id")
	if err != nil {
		return nil, err
	}
	type subjectRow struct {
		id         string
		generation int64
		retired    bool
	}
	var subjects []subjectRow
	for rows.Next() {
		var r subjectRow
		if err = rows.Scan(&r.id, &r.generation, &r.retired); err != nil {
			rows.Close()
			return nil, err
		}
		subjects = append(subjects, r)
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	for _, r := range subjects {
		run, err := loadRun(ctx, q, RunID{r.id, r.generation})
		if err != nil {
			return nil, err
		}
		p, err := loadProgram(ctx, q, run.ProgramID, limits)
		if err != nil {
			return nil, err
		}
		// A retry starts from the root program of generation 1.
		var rootID string
		if err = q.QueryRowContext(ctx, "SELECT program_id FROM runs WHERE subject=? AND generation=(SELECT min(generation) FROM runs WHERE subject=?)", r.id, r.id).Scan(&rootID); err != nil {
			return nil, err
		}
		root, err := loadProgram(ctx, q, rootID, limits)
		if err != nil {
			return nil, err
		}
		s := &quiescentSubject{id: r.id, current: run, open: run.Projection.Status == "open" && !r.retired, program: p, root: root, queued: map[waitKey]int64{}, terminalQueued: map[string]bool{}}
		x.subjects[r.id] = s
		x.order = append(x.order, r.id)
	}
	perms, err := q.QueryContext(ctx, "SELECT source,target,obligation FROM permissions WHERE kind='message'")
	if err != nil {
		return nil, err
	}
	for perms.Next() {
		var k sendKey
		if err = perms.Scan(&k.src, &k.dst, &k.obligation); err != nil {
			perms.Close()
			return nil, err
		}
		x.permitted[k] = true
	}
	if err = perms.Close(); err != nil {
		return nil, err
	}
	observations, err := readObservations(ctx, q, limits)
	if err != nil {
		return nil, err
	}
	for _, o := range observations {
		s := x.subjects[o.Run.Subject]
		if o.consumed.Valid || s == nil || o.Run != s.current.ID {
			continue
		}
		switch o.Kind {
		case "message":
			s.queued[waitKey{o.Source, o.Obligation}]++
		case "terminal":
			s.terminalQueued[o.Source] = true
		}
	}
	// Committed messages not yet admitted may still arrive (delivery is the
	// runtime's, not an operator's). Undecided retries may still revive.
	delivered := map[string]bool{}
	admissions, err := q.QueryContext(ctx, "SELECT descriptor FROM admissions WHERE domain='message'")
	if err != nil {
		return nil, err
	}
	for admissions.Next() {
		var raw []byte
		if err = admissions.Scan(&raw); err != nil {
			admissions.Close()
			return nil, err
		}
		var d AdmissionDescriptor
		if err = json.Unmarshal(raw, &d); err != nil {
			admissions.Close()
			return nil, corrupt("admission descriptor: %v", err)
		}
		delivered[d.IntentID] = true
	}
	if err = admissions.Close(); err != nil {
		return nil, err
	}
	decided := map[string]bool{}
	ids, err := q.QueryContext(ctx, "SELECT id FROM lifecycle_results")
	if err != nil {
		return nil, err
	}
	for ids.Next() {
		var id string
		if err = ids.Scan(&id); err != nil {
			ids.Close()
			return nil, err
		}
		decided[id] = true
	}
	if err = ids.Close(); err != nil {
		return nil, err
	}
	intents, err := readIntents(ctx, q)
	if err != nil {
		return nil, err
	}
	for id, i := range intents {
		switch i.Kind {
		case "message":
			if s := x.subjects[i.Target]; s != nil && !delivered[id] && x.permitted[sendKey{i.Run.Subject, i.Target, i.Obligation}] {
				s.queued[waitKey{i.Run.Subject, i.Obligation}]++
			}
		case "lifecycle":
			if op := i.Payload["operation"]; op.Kind == "string" && op.Text == "Retry" && !decided[id] {
				x.pendingRetr[i.Target]++
			}
		}
	}
	// Terminal notices of a closed current run may still be undelivered:
	// count every closed run's notice as possibly pending to its waiters.
	return x, nil
}

// bounds is one fixpoint iterate.
type bounds struct {
	sends   map[sendKey]int64 // messages src may still admit to dst
	retries map[string]int64  // retries of a subject that may still happen
	live    map[string]bool   // current open run may still step
}

func (b bounds) senders(dst, obligation, src string) int64 {
	if src != "" {
		return b.sends[sendKey{src, dst, obligation}]
	}
	total := int64(0)
	for k, v := range b.sends {
		if k.dst == dst && k.obligation == obligation {
			total = addBound(total, v)
		}
	}
	return total
}

// terminalMayCome over-approximates whether subject src may still deliver a
// terminal notice: it is closed (its notice may be pending), may still step,
// or may be revived.
func (x *quiescence) terminalMayCome(b bounds, src string) bool {
	s := x.subjects[src]
	if s == nil {
		return false
	}
	return !s.open || b.live[src] || b.retries[src] != 0
}

func (x *quiescence) solve() []BlockedRun {
	b := bounds{sends: map[sendKey]int64{}, retries: map[string]int64{}, live: map[string]bool{}}
	for iteration := 0; ; iteration++ {
		next := bounds{sends: map[sendKey]int64{}, retries: map[string]int64{}, live: map[string]bool{}}
		for t, n := range x.pendingRetr {
			next.retries[t] = n
		}
		for _, id := range x.order {
			s := x.subjects[id]
			if s.open {
				sends, retries := x.walk(b, s, s.program, s.current.Projection.PC, s.queued)
				x.accumulate(next, id, sends, retries, 1)
				next.live[id] = x.canStep(b, s)
			}
		}
		// Revived generations: walked from their start with an empty inbox,
		// once for each retry that may still happen.
		for _, id := range x.order {
			s := x.subjects[id]
			if r := b.retries[id]; r != 0 {
				sends, retries := x.walk(b, s, s.root, 0, map[waitKey]int64{})
				x.accumulate(next, id, sends, retries, r)
			}
		}
		if iteration >= widenAfter {
			// Widening: a count still growing may grow forever (two runs
			// feeding each other in loops). Unbounded over-approximates it.
			for k, v := range next.sends {
				if v != unbounded && v > b.sends[k] && b.sends[k] != unbounded {
					next.sends[k] = unbounded
				}
			}
			for k, v := range next.retries {
				if v != unbounded && v > b.retries[k] && b.retries[k] != unbounded {
					next.retries[k] = unbounded
				}
			}
		}
		if sameBounds(b, next) {
			break
		}
		b = next
		if iteration > 4*widenAfter {
			// No convergence: report nothing rather than guess.
			return nil
		}
	}
	var out []BlockedRun
	for _, id := range x.order {
		s := x.subjects[id]
		if !s.open || b.live[id] {
			continue
		}
		in := s.program.Code[s.current.Projection.PC]
		blocked := BlockedRun{Run: s.current.ID, PC: s.current.Projection.PC, Wait: in.Match.Kind}
		if in.Match.Source.Literal != nil {
			blocked.Source = in.Match.Source.Literal.Text
		}
		if in.Match.Obligation.Literal != nil {
			blocked.Obligation = in.Match.Obligation.Literal.Text
		}
		seen := map[string]bool{id: true}
		for src := blocked.Source; src != "" && !seen[src]; {
			seen[src] = true
			t := x.subjects[src]
			if t == nil {
				break
			}
			link := ChainLink{Run: t.current.ID, Status: t.current.Projection.Status, Blocked: t.open && !b.live[src]}
			blocked.Chain = append(blocked.Chain, link)
			if !link.Blocked {
				break
			}
			next := t.program.Code[t.current.Projection.PC].Match
			src = ""
			if next != nil && next.Source.Literal != nil {
				src = next.Source.Literal.Text
			}
		}
		out = append(out, blocked)
	}
	return out
}

func (x *quiescence) accumulate(b bounds, src string, sends map[sendKey]int64, retries map[string]int64, times int64) {
	for k, v := range sends {
		if k.src == "" {
			k.src = src
		}
		b.sends[k] = addBound(b.sends[k], mulBound(v, times))
	}
	for t, v := range retries {
		b.retries[t] = addBound(b.retries[t], mulBound(v, times))
	}
}

func sameBounds(a, b bounds) bool {
	if len(a.sends) != len(b.sends) || len(a.retries) != len(b.retries) || len(a.live) != len(b.live) {
		return false
	}
	for k, v := range a.sends {
		if b.sends[k] != v {
			return false
		}
	}
	for k, v := range a.retries {
		if b.retries[k] != v {
			return false
		}
	}
	for k, v := range a.live {
		if b.live[k] != v {
			return false
		}
	}
	return true
}

// canStep over-approximates whether the current open run may take a step.
func (x *quiescence) canStep(b bounds, s *quiescentSubject) bool {
	pc := s.current.Projection.PC
	if pc < 0 || pc >= len(s.program.Code) {
		return true
	}
	in := s.program.Code[pc]
	if in.Op != "receive" || in.Match == nil {
		return true
	}
	if in.Within != nil {
		return true // its deadline ends it, whatever the peers do
	}
	src, ob, exact := matchKey(in.Match)
	switch in.Match.Kind {
	case "message":
		if !exact {
			return true
		}
		return s.queued[waitKey{src, ob}] > 0 || b.senders(s.id, ob, src) != 0
	case "terminal":
		if src == "" {
			return true
		}
		return s.terminalQueued[src] || x.terminalMayCome(b, src)
	}
	// Effects, local input and lifecycle results may still arrive.
	return true
}

// matchKey returns the literal source and obligation of a receive. A dynamic
// operand is not exact, and the walk then treats the receive as passable.
func matchKey(m *Match) (src, obligation string, exact bool) {
	if m.Source.Literal == nil || m.Obligation.Literal == nil || m.Source.Offset != nil {
		return "", "", false
	}
	return m.Source.Literal.Text, m.Obligation.Literal.Text, true
}

type walkState struct {
	pc       int
	consumed string // canonical encoding of the consumed counts
}

// walk bounds the messages and retries a run may still emit from pc. A later
// emit counts only if every instruction before it can pass. Both arms of a
// branch are taken. Counts are the number of distinct reachable emit states,
// or unbounded when one lies on a cycle.
func (x *quiescence) walk(b bounds, s *quiescentSubject, p Program, start int, queued map[waitKey]int64) (map[sendKey]int64, map[string]int64) {
	type node struct {
		pc       int
		consumed map[waitKey]int64
	}
	encode := func(c map[waitKey]int64) string {
		keys := make([]string, 0, len(c))
		for k, v := range c {
			keys = append(keys, fmt.Sprintf("%q/%q=%d", k.src, k.obligation, v))
		}
		slices.Sort(keys)
		return strings.Join(keys, ",")
	}
	available := func(k waitKey) int64 {
		have := addBound(queued[k], b.senders(s.id, k.obligation, k.src))
		if have > trackLimit {
			return unbounded
		}
		return have
	}
	ids := map[walkState]int{}
	var nodes []node
	var edges [][]int
	var visit func(pc int, consumed map[waitKey]int64) int
	visit = func(pc int, consumed map[waitKey]int64) int {
		key := walkState{pc, encode(consumed)}
		if id, ok := ids[key]; ok {
			return id
		}
		id := len(nodes)
		ids[key] = id
		nodes = append(nodes, node{pc, consumed})
		edges = append(edges, nil)
		if pc < 0 || pc >= len(p.Code) {
			return id
		}
		in := p.Code[pc]
		var succ []int
		follow := func(next int, c map[waitKey]int64) {
			if next >= 0 && next < len(p.Code) {
				succ = append(succ, visit(next, c))
			}
		}
		switch in.Op {
		case "end":
		case "jump":
			follow(in.Target, consumed)
		case "branch":
			follow(in.Target, consumed)
			follow(in.Otherwise, consumed)
		case "foreach":
			follow(pc+1, consumed)
			follow(in.Otherwise, consumed)
		case "loop":
			follow(in.Target, consumed)
		case "receive":
			pass := true
			c := consumed
			if in.Match != nil {
				src, ob, exact := matchKey(in.Match)
				switch {
				case in.Match.Kind == "message" && exact:
					k := waitKey{src, ob}
					have := available(k)
					pass = moreThan(have, consumed[k])
					if pass && have != unbounded {
						c = make(map[waitKey]int64, len(consumed)+1)
						for kk, v := range consumed {
							c[kk] = v
						}
						c[k]++
					}
				case in.Match.Kind == "terminal" && exact:
					pass = s.terminalQueued[src] || x.terminalMayCome(b, src)
				}
			}
			if pass && (in.Match == nil || in.Match.Kind != timerKind) {
				follow(pc+1, c)
			}
			if in.Within != nil {
				follow(in.Otherwise, consumed)
			}
		default:
			follow(pc+1, consumed)
		}
		edges[id] = succ
		return id
	}
	visit(start, map[waitKey]int64{})
	cyclic := cyclicNodes(edges)
	sends := map[sendKey]int64{}
	retries := map[string]int64{}
	for id, n := range nodes {
		if n.pc < 0 || n.pc >= len(p.Code) {
			continue
		}
		in := p.Code[n.pc]
		if in.Op != "emit" || in.Effect == nil {
			continue
		}
		count := int64(1)
		if cyclic[id] {
			count = unbounded
		}
		e := in.Effect
		switch e.Kind {
		case "message":
			if e.Obligation.Literal == nil || e.Target.Literal == nil {
				// A dynamic target or contract may reach any receive.
				for k := range x.permitted {
					if k.src == s.id {
						sends[sendKey{"", k.dst, k.obligation}] = addBound(sends[sendKey{"", k.dst, k.obligation}], count)
					}
				}
				continue
			}
			k := sendKey{s.id, e.Target.Literal.Text, e.Obligation.Literal.Text}
			if x.permitted[k] {
				k.src = ""
				sends[k] = addBound(sends[k], count)
			}
		case "lifecycle":
			op, ok := e.Payload["operation"]
			if !ok || op.Literal == nil || op.Literal.Text == "Retry" {
				if e.Target.Literal == nil {
					for _, t := range x.order {
						retries[t] = addBound(retries[t], count)
					}
				} else {
					retries[e.Target.Literal.Text] = addBound(retries[e.Target.Literal.Text], count)
				}
			}
		}
	}
	return sends, retries
}

// cyclicNodes marks the nodes that lie on a cycle (Tarjan's algorithm).
func cyclicNodes(edges [][]int) []bool {
	n := len(edges)
	index, low := make([]int, n), make([]int, n)
	for i := range index {
		index[i] = -1
	}
	onStack := make([]bool, n)
	var stack []int
	out := make([]bool, n)
	next := 0
	var strong func(v int)
	strong = func(v int) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range edges[v] {
			if index[w] < 0 {
				strong(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var component []int
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				component = append(component, w)
				if w == v {
					break
				}
			}
			self := slices.Contains(edges[v], v)
			if len(component) > 1 || self {
				for _, w := range component {
					out[w] = true
				}
			}
		}
	}
	for v := range edges {
		if index[v] < 0 {
			strong(v)
		}
	}
	return out
}
