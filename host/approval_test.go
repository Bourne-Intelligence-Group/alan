package host_test

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// approvalApp is two agents whose "pay" tool needs approval.
func approvalApp(t *testing.T, paid *int) host.App {
	text := schema.Field{Kind: "string", MaxBytes: 64}
	return host.App{
		Name: "payer",
		Provision: func([]string) (runtime.Provision, error) {
			d, err := author.ToolLoop(author.ToolLoopOptions{
				Name: "payer", Turns: 3, Instructions: "Pay, then finish.", ModelCapability: "model",
				TaskBytes: 32, AnswerBytes: 64, TextBytes: 64,
				Tools: map[string]author.Tool{"pay": {Capability: "bank", Input: schema.Record{"to": text}, Output: schema.Record{"text": text}, Approval: true}},
			})
			if err != nil {
				return runtime.Provision{}, err
			}
			a, err := author.Compile(d)
			if err != nil {
				return runtime.Provision{}, err
			}
			task := map[string]schema.Value{"task": schema.Text("pay Ada")}
			return author.Application{"one": {Artifact: a, Inputs: task}, "two": {Artifact: a, Inputs: task}}.Provision()
		},
		Adapters: func(string, []string) (map[string]effects.Adapter, error) {
			return map[string]effects.Adapter{
				"model": alantest.Model(alantest.Call("pay", map[string]schema.Value{"to": schema.Text("Ada")}), alantest.Finish("done")),
				"bank": effects.Func("test/bank/v1", map[string]effects.ToolFunc{"pay": func(context.Context, effects.Request) (map[string]schema.Value, error) {
					*paid++
					return map[string]schema.Value{"text": schema.Text("paid")}, nil
				}}),
			}, nil
		},
		Approvals: true,
	}
}

func TestApproveAndDenyCommands(t *testing.T) {
	paid := 0
	app := approvalApp(t, &paid)
	store := filepath.Join(t.TempDir(), "payer.sqlite")
	exec := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := app.Execute(context.Background(), args, &out)
		return out.String(), err
	}
	for _, args := range [][]string{{"init", store}, {"run", store}} {
		if _, err := exec(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	out, err := exec("status", store)
	if err != nil || strings.Count(out, `waiting for approval of pay to="Ada"`) != 2 {
		t.Fatalf("status %q %v", out, err)
	}
	if _, err = exec("approve", store); err == nil || !strings.Contains(err.Error(), "--run") {
		t.Fatalf("ambiguous approve: %v", err)
	}
	if out, err = exec("approve", store, "--run", "one", "ok"); err != nil || out != "approved pay for one/1 (turn 0); run again to continue\n" {
		t.Fatalf("approve %q %v", out, err)
	}
	if out, err = exec("deny", store, "no"); err != nil || out != "denied pay for two/1 (turn 0); run again to continue\n" {
		t.Fatalf("deny %q %v", out, err)
	}
	if _, err = exec("deny", store); err == nil {
		t.Fatal("decided with nothing waiting")
	}
	if _, err = exec("run", store); err != nil || paid != 1 {
		t.Fatalf("run: %v, paid %d", err, paid)
	}
	snap, err := runtime.InspectExecution(t.Context(), store, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	for subject, want := range map[string]string{"one": "paid", "two": author.ToolLoopApprovalDenied} {
		r, _ := snap.Run(runtime.RunID{Subject: subject, Generation: 1})
		rows, _ := r.Projection.Data["transcript"].Records()
		if r.Projection.Status != "succeeded" || len(rows) < 2 || rows[1]["text"].Text != want {
			t.Fatalf("%s: %s %v", subject, r.Projection.Status, rows)
		}
	}
	if len(host.PendingToolCalls(snap)) != 0 {
		t.Fatal("calls still pending")
	}
	app.Approvals = false
	if _, err = exec("approve", store); !errors.Is(err, host.ErrUsage) || strings.Contains(app.Usage(), "approve") {
		t.Fatalf("approve without Approvals: %v", err)
	}
}
