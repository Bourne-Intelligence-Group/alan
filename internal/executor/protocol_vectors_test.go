package executor

// Loading protocol vectors, and converting protocol 0.1 values to and from this
// runtime's value type.

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/internal/protocol"
	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

type pVector struct {
	Path     string
	ID       string
	Level    string
	Programs map[string]map[string]any
	Answers  []map[string]any
	Steps    []map[string]any
}

// loadProtocolVector reads a vector and expands the vector-file generators
// $text and $list (alan-protocol schema/README.md, "Generated text and lists").
func loadProtocolVector(t *testing.T, path string) pVector {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	m := pExpand(doc).(map[string]any)
	v := pVector{Path: path, ID: m["vector"].(string), Level: m["level"].(string), Programs: map[string]map[string]any{}}
	for name, p := range m["programs"].(map[string]any) {
		v.Programs[name] = p.(map[string]any)
	}
	if w, ok := m["world"].(map[string]any); ok {
		for _, a := range w["answers"].([]any) {
			v.Answers = append(v.Answers, a.(map[string]any))
		}
	}
	for _, s := range m["steps"].([]any) {
		v.Steps = append(v.Steps, s.(map[string]any))
	}
	return v
}

func pExpand(x any) any {
	switch v := x.(type) {
	case map[string]any:
		if len(v) == 1 {
			if parts, ok := v["$text"].([]any); ok {
				var b strings.Builder
				for _, p := range parts {
					pair := p.([]any)
					b.WriteString(strings.Repeat(pair[0].(string), int(pair[1].(float64))))
				}
				return b.String()
			}
			if parts, ok := v["$list"].([]any); ok {
				out := []any{}
				for _, p := range parts {
					pair := p.([]any)
					for i := 0; i < int(pair[1].(float64)); i++ {
						out = append(out, pExpand(pair[0]))
					}
				}
				return out
			}
		}
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = pExpand(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = pExpand(e)
		}
		return out
	}
	return x
}

// pValue converts a protocol value ({"int": "5"}, {"str": "x"}, {"bool": b})
// into a Go value.
func pValue(x any) (Value, error) {
	m, ok := x.(map[string]any)
	if !ok || len(m) != 1 {
		return Value{}, fmt.Errorf("not a protocol value: %v", x)
	}
	for k, e := range m {
		switch k {
		case "int":
			s, _ := e.(string)
			var n int64
			if _, err := fmt.Sscan(s, &n); err != nil || fmt.Sprint(n) != s {
				return Value{}, fmt.Errorf("integer %q", s)
			}
			return Int(n), nil
		case "str":
			s, ok := e.(string)
			if !ok {
				return Value{}, fmt.Errorf("string %v", e)
			}
			return Text(s), nil
		case "bool":
			b, ok := e.(bool)
			if !ok {
				return Value{}, fmt.Errorf("bool %v", e)
			}
			return recordschema.Bool(b), nil
		}
	}
	return Value{}, fmt.Errorf("unknown value kind in %v", x)
}

// pFromValue converts a Go value back into the protocol form.
func pFromValue(v Value) any {
	switch v.Kind {
	case "int":
		return map[string]any{"int": fmt.Sprint(v.Number)}
	case "string":
		return map[string]any{"str": v.Text}
	case "bool":
		return map[string]any{"bool": v.Flag}
	}
	return map[string]any{"go-kind": v.Kind}
}

func pPayload(x any) (map[string]Value, error) {
	out := map[string]Value{}
	m, ok := x.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("payload is not an object")
	}
	for k, e := range m {
		v, err := pValue(e)
		if err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, nil
}

func pIndex(x any) int {
	n, _ := x.(float64)
	return int(n)
}

// pProgram writes a vector's program document in its canonical bytes and
// addresses it by the protocol's identity. It checks nothing: whether the
// document is a program is for the runtime to say.
func pProgram(doc map[string]any) (Artifact, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return Artifact{}, err
	}
	canonical := jsontext.Value(raw)
	if err = canonical.Canonicalize(); err != nil {
		return Artifact{}, err
	}
	return Artifact{ID: protocol.ProgramIdentity(canonical), Semantics: fmt.Sprint(doc["semantics"]), Bytes: canonical}, nil
}
