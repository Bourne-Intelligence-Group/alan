package schema

import (
	"math"
	"strings"
	"testing"
)

func TestWorstListBytesIsExactForWorstRows(t *testing.T) {
	element := Record{
		"turn": {Kind: "int"},
		"kind": {Kind: "string", MaxBytes: 16, Enum: []string{"proposal", "result"}},
		"text": {Kind: "string", MaxBytes: 40},
		"ok":   {Kind: "bool"},
	}
	worst := map[string]Value{
		"turn": Int(math.MinInt64),
		"kind": Text("proposal"),
		"text": Text(strings.Repeat("<", 40)),
		"ok":   Bool(false),
	}
	for _, items := range []int{1, 2, 7} {
		bound, err := WorstListBytes(element, items)
		if err != nil {
			t.Fatal(err)
		}
		fill := func(maxBytes int) error {
			f := Field{Kind: "list", MaxItems: items, MaxBytes: maxBytes, Element: element}
			v := List()
			for range items {
				if v, err = f.Append(v, worst); err != nil {
					return err
				}
			}
			return nil
		}
		if err := fill(bound); err != nil {
			t.Fatalf("items=%d bound=%d: worst rows overflow: %v", items, bound, err)
		}
		// The worst row is reachable, so one byte less must overflow.
		if err := fill(bound - 1); err == nil || !strings.Contains(err.Error(), "list byte bound") {
			t.Fatalf("items=%d bound-1=%d: want list byte bound, got %v", items, bound-1, err)
		}
	}
}

func TestWorstListBytesRefusesBadInput(t *testing.T) {
	if _, err := WorstListBytes(Record{"a": {Kind: "int"}}, 0); err == nil {
		t.Fatal("zero items accepted")
	}
	if _, err := WorstListBytes(Record{}, 1); err == nil {
		t.Fatal("empty element accepted")
	}
	nested := Record{"l": {Kind: "list", MaxItems: 1, MaxBytes: 64, Element: Record{"a": {Kind: "int"}}}}
	if _, err := WorstListBytes(nested, 1); err == nil {
		t.Fatal("list field accepted")
	}
}
