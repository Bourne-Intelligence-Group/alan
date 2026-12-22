package runtime_test

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// A protocol store through the public API alone: a program document, an
// ordinary effects.Func adapter, and a reopen.
func TestProtocolStore(t *testing.T) {
	program, err := runtime.ProtocolProgram([]byte(`{"code":[` +
		`{"bind":{"name":"name"},"obligation":"signup","op":"receive"},` +
		`{"dst":"call","effect":"greet","op":"request","payload":{"name":{"ref":"name"}}},` +
		`{"bind":{"text":"text"},"effect":"greet","op":"await","request":"call"},` +
		`{"op":"end","outcome":"succeeded"}],` +
		`"effects":{"greet":{"capability":"greeter","input":{"name":{"kind":"str","max_bytes":64}},"output":{"text":{"kind":"str","max_bytes":100}}}},` +
		`"inputs":{"signup":{"name":{"kind":"str","max_bytes":64}}},"output":{},"semantics":"alan-protocol/program/0.1"}`))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "s.sqlite")
	store, err := runtime.Create(t.Context(), path, runtime.Provision{
		Protocol: runtime.ProtocolVersion,
		Programs: []runtime.Artifact{program},
		Subjects: []runtime.Subject{{ID: "alice", Generation: 1, Revision: 1, Owner: "operator"}},
		Runs:     []runtime.InitialRun{{ID: runtime.RunID{Subject: "alice", Generation: 1}, ProgramID: program.ID, Projection: runtime.Projection{Status: "open", Data: map[string]schema.Value{}}}},
		Permissions: []runtime.Permission{
			{Kind: "input", Source: "local", Target: "alice", Operation: "input", Obligation: "signup"},
			{Kind: "adapter", Source: "alice", Target: "greeter", Operation: "greet", Revision: 1, Obligation: "greet"},
		},
	}, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	input := runtime.Input{TransportID: "t1", LogicalID: "signup-1", Target: "alice", Obligation: "signup", Operation: "form", Payload: map[string]schema.Value{"name": schema.Text("Ada")}}
	if r, err := store.AdmitInput(t.Context(), input); err != nil || !r.Accepted {
		t.Fatal(r, err)
	}
	greeter := effects.Func("greeter/v1", map[string]effects.ToolFunc{"greet": func(context.Context, effects.Request) (map[string]schema.Value, error) {
		return map[string]schema.Value{"text": schema.Text("Hello, Ada")}, nil
	}})
	if _, err = store.Run(t.Context(), runtime.RunOptions{Adapters: map[string]effects.Adapter{"greeter": greeter}, MaxSteps: 100, MaxDispatch: 100}); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	snapshot, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	if run := snapshot.Runs[0]; snapshot.StorageVersion != 158 || run.Projection.Status != "succeeded" || run.Projection.Data["text"] != schema.Text("Hello, Ada") {
		t.Fatalf("%d %+v", snapshot.StorageVersion, run.Projection)
	}
	if _, err = runtime.ProtocolProgram([]byte(`{}`)); !errors.Is(err, fs.ErrInvalid) {
		t.Fatal(err)
	}
}
