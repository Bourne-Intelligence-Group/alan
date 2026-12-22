package executor

import (
	"strings"
	"testing"
)

func TestHasLoneSurrogate(t *testing.T) {
	for raw, want := range map[string]bool{
		`"plain"`:    false,
		`"😀"`:        false,
		`"\ud800"`:   true,
		`"\ud800x"`:  true,
		`"\udc00"`:   true,
		`"\ud800A"`:  true,
		`"\\ud800"`:  false, // an escaped backslash, then text
		`"\\\ud800"`: true,
		`"A😀\\u"`:    false,
	} {
		if got := hasLoneSurrogate([]byte(raw)); got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

func TestNoRepeatedKeys(t *testing.T) {
	for raw, ok := range map[string]bool{
		`{"a":1,"b":{"a":2}}`:   true,
		`{"a":1,"a":2}`:         false,
		`{"Ab":1,"aB":2}`:       false,
		`[{"a":1},{"a":1}]`:     true,
		`{"x":[{"k":1,"K":2}]}`: false,
	} {
		if err := noRepeatedKeys([]byte(raw), strings.ToLower); (err == nil) != ok {
			t.Errorf("%s: err=%v", raw, err)
		}
	}
}
