package executor

import "slices"

// The execution view of Phase 4F (formats 57-60). validateTemplateAdmissions
// has already rechecked every admission (F1, F3, F5, F7) and every accepted
// spawn over an edge the provisioned catalogue did not approve (F4). Here the
// effect-order cut re-derives each invocation decision, accepted or refused,
// from the retained graph and the admissions committed before it, in memory.
// This mirrors templateRules.spawnRule, which reads the live store.

// admittedBefore reports an accepted admission of template, under root or
// under any root when root is empty, committed before composition fact order.
func (b *inspectionBuilder) admittedBefore(root, template string, order int64) bool {
	for _, a := range b.admissions {
		if a.Accepted && a.TemplateID == template && (root == "" || a.Root == root) && a.AfterFact < order {
			return true
		}
	}
	return false
}

// spawnRule re-derives the F4/F6 decision for invocation intent i of a run
// executing program, decided at fact order. It returns "accepted" or the
// refusal reason the runtime would have recorded.
func (b *inspectionBuilder) spawnRule(i Intent, program Program, root compositionRoot, t compositionTemplate, order int64) (string, error) {
	g := b.spawnGraph
	if program.Author == nil {
		return "", corrupt("invocation source without declarations")
	}
	declaration, ok := program.Author.Invocations[i.Obligation]
	if !ok {
		return "", corrupt("invocation without declaration")
	}
	parent, hasParent := g.bindings[i.Run]
	provisionedEdge := !declaration.Dynamic && declaration.TemplateID == t.ID && g.provisioned[t.ID]
	if provisionedEdge {
		if hasParent {
			provisionedEdge = g.provisioned[parent.TemplateID] && slices.Contains(g.templates[parent.TemplateID].Templates, t.ID)
		} else {
			provisionedEdge = slices.Contains(root.Templates, t.ID)
		}
	}
	if provisionedEdge {
		for _, c := range t.Capabilities {
			if !slices.Contains(root.Capabilities, c) {
				return "capability_denied", nil
			}
		}
		return "accepted", nil
	}
	// F6: visible if provisioned or admitted under this root before order.
	if !g.provisioned[t.ID] && !b.admittedBefore(root.ID, t.ID, order) {
		return "template_denied", nil
	}
	if !declaration.Dynamic {
		// A static declaration still needs the parent's or the root's listing.
		if hasParent {
			if !slices.Contains(g.templates[parent.TemplateID].Templates, t.ID) {
				return "template_denied", nil
			}
		} else if !slices.Contains(root.Templates, t.ID) && !b.admittedBefore(root.ID, t.ID, order) {
			return "template_denied", nil
		}
	} else {
		member, ok := t.Members[t.EntryMember]
		if !ok {
			return "", corrupt("template entry member")
		}
		entry, ok := b.programs[member.ProgramID]
		if !ok || entry.Author == nil {
			return "", corrupt("template entry program")
		}
		port := entry.Author.Ports[t.EntryPort]
		if declaration.Input.ID != port.Receive.ID || declaration.Output.ID != port.Send.ID {
			return "schema_invalid", nil
		}
	}
	// F4: eff(T) within the spawning run's ceiling.
	eff, err := g.eff(t.ID)
	if err != nil {
		return "", err
	}
	ceiling, err := g.ceiling(i.Run, root.ID)
	if err != nil {
		return "", err
	}
	if !subset(eff, ceiling) {
		return "authority_denied", nil
	}
	return "accepted", nil
}
