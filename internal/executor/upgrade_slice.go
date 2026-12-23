package executor

// The outcome slice of a program: the instructions that can decide what
// another agent, or whoever reads a run's outcome, is shown from one point on.
// UpgradeRun compares the slices of two versions (alan-research
// phase5a/04-production-design §5, proofs in 06-proofs.md).
//
// The analysis needs control that only goes forward, except for the loops the
// compiler builds, and a program that always reaches `end`
// (upgradableProgram). Names below follow the proofs: S is the slice, and an
// instruction's observer is the first instruction of S met from it.

import (
	"cmp"
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strconv"
)

// cursorVar names a loop's cursor among the variables. No program variable
// can have the name: it starts with a zero byte and a decimal program counter
// follows.
func cursorVar(foreach int) string { return "\x00cursor/" + strconv.Itoa(foreach) }

// exit is one way of leaving an instruction, with the variables written on it.
type exit struct {
	to     int
	writes []string
}

// exitsOf lists the ways of leaving the instruction at pc, in a fixed order.
// Only `next` writes differently on its two exits: it binds a row on the
// first, and binds nothing when the loop is exhausted.
func exitsOf(p Program, pc int) []exit {
	in := p.Code[pc]
	switch in.Op {
	case "end":
		return nil
	case "branch":
		return []exit{{to: in.Target}, {to: in.Otherwise}}
	case "jump":
		return []exit{{to: in.Target}}
	case "loop":
		return []exit{{to: in.Target + 1}}
	case "next":
		row := append(slices.Collect(maps.Values(in.Bind)), cursorVar(in.Target))
		return []exit{{to: pc + 1, writes: row}, {to: p.Code[in.Target].Otherwise}}
	case "foreach":
		return []exit{{to: pc + 1, writes: []string{cursorVar(pc)}}}
	case "receive":
		return []exit{{to: pc + 1, writes: slices.Collect(maps.Values(in.Bind))}}
	case "emit":
		writes := slices.Collect(maps.Keys(in.Updates))
		if in.Dst != "" {
			writes = append(writes, in.Dst)
		}
		return []exit{{to: pc + 1, writes: writes}}
	default: // set, add, append
		return []exit{{to: pc + 1, writes: []string{in.Dst}}}
	}
}

// operandsOf lists the operands the instruction at pc evaluates.
func operandsOf(p Program, pc int) []Operand {
	in := p.Code[pc]
	var out []Operand
	switch in.Op {
	case "set", "foreach":
		out = append(out, in.A)
	case "add", "branch":
		out = append(out, in.A, in.B)
	case "append":
		out = append(out, Ref(in.Dst))
		out = slices.AppendSeq(out, maps.Values(in.Updates))
	case "receive":
		out = append(out, in.Match.Source, in.Match.Obligation, in.Match.Operation)
		if !anyGenerationMatch(p, *in.Match) {
			out = append(out, in.Match.Generation)
		}
	case "emit":
		out = append(out, in.Effect.Target, in.Effect.Generation, in.Effect.Obligation)
		out = slices.AppendSeq(out, maps.Values(in.Effect.Payload))
		out = slices.AppendSeq(out, maps.Values(in.Updates))
	}
	return out
}

// readsOf lists the variables the instruction at pc reads.
func readsOf(p Program, pc int) []string {
	var out []string
	for _, o := range operandsOf(p, pc) {
		if o.Ref != "" {
			out = append(out, o.Ref)
		}
	}
	if in := p.Code[pc]; in.Op == "next" {
		out = append(out, cursorVar(in.Target))
	}
	return out
}

// upgradableProgram returns why a program is outside what the upgrade check
// covers, or "".
func upgradableProgram(p Program) string {
	if p.Semantics == TimedSemanticVersion {
		return "it waits on time"
	}
	if len(p.Author.Supervises) != 0 {
		return "it supervises other agents"
	}
	if programHasInvocations(p) || programUsesAdmission(p) {
		return "it starts agents from templates"
	}
	for pc, in := range p.Code {
		switch in.Op {
		case "emit":
			if in.Effect.Authority != nil || in.Effect.Kind != "message" && in.Effect.Kind != "adapter" {
				return "instruction " + strconv.Itoa(pc) + " emits a " + in.Effect.Kind + " request"
			}
			if literalText(in.Effect.Target) == nil || literalText(in.Effect.Obligation) == nil {
				return "instruction " + strconv.Itoa(pc) + " computes where it sends"
			}
		case "receive":
			if in.Match.Kind != "message" && in.Match.Kind != "input" && in.Match.Kind != "adapter" {
				return "instruction " + strconv.Itoa(pc) + " receives a " + in.Match.Kind
			}
			if literalText(in.Match.Source) == nil || literalText(in.Match.Obligation) == nil {
				return "instruction " + strconv.Itoa(pc) + " computes whom it hears from"
			}
		case "branch", "jump":
			if in.Target <= pc || in.Op == "branch" && in.Otherwise <= pc {
				return "instruction " + strconv.Itoa(pc) + " goes backward"
			}
		}
	}
	if p.Code[len(p.Code)-1].Op != "end" {
		return "it can run past its last instruction"
	}
	return ""
}

func literalText(o Operand) *string {
	if o.Ref != "" || o.Literal == nil || o.Offset != nil || o.Literal.Kind != "string" {
		return nil
	}
	return &o.Literal.Text
}

// residual is what a program can still execute from an entry point.
type residual struct {
	p         Program
	entry     int
	order     []int // reachable instructions, ascending
	reachable map[int]bool
	exits     map[int][]exit
	before    map[int][]int // predecessors
}

func residualOf(p Program, entry int) *residual {
	r := &residual{p: p, entry: entry, reachable: map[int]bool{entry: true}, exits: map[int][]exit{}, before: map[int][]int{}}
	for work := []int{entry}; len(work) > 0; {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		r.order = append(r.order, pc)
		r.exits[pc] = exitsOf(p, pc)
		for _, e := range r.exits[pc] {
			r.before[e.to] = append(r.before[e.to], pc)
			if !r.reachable[e.to] {
				r.reachable[e.to] = true
				work = append(work, e.to)
			}
		}
	}
	slices.Sort(r.order)
	return r
}

type demand struct {
	pc   int
	name string
}

// demands follows reads backward to the writes that reach them. It extends
// seen, the variables wanted on entry to each instruction, with what reads
// lists for the instructions in from, and calls wrote for every instruction
// that supplies one.
func (r *residual) demands(seen map[demand]bool, from []int, reads func(Program, int) []string, wrote func(pc int)) {
	var work []demand
	want := func(d demand) {
		if !seen[d] {
			seen[d] = true
			work = append(work, d)
		}
	}
	for _, pc := range from {
		for _, name := range reads(r.p, pc) {
			want(demand{pc, name})
		}
	}
	for len(work) > 0 {
		d := work[len(work)-1]
		work = work[:len(work)-1]
		for _, pc := range slices.Compact(slices.Clone(r.before[d.pc])) {
			for _, e := range r.exits[pc] {
				if e.to != d.pc {
					continue
				}
				if slices.Contains(e.writes, d.name) {
					wrote(pc)
				} else {
					want(demand{pc, d.name})
				}
			}
		}
	}
}

// live lists the variables the residual may still read before writing them,
// the declared outputs of a successful end included.
func (r *residual) live() map[string]bool {
	reads := func(p Program, pc int) []string {
		if in := p.Code[pc]; in.Op == "end" && in.Outcome == "succeeded" {
			return slices.Collect(maps.Keys(p.Author.Outputs.Record))
		}
		return readsOf(p, pc)
	}
	seen := map[demand]bool{}
	r.demands(seen, r.order, reads, func(int) {})
	return r.wantedAtEntry(seen)
}

func (r *residual) wantedAtEntry(seen map[demand]bool) map[string]bool {
	out := map[string]bool{}
	for d := range seen {
		if d.pc == r.entry {
			out[d.name] = true
		}
	}
	return out
}

// controllers maps each instruction to the branches it is control dependent
// on: those that decide whether it runs. (Postdominators by Cooper, Harvey and
// Kennedy; control dependence by Ferrante, Ottenstein and Warren.)
func (r *residual) controllers() map[int][]int {
	const stop = -1 // a virtual instruction every end leads to
	// Postorder of the reversed graph from stop.
	number := map[int]int{}
	var post []int
	ends := []int{}
	for _, pc := range r.order {
		if len(r.exits[pc]) == 0 {
			ends = append(ends, pc)
		}
	}
	type frame struct {
		pc   int
		next []int
	}
	visited := map[int]bool{stop: true}
	for stack := []frame{{stop, ends}}; len(stack) > 0; {
		top := &stack[len(stack)-1]
		if len(top.next) == 0 {
			number[top.pc] = len(post)
			post = append(post, top.pc)
			stack = stack[:len(stack)-1]
			continue
		}
		pc := top.next[0]
		top.next = top.next[1:]
		if !visited[pc] {
			visited[pc] = true
			stack = append(stack, frame{pc, r.before[pc]})
		}
	}
	after := map[int]int{stop: stop} // immediate postdominators
	meet := func(a, b int) int {
		for a != b {
			for number[a] < number[b] {
				a = after[a]
			}
			for number[b] < number[a] {
				b = after[b]
			}
		}
		return a
	}
	successors := func(pc int) []int {
		if len(r.exits[pc]) == 0 {
			return []int{stop}
		}
		out := make([]int, 0, 2)
		for _, e := range r.exits[pc] {
			out = append(out, e.to)
		}
		return out
	}
	for changed := true; changed; {
		changed = false
		for i := len(post) - 2; i >= 0; i-- { // reverse postorder without stop
			pc := post[i]
			found, next := false, 0
			for _, to := range successors(pc) {
				if _, ok := after[to]; !ok {
					continue
				}
				if !found {
					found, next = true, to
				} else {
					next = meet(next, to)
				}
			}
			if old, ok := after[pc]; found && (!ok || old != next) {
				after[pc], changed = next, true
			}
		}
	}
	out := map[int][]int{}
	for _, pc := range r.order {
		if len(r.exits[pc]) < 2 {
			continue
		}
		for _, to := range successors(pc) {
			for at := to; at != after[pc]; at = after[at] {
				if !slices.Contains(out[at], pc) {
					out[at] = append(out[at], pc)
				}
			}
		}
	}
	return out
}

// slice computes S and the variables it may read before writing them.
func (r *residual) slice() (map[int]bool, map[string]bool) {
	in := map[int]bool{}
	var added []int
	add := func(pc int) {
		if !in[pc] {
			in[pc] = true
			added = append(added, pc)
		}
	}
	// S1: what a peer or the terminal notice shows, and what waits for a peer.
	awaits := map[string][]int{}
	for _, pc := range r.order {
		switch op := r.p.Code[pc]; {
		case op.Op == "end", op.Op == "emit" && op.Effect.Kind == "message", op.Op == "receive" && op.Match.Kind != "adapter":
			add(pc)
		case op.Op == "receive":
			effect := *literalText(op.Match.Obligation)
			awaits[effect] = append(awaits[effect], pc)
		}
	}
	controllers := r.controllers()
	wanted := map[demand]bool{}
	for len(added) > 0 {
		fresh := added
		added = nil
		for _, pc := range fresh {
			for _, by := range controllers[pc] { // S2
				add(by)
			}
			if op := r.p.Code[pc]; op.Op == "receive" && op.Match.Kind == "adapter" { // S4
				for _, other := range awaits[*literalText(op.Match.Obligation)] {
					add(other)
				}
			}
		}
		r.demands(wanted, fresh, readsOf, add) // S3
	}
	return in, r.wantedAtEntry(wanted)
}

// observer returns the first instruction of S met from pc. Every path from an
// instruction outside S meets the same one (06-proofs.md, Lemma 1), so any
// path will do. The path taken leaves each loop at once, which ends.
func (r *residual) observer(in map[int]bool, pc int) int {
	for !in[pc] {
		exits := r.exits[pc]
		pc = exits[len(exits)-1].to
	}
	return pc
}

// slicePair compares the slices of two residuals. names is the renaming of
// variables found on the way (β in the proofs).
type slicePair struct {
	from, to     *residual
	names, taken map[string]string
}

func (x *slicePair) name(a, b string) bool {
	if known, ok := x.names[a]; ok {
		return known == b
	}
	if _, used := x.taken[b]; used {
		return false
	}
	x.names[a], x.taken[b] = b, a
	return true
}

func (x *slicePair) operand(a, b Operand) bool {
	if (a.Ref == "") != (b.Ref == "") || a.Ref != "" && !x.name(a.Ref, b.Ref) {
		return false
	}
	a.Ref, b.Ref = "", ""
	return reflect.DeepEqual(a, b)
}

func (x *slicePair) operands(a, b map[string]Operand) bool {
	if len(a) != len(b) {
		return false
	}
	for _, key := range slices.Sorted(maps.Keys(a)) {
		other, ok := b[key]
		if !ok || !x.operand(a[key], other) {
			return false
		}
	}
	return true
}

func (x *slicePair) bindings(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, field := range slices.Sorted(maps.Keys(a)) {
		other, ok := b[field]
		if !ok || !x.name(a[field], other) {
			return false
		}
	}
	return true
}

// updates compares the variables an emit writes beside its own. Their order is
// not meaningful, so a variable not yet renamed must keep its name.
func (x *slicePair) updates(a, b map[string]Operand) bool {
	if len(a) != len(b) {
		return false
	}
	for _, name := range slices.Sorted(maps.Keys(a)) {
		renamed, ok := x.names[name]
		if !ok {
			renamed = name
		}
		other, ok := b[renamed]
		if !ok || !x.name(name, renamed) || !x.operand(a[name], other) {
			return false
		}
	}
	return true
}

func (x *slicePair) variable(a, b string) bool {
	return (a == "") == (b == "") && (a == "" || x.name(a, b))
}

func sameEncoding(a, b any) bool {
	raw, err := json.Marshal(a)
	return err == nil && sameJSON(raw, b)
}

// same reports whether the instructions at a and b are the same instruction
// up to the renaming, under the same declarations.
func (x *slicePair) same(a, b int) bool {
	p, q := x.from.p, x.to.p
	in, other := p.Code[a], q.Code[b]
	if in.Op != other.Op || !sameEncoding(in.Collection, other.Collection) || in.Outcome != other.Outcome {
		return false
	}
	switch in.Op {
	case "set":
		return x.operand(in.A, other.A) && x.variable(in.Dst, other.Dst)
	case "add":
		return x.operand(in.A, other.A) && x.operand(in.B, other.B) && x.variable(in.Dst, other.Dst)
	case "append":
		return x.variable(in.Dst, other.Dst) && x.operands(in.Updates, other.Updates) &&
			sameEncoding(p.Author.Collections[in.Dst], q.Author.Collections[other.Dst])
	case "branch":
		return x.operand(in.A, other.A) && x.operand(in.B, other.B)
	case "foreach":
		return x.operand(in.A, other.A) && x.name(cursorVar(a), cursorVar(b))
	case "next":
		return x.name(cursorVar(in.Target), cursorVar(other.Target)) && x.bindings(in.Bind, other.Bind)
	case "receive":
		m, n := in.Match, other.Match
		if m.Kind != n.Kind || m.Provenance != n.Provenance || anyGenerationMatch(p, *m) != anyGenerationMatch(q, *n) ||
			!x.operand(m.Source, n.Source) || !x.operand(m.Generation, n.Generation) || !x.operand(m.Obligation, n.Obligation) || !x.operand(m.Operation, n.Operation) ||
			!x.bindings(in.Bind, other.Bind) || !sameEncoding(p.Author.Receives[a], q.Author.Receives[b]) {
			return false
		}
		if m.Kind == "adapter" {
			return sameEffect(p, q, *m.Obligation.Literal)
		}
		return true
	case "emit":
		e, f := in.Effect, other.Effect
		if e.Kind != f.Kind || !x.operand(e.Target, f.Target) || !x.operand(e.Generation, f.Generation) || !x.operand(e.Obligation, f.Obligation) ||
			!x.operands(e.Payload, f.Payload) || !x.variable(in.Dst, other.Dst) || !x.updates(in.Updates, other.Updates) {
			return false
		}
		if e.Kind == "adapter" {
			return sameEffect(p, q, *e.Obligation.Literal)
		}
		return sameEncoding(sendContract(p, *e), sendContract(q, *f))
	default: // end, jump, loop
		return true
	}
}

// sameEffect reports whether two versions declare an effect alike.
func sameEffect(p, q Program, obligation Value) bool {
	a, declared := p.Author.Effects[obligation.Text]
	b, kept := q.Author.Effects[obligation.Text]
	return declared && kept && sameEncoding(a, b)
}

// sendContract is the schema of the declared port a message goes out on.
// validateMetadata makes it unique.
func sendContract(p Program, e Effect) any {
	for _, port := range p.Author.Ports {
		if port.SendUsed && port.Peer == e.Target.Literal.Text && port.Obligation == e.Obligation.Literal.Text {
			return port.Send
		}
	}
	return nil
}

// compareSlices applies rules R1 and R2 to two versions at two states. It
// returns a refusal, or nil.
func compareSlices(p, q Program, at, next Projection) *UpgradeRefusal {
	x := &slicePair{from: residualOf(p, at.PC), to: residualOf(q, next.PC), names: map[string]string{}, taken: map[string]string{}}
	in, needs := x.from.slice()
	other, otherNeeds := x.to.slice()
	differ := func(a, b int) *UpgradeRefusal {
		return refuseUpgrade(UpgradeProtocolChanged, "what other agents or the outcome can see differs between instruction %d (%s) of the running version and instruction %d (%s) of the new one", a, placeOf(p, a), b, placeOf(q, b))
	}
	// R1: pair the slices from their entries on.
	pair, back := map[int]int{}, map[int]int{}
	type step struct{ a, b int }
	work := []step{{x.from.observer(in, at.PC), x.to.observer(other, next.PC)}}
	for len(work) > 0 {
		s := work[0]
		work = work[1:]
		if b, ok := pair[s.a]; ok {
			if b != s.b {
				return differ(s.a, s.b)
			}
			continue
		}
		if _, ok := back[s.b]; ok || !x.same(s.a, s.b) {
			return differ(s.a, s.b)
		}
		pair[s.a], back[s.b] = s.b, s.a
		exits, otherExits := x.from.exits[s.a], x.to.exits[s.b]
		for i := range exits {
			work = append(work, step{x.from.observer(in, exits[i].to), x.to.observer(other, otherExits[i].to)})
		}
	}
	if len(pair) != len(in) || len(back) != len(other) {
		return refuseUpgrade(UpgradeProtocolChanged, "%d instructions of the running version and %d of the new one can decide what other agents see, and %d of them match", len(in), len(other), len(pair))
	}
	// R2: what the slices read before writing must have the same values.
	if len(needs) != len(otherNeeds) {
		return refuseUpgrade(UpgradeStateDiffers, "the new version needs %d earlier values where the running one needs %d", len(otherNeeds), len(needs))
	}
	for _, name := range slices.Sorted(maps.Keys(needs)) {
		renamed, ok := x.names[name]
		if !ok || !otherNeeds[renamed] {
			return refuseUpgrade(UpgradeStateDiffers, "the new version does not use %s", describeVariable(name))
		}
		if !sameEncoding(valueOf(at, name), valueOf(next, renamed)) {
			return refuseUpgrade(UpgradeStateDiffers, "%s would have another value", describeVariable(name))
		}
	}
	return nil
}

// valueOf reads a variable or a cursor, nil when it is absent.
func valueOf(s Projection, name string) any {
	for pc, c := range s.Cursors {
		if cursorVar(pc) == name {
			return c
		}
	}
	if v, ok := s.Data[name]; ok {
		return v
	}
	return nil
}

func describeVariable(name string) string {
	if name[0] == 0 {
		return "the position in a loop"
	}
	return strconv.Quote(name)
}

func placeOf(p Program, pc int) string {
	if p.Author != nil && pc < len(p.Author.Positions) && p.Author.Positions[pc] != "" {
		return p.Author.Positions[pc]
	}
	return p.Code[pc].Op
}

// comparePorts applies rule R3: while both versions run, each gives the same
// verdict on every message or input. authorAdmissionValid depends on the
// receiving ports and on these two semantics rules only.
func comparePorts(p, q Program) *UpgradeRefusal {
	if generationSemantics(p.Semantics) != generationSemantics(q.Semantics) || collectionProfile(p.Semantics) != collectionProfile(q.Semantics) {
		return refuseUpgrade(UpgradePortsChanged, "the versions follow different message rules (%s and %s)", p.Semantics, q.Semantics)
	}
	a, b := receivingPorts(p), receivingPorts(q)
	for _, port := range slices.SortedFunc(maps.Keys(a), comparePort) {
		if b[port] != a[port] {
			return refuseUpgrade(UpgradePortsChanged, "messages from %s on %s are accepted differently", port.peer, port.obligation)
		}
	}
	for _, port := range slices.SortedFunc(maps.Keys(b), comparePort) {
		if _, ok := a[port]; !ok {
			return refuseUpgrade(UpgradePortsChanged, "the running version does not accept messages from %s on %s", port.peer, port.obligation)
		}
	}
	return nil
}

type receivingPort struct {
	local            bool
	peer, obligation string
}

func comparePort(a, b receivingPort) int {
	return cmp.Or(cmp.Compare(a.peer, b.peer), cmp.Compare(a.obligation, b.obligation))
}

// receivingPorts maps what a program accepts to the identity of its schema.
func receivingPorts(p Program) map[receivingPort]string {
	out := map[receivingPort]string{}
	for _, port := range p.Author.Ports {
		if port.ReceiveUsed {
			out[receivingPort{port.Local, port.Peer, port.Obligation}] = port.Receive.ID
		}
	}
	return out
}
