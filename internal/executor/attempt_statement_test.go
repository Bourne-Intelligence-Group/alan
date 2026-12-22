//go:build integration

package executor

// ALN-137, receiving side: an input admission records the attempt that
// delivered it, FenceStatement reports it, and the admission log covers every
// input admission, fences and refusals included (alan-protocol 0.1.0 OP-ADMIT-1,
// EFF-4, EFF-18, EFF-24, REPLAY-9).

import (
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/internal/boundary"
)

func attemptStore(t *testing.T, ctx context.Context) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "attempt.sqlite")
	s, err := Create(ctx, path, orderProvision(t, "work", "work"), DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

func attemptInput(key string, attempt int64) Input {
	return Input{TransportID: key, LogicalID: key, Target: "r", Obligation: "work", Payload: map[string]Value{"number": Int(7)}, Attempt: attempt}
}

func TestAdmissionRecordsAttempt(t *testing.T) {
	s, path := attemptStore(t, withAdmissionOrderForTest(t.Context()))
	in := attemptInput("k", 3)
	first, err := s.AdmitInput(t.Context(), in)
	if err != nil || !first.Accepted {
		t.Fatalf("admit: %+v %v", first, err)
	}
	if again, err := s.AdmitInput(t.Context(), in); err != nil || !reflect.DeepEqual(again, first) {
		t.Fatalf("repeat: %+v %v", again, err)
	}
	for _, other := range []int64{0, 4} {
		if _, err := s.AdmitInput(t.Context(), attemptInput("k", other)); !errors.Is(err, ErrConflict) {
			t.Fatalf("attempt %d under the same key: %v, want ErrConflict", other, err)
		}
	}
	if _, err := s.AdmitInput(t.Context(), attemptInput("negative", -1)); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("negative attempt: %v, want ErrInvalid", err)
	}
	if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
	if _, err := Inspect(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
}

func TestFenceStatement(t *testing.T) {
	s, path := attemptStore(t, withAdmissionOrderForTest(t.Context()))
	if _, err := s.AdmitInput(t.Context(), attemptInput("admitted", 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdmitInput(t.Context(), attemptInput("no-attempt", 0)); err != nil {
		t.Fatal(err)
	}
	refused := attemptInput("refused", 3)
	refused.Obligation = "undeclared"
	if r, err := s.AdmitInput(t.Context(), refused); err != nil || r.Accepted {
		t.Fatalf("refused: %+v %v", r, err)
	}
	payload := map[string]Value{"number": Int(7)}
	for _, want := range []PeerStatement{
		{Issuer: s.Namespace(), Key: "admitted", Answer: PeerAdmitted, Subject: "r", Obligation: "work", Payload: payload, Attempt: 3},
		{Issuer: s.Namespace(), Key: "no-attempt", Answer: PeerAdmitted, Subject: "r", Obligation: "work", Payload: payload},
		{Issuer: s.Namespace(), Key: "refused", Answer: PeerRefused, Subject: "r", Obligation: "undeclared"},
		{Issuer: s.Namespace(), Key: "unseen", Answer: PeerFenced},
	} {
		for range 2 {
			if got, err := s.FenceStatement(t.Context(), want.Key); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("statement: got %+v %v, want %+v", got, err, want)
			}
		}
	}
	if _, err := s.AdmitInput(t.Context(), attemptInput("unseen", 3)); !errors.Is(err, ErrInputFenced) {
		t.Fatalf("admission under a fenced key: %v", err)
	}
	if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
		t.Fatal(err)
	}
}

// A format that cannot record an attempt refuses one rather than dropping it,
// and still fences.
func TestAttemptNeedsAdmissionOrderFormat(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"no log":        t.Context(),
		"log":           withAdmissionLogForTest(t.Context()),
		"list segments": withListSegmentsForTest(t.Context()),
	} {
		t.Run(name, func(t *testing.T) {
			s, path := attemptStore(t, ctx)
			if _, err := s.AdmitInput(t.Context(), attemptInput("k", 3)); !errors.Is(err, ErrVersion) {
				t.Fatalf("attempt: %v, want ErrVersion", err)
			}
			if _, err := s.AdmitInput(t.Context(), attemptInput("k", 0)); err != nil {
				t.Fatal(err)
			}
			st, err := s.FenceStatement(t.Context(), "k")
			if err != nil || st.Answer != PeerAdmitted || st.Attempt != 0 {
				t.Fatalf("statement %+v %v", st, err)
			}
			if st, err = s.FenceStatement(t.Context(), "f"); err != nil || st.Answer != PeerFenced {
				t.Fatalf("statement %+v %v", st, err)
			}
			if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAdmissionLogCoversInputAdmissions(t *testing.T) {
	cases := map[string]string{
		"fence deleted":              `DELETE FROM admissions WHERE transport_id='fenced'`,
		"refusal deleted":            `DELETE FROM admissions WHERE transport_id='refused'`,
		"refusal payload edited":     `UPDATE admissions SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'"Number":7','"Number":8') AS BLOB) WHERE transport_id='refused'`,
		"attempt edited":             `UPDATE admissions SET descriptor=CAST(replace(CAST(descriptor AS TEXT),'"Attempt":3','"Attempt":4') AS BLOB) WHERE transport_id='admitted'`,
		"admission without a record": `INSERT INTO admissions SELECT replace(id,'fenced','ghost'),domain,'ghost',CAST(replace(CAST(descriptor AS TEXT),'fenced','ghost') AS BLOB),CAST(replace(CAST(result AS TEXT),'fenced','ghost') AS BLOB),NULL FROM admissions WHERE transport_id='fenced'`,
	}
	for name, edit := range cases {
		t.Run(name, func(t *testing.T) {
			s, path := attemptStore(t, withAdmissionOrderForTest(t.Context()))
			if _, err := s.AdmitInput(t.Context(), attemptInput("admitted", 3)); err != nil {
				t.Fatal(err)
			}
			refused := attemptInput("refused", 3)
			refused.Obligation = "undeclared"
			if _, err := s.AdmitInput(t.Context(), refused); err != nil {
				t.Fatal(err)
			}
			if _, err := s.FenceInput(t.Context(), "fenced"); err != nil {
				t.Fatal(err)
			}
			if _, err := Replay(t.Context(), path, DefaultLimits()); err != nil {
				t.Fatal(err)
			}
			execOne(t, s, edit)
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := Replay(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("Replay: %v, want ErrCorrupt", err)
			}
			if o, err := Open(t.Context(), path, DefaultLimits()); !errors.Is(err, ErrCorrupt) {
				if o != nil {
					o.Close()
				}
				t.Fatalf("Open: %v, want ErrCorrupt", err)
			}
		})
	}
}

// The adapter is told the epoch of the owner that gated the call. An
// authorization can survive a crash, so its epoch is not the attempt.
func TestAdapterReceivesAttempt(t *testing.T) {
	path, id := releaseFixture(t, false)
	s := openRelease(t, path) // epoch 2
	var seen []int64
	registry := map[string]effects.Adapter{"model": callbackAdapter{
		prepare: func(r effects.Request) (effects.Prepared, error) {
			return effects.Prepared{Request: r, Protocol: "test/v1", MaxResponseBytes: 4096}, nil
		},
		execute: func(ctx context.Context, p effects.Prepared) effects.Candidate {
			seen = append(seen, effects.Attempt(ctx))
			// An adapter may compare the request with the one it prepared, as
			// openmeteo does, so the attempt must not travel in it.
			if want := effects.Freeze(effects.Prepared{Request: p.Request, Protocol: "test/v1", MaxResponseBytes: 4096}); !reflect.DeepEqual(p, want) {
				t.Errorf("Execute received %+v, want the prepared request %+v", p, want)
			}
			return effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "validated", Payload: map[string]Value{"answer": Text("ok")}}
		},
	}}
	crash := boundary.WithObserver(t.Context(), func(_ context.Context, e boundary.Event) error {
		if e.Boundary == "intent.authorized" {
			return errors.New("crash after authorization")
		}
		return nil
	})
	if _, err := s.prepareAdapterWork(crash, id, registry, time.Second); err == nil {
		t.Fatal("crash not injected")
	}
	s.Close()
	s = openRelease(t, path) // epoch 3
	defer s.Close()
	if _, err := s.Run(t.Context(), RunOptions{Adapters: registry, MaxSteps: 20, MaxDispatch: 20}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seen, []int64{3}) {
		t.Fatalf("attempts seen %v, want [3]", seen)
	}
	var retained string
	if err := s.conn.QueryRowContext(t.Context(), "SELECT CAST(descriptor AS TEXT) FROM adapter_attempts WHERE intent_id=?", id).Scan(&retained); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(retained, `"Attempt"`) {
		t.Fatal("the attempt entered the retained request, whose digest it must not change")
	}
	mustReplay(t, path)
}

// testdata/admission-order-v1-log.sqlite.gz is a format-136 store made by the
// development build fbad1245 (alan #118), whose log does not cover admissions.
// It holds an accepted input "k", a refused one "undeclared" and a fence
// "fenced". No release made such a store, but it must still open, run and
// replay, and it keeps the coverage it was created with.
func TestAdmissionOrderStoreWithoutAdmissionRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.sqlite")
	f, err := os.Open("testdata/admission-order-v1-log.sqlite.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := storedFormat(t, path); got != ordinaryOrderedSchema {
		t.Fatalf("format %d", got)
	}
	mustReplay(t, path)
	s, err := Open(t.Context(), path, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.AdmitInput(t.Context(), attemptInput("attempted", 3)); !errors.Is(err, ErrVersion) {
		t.Fatalf("attempt: %v, want ErrVersion", err)
	}
	if _, err = s.AdmitInput(t.Context(), attemptInput("later", 0)); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"k": PeerAdmitted, "undeclared": PeerRefused, "fenced": PeerFenced, "new": PeerFenced} {
		if st, err := s.FenceStatement(t.Context(), key); err != nil || st.Answer != want {
			t.Fatalf("%s: %+v %v", key, st, err)
		}
	}
	if _, err = s.Run(t.Context(), RunOptions{MaxSteps: 20, MaxDispatch: 20}); err != nil {
		t.Fatal(err)
	}
	if status := current(t, s, "r").Projection.Status; status != "succeeded" {
		t.Fatalf("run %s", status)
	}
	mustReplay(t, path)
}
