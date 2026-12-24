package executor

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	recordschema "github.com/Bourne-Intelligence-Group/alan/schema"
)

// OversizedResult is a declared effect whose largest allowed result might not
// fit the bound on a retained record. A result over the bound cannot be
// retained, so its call stays unresolved although it was made. The two sizes
// are estimates that include an allowance for identities, and not response
// evidence or usage that an adapter adds.
type OversizedResult struct {
	// Program is the artifact ID.
	Program, Effect, Capability string
	// PlainBytes is the retained size of the largest result whose text needs
	// no JSON escape. When it is over Limit, ordinary text can be too large.
	PlainBytes int
	// EscapedBytes is the same with text that JSON writes in six bytes for
	// each byte, such as '<' or a control character.
	EscapedBytes int
	// Limit is Limits.MaxObservationBytes.
	Limit int
}

// resultEnvelopeBytes allows for what a result record holds besides the
// payload fields: digest, identities, dispositions and usage counts.
const resultEnvelopeBytes = 2048

// OversizedResults lists the effects in p whose declared output allows a
// result over l.MaxObservationBytes, by program and effect name. It is advice:
// Create accepts such a program, whose real results may be small. A protocol
// store has fixed limits and records an oversized answer as schema_invalid, so
// it has none.
func OversizedResults(p Provision, l Limits) ([]OversizedResult, error) {
	if p.Protocol != "" {
		return nil, nil
	}
	var out []OversizedResult
	for _, a := range p.Programs {
		var program Program
		if err := decode(a.Bytes, &program); err != nil {
			return nil, fmt.Errorf("program %s: %w", a.ID, err)
		}
		if program.Author == nil {
			continue
		}
		for name, e := range program.Author.Effects {
			plain, err := retainedResultBytes(e.Output.Record, 1)
			if err != nil {
				return nil, err
			}
			escaped, err := retainedResultBytes(e.Output.Record, 6)
			if err != nil {
				return nil, err
			}
			if escaped > l.MaxObservationBytes {
				out = append(out, OversizedResult{Program: a.ID, Effect: name, Capability: e.Capability, PlainBytes: plain, EscapedBytes: escaped, Limit: l.MaxObservationBytes})
			}
		}
	}
	slices.SortFunc(out, func(a, b OversizedResult) int {
		return strings.Compare(a.Program+"\x00"+a.Effect, b.Program+"\x00"+b.Effect)
	})
	return out, nil
}

// retainedResultBytes is the size of a result record with every string at its
// bound and perByte JSON bytes for each byte of text. The record holds the
// fields twice: as the adapter sent them, and as the program sees them.
func retainedResultBytes(output recordschema.Record, perByte int) (int, error) {
	size := 0
	for name, f := range output {
		key, err := json.Marshal(name)
		if err != nil {
			return 0, err
		}
		v := recordschema.Default(f)
		text := 0
		switch {
		case f.Kind == "int":
			v = Int(-1 << 63)
		case f.Kind == "list": // MaxBytes counts the JSON of its rows already
			text = f.MaxBytes
		case f.Kind == "string" && len(f.Enum) > 0:
			for _, s := range f.Enum {
				b, err := json.Marshal(s)
				if err != nil {
					return 0, err
				}
				text = max(text, len(b)-2)
			}
		case f.Kind == "string":
			text = f.MaxBytes * perByte
		}
		b, err := json.Marshal(v)
		if err != nil {
			return 0, err
		}
		size += len(key) + len(b) + text + 2 // colon and comma
	}
	return resultEnvelopeBytes + 2*size, nil
}

// resultSizeError explains a result that is too large to retain. The adapter
// answered, so the call may have acted.
func resultSizeError(a AdapterAttempt, r AdapterResult, limit int, cause error) error {
	if !errors.Is(cause, ErrLimit) {
		return fmt.Errorf("%w: result size: %w", ErrAdapterOutput, cause)
	}
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("%w: result size: %w", ErrAdapterOutput, err)
	}
	return fmt.Errorf("%w: the result of effect %q (capability %q) takes %d bytes to retain, over the bound of %d (Limits.MaxObservationBytes; the payload is kept twice, as JSON). Nothing was retained. The call may have acted, stays unresolved and is not sent again: %w",
		ErrAdapterOutput, a.Intent.Obligation, a.Intent.Target, len(b), limit, cause)
}
