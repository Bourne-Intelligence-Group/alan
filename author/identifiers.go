package author

import (
	"errors"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Validate every identifier emitted by a step, including unreachable code.
// JSON must preserve distinct Go names exactly rather than replacing bad UTF-8.
func checkStepIdentifiers(s Step) error {
	var required []string
	switch s.kind {
	case "set", "add", "append", "token":
		required = append(required, s.destination)
	case "label", "goto":
		required = append(required, s.name)
	case "send", "receive", "receive-within":
		required = append(required, s.declaration)
	case "request", "invoke":
		required = append(required, s.destination, s.declaration)
	case "await", "await-within", "await-invocation":
		required = append(required, s.declaration, s.request)
	}
	if s.hasSent {
		required = append(required, s.sent)
	}
	for _, name := range required {
		if err := schema.CheckIdentifier(name); err != nil {
			return err
		}
	}
	expressions := []Expr{s.a, s.b}
	for _, values := range []map[string]Expr{s.values, s.updates, s.matching} {
		for name, value := range values {
			if err := schema.CheckIdentifier(name); err != nil {
				return err
			}
			expressions = append(expressions, value)
		}
	}
	for field, destination := range s.bindings {
		for _, name := range []string{field, destination} {
			if err := schema.CheckIdentifier(name); err != nil {
				return err
			}
		}
	}
	for _, expression := range expressions {
		if expression.invalid != "" {
			return errors.New(expression.invalid)
		}
		if expression.operand.Ref != "" {
			if err := schema.CheckIdentifier(expression.operand.Ref); err != nil {
				return err
			}
		}
	}
	return nil
}
