package author

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/executor"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
	_ "github.com/mattn/go-sqlite3"
)

var bundleField = schema.Field{Kind: "string", MaxBytes: schema.MaxStringBytes}
var resultRecord = schema.Record{"result": {Kind: "string", Enum: []string{"ok"}, MaxBytes: 20}}

// planner admits the template in its input "bundle", then spawns it through
// a dynamic site and records the outcome.
func planner(t *testing.T) Artifact {
	t.Helper()
	a, err := Compile(Definition{
		Inputs:             schema.Record{"bundle": bundleField},
		Admissions:         []string{"specialist"},
		DynamicInvocations: map[string]Boundary{"run": {Input: schema.Record{}, Output: resultRecord}},
		Steps: []Step{
			Admit("req", "specialist", Var("bundle")),
			AwaitAdmission("specialist", "req", map[string]string{"accepted": "accepted", "reason": "reason", "template": "template"}),
			IfEqual(Var("accepted"), Boolean(true), []Step{
				InvokeTemplate("pending", "run", Var("template"), nil, nil),
				AwaitTemplate("run", "pending", Var("template"), InvocationOutcomeBindings{Status: "status", Reason: "why", ResponsePresent: "present", Response: map[string]string{"result": "result"}}),
			}, nil),
			Success(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func admissionStore(t *testing.T, bundle string, caps []string, limits runtime.ResourceLimits) (*runtime.Store, string) {
	t.Helper()
	p, err := (Application{"root": {Artifact: planner(t), Inputs: map[string]schema.Value{"bundle": schema.Text(bundle)}}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	if p.Composition == nil {
		p.Composition = &runtime.CompositionProvision{}
	}
	p.Composition.Version = "alan/composition/v2"
	p.Composition.Roots = []runtime.ResourceRoot{{Run: runtime.RunID{Subject: "root", Generation: 1}, Members: []runtime.RunID{{Subject: "root", Generation: 1}}, Capabilities: caps, Limits: limits}}
	p.TemplateAdmission = true
	path := filepath.Join(t.TempDir(), "admission.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return s, path
}

func TestAdmittedTemplateRunsEndToEnd(t *testing.T) {
	bundle, err := AdmissionBundle(invocationTemplate(t))
	if err != nil {
		t.Fatal(err)
	}
	s, path := admissionStore(t, bundle, nil, runtime.ResourceLimits{MaxInvocations: 2, MaxCreatedRuns: 2, MaxDepth: 1, MaxInFlight: 1, MaxAdmissions: 1, MaxAdmissionBytes: 1 << 20})
	defer s.Close()
	if _, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 100, MaxInFlight: 1}); err != nil {
		t.Fatal(err)
	}
	state, err := s.Snapshot(t.Context(), runtime.RunID{Subject: "root", Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	d := state.Projection.Data
	if state.Projection.Status != "succeeded" || !d["accepted"].Flag || d["status"].Text != "succeeded" || d["result"].Text != "ok" {
		t.Fatalf("%s %+v", state.Projection.Status, d)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	in, err := runtime.Inspect(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if len(in.TemplateAdmissions) != 1 || !in.TemplateAdmissions[0].Accepted || in.TemplateAdmissions[0].TemplateID != bundleTemplateID(t, bundle) {
		t.Fatalf("admissions %+v", in.TemplateAdmissions)
	}
	// The execution view explains the spawn of the admitted template.
	snap, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatalf("InspectExecution: %v", err)
	}
	spawned := false
	for _, v := range snap.Invocations {
		spawned = spawned || v.TemplateID == bundleTemplateID(t, bundle)
	}
	if !spawned {
		t.Fatalf("no invocation of the admitted template in %d invocations", len(snap.Invocations))
	}
	explained := 0
	for _, o := range snap.Observations {
		if o.Provenance == "runtime-admission" {
			if o.Origin != "template_admission" || o.SourceOperationID != in.TemplateAdmissions[0].Operation {
				t.Fatalf("admission observation %+v", o)
			}
			explained++
		}
	}
	if explained != 1 {
		t.Fatalf("%d admission observations explained", explained)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version int
	if err = db.QueryRowContext(t.Context(), "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 57 {
		t.Fatalf("storage version %d, want 57", version)
	}
}

func bundleTemplateID(t *testing.T, bundle string) string {
	t.Helper()
	var b executor.TemplateBundle
	if err := json.Unmarshal([]byte(bundle), &b); err != nil {
		t.Fatal(err)
	}
	return b.Template.ID
}

// capTemplate is a one-member template whose member declares the effect
// capabilities caps (unused) and, optionally, a static child.
func capTemplate(t *testing.T, caps []string, child *Template) Template {
	t.Helper()
	effects := map[string]Effect{}
	for _, c := range caps {
		effects["use_"+c] = Effect{Capability: c, Output: schema.Record{"v": {Kind: "string", MaxBytes: 8}}}
	}
	d := Definition{Effects: effects, Ports: map[string]Port{"public": {Peer: "caller", Obligation: "work", Receive: schema.Record{}, Send: resultRecord}},
		Steps: []Step{Receive("public", nil), Send("public", map[string]Expr{"result": String("ok")}), Success()}}
	if child != nil {
		d.Invocations = map[string]Template{"child": *child}
	}
	a, err := Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := NewTemplate(Application{"entry": {Artifact: a, Inputs: map[string]schema.Value{}}}, "entry", "public")
	if err != nil {
		t.Fatal(err)
	}
	return tpl
}

var relayRecord = schema.Record{"template": {Kind: "string", MaxBytes: 64}}
var reasonRecord = schema.Record{"reason": {Kind: "string", MaxBytes: 4096}}

// relayTemplate is a provisioned template holding caps whose entry receives
// a template ID, spawns it through a dynamic site and replies with the
// spawn's outcome reason (member_succeeded when it ran).
func relayTemplate(t *testing.T, caps []string) Template {
	t.Helper()
	effects := map[string]Effect{}
	for _, c := range caps {
		effects["use_"+c] = Effect{Capability: c, Output: schema.Record{"v": {Kind: "string", MaxBytes: 8}}}
	}
	a, err := Compile(Definition{
		Effects:            effects,
		Values:             map[string]schema.Value{"why": schema.Text("")},
		Ports:              map[string]Port{"public": {Peer: "caller", Obligation: "work", Receive: relayRecord, Send: reasonRecord}},
		DynamicInvocations: map[string]Boundary{"run": {Input: schema.Record{}, Output: resultRecord}},
		Steps: []Step{
			Receive("public", map[string]string{"template": "template"}),
			InvokeTemplate("pending", "run", Var("template"), nil, nil),
			AwaitTemplate("run", "pending", Var("template"), InvocationOutcomeBindings{Status: "status", Reason: "why", ResponsePresent: "present"}),
			Send("public", map[string]Expr{"reason": Var("why")}),
			Success(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := NewTemplate(Application{"entry": {Artifact: a, Inputs: map[string]schema.Value{}}}, "entry", "public")
	if err != nil {
		t.Fatal(err)
	}
	return tpl
}

// relayRoot admits the template in "bundle" and hands its ID to the
// provisioned relay, which spawns it. It records the admission decision and
// the relay's report.
func relayRoot(t *testing.T, relay Template) Artifact {
	t.Helper()
	a, err := Compile(Definition{
		Inputs:      schema.Record{"bundle": bundleField},
		Values:      map[string]schema.Value{"spawn": schema.Text("")},
		Admissions:  []string{"spec"},
		Invocations: map[string]Template{"relay": relay},
		Steps: []Step{
			Admit("req", "spec", Var("bundle")),
			AwaitAdmission("spec", "req", map[string]string{"accepted": "accepted", "reason": "reason", "template": "template"}),
			IfEqual(Var("accepted"), Boolean(true), []Step{
				Invoke("pending", "relay", map[string]Expr{"template": Var("template")}, nil),
				AwaitInvocation("relay", "pending", InvocationOutcomeBindings{Status: "status", Reason: "relay_reason", ResponsePresent: "present", Response: map[string]string{"reason": "spawn"}}),
			}, nil),
			Success(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func runRelay(t *testing.T, root Artifact, relay Template, admitted Template, rootCaps []string, limits runtime.ResourceLimits) map[string]schema.Value {
	t.Helper()
	bundle, err := AdmissionBundle(admitted)
	if err != nil {
		t.Fatal(err)
	}
	p, err := (Application{"root": {Artifact: root, Inputs: map[string]schema.Value{"bundle": schema.Text(bundle)}}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	p.Composition.Version = "alan/composition/v2"
	p.Composition.Roots = []runtime.ResourceRoot{{Run: runtime.RunID{Subject: "root", Generation: 1}, Members: []runtime.RunID{{Subject: "root", Generation: 1}}, Templates: []string{relay.ID()}, Capabilities: rootCaps, Limits: limits}}
	p.TemplateAdmission = true
	path := filepath.Join(t.TempDir(), "relay.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: 200, MaxDispatch: 200, MaxInFlight: 1}); err != nil {
		t.Fatal(err)
	}
	state, err := s.Snapshot(t.Context(), runtime.RunID{Subject: "root", Generation: 1})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if _, err = runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("InspectExecution: %v", err)
	}
	return state.Projection.Data
}

var wide = runtime.ResourceLimits{MaxInvocations: 4, MaxCreatedRuns: 4, MaxDepth: 2, MaxInFlight: 1, MaxAdmissions: 4, MaxAdmissionBytes: 1 << 20}

// M2 and M3: the root (ceiling {a,b}) admits a template holding a, which F3
// accepts. A payer started over a provisioned edge has ceiling {b}. Under
// today's rule (capabilities within the root's, M2) or an admission-time
// check alone (M3) the payer would gain a. F4 refuses the spawn.
func TestWitnessM2M3SpawnRecheckedAgainstCallerCeiling(t *testing.T) {
	payer := relayTemplate(t, []string{"b"})
	d := runRelay(t, relayRoot(t, payer), payer, capTemplate(t, []string{"a"}, nil), []string{"a", "b"}, wide)
	if !d["accepted"].Flag || d["status"].Text != "succeeded" || d["spawn"].Text != "authority_denied" {
		t.Fatalf("accepted %v reason %q status %q spawn %q", d["accepted"].Flag, d["reason"].Text, d["status"].Text, d["spawn"].Text)
	}
	// Control: a relay holding a may spawn it.
	holder := relayTemplate(t, []string{"a"})
	d = runRelay(t, relayRoot(t, holder), holder, capTemplate(t, []string{"a"}, nil), []string{"a", "b"}, wide)
	if d["spawn"].Text != "member_succeeded" {
		t.Fatalf("control spawn refused: %q", d["spawn"].Text)
	}
}

// M4: a template that holds nothing itself but lists the payer as a child
// carries b. A worker with ceiling {a} must not spawn it.
func TestWitnessM4ChildrenCarryAuthority(t *testing.T) {
	payer := capTemplate(t, []string{"b"}, nil)
	carrier := capTemplate(t, nil, &payer)
	worker := relayTemplate(t, []string{"a"})
	root := relayRootWithChildren(t, worker, payer)
	d := runRelay(t, root, worker, carrier, []string{"a", "b"}, wide)
	if !d["accepted"].Flag || d["spawn"].Text != "authority_denied" {
		t.Fatalf("accepted %v reason %q status %q spawn %q", d["accepted"].Flag, d["reason"].Text, d["status"].Text, d["spawn"].Text)
	}
}

// relayRoot with an extra provisioned template so that a carrier's child is
// provisioned under the root.
func relayRootWithChildren(t *testing.T, relay, child Template) Artifact {
	t.Helper()
	a, err := Compile(Definition{
		Inputs:      schema.Record{"bundle": bundleField},
		Values:      map[string]schema.Value{"spawn": schema.Text("")},
		Admissions:  []string{"spec"},
		Invocations: map[string]Template{"relay": relay, "child": child},
		Steps: []Step{
			Admit("req", "spec", Var("bundle")),
			AwaitAdmission("spec", "req", map[string]string{"accepted": "accepted", "reason": "reason", "template": "template"}),
			IfEqual(Var("accepted"), Boolean(true), []Step{
				Invoke("pending", "relay", map[string]Expr{"template": Var("template")}, nil),
				AwaitInvocation("relay", "pending", InvocationOutcomeBindings{Status: "status", Reason: "relay_reason", ResponsePresent: "present", Response: map[string]string{"reason": "spawn"}}),
			}, nil),
			Success(),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// F3: the root's ceiling bounds what it may admit.
func TestAdmissionRefusedAboveCeiling(t *testing.T) {
	payer := relayTemplate(t, []string{"b"})
	d := runRelay(t, relayRoot(t, payer), payer, capTemplate(t, []string{"c"}, nil), []string{"a", "b"}, wide)
	if d["accepted"].Flag || d["reason"].Text != "authority_denied" {
		t.Fatalf("accepted %v reason %q status %q spawn %q", d["accepted"].Flag, d["reason"].Text, d["status"].Text, d["spawn"].Text)
	}
}

// triple admits the bundles in b1, b2 and b3 in order and records each
// decision.
func triple(t *testing.T, bundles [3]string, limits runtime.ResourceLimits) (map[string]schema.Value, string) {
	t.Helper()
	steps := []Step{}
	inputs := schema.Record{}
	values := map[string]schema.Value{}
	for i := range 3 {
		n := string(rune('1' + i))
		inputs["b"+n] = bundleField
		values["b"+n] = schema.Text(bundles[i])
		steps = append(steps, Admit("req"+n, "spec", Var("b"+n)), AwaitAdmission("spec", "req"+n, map[string]string{"accepted": "ok" + n, "reason": "why" + n, "template": "t" + n}))
	}
	a, err := Compile(Definition{Inputs: inputs, Admissions: []string{"spec"}, Steps: append(steps, Success())})
	if err != nil {
		t.Fatal(err)
	}
	p, err := (Application{"root": {Artifact: a, Inputs: values}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	if p.Composition == nil {
		p.Composition = &runtime.CompositionProvision{}
	}
	p.Composition.Version = "alan/composition/v2"
	p.Composition.Roots = []runtime.ResourceRoot{{Run: runtime.RunID{Subject: "root", Generation: 1}, Members: []runtime.RunID{{Subject: "root", Generation: 1}}, Capabilities: []string{"a"}, Limits: limits}}
	p.TemplateAdmission = true
	path := filepath.Join(t.TempDir(), "triple.sqlite")
	s, err := runtime.Create(t.Context(), path, p, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 100, MaxInFlight: 1}); err != nil {
		t.Fatal(err)
	}
	state, err := s.Snapshot(t.Context(), runtime.RunID{Subject: "root", Generation: 1})
	if err != nil || state.Projection.Status != "succeeded" {
		t.Fatalf("%s %v", state.Projection.Status, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("replay: %v", err)
	}
	if _, err = runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits()); err != nil {
		t.Fatalf("InspectExecution: %v", err)
	}
	return state.Projection.Data, path
}

func bundleOf(t *testing.T, tpl Template) string {
	t.Helper()
	b, err := AdmissionBundle(tpl)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// M1: identity is the digest of the bytes. A bundle that claims another ID
// is refused, and the same bytes admitted twice name the same template.
func TestWitnessM1ContentAddressedIdentity(t *testing.T) {
	plain := bundleOf(t, capTemplate(t, nil, nil))
	other := capTemplate(t, []string{"a"}, nil)
	var forged executor.TemplateBundle
	if err := json.Unmarshal([]byte(plain), &forged); err != nil {
		t.Fatal(err)
	}
	forged.Template.ID = other.ID()
	raw, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := triple(t, [3]string{plain, string(raw), plain}, wide)
	if !d["ok1"].Flag || d["ok2"].Flag || d["why2"].Text != "template_invalid" || !d["ok3"].Flag || d["t1"].Text != d["t3"].Text {
		t.Fatalf("%v %q %v %q %v %q=%q", d["ok1"].Flag, d["why1"].Text, d["ok2"].Flag, d["why2"].Text, d["ok3"].Flag, d["t1"].Text, d["t3"].Text)
	}
}

// M5: an admission is charged when it commits, even with no spawn.
func TestWitnessM5AdmissionsAreCharged(t *testing.T) {
	b := bundleOf(t, capTemplate(t, nil, nil))
	limits := wide
	limits.MaxAdmissions = 2
	d, _ := triple(t, [3]string{b, b, b}, limits)
	if !d["ok1"].Flag || !d["ok2"].Flag || d["ok3"].Flag || d["why3"].Text != "admission_limit" {
		t.Fatalf("count: %q %q %q", d["why1"].Text, d["why2"].Text, d["why3"].Text)
	}
	limits = wide
	limits.MaxAdmissionBytes = int64(len(b)) // the bundle text is larger than its charge
	d, _ = triple(t, [3]string{b, b, b}, limits)
	if !d["ok1"].Flag || d["ok2"].Flag || d["why2"].Text != "admission_bytes_limit" {
		t.Fatalf("bytes: %q %q %q", d["why1"].Text, d["why2"].Text, d["why3"].Text)
	}
}

// F7: replay recomputes each admitted template from its admission's bytes.
// Edits to the retained template, the admission fact or the visibility rows
// are refused.
func TestReplayRechecksAdmissions(t *testing.T) {
	b := bundleOf(t, capTemplate(t, nil, nil))
	for name, edit := range map[string]string{
		"template bytes":    `UPDATE composition_templates SET descriptor=replace(descriptor,'"Capabilities":null','"Capabilities":["a"]') WHERE id IN (SELECT template_id FROM admitted_templates)`,
		"visibility row":    `DELETE FROM admitted_templates`,
		"charge":            `UPDATE template_admissions SET descriptor=replace(descriptor,'"Bytes":','"Bytes":1') WHERE decision=1`,
		"refusal reason":    `UPDATE template_admissions SET descriptor=replace(descriptor,'"admission_limit"','"authority_denied"') WHERE decision=3`,
		"validator version": `UPDATE template_admissions SET descriptor=replace(descriptor,'template-validator/v1','template-validator/v0') WHERE decision=1`,
	} {
		t.Run(name, func(t *testing.T) {
			limits := wide
			limits.MaxAdmissions = 2
			_, path := triple(t, [3]string{b, b, b}, limits)
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			res, err := db.ExecContext(t.Context(), edit)
			if err != nil {
				t.Fatal(err)
			}
			if n, _ := res.RowsAffected(); n == 0 {
				t.Fatal("edit changed nothing")
			}
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err == nil {
				t.Fatal("replay accepted the edit")
			}
			if _, err = runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits()); !errors.Is(err, runtime.ErrCorrupt) {
				t.Fatalf("InspectExecution accepted the edit: %v", err)
			}
		})
	}
}

// Admission programs and the admission envelope need the template-admission formats (57-60).
func TestAdmissionNeedsItsFormat(t *testing.T) {
	p, err := (Application{"root": {Artifact: planner(t), Inputs: map[string]schema.Value{"bundle": schema.Text("")}}}).Provision()
	if err != nil {
		t.Fatal(err)
	}
	if p.Composition == nil {
		p.Composition = &runtime.CompositionProvision{}
	}
	p.Composition.Version = "alan/composition/v2"
	p.Composition.Roots = []runtime.ResourceRoot{{Run: runtime.RunID{Subject: "root", Generation: 1}, Members: []runtime.RunID{{Subject: "root", Generation: 1}}, Limits: wide}}
	if _, err = runtime.Create(t.Context(), filepath.Join(t.TempDir(), "a.sqlite"), p, runtime.DefaultLimits()); !errors.Is(err, runtime.ErrVersion) {
		t.Fatalf("admission program without a template-admission format: %v", err)
	}
	p.TemplateAdmission = true
	p.Composition.Version = "alan/composition/v1"
	if _, err = runtime.Create(t.Context(), filepath.Join(t.TempDir(), "b.sqlite"), p, runtime.DefaultLimits()); !errors.Is(err, runtime.ErrVersion) {
		t.Fatalf("template admission on composition v1: %v", err)
	}
}

// F6 over time: a spawn may use a template only after its admission. Moving
// the admission after the spawn is refused by Replay and by InspectExecution.
func TestInspectionRechecksAdmissionBeforeSpawn(t *testing.T) {
	bundle, err := AdmissionBundle(invocationTemplate(t))
	if err != nil {
		t.Fatal(err)
	}
	s, path := admissionStore(t, bundle, nil, runtime.ResourceLimits{MaxInvocations: 2, MaxCreatedRuns: 2, MaxDepth: 1, MaxInFlight: 1, MaxAdmissions: 1, MaxAdmissionBytes: 1 << 20})
	if _, err = s.Run(t.Context(), runtime.RunOptions{MaxSteps: 100, MaxDispatch: 100, MaxInFlight: 1}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	res, err := db.ExecContext(t.Context(), `UPDATE template_admissions SET descriptor=CAST(json_set(descriptor,'$.AfterFact',1000000) AS BLOB)`)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("edit changed %d rows", n)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits()); err == nil {
		t.Fatal("replay accepted a spawn before its admission")
	}
	if _, err = runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits()); !errors.Is(err, runtime.ErrCorrupt) {
		t.Fatalf("InspectExecution accepted a spawn before its admission: %v", err)
	}
}
