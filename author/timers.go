package author

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// TimedSemanticVersion and TimedCompilerVersion identify programs that use
// Sleep, ReceiveWithin, Matching or Token. runtime.Create puts them in a timed
// store, which only the ordinary line has: not one with composition,
// reconciliation, release or peer settlement.
const TimedSemanticVersion = executor.TimedSemanticVersion

// TimedCompilerVersion is the compiler of TimedSemanticVersion.
const TimedCompilerVersion = executor.TimedCompilerVersion

// CallTimerSemanticVersion and CallTimerCompilerVersion identify programs that
// use AwaitWithin. runtime.Create puts them in a timed store that also retains
// when each call was sent.
const CallTimerSemanticVersion = executor.CallTimerSemanticVersion

// CallTimerCompilerVersion is the compiler of CallTimerSemanticVersion.
const CallTimerCompilerVersion = executor.CallTimerCompilerVersion

// TokenBytes is the length of the text that Token stores.
const TokenBytes = 64

// Sleep waits for d milliseconds (see For). The deadline is fixed, by the
// host's clock, in the commit that reaches the step, and survives a restart.
// A timer fires at the first Run at or after its deadline, not by itself:
// RunReport.NextDeadline says when to run again.
func Sleep(d Expr) Step { return written(Step{kind: "sleep", a: d}) }

// ReceiveWithin waits for one message on port, like Receive, for at most d
// milliseconds (see For). It then runs onMessage, where the bindings are
// available, or onTimeout, where they are not. Both continue after the step.
//
// The deadline is a cutoff. A message counts only if the store admits it
// before the deadline by its own clock, even when no Run happens until much
// later. A later message is still accepted and retained, but does not end this
// wait. A timeout therefore says that no answer was admitted in time. It does
// not say that nobody answered, and it does not undo anything that was sent.
//
// A late answer stays pending, so a later receive on the same port could take
// it for the answer to its own question. Compile therefore requires Matching
// on every receive of a port that has a ReceiveWithin and is received on more
// than once. A run that may be retried should use it too: an input that names
// no generation goes to the current one.
func ReceiveWithin(port string, d Expr, bindings map[string]string, onMessage, onTimeout []Step) Step {
	return written(Step{kind: "receive-within", declaration: port, a: d, bindings: bindings, yes: onMessage, no: onTimeout})
}

// AwaitWithin waits for the result of the request that Request stored in
// request for effect, like Await, for at most d milliseconds (see For). It
// then runs onResult, where the bindings are available, or onTimeout, where
// they are not. Both continue after the step. The deadline is fixed in the
// commit that reaches this step, not in the one that made the request, and is
// a cutoff: a result counts only if the store retains it before the deadline.
//
// A timeout settles nothing. If the call had been sent, its outcome is
// unknown: it may have taken effect, it may still do so, and nothing cancels
// it. Until the run has read its result, an identical request by the run is
// refused with the disposition "unresolved_duplicate". If the call had not
// been sent, it is withdrawn and never will be. Sent tells the two apart.
//
// The program may wait for the same request again. A withdrawn call then
// gives a result at once, with schema.ResultValid false and the disposition
// "withdrawn".
func AwaitWithin(effect, request string, d Expr, bindings map[string]string, onResult, onTimeout []Step) Step {
	return written(Step{kind: "await-within", declaration: effect, request: request, a: d, bindings: bindings, yes: onResult, no: onTimeout})
}

// Sent makes AwaitWithin store in variable, for onTimeout, whether the call
// had been sent when the deadline passed: true means that its outcome is
// unknown, false that it never happens.
func (s Step) Sent(variable string) Step {
	s.sent, s.hasSent = variable, true
	return s
}

// For is a duration literal for Sleep, ReceiveWithin and AwaitWithin. It must be a whole
// number of milliseconds between 0 and 3650 days.
func For(d time.Duration) Expr {
	e := Integer(d.Milliseconds())
	if d%time.Millisecond != 0 {
		e.invalid = fmt.Sprintf("duration %v is not a whole number of milliseconds", d)
	}
	return e
}

// Token stores in name a text of TokenBytes characters that is different for
// every step a store's runs commit. Send it with a question and require it in
// the answer with Matching. It is an identifier, not a secret.
func Token(name string) Step { return written(Step{kind: "token", destination: name}) }

// Matching restricts a Receive or ReceiveWithin to messages whose fields have
// the given values. Any other message stays pending and does not affect the
// wait or its deadline.
func (s Step) Matching(fields map[string]Expr) Step {
	s.matching = maps.Clone(fields)
	if s.matching == nil {
		s.matching = map[string]Expr{}
	}
	return s
}

// sleep fills in a receive that only its own timeout ends.
func (c *compiler) sleep(in *executor.Instruction, d executor.Operand) {
	c.startBeforeWait()
	pc := len(c.program.Code)
	in.Op, in.A = "receive", executor.Operand{}
	in.Match = &executor.Match{Kind: "timer", Provenance: "runtime-timer"}
	in.Within, in.Otherwise = &d, pc+1
	nothing, _ := schema.Record{}.Retain()
	c.records[pc] = schema.Record{}
	c.program.Author.Receives[pc] = nothing
}

// startBeforeWait puts an instruction in front of a wait that would otherwise
// be the first one, because only a commit can fix a deadline.
func (c *compiler) startBeforeWait() {
	if len(c.program.Code) == 0 {
		_ = c.append(executor.Instruction{Op: "jump", Target: 1}, "start")
	}
}

// waitWithin lowers a ReceiveWithin or AwaitWithin to the receive without a
// limit plus a duration, whose timeout continues at the code of onTimeout.
func (c *compiler) waitWithin(s Step, name string, scopes []map[string]string, depth int) error {
	c.startBeforeWait()
	pc := len(c.program.Code)
	receive := s
	receive.kind, receive.a = strings.TrimSuffix(s.kind, "-within"), Expr{}
	if err := c.step(receive, name); err != nil {
		return err
	}
	d := s.a.operand
	c.program.Code[pc].Within, c.program.Code[pc].Sent = &d, s.sent
	if err := c.expand(s.yes, name+"/"+map[string]string{"receive": "message", "await": "result"}[receive.kind], scopes, depth+1); err != nil {
		return err
	}
	jump := -1
	if c.reachesBoundary(pc+1, len(c.program.Code)) {
		jump = len(c.program.Code)
		if err := c.append(executor.Instruction{Op: "jump"}, name+"/join"); err != nil {
			return err
		}
	}
	c.program.Code[pc].Otherwise = len(c.program.Code)
	if err := c.expand(s.no, name+"/timeout", scopes, depth+1); err != nil {
		return err
	}
	if jump >= 0 {
		c.program.Code[jump].Target = len(c.program.Code)
	}
	return nil
}

// checkMatching refuses a program in which a late answer to one wait could end
// another: a port with a timed receive that is received on more than once, at
// two places or inside a loop, needs Matching on every receive.
func (c *compiler) checkMatching() error {
	type port struct{ kind, peer, obligation string }
	type use struct {
		sites, unmatched   int
		first              int // an unmatched receive, for the message
		timed, insideALoop bool
	}
	uses := map[port]*use{}
	code := c.program.Code
	loopEnd := 0
	for pc, in := range code {
		if in.Op == "foreach" {
			loopEnd = max(loopEnd, in.Otherwise)
		}
		if in.Op != "receive" || in.Match.Kind != "message" && in.Match.Kind != "input" {
			continue
		}
		key := port{in.Match.Kind, in.Match.Source.Literal.Text, in.Match.Obligation.Literal.Text}
		u := uses[key]
		if u == nil {
			u = &use{}
			uses[key] = u
		}
		u.sites++
		u.timed = u.timed || in.Within != nil
		u.insideALoop = u.insideALoop || pc < loopEnd
		if len(in.Where) == 0 {
			if u.unmatched == 0 {
				u.first = pc
			}
			u.unmatched++
		}
	}
	var refused []int
	for _, u := range uses {
		if u.timed && u.unmatched > 0 && (u.sites > 1 || u.insideALoop) {
			refused = append(refused, u.first)
		}
	}
	if len(refused) == 0 {
		return nil
	}
	return c.err(slices.Min(refused), "this port has a ReceiveWithin and is received on more than once, so a late answer to one wait could end another. Send a Token with each question and add Matching to every receive on the port")
}

// definitionHasTimers reports whether d uses timers at all, and whether it has
// a deadline on a call.
func definitionHasTimers(d Definition) (timers, calls bool, err error) {
	visits := 0
	var walk func([]Step, int) error
	walk = func(steps []Step, depth int) error {
		if depth > MaxNesting {
			return fmt.Errorf("nesting limit")
		}
		for _, s := range steps {
			visits++
			if visits > MaxInstructions*10 {
				return fmt.Errorf("author expansion limit")
			}
			calls = calls || s.kind == "await-within"
			timers = timers || calls || s.kind == "sleep" || s.kind == "receive-within" || s.kind == "token" || s.matching != nil
			for _, body := range [][]Step{s.yes, s.no} {
				if err := walk(body, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err = walk(d.Steps, 0)
	return timers, calls, err
}
