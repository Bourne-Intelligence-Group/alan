package executor

import (
	"encoding/json"
	"errors"
	"testing"
)

// Ported from research 3d1d63fa (composition_drain_regression_test.go). See
// docs/research-ports/composition-drain-v2.md.

func TestAcceptedDescendantScopeRemainsOpenAfterRootSuccess(t *testing.T) {
	s := invocationStore(t, "succeeded", 1, nil)
	admitted := invokeOnce(t, s)
	if !admitted.Accepted {
		t.Fatal(admitted)
	}
	for range 2 {
		if _, err := s.Commit(t.Context(), current(t, s, "root").Authority(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if status := current(t, s, "root").Projection.Status; status != "succeeded" {
		t.Fatalf("root status %q", status)
	}
	entry := compositionMemberID(admitted.Invocation.ID, "entry")
	closed, err := compositionScopeClosed(t.Context(), s.conn, entry)
	if err != nil || closed {
		t.Fatalf("accepted descendant fenced after root success: closed=%v error=%v", closed, err)
	}
	// The root's static members still see their scope closed.
	closed, err = compositionScopeClosed(t.Context(), s.conn, RunID{"root", 1})
	if err != nil || !closed {
		t.Fatalf("static root member open after success: closed=%v error=%v", closed, err)
	}
}

func TestLegacyCompositionRetainsRootSuccessFenceAcrossReopen(t *testing.T) {
	p, c := invocationFixture(t, "succeeded", 1)
	c.Version = compositionProtocolVersion
	path := t.TempDir() + "/legacy.sqlite"
	s, err := createStore(t.Context(), path, p, DefaultLimits(), &c)
	if err != nil {
		t.Fatal(err)
	}
	if n, e := storedSchemaNumber(t.Context(), s.conn); e != nil || n != compositionSchemaVersion {
		t.Fatalf("legacy store format %d, %v", n, e)
	}
	a := invokeOnce(t, s)
	for range 2 {
		if _, err = s.Commit(t.Context(), current(t, s, "root").Authority(), ""); err != nil {
			t.Fatal(err)
		}
	}
	entry := compositionMemberID(a.Invocation.ID, "entry")
	closed, err := compositionScopeClosed(t.Context(), s.conn, entry)
	if err != nil || !closed {
		t.Fatal(closed, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if _, err = InspectExecution(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	s, err = Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	closed, err = compositionScopeClosed(t.Context(), s.conn, entry)
	if err != nil || !closed {
		t.Fatal(closed, err)
	}
}

// The profile version is the lineage marker for 31-38. Changing either the
// marker or the number alone must be refused.
func TestDrainLineageCannotBeChangedOnOneSide(t *testing.T) {
	for name, tc := range map[string]struct {
		version    string
		mutation   string
		admissions bool
	}{
		// ALN-52 lines: the dispatch-admission store is 39 under v2 and 9 under v1.
		"v2 dispatch profile marked v1": {"", `UPDATE composition_profile SET version='alan/composition/v1', descriptor=json_set(descriptor,'$.Version','alan/composition/v1')`, true},
		"v2 dispatch number set to 9":   {"", `UPDATE metadata SET schema_version=9; PRAGMA user_version=9`, true},
		"v1 dispatch number set to 39":  {compositionProtocolVersion, `UPDATE metadata SET schema_version=39; PRAGMA user_version=39`, true},
		"v2 dispatch number set to 31":  {"", `UPDATE metadata SET schema_version=31; PRAGMA user_version=31`, true},
		"v2 profile marked v1":          {"", `UPDATE composition_profile SET version='alan/composition/v1', descriptor=json_set(descriptor,'$.Version','alan/composition/v1')`, false},
		"v2 number set to 4":            {"", `UPDATE metadata SET schema_version=4; PRAGMA user_version=4`, false},
		"v1 profile marked v2":          {compositionProtocolVersion, `UPDATE composition_profile SET version='alan/composition/v2', descriptor=json_set(descriptor,'$.Version','alan/composition/v2')`, false},
		"v1 number set to 31":           {compositionProtocolVersion, `UPDATE metadata SET schema_version=31; PRAGMA user_version=31`, false},
	} {
		t.Run(name, func(t *testing.T) {
			p, c := invocationFixture(t, "succeeded", 1)
			c.Version = tc.version
			c.RecordDispatchAdmissions = tc.admissions
			path := t.TempDir() + "/profile.sqlite"
			s, err := createInvocationStore(t.Context(), path, p, c, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.conn.ExecContext(t.Context(), tc.mutation); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = Replay(t.Context(), path, DefaultLimits()); err == nil {
				t.Fatal("replay accepted a one-sided lineage change")
			}
			if _, err = InspectExecution(t.Context(), path, DefaultLimits()); err == nil {
				t.Fatal("inspection accepted a one-sided lineage change")
			}
			opened, err := Open(t.Context(), path, DefaultLimits())
			if err == nil {
				opened.Close()
				t.Fatal("open accepted a one-sided lineage change")
			}
		})
	}
}

func TestFailedCancelledAndRetiredRootFenceAcceptedDescendant(t *testing.T) {
	for _, outcome := range []string{"failed", "cancelled", "retired"} {
		t.Run(outcome, func(t *testing.T) {
			p, c := invocationFixture(t, "succeeded", 1)
			if outcome == "failed" {
				var root Program
				for _, a := range p.Programs {
					if a.ID == p.Runs[0].ProgramID {
						if err := json.Unmarshal(a.Bytes, &root); err != nil {
							t.Fatal(err)
						}
					}
				}
				root.Code[2].Outcome = "failed"
				raw, id, err := EncodeProgram(root)
				if err != nil {
					t.Fatal(err)
				}
				p.Programs = append(p.Programs, Artifact{ID: id, Semantics: root.Semantics, Bytes: raw})
				p.Runs[0].ProgramID = id
			} else if outcome == "cancelled" {
				addInvocationController(t, &p, "CancelRun")
			} else {
				addInvocationController(t, &p, "RetireSubject")
			}
			path := t.TempDir() + "/closed.sqlite"
			s, err := createInvocationStore(t.Context(), path, p, c, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			a := invokeOnce(t, s)
			if outcome == "failed" || outcome == "retired" {
				for range 2 {
					if _, err = s.Commit(t.Context(), current(t, s, "root").Authority(), ""); err != nil {
						t.Fatal(err)
					}
				}
			}
			if outcome != "failed" {
				decision := authorizedDecision(t, s, committedRequest(t, s, "controller"))
				if !decision.Accepted {
					t.Fatal(decision)
				}
			}
			entry := compositionMemberID(a.Invocation.ID, "entry")
			closed, err := compositionScopeClosed(t.Context(), s.conn, entry)
			if err != nil || !closed {
				t.Fatal(closed, err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err = Replay(t.Context(), path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDrainFormatTable(t *testing.T) {
	for n := compositionDrainSchema; n <= scopedContinuationDrainConflictSchema; n++ {
		f, ok := drainFormats[n]
		if !ok {
			t.Fatalf("%d missing from the drain table", n)
		}
		if protocolSchemaNumber(n) != f.Base || !isCompositionSchema(protocolSchemaNumber(n)) {
			t.Fatalf("%d governs %d", n, protocolSchemaNumber(n))
		}
		if hasAssetScopeFormat(n) != f.Scoped || unscopedFormat(n) != f.Unscoped || isDrainFormat(f.Unscoped) != true {
			t.Fatalf("%d scope mapping %+v", n, f)
		}
		dispatch := f.Line >= dispatchAdmissionSchema && f.Line <= continuationConflictSchema
		continuation := f.Line == continuationSchema || f.Line == continuationConflictSchema
		if hasReceiptConflictSchema(n) != f.Conflict || hasReceiptConflictSchema(f.Line) != f.Conflict || hasDispatchAdmissionSchema(n) != dispatch || hasContinuationSchema(n) != continuation || hasRequestAuthoritySchema(n) {
			t.Fatalf("%d feature mapping", n)
		}
		p := drainFormats[f.Promoted]
		if !p.Conflict || p.Base != f.Base || p.Scoped != f.Scoped || hasDispatchAdmissionSchema(f.Promoted) != dispatch || hasContinuationSchema(f.Promoted) != continuation {
			t.Fatalf("%d promotes to %d", n, f.Promoted)
		}
	}
	// Research's drain numbers 17-20 are scoped v1 here; 47 is unassigned.
	for _, n := range []int{17, 18, 19, 20, 47} {
		if isDrainFormat(n) {
			t.Fatalf("%d read as drain", n)
		}
	}
	if drainCreationFormat(false, false, false, false) != 31 || drainCreationFormat(true, false, false, false) != 32 || drainCreationFormat(false, true, false, false) != 35 || drainCreationFormat(true, true, false, false) != 36 ||
		drainCreationFormat(false, false, true, false) != 39 || drainCreationFormat(false, true, true, false) != 43 || drainCreationFormat(false, false, true, true) != 41 || drainCreationFormat(false, true, true, true) != 45 {
		t.Fatal("creation numbers moved")
	}
}

func TestCreateDefaultsToDrainOnlyWhereALineExists(t *testing.T) {
	p, c := invocationFixture(t, "succeeded", 1)
	p.Composition = &c
	path := t.TempDir() + "/default.sqlite"
	s, err := Create(t.Context(), path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	n, err := storedSchemaNumber(t.Context(), s.conn)
	if err != nil || n != compositionDrainSchema {
		t.Fatalf("default composition format %d, %v", n, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}

	// Dispatch admissions have a v2 line since ALN-52; request authority
	// admits no templates and keeps v1.
	withDispatch := c
	withDispatch.RecordDispatchAdmissions = true
	if v := defaultCompositionVersion(withDispatch); v != compositionDrainProtocolVersion {
		t.Fatalf("dispatch-admission default %q", v)
	}
	p.Composition = &withDispatch
	s, err = Create(t.Context(), t.TempDir()+"/dispatch.sqlite", p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if n, err = storedSchemaNumber(t.Context(), s.conn); err != nil || n != dispatchDrainSchema {
		t.Fatalf("dispatch-admission format %d, %v", n, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	withAuthority := c
	withAuthority.RequestAuthority = RequestAuthorityVersion
	if v := defaultCompositionVersion(withAuthority); v != compositionProtocolVersion {
		t.Fatalf("request-authority default %q", v)
	}
	withAuthority.Version = compositionDrainProtocolVersion
	p.Composition = &withAuthority
	if _, err = Create(t.Context(), t.TempDir()+"/refused.sqlite", p, DefaultLimits()); !errors.Is(err, ErrVersion) {
		t.Fatalf("v2 with request authority: %v", err)
	}
}
