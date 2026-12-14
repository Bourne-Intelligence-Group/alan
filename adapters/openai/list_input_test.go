package openai_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/adapters/openai"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

func fixtureAdapter(t *testing.T, endpoint string) *openai.Adapter {
	t.Helper()
	a, err := openai.New(openai.Config{APIKey: "controlled-secret", Model: "controlled-model", Endpoint: endpoint, MaxOutputTokens: 10, MaxResponseBytes: 1000})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// TestScalarWireUnchangedByListSupport pins the wire bytes and digest of a
// scalar request to those produced before list input was accepted (alan
// 549828d), so prepared requests retained by existing stores are unaffected.
func TestScalarWireUnchangedByListSupport(t *testing.T) {
	a := fixtureAdapter(t, "http://127.0.0.1:1")
	in, _ := schema.Record{"instructions": {Kind: "string", MaxBytes: 100}, "q": {Kind: "string", MaxBytes: 100}, "n": {Kind: "int"}, "b": {Kind: "bool"}}.Retain()
	out, _ := schema.Record{"answer": {Kind: "string", MaxBytes: 100}, "tool": {Kind: "string", MaxBytes: 8, Enum: []string{"a", "b"}}}.Retain()
	p, err := a.Prepare(effects.Request{ID: "i", Key: "k", Capability: "model", Effect: "e", Input: in, Output: out,
		Payload: map[string]schema.Value{"instructions": schema.Text("do"), "q": schema.Text("x\"y"), "n": schema.Int(-7), "b": schema.Bool(true)}})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(p.Wire))
	if got := hex.EncodeToString(sum[:]); got != "16460874f6edeb380d03924e1b425fc332f97df1cd52eed1175c44c8cdb11b3f" {
		t.Fatalf("scalar wire changed: sha256 %s\n%s", got, p.Wire)
	}
	if p.Digest != "385a8e21b3e4246bcda0642532a7a542f83b72030b9b1db24c3699f2b5d51a0b" {
		t.Fatalf("scalar digest changed: %s", p.Digest)
	}
}

func TestPrepareEncodesListInput(t *testing.T) {
	a := fixtureAdapter(t, "http://127.0.0.1:1")
	row := schema.Record{"turn": {Kind: "int"}, "kind": {Kind: "string", MaxBytes: 16}, "ok": {Kind: "bool"}}
	in, _ := schema.Record{"instructions": {Kind: "string", MaxBytes: 100}, "task": {Kind: "string", MaxBytes: 100},
		"transcript": {Kind: "list", MaxItems: 4, MaxBytes: 1024, Element: row}}.Retain()
	out, _ := schema.Record{"tool": {Kind: "string", MaxBytes: 8, Enum: []string{"finish", "search"}}}.Retain()
	for _, c := range []struct {
		name string
		rows []map[string]schema.Value
		want string
	}{
		{"empty", nil, `{"task":"t","transcript":[]}`},
		{"rows in order", []map[string]schema.Value{
			{"turn": schema.Int(0), "kind": schema.Text("proposal"), "ok": schema.Bool(true)},
			{"turn": schema.Int(0), "kind": schema.Text("result"), "ok": schema.Bool(false)},
		}, `{"task":"t","transcript":[{"kind":"proposal","ok":true,"turn":0},{"kind":"result","ok":false,"turn":0}]}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, err := a.Prepare(effects.Request{ID: "i", Key: "k", Capability: "model", Effect: "propose", Input: in, Output: out,
				Payload: map[string]schema.Value{"instructions": schema.Text("do"), "task": schema.Text("t"), "transcript": schema.List(c.rows...)}})
			if err != nil {
				t.Fatal(err)
			}
			var body struct {
				Input []struct{ Role, Content string } `json:"input"`
			}
			if err := json.Unmarshal([]byte(p.Wire), &body); err != nil || len(body.Input) != 1 {
				t.Fatalf("wire %s: %v", p.Wire, err)
			}
			if body.Input[0].Content != c.want {
				t.Fatalf("user turn\n got %s\nwant %s", body.Input[0].Content, c.want)
			}
		})
	}
}
