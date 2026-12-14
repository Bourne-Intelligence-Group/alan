package executor

// Phase 4F: admission of templates that did not exist at provisioning
// (docs/foundational/phase4f/00-contract.md, rules F1-F7).
//
// Only the template-admission formats (57-60) hold admissions. A run whose program declares an
// admission obligation (F1) emits an "admission" intent carrying a template
// bundle. AdmitTemplate validates the bundle with the same validator as
// provisioning, names the template by the digest of its canonical bytes
// (F2), checks that its transitive capabilities are within the admitting
// run's ceiling (F3), charges the root envelope's admission dimension (F5)
// and makes the template visible to the runs under that root only (F6). It
// retains the template's canonical bytes and its member programs (F7). A
// spawn of an admitted template, or any spawn over an edge that the
// provisioned catalogue did not approve, is checked against the spawning
// run's ceiling (F4) in AdmitInvocation.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

const (
	// templateValidatorVersion names the static validator a new admission
	// runs. An admission records it, and replay checks the admission under
	// the version it recorded (v1 or v2; see template_bundle_strict.go).
	templateValidatorVersion = templateValidatorV2
)

const templateAdmissionDDL = `
CREATE TABLE template_admissions(operation_id TEXT PRIMARY KEY REFERENCES intents(id), root_id TEXT NOT NULL REFERENCES composition_roots(id), decision INTEGER NOT NULL UNIQUE CHECK(decision>0), descriptor BLOB NOT NULL, observation_id TEXT NOT NULL UNIQUE REFERENCES observations(id));
CREATE TABLE admitted_templates(root_id TEXT NOT NULL REFERENCES composition_roots(id), template_id TEXT NOT NULL REFERENCES composition_templates(id), operation_id TEXT NOT NULL UNIQUE REFERENCES template_admissions(operation_id), PRIMARY KEY(root_id,template_id));
`

var templateAdmissionTables = []string{"template_admissions", "admitted_templates"}

// TemplateBundle is the payload of an admission intent: one template
// descriptor and the artifacts of its member programs. Its ID may be empty;
// the admission computes it.
type TemplateBundle struct {
	Template TemplateDescriptor
	Programs []Artifact
}

// TemplateAdmission is the retained admission fact.
type TemplateAdmission struct {
	Operation, Root string
	Admitter        RunID
	Accepted        bool
	Reason          string
	TemplateID      string `json:",omitempty"`
	// Bytes is what the admission charged: the template's canonical bytes
	// and every member program's bytes. Zero when refused.
	Bytes         int64
	Validator     string
	Decision      int64
	ObservationID string
	// AfterFact is the last composition fact order when the admission
	// committed. A spawn decided at a later fact can see the template.
	AfterFact int64
}

func templateAdmissionIn(ctx context.Context, q queryer) (bool, error) {
	stored, err := storedSchemaNumber(ctx, q)
	return isTemplateAdmissionFormat(stored), err
}

// programUsesAdmission reports a program that only the template-admission
// formats accept.
func programUsesAdmission(p Program) bool {
	if p.Author == nil {
		return false
	}
	if len(p.Author.Admissions) > 0 {
		return true
	}
	for _, d := range p.Author.Invocations {
		if d.Dynamic {
			return true
		}
	}
	return false
}

func templateAdmissionObservationID(operation string) string {
	return compositionIdentity("alan/template-admission-observation/v1", operation)
}

// admissionObservation is the decision delivered to the admitting run.
func admissionObservation(a TemplateAdmission, intent Intent) Observation {
	return Observation{ID: templateAdmissionObservationID(a.Operation), Run: a.Admitter, Kind: "admission", Provenance: "runtime-admission", Source: AdmissionTarget, SourceGeneration: 1, Obligation: intent.Obligation, Operation: a.Operation,
		Payload: map[string]Value{"accepted": Value{Kind: "bool", Flag: a.Accepted}, "reason": Text(a.Reason), "template": Text(a.TemplateID)}}
}

// provisionedTemplates decodes the retained profile's template catalogue.
func provisionedTemplates(ctx context.Context, q queryer) (map[string]compositionTemplate, error) {
	var raw []byte
	if err := q.QueryRowContext(ctx, "SELECT descriptor FROM composition_profile WHERE singleton=1").Scan(&raw); err != nil {
		return nil, err
	}
	var c compositionProvision
	if err := decode(raw, &c); err != nil {
		return nil, err
	}
	out := map[string]compositionTemplate{}
	for _, t := range c.Templates {
		out[t.ID] = t
	}
	return out, nil
}

func admittedUnder(ctx context.Context, q queryer, root, template string) (bool, error) {
	return admittedAsOf(ctx, q, root, template, 0)
}

// admittedAsOf reports whether template was admitted, under root or under
// any root when root is empty, before composition fact asOf (0: now).
func admittedAsOf(ctx context.Context, q queryer, root, template string, asOf int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM admitted_templates a JOIN template_admissions t ON a.operation_id=t.operation_id WHERE (?='' OR a.root_id=?) AND a.template_id=? AND (?=0 OR json_extract(t.descriptor,'$.AfterFact')<?)", root, root, template, asOf, asOf).Scan(&n)
	return n > 0, err
}

// templateEff is eff(T): T's capabilities and, transitively, those of every
// template it lists as a child. Content addressing makes the graph acyclic;
// a cycle in retained data is corruption.
func templateEff(ctx context.Context, q queryer, id string, memo map[string][]string) ([]string, error) {
	if out, ok := memo[id]; ok {
		if out == nil {
			return nil, corrupt("cyclic template graph at %s", id)
		}
		return out, nil
	}
	memo[id] = nil
	t, err := loadCompositionTemplate(ctx, q, id)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, c := range t.Capabilities {
		set[c] = true
	}
	for _, child := range t.Templates {
		eff, err := templateEff(ctx, q, child, memo)
		if err != nil {
			return nil, err
		}
		for _, c := range eff {
			set[c] = true
		}
	}
	out := make([]string, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	slices.Sort(out)
	memo[id] = out
	return out, nil
}

func within(caps, ceiling []string) bool {
	for _, c := range caps {
		if !slices.Contains(ceiling, c) {
			return false
		}
	}
	return true
}

// templateRules holds what the Phase 4F spawn and admission rules read.
type templateRules struct {
	ctx         context.Context
	q           queryer
	root        compositionRoot
	provisioned map[string]compositionTemplate
	memo        map[string][]string
	// asOf is the composition fact order a replayed decision was made at,
	// so that a later admission is not visible to it. Zero means now.
	asOf int64
}

func newTemplateRules(ctx context.Context, q queryer, root compositionRoot) (*templateRules, error) {
	prov, err := provisionedTemplates(ctx, q)
	if err != nil {
		return nil, err
	}
	return &templateRules{ctx: ctx, q: q, root: root, provisioned: prov, memo: map[string][]string{}}, nil
}

// provisionedEdge reports a spawn that the provisioned catalogue approved: a
// static declaration, from a root run or a run of a provisioned template, of a
// provisioned template that the root or the parent template lists.
func (r *templateRules) provisionedEdge(parent *compositionBinding, declaration InvocationDeclaration, target string) bool {
	if declaration.Dynamic || declaration.TemplateID != target {
		return false
	}
	if _, ok := r.provisioned[target]; !ok {
		return false
	}
	if parent == nil {
		return slices.Contains(r.root.Templates, target)
	}
	pt, ok := r.provisioned[parent.TemplateID]
	return ok && slices.Contains(pt.Templates, target)
}

// ceiling is the capabilities a run may cause to be used: the root's for a
// root run, eff of its template for a run started over a provisioned edge,
// and the spawning run's ceiling otherwise.
func (r *templateRules) ceiling(run RunID) ([]string, error) {
	for depth := 0; ; depth++ {
		if depth > 1<<16 {
			return nil, corrupt("binding chain too long")
		}
		b, _, err := loadCompositionBinding(r.ctx, r.q, run)
		if errors.Is(err, sql.ErrNoRows) {
			return r.root.Capabilities, nil
		}
		if err != nil {
			return nil, err
		}
		var parent *compositionBinding
		if pb, _, e := loadCompositionBinding(r.ctx, r.q, b.Caller); e == nil {
			parent = &pb
		} else if !errors.Is(e, sql.ErrNoRows) {
			return nil, e
		}
		declaration, err := spawnDeclaration(r.ctx, r.q, b.OperationID)
		if err != nil {
			return nil, err
		}
		if r.provisionedEdge(parent, declaration, b.TemplateID) {
			return templateEff(r.ctx, r.q, b.TemplateID, r.memo)
		}
		run = b.Caller
	}
}

// spawnDeclaration returns the declaration an invocation intent used.
func spawnDeclaration(ctx context.Context, q queryer, operation string) (InvocationDeclaration, error) {
	intent, err := loadIntent(ctx, q, operation)
	if err != nil {
		return InvocationDeclaration{}, err
	}
	state, err := loadRun(ctx, q, intent.Run)
	if err != nil {
		return InvocationDeclaration{}, err
	}
	p, err := loadProgram(ctx, q, state.ProgramID, Limits{MaxProgramBytes: 1 << 30})
	if err != nil {
		return InvocationDeclaration{}, err
	}
	if p.Author == nil {
		return InvocationDeclaration{}, corrupt("invocation source without declarations")
	}
	d, ok := p.Author.Invocations[intent.Obligation]
	if !ok {
		return d, corrupt("invocation without declaration")
	}
	return d, nil
}

// spawnRule is the Phase 4F rule in place of today's catalogue and
// capability checks, for the template-admission formats. It returns "accepted" or a
// refusal reason.
func (r *templateRules) spawnRule(caller RunID, parent *compositionBinding, declaration InvocationDeclaration, t compositionTemplate) (string, error) {
	if r.provisionedEdge(parent, declaration, t.ID) {
		for _, c := range t.Capabilities {
			if !slices.Contains(r.root.Capabilities, c) {
				return "capability_denied", nil
			}
		}
		return "accepted", nil
	}
	// F6: a template is visible if provisioned or admitted under this root.
	if _, ok := r.provisioned[t.ID]; !ok {
		visible, err := admittedAsOf(r.ctx, r.q, r.root.ID, t.ID, r.asOf)
		if err != nil {
			return "", err
		}
		if !visible {
			return "template_denied", nil
		}
	}
	// A static declaration still needs the parent's or the root's listing.
	if !declaration.Dynamic {
		if parent != nil {
			pt, err := loadCompositionTemplate(r.ctx, r.q, parent.TemplateID)
			if err != nil {
				return "", err
			}
			if !slices.Contains(pt.Templates, t.ID) {
				return "template_denied", nil
			}
		} else if !slices.Contains(r.root.Templates, t.ID) {
			if ok, err := admittedAsOf(r.ctx, r.q, r.root.ID, t.ID, r.asOf); err != nil || !ok {
				return "template_denied", err
			}
		}
	} else {
		entry, err := loadProgram(r.ctx, r.q, t.Members[t.EntryMember].ProgramID, Limits{MaxProgramBytes: 1 << 30})
		if err != nil {
			return "", err
		}
		port := entry.Author.Ports[t.EntryPort]
		if declaration.Input.ID != port.Receive.ID || declaration.Output.ID != port.Send.ID {
			return "schema_invalid", nil
		}
	}
	// F4: eff(T) within the spawning run's ceiling.
	eff, err := templateEff(r.ctx, r.q, t.ID, r.memo)
	if err != nil {
		return "", err
	}
	ceiling, err := r.ceiling(caller)
	if err != nil {
		return "", err
	}
	if !within(eff, ceiling) {
		return "authority_denied", nil
	}
	return "accepted", nil
}

// admissionSpent sums the accepted admissions charged to a root.
func admissionSpent(ctx context.Context, q queryer, root string) (count, bytes int64, err error) {
	err = q.QueryRowContext(ctx, "SELECT count(*),coalesce(sum(json_extract(descriptor,'$.Bytes')),0) FROM template_admissions WHERE root_id=? AND json_extract(descriptor,'$.Accepted')", root).Scan(&count, &bytes)
	return count, bytes, err
}

// decodeBundle validates an admission payload with the provisioning
// validator and returns the retained template and the bytes it would charge.
// Under validator v2 the text must also read literally as what it decoded
// into (strictBundleText).
func decodeBundle(raw string, l Limits, validator string) (compositionTemplate, []Artifact, int64, error) {
	var b TemplateBundle
	if err := decode([]byte(raw), &b); err != nil {
		return compositionTemplate{}, nil, 0, err
	}
	switch validator {
	case templateValidatorV1:
	case templateValidatorV2:
		if err := strictBundleText([]byte(raw), b); err != nil {
			return compositionTemplate{}, nil, 0, err
		}
	default:
		return compositionTemplate{}, nil, 0, ErrVersion
	}
	programs := map[string]Program{}
	charged := int64(0)
	for _, a := range b.Programs {
		var p Program
		if err := decode(a.Bytes, &p); err != nil {
			return compositionTemplate{}, nil, 0, err
		}
		enc, id, err := EncodeProgram(p)
		if err != nil {
			return compositionTemplate{}, nil, 0, err
		}
		if id != a.ID || p.Semantics != a.Semantics || string(enc) != string(a.Bytes) || programs[id].Semantics != "" {
			return compositionTemplate{}, nil, 0, ErrCorrupt
		}
		programs[id] = p
		charged += int64(len(a.Bytes))
	}
	t, err := retainTemplate(b.Template, l, func(id string) (Program, error) {
		p, ok := programs[id]
		if !ok {
			return p, fmt.Errorf("missing template artifact")
		}
		return p, nil
	})
	if err != nil {
		return t, nil, 0, err
	}
	if len(programs) != len(uniqueMemberPrograms(t)) {
		return t, nil, 0, fmt.Errorf("bundle carries programs outside the template")
	}
	raw2, err := json.Marshal(t)
	if err != nil {
		return t, nil, 0, err
	}
	return t, b.Programs, charged + int64(len(raw2)), nil
}

func uniqueMemberPrograms(t compositionTemplate) map[string]bool {
	out := map[string]bool{}
	for _, m := range t.Members {
		out[m.ProgramID] = true
	}
	return out
}

// checkAdmittedChildren checks that every child exists (provisioned or
// admitted under the root) and that every member's invocation declarations
// match their child's public boundary.
func checkAdmittedChildren(ctx context.Context, q queryer, root string, t compositionTemplate, artifacts []Artifact, provisioned map[string]compositionTemplate, l Limits) (bool, error) {
	lookup := func(id string) (compositionTemplate, bool) {
		if !slices.Contains(t.Templates, id) {
			return compositionTemplate{}, false
		}
		if pt, ok := provisioned[id]; ok {
			return pt, true
		}
		ok, err := admittedUnder(ctx, q, root, id)
		if err != nil || !ok {
			return compositionTemplate{}, false
		}
		at, err := loadCompositionTemplate(ctx, q, id)
		return at, err == nil
	}
	children := map[string]compositionTemplate{}
	for _, child := range t.Templates {
		ct, ok := lookup(child)
		if !ok {
			return false, nil
		}
		children[child] = ct
	}
	load := func(id string) (Program, error) { return loadProgram(ctx, q, id, l) }
	for _, a := range artifacts {
		var p Program
		if err := decode(a.Bytes, &p); err != nil {
			return false, err
		}
		if err := validateInvocationDeclarations(p, t.Templates, children, load); err != nil {
			return false, nil
		}
	}
	return true, nil
}

// AdmitTemplate decides one admission intent. It is idempotent: a decided
// admission returns its retained fact.
func (s *Store) AdmitTemplate(ctx context.Context, operation string) (TemplateAdmission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return TemplateAdmission{}, sql.ErrConnDone
	}
	if !s.templateAdmission {
		return TemplateAdmission{}, ErrVersion
	}
	tx, err := beginOwnedTx(ctx, s.conn)
	if err != nil {
		return TemplateAdmission{}, err
	}
	defer tx.Rollback()
	if old, e := loadTemplateAdmission(ctx, tx, operation); e == nil {
		return old, nil
	} else if !errors.Is(e, sql.ErrNoRows) {
		return old, e
	}
	intent, err := loadIntent(ctx, tx, operation)
	if err != nil {
		return TemplateAdmission{}, err
	}
	if intent.Kind != "admission" {
		return TemplateAdmission{}, fmt.Errorf("not an admission intent")
	}
	root, err := compositionRootFor(ctx, tx, intent.Run)
	if err != nil {
		return TemplateAdmission{}, err
	}
	a := TemplateAdmission{Operation: operation, Root: root.ID, Admitter: intent.Run, Reason: "accepted", Validator: templateValidatorVersion}
	source, err := loadRun(ctx, tx, intent.Run)
	if err != nil {
		return a, err
	}
	program, err := loadProgram(ctx, tx, source.ProgramID, s.limits)
	if err != nil {
		return a, err
	}
	closed, err := compositionScopeClosed(ctx, tx, intent.Run)
	if err != nil {
		return a, err
	}
	rules, err := newTemplateRules(ctx, tx, root)
	if err != nil {
		return a, err
	}
	count, spent, err := admissionSpent(ctx, tx, root.ID)
	if err != nil {
		return a, err
	}
	var t compositionTemplate
	var artifacts []Artifact
	switch {
	case source.Projection.Status != "open" || source.Revision != intent.revision:
		a.Reason = "source_closed"
	case closed:
		a.Reason = "scope_closed"
	case program.Author == nil || !slices.Contains(program.Author.Admissions, intent.Obligation) || validateAuthorIntent(program, intent.Intent) != nil:
		a.Reason = "declaration_denied"
	case count >= root.Limits.MaxAdmissions:
		a.Reason = "admission_limit"
	}
	if a.Reason == "accepted" {
		var charged int64
		t, artifacts, charged, err = decodeBundle(intent.Payload["template"].Text, s.limits, a.Validator)
		if err != nil {
			a.Reason = "template_invalid"
		} else if ok, e := checkAdmittedChildren(ctx, tx, root.ID, t, artifacts, rules.provisioned, s.limits); e != nil {
			return a, e
		} else if !ok {
			a.Reason = "child_missing"
		} else if charged > root.Limits.MaxAdmissionBytes-spent {
			a.Reason = "admission_bytes_limit"
		} else {
			a.Bytes = charged
		}
	}
	if a.Reason == "accepted" {
		// F3: eff(T) within the admitting run's ceiling. eff reads the
		// children, which exist; T itself is not stored yet.
		eff := slices.Clone(t.Capabilities)
		for _, child := range t.Templates {
			ce, e := templateEff(ctx, tx, child, rules.memo)
			if e != nil {
				return a, e
			}
			eff = append(eff, ce...)
		}
		ceiling, e := rules.ceiling(intent.Run)
		if e != nil {
			return a, e
		}
		if !within(eff, ceiling) {
			a.Reason = "authority_denied"
		}
	}
	a.Accepted = a.Reason == "accepted"
	if !a.Accepted {
		a.Bytes = 0
	} else {
		a.TemplateID = t.ID
	}
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(decision),0)+1 FROM template_admissions").Scan(&a.Decision); err != nil {
		return a, err
	}
	if err = tx.QueryRowContext(ctx, "SELECT coalesce(max(decision_order),0) FROM composition_facts").Scan(&a.AfterFact); err != nil {
		return a, err
	}
	observation := admissionObservation(a, intent.Intent)
	a.ObservationID = observation.ID
	if a.Accepted {
		for _, art := range artifacts {
			if err = insertArtifact(ctx, tx, art, s.limits); err != nil {
				return a, err
			}
		}
		traw, e := json.Marshal(t)
		if e != nil {
			return a, e
		}
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO composition_templates VALUES(?,?)", t.ID, traw); err != nil {
			return a, err
		}
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return a, err
	}
	if err = insertObservation(ctx, tx, observation, s.limits); err != nil {
		return a, err
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO template_admissions VALUES(?,?,?,?,?)", operation, root.ID, a.Decision, raw, observation.ID); err != nil {
		return a, err
	}
	if a.Accepted {
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO admitted_templates VALUES(?,?,?)", root.ID, t.ID, operation); err != nil {
			return a, err
		}
	}
	if err = s.commitOwnedTx(ctx, tx); err != nil {
		return a, err
	}
	return a, boundary.Reached(ctx, boundary.Event{Boundary: "template.admitted", Phase: "post-commit", Subject: intent.Run.Subject, Generation: intent.Run.Generation, Sequence: intent.Sequence, Intent: operation, Root: root.ID})
}

func loadTemplateAdmission(ctx context.Context, q queryer, operation string) (TemplateAdmission, error) {
	var a TemplateAdmission
	var raw []byte
	if err := q.QueryRowContext(ctx, "SELECT descriptor FROM template_admissions WHERE operation_id=?", operation).Scan(&raw); err != nil {
		return a, err
	}
	if err := decode(raw, &a); err != nil || a.Operation != operation || !sameJSON(raw, a) {
		return a, corrupt("template admission encoding")
	}
	return a, nil
}

// TemplateAdmissions lists the retained admissions in decision order.
func (s *Store) TemplateAdmissions(ctx context.Context) ([]TemplateAdmission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, sql.ErrConnDone
	}
	if !s.templateAdmission {
		return nil, ErrVersion
	}
	return readTemplateAdmissions(ctx, s.conn)
}

func readTemplateAdmissions(ctx context.Context, q queryer) ([]TemplateAdmission, error) {
	rows, err := q.QueryContext(ctx, "SELECT operation_id,root_id,decision,descriptor,observation_id FROM template_admissions ORDER BY decision")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TemplateAdmission
	for rows.Next() {
		var op, root, observation string
		var decision int64
		var raw []byte
		if err = rows.Scan(&op, &root, &decision, &raw, &observation); err != nil {
			return nil, err
		}
		var a TemplateAdmission
		if decode(raw, &a) != nil || !sameJSON(raw, a) || a.Operation != op || a.Root != root || a.Decision != decision || a.ObservationID != observation || observation != templateAdmissionObservationID(op) {
			return nil, corrupt("template admission row %s", op)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// errNoSuchTable reports a missing optional table.
func errNoSuchTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}
