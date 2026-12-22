package executor

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

// programTexts rewrites one valid program: each entry is the program under
// other bytes, and whether a literal reader could take it for something else.
func programTexts(t *testing.T) (texts map[string]string, ambiguous map[string]bool) {
	t.Helper()
	p := Program{Semantics: SemanticVersion, Code: []Instruction{{Op: "end", Outcome: "succeeded"}}}
	raw, _, err := EncodeProgram(p)
	if err != nil {
		t.Fatal(err)
	}
	edit := func(old, replacement string) string {
		if strings.Count(string(raw), old) != 1 {
			t.Fatalf("%q does not occur once in %s", old, raw)
		}
		return strings.Replace(string(raw), old, replacement, 1)
	}
	var spaced any
	if err = json.Unmarshal(raw, &spaced); err != nil {
		t.Fatal(err)
	}
	indented, err := json.MarshalIndent(spaced, "", " ") // other key order, too
	if err != nil {
		t.Fatal(err)
	}
	outcome := `"Outcome":"succeeded"`
	texts = map[string]string{
		"own encoding":           string(raw),
		"whitespace and order":   string(indented),
		"omitted zero fields":    `{"Semantics":"` + SemanticVersion + `","Code":[{"Op":"end",` + outcome + `}]}`,
		"repeated key":           edit(outcome, `"Outcome":"failed",`+outcome),
		"key repeated in a case": edit(outcome, `"outcome":"failed",`+outcome),
		"wrong case":             edit(outcome, `"outcome":"succeeded"`),
	}
	ambiguous = map[string]bool{"repeated key": true, "key repeated in a case": true, "wrong case": true}
	return texts, ambiguous
}

func programTextProvision(raw string) Provision {
	id := programHash([]byte(raw))
	return Provision{
		Programs: []Artifact{{ID: id, Semantics: SemanticVersion, Bytes: []byte(raw)}},
		Subjects: []Subject{{ID: "r", Owner: "o", Generation: 1, Revision: 1}},
		Runs:     []InitialRun{{ID: RunID{"r", 1}, ProgramID: id, Projection: Projection{Status: "open", Data: map[string]Value{}}}},
	}
}

func TestProgramTextCreate(t *testing.T) {
	texts, ambiguous := programTexts(t)
	settlement := func(release, peer bool) func(*Provision) {
		return func(p *Provision) { p.UnknownRelease, p.PeerSettlement = release, peer }
	}
	strict := withAdmissionOrderForTest(t.Context())
	for name, format := range map[string]struct {
		ctx    context.Context
		option func(*Provision)
		strict bool
	}{
		"ordinary":                    {strict, settlement(false, false), true},
		"release":                     {strict, settlement(true, false), true},
		"peer settlement":             {strict, settlement(false, true), true},
		"both":                        {strict, settlement(true, true), true},
		"list segments":               {withListSegmentsForTest(t.Context()), settlement(false, false), false},
		"admission log":               {withAdmissionLogForTest(t.Context()), settlement(false, false), false},
		"no log":                      {t.Context(), settlement(false, false), false},
		"release before the log form": {t.Context(), settlement(true, false), false},
	} {
		for text, raw := range texts {
			t.Run(name+"/"+text, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "s.sqlite")
				p := programTextProvision(raw)
				format.option(&p)
				s, err := Create(format.ctx, path, p, DefaultLimits())
				if format.strict && ambiguous[text] {
					if err == nil {
						s.Close()
						t.Fatal("created a store with an ambiguous program")
					}
					if errors.Is(err, ErrCorrupt) || !strings.Contains(err.Error(), "program text") {
						t.Fatalf("refused for another reason: %v", err)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
				if s, err = Open(t.Context(), path, DefaultLimits()); err != nil {
					t.Fatal(err)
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
}

// Text with invalid Unicode, and names that differ only in case.
func TestProgramTextUnicodeAndNames(t *testing.T) {
	p := Program{Semantics: SemanticVersion, Code: []Instruction{
		{Op: "assign", Updates: map[string]Operand{"x\uFFFD": Lit(Text("a")), "X\u00e9": Lit(Text("b")), "x\u00e9": Lit(Text("c"))}},
		{Op: "end", Outcome: "succeeded"},
	}}
	own, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	text := string(own)
	if !strings.Contains(text, "\uFFFD") {
		t.Fatalf("no replacement character in %s", text)
	}
	for name, c := range map[string]struct {
		raw string
		ok  bool
	}{
		"names that differ in case": {" " + text, true},
		"escaped character":         {strings.Replace(text, "\uFFFD", `\ufffd`, 1), true},
		"lone surrogate":            {strings.Replace(text, "\uFFFD", `\ud800`, 1), false},
		"invalid UTF-8":             {strings.Replace(text, "\uFFFD", "\xff", 1), false},
	} {
		var got Program
		if err := decode([]byte(c.raw), &got); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := strictProgramText([]byte(c.raw), got); (err == nil) != c.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A strict store that already holds an ambiguous program is corrupt. The row is
// written past Create, with the ID its bytes have.
func TestProgramTextRetained(t *testing.T) {
	texts, ambiguous := programTexts(t)
	for text, raw := range texts {
		if text == "own encoding" {
			continue // the store's own program
		}
		t.Run(text, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.sqlite")
			s, err := Create(withAdmissionOrderForTest(t.Context()), path, programTextProvision(texts["own encoding"]), DefaultLimits())
			if err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = db.Exec("INSERT INTO programs VALUES(?,?,?)", programHash([]byte(raw)), SemanticVersion, []byte(raw))
			if err = errors.Join(err, db.Close()); err != nil {
				t.Fatal(err)
			}
			_, replayed := Replay(t.Context(), path, DefaultLimits())
			s, opened := Open(t.Context(), path, DefaultLimits())
			if opened == nil {
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for call, err := range map[string]error{"Replay": replayed, "Open": opened} {
				if ambiguous[text] && !errors.Is(err, ErrCorrupt) || !ambiguous[text] && err != nil {
					t.Errorf("%s: %v", call, err)
				}
			}
		})
	}
}
