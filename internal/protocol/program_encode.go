package protocol

import "strconv"

// Members are written in canonical order, which for these ASCII names is
// alphabetical.

func (p Program) append(b []byte) ([]byte, error) {
	b = append(b, `{"code":[`...)
	var err error
	for i, in := range p.Code {
		if i > 0 {
			b = append(b, ',')
		}
		if b, err = in.append(b); err != nil {
			return nil, err
		}
	}
	if b, err = appendObject(append(b, `],"effects":`...), p.Effects, appendEffect); err != nil {
		return nil, err
	}
	if b, err = appendObject(append(b, `,"inputs":`...), p.Inputs, appendRecord); err != nil {
		return nil, err
	}
	if b, err = appendRecord(append(b, `,"output":`...), p.Output); err != nil {
		return nil, err
	}
	return append(b, `,"semantics":"`+ProgramSemantics+`"}`...), nil
}

func appendEffect(b []byte, e Effect) ([]byte, error) {
	b, err := appendString(append(b, `{"capability":`...), e.Capability)
	if err != nil {
		return nil, err
	}
	if b, err = appendRecord(append(b, `,"input":`...), e.Input); err != nil {
		return nil, err
	}
	if b, err = appendRecord(append(b, `,"output":`...), e.Output); err != nil {
		return nil, err
	}
	return append(b, '}'), nil
}

func appendRecord(b []byte, r Record) ([]byte, error) { return appendObject(b, r, appendFieldType) }

func appendFieldType(b []byte, f FieldType) ([]byte, error) {
	b = append(b, '{')
	var err error
	if len(f.Allowed) > 0 {
		b = append(b, `"allowed":[`...)
		for i, s := range f.Allowed {
			if i > 0 {
				b = append(b, ',')
			}
			if b, err = appendString(b, s); err != nil {
				return nil, err
			}
		}
		b = append(b, `],`...)
	}
	if b, err = appendString(append(b, `"kind":`...), string(f.Kind)); err != nil {
		return nil, err
	}
	if f.Kind == StrKind || f.MaxBytes != 0 {
		b = strconv.AppendInt(append(b, `,"max_bytes":`...), int64(f.MaxBytes), 10)
	}
	return append(b, '}'), nil
}

func appendOperand(b []byte, a Operand) ([]byte, error) {
	var err error
	if a.Ref == "" {
		b, err = appendValue(append(b, `{"lit":`...), a.Lit)
		if err == nil && a.Offset != 0 {
			b = appendOffset(append(b, ','), a.Offset)
		}
	} else {
		b = append(b, '{')
		if a.Offset != 0 {
			b = append(appendOffset(b, a.Offset), ',')
		}
		b, err = appendString(append(b, `"ref":`...), a.Ref)
	}
	if err != nil {
		return nil, err
	}
	return append(b, '}'), nil
}

func appendOffset(b []byte, n int64) []byte {
	return append(strconv.AppendInt(append(b, `"offset":"`...), n, 10), '"')
}

// members writes an instruction's members one after another.
type members struct {
	b   []byte
	err error
}

func add[T any](m *members, name string, v T, write func([]byte, T) ([]byte, error)) {
	if m.err != nil {
		return
	}
	if m.b[len(m.b)-1] != '{' {
		m.b = append(m.b, ',')
	}
	m.b = append(append(append(m.b, '"'), name...), `":`...)
	m.b, m.err = write(m.b, v)
}

func appendIndex(b []byte, n int) ([]byte, error) { return strconv.AppendInt(b, int64(n), 10), nil }

func appendNames(b []byte, names map[string]string) ([]byte, error) {
	return appendObject(b, names, appendString)
}

func appendOperands(b []byte, m map[string]Operand) ([]byte, error) {
	return appendObject(b, m, appendOperand)
}

func (in Instruction) append(b []byte) ([]byte, error) {
	m := &members{b: append(b, '{')}
	op := func() { add(m, "op", in.Op, appendString) }
	switch in.Op {
	case "set":
		add(m, "a", in.A, appendOperand)
		add(m, "dst", in.Dst, appendString)
		op()
	case "add":
		add(m, "a", in.A, appendOperand)
		add(m, "b", in.B, appendOperand)
		add(m, "dst", in.Dst, appendString)
		op()
	case "branch":
		add(m, "a", in.A, appendOperand)
		add(m, "b", in.B, appendOperand)
		op()
		add(m, "otherwise", in.Otherwise, appendIndex)
		add(m, "target", in.Target, appendIndex)
	case "jump":
		op()
		add(m, "target", in.Target, appendIndex)
	case "request":
		add(m, "dst", in.Dst, appendString)
		add(m, "effect", in.Effect, appendString)
		op()
		add(m, "payload", in.Payload, appendOperands)
	case "receive":
		add(m, "bind", in.Bind, appendNames)
		add(m, "obligation", in.Obligation, appendString)
		op()
	case "await":
		add(m, "bind", in.Bind, appendNames)
		add(m, "effect", in.Effect, appendString)
		op()
		add(m, "request", in.Request, appendString)
	case "end":
		op()
		add(m, "outcome", in.Outcome, appendString)
	default:
		return nil, invalid("PROG-3", "unknown instruction")
	}
	if m.err != nil {
		return nil, m.err
	}
	return append(m.b, '}'), nil
}
