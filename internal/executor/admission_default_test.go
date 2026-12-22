package executor

import (
	"context"
	"path/filepath"
	"testing"
)

// The executor's tests predate the admission log and assert the formats
// without it, so Create defaults to those formats here. Admission-log tests
// opt back in with withAdmissionLogForTest.
// For the same reason Create keeps the admission-log formats (110-119) rather
// than their list-segment twins; list-segment tests opt in with
// withListSegmentsForTest.
// And it keeps the list-segment formats (126-135) rather than their
// admission-order twins, which production creates; admission-order tests opt in
// with withAdmissionOrderForTest.
func init() {
	testWithoutAdmissionLog, testWithoutListSegments, testWithoutAdmissionOrder = true, true, true
}

func withAdmissionLogForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, admissionLogTestKey{}, true)
}

func withListSegmentsForTest(ctx context.Context) context.Context {
	return context.WithValue(withAdmissionLogForTest(ctx), listSegmentsTestKey{}, true)
}

// withAdmissionOrderForTest gives Create the formats a production binary picks.
func withAdmissionOrderForTest(ctx context.Context) context.Context {
	return context.WithValue(withListSegmentsForTest(ctx), admissionOrderTestKey{}, true)
}

// loggedMessageStore is messageStore with the admission log.
func loggedMessageStore(t *testing.T, p Provision) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "messages.sqlite")
	s, err := Create(withAdmissionLogForTest(t.Context()), path, p, DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s, path
}
