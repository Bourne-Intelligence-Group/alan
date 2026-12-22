package executor

// Strict reading of admission bundles (Phase 4K finding K1, Sprints ALN-92, port ALN-93).
//
// encoding/json matches object keys to struct fields case-insensitively,
// keeps the last of repeated keys, and replaces invalid UTF-8 and lone
// surrogate escapes with U+FFFD. Under validator v1 a bundle whose descriptor
// said "Capabilities":["search"],"capabilities":["calendar","search"] was
// admitted holding calendar, while a literal reading of the payload named
// only search. Validator v2 refuses any payload that a literal reader could
// read differently from the decoded bundle: invalid UTF-8, a lone surrogate
// escape, a key repeated exactly or case-insensitively in one object, or a
// key not spelled exactly as the field (or map key) it decoded into. Each
// admission records its validator, and replay checks an admission under the
// rules of the version it recorded, so v1 admissions in existing stores keep
// their meaning.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	templateValidatorV1 = "alan/template-validator/v1"
	templateValidatorV2 = "alan/template-validator/v2"
)

func knownTemplateValidator(v string) bool {
	return v == templateValidatorV1 || v == templateValidatorV2
}

// strictBundleText checks raw against the bundle it decoded into. It also
// refuses two keys of one object that differ only in case, map keys included.
func strictBundleText(raw []byte, decoded TemplateBundle) error {
	if err := strictText(raw, decoded, strings.ToLower); err != nil {
		return fmt.Errorf("bundle %w", err)
	}
	return nil
}

// strictText checks that raw reads literally as decoded, the value it decoded
// into. Two keys of one object are the same key when fold makes them equal.
// Its errors read after the name of what raw is.
func strictText(raw []byte, decoded any, fold func(string) string) error {
	if !utf8.Valid(raw) {
		return errors.New("is not valid UTF-8")
	}
	if hasLoneSurrogate(raw) {
		return errors.New("has a lone surrogate escape")
	}
	if err := noRepeatedKeys(raw, fold); err != nil {
		return err
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return err
	}
	var got, want any
	if err = json.Unmarshal(raw, &got); err != nil {
		return err
	}
	if err = json.Unmarshal(canonical, &want); err != nil {
		return err
	}
	return exactKeys(got, want, "")
}

// noRepeatedKeys refuses an object that names one key twice, after folding.
func noRepeatedKeys(raw []byte, fold func(string) string) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var walk func(depth int) error
	walk = func(depth int) error {
		if depth > 64 {
			return errors.New("nests too deeply")
		}
		tok, err := d.Token()
		if err != nil {
			return err
		}
		switch tok {
		case json.Delim('{'):
			seen := map[string]bool{}
			for d.More() {
				k, err := d.Token()
				if err != nil {
					return err
				}
				key, _ := k.(string)
				folded := fold(key)
				if seen[folded] {
					return fmt.Errorf("repeats key %q", key)
				}
				seen[folded] = true
				if err = walk(depth + 1); err != nil {
					return err
				}
			}
			_, err = d.Token()
			return err
		case json.Delim('['):
			for d.More() {
				if err = walk(depth + 1); err != nil {
					return err
				}
			}
			_, err = d.Token()
			return err
		}
		return nil
	}
	return walk(0)
}

// exactKeys requires every key of got to appear, spelled the same, at the same
// path of want, the canonical encoding of what got decoded into. A key that
// decoding matched case-insensitively, or a null for an omitted field, is
// refused.
func exactKeys(got, want any, path string) error {
	switch g := got.(type) {
	case map[string]any:
		w, _ := want.(map[string]any)
		for k, v := range g {
			wv, ok := w[k]
			if !ok {
				return fmt.Errorf("key %s.%s is not spelled as its field", path, k)
			}
			if err := exactKeys(v, wv, path+"."+k); err != nil {
				return err
			}
		}
	case []any:
		w, _ := want.([]any)
		if len(w) != len(g) {
			return fmt.Errorf("list %s changed length", path)
		}
		for i := range g {
			if err := exactKeys(g[i], w[i], path+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	}
	return nil
}

// hasLoneSurrogate reports a \uD800-\uDFFF escape that is not half of a
// surrogate pair. raw is valid UTF-8 JSON text.
func hasLoneSurrogate(raw []byte) bool {
	hex := func(s []byte) (rune, bool) {
		if len(s) < 4 {
			return 0, false
		}
		v, err := strconv.ParseUint(string(s[:4]), 16, 32)
		return rune(v), err == nil
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] != '\\' || i+1 >= len(raw) {
			continue
		}
		if raw[i+1] != 'u' {
			i++ // skip the escaped character, including an escaped backslash
			continue
		}
		v, ok := hex(raw[i+2:])
		if !ok {
			continue
		}
		switch {
		case v >= 0xD800 && v <= 0xDBFF:
			if i+12 > len(raw) || raw[i+6] != '\\' || raw[i+7] != 'u' {
				return true
			}
			w, ok := hex(raw[i+8:])
			if !ok || w < 0xDC00 || w > 0xDFFF {
				return true
			}
			i += 11
		case v >= 0xDC00 && v <= 0xDFFF:
			return true
		default:
			i += 5
		}
	}
	return false
}
