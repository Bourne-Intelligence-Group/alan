// Command getting-started is the program built in docs/getting-started.md: a
// welcomer that receives one signup and sends one welcome email, written to a
// file next to the store.
//
//	welcome init    STORE
//	welcome admit   STORE EMAIL NAME
//	welcome run     STORE [--crash]
//	welcome status  STORE
//	welcome release STORE REASON
//	welcome replay  STORE
package main

// tutorial:begin imports
import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// tutorial:end imports

// tutorial:begin program
// signup is what arrives from outside; sent is what the mailer returns.
var (
	signup = schema.Record{
		"email": {Kind: "string", MaxBytes: 128},
		"name":  {Kind: "string", MaxBytes: 64},
	}
	sent = schema.Record{"message_id": {Kind: "string", MaxBytes: 160}}
)

// welcomer names the one run in the store: subject "welcomer", generation 1.
var welcomer = runtime.RunID{Subject: "welcomer", Generation: 1}

// provision declares the program and the store's contents. The init command
// calls it once.
func provision(args []string) (runtime.Provision, error) {
	if len(args) != 0 {
		return runtime.Provision{}, host.ErrUsage
	}
	program, err := author.Compile(author.Definition{
		Name:    "welcome",
		Outputs: sent,
		Ports: map[string]author.Port{
			"signups": {Peer: "local", Local: true, Obligation: "signup", Receive: signup},
		},
		Effects: map[string]author.Effect{
			"send_welcome": {Capability: "mail", Input: signup, Output: sent},
		},
		Steps: []author.Step{
			author.Receive("signups", map[string]string{"email": "email", "name": "name"}),
			author.Request("welcome", "send_welcome",
				map[string]author.Expr{"email": author.Var("email"), "name": author.Var("name")}, nil),
			author.Await("send_welcome", "welcome",
				map[string]string{"message_id": "message_id", schema.ResultValid: "delivered"}),
			author.IfEqual(author.Var("delivered"), author.Boolean(true),
				[]author.Step{author.Success()},
				[]author.Step{author.Failure()}),
		},
	})
	if err != nil {
		return runtime.Provision{}, err
	}
	p, err := author.Application{"welcomer": {Artifact: program}}.Provision()
	// UnknownRelease lets a person settle a call whose outcome was lost
	// (section 7).
	p.UnknownRelease = true
	return p, err
}

// tutorial:end program

// tutorial:begin mailer
// mailer serves the send_welcome effect. It "sends" by appending the email to
// STORE.outbox, a real side effect outside the store. With crash set it kills
// its own process right after writing, as if the power failed between sending
// and recording.
func mailer(outbox string, crash bool) effects.Adapter {
	return effects.Func("welcome/mail/v1", map[string]effects.ToolFunc{
		"send_welcome": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
			email, name := r.Payload["email"].Text, r.Payload["name"].Text
			f, err := os.OpenFile(outbox, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			if err != nil {
				// Nothing was written, so the outcome is known.
				return nil, effects.Known("outbox_unavailable")
			}
			_, err = fmt.Fprintf(f, "To: %s | Welcome aboard, %s!\n", email, name)
			if cerr := f.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				// The email may have been written. A plain error makes the
				// outcome unknown, and ALAN never sends it again by itself.
				return nil, err
			}
			if crash {
				p, _ := os.FindProcess(os.Getpid())
				p.Kill() // SIGKILL: no cleanup, no result recorded
			}
			return map[string]schema.Value{"message_id": schema.Text("welcome/" + email)}, nil
		},
	})
}

// tutorial:end mailer

// tutorial:begin app
var app = host.App{
	Name:      "welcome",
	Provision: provision,
	// admit STORE EMAIL NAME delivers one signup to the welcomer.
	Input: func(args []string) (runtime.Input, error) {
		if len(args) != 2 {
			return runtime.Input{}, host.ErrUsage
		}
		return runtime.Input{
			TransportID: "signup:" + args[0], LogicalID: "signup:" + args[0],
			Target: welcomer.Subject, Generation: welcomer.Generation, Obligation: "signup",
			Payload: map[string]schema.Value{"email": schema.Text(args[0]), "name": schema.Text(args[1])},
		}, nil
	},
	// run STORE [--crash] registers the mailer for this run.
	Adapters: func(store string, args []string) (map[string]effects.Adapter, error) {
		crash := len(args) == 1 && args[0] == "--crash"
		if len(args) > 1 || len(args) == 1 && !crash {
			return nil, host.ErrUsage
		}
		return map[string]effects.Adapter{"mail": mailer(store+".outbox", crash)}, nil
	},
	// status prints the default summary, then the message ID once retained.
	Status: func(snapshot *runtime.ExecutionSnapshot, out io.Writer) error {
		host.Summarize(snapshot, out)
		if r, ok := snapshot.Run(welcomer); ok && r.Projection.Data["message_id"].Text != "" {
			fmt.Fprintln(out, "  message_id:", r.Projection.Data["message_id"].Text)
		}
		return nil
	},
	// Send nothing if an adapter that the program may still need is missing.
	Options: runtime.RunOptions{RequireAdapters: true},
}

// tutorial:end app

// tutorial:begin release
// release lets the welcomer continue past a send whose outcome is unknown.
// A person calls it after checking, outside ALAN, what happened. Nothing is
// resent and no result is invented: the program's Await sees valid=false.
func release(ctx context.Context, path, reason string, out io.Writer) error {
	store, err := runtime.Open(ctx, path, runtime.DefaultLimits())
	if err != nil {
		return err
	}
	defer store.Close()
	bases, err := store.UnknownBases(ctx)
	if err != nil {
		return err
	}
	if len(bases) == 0 {
		return errors.New("no call with an unknown outcome")
	}
	for _, basis := range bases {
		if _, err := store.ReleaseUnknown(ctx, basis, reason); err != nil {
			return err
		}
		fmt.Fprintf(out, "released %s/%d: %s\n", basis.Run.Subject, basis.Run.Generation, reason)
	}
	return nil
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "release" {
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: welcome release STORE REASON")
			os.Exit(2)
		}
		if err := release(context.Background(), os.Args[2], os.Args[3], os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "welcome:", err)
			os.Exit(1)
		}
		return
	}
	app.Main()
}

// tutorial:end release
