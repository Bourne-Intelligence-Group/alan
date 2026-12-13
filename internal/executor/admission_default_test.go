package executor

import (
	"context"
	"path/filepath"
	"testing"
)

// The executor's tests predate the admission log and assert the formats
// without it, so Create defaults to those formats here. Admission-log tests
// opt back in with withAdmissionLogForTest.
func init() { testWithoutAdmissionLog = true }

func withAdmissionLogForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, admissionLogTestKey{}, true)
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
