package executor

import "context"

// DecodeProgramForCharacterization decodes retained program bytes the way the store
// does (strict JSON, no unknown fields, no trailing value) and validates the
// result. It exists only so that go_characterization_test.go, in the external
// test package, can record what Go accepts. See docs/protocol-conformance.md.
func DecodeProgramForCharacterization(b []byte) (Program, error) {
	var p Program
	if err := decode(b, &p); err != nil {
		return Program{}, err
	}
	return p, validateProgram(p)
}

// ProductionFormatsForCharacterization gives Create the formats a production binary
// picks (admission log and list segments). This test binary turns both off by
// default for older tests (admission_default_test.go).
func ProductionFormatsForCharacterization(ctx context.Context) context.Context {
	return withListSegmentsForTest(ctx)
}
