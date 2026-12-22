package protocol

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
)

const externalKeyTag = "alan-protocol:external-key:enc-1"

// ProgramIdentity is the identity of a program document with these canonical
// bytes (ENC-11, ENC-20). It does not check them; DecodeProgram does.
func ProgramIdentity(canonical []byte) string {
	h := sha256.New()
	h.Write([]byte("alan-protocol:program:enc-1\x00"))
	h.Write(canonical)
	return "program:enc-1:sha256:" + hex.EncodeToString(h.Sum(nil))
}

// IntentIdentity names one effect request of a run (ENC-12).
func IntentIdentity(subject string, generation, sequence, ordinal int64) (string, error) {
	b, err := appendString([]byte{'['}, subject)
	if err != nil {
		return "", err
	}
	for _, n := range []int64{generation, sequence, ordinal} {
		if n < 0 || n > maxStructural {
			return "", invalid("ENC-18", "%d is not a structural integer", n)
		}
		b = strconv.AppendInt(append(b, ','), n, 10)
	}
	return string(append(b, ']')), nil
}

// ObservationIdentity names one observation (ENC-13). kind is input or
// adapter.
func ObservationIdentity(kind, logicalID string) (string, error) {
	return stringArray("observation", kind, logicalID)
}

// ExternalKey names one call to the outside world (ENC-14).
func ExternalKey(namespace, intentIdentity string) (string, error) {
	return stringArray(externalKeyTag, namespace, intentIdentity)
}

func stringArray(parts ...string) (string, error) {
	b := []byte{'['}
	for i, s := range parts {
		if i > 0 {
			b = append(b, ',')
		}
		var err error
		if b, err = appendString(b, s); err != nil {
			return "", err
		}
	}
	return string(append(b, ']')), nil
}

// CheckTransportIdentity applies the identifier limit to a transport identity.
// An external key is exempt when the identifiers it is made of are within the
// limit (ENC-24).
func CheckTransportIdentity(s string) error {
	err := CheckIdentifier(s)
	if err == nil {
		return nil
	}
	var parts []string
	var intent []json.RawMessage
	var subject string
	var numbers [3]int64
	if json.Unmarshal([]byte(s), &parts) != nil || len(parts) != 3 || parts[0] != externalKeyTag || CheckIdentifier(parts[1]) != nil ||
		json.Unmarshal([]byte(parts[2]), &intent) != nil || len(intent) != 4 || json.Unmarshal(intent[0], &subject) != nil || CheckIdentifier(subject) != nil {
		return err
	}
	for i := range numbers {
		if json.Unmarshal(intent[i+1], &numbers[i]) != nil {
			return err
		}
	}
	// Only the canonical spelling is an external key.
	id, e := IntentIdentity(subject, numbers[0], numbers[1], numbers[2])
	if e != nil || id != parts[2] {
		return err
	}
	if key, e := ExternalKey(parts[1], id); e != nil || key != s {
		return err
	}
	return nil
}

// CheckStructural checks a number that is written as a JSON number, such as
// an attempt epoch (ENC-18).
func CheckStructural(n int64) error {
	if n < 0 || n > maxStructural {
		return invalid("ENC-18", "%d is not a structural integer", n)
	}
	return nil
}
