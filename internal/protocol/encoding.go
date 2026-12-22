// Package protocol implements the canonical encoding enc-1 of alan-protocol
// 0.1: typed values, program documents, identities and the limits on one
// object (its chapters 02 and 08). It holds no store state. Comments cite the
// clauses they implement.
package protocol

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"
)

// Limits on one protocol object in version 0.1, all inclusive (ENC-22).
const (
	MaxProgramBytes    = 1 << 20
	MaxInstructions    = 32768
	MaxFields          = 128
	MaxAllowed         = 256
	MaxStringBytes     = 65536
	MaxPayloadBytes    = 256 << 10
	MaxDataBytes       = 1 << 20
	MaxIdentifierBytes = 256
	MaxDepth           = 16

	maxStructural = 1<<53 - 1 // ENC-18
)

// ErrInvalid is the protocol's error class invalid: the object is not a
// protocol object, whoever reads it. Every error of this package matches it.
var ErrInvalid = errors.New("invalid protocol object")

func invalid(clause, format string, args ...any) error {
	return fmt.Errorf("%w (%s): %s", ErrInvalid, clause, fmt.Sprintf(format, args...))
}

// Kind is the type of a value: its member name in the encoding (ENC-16).
type Kind string

const (
	IntKind  Kind = "int"
	StrKind  Kind = "str"
	BoolKind Kind = "bool"
)

// Value is one typed value (VAL-1). Only the member Kind names is meaningful,
// and the others are zero, so values compare with ==.
type Value struct {
	Kind Kind
	Int  int64
	Str  string
	Bool bool
}

func Int(n int64) Value  { return Value{Kind: IntKind, Int: n} }
func Str(s string) Value { return Value{Kind: StrKind, Str: s} }
func Bool(b bool) Value  { return Value{Kind: BoolKind, Bool: b} }

// checkCanonical reports whether raw is one JSON document in the canonical
// form of RFC 8785 (ENC-1, ENC-4, ENC-6, ENC-10) within the depth limit.
// Duplicate names and invalid Unicode have no canonical form.
func checkCanonical(raw []byte) error {
	if err := checkDepth(raw); err != nil {
		return err
	}
	canonical := jsontext.Value(bytes.Clone(raw)) // Canonicalize works in place
	if err := canonical.Canonicalize(); err != nil {
		return invalid("ENC-10", "%v", err)
	}
	if !bytes.Equal(canonical, raw) {
		return invalid("ENC-6", "the document is not in canonical form")
	}
	return nil
}

// checkDepth bounds nesting before anything recurses over the document. It
// counts brackets outside strings and leaves every other fault to the parser.
func checkDepth(raw []byte) error {
	depth, inString := 0, false
	for i := 0; i < len(raw); i++ {
		switch c := raw[i]; {
		case inString && c == '\\':
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{' || c == '[':
			if depth++; depth > MaxDepth {
				return invalid("ENC-22", "nesting is deeper than %d", MaxDepth)
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return nil
}

func appendString(b []byte, s string) ([]byte, error) {
	b, err := jsontext.AppendQuote(b, s)
	if err != nil {
		return nil, invalid("ENC-4", "%v", err)
	}
	return b, nil
}

// compareNames orders member names by UTF-16 code units (RFC 8785 3.2.3). It
// differs from the order of their UTF-8 bytes only between the characters
// from U+E000 to U+FFFF and those above.
func compareNames(a, b string) int {
	for a != "" && b != "" {
		ra, na := utf8.DecodeRuneInString(a)
		rb, nb := utf8.DecodeRuneInString(b)
		if ra != rb {
			return cmp.Or(cmp.Compare(firstUnit(ra), firstUnit(rb)), cmp.Compare(ra, rb))
		}
		a, b = a[na:], b[nb:]
	}
	return cmp.Compare(len(a), len(b))
}

func firstUnit(r rune) rune {
	if high, _ := utf16.EncodeRune(r); high != utf8.RuneError {
		return high
	}
	return r
}

func sortedNames[V any](m map[string]V) []string {
	return slices.SortedFunc(maps.Keys(m), compareNames)
}

// appendObject writes m with its names in canonical order.
func appendObject[V any](b []byte, m map[string]V, member func([]byte, V) ([]byte, error)) ([]byte, error) {
	b = append(b, '{')
	var err error
	for i, name := range sortedNames(m) {
		if i > 0 {
			b = append(b, ',')
		}
		if b, err = appendString(b, name); err != nil {
			return nil, err
		}
		if b, err = member(append(b, ':'), m[name]); err != nil {
			return nil, err
		}
	}
	return append(b, '}'), nil
}

func appendValue(b []byte, v Value) ([]byte, error) {
	switch v.Kind {
	case IntKind:
		b = append(b, `{"int":"`...)
		b = strconv.AppendInt(b, v.Int, 10)
		return append(b, `"}`...), nil
	case StrKind:
		b, err := appendString(append(b, `{"str":`...), v.Str)
		if err != nil {
			return nil, err
		}
		return append(b, '}'), nil
	case BoolKind:
		b = strconv.AppendBool(append(b, `{"bool":`...), v.Bool)
		return append(b, '}'), nil
	}
	return nil, invalid("ENC-16", "unknown value kind %q", v.Kind)
}

// EncodeValues writes a map from names to values, which is the encoding of
// both a payload and run data (ENC-23), and applies limit to it.
func EncodeValues(values map[string]Value, limit int) ([]byte, error) {
	for name := range values {
		if err := CheckIdentifier(name); err != nil {
			return nil, err
		}
	}
	b, err := appendObject(nil, values, appendValue)
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, invalid("ENC-22", "%d canonical bytes exceed %d", len(b), limit)
	}
	return b, nil
}

// DecodeValues reads a payload or run data of at most limit bytes. It refuses
// anything but the canonical form.
func DecodeValues(raw []byte, limit int) (map[string]Value, error) {
	doc, err := parse(raw, limit)
	if err != nil {
		return nil, err
	}
	return readValues(doc)
}

// CheckIdentifier applies the identifier limit (ENC-24).
func CheckIdentifier(s string) error {
	if s == "" || len(s) > MaxIdentifierBytes {
		return invalid("ENC-24", "an identifier has %d bytes, not 1 to %d", len(s), MaxIdentifierBytes)
	}
	if !utf8.ValidString(s) {
		return invalid("ENC-4", "an identifier is not valid UTF-8")
	}
	return nil
}
