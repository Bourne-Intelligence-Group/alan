// Command quickstart runs an ordinary program that looks up a line in a retained document.
//
// The program saves a query, waits for a "continue" input, asks the corpus
// capability for the best matching line and succeeds if one is found. The host
// package supplies the init, admit, run, status and replay commands.
package main

import (
	"fmt"
	"io"

	"github.com/Bourne-Intelligence-Group/alan/adapters/lookup"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

var reader = runtime.RunID{Subject: "reader", Generation: 1}

func provision(args []string) (runtime.Provision, error) {
	if len(args) != 0 {
		return runtime.Provision{}, host.ErrUsage
	}
	program, err := author.Compile(author.Definition{
		Name:    "find-line",
		Outputs: schema.Record{"line": lookup.OutputSchema()["snippet"]},
		Ports: map[string]author.Port{
			"continue": {Peer: "local", Local: true, Obligation: "continue", Receive: schema.Record{}},
		},
		Effects: map[string]author.Effect{
			"search": {Capability: "corpus", Input: lookup.InputSchema(), Output: lookup.OutputSchema()},
		},
		Steps: []author.Step{
			author.Set("query", author.String("SQLite")),
			author.Receive("continue", nil),
			author.Request("request", "search", map[string]author.Expr{"query": author.Var("query")}, nil),
			author.Await("search", "request", map[string]string{"snippet": "line", "valid": "found"}),
			author.IfEqual(author.Var("found"), author.Boolean(true), []author.Step{author.Success()}, []author.Step{author.Failure()}),
		},
	})
	if err != nil {
		return runtime.Provision{}, err
	}
	p, err := (author.Application{reader.Subject: {Artifact: program}}).Provision()
	if err != nil {
		return p, err
	}
	asset, err := effects.NewAsset("guide", "quickstart", []byte("A program can wait for input.\nSQLite retains its state."))
	if err != nil {
		return p, err
	}
	p.Assets = []effects.Asset{asset}
	p.AssetScopes = map[string][]string{"corpus": {asset.ID}}
	return p, nil
}

var app = host.App{
	Name:      "quickstart",
	Provision: provision,
	// admit STORE: deliver the continue event the program waits for.
	Input: func(args []string) (runtime.Input, error) {
		if len(args) != 0 {
			return runtime.Input{}, host.ErrUsage
		}
		return runtime.Input{
			TransportID: "continue-delivery", LogicalID: "continue-1", Target: reader.Subject, Generation: reader.Generation,
			Obligation: "continue", Payload: map[string]schema.Value{},
		}, nil
	},
	Adapters: func(_ string, args []string) (map[string]effects.Adapter, error) {
		if len(args) != 0 {
			return nil, host.ErrUsage
		}
		return map[string]effects.Adapter{"corpus": lookup.New()}, nil
	},
	Status: func(snapshot *runtime.ExecutionSnapshot, out io.Writer) error {
		host.Summarize(snapshot, out)
		if r, ok := snapshot.Run(reader); ok && r.Projection.Status == "succeeded" {
			fmt.Fprintf(out, "line=%q\n", r.Projection.Data["line"].Text)
		}
		return nil
	},
	Options: runtime.RunOptions{MaxSteps: 32, MaxDispatch: 8, RequireAdapters: true},
}

func main() { app.Main() }
