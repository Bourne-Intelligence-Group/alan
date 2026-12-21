package executor

// The observable state of protocol 0.1 (spec chapter 03, "inspect") read from
// this runtime's inspection, and the comparisons and invariant checks over it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
)

type pObservable struct {
	epoch        int64
	runs         map[string]map[string]any
	calls        []map[string]any // with "key" (call key) and "intent"
	observations []map[string]any // with "ref" (protocol reference) and "id"
	admissions   []map[string]any
}

func pJSONField[T any](x any) (T, error) {
	var out T
	var raw []byte
	switch v := x.(type) {
	case string:
		raw = []byte(v)
	case []byte:
		raw = v
	default:
		return out, fmt.Errorf("column %T", x)
	}
	err := json.Unmarshal(raw, &out)
	return out, err
}

func pInt(x any) int64 {
	switch v := x.(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case int:
		return int64(v)
	}
	return 0
}

func (h *pHarness) inspect(store string) (Inspection, bool) {
	ss := h.st.Stores[store]
	if ss == nil {
		h.unusable("store %s was never created", store)
		return Inspection{}, false
	}
	in, err := Inspect(h.ctx, ss.Path, DefaultLimits())
	if err != nil {
		h.unusable("inspecting store %s: %v", store, err)
		return Inspection{}, false
	}
	return in, true
}

func (h *pHarness) storeEpoch(store string) int64 {
	in, ok := h.inspect(store)
	if !ok {
		return 0
	}
	var epoch int64
	for _, r := range in.Tables["runs"] {
		if e := pInt(r["epoch"]); e > epoch {
			epoch = e
		}
	}
	return epoch
}

// observable reads a store's observable state.
func (h *pHarness) observable(store string) pObservable {
	var o pObservable
	in, ok := h.inspect(store)
	if !ok {
		return o
	}
	o.runs = map[string]map[string]any{}
	ss := h.st.Stores[store]
	for _, r := range in.Tables["runs"] {
		subject := fmt.Sprint(r["subject"])
		if e := pInt(r["epoch"]); e > o.epoch {
			o.epoch = e
		}
		proj, err := pJSONField[Projection](r["projection"])
		if err != nil {
			h.unusable("projection of %s: %v", subject, err)
			return o
		}
		data := map[string]any{}
		for k, v := range proj.Data {
			data[k] = pFromValue(v)
		}
		waiting := "none"
		if proj.Status == "open" {
			if code, ok := h.v.Programs[ss.Programs[subject]]["code"].([]any); ok && proj.PC < len(code) {
				switch code[proj.PC].(map[string]any)["op"] {
				case "receive":
					waiting = "receive"
				case "await":
					waiting = "await"
				}
			}
		}
		o.runs[subject] = map[string]any{"status": proj.Status, "pc": proj.PC, "sequence": pInt(r["sequence"]), "data": data, "waiting": waiting}
	}
	// Observations.
	byID := map[string]map[string]any{}
	for _, r := range in.Tables["observations"] {
		ob, err := pJSONField[Observation](r["descriptor"])
		if err != nil {
			h.unusable("observation: %v", err)
			return o
		}
		var ref map[string]any
		var parts []any
		_ = json.Unmarshal([]byte(ob.ID), &parts)
		if ob.Kind == "input" && len(parts) == 3 {
			ref = map[string]any{"input": parts[2]}
		} else if ob.Kind == "adapter" {
			var ip []any
			if json.Unmarshal([]byte(ob.Operation), &ip) == nil && len(ip) == 4 {
				ref = map[string]any{"result_of": map[string]any{"store": store, "subject": ip[0], "sequence": ip[2], "ordinal": ip[3]}}
			}
		}
		var consumed any
		if r["consumed_sequence"] != nil {
			consumed = pInt(r["consumed_sequence"])
		}
		m := map[string]any{"id": ob.ID, "ref": ref, "observation": ref, "run": ob.Run.Subject, "kind": ob.Kind, "obligation": ob.Obligation, "payload": pFromPayload(ob.Payload), "consumed_by": consumed}
		o.observations = append(o.observations, m)
		byID[ob.ID] = m
	}
	// Calls.
	settled := map[string]map[string]any{}
	for _, r := range in.Tables["settlements"] {
		id := fmt.Sprint(r["intent_id"])
		if r["intent_id"] == nil {
			continue
		}
		d, err := pJSONField[struct {
			Values map[string]Value
		}](r["descriptor"])
		if err != nil {
			h.unusable("settlement: %v", err)
			return o
		}
		settled[id] = map[string]any{"settlement": "world", "result": pFromPayload(d.Values)}
	}
	for _, rs := range in.Releases {
		res := map[string]any{"settlement": "released"}
		if ob := byID[rs.Release.ObservationID]; ob != nil {
			res["result"] = ob["payload"]
		}
		settled[rs.Release.Basis.Operation] = res
	}
	for _, ps := range in.PeerAdoptions {
		res := map[string]any{"settlement": "adopted"}
		if ob := byID[ps.Adoption.ObservationID]; ob != nil {
			res["result"] = ob["payload"]
		}
		if len(ps.Conflicts) > 0 {
			res["contested"] = true
		}
		settled[ps.Adoption.Basis.Operation] = res
	}
	authorized := map[string]map[string]any{}
	for _, r := range in.Tables["attempts"] {
		res, err := pJSONField[struct {
			Allowed bool
			Reason  string
			Source  struct{ Epoch int64 }
		}](r["result"])
		if err != nil {
			h.unusable("attempt: %v", err)
			return o
		}
		authorized[fmt.Sprint(r["intent_id"])] = map[string]any{"allowed": res.Allowed, "reason": res.Reason, "epoch": res.Source.Epoch}
	}
	// A dispatch record is an adapter_attempts row the runtime allowed. A
	// row it did not allow records a call it refused to send: a duplicate
	// of a released call, or a denial.
	dispatched := map[string]bool{}
	refused := map[string]string{}
	for _, r := range in.Tables["adapter_attempts"] {
		d, err := pJSONField[struct {
			Allowed bool
			Reason  string
		}](r["descriptor"])
		if err != nil {
			h.unusable("adapter attempt: %v", err)
			return o
		}
		id := fmt.Sprint(r["intent_id"])
		if d.Allowed {
			dispatched[id] = true
		} else if d.Reason == "unresolved_duplicate" {
			refused[id] = "duplicate"
		} else {
			refused[id] = "denied"
		}
	}
	for _, r := range in.Tables["intents"] {
		id := fmt.Sprint(r["id"])
		subject := fmt.Sprint(r["subject"])
		seq, ord := pInt(r["sequence"]), pInt(r["ordinal"])
		c := map[string]any{"key": pCallKey(store, subject, seq, ord), "intent": id,
			"call": map[string]any{"store": store, "subject": subject, "sequence": seq, "ordinal": ord}, "state": "requested"}
		a := authorized[id]
		if a != nil && dispatched[id] {
			c["dispatch_epoch"] = a["epoch"]
		}
		// The runtime waits for its adapters within Run, so a dispatch
		// record with no result is never in flight when the harness looks:
		// the call is unknown.
		switch {
		case a != nil && a["allowed"] == false || refused[id] != "":
			c["state"], c["settlement"] = "settled", "denied"
			if refused[id] != "" {
				c["settlement"] = refused[id]
			}
			if settled[id] != nil {
				c["result"] = settled[id]["result"]
			}
		case settled[id] != nil:
			c["state"] = "settled"
			for k, v := range settled[id] {
				c[k] = v
			}
		case dispatched[id]:
			c["state"] = "unknown"
		}
		if c["state"] == "settled" && c["settlement"] == "denied" && c["result"] == nil {
			// A denied call's result record is the observation it produced.
			for _, ob := range o.observations {
				if ref, ok := ob["ref"].(map[string]any); ok && pEqual(ref["result_of"], c["call"]) {
					c["result"] = ob["payload"]
				}
			}
		}
		o.calls = append(o.calls, c)
	}
	// Admissions of inputs, and fences.
	fences := map[string]string{}
	for _, f := range in.InputFences {
		fences[f.TransportID] = f.State
	}
	for _, r := range in.Tables["admissions"] {
		if r["domain"] != "input" {
			continue
		}
		tid := fmt.Sprint(r["transport_id"])
		res, err := pJSONField[AdmissionResult](r["result"])
		if err != nil {
			h.unusable("admission: %v", err)
			return o
		}
		m := map[string]any{"transport_id": tid, "result": "accepted"}
		if !res.Accepted {
			m["result"], m["reason"] = "refused", res.Reason
		}
		if fences[tid] == PeerFenced {
			m = map[string]any{"transport_id": tid, "result": "fenced"}
		}
		o.admissions = append(o.admissions, m)
	}
	return o
}

func (h *pHarness) observationIDs(store string) map[string]bool {
	out := map[string]bool{}
	if h.st.Stores[store] == nil {
		return out
	}
	for _, ob := range h.observable(store).observations {
		out[fmt.Sprint(ob["id"])] = true
	}
	return out
}

func (h *pHarness) callResult(store, subject string, seq, ord int64) any {
	key := pCallKey(store, subject, seq, ord)
	for _, c := range h.observable(store).calls {
		if c["key"] == key {
			return c["result"]
		}
	}
	return nil
}

type pAdmission struct {
	Target, Obligation string
	Payload            map[string]Value
}

func (h *pHarness) admissionRecord(store, tid string) *pAdmission {
	in, ok := h.inspect(store)
	if !ok {
		return nil
	}
	for _, r := range in.Tables["admissions"] {
		if r["domain"] == "input" && r["transport_id"] == tid {
			d, err := pJSONField[pAdmission](r["descriptor"])
			if err == nil {
				return &d
			}
		}
	}
	return nil
}

// pMatchObservation compares the members an expectation gives.
func (h *pHarness) pMatchObservation(want map[string]any, got map[string]any) bool {
	for k, v := range want {
		if k == "observation" {
			if !pEqual(v, got["ref"]) {
				return false
			}
			continue
		}
		if !pEqual(h.resolveExpected(v), got[k]) {
			return false
		}
	}
	return true
}

func (h *pHarness) compareObservations(label string, wantList []any, got []map[string]any, exactly bool) {
	used := make([]bool, len(got))
	for _, w := range wantList {
		wm := w.(map[string]any)
		var ref map[string]any
		found := false
		for i, g := range got {
			if !pEqual(wm["observation"], g["ref"]) {
				continue
			}
			ref = g
			if h.pMatchObservation(wm, g) {
				used[i], found = true, true
				break
			}
		}
		if !found {
			if ref == nil {
				h.fail("%s: no observation %s", label, pJSON(wm["observation"]))
			} else {
				shown := map[string]any{}
				for k := range wm {
					shown[k] = ref[k]
				}
				shown["observation"] = ref["ref"]
				h.fail("%s: expected %s, got %s", label, pJSON(wm), pJSON(shown))
			}
			return
		}
	}
	if exactly {
		for i, g := range got {
			if !used[i] {
				h.fail("%s: unexpected observation %s", label, pJSON(g["ref"]))
				return
			}
		}
	}
}

func (h *pHarness) compareNewObservations(store string, want any, before map[string]bool) {
	var fresh []map[string]any
	for _, ob := range h.observable(store).observations {
		if !before[fmt.Sprint(ob["id"])] {
			fresh = append(fresh, ob)
		}
	}
	list, _ := want.([]any)
	h.compareObservations("new_observations", list, fresh, true)
}

func (h *pHarness) compareState(store string, want map[string]any) {
	o := h.observable(store)
	if h.st.Unusable != "" {
		return
	}
	if e, ok := want["epoch"]; ok && !pEqual(e, o.epoch) {
		h.fail("state epoch: expected %v, got %d", e, o.epoch)
		return
	}
	if runs, ok := want["runs"].(map[string]any); ok {
		for subject, wr := range runs {
			got := o.runs[subject]
			if got == nil {
				h.fail("state runs: no run %s", subject)
				return
			}
			for k, v := range wr.(map[string]any) {
				if !pEqual(h.resolveExpected(v), got[k]) {
					h.fail("state runs %s %s: expected %s, got %s", subject, k, pJSON(v), pJSON(got[k]))
					return
				}
			}
		}
	}
	if calls, ok := want["calls"].([]any); ok {
		used := map[string]bool{}
		for _, wc := range calls {
			wm := wc.(map[string]any)
			s, subj, seq, ord, _ := pCallRef(wm["call"])
			key := pCallKey(s, subj, seq, ord)
			var got map[string]any
			for _, c := range o.calls {
				if c["key"] == key {
					got = c
				}
			}
			if got == nil {
				h.fail("state calls: no call %s", key)
				return
			}
			used[key] = true
			for k, v := range wm {
				if k == "call" {
					continue
				}
				g := got[k]
				if k == "contested" && g == nil {
					g = false
				}
				if !pEqual(h.resolveExpected(v), g) {
					h.fail("state call %s %s: expected %s, got %s", key, k, pJSON(v), pJSON(g))
					return
				}
			}
		}
		if want["calls_exactly"] == true {
			for _, c := range o.calls {
				if !used[fmt.Sprint(c["key"])] {
					h.fail("state calls: unexpected call %s (%s)", c["key"], c["state"])
					return
				}
			}
		}
	}
	if obs, ok := want["observations"].([]any); ok {
		h.compareObservations("state observations", obs, o.observations, want["observations_exactly"] == true)
		if h.st.Fail != nil {
			return
		}
	} else if want["observations_exactly"] == true && len(o.observations) > 0 {
		h.fail("state observations: expected none, got %d", len(o.observations))
		return
	}
	if adms, ok := want["admissions"].([]any); ok {
		for _, wa := range adms {
			wm := wa.(map[string]any)
			tid, _ := h.resolveKey(wm["transport_id"])
			var got map[string]any
			for _, a := range o.admissions {
				if a["transport_id"] == tid {
					got = a
				}
			}
			if got == nil {
				h.fail("state admissions: no admission %s", pJSON(wm["transport_id"]))
				return
			}
			for k, v := range wm {
				if k == "transport_id" {
					continue
				}
				if !pEqual(v, got[k]) {
					h.fail("state admission %s %s: expected %s, got %s", tid, k, pJSON(v), pJSON(got[k]))
					return
				}
			}
		}
	}
}

// recordCalls keeps each call's state for INV-7 and INV-8.
func (h *pHarness) recordCalls(store string) {
	if h.st.Stores[store] == nil {
		return
	}
	for _, c := range h.observable(store).calls {
		h.st.Calls[fmt.Sprint(c["key"])] = map[string]any{"state": c["state"], "settlement": c["settlement"], "result": c["result"]}
	}
}

func (h *pHarness) inspectDigest(store string) string {
	ss := h.st.Stores[store]
	if ss == nil {
		return ""
	}
	in, err := Inspect(h.ctx, ss.Path, DefaultLimits())
	if err != nil {
		return "inspection failed: " + err.Error()
	}
	in.Settings = ConnectionSettings{}
	raw, _ := json.Marshal(in)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// checkInvariants evaluates the invariants a step names over the observable
// state and the external effect trace. An invariant the harness cannot
// evaluate from what this runtime exposes is noted, not failed.
func (h *pHarness) checkInvariants(op, store string, list []any, inspectBefore any) {
	o := h.observable(store)
	if h.st.Unusable != "" {
		return
	}
	names := make([]string, 0, len(list))
	for _, x := range list {
		names = append(names, fmt.Sprint(x))
	}
	sort.Strings(names)
	for _, inv := range names {
		switch inv {
		case "INV-3":
			// Consumed at most once, and only by its own run: observable
			// as consumed_by on each observation; the runtime keeps one
			// consumption per observation.
			for _, ob := range o.observations {
				if ob["consumed_by"] != nil {
					seq := pInt(ob["consumed_by"])
					if r := o.runs[fmt.Sprint(ob["run"])]; r == nil || seq > pInt(r["sequence"]) {
						h.fail("INV-3: observation %s consumed by entry %d of run %v", ob["id"], seq, ob["run"])
						return
					}
				}
			}
		case "INV-4":
			seen := map[string]bool{}
			for _, d := range h.st.Trace {
				k := pCallKey(d.Store, d.Subject, d.Sequence, d.Ordinal)
				if seen[k] {
					h.fail("INV-4: call %s dispatched twice", k)
					return
				}
				seen[k] = true
			}
		case "INV-5":
			for _, d := range h.st.Trace {
				if d.Store != store {
					continue
				}
				k := pCallKey(d.Store, d.Subject, d.Sequence, d.Ordinal)
				found := false
				for _, c := range o.calls {
					if c["key"] == k && c["state"] != "requested" && c["settlement"] != "denied" {
						found = true
					}
				}
				if !found {
					h.fail("INV-5: dispatched call %s has no committed intent and dispatch record", k)
					return
				}
			}
		case "INV-6":
			for _, c := range o.calls {
				if c["settlement"] != "world" {
					continue
				}
				a := h.answer[fmt.Sprint(c["key"])]
				ans, _ := a["answer"].(map[string]any)
				if ans == nil || ans["none"] != nil || ans["cannot_tell"] != nil {
					h.fail("INV-6: call %s has a world result but the world gave no answer", c["key"])
					return
				}
			}
		case "INV-7", "INV-8":
			for _, c := range o.calls {
				prev := h.st.Calls[fmt.Sprint(c["key"])]
				if prev == nil {
					continue
				}
				if inv == "INV-7" && prev["state"] == "unknown" && c["state"] != "unknown" && c["settlement"] != "released" && c["settlement"] != "adopted" {
					h.fail("INV-7: call %s was unknown and is now %v (%v)", c["key"], c["state"], c["settlement"])
					return
				}
				if inv == "INV-8" && prev["state"] == "settled" && (!pEqual(prev["result"], c["result"]) || !pEqual(prev["settlement"], c["settlement"])) {
					h.fail("INV-8: settled call %s changed from %s to %s", c["key"], pJSON(prev), pJSON(c))
					return
				}
			}
		case "INV-9":
			if op == "replay" {
				if after := h.inspectDigest(store); after != inspectBefore {
					h.fail("INV-9: replay changed the store's recorded state")
					return
				}
			}
		case "INV-12":
			if ss := h.st.Stores[store]; ss != nil && o.epoch != ss.Epoch {
				h.fail("INV-12: epoch %d, expected %d", o.epoch, ss.Epoch)
				return
			}
		case "INV-13":
			// A fenced key never gains an accepted admission.
			for _, a := range o.admissions {
				if a["result"] == "fenced" {
					for _, b := range o.admissions {
						if b["transport_id"] == a["transport_id"] && b["result"] == "accepted" {
							h.fail("INV-13: fenced key %v accepted", a["transport_id"])
							return
						}
					}
				}
			}
		default:
			h.note("%s is not evaluated: the harness has no way to check it from what this runtime exposes; the step's other expectations still apply.", inv)
		}
	}
}
