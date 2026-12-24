package author

import (
	"fmt"
	"maps"
	"slices"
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

// For is a duration literal for Sleep and ReceiveWithin. It must be a whole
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

// receiveWithin lowers to a receive with a duration, whose timeout continues
// at the code of onTimeout.
func (c *compiler) receiveWithin(s Step, name string, scopes []map[string]string, depth int) error {
	c.startBeforeWait()
	pc := len(c.program.Code)
	receive := s
	receive.kind, receive.a = "receive", Expr{}
	if err := c.step(receive, name); err != nil {
		return err
	}
	d := s.a.operand
	c.program.Code[pc].Within = &d
	if err := c.expand(s.yes, name+"/message", scopes, depth+1); err != nil {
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

func definitionHasTimers(d Definition) (bool, error) {
	visits := 0
	var walk func([]Step, int) (bool, error)
	walk = func(steps []Step, depth int) (bool, error) {
		if depth > MaxNesting {
			return false, fmt.Errorf("nesting limit")
		}
		for _, s := range steps {
			visits++
			if visits > MaxInstructions*10 {
				return false, fmt.Errorf("author expansion limit")
			}
			if s.kind == "sleep" || s.kind == "receive-within" || s.kind == "token" || s.matching != nil {
				return true, nil
			}
			for _, body := range [][]Step{s.yes, s.no} {
				found, err := walk(body, depth+1)
				if err != nil || found {
					return found, err
				}
			}
		}
		return false, nil
	}
	return walk(d.Steps, 0)
}
