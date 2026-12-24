package host_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// An application supplies its provision, input parser and adapters; host
// supplies the init, admit, run, status and replay commands. In a real
// program main calls app.Main(), and each command is its own process. Here
// App.Execute runs them in turn.
func ExampleApp() {
	order := schema.Record{"qty": {Kind: "int"}}
	receipt := schema.Record{"text": {Kind: "string", MaxBytes: 64}}
	app := host.App{
		Name: "orders",
		// init STORE: one clerk that waits for an order and books it.
		Provision: func(args []string) (runtime.Provision, error) {
			artifact, err := author.Compile(author.Definition{
				Name: "clerk", Outputs: receipt,
				Ports:   map[string]author.Port{"orders": {Peer: "local", Local: true, Obligation: "order", Receive: order}},
				Effects: map[string]author.Effect{"book": {Capability: "ledger", Input: order, Output: receipt}},
				Steps: []author.Step{
					author.Receive("orders", map[string]string{"qty": "qty"}),
					author.Request("booking", "book", map[string]author.Expr{"qty": author.Var("qty")}, nil),
					author.Await("book", "booking", map[string]string{"text": "text", schema.ResultValid: "ok"}),
					author.IfEqual(author.Var("ok"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
				},
			})
			if err != nil {
				return runtime.Provision{}, err
			}
			return author.Application{"clerk": {Artifact: artifact}}.Provision()
		},
		// admit STORE QTY: deliver one order.
		Input: func(args []string) (runtime.Input, error) {
			if len(args) != 1 {
				return runtime.Input{}, host.ErrUsage
			}
			qty, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return runtime.Input{}, host.ErrUsage
			}
			return runtime.Input{
				TransportID: "order-" + args[0], LogicalID: "order-" + args[0], Target: "clerk", Generation: 1,
				Obligation: "order", Payload: map[string]schema.Value{"qty": schema.Int(qty)},
			}, nil
		},
		// run STORE: the trusted adapters for this process.
		Adapters: func(store string, args []string) (map[string]effects.Adapter, error) {
			ledger := effects.Func("orders/ledger/v1", map[string]effects.ToolFunc{
				"book": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
					return map[string]schema.Value{"text": schema.Text(fmt.Sprintf("booked %d", r.Payload["qty"].Number))}, nil
				},
			})
			return map[string]effects.Adapter{"ledger": ledger}, nil
		},
		// Send nothing if an adapter the clerk may still need is missing.
		Options: runtime.RunOptions{RequireAdapters: true},
	}

	dir, err := os.MkdirTemp("", "alan-host-")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	store := filepath.Join(dir, "orders.sqlite")
	for _, args := range [][]string{
		{"init", store},
		{"admit", store, "3"},
		{"run", store},
		{"status", store},
		{"replay", store},
	} {
		var out bytes.Buffer
		if err := app.Execute(context.Background(), args, &out); err != nil {
			panic(err)
		}
		fmt.Print(strings.ReplaceAll(out.String(), dir+string(filepath.Separator), ""))
	}
	// Output:
	// created orders.sqlite: runs=1
	// accepted order-3 for clerk
	// run: steps=5 dispatched=1 open=0
	// clerk/1 succeeded
	// replay: commits=5 requests=1 succeeded=1; no calls made
}
