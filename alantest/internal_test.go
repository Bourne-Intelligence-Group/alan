package alantest

import (
	"reflect"
	"testing"
)

func TestExecutionsReportsARepeatedCall(t *testing.T) {
	e := &executions{seen: map[string]int{}}
	e.add("a")
	e.add("b")
	if got := e.repeated(); len(got) != 0 {
		t.Fatalf("repeated %v", got)
	}
	e.add("a")
	if got := e.repeated(); !reflect.DeepEqual(got, []string{"a x2"}) {
		t.Fatalf("repeated %v", got)
	}
}
