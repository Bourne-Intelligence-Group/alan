package executor

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

// MissingAdapter is one effect that an open run can still request and that no
// registered adapter serves.
type MissingAdapter struct {
	Capability, Effect string
	// Run is the run that can request the effect, or whose sub-agent can.
	Run RunID
	// Registered reports that the capability has an adapter, made by
	// effects.Func, which has no function for this effect.
	Registered bool
}

// MissingAdaptersError reports the adapters that RunOptions.RequireAdapters
// found missing. It matches ErrCapabilityUnavailable. The Run that returned it
// sent nothing after finding them missing.
type MissingAdaptersError struct {
	// Missing is in order of capability, effect and run.
	Missing []MissingAdapter
}

func (e *MissingAdaptersError) Error() string {
	var parts []string
	for _, m := range e.Missing {
		part := fmt.Sprintf("no adapter %q for effect %q", m.Capability, m.Effect)
		if m.Registered {
			part = fmt.Sprintf("adapter %q has no function for effect %q", m.Capability, m.Effect)
		}
		if !slices.Contains(parts, part) {
			parts = append(parts, part)
		}
	}
	return ErrCapabilityUnavailable.Error() + ": " + strings.Join(parts, "; ")
}

// Is matches ErrCapabilityUnavailable.
func (e *MissingAdaptersError) Is(target error) bool { return target == ErrCapabilityUnavailable }

// Successors lists the instructions that can follow the one at pc. It ignores
// values, so a branch always has two.
func Successors(p Program, pc int) []int {
	in := p.Code[pc]
	switch {
	case in.Op == "end":
		return nil
	case in.Op == "branch":
		return []int{in.Target, in.Otherwise}
	case in.Op == "jump":
		return []int{in.Target}
	case in.Op == "loop":
		return []int{in.Target + 1}
	case in.Op == "next":
		return []int{pc + 1, p.Code[in.Target].Otherwise}
	case in.Op == "receive" && in.Match.Kind == "timer":
		return []int{in.Otherwise}
	case in.Within != nil:
		return []int{pc + 1, in.Otherwise}
	}
	return []int{pc + 1}
}

// serves reports whether a registered adapter can serve an effect, without
// calling Prepare or Execute. Only an effects.Func adapter says which effects
// it has. Any other adapter counts as serving all of its capability's.
func serves(registry map[string]effects.Adapter, capability, effect string) (registered, ok bool) {
	a := registry[capability]
	if a == nil {
		return false, false
	}
	if f, lists := a.(interface{ HasEffect(string) bool }); lists {
		return true, f.HasEffect(effect)
	}
	return true, true
}

// dispatchable reports whether an adapter intent has no attempt yet, so that
// delivering it needs an adapter.
func dispatchable(ctx context.Context, q queryer, intent string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM adapter_attempts WHERE intent_id=?", intent).Scan(&n)
	return n == 0, err
}

// preflight finds the effects that the store's open runs can still request
// and that the registry does not serve. It reads retained state only and calls
// no adapter.
//
// An effect counts when it is already requested and not attempted, or when a
// step that requests it can be reached from where a run is now. So a declared
// effect that no remaining step requests does not count. The sub-agents that a
// reachable step can start count from their first step: those of a template
// fixed in the program, and for a dynamic invocation those the run's root has
// admitted so far. So does a worker that a reachable step can retry.
//
// It is called before next is dispatched. When next was already attempted and
// will not be sent, preflight checks nothing and reports false.
func (s *Store) preflight(ctx context.Context, registry map[string]effects.Adapter, next pendingDelivery, pending []pendingDelivery) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false, sql.ErrConnDone
	}
	if next.kind == "adapter" {
		if open, err := dispatchable(ctx, s.conn, next.intent); err != nil || !open {
			return false, err
		}
	}
	missing := map[MissingAdapter]bool{}
	need := func(capability, effect string, run RunID) {
		if registered, ok := serves(registry, capability, effect); !ok {
			missing[MissingAdapter{capability, effect, run, registered}] = true
		}
	}
	for _, d := range pending {
		if d.kind != "adapter" {
			continue
		}
		open, err := dispatchable(ctx, s.conn, d.intent)
		if err != nil {
			return false, err
		}
		if open {
			intent, err := loadIntent(ctx, s.conn, d.intent)
			if err != nil {
				return false, err
			}
			need(intent.Target, intent.Obligation, intent.Run)
		}
	}
	programs := map[string]Program{}
	program := func(id string) (Program, error) {
		p, ok := programs[id]
		if ok {
			return p, nil
		}
		p, err := loadProgram(ctx, s.conn, id, s.limits)
		if err == nil {
			programs[id] = p
		}
		return p, err
	}
	ids, err := readRunIDs(ctx, s.conn)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		run, err := loadRun(ctx, s.conn, id)
		if err != nil {
			return false, err
		}
		subject, err := loadSubject(ctx, s.conn, id.Subject)
		if err != nil {
			return false, err
		}
		if run.Projection.Status != "open" || subject.Retired || subject.Generation != id.Generation {
			continue
		}
		type place struct {
			program string
			pc      int
		}
		todo := []place{{run.ProgramID, run.Projection.PC}}
		seen := map[place]bool{}
		template := func(id string) error {
			t, err := loadCompositionTemplate(ctx, s.conn, id)
			if errors.Is(err, sql.ErrNoRows) {
				return nil // the invocation will be refused
			}
			for _, name := range slices.Sorted(maps.Keys(t.Members)) {
				todo = append(todo, place{t.Members[name].ProgramID, 0})
			}
			return err
		}
		for len(todo) > 0 {
			at := todo[len(todo)-1]
			todo = todo[:len(todo)-1]
			p, err := program(at.program)
			if err != nil {
				return false, err
			}
			if seen[at] || at.pc < 0 || at.pc >= len(p.Code) {
				continue
			}
			seen[at] = true
			for _, pc := range Successors(p, at.pc) {
				todo = append(todo, place{at.program, pc})
			}
			e := p.Code[at.pc].Effect
			if e == nil {
				continue
			}
			switch {
			case e.Kind == "adapter" && e.Target.Literal != nil && e.Obligation.Literal != nil:
				need(e.Target.Literal.Text, e.Obligation.Literal.Text, id)
			case e.Kind == "invocation" && e.Target.Literal != nil:
				if err = template(e.Target.Literal.Text); err != nil {
					return false, err
				}
			case e.Kind == "invocation" && s.templateAdmission:
				admitted, err := s.admittedTemplates(ctx, id)
				if err != nil {
					return false, err
				}
				for _, t := range admitted {
					if err = template(t); err != nil {
						return false, err
					}
				}
			case e.Kind == "lifecycle" && e.Target.Literal != nil && e.Payload["operation"].Literal != nil && e.Payload["operation"].Literal.Text == "Retry":
				worker, err := loadSubject(ctx, s.conn, e.Target.Literal.Text)
				if errors.Is(err, sql.ErrNoRows) {
					continue // the retry will be refused
				}
				if err != nil {
					return false, err
				}
				state, err := loadRun(ctx, s.conn, RunID{Subject: e.Target.Literal.Text, Generation: worker.Generation})
				if err != nil {
					return false, err
				}
				todo = append(todo, place{state.ProgramID, 0})
			}
		}
	}
	if len(missing) == 0 {
		return true, nil
	}
	return false, &MissingAdaptersError{slices.SortedFunc(maps.Keys(missing), func(a, b MissingAdapter) int {
		return cmp.Or(cmp.Compare(a.Capability, b.Capability), cmp.Compare(a.Effect, b.Effect),
			cmp.Compare(a.Run.Subject, b.Run.Subject), cmp.Compare(a.Run.Generation, b.Run.Generation))
	})}
}

// admittedTemplates lists the templates admitted at run time under a run's
// root.
func (s *Store) admittedTemplates(ctx context.Context, run RunID) ([]string, error) {
	root, err := compositionRootFor(ctx, s.conn, run)
	if err != nil {
		return nil, err
	}
	rows, err := s.conn.QueryContext(ctx, "SELECT template_id FROM admitted_templates WHERE root_id=? ORDER BY template_id", root.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}
