package schema

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

// WorstListBytes returns the smallest list MaxBytes under which any items
// valid rows of element always fit. Use it to size a list that a model or
// another untrusted source fills: an Append that passes the item bound but
// not the byte bound fails the run's step, so the bound must cover the worst
// case, not the typical one.
//
// The list byte bound counts the canonical JSON of each row, the encoding of
// map[string]Value with HTML escaping, so one byte of a string can cost six
// ('<' is written <). The worst row therefore holds every string at its
// MaxBytes in such characters (or its longest Enum value), every int at
// math.MinInt64 and every bool false. The result is
// 2 + items*row + (items-1), for the brackets, rows and commas. It is an upper
// bound, not a tight one.
//
// element must hold scalar fields only, as list elements do, and items must
// be positive.
func WorstListBytes(element Record, items int) (int, error) {
	if items < 1 || len(element) == 0 {
		return 0, fmt.Errorf("worst list bytes: positive items and a non-empty element required")
	}
	row := make(map[string]Value, len(element))
	for name, f := range element {
		switch f.Kind {
		case "string":
			text := strings.Repeat("<", f.MaxBytes)
			if len(f.Enum) > 0 {
				text = longestEncoded(f.Enum)
			}
			row[name] = Text(text)
		case "int":
			row[name] = Int(math.MinInt64)
		case "bool":
			row[name] = Bool(false)
		default:
			return 0, fmt.Errorf("worst list bytes: field %q: scalar field required", name)
		}
	}
	raw, err := json.Marshal(row)
	if err != nil {
		return 0, err
	}
	w := len(raw)
	if w > (math.MaxInt-1)/items-1 {
		return 0, fmt.Errorf("worst list bytes: overflow")
	}
	return 2 + items*w + items - 1, nil
}

func longestEncoded(values []string) string {
	best, size := "", -1
	for _, v := range values {
		raw, _ := json.Marshal(v)
		if len(raw) > size {
			best, size = v, len(raw)
		}
	}
	return best
}
