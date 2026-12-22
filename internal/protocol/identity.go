package protocol

import (
	"crypto/sha256"
	"encoding/hex"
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
