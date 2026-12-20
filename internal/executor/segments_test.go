package executor

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
)

func TestSplitJoinListsRoundTrip(t *testing.T) {
	for _, raw := range []string{
		`{"PC":3,"Data":{"x":{"Kind":"string","Number":0,"Text":"a","Flag":false}},"Status":"open"}`,
		`{"Data":{"l":{"Kind":"list","Number":0,"Text":"","Flag":false,"List":[]}}}`,
		`{"Data":{"history":{"Kind":"list","Number":0,"Text":"","Flag":false,"List":[{"a":{"Kind":"string","Number":0,"Text":"x","Flag":false}},{"a":{"Kind":"string","Number":0,"Text":"[\"List\"]","Flag":false}}]}}}`,
		`[{"Kind":"list","List":[1,2]},{"Kind":"list","List":[3]},{"Kind":"string","Text":"List"}]`,
		`{"Kind":"list"}`,
		`{"Kind":"list","List":null}`,
		`{"a":{"Kind":"list","List":["x"]},"b":{"c":{"Kind":"list","List":["y","z"]}}}`,
	} {
		skeleton, lists, err := splitLists([]byte(raw))
		if err != nil {
			t.Fatalf("%s: %v", raw, err)
		}
		items := make([][][]byte, len(lists))
		for i, l := range lists {
			items[i] = l.items
		}
		back, err := joinLists(skeleton, items)
		if err != nil {
			t.Fatalf("%s: join: %v", raw, err)
		}
		if !bytes.Equal(back, []byte(raw)) {
			t.Fatalf("round trip changed %s into %s", raw, back)
		}
		if _, err = joinLists(skeleton, append(items, nil)); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("%s: extra reference accepted: %v", raw, err)
		}
		if len(items) > 0 {
			if _, err = joinLists(skeleton, items[1:]); !errors.Is(err, ErrCorrupt) {
				t.Fatalf("%s: missing reference accepted: %v", raw, err)
			}
		}
	}
	_, lists, err := splitLists([]byte(`{"a":{"b":{"Kind":"list","List":[]}},"c":{"0":{"Kind":"list","List":[]}}}`))
	if err != nil || len(lists) != 2 || lists[0].name != "b" || lists[1].name != "c" {
		t.Fatalf("list names %+v %v", lists, err)
	}
	for _, bad := range []string{`{"a":1}{}`, `{"a":1,"a":2}`, `{`} {
		if _, _, err = splitLists([]byte(bad)); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("%s accepted: %v", bad, err)
		}
	}
}

// A rolled-back write leaves the writer cache ahead of the committed rows;
// the next write must notice, reload, and still produce a consistent segment.
func TestSegmentCacheSurvivesRollback(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "seg.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(listSegmentSchema); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	run := RunID{"agent", 1}
	cache := segmentCache{}
	doc := func(n int, tag string) []byte {
		var b bytes.Buffer
		b.WriteString(`{"history":{"Kind":"list","List":[`)
		for i := range n {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprintf(&b, `"%s%d"`, tag, i)
		}
		b.WriteString(`]}}`)
		return b.Bytes()
	}
	write := func(name string, raw []byte, commit bool) []byte {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		skeleton, err := storeDocument(ctx, tx, cache, run, name, raw)
		if err != nil {
			t.Fatal(err)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		return skeleton
	}
	read := func(name string, skeleton, want []byte) {
		got, err := joinDocument(ctx, db, name, skeleton)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("%s: %s %v", name, got, err)
		}
	}
	// Every committed document must read back straight after its commit,
	// before any later write can repair a short segment (TE-20261217-1).
	type committed struct {
		name           string
		skeleton, want []byte
	}
	var done []committed
	commit := func(name string, raw []byte) []byte {
		s := write(name, raw, true)
		done = append(done, committed{name, s, raw})
		for _, d := range done {
			read(d.name, d.skeleton, d.want)
		}
		return s
	}
	commit("d1", doc(2, "a"))
	write("lost", doc(4, "a"), false) // cache now claims 4 items
	commit("d2", doc(3, "a"))
	write("lost2", doc(5, "b"), false) // cache now claims a new segment
	commit("d3", doc(4, "a"))
	commit("d4", doc(2, "c")) // diverges: a second segment
	var segments, items int
	if err = db.QueryRow("SELECT (SELECT count(*) FROM list_segments),(SELECT count(*) FROM list_items)").Scan(&segments, &items); err != nil {
		t.Fatal(err)
	}
	if segments != 2 || items != 6 {
		t.Fatalf("%d segments, %d items; want 2 and 6", segments, items)
	}
	// A cold cache (a reopened store) continues the newest segment.
	cache = segmentCache{}
	commit("d5", doc(3, "c"))
	if err = db.QueryRow("SELECT count(*) FROM list_segments").Scan(&segments); err != nil || segments != 2 {
		t.Fatalf("cold cache opened segment %d: %v", segments, err)
	}
}

// Create picks the list-segment twin of every admission-log line by default.
// WithoutListSegments keeps the log format, WithoutAdmissionLog keeps the
// format without a log, and asking for both ListSegments and
// WithoutListSegments is refused.
func TestListSegmentsAreTheCreateDefault(t *testing.T) {
	for _, tc := range []struct{ body, logged, twin int }{
		{SchemaVersion, ordinaryLogSchema, ordinarySegmentSchema},
		{SchemaVersion + assetScopeFormatOffset, scopedOrdinaryLogSchema, scopedOrdinarySegmentSchema},
		{compositionDrainSchema, compositionDrainLogSchema, compositionDrainSegmentSchema},
		{reconciliationDrainSchema, reconciliationDrainLogSchema, reconciliationDrainSegmentSchema},
		{scopedCompositionDrainSchema, scopedCompositionDrainLogSchema, scopedCompositionDrainSegmentSchema},
	} {
		t.Run(fmt.Sprint(tc.body), func(t *testing.T) {
			for _, c := range []struct {
				name   string
				adjust func(*Provision)
				want   int
			}{
				{"default", func(*Provision) {}, tc.twin},
				{"WithoutListSegments", func(p *Provision) { p.WithoutListSegments = true }, tc.logged},
				{"WithoutAdmissionLog", func(p *Provision) { p.WithoutAdmissionLog = true }, tc.body},
			} {
				path := filepath.Join(t.TempDir(), c.name+".sqlite")
				seedEffectWith(t, withListSegmentsForTest(t.Context()), path, tc.body, identity("client", 1, 1, 0), c.adjust)
				if schema, user := schemaPairAt(t, path); schema != c.want || user != c.want {
					t.Fatalf("%s: created %d/%d, want %d", c.name, schema, user, c.want)
				}
				replayOK(t, path)
			}
		})
	}
	p := externalProvision(t, "http://127.0.0.1:1", "non-idempotent")
	p.ListSegments, p.WithoutListSegments = true, true
	if s, err := Create(withListSegmentsForTest(t.Context()), filepath.Join(t.TempDir(), "both.sqlite"), p, DefaultLimits()); !errors.Is(err, ErrVersion) {
		if s != nil {
			s.Close()
		}
		t.Fatalf("ListSegments with WithoutListSegments: %v", err)
	}
}

// Every segment line records a receipt, replays, and promotes by lookup on a
// conflicting receipt to its own conflict twin (126->129, ..., 134->135).
func TestListSegmentsCreateAndPromoteEveryLine(t *testing.T) {
	for _, tc := range []struct{ body, created, promoted int }{
		{SchemaVersion, ordinarySegmentSchema, ordinarySegmentConflictSchema},
		{SchemaVersion + assetScopeFormatOffset, scopedOrdinarySegmentSchema, scopedOrdinarySegmentConflictSchema},
		{compositionDrainSchema, compositionDrainSegmentSchema, compositionDrainSegmentConflictSchema},
		{reconciliationDrainSchema, reconciliationDrainSegmentSchema, reconciliationDrainSegmentConflictSchema},
		{scopedCompositionDrainSchema, scopedCompositionDrainSegmentSchema, scopedCompositionDrainSegmentConflictSchema},
	} {
		t.Run(fmt.Sprint(tc.created), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "effect.sqlite")
			id := identity("client", 1, 1, 0)
			seedEffectWith(t, withAdmissionLogForTest(t.Context()), path, tc.body, id, func(p *Provision) { p.ListSegments = true })
			if schema, user := schemaPairAt(t, path); schema != tc.created || user != tc.created {
				t.Fatalf("created %d/%d, want %d", schema, user, tc.created)
			}
			replayOK(t, path)
			s, err := Open(t.Context(), path, DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			a, err := loadExternalAttempt(t.Context(), s.conn, id)
			if err != nil {
				t.Fatal(err)
			}
			loser := receiptFor(a.Request)
			loser.Total = 10
			if err = s.recordExternalReceipt(t.Context(), a, loser); !errors.Is(err, ErrConflict) {
				t.Fatalf("conflicting receipt: %v", err)
			}
			requireAdmissionFormat(t, s.conn, tc.promoted, admissionLines[tc.promoted].lineage)
			if r := replayOK(t, path); len(r.ReceiptEvidence) != 1 {
				t.Fatalf("promoted report %+v", r)
			}
		})
	}
}
