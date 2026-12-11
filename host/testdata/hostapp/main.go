// Command hostapp is a minimal application for the host package's process
// tests. Its one program receives a job, asks the worker capability for a
// result and succeeds when the result is valid.
//
// The worker logs each call to STORE.calls, creates STORE.inflight while it
// waits, and returns when STORE.release exists. If the run is cancelled first,
// it reports an unknown outcome, or, with HOSTAPP_FINISH_ON_CANCEL=1, a valid
// result, standing in for a call that completes during shutdown.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var job = schema.Record{"n": {Kind: "int"}}
var answer = schema.Record{"text": {Kind: "string", MaxBytes: 64}}

func provision(args []string) (runtime.Provision, error) {
	if len(args) != 0 {
		return runtime.Provision{}, host.ErrUsage
	}
	a, err := author.Compile(author.Definition{
		Name: "hostapp", Outputs: answer,
		Ports:   map[string]author.Port{"jobs": {Peer: "local", Local: true, Obligation: "job", Receive: job}},
		Effects: map[string]author.Effect{"work": {Capability: "worker", Input: job, Output: answer}},
		Steps: []author.Step{
			author.Receive("jobs", map[string]string{"n": "n"}),
			author.Request("call", "work", map[string]author.Expr{"n": author.Var("n")}, nil),
			author.Await("work", "call", map[string]string{"text": "text", schema.ResultValid: "ok"}),
			author.IfEqual(author.Var("ok"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		return runtime.Provision{}, err
	}
	return author.Application{"worker": {Artifact: a}}.Provision()
}

type worker struct{ store string }

func (worker) Prepare(r effects.Request) (effects.Prepared, error) {
	if r.Capability != "worker" || r.Effect != "work" {
		return effects.Prepared{}, errors.New("unknown request")
	}
	if err := job.Validate(r.Payload); err != nil {
		return effects.Prepared{}, err
	}
	return effects.Prepared{Request: effects.Copy(r), Protocol: "hostapp/v1", MaxResponseBytes: 128}, nil
}

func (w worker) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	f, err := os.OpenFile(w.store+".calls", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return c
	}
	fmt.Fprintln(f, p.Request.ID)
	f.Close()
	if err := os.WriteFile(w.store+".inflight", nil, 0o600); err != nil {
		return c
	}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			if os.Getenv("HOSTAPP_FINISH_ON_CANCEL") == "1" {
				c.Disposition, c.Payload = "validated", map[string]schema.Value{"text": schema.Text("finished during shutdown")}
			}
			return c
		case <-tick.C:
			if _, err := os.Stat(w.store + ".release"); err == nil {
				c.Disposition, c.Payload = "validated", map[string]schema.Value{"text": schema.Text("done")}
				return c
			}
		}
	}
}

var app = host.App{
	Name:      "hostapp",
	Provision: provision,
	Input: func(args []string) (runtime.Input, error) {
		if len(args) != 1 {
			return runtime.Input{}, host.ErrUsage
		}
		n, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			return runtime.Input{}, err
		}
		return runtime.Input{TransportID: "job-" + args[0], LogicalID: "job-" + args[0], Target: "worker", Generation: 1,
			Obligation: "job", Payload: map[string]schema.Value{"n": schema.Int(n)}}, nil
	},
	Adapters: func(store string, args []string) (map[string]effects.Adapter, error) {
		if len(args) != 0 {
			return nil, host.ErrUsage
		}
		return map[string]effects.Adapter{"worker": worker{store: store}}, nil
	},
}

func main() { app.Main() }
