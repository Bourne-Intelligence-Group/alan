package executor

// The protocol conformance driver: it performs a vector's steps against this
// runtime and compares each step with the vector's expectation. A step that
// crashes runs in a child process, which kills itself at the crash point; see
// protocol_crash_test.go.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
)

const pChildEnv = "ALAN_PROTOCOL_CHILD"

// pState is the driver's state between steps. It is written to a file so that
// a child process can run the steps up to a crash and the parent can carry on.
type pState struct {
	VectorPath string
	Dir        string
	Stores     map[string]*pStoreState
	// Trace is the external effect trace: every dispatch the world received.
	Trace      []pDispatch
	Statements map[int]any
	// Calls is each call's state at the last check, for INV-7 and INV-8.
	Calls    map[string]map[string]any
	Fail     *pFailure
	Unusable string
	// Satisfied ends a vector early as satisfied (CORRUPT-3).
	Satisfied string
	Notes     []string
	Crashed   bool
}

type pStoreState struct {
	Path      string
	Namespace string
	Features  []string
	Programs  map[string]string // subject -> program name
	Epoch     int64
	// Orphaned marks a store whose owner died with a simulated crash of
	// another store in the same process. The protocol's owner of this store
	// did not crash, so the driver reopens it before its next operation.
	Orphaned bool
}

type pDispatch struct {
	Step       int
	Store      string
	Subject    string
	Sequence   int64
	Ordinal    int64
	Effect     string
	Capability string
	Payload    any
}

type pFailure struct {
	Step   int
	Detail string
}

// pHarness runs steps in one process.
type pHarness struct {
	t      testing.TB
	ctx    context.Context
	v      pVector
	st     *pState
	open   map[string]*Store
	answer map[string]map[string]any // call key -> world answer
	step   int
	crash  *pCrashPlan
	sink   string // state file a child keeps current
	// unscripted is a call the world received with no scripted answer.
	unscripted string
}

func pCallKey(store, subject string, seq, ord int64) string {
	return fmt.Sprintf("%s/%s/%d/%d", store, subject, seq, ord)
}

func pCallRef(x any) (store, subject string, seq, ord int64, err error) {
	m, ok := x.(map[string]any)
	if !ok {
		return "", "", 0, 0, fmt.Errorf("call reference %v", x)
	}
	store, _ = m["store"].(string)
	subject, _ = m["subject"].(string)
	s, _ := m["sequence"].(float64)
	o, _ := m["ordinal"].(float64)
	return store, subject, int64(s), int64(o), nil
}

func pGoIntentID(subject string, seq, ord int64) string {
	return identity(subject, int64(1), seq, ord)
}

func (h *pHarness) note(format string, args ...any) {
	n := fmt.Sprintf(format, args...)
	for _, e := range h.st.Notes {
		if e == n {
			return
		}
	}
	h.st.Notes = append(h.st.Notes, n)
}

func (h *pHarness) save() {
	if h.sink == "" {
		return
	}
	raw, err := json.Marshal(h.st)
	if err != nil {
		panic(err)
	}
	if err := os.WriteFile(h.sink+".tmp", raw, 0o600); err != nil {
		panic(err)
	}
	if err := os.Rename(h.sink+".tmp", h.sink); err != nil {
		panic(err)
	}
}

// runProtocolVector runs one vector and returns its verdict.
func runProtocolVector(t *testing.T, v pVector) pVerdict {
	dir := t.TempDir()
	st := &pState{VectorPath: v.Path, Dir: dir, Stores: map[string]*pStoreState{}, Statements: map[int]any{}, Calls: map[string]map[string]any{}}
	verdict := pVerdict{Vector: v.ID}
	from := 0
	for from < len(v.Steps) {
		crashAt := -1
		for i := from; i < len(v.Steps); i++ {
			if _, ok := v.Steps[i]["crash"]; ok {
				crashAt = i
				break
			}
		}
		if crashAt < 0 {
			h := newPHarness(t, v, st)
			h.runSteps(from, len(v.Steps)-1)
			h.closeAll()
			break
		}
		// Steps from..crashAt run in a child, which owns every store it
		// touches and dies at the crash point.
		var err error
		st, err = runPChild(t, st, from, crashAt)
		if err != nil {
			t.Fatalf("%s: crash child: %v", v.ID, err)
		}
		if st.Fail != nil || st.Unusable != "" || st.Satisfied != "" {
			break
		}
		h := newPHarness(t, v, st)
		h.step = crashAt
		h.checkCrashed(v.Steps[crashAt])
		if st.Fail != nil {
			break
		}
		from = crashAt + 1
	}
	verdict.Notes = st.Notes
	switch {
	case st.Unusable != "":
		verdict.Verdict, verdict.Detail = "unsupported", st.Unusable
	case st.Fail != nil:
		step := st.Fail.Step
		verdict.Verdict, verdict.Step, verdict.Detail = "fail", &step, st.Fail.Detail
	case st.Satisfied != "":
		verdict.Verdict, verdict.Detail = "pass", st.Satisfied
	default:
		verdict.Verdict = "pass"
	}
	return verdict
}

func newPHarness(t testing.TB, v pVector, st *pState) *pHarness {
	h := &pHarness{t: t, ctx: withAdmissionOrderForTest(context.Background()), v: v, st: st, open: map[string]*Store{}, answer: map[string]map[string]any{}}
	for _, a := range v.Answers {
		s, subj, seq, ord, _ := pCallRef(a["call"])
		h.answer[pCallKey(s, subj, seq, ord)] = a
	}
	return h
}

func (h *pHarness) closeAll() {
	for name, s := range h.open {
		_ = s.Close()
		delete(h.open, name)
	}
}

// runSteps runs steps from..to, stopping at the first failure.
func (h *pHarness) runSteps(from, to int) {
	for i := from; i <= to && h.st.Fail == nil && h.st.Unusable == "" && h.st.Satisfied == ""; i++ {
		h.step = i
		h.save()
		h.runStep(i, h.v.Steps[i])
	}
	h.save()
}

func (h *pHarness) fail(format string, args ...any) {
	if h.st.Fail == nil {
		h.st.Fail = &pFailure{Step: h.step, Detail: fmt.Sprintf(format, args...)}
	}
}

func (h *pHarness) unusable(format string, args ...any) {
	if h.st.Unusable == "" {
		h.st.Unusable = fmt.Sprintf("step %d: ", h.step) + fmt.Sprintf(format, args...)
	}
}

// pOutcome is what a step did.
type pOutcome struct {
	result  any
	errText string
	class   string
	newObs  []string // observation IDs the step recorded
}

func (h *pHarness) runStep(i int, step map[string]any) {
	op, _ := step["op"].(string)
	store, _ := step["store"].(string)
	args, _ := step["args"].(map[string]any)
	expect, _ := step["expect"].(map[string]any)
	traceBefore := len(h.st.Trace)
	var before map[string]bool
	if _, ok := expect["new_observations"]; ok {
		before = h.observationIDs(store)
	}
	var inspectBefore any
	if op == "replay" {
		inspectBefore = h.inspectDigest(store)
	}
	out := h.perform(op, store, args)
	if h.st.Unusable != "" || h.st.Fail != nil || h.st.Satisfied != "" {
		return
	}
	h.compareOutcome(op, store, expect, out)
	if h.st.Fail != nil {
		return
	}
	if d, ok := expect["dispatches"]; ok {
		h.compareDispatches(d, h.st.Trace[traceBefore:])
	}
	if h.unscripted != "" && h.st.Fail == nil {
		h.unusable("the world received call %s, which has no scripted answer", h.unscripted)
		return
	}
	if n, ok := expect["new_observations"]; ok && h.st.Fail == nil {
		h.compareNewObservations(store, n, before)
	}
	if s, ok := expect["state"]; ok && h.st.Fail == nil {
		if op == "create" && out.class != "" {
			// A failed create leaves no store.
		} else {
			h.compareState(store, s.(map[string]any))
		}
	}
	if inv, ok := expect["invariants"]; ok && h.st.Fail == nil {
		h.checkInvariants(op, store, inv.([]any), inspectBefore)
	}
	// A store refused as corrupt has no call states to carry to the next
	// boundary, and Inspect may refuse to read it at all.
	if h.st.Fail == nil && op != "create" && op != "corrupt" && out.class != "corrupt" {
		h.recordCalls(store)
	}
}

// pClassify maps a Go error to a protocol error class. Errors that have no
// class keep their text, so they never match an expectation by accident.
func pClassify(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrInputFenced):
		return "fenced"
	case errors.Is(err, ErrConflict):
		return "conflict"
	case errors.Is(err, ErrLocked):
		return "locked"
	case errors.Is(err, ErrCorrupt):
		return "corrupt"
	case errors.Is(err, ErrVersion):
		return "version"
	case errors.Is(err, ErrAdoptionRefused) && errors.Is(err, os.ErrInvalid):
		return "invalid"
	case errors.Is(err, ErrReleaseRefused), errors.Is(err, ErrAdoptionRefused), errors.Is(err, ErrFenceRefused), errors.Is(err, ErrStale), errors.Is(err, ErrClosed):
		return "precondition"
	case errors.Is(err, ErrLimit):
		// Go's ErrLimit covers both object limits and its own quotas.
		return "invalid"
	case errors.Is(err, os.ErrInvalid):
		return "invalid"
	}
	return "unclassified"
}

func (h *pHarness) handle(store string) *Store {
	if s := h.open[store]; s != nil {
		return s
	}
	ss := h.st.Stores[store]
	if ss == nil {
		h.unusable("store %s does not exist", store)
		return nil
	}
	if !ss.Orphaned {
		h.unusable("store %s has no owner in this process; the runtime has no ownerless operation to call", store)
		return nil
	}
	s, err := Open(h.ctx, ss.Path, DefaultLimits())
	if err != nil {
		h.unusable("reopening store %s after the simulated crash of another store: %v", store, err)
		return nil
	}
	ss.Orphaned = false
	ss.Epoch++
	h.note("Stores share one process here, so a simulated crash also ends the owner of every other open store; the harness reopens such a store before its next operation, which raises its epoch by one.")
	h.open[store] = s
	return s
}

func (h *pHarness) perform(op, store string, args map[string]any) pOutcome {
	switch op {
	case "create":
		return h.create(store, args)
	case "open":
		ss := h.st.Stores[store]
		if ss == nil {
			h.unusable("open of a store that was never created")
			return pOutcome{}
		}
		if h.open[store] != nil {
			// Opening an owned store: the second owner must fail.
			_, err := Open(h.ctx, ss.Path, DefaultLimits())
			return pOutcome{class: pClassify(err), errText: fmt.Sprint(err), result: map[string]any{}}
		}
		h.armCrash(op, store, nil)
		s, err := Open(h.ctx, ss.Path, DefaultLimits())
		if err != nil {
			return pOutcome{class: pClassify(err), errText: err.Error()}
		}
		ss.Orphaned = false
		h.open[store] = s
		ss.Epoch = h.storeEpoch(store)
		return pOutcome{result: map[string]any{"epoch": ss.Epoch}}
	case "close":
		s := h.open[store]
		if s == nil {
			h.unusable("close of a store this process does not own")
			return pOutcome{}
		}
		delete(h.open, store)
		err := s.Close()
		return pOutcome{class: pClassify(err), errText: fmt.Sprint(err), result: map[string]any{}}
	case "admit":
		return h.admit(store, args)
	case "run":
		return h.run(store, args)
	case "release":
		return h.release(store, args)
	case "fence":
		return h.fence(store, args)
	case "adopt":
		return h.adopt(store, args)
	case "replay":
		return h.replay(store)
	case "inspect":
		return pOutcome{}
	case "corrupt":
		return h.corrupt(store, args)
	}
	h.unusable("operation %q", op)
	return pOutcome{}
}

func (h *pHarness) create(store string, args map[string]any) pOutcome {
	path := filepath.Join(h.st.Dir, store+".sqlite")
	ss := &pStoreState{Path: path, Programs: map[string]string{}}
	var p Provision
	profile, _ := args["profile"].(map[string]any)
	if v, _ := profile["version"].(string); v != "0.1" {
		h.unusable("profile version %q: this runtime has no protocol version to select at creation", v)
		return pOutcome{}
	}
	features, _ := profile["features"].([]any)
	for _, f := range features {
		name := fmt.Sprint(f)
		ss.Features = append(ss.Features, name)
		switch name {
		case "release":
			p.UnknownRelease = true
		case "peer_settlement":
			p.PeerSettlement = true
		default:
			h.unusable("profile feature %q has no counterpart in this runtime", name)
			return pOutcome{}
		}
	}
	if routes, ok := args["routes"].(map[string]any); ok {
		p.PeerRoutes = map[string]PeerRoute{}
		for capability, r := range routes {
			rm, _ := r.(map[string]any)
			p.PeerRoutes[capability] = PeerRoute{Namespace: pNamespace(fmt.Sprint(rm["peer"])), Subject: fmt.Sprint(rm["subject"]), Obligation: fmt.Sprint(rm["obligation"])}
		}
	}
	grants, _ := args["grants"].(map[string]any)
	programs := map[string]Artifact{}
	runs, _ := args["runs"].([]any)
	initial := map[string]map[string]Value{}
	for _, r := range runs {
		rm := r.(map[string]any)
		name := fmt.Sprint(rm["program"])
		data, err := pPayload(rm["data"])
		if err != nil {
			return pOutcome{class: "invalid", errText: err.Error()}
		}
		if initial[name] == nil {
			initial[name] = map[string]Value{}
		}
		for k, v := range data {
			if old, ok := initial[name][k]; !ok || v.Kind == "string" && len(v.Text) > len(old.Text) {
				initial[name][k] = v
			}
		}
	}
	for _, r := range runs {
		rm := r.(map[string]any)
		subject := fmt.Sprint(rm["subject"])
		name := fmt.Sprint(rm["program"])
		doc := h.v.Programs[name]
		art, ok := programs[name]
		if !ok {
			var err error
			art, err = pProgram(doc, initial[name])
			if err != nil {
				// The runtime's program and schema validation errors carry
				// no class; a program it rejects is not acceptable, which
				// the protocol classes as invalid.
				class := pClassify(err)
				if class == "unclassified" {
					class = "invalid"
					h.note("This runtime's program and schema validation errors carry no error class; the harness classes a program the runtime rejects as invalid.")
				}
				return pOutcome{class: class, errText: "program rejected: " + err.Error()}
			}
			programs[name] = art
			p.Programs = append(p.Programs, art)
		}
		ss.Programs[subject] = name
		data, err := pPayload(rm["data"])
		if err != nil {
			return pOutcome{class: "invalid", errText: err.Error()}
		}
		p.Subjects = append(p.Subjects, Subject{ID: subject, Generation: 1, Revision: 1, Owner: "owner:" + subject})
		p.Runs = append(p.Runs, InitialRun{ID: RunID{subject, 1}, ProgramID: art.ID, Projection: Projection{PC: pIndex(rm["pc"]), Data: data, Status: "open"}})
		if inputs, ok := doc["inputs"].(map[string]any); ok {
			for _, obligation := range pSortedKeys(inputs) {
				p.Permissions = append(p.Permissions, Permission{Kind: "input", Source: "local", Target: subject, Operation: "input", Obligation: obligation})
			}
		}
		granted := map[string]bool{}
		if list, ok := grants[subject].([]any); ok {
			for _, c := range list {
				granted[fmt.Sprint(c)] = true
			}
		}
		if effs, ok := doc["effects"].(map[string]any); ok {
			for _, name := range pSortedKeys(effs) {
				capability := fmt.Sprint(effs[name].(map[string]any)["capability"])
				if granted[capability] {
					p.Permissions = append(p.Permissions, Permission{Kind: "adapter", Source: subject, Target: capability, Operation: name, Revision: 1, Obligation: name})
				}
			}
		}
	}
	// A vector can route to a store it creates later, so each store's
	// namespace follows from its name.
	ctx := context.WithValue(h.ctx, namespaceTestKey{}, pNamespace(store))
	s, err := Create(ctx, path, p, DefaultLimits())
	if err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	ss.Namespace = s.Namespace()
	ss.Epoch = 1
	h.st.Stores[store] = ss
	h.open[store] = s
	return pOutcome{result: map[string]any{}}
}

// pNamespace is the namespace the harness gives the store a vector calls name.
func pNamespace(name string) string {
	sum := sha256.Sum256([]byte("alan conformance store " + name))
	return hex.EncodeToString(sum[:])
}

func pSortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// resolveKey resolves a keyRef: a string, or {"external_key_of": call}.
func (h *pHarness) resolveKey(x any) (string, bool) {
	switch k := x.(type) {
	case string:
		return k, true
	case map[string]any:
		if c, ok := k["external_key_of"]; ok {
			store, subject, seq, ord, err := pCallRef(c)
			ss := h.st.Stores[store]
			if err != nil || ss == nil {
				return "", false
			}
			return ExternalKey(ss.Namespace, pGoIntentID(subject, seq, ord)), true
		}
	}
	return "", false
}

func (h *pHarness) admit(store string, args map[string]any) pOutcome {
	s := h.handle(store)
	if s == nil {
		return pOutcome{}
	}
	tid, ok := h.resolveKey(args["transport_id"])
	if !ok {
		h.unusable("transport identity %v", args["transport_id"])
		return pOutcome{}
	}
	payload, err := pPayload(args["payload"])
	if err != nil {
		return pOutcome{class: "invalid", errText: err.Error()}
	}
	h.note("This runtime's receive matches an exact operation, while a protocol receive matches any operation; inputs are admitted with an empty operation, so the operation is not recorded or compared.")
	in := Input{TransportID: tid, LogicalID: fmt.Sprint(args["logical_id"]), Target: fmt.Sprint(args["target"]), Generation: 1, Obligation: fmt.Sprint(args["obligation"]), Payload: payload, Attempt: pInt(args["attempt"])}
	h.armCrash("admit", store, nil)
	r, err := s.AdmitInput(h.ctx, in)
	h.crashIfReached("admit", store)
	if err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	res := map[string]any{"result": "accepted"}
	if !r.Accepted {
		res = map[string]any{"result": "refused", "reason": r.Reason}
	}
	return pOutcome{result: res}
}

// pWorld is the scripted external world, one adapter per capability.
type pWorld struct {
	h     *pHarness
	store string
}

func (w pWorld) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: effects.Copy(r), Protocol: "alan-protocol-world", MaxResponseBytes: DefaultLimits().MaxObservationBytes / 8}, nil
}

func (w pWorld) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	h := w.h
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	var parts []any
	if err := json.Unmarshal([]byte(p.Request.ID), &parts); err != nil || len(parts) != 4 {
		h.unusable("intent identity %q", p.Request.ID)
		return c
	}
	subject := fmt.Sprint(parts[0])
	seq, ord := int64(parts[2].(float64)), int64(parts[3].(float64))
	key := pCallKey(w.store, subject, seq, ord)
	h.crashBeforeSend(key)
	payload := map[string]any{}
	for f, v := range p.Request.Payload {
		payload[f] = pFromValue(v)
	}
	h.st.Trace = append(h.st.Trace, pDispatch{Step: h.step, Store: w.store, Subject: subject, Sequence: seq, Ordinal: ord, Effect: p.Request.Effect, Capability: p.Request.Capability, Payload: payload})
	h.save()
	h.crashAfterSend(key)
	a, ok := h.answer[key]
	if !ok {
		// The vector expects no dispatch of this call. The world cannot
		// tell; the step's dispatch expectation decides the verdict.
		h.unscripted = key
		return c
	}
	ans, _ := a["answer"].(map[string]any)
	switch {
	case ans["output"] != nil:
		out, err := pPayload(ans["output"])
		if err != nil {
			h.unusable("answer for %s: %v", key, err)
			return c
		}
		c.Disposition, c.Payload = "validated", out
	case ans["failure"] != nil:
		c.Disposition = fmt.Sprint(ans["failure"])
	case ans["cannot_tell"] != nil:
		c.Disposition = "unknown"
	case ans["none"] != nil:
		h.unusable("call %s's answer is none, but the step did not crash after sending it", key)
	}
	return c
}

func (h *pHarness) run(store string, args map[string]any) pOutcome {
	s := h.handle(store)
	if s == nil {
		return pOutcome{}
	}
	adapters := map[string]effects.Adapter{}
	ss := h.st.Stores[store]
	for _, name := range ss.Programs {
		if effs, ok := h.v.Programs[name]["effects"].(map[string]any); ok {
			for _, e := range effs {
				adapters[fmt.Sprint(e.(map[string]any)["capability"])] = pWorld{h, store}
			}
		}
	}
	maxSteps := pIndex(args["max_steps"])
	h.armCrash("run", store, s)
	rep, err := s.Run(h.ctx, RunOptions{Adapters: adapters, MaxSteps: maxSteps, MaxDispatch: 1 << 20})
	h.crashIfReached("run", store)
	if err != nil && errors.Is(err, ErrLimit) && strings.HasPrefix(err.Error(), "execution budget exhausted") {
		// The runtime reports a spent step budget as an error; the
		// protocol reports it as a run that is not quiescent.
		h.note("This runtime reports a spent max_steps budget as an error (execution budget exhausted); the harness reads it as a result that is not quiescent.")
		return pOutcome{result: map[string]any{"steps": rep.Steps, "quiescent": false}}
	}
	if err != nil {
		// Within run, a limit or an unclassified error is a step fault.
		class := pClassify(err)
		if class == "unclassified" || errors.Is(err, ErrLimit) {
			class = "step_fault"
		}
		return pOutcome{class: class, errText: err.Error()}
	}
	return pOutcome{result: map[string]any{"steps": rep.Steps, "quiescent": rep.Quiescent}}
}

func (h *pHarness) release(store string, args map[string]any) pOutcome {
	s := h.handle(store)
	if s == nil {
		return pOutcome{}
	}
	cs, subject, seq, ord, err := pCallRef(args["call"])
	if err != nil {
		h.unusable("%v", err)
		return pOutcome{}
	}
	if cs != store {
		h.unusable("release of another store's call has no counterpart in this runtime")
		return pOutcome{}
	}
	basis, err := s.UnknownBasis(h.ctx, pGoIntentID(subject, seq, ord))
	if err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	if _, err := s.ReleaseUnknown(h.ctx, basis, fmt.Sprint(args["reason"])); err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	return pOutcome{result: map[string]any{"record": h.callResult(store, subject, seq, ord)}}
}

// fence asks a store for its settlement statement about a key: its input fence.
func (h *pHarness) fence(store string, args map[string]any) pOutcome {
	s := h.handle(store)
	if s == nil {
		return pOutcome{}
	}
	key, ok := h.resolveKey(args["key"])
	if !ok {
		h.unusable("key %v", args["key"])
		return pOutcome{}
	}
	f, err := s.FenceStatement(h.ctx, key)
	if err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	if f.Issuer != h.st.Stores[store].Namespace {
		h.fail("statement issuer %s is not the store's namespace", f.Issuer)
	}
	stmt := map[string]any{"issuer": store, "key": f.Key, "answer": f.Answer}
	if f.Subject != "" {
		stmt["subject"] = f.Subject
	}
	if f.Obligation != "" {
		stmt["obligation"] = f.Obligation
	}
	if f.Payload != nil {
		stmt["payload"] = pFromPayload(f.Payload)
	}
	if f.Attempt != 0 {
		stmt["attempt"] = f.Attempt
	}
	h.st.Statements[h.step] = stmt
	return pOutcome{result: map[string]any{"statement": stmt}}
}

func pFromPayload(p map[string]Value) map[string]any {
	out := map[string]any{}
	for k, v := range p {
		out[k] = pFromValue(v)
	}
	return out
}

func (h *pHarness) adopt(store string, args map[string]any) pOutcome {
	s := h.handle(store)
	if s == nil {
		return pOutcome{}
	}
	cs, subject, seq, ord, err := pCallRef(args["call"])
	if err != nil {
		h.unusable("%v", err)
		return pOutcome{}
	}
	stmt, _ := args["statement"].(map[string]any)
	if from, ok := stmt["from_step"]; ok {
		got, ok := h.st.Statements[pIndex(from)].(map[string]any)
		if !ok {
			h.unusable("statement of step %v is missing", from)
			return pOutcome{}
		}
		stmt = got
	} else {
		resolved := map[string]any{}
		for k, v := range stmt {
			resolved[k] = v
		}
		key, ok := h.resolveKey(stmt["key"])
		if !ok {
			h.unusable("statement key %v", stmt["key"])
			return pOutcome{}
		}
		resolved["key"] = key
		stmt = resolved
	}
	if cs != store {
		h.note("This runtime adopts by its own unknown call's basis; an adoption naming another store's call is attempted for the same intent identity in the adopting store.")
	}
	basis, err := s.UnknownBasis(h.ctx, pGoIntentID(subject, seq, ord))
	if err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	text := func(member string) string {
		v, _ := stmt[member].(string)
		return v
	}
	st := PeerStatement{Key: text("key"), Answer: text("answer"), Subject: text("subject"), Obligation: text("obligation")}
	if issuer := text("issuer"); issuer != "" {
		st.Issuer = pNamespace(issuer)
	}
	switch n := stmt["attempt"].(type) {
	case float64:
		st.Attempt = int64(n)
	case int64: // from the statement of an earlier step
		st.Attempt = n
	}
	if p, ok := stmt["payload"]; ok {
		if st.Payload, err = pPayload(p); err != nil {
			return pOutcome{class: "invalid", errText: err.Error()}
		}
	}
	if _, err := s.AdoptStatement(h.ctx, basis, st); err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	return pOutcome{result: map[string]any{"record": h.callResult(store, subject, seq, ord)}}
}

func (h *pHarness) replay(store string) pOutcome {
	ss := h.st.Stores[store]
	if ss == nil {
		h.unusable("replay of a store that was never created")
		return pOutcome{}
	}
	rep, err := Replay(h.ctx, ss.Path, DefaultLimits())
	if err != nil {
		return pOutcome{class: pClassify(err), errText: err.Error()}
	}
	report := map[string]any{}
	runs := map[string]any{}
	for _, r := range rep.Runs {
		runs[r.ID.Subject] = map[string]any{"status": r.Projection.Status, "sequence": r.Sequence}
	}
	report["runs"] = runs
	report["contested"] = rep.Contested
	// The rest of the report is read from the verified store.
	state := h.observable(store)
	consumed, pending := 0, 0
	for _, o := range state.observations {
		if o["consumed_by"] == nil {
			pending++
		} else {
			consumed++
		}
	}
	report["observations"] = map[string]any{"consumed": consumed, "pending": pending}
	calls := map[string]any{}
	for _, c := range state.calls {
		st := fmt.Sprint(c["state"])
		n, _ := calls[st].(int)
		calls[st] = n + 1
	}
	report["calls"] = calls
	return pOutcome{result: map[string]any{"report": report}}
}

// compareOutcome compares a step's result or error class with its expectation.
func (h *pHarness) compareOutcome(op, store string, expect map[string]any, out pOutcome) {
	if want, ok := expect["error"]; ok {
		if out.class == "" {
			h.fail("expected error %v, got result %s", want, pJSON(out.result))
			return
		}
		if out.class != want {
			h.fail("expected error %v, got %s (%s)", want, out.class, out.errText)
		}
		return
	}
	if _, ok := expect["crashed"]; ok {
		h.unusable("the operation finished without reaching its crash point")
		return
	}
	if out.class != "" {
		h.fail("expected a result, got error %s (%s)", out.class, out.errText)
		return
	}
	want, ok := expect["result"]
	if !ok {
		return
	}
	switch op {
	case "fence":
		// A statement is compared member by member.
		w, _ := want.(map[string]any)["statement"].(map[string]any)
		got := out.result.(map[string]any)["statement"].(map[string]any)
		for k, v := range w {
			if k == "key" {
				key, _ := h.resolveKey(v)
				v = key
			}
			if !pEqual(v, got[k]) {
				h.fail("statement %s: expected %s, got %s", k, pJSON(v), pJSON(got[k]))
				return
			}
		}
		return
	case "replay":
		w := want.(map[string]any)["report"].(map[string]any)
		got := out.result.(map[string]any)["report"].(map[string]any)
		for k, v := range w {
			g := got[k]
			if k == "calls" {
				gm := g.(map[string]any)
				for state, n := range v.(map[string]any) {
					if !pEqual(n, gm[state]) && !(pEqual(n, 0) && gm[state] == nil) {
						h.fail("report calls %s: expected %v, got %v", state, n, gm[state])
						return
					}
				}
				for state, n := range gm {
					if _, ok := v.(map[string]any)[state]; !ok {
						h.fail("report calls %s: expected 0, got %v", state, n)
						return
					}
				}
				continue
			}
			if !pEqual(v, g) {
				h.fail("report %s: expected %s, got %s", k, pJSON(v), pJSON(g))
				return
			}
		}
		if _, ok := w["contested"]; !ok && !pEqual(got["contested"], 0) {
			h.fail("report contested: expected 0, got %v", got["contested"])
		}
		return
	}
	if !pEqual(h.resolveExpected(want), out.result) {
		h.fail("expected result %s, got %s", pJSON(want), pJSON(out.result))
	}
}

func (h *pHarness) compareDispatches(want any, got []pDispatch) {
	list, _ := want.([]any)
	used := make([]bool, len(got))
	for _, w := range list {
		wm := w.(map[string]any)
		store, subject, seq, ord, _ := pCallRef(wm["call"])
		found := false
		for i, d := range got {
			if used[i] || d.Store != store || d.Subject != subject || d.Sequence != seq || d.Ordinal != ord {
				continue
			}
			if e, ok := wm["effect"]; ok && e != d.Effect {
				continue
			}
			if c, ok := wm["capability"]; ok && c != d.Capability {
				continue
			}
			if p, ok := wm["payload"]; ok && !pEqual(p, d.Payload) {
				continue
			}
			used[i], found = true, true
			break
		}
		if !found {
			h.fail("dispatches: expected %s, got %s", pJSON(want), pJSON(got))
			return
		}
	}
	for i := range got {
		if !used[i] {
			h.fail("dispatches: expected %s, got %s", pJSON(want), pJSON(got))
			return
		}
	}
}

func (h *pHarness) checkCrashed(step map[string]any) {
	expect, _ := step["expect"].(map[string]any)
	if _, ok := expect["crashed"]; !ok {
		h.fail("the step crashed, but no crash was expected")
		return
	}
	if d, ok := expect["dispatches"]; ok {
		var during []pDispatch
		for _, x := range h.st.Trace {
			if x.Step == h.step {
				during = append(during, x)
			}
		}
		h.compareDispatches(d, during)
	}
	store, _ := step["store"].(string)
	if s, ok := expect["state"]; ok && h.st.Fail == nil {
		h.compareState(store, s.(map[string]any))
	}
}

func pJSON(x any) string {
	raw, _ := json.Marshal(x)
	if len(raw) > 600 {
		return string(raw[:600]) + "..."
	}
	return string(raw)
}

// pEqual compares two JSON-like values after a JSON round trip.
func pEqual(a, b any) bool {
	return reflect.DeepEqual(pNorm(a), pNorm(b))
}

func pNorm(x any) any {
	raw, _ := json.Marshal(x)
	var out any
	_ = json.Unmarshal(raw, &out)
	return out
}

// resolveExpected replaces intent_identity_of and external_key_of with this
// runtime's identities.
func (h *pHarness) resolveExpected(x any) any {
	switch v := x.(type) {
	case map[string]any:
		if c, ok := v["intent_identity_of"]; ok && len(v) == 1 {
			_, subject, seq, ord, _ := pCallRef(c)
			return map[string]any{"str": pGoIntentID(subject, seq, ord)}
		}
		if _, ok := v["external_key_of"]; ok && len(v) == 1 {
			key, _ := h.resolveKey(v)
			return key
		}
		out := map[string]any{}
		for k, e := range v {
			out[k] = h.resolveExpected(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = h.resolveExpected(e)
		}
		return out
	}
	return x
}

// runPChild runs steps from..to in a child process and returns the state it
// left. The child kills itself at the crash point of step to.
func runPChild(t *testing.T, st *pState, from, to int) (*pState, error) {
	file := filepath.Join(st.Dir, fmt.Sprintf("state-%d.json", to))
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(file, raw, 0o600); err != nil {
		return nil, err
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestProtocolConformanceChild$", "-test.count=1")
	cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%s|%d|%d", pChildEnv, file, from, to))
	output, runErr := cmd.CombinedOutput()
	raw, err = os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var next pState
	if err := json.Unmarshal(raw, &next); err != nil {
		return nil, err
	}
	var exit *exec.ExitError
	switch {
	case errors.As(runErr, &exit):
		status, ok := exit.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			return nil, fmt.Errorf("child failed: %v\n%s", runErr, output)
		}
		if !next.Crashed {
			return nil, fmt.Errorf("child killed without reaching a crash point\n%s", output)
		}
	case runErr != nil:
		return nil, fmt.Errorf("child: %v\n%s", runErr, output)
	default:
		if next.Fail == nil && next.Unusable == "" {
			return nil, fmt.Errorf("child exited without crashing\n%s", output)
		}
	}
	// Every store the child owned lost its owner. The crashed store stays
	// without one; any other is reopened before its next operation.
	crashed, _ := loadStepStore(next.VectorPath, to)
	for name, ss := range next.Stores {
		ss.Orphaned = name != crashed
	}
	return &next, nil
}

func loadStepStore(path string, step int) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	var doc struct {
		Steps []struct{ Store string }
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	return doc.Steps[step].Store, nil
}

// TestProtocolConformanceChild is the crash child. It does nothing unless the
// parent sets pChildEnv.
func TestProtocolConformanceChild(t *testing.T) {
	spec := os.Getenv(pChildEnv)
	if spec == "" {
		t.Skip("crash child of TestProtocolConformance")
	}
	parts := strings.Split(spec, "|")
	file := parts[0]
	var from, to int
	fmt.Sscan(parts[1], &from)
	fmt.Sscan(parts[2], &to)
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var st pState
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	v := loadProtocolVector(t, st.VectorPath)
	h := newPHarness(t, v, &st)
	h.sink = file
	crash, _ := v.Steps[to]["crash"].(map[string]any)
	h.crash = &pCrashPlan{step: to, at: fmt.Sprint(crash["at"]), spec: crash}
	h.runSteps(from, to)
	// The crash step finished without crashing, or an earlier step failed.
	if h.st.Fail == nil && h.st.Unusable == "" {
		h.step = to
		h.unusable("the operation finished without reaching %s", h.crash.at)
	}
	h.save()
	os.Exit(0)
}
