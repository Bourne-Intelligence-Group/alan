package author_test

import (
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// TestRuntimeRecordsCannotChangeCompiledArtifacts is the regression case for
// public-api finding API-20261213-2: Compile read the exported record maps,
// and writing to one changed the artifact it produced.
func TestRuntimeRecordsCannotChangeCompiledArtifacts(t *testing.T) {
	def := supervisorDefinition([]string{"Retry"})
	before, err := author.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	saved := []schema.Record{author.TerminalRecord, author.LifecycleRecord, author.AdmissionRecord}
	originals := make([]schema.Record, len(saved))
	for i, r := range saved {
		originals[i] = schema.Record{}
		for k, v := range r {
			originals[i][k] = v
		}
	}
	t.Cleanup(func() {
		for i, r := range saved {
			clear(r)
			for k, v := range originals[i] {
				r[k] = v
			}
		}
	})
	mutate := func(r schema.Record) {
		for name := range r {
			r[name] = schema.Field{Kind: "string", MaxBytes: 1}
		}
		r["injected"] = schema.Field{Kind: "int"}
	}
	// The deprecated variables (the auditor's probe) and the returned copies.
	for _, r := range append(saved, author.NewTerminalRecord(), author.NewLifecycleRecord(), author.NewAdmissionRecord()) {
		mutate(r)
	}
	after, err := author.Compile(def)
	if err != nil {
		t.Fatal(err)
	}
	if before.ID() != after.ID() {
		t.Fatalf("artifact changed after writing to exported records: %s != %s", before.ID(), after.ID())
	}
	if _, ok := author.NewTerminalRecord()["injected"]; ok {
		t.Fatal("NewTerminalRecord returned a shared map")
	}
	if got := author.NewTerminalRecord()["outcome"]; got.Kind != "string" || got.MaxBytes != 32 {
		t.Fatalf("NewTerminalRecord outcome = %+v", got)
	}
}
