package executor

// Independent check of Phase 4F facts (rule F7). It recomputes every
// accepted admission's digest by rerunning the provisioning validator under
// the recorded version, and it rechecks F1, F3 and F5 for admissions and F4
// for every spawn over an edge the provisioned catalogue did not approve.
// The ceiling and eff computations here are written separately from
// templateRules, from the retained rows only.

import (
	"context"
	"encoding/json"
	"slices"
)

type replayTemplates struct {
	templates   map[string]compositionTemplate // every retained template
	provisioned map[string]bool
	roots       map[string]compositionRoot
	bindings    map[RunID]compositionBinding // member run -> its binding
	decls       map[string]InvocationDeclaration
}

func loadReplayTemplates(ctx context.Context, q queryer, l Limits) (*replayTemplates, error) {
	x := &replayTemplates{templates: map[string]compositionTemplate{}, provisioned: map[string]bool{}, roots: map[string]compositionRoot{}, bindings: map[RunID]compositionBinding{}, decls: map[string]InvocationDeclaration{}}
	var raw []byte
	if err := q.QueryRowContext(ctx, "SELECT descriptor FROM composition_profile WHERE singleton=1").Scan(&raw); err != nil {
		return nil, err
	}
	var c compositionProvision
	if err := decode(raw, &c); err != nil {
		return nil, err
	}
	for _, t := range c.Templates {
		x.provisioned[t.ID] = true
	}
	for _, r := range c.Roots {
		x.roots[r.ID] = r
	}
	rows, err := q.QueryContext(ctx, "SELECT id,descriptor FROM composition_templates")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		var t compositionTemplate
		if decode(raw, &t) != nil || t.ID != id || !sameJSON(raw, t) {
			rows.Close()
			return nil, corrupt("template row %s", id)
		}
		x.templates[id] = t
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	rows, err = q.QueryContext(ctx, "SELECT descriptor FROM composition_bindings")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			rows.Close()
			return nil, err
		}
		var b compositionBinding
		if decode(raw, &b) != nil {
			rows.Close()
			return nil, corrupt("binding encoding")
		}
		for _, m := range b.Members {
			x.bindings[m] = b
		}
	}
	if err = rows.Close(); err != nil {
		return nil, err
	}
	for _, b := range x.bindings {
		if _, ok := x.decls[b.OperationID]; ok {
			continue
		}
		intent, err := loadIntent(ctx, q, b.OperationID)
		if err != nil {
			return nil, err
		}
		state, err := loadRun(ctx, q, intent.Run)
		if err != nil {
			return nil, err
		}
		p, err := loadProgram(ctx, q, state.ProgramID, l)
		if err != nil {
			return nil, err
		}
		d, ok := InvocationDeclaration{}, false
		if p.Author != nil {
			d, ok = p.Author.Invocations[intent.Obligation]
		}
		if !ok {
			return nil, corrupt("spawn without declaration")
		}
		x.decls[b.OperationID] = d
	}
	return x, nil
}

// eff recomputes eff(T) by an explicit worklist over the retained graph.
func (x *replayTemplates) eff(id string) ([]string, error) {
	caps := map[string]bool{}
	seen := map[string]bool{}
	work := []string{id}
	for len(work) > 0 {
		next := work[len(work)-1]
		work = work[:len(work)-1]
		if seen[next] {
			continue
		}
		seen[next] = true
		t, ok := x.templates[next]
		if !ok {
			return nil, corrupt("eff over missing template %s", next)
		}
		for _, c := range t.Capabilities {
			caps[c] = true
		}
		work = append(work, t.Templates...)
	}
	out := []string{}
	for c := range caps {
		out = append(out, c)
	}
	slices.Sort(out)
	return out, nil
}

func (x *replayTemplates) provisionedEdge(b compositionBinding) bool {
	d := x.decls[b.OperationID]
	if d.Dynamic || d.TemplateID != b.TemplateID || !x.provisioned[b.TemplateID] {
		return false
	}
	parent, hasParent := x.bindings[b.Caller]
	if !hasParent {
		return slices.Contains(x.roots[b.RootID].Templates, b.TemplateID)
	}
	return x.provisioned[parent.TemplateID] && slices.Contains(x.templates[parent.TemplateID].Templates, b.TemplateID)
}

func (x *replayTemplates) ceiling(run RunID, root string) ([]string, error) {
	for steps := 0; steps <= len(x.bindings); steps++ {
		b, ok := x.bindings[run]
		if !ok {
			return x.roots[root].Capabilities, nil
		}
		if x.provisionedEdge(b) {
			return x.eff(b.TemplateID)
		}
		run = b.Caller
	}
	return nil, corrupt("cyclic binding chain")
}

func subset(a, b []string) bool {
	for _, v := range a {
		if !slices.Contains(b, v) {
			return false
		}
	}
	return true
}

// validateTemplateAdmissions is the F7 check for the template-admission formats.
func validateTemplateAdmissions(ctx context.Context, q queryer, l Limits) error {
	x, err := loadReplayTemplates(ctx, q, l)
	if err != nil {
		return err
	}
	admissions, err := readTemplateAdmissions(ctx, q)
	if err != nil {
		return err
	}
	type spent struct{ count, bytes int64 }
	budgets := map[string]spent{}
	admittedAt := map[[2]string]string{} // (root, template) -> first operation
	admittedIDs := map[string]bool{}
	for i, a := range admissions {
		if a.Decision != int64(i+1) || !knownTemplateValidator(a.Validator) {
			return corrupt("template admission order or validator")
		}
		intent, err := loadIntent(ctx, q, a.Operation)
		if err != nil {
			return err
		}
		if intent.Kind != "admission" || intent.Run != a.Admitter {
			return corrupt("template admission source")
		}
		root, err := compositionMembershipRoot(ctx, q, intent.Run)
		if err != nil {
			return err
		}
		r, ok := x.roots[root]
		if !ok || root != a.Root {
			return corrupt("template admission root")
		}
		var raw []byte
		if err = q.QueryRowContext(ctx, "SELECT descriptor FROM observations WHERE id=?", a.ObservationID).Scan(&raw); err != nil {
			return err
		}
		want, _ := json.Marshal(admissionObservation(a, intent.Intent))
		if string(raw) != string(want) {
			return corrupt("template admission observation")
		}
		state, err := loadRun(ctx, q, intent.Run)
		if err != nil {
			return err
		}
		p, err := loadProgram(ctx, q, state.ProgramID, l)
		if err != nil {
			return err
		}
		declared := p.Author != nil && slices.Contains(p.Author.Admissions, intent.Obligation) && validateAuthorIntent(p, intent.Intent) == nil
		used := budgets[root]
		t, artifacts, charged, bundleErr := decodeBundle(intent.Payload["template"].Text, l, a.Validator)
		var f3 bool
		childrenOK := bundleErr == nil
		if bundleErr == nil {
			for _, child := range t.Templates {
				if !x.provisioned[child] && admittedAt[[2]string{root, child}] == "" {
					childrenOK = false
				}
			}
			if childrenOK {
				eff := slices.Clone(t.Capabilities)
				for _, child := range t.Templates {
					ce, e := x.eff(child)
					if e != nil {
						return e
					}
					eff = append(eff, ce...)
				}
				ceiling, e := x.ceiling(intent.Run, root)
				if e != nil {
					return e
				}
				f3 = subset(eff, ceiling)
			}
		}
		switch a.Reason {
		case "accepted":
			switch {
			case !a.Accepted || !declared || bundleErr != nil || !childrenOK:
				return corrupt("accepted admission %s fails F1 or the validator", a.Operation)
			case t.ID != a.TemplateID || charged != a.Bytes:
				return corrupt("admission %s digest or charge", a.Operation)
			case !f3:
				return corrupt("accepted admission %s exceeds its ceiling (F3)", a.Operation)
			case used.count >= r.Limits.MaxAdmissions || charged > r.Limits.MaxAdmissionBytes-used.bytes:
				return corrupt("accepted admission %s exceeds the envelope (F5)", a.Operation)
			}
			stored, ok := x.templates[t.ID]
			if !ok || !sameValue(stored, t) {
				return corrupt("admitted template %s bytes", t.ID)
			}
			for _, art := range artifacts {
				var sem string
				var bytes []byte
				if err = q.QueryRowContext(ctx, "SELECT semantics,bytes FROM programs WHERE id=?", art.ID).Scan(&sem, &bytes); err != nil || sem != art.Semantics || string(bytes) != string(art.Bytes) {
					return corrupt("admitted program %s not retained", art.ID)
				}
			}
			budgets[root] = spent{used.count + 1, used.bytes + charged}
			key := [2]string{root, t.ID}
			if admittedAt[key] == "" {
				admittedAt[key] = a.Operation
			}
			admittedIDs[t.ID] = true
		case "declaration_denied":
			if declared {
				return corrupt("refused admission %s was declared", a.Operation)
			}
		case "admission_limit":
			if used.count < r.Limits.MaxAdmissions {
				return corrupt("admission %s refused within its count", a.Operation)
			}
		case "template_invalid":
			if bundleErr == nil {
				return corrupt("admission %s refused a valid template", a.Operation)
			}
		case "child_missing":
			if bundleErr != nil || childrenOK {
				return corrupt("admission %s refused with its children present", a.Operation)
			}
		case "admission_bytes_limit":
			if bundleErr != nil || charged <= r.Limits.MaxAdmissionBytes-used.bytes {
				return corrupt("admission %s refused within its bytes", a.Operation)
			}
		case "authority_denied":
			if bundleErr != nil || !childrenOK || f3 {
				return corrupt("admission %s refused within its ceiling", a.Operation)
			}
		case "source_closed", "scope_closed":
			// Not re-derived here: the composition prefix replay covers the
			// run's state, and a refusal grants nothing.
		default:
			return corrupt("unknown admission reason %q", a.Reason)
		}
		if a.Reason != "accepted" && (a.Accepted || a.TemplateID != "" || a.Bytes != 0) {
			return corrupt("refused admission %s retains a template or charge", a.Operation)
		}
	}
	// admitted_templates holds exactly the first accepted admission per root.
	rows, err := q.QueryContext(ctx, "SELECT root_id,template_id,operation_id FROM admitted_templates")
	if err != nil {
		return err
	}
	n := 0
	for rows.Next() {
		var root, id, op string
		if err = rows.Scan(&root, &id, &op); err != nil {
			rows.Close()
			return err
		}
		if admittedAt[[2]string{root, id}] != op {
			rows.Close()
			return corrupt("admitted template row %s", id)
		}
		n++
	}
	if err = rows.Close(); err != nil {
		return err
	}
	if n != len(admittedAt) {
		return corrupt("missing admitted template row")
	}
	for id := range x.templates {
		if !x.provisioned[id] && !admittedIDs[id] {
			return corrupt("template %s is neither provisioned nor admitted", id)
		}
	}
	// F4 at every spawn over an edge the catalogue did not approve.
	for _, b := range x.bindings {
		if x.provisionedEdge(b) {
			continue
		}
		if !x.provisioned[b.TemplateID] && admittedAt[[2]string{b.RootID, b.TemplateID}] == "" {
			return corrupt("spawn of template %s not visible under its root (F6)", b.TemplateID)
		}
		eff, err := x.eff(b.TemplateID)
		if err != nil {
			return err
		}
		ceiling, err := x.ceiling(b.Caller, b.RootID)
		if err != nil {
			return err
		}
		if !subset(eff, ceiling) {
			return corrupt("spawn %s exceeds its caller's ceiling (F4)", b.OperationID)
		}
	}
	return nil
}

func sameValue(a, b any) bool {
	x, e1 := json.Marshal(a)
	y, e2 := json.Marshal(b)
	return e1 == nil && e2 == nil && string(x) == string(y)
}
