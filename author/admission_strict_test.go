package author

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/runtime"
	_ "github.com/mattn/go-sqlite3"
)

// idless returns the bundle of capTemplate(nil) with its descriptor ID
// removed, so that the admission computes the ID from what it decodes.
func idless(t *testing.T) string {
	t.Helper()
	var obj map[string]any
	if err := json.Unmarshal([]byte(bundleOf(t, capTemplate(t, nil, nil))), &obj); err != nil {
		t.Fatal(err)
	}
	delete(obj["Template"].(map[string]any), "ID")
	raw, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"Capabilities":null`) {
		t.Fatal("fixture changed")
	}
	return string(raw)
}

// K1 (Phase 4K, ALN-92): a descriptor key repeated in another case, or
// spelled differently from its field, would be decoded case-insensitively
// with the last value kept, so the admitted template could differ from a
// literal reading of the payload. Validator v2 refuses it. Formatting alone
// is still accepted.
func TestAdmissionRefusesAmbiguousBundle(t *testing.T) {
	base := idless(t)
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, []byte(base), "", "  "); err != nil {
		t.Fatal(err)
	}
	caseRepeat := strings.Replace(base, `"Capabilities":null`, `"Capabilities":null,"capabilities":["a"]`, 1)
	lower := strings.Replace(base, `"Capabilities":null`, `"capabilities":null`, 1)
	d, _ := triple(t, [3]string{pretty.String(), caseRepeat, lower}, wide)
	if !d["ok1"].Flag || d["ok2"].Flag || d["why2"].Text != "template_invalid" || d["ok3"].Flag || d["why3"].Text != "template_invalid" {
		t.Fatalf("%q %q %q", d["why1"].Text, d["why2"].Text, d["why3"].Text)
	}
	exactRepeat := strings.Replace(base, `"Capabilities":null`, `"Capabilities":null,"Capabilities":["a"]`, 1)
	nullOmitted := strings.Replace(base, `"Capabilities":null`, `"Capabilities":null,"Handoff":null`, 1)
	d, _ = triple(t, [3]string{exactRepeat, nullOmitted, base}, wide)
	if d["ok1"].Flag || d["why1"].Text != "template_invalid" || d["ok2"].Flag || d["why2"].Text != "template_invalid" || !d["ok3"].Flag {
		t.Fatalf("%q %q %q", d["why1"].Text, d["why2"].Text, d["why3"].Text)
	}
}

// Replay checks each admission under the validator it recorded. A store
// whose admissions recorded v1 still replays. Relabeling an admission's
// validator is detected whenever it would change the decision: the K1
// payload refused under v2 would be accepted under v1, so the recorded
// refusal no longer matches.
func TestReplayChecksRecordedValidator(t *testing.T) {
	base := idless(t)
	caseRepeat := strings.Replace(base, `"Capabilities":null`, `"Capabilities":null,"capabilities":["a"]`, 1)
	for name, c := range map[string]struct {
		edit       string
		replayFail bool
	}{
		"clean admissions relabeled v1 still replay": {`UPDATE template_admissions SET descriptor=replace(descriptor,'template-validator/v2','template-validator/v1') WHERE decision IN (1,3)`, false},
		"refused K1 payload relabeled v1 is caught":  {`UPDATE template_admissions SET descriptor=replace(descriptor,'template-validator/v2','template-validator/v1') WHERE decision=2`, true},
	} {
		t.Run(name, func(t *testing.T) {
			d, path := triple(t, [3]string{base, caseRepeat, base}, wide)
			if !d["ok1"].Flag || d["why2"].Text != "template_invalid" || !d["ok3"].Flag {
				t.Fatalf("%q %q %q", d["why1"].Text, d["why2"].Text, d["why3"].Text)
			}
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			res, err := db.ExecContext(t.Context(), c.edit)
			if err != nil {
				t.Fatal(err)
			}
			var changed int
			if err = db.QueryRowContext(t.Context(), `SELECT count(*) FROM template_admissions WHERE instr(descriptor,'template-validator/v1')>0`).Scan(&changed); err != nil || changed == 0 {
				t.Fatalf("edit changed nothing: %v", err)
			}
			_ = res
			if err = db.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = runtime.Replay(t.Context(), path, runtime.DefaultLimits())
			if (err != nil) != c.replayFail {
				t.Fatalf("replay err=%v, want failure %v", err, c.replayFail)
			}
		})
	}
}
