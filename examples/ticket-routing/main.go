// Command ticket-routing is a standalone, credential-free ALAN application.
//
// A retained program receives a ticket, asks a routing desk for a queue and
// publishes the queue only after the runtime validates the desk's answer. The
// host package supplies the commands; this file supplies the program, the
// ticket input and the desk.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

const capability = "routing-desk"

var ticket = schema.Record{"priority": {Kind: "int"}}
var decision = schema.Record{"queue": {Kind: "string", MaxBytes: 24}}
var triager = runtime.RunID{Subject: "triager", Generation: 1}

func program() (author.Artifact, error) {
	return author.Compile(author.Definition{
		Name: "route-ticket", Outputs: decision,
		Ports: map[string]author.Port{
			"inbox": {Peer: "local", Local: true, Obligation: "ticket", Receive: ticket},
		},
		Effects: map[string]author.Effect{
			"route": {Capability: capability, Input: ticket, Output: decision},
		},
		Steps: []author.Step{
			author.Receive("inbox", map[string]string{"priority": "priority"}),
			author.Request("call", "route", map[string]author.Expr{"priority": author.Var("priority")}, nil),
			author.Await("route", "call", map[string]string{"queue": "queue", schema.ResultValid: "ok"}),
			author.IfEqual(author.Var("ok"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
}

// routingDesk is the trusted adapter that implements the tool.
type routingDesk struct{}

func (routingDesk) Prepare(r effects.Request) (effects.Prepared, error) {
	if r.Capability != capability || r.Effect != "route" {
		return effects.Prepared{}, errors.New("unknown routing request")
	}
	if err := ticket.Validate(r.Payload); err != nil {
		return effects.Prepared{}, err
	}
	return effects.Prepared{Request: r, Protocol: "routing-table/v1", MaxResponseBytes: 128}, nil
}

func (routingDesk) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	if ctx.Err() != nil {
		return c
	}
	queue := "standard"
	if p.Request.Payload["priority"].Number >= 3 {
		queue = "expedited"
	}
	c.Disposition = "validated"
	c.Payload = map[string]schema.Value{"queue": schema.Text(queue)}
	return c
}

var app = host.App{
	Name: "triage",
	// init STORE: one triager waiting for a ticket.
	Provision: func(args []string) (runtime.Provision, error) {
		if len(args) != 0 {
			return runtime.Provision{}, host.ErrUsage
		}
		a, err := program()
		if err != nil {
			return runtime.Provision{}, err
		}
		return author.Application{triager.Subject: {Artifact: a}}.Provision()
	},
	// admit STORE TICKET-ID PRIORITY
	Input: func(args []string) (runtime.Input, error) {
		if len(args) != 2 {
			return runtime.Input{}, host.ErrUsage
		}
		priority, err := strconv.ParseInt(args[1], 10, 64)
		if err != nil {
			return runtime.Input{}, fmt.Errorf("priority: %w", err)
		}
		return runtime.Input{
			TransportID: "webhook-" + args[0], LogicalID: args[0], Target: triager.Subject,
			Generation: triager.Generation, Obligation: "ticket", Payload: map[string]schema.Value{"priority": schema.Int(priority)},
		}, nil
	},
	// run STORE [--desk-closed]
	Adapters: func(_ string, args []string) (map[string]effects.Adapter, error) {
		switch {
		case len(args) == 0:
			return map[string]effects.Adapter{capability: routingDesk{}}, nil
		case len(args) == 1 && args[0] == "--desk-closed":
			return nil, nil
		}
		return nil, host.ErrUsage
	},
	Status: func(snapshot *runtime.ExecutionSnapshot, out io.Writer) error {
		host.Summarize(snapshot, out)
		if r, ok := snapshot.Run(triager); ok && r.Projection.Status == "succeeded" {
			fmt.Fprintf(out, "queue=%s\n", r.Projection.Data["queue"].Text)
		}
		return nil
	},
}

func main() { app.Main() }
