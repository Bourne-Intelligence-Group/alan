package author

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Severity ranks a Diagnostic.
type Severity string

const (
	// SeverityWarning marks a program that probably does not do what its
	// author meant.
	SeverityWarning Severity = "warning"
	// SeverityNotice marks something worth a look that is often intended.
	SeverityNotice Severity = "notice"
)

// The diagnostics Check reports. An ID never changes its meaning.
const (
	// CheckUncheckedResult: a step uses a result field on a path where the
	// program has not established that the result is valid. Without a valid
	// result an effect's fields are empty, and a sub-agent's are absent.
	CheckUncheckedResult = "unchecked-result"
	// CheckInvalidResult: a step uses a result field only where the result is
	// known not to be valid.
	CheckInvalidResult = "invalid-result"
	// CheckUncheckedOutcome: the run can succeed without having looked at the
	// outcome of a call it awaited. It is a notice when the Await binds
	// nothing, which says that the result does not matter.
	CheckUncheckedOutcome = "unchecked-outcome"
	// CheckUnawaitedRequest: no reachable step awaits the request.
	CheckUnawaitedRequest = "unawaited-request"
	// CheckOpenAtSuccess: the run can succeed on a path that has not awaited a
	// request it made, although another path does.
	CheckOpenAtSuccess = "open-at-success"
	// CheckOverwrittenRequest: a step overwrites the identity of a request
	// that has not been awaited, so nothing can await it any more.
	CheckOverwrittenRequest = "overwritten-request"
	// CheckImpossibleComparison: a comparison with a text that the declared
	// schema does not allow, so the two are never equal.
	CheckImpossibleComparison = "impossible-comparison"
	// CheckUnusedEffect: no reachable step requests a declared effect.
	CheckUnusedEffect = "unused-effect"
	// CheckUnusedPort: no step sends or receives on a declared port.
	CheckUnusedPort = "unused-port"
	// CheckLimited: the program has so many distinct paths that Check merged
	// some, which can cause some of the other reports. It is not reported
	// alone.
	CheckLimited = "analysis-limited"
)

// Diagnostic is one report of Check.
type Diagnostic struct {
	// ID is one of the Check constants.
	ID       string
	Severity Severity
	// Position is the step's canonical position, as in Metadata.Positions and
	// in Compile's errors, or "effects/NAME" or "ports/NAME" for a declaration.
	// For a step inside Repeat it is the first copy that has the problem.
	Position string
	// Message says what is wrong, and Remedy what to do about it. Both are for
	// people, and their wording can change.
	Message, Remedy string
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("%s: %s: %s: %s. %s", d.Position, d.Severity, d.ID, d.Message, d.Remedy)
}

// Check looks for programs that compile but probably do not mean what their
// author intended, such as one that uses a booking's seat without checking
// that the booking succeeded. It reads the compiled program and changes
// nothing: not its bytes, its identity, or how it runs. The result is in
// program order.
//
// Check is advice, not proof. A program without diagnostics can still be
// wrong, and a reported program can be right. It follows paths through one
// program and does not look inside the templates that program invokes, at
// adapters, or at what the values mean. docs/program-checks.md lists what it
// misses and what it reports needlessly.
//
// The error reports an artifact that Compile did not make.
func Check(a Artifact) ([]Diagnostic, error) {
	var p executor.Program
	if a.raw == "" {
		return nil, errors.New("check: empty artifact")
	}
	if err := json.Unmarshal([]byte(a.raw), &p); err != nil {
		return nil, fmt.Errorf("check: %w", err)
	}
	if p.Author == nil || len(p.Author.Positions) != len(p.Code) {
		return nil, errors.New("check: the program has no authoring metadata")
	}
	c := newChecker(p)
	c.explore()
	return c.report(), nil
}

// A call's result says in some of its fields whether the rest mean anything.
// These are those fields, for the awaits whose results can be missing.
type envelope struct {
	flag   string // the bool that is true for a usable result
	fields []string
}

var envelopes = map[string]envelope{
	"adapter":    {schema.ResultValid, []string{schema.ResultValid, schema.ResultDisposition}},
	"invocation": {"response_present", []string{"response_present", "status", "reason"}},
}

// origin says that a variable holds a field of the message received at pc, or
// an input when pc is -1. A derived value was computed from the field, so
// comparing it says nothing about the field. When element is set, the value is
// that field of one element of the list named by field.
type origin struct {
	pc             int
	field, element string
	derived        bool
}

// flowState is what is known on arrival at an instruction along some paths.
// Where paths are merged, consts and valid keep only what all agree on, and
// the others keep what holds on any.
type flowState struct {
	consts  map[string]schema.Value
	from    map[string]map[origin]bool
	valid   map[int]bool            // await -> whether its result was valid
	unseen  map[int]bool            // awaits whose outcome nothing looked at
	assumed map[int]int             // await -> the step that compared or looped over its unchecked result
	request map[string]map[int]bool // variable -> requests it may identify
	open    map[int]bool            // requests not awaited yet
}

func newFlowState() *flowState {
	return &flowState{map[string]schema.Value{}, map[string]map[origin]bool{}, map[int]bool{}, map[int]bool{}, map[int]int{}, map[string]map[int]bool{}, map[int]bool{}}
}

// clone copies the outer maps. The inner sets are never changed in place.
func (s *flowState) clone() *flowState {
	return &flowState{maps.Clone(s.consts), maps.Clone(s.from), maps.Clone(s.valid), maps.Clone(s.unseen), maps.Clone(s.assumed), maps.Clone(s.request), maps.Clone(s.open)}
}

func (s *flowState) key() string {
	var b strings.Builder
	for _, name := range keys(s.consts) {
		fmt.Fprintf(&b, "%q=%s;", name, constText(s.consts[name]))
	}
	for _, name := range keys(s.from) {
		fmt.Fprintf(&b, "%q<%v;", name, sortedOrigins(s.from[name]))
	}
	for _, name := range keys(s.request) {
		fmt.Fprintf(&b, "%q#%v;", name, intKeys(s.request[name]))
	}
	for _, pc := range intKeys(s.valid) {
		fmt.Fprintf(&b, "%d=%t;", pc, s.valid[pc])
	}
	fmt.Fprintf(&b, "%v%v%v", intKeys(s.unseen), intKeys(s.open), s.assumed)
	return b.String()
}

func (s *flowState) merge(o *flowState) {
	maps.DeleteFunc(s.consts, func(k string, v schema.Value) bool { w, ok := o.consts[k]; return !ok || !v.Equal(w) })
	maps.DeleteFunc(s.valid, func(k int, v bool) bool { w, ok := o.valid[k]; return !ok || v != w })
	for name, set := range o.from {
		s.from[name] = union(s.from[name], set)
	}
	for name, set := range o.request {
		s.request[name] = union(s.request[name], set)
	}
	maps.Copy(s.unseen, o.unseen)
	maps.Copy(s.open, o.open)
	for call, pc := range o.assumed {
		s.assume(call, pc)
	}
}

// assume records that the step at pc went on as if call had a result.
func (s *flowState) assume(call, pc int) {
	if at, ok := s.assumed[call]; !ok || pc < at {
		s.assumed[call] = pc
	}
}

// know records whether the result of call is valid.
func (s *flowState) know(call int, valid bool) {
	s.valid[call] = valid
	delete(s.assumed, call)
}

func union[K comparable](a, b map[K]bool) map[K]bool {
	out := maps.Clone(a)
	if out == nil {
		return b
	}
	maps.Copy(out, b)
	return out
}

func intKeys(m map[int]bool) []int { return slices.Sorted(maps.Keys(m)) }

func sortedOrigins(m map[origin]bool) []origin {
	return slices.SortedFunc(maps.Keys(m), func(a, b origin) int {
		return cmp.Or(cmp.Compare(a.pc, b.pc), strings.Compare(a.field, b.field), strings.Compare(a.element, b.element), strings.Compare(fmt.Sprint(a.derived), fmt.Sprint(b.derived)))
	})
}

func constText(v schema.Value) string {
	return fmt.Sprintf("%s:%q:%d:%t", v.Kind, v.Text, v.Number, v.Flag)
}

// use is one place that consumes a field of one result. Its samples say, for
// each way of arriving there, whether the result was valid and which constants
// the step passes on next to the field.
type use struct {
	pc, call    int
	what, field string
}
type sample struct {
	known, valid bool
	beside       string
}

type checker struct {
	p    executor.Program
	live []map[string]bool // variables read later, on arrival at each instruction

	states  []map[string]*flowState
	merged  []bool
	limit   int
	limited bool

	// Filled in by the last pass over the final states.
	reporting   bool
	reached     []bool
	uses        map[use][]sample
	outcomes    map[int][]int // await -> successes that never looked at it
	awaited     map[int]bool
	assumed     map[[2]int]int // step and the await it relied on -> a success after it
	openAt      map[int]int    // request -> a success that leaves it open
	overwritten map[int]int    // request -> the step that overwrites its identity
	impossible  map[int]string
	possible    map[int]bool
}

// maxPathStates bounds the arrivals Check tells apart at one instruction.
// maxPathWork bounds them over a whole program.
const (
	maxPathStates = 64
	maxPathWork   = 100000
)

func newChecker(p executor.Program) *checker {
	c := &checker{p: p, limit: max(1, min(maxPathStates, maxPathWork/len(p.Code))),
		states: make([]map[string]*flowState, len(p.Code)), merged: make([]bool, len(p.Code)), reached: make([]bool, len(p.Code)),
		uses: map[use][]sample{}, outcomes: map[int][]int{}, awaited: map[int]bool{}, assumed: map[[2]int]int{}, openAt: map[int]int{}, overwritten: map[int]int{}, impossible: map[int]string{}, possible: map[int]bool{}}
	c.findLive()
	return c
}

// operandsAt lists every operand that the instruction at pc reads.
func (c *checker) operandsAt(pc int) []executor.Operand {
	in := c.p.Code[pc]
	out := []executor.Operand{in.A, in.B}
	out = slices.AppendSeq(out, maps.Values(in.Updates))
	out = slices.AppendSeq(out, maps.Values(in.Where))
	if in.Within != nil {
		out = append(out, *in.Within)
	}
	if in.Effect != nil {
		out = append(out, in.Effect.Target, in.Effect.Generation, in.Effect.Obligation)
		out = slices.AppendSeq(out, maps.Values(in.Effect.Payload))
	}
	if in.Match != nil {
		out = append(out, in.Match.Source, in.Match.Generation, in.Match.Obligation, in.Match.Operation)
	}
	if in.Op == "append" {
		out = append(out, executor.Ref(in.Dst))
	}
	if in.Op == "next" {
		out = append(out, executor.Ref(rowsOf(in.Target)))
	}
	if in.Op == "end" && in.Outcome == "succeeded" {
		for name := range c.p.Author.Outputs.Record {
			out = append(out, executor.Ref(name))
		}
	}
	return out
}

// rowsOf names the copy of its list that the loop starting at pc goes through.
// Its steps can change the list itself.
func rowsOf(pc int) string { return "\x00rows" + strconv.Itoa(pc) }

func (c *checker) writesAt(pc int) []string {
	in := c.p.Code[pc]
	out := slices.Collect(maps.Values(in.Bind))
	if in.Op == "foreach" {
		out = append(out, rowsOf(pc))
	}
	if in.Op == "emit" {
		out = slices.AppendSeq(out, maps.Keys(in.Updates))
	}
	if in.Dst != "" {
		out = append(out, in.Dst)
	}
	return out
}

// findLive computes which variables a later step reads. Dropping the others
// lets paths that differ only in them count as one.
func (c *checker) findLive() {
	c.live = make([]map[string]bool, len(c.p.Code))
	for changed := true; changed; {
		changed = false
		for pc := len(c.p.Code) - 1; pc >= 0; pc-- {
			live := map[string]bool{}
			for _, to := range executor.Successors(c.p, pc) {
				if to < len(c.live) {
					maps.Copy(live, c.live[to])
				}
			}
			// A receive that times out does not write its bindings, and the last `next` of a
			// loop does not either.
			if c.p.Code[pc].Within == nil && c.p.Code[pc].Op != "next" {
				for _, name := range c.writesAt(pc) {
					delete(live, name)
				}
			}
			for _, o := range c.operandsAt(pc) {
				if o.Ref != "" {
					live[o.Ref] = true
				}
			}
			if len(live) != len(c.live[pc]) {
				c.live[pc], changed = live, true
			}
		}
	}
}

// explore visits every reachable instruction with every distinct state, until
// nothing new arrives, and then once more to collect what to report.
func (c *checker) explore() {
	pending := map[int]map[string]bool{}
	arrive := func(pc int, s *flowState) {
		if pc >= len(c.p.Code) {
			return
		}
		c.forget(pc, s)
		if c.states[pc] == nil {
			c.states[pc] = map[string]*flowState{}
		}
		key := s.key()
		if c.states[pc][key] != nil {
			return
		}
		if c.merged[pc] || len(c.states[pc]) >= c.limit {
			c.merged[pc] = true
			c.limited = c.limited || len(c.states[pc]) > 0
			all := s
			for _, k := range keys(c.states[pc]) {
				all.merge(c.states[pc][k])
			}
			key = all.key()
			if c.states[pc][key] != nil && len(c.states[pc]) == 1 {
				return
			}
			c.states[pc] = map[string]*flowState{key: all}
			delete(pending, pc)
			s = all
		}
		c.states[pc][key] = s
		if pending[pc] == nil {
			pending[pc] = map[string]bool{}
		}
		pending[pc][key] = true
	}
	first := newFlowState()
	for name := range c.p.Author.Inputs.Record {
		first.from[name] = map[origin]bool{{pc: -1, field: name}: true}
	}
	arrive(0, first)
	for len(pending) > 0 {
		pc := slices.Min(slices.Collect(maps.Keys(pending)))
		todo := slices.Sorted(maps.Keys(pending[pc]))
		delete(pending, pc)
		for _, key := range todo {
			if s := c.states[pc][key]; s != nil {
				c.step(pc, s.clone(), arrive)
			}
		}
	}
	c.reporting = true
	for pc, states := range c.states {
		c.reached[pc] = len(states) > 0
		for _, key := range keys(states) {
			c.step(pc, states[key].clone(), func(int, *flowState) {})
		}
	}
}

// forget drops what no later step can use.
func (c *checker) forget(pc int, s *flowState) {
	dead := func(name string) bool { return !c.live[pc][name] }
	maps.DeleteFunc(s.consts, func(name string, _ schema.Value) bool { return dead(name) })
	maps.DeleteFunc(s.from, func(name string, _ map[origin]bool) bool { return dead(name) })
	// Requests keep dead names: overwriting one still loses the request.
	maps.DeleteFunc(s.request, func(_ string, set map[int]bool) bool {
		for r := range set {
			if s.open[r] {
				return false
			}
		}
		return true
	})
	needed := maps.Clone(s.unseen)
	for call := range s.assumed {
		needed[call] = true
	}
	for _, set := range s.from {
		for o := range set {
			needed[o.pc] = true
		}
	}
	maps.DeleteFunc(s.valid, func(call int, _ bool) bool { return !needed[call] })
}

func (c *checker) envelopeOf(call int) (envelope, bool) {
	if call < 0 {
		return envelope{}, false
	}
	e, ok := envelopes[c.p.Code[call].Match.Kind]
	return e, ok
}

// sole returns the one field that a variable certainly holds.
func (s *flowState) sole(o executor.Operand) (origin, bool) {
	if o.Ref == "" || o.Offset != nil || len(s.from[o.Ref]) != 1 {
		return origin{}, false
	}
	for from := range s.from[o.Ref] {
		return from, !from.derived
	}
	return origin{}, false
}

// value returns an operand's value where it is known.
func (c *checker) value(s *flowState, o executor.Operand) (schema.Value, bool) {
	if o.Offset != nil {
		return schema.Value{}, false
	}
	if o.Literal != nil {
		return *o.Literal, true
	}
	if v, ok := s.consts[o.Ref]; ok {
		return v, true
	}
	from, ok := s.sole(o)
	if !ok {
		return schema.Value{}, false
	}
	valid, known := s.valid[from.pc]
	e, isCall := c.envelopeOf(from.pc)
	if !known || !isCall {
		return schema.Value{}, false
	}
	switch {
	case from.field == e.flag:
		return schema.Bool(valid), true
	case from.field == schema.ResultDisposition && c.p.Code[from.pc].Match.Kind == "adapter":
		return schema.Text("validated"), valid
	case !valid && c.p.Code[from.pc].Match.Kind == "adapter":
		return schema.Default(c.field(from)), true
	}
	return schema.Value{}, false
}

// field is the declared schema of what an origin names.
func (c *checker) field(o origin) schema.Field {
	record := c.p.Author.Inputs.Record
	if o.pc >= 0 {
		record = c.p.Author.Receives[o.pc].Record
	}
	if o.element != "" {
		return record[o.field].Element[o.element]
	}
	return record[o.field]
}

// callName names an awaited call in a message.
func (c *checker) callName(call int) string {
	o := c.p.Code[call].Match.Obligation
	if o.Literal == nil {
		return "the call"
	}
	return o.Literal.Text
}

func (c *checker) step(pc int, s *flowState, arrive func(int, *flowState)) {
	in := c.p.Code[pc]
	switch in.Op {
	case "set":
		c.assign(s, pc, map[string]executor.Operand{in.Dst: in.A})
	case "add":
		from := union(derive(s.from[in.A.Ref]), derive(s.from[in.B.Ref]))
		c.clear(s, pc, in.Dst)
		if len(from) > 0 {
			s.from[in.Dst] = from
		}
	case "token":
		c.clear(s, pc, in.Dst)
	case "append":
		c.consume(pc, s, in.Updates, func(field string) string { return "the element's " + strconv.Quote(field) + " for " + in.Dst })
		delete(s.consts, in.Dst)
		if from := s.from[in.Dst]; len(from) > 0 {
			s.from[in.Dst] = derive(from) // not only the field's elements any more
		}
	case "emit":
		c.emit(pc, s, in)
	case "receive":
		if in.Within != nil {
			c.consume(pc, s, map[string]executor.Operand{"": *in.Within}, func(string) string { return "the waiting time" })
		}
		c.consume(pc, s, in.Where, func(field string) string { return "the match on " + strconv.Quote(field) })
		if in.Match.Kind == "timer" {
			break
		}
		if in.Within != nil {
			// A timeout binds nothing but Sent. The program chose to go on
			// without the call, so the call is not one it forgot.
			late := s.clone()
			if in.Match.Kind == "adapter" {
				c.settle(late, in)
			}
			if in.Sent != "" {
				c.clear(late, pc, in.Sent)
			}
			arrive(in.Otherwise, late)
		}
		c.receive(pc, s, in)
		arrive(pc+1, s)
		return
	case "branch":
		c.branch(pc, s, in, arrive)
		return
	case "foreach":
		c.assign(s, pc, map[string]executor.Operand{rowsOf(pc): in.A})
	case "next":
		done, row := s.clone(), s
		source := executor.Ref(rowsOf(in.Target))
		from := derive(s.from[source.Ref])
		if o, ok := s.sole(source); ok {
			if _, call := c.envelopeOf(o.pc); call {
				if valid, known := s.valid[o.pc]; known && !valid {
					arrive(c.p.Code[in.Target].Otherwise, done)
					return
				}
				row.know(o.pc, true) // a missing result has no rows
				delete(row.unseen, o.pc)
			}
		}
		for o := range done.from[source.Ref] {
			c.relied(done, pc, in.Target, o)
		}
		for _, field := range keys(in.Bind) {
			name := in.Bind[field]
			set := map[origin]bool{}
			for o := range from {
				if exact := (origin{pc: o.pc, field: o.field}); s.from[source.Ref][exact] {
					o.element = field
				}
				set[o] = true
			}
			c.clear(row, pc, name)
			if len(set) > 0 {
				row.from[name] = set
			}
		}
		arrive(pc+1, row)
		arrive(c.p.Code[in.Target].Otherwise, done)
		return
	case "end":
		if in.Outcome == "succeeded" {
			c.succeed(pc, s)
		}
		return
	}
	for _, to := range executor.Successors(c.p, pc) {
		arrive(to, s.clone())
	}
}

func derive(set map[origin]bool) map[origin]bool {
	var out map[origin]bool
	for o := range set {
		if out == nil {
			out = map[origin]bool{}
		}
		o.derived, o.element = true, ""
		out[o] = true
	}
	return out
}

// clear records that name is overwritten.
func (c *checker) clear(s *flowState, pc int, name string) {
	old := s.request[name]
	delete(s.consts, name)
	delete(s.from, name)
	delete(s.request, name)
	for r := range old {
		if !s.open[r] {
			continue
		}
		held := false
		for _, set := range s.request {
			held = held || set[r]
		}
		if !held {
			if c.reporting {
				if at, ok := c.overwritten[r]; !ok || pc < at {
					c.overwritten[r] = pc
				}
			}
			delete(s.open, r)
		}
	}
}

// assign copies values to variables, all at once.
func (c *checker) assign(s *flowState, pc int, values map[string]executor.Operand) {
	before := s.clone()
	for _, dst := range keys(values) {
		o := values[dst]
		// Keep the request's new holder before the old one goes.
		requests := before.request[o.Ref]
		if o.Ref != dst {
			for r := range requests {
				s.request["\x00"+dst] = union(s.request["\x00"+dst], map[int]bool{r: true})
			}
		}
	}
	for _, dst := range keys(values) {
		o := values[dst]
		if o.Ref == dst && o.Offset == nil {
			continue
		}
		c.clear(s, pc, dst)
		delete(s.request, "\x00"+dst)
		if o.Literal != nil {
			if o.Literal.Kind != "list" {
				s.consts[dst] = *o.Literal
			}
			continue
		}
		from := before.from[o.Ref]
		if o.Offset != nil {
			from = derive(from)
		} else {
			if v, ok := before.consts[o.Ref]; ok {
				s.consts[dst] = v
			}
			if r := before.request[o.Ref]; len(r) > 0 {
				s.request[dst] = r
			}
		}
		if len(from) > 0 {
			s.from[dst] = from
		}
	}
}

// consume records the result fields that a step passes on. values are the
// fields it passes and their operands.
func (c *checker) consume(pc int, s *flowState, values map[string]executor.Operand, what func(field string) string) {
	// A request identity that leaves in a list or a message can be awaited
	// from there. Check does not follow it.
	for _, o := range values {
		for r := range s.request[o.Ref] {
			delete(s.open, r)
			c.awaited[r] = true
		}
	}
	// A step that passes on whether the result is valid as well lets its
	// reader tell, so it counts as having looked.
	told := map[int]bool{}
	for _, o := range values {
		for from := range s.from[o.Ref] {
			if e, ok := c.envelopeOf(from.pc); ok && slices.Contains(e.fields, from.field) {
				told[from.pc] = true
			}
		}
	}
	for call := range told {
		delete(s.unseen, call)
		delete(s.assumed, call)
	}
	if !c.reporting {
		return
	}
	beside := make([]string, 0, len(values))
	for _, field := range keys(values) {
		if v, ok := c.value(s, values[field]); ok && len(s.from[values[field].Ref]) == 0 {
			beside = append(beside, field+"="+constText(v))
		}
	}
	for _, field := range keys(values) {
		for _, from := range sortedOrigins(s.from[values[field].Ref]) {
			e, ok := c.envelopeOf(from.pc)
			if !ok || told[from.pc] || slices.Contains(e.fields, from.field) {
				continue
			}
			valid, known := s.valid[from.pc]
			u := use{pc, from.pc, what(field), from.field}
			c.uses[u] = append(c.uses[u], sample{known, valid, strings.Join(beside, ";")})
		}
	}
}

func (c *checker) emit(pc int, s *flowState, in executor.Instruction) {
	target := in.Effect.Kind
	if name := in.Effect.Obligation.Literal; name != nil {
		target = map[string]string{"adapter": "the request for ", "message": "the message on ", "invocation": "the input of "}[in.Effect.Kind] + name.Text
	}
	c.consume(pc, s, in.Effect.Payload, func(field string) string { return strconv.Quote(field) + " in " + target })
	c.assign(s, pc, in.Updates)
	if in.Dst == "" {
		return
	}
	c.clear(s, pc, in.Dst)
	if _, ok := envelopes[in.Effect.Kind]; ok {
		s.request[in.Dst] = map[int]bool{pc: true}
		s.open[pc] = true
	}
}

// settle notes that a step waited for the request that in names.
func (c *checker) settle(s *flowState, in executor.Instruction) {
	for r := range s.request[in.Match.Operation.Ref] {
		delete(s.open, r)
		c.awaited[r] = true
	}
}

func (c *checker) receive(pc int, s *flowState, in executor.Instruction) {
	_, isCall := envelopes[in.Match.Kind]
	if isCall {
		c.settle(s, in)
	}
	// In a loop, what is still held from an earlier round is a different
	// result. Check does not follow it.
	for name, set := range s.from {
		if slices.ContainsFunc(slices.Collect(maps.Keys(set)), func(o origin) bool { return o.pc == pc }) {
			kept := maps.Clone(set)
			maps.DeleteFunc(kept, func(o origin, _ bool) bool { return o.pc == pc })
			s.from[name] = kept
			if len(kept) == 0 {
				delete(s.from, name)
			}
		}
	}
	delete(s.valid, pc)
	if isCall {
		s.unseen[pc] = true
	}
	for _, field := range keys(in.Bind) {
		c.clear(s, pc, in.Bind[field])
		s.from[in.Bind[field]] = map[origin]bool{{pc: pc, field: field}: true}
	}
}

func (c *checker) branch(pc int, s *flowState, in executor.Instruction, arrive func(int, *flowState)) {
	a, b := in.A, in.B
	if a.Ref == "" {
		a, b = b, a
	}
	// Any comparison of a result's field counts as looking at the outcome.
	for _, o := range []executor.Operand{a, b} {
		for from := range s.from[o.Ref] {
			delete(s.unseen, from.pc)
		}
	}
	if c.reporting && b.Literal != nil && a.Ref != "" && a.Offset == nil {
		if why := c.neverEqual(s, a, *b.Literal); why != "" {
			c.impossible[pc] = why
		} else {
			c.possible[pc] = true
		}
	}
	if c.reporting && a.Ref != "" && b.Ref != "" && a.Offset == nil && b.Offset == nil {
		if why := c.disjoint(s, a, b); why != "" {
			c.impossible[pc] = why
		} else {
			c.possible[pc] = true
		}
	}
	x, okX := c.value(s, a)
	y, okY := c.value(s, b)
	if okX && okY && x.Kind != "list" {
		if x.Equal(y) {
			arrive(in.Target, s)
		} else {
			arrive(in.Otherwise, s)
		}
		return
	}
	before := s.from
	equal, differ := s.clone(), s
	if okY || okX {
		if okX {
			a, y = b, x
		}
		c.learn(equal, a, y, true)
		c.learn(differ, a, y, false)
	}
	// On a side that a missing result can take, the program goes on as if there
	// had been one. That is reported if the run then succeeds without a check.
	for _, side := range []*flowState{equal, differ} {
		for _, o := range []executor.Operand{a, b} {
			for from := range before[o.Ref] {
				c.relied(side, pc, pc, from)
			}
		}
	}
	arrive(in.Target, equal)
	arrive(in.Otherwise, differ)
}

// relied records that the step at pc read a field of a result that may be
// missing. at is the step to report.
func (c *checker) relied(s *flowState, pc, at int, from origin) {
	e, ok := c.envelopeOf(from.pc)
	if _, known := s.valid[from.pc]; !ok || known || slices.Contains(e.fields, from.field) {
		return
	}
	if c.p.Code[from.pc].Match.Kind == "adapter" {
		s.assume(from.pc, at)
		delete(s.unseen, from.pc)
		return
	}
	// Reading a field of a sub-agent that did not answer stops the run.
	if c.reporting {
		u := use{at, from.pc, "this step", from.field}
		c.uses[u] = append(c.uses[u], sample{})
	}
}

// learn adds to s that the variable in o does, or does not, equal v.
func (c *checker) learn(s *flowState, o executor.Operand, v schema.Value, equal bool) {
	if o.Ref == "" || o.Offset != nil || v.Kind == "list" {
		return
	}
	from, sole := s.sole(o)
	if equal {
		s.consts[o.Ref] = v
	} else if v.Kind == "bool" {
		s.consts[o.Ref] = schema.Bool(!v.Flag)
	}
	if !sole {
		return
	}
	e, isCall := c.envelopeOf(from.pc)
	if !isCall {
		return
	}
	adapter := c.p.Code[from.pc].Match.Kind == "adapter"
	switch {
	case from.field == e.flag && v.Kind == "bool":
		s.know(from.pc, v.Flag == equal)
	case adapter && from.field == schema.ResultDisposition:
		if v.Text == "validated" {
			s.know(from.pc, equal)
		} else if equal {
			s.know(from.pc, false)
		}
	case !adapter && from.field == "status":
		if v.Text == "succeeded" && equal {
			s.know(from.pc, true) // success implies a response
		}
	case !adapter && slices.Contains(e.fields, from.field):
	case adapter && equal != v.Equal(schema.Default(c.field(from))):
		// Not the empty value, so there was a result. This needs a field whose
		// empty value the comparison excludes.
		s.know(from.pc, true)
	case adapter && equal && v.Kind == "string" && c.field(from).Validate(v) != nil:
		// The empty text, where a result cannot have it.
		s.know(from.pc, false)
	}
}

// neverEqual explains why the variable in o cannot hold the text v.
func (c *checker) neverEqual(s *flowState, o executor.Operand, v schema.Value) string {
	set := s.from[o.Ref]
	if v.Kind != "string" || len(set) == 0 {
		return ""
	}
	var first origin
	var allowed string
	for i, from := range sortedOrigins(set) {
		f := c.field(from)
		values := f.Enum
		if from.pc >= 0 && c.p.Code[from.pc].Match.Kind == "terminal" {
			values = []string{"succeeded", "failed", "cancelled", "abandoned"}
		}
		if from.derived && from.element == "" || f.Kind != "string" {
			return ""
		}
		if from.element == "" && from.pc >= 0 && c.p.Code[from.pc].Match.Kind == "adapter" && !s.valid[from.pc] && v.Text == "" {
			return "" // a missing result has the empty text
		}
		var why string
		switch {
		case len(values) > 0 && !slices.Contains(values, v.Text):
			why = fmt.Sprintf("only %s", quoted(values))
		case len(values) == 0 && f.MaxBytes > 0 && len(v.Text) > f.MaxBytes:
			why = fmt.Sprintf("at most %d bytes", f.MaxBytes)
		default:
			return ""
		}
		if i == 0 {
			first, allowed = from, why
		}
	}
	return fmt.Sprintf("%q is declared to hold %s, so it never equals %q", first.field, allowed, v.Text)
}

// disjoint explains why two variables never hold the same text.
func (c *checker) disjoint(s *flowState, a, b executor.Operand) string {
	x, y := c.allowed(s, a), c.allowed(s, b)
	if len(x) == 0 || len(y) == 0 || slices.ContainsFunc(x, func(v string) bool { return slices.Contains(y, v) }) {
		return ""
	}
	return fmt.Sprintf("%q is declared to hold only %s, and %q only %s, so they are never equal", a.Ref, quoted(x), b.Ref, quoted(y))
}

// allowed lists the texts a variable can hold, or nil where Check cannot tell.
func (c *checker) allowed(s *flowState, o executor.Operand) []string {
	var out []string
	for _, from := range sortedOrigins(s.from[o.Ref]) {
		f := c.field(from)
		if from.derived && from.element == "" || f.Kind != "string" || len(f.Enum) == 0 {
			return nil
		}
		out = append(out, f.Enum...)
		if from.element == "" && from.pc >= 0 && c.p.Code[from.pc].Match.Kind == "adapter" && !s.valid[from.pc] {
			out = append(out, "") // a missing result has the empty text
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (c *checker) succeed(pc int, s *flowState) {
	outputs := map[string]executor.Operand{}
	for name := range c.p.Author.Outputs.Record {
		outputs[name] = executor.Ref(name)
	}
	c.consume(pc, s, outputs, func(field string) string { return "output " + strconv.Quote(field) })
	if !c.reporting {
		return
	}
	for _, r := range intKeys(s.open) {
		if _, ok := c.openAt[r]; !ok {
			c.openAt[r] = pc
		}
	}
	for call, at := range s.assumed {
		if end, ok := c.assumed[[2]int{at, call}]; !ok || pc < end {
			c.assumed[[2]int{at, call}] = pc
		}
	}
	for _, call := range intKeys(s.unseen) {
		if _, known := s.valid[call]; !known {
			c.outcomes[call] = append(c.outcomes[call], pc)
		}
	}
}

// repeatCopy matches the copy number in the position of a step in Repeat.
var repeatCopy = regexp.MustCompile(`(:repeat)/\d+`)

func (c *checker) report() []Diagnostic {
	type found struct {
		pc int
		d  Diagnostic
	}
	var all []found
	add := func(pc int, id string, severity Severity, message, remedy string) {
		all = append(all, found{pc, Diagnostic{ID: id, Severity: severity, Position: c.p.Author.Positions[pc], Message: message, Remedy: remedy}})
	}
	consumed := map[int]bool{}
	uses := slices.SortedFunc(maps.Keys(c.uses), func(a, b use) int {
		return cmp.Or(cmp.Compare(a.pc, b.pc), cmp.Compare(a.call, b.call), strings.Compare(a.what, b.what), strings.Compare(a.field, b.field))
	})
	for _, u := range uses {
		id := judge(c.uses[u])
		if id == "" {
			continue
		}
		consumed[u.call] = true
		call := c.callName(u.call)
		flag := c.flagText(u.call)
		without := "is empty"
		if c.p.Code[u.call].Match.Kind == "invocation" {
			without = "does not exist, and reading it stops the run"
		}
		if id == CheckInvalidResult {
			add(u.pc, id, SeverityWarning,
				fmt.Sprintf("%s uses %q from %s, where the program knows there is no valid result, so it %s", u.what, u.field, call, without),
				"Use the field in the branch where "+flag+" is true, or pass a literal here")
			continue
		}
		add(u.pc, id, SeverityWarning,
			fmt.Sprintf("%s uses %q from %s without checking that the result is valid; without one the field %s", u.what, u.field, call, without),
			"Bind "+flag+" in the Await and use the field only inside IfEqual("+flag+", true)")
	}
	for at, end := range c.assumed {
		call, flag := at[1], c.flagText(at[1])
		consumed[call] = true
		add(at[0], CheckUncheckedResult, SeverityWarning,
			fmt.Sprintf("this step decides by a field of %s without checking that the result is valid; without one the field is empty (false, 0, \"\" or no rows), and the run can still succeed at %s", c.callName(call), c.p.Author.Positions[end]),
			"Bind "+flag+" in the Await and compare the field only inside IfEqual("+flag+", true)")
	}
	for call, ends := range c.outcomes {
		if consumed[call] {
			continue
		}
		severity := SeverityWarning
		remedy := "Bind " + c.flagText(call) + " and decide with IfEqual what a failed call means"
		if c.p.Code[call].Match.Kind == "adapter" {
			remedy += ". If it does not matter, bind nothing in the Await"
		}
		if len(c.p.Code[call].Bind) == 0 {
			severity, remedy = SeverityNotice, "If the result matters, bind "+c.flagText(call)+" and check it with IfEqual"
		}
		add(call, CheckUncheckedOutcome, severity,
			fmt.Sprintf("the run can succeed at %s without looking at whether %s succeeded", c.p.Author.Positions[slices.Min(ends)], c.callName(call)), remedy)
	}
	for pc, in := range c.p.Code {
		if in.Op != "emit" || !c.reached[pc] {
			continue
		}
		if _, ok := envelopes[in.Effect.Kind]; !ok {
			continue
		}
		name := in.Effect.Obligation.Literal.Text
		at, lost := c.overwritten[pc]
		end, open := c.openAt[pc]
		switch {
		case lost:
			add(at, CheckOverwrittenRequest, SeverityWarning,
				fmt.Sprintf("this step overwrites %q, which identifies the request for %s made at %s and not awaited yet", in.Dst, name, c.p.Author.Positions[pc]),
				"Await the first request before this step, or keep the two in different variables")
		case !c.awaited[pc]:
			add(pc, CheckUnawaitedRequest, SeverityWarning,
				fmt.Sprintf("no step awaits the request for %s, so the run never learns what happened to it", name),
				fmt.Sprintf("Add an await for %q before the run ends", in.Dst))
		case open:
			add(pc, CheckOpenAtSuccess, SeverityWarning,
				fmt.Sprintf("the run can succeed at %s without awaiting this request for %s", c.p.Author.Positions[end], name),
				fmt.Sprintf("Await %q on every path that ends in Success", in.Dst))
		}
	}
	for pc, why := range c.impossible {
		if !c.possible[pc] {
			add(pc, CheckImpossibleComparison, SeverityWarning, why, "Check the spelling, or add the value to the declared schema")
		}
	}
	slices.SortStableFunc(all, func(a, b found) int {
		return cmp.Or(cmp.Compare(a.pc, b.pc), strings.Compare(a.d.ID, b.d.ID), strings.Compare(a.d.Message, b.d.Message))
	})
	var out []Diagnostic
	seen := map[string]bool{}
	for _, f := range all {
		// Copies of one step in Repeat have one cause.
		key := f.d.ID + "\x00" + repeatCopy.ReplaceAllString(f.d.Position+"\x00"+f.d.Message, "$1")
		if !seen[key] {
			seen[key] = true
			out = append(out, f.d)
		}
	}
	return append(out, c.reportDeclarations(len(out) > 0)...)
}

// judge decides from the ways of arriving at a use what to say about it.
func judge(samples []sample) string {
	valid, invalid := map[string]bool{}, map[string]bool{}
	for _, s := range samples {
		switch {
		case !s.known:
			return CheckUncheckedResult
		case s.valid:
			valid[s.beside] = true
		default:
			invalid[s.beside] = true
		}
	}
	switch {
	case len(invalid) == 0:
		return ""
	case len(valid) == 0:
		return CheckInvalidResult
	}
	// Paths with and without a result meet here. That is fine if the step also
	// passes a constant that tells them apart, such as a status set in each branch.
	for beside := range invalid {
		if valid[beside] {
			return CheckUncheckedResult
		}
	}
	return ""
}

// flagText names the field that says whether a result is there, and the
// variable the program bound it to.
func (c *checker) flagText(call int) string {
	e, _ := c.envelopeOf(call)
	if name := c.p.Code[call].Bind[e.flag]; name != "" {
		return strconv.Quote(name)
	}
	return strconv.Quote(e.flag)
}

// reportDeclarations reports what is about the whole program. flow says that a
// step was reported, which is what merged paths can cause needlessly.
func (c *checker) reportDeclarations(flow bool) []Diagnostic {
	var out []Diagnostic
	requested := map[string]bool{}
	for pc, in := range c.p.Code {
		if c.reached[pc] && in.Op == "emit" && in.Effect.Kind == "adapter" && in.Effect.Obligation.Literal != nil {
			requested[in.Effect.Obligation.Literal.Text] = true
		}
	}
	for _, name := range keys(c.p.Author.Effects) {
		if !requested[name] {
			out = append(out, Diagnostic{ID: CheckUnusedEffect, Severity: SeverityNotice, Position: "effects/" + name,
				Message: fmt.Sprintf("effect %s is declared, but no reachable step requests it", name), Remedy: "Remove the declaration, or request the effect"})
		}
	}
	for _, name := range keys(c.p.Author.Ports) {
		if p := c.p.Author.Ports[name]; !p.SendUsed && !p.ReceiveUsed {
			out = append(out, Diagnostic{ID: CheckUnusedPort, Severity: SeverityNotice, Position: "ports/" + name,
				Message: fmt.Sprintf("port %s is declared, but no step sends or receives on it", name), Remedy: "Remove the declaration, or use the port"})
		}
	}
	if c.limited && flow {
		out = append(out, Diagnostic{ID: CheckLimited, Severity: SeverityNotice, Position: "steps",
			Message: "the program has too many distinct paths to follow each, so some were merged", Remedy: "Read the other reports with that in mind, or split the program"})
	}
	return out
}
