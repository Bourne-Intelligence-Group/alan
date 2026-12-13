package executor

// Ported from alan-research internal/executor/admission_utf8_test.go at fe78de10 (alan#75,
// docs/research-ports/admission-log.md). Document paths in the comments
// below are alan-research's.

import "testing"

// ALN-74 regression. encoding/json replaces invalid UTF-8 with U+FFFD, so
// "\xff" and "\xfe" used to share one admission key, and the first admission
// of either was accepted and left a store that Open and Replay rejected as
// corrupt. Every identity field and payload field name is now refused before
// the key is looked up, and the store stays openable and replayable.
func TestAdmissionRefusesInvalidUTF8Fields(t *testing.T) {
	s, path := messageStore(t, inputFixture(t))
	base := Input{TransportID: "t1", LogicalID: "l1", Target: "receiver", Obligation: "work", Payload: map[string]Value{"number": Int(1)}}
	cases := map[string]func(*Input){
		"transport":  func(i *Input) { i.TransportID = "\xff" },
		"logical":    func(i *Input) { i.LogicalID = "l\xfe" },
		"target":     func(i *Input) { i.Target = "receiver\xff" },
		"obligation": func(i *Input) { i.Obligation = "work\xff" },
		"operation":  func(i *Input) { i.Operation = "\xc3" },
		"field name": func(i *Input) { i.Payload = map[string]Value{"num\xffber": Int(1)} },
	}
	for name, mutate := range cases {
		in := base
		mutate(&in)
		if r, err := s.AdmitInput(t.Context(), in); err == nil || r.Accepted {
			t.Fatalf("%s: admitted %+v %v", name, r, err)
		}
	}
	if n := count(t, s, "admissions"); n != 0 {
		t.Fatalf("refused admissions retained %d rows", n)
	}
	if r, err := s.AdmitInput(t.Context(), base); err != nil || !r.Accepted {
		t.Fatalf("valid admission %+v %v", r, err)
	}
	if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatalf("replay after refusals: %v", err)
	}
}
