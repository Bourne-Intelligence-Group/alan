# Getting started

This is the first tutorial to read if you have never used ALAN. In about
fifteen minutes you build a small program that receives a signup and sends one
welcome email. Then you kill it in the middle of sending, the way a power cut
would, and see what ALAN does about the email it cannot be sure of.

There is no model and no API key in this tutorial. Agents that call Claude or
OpenAI come next, in [Your first durable agent](first-agent.md), and use
everything you learn here.

The finished program is [`examples/getting-started`](../examples/getting-started/main.go),
and `go test` checks that the code and output below match it.

## What ALAN keeps

An ordinary Go program keeps its progress in memory. If the process dies, the
progress is gone, and you cannot tell whether the email it was sending went
out. ALAN keeps four things in a SQLite file, the **store**, instead:

- **The program.** You declare it as data: a list of steps. ALAN runs it one
  step at a time and saves where it is after every step, so any process can
  pick it up later.
- **Inputs.** Work arrives from outside as an input, such as a signup. The
  store keeps it and delivers it to the program once, even if it is sent
  twice.
- **Requests.** When the program wants something done outside the store, such
  as sending an email, it does not do it itself. It records a request, and
  ALAN hands the request to a Go function you register, called an adapter.
- **Outcomes.** What the adapter reports is saved before the program reads it.
  If the process dies while the adapter is working, nothing is saved and the
  outcome is **unknown**. ALAN then never sends the request again by itself,
  because the email may already have gone out. That prevents ALAN from
  making an automatic duplicate. It does not make delivery exactly-once: what
  happens inside the email service is outside the store (section 6).

Each command in this tutorial is a separate process. Nothing carries over
between them except the store.

**Version.** The tutorial uses v0.4.0. You need Go 1.27.5 or later with CGO
enabled, a C compiler, and a Unix-like system (Linux or macOS). If a build
fails, see [requirements and troubleshooting](troubleshooting.md).

## 1. Create the module

<!-- tutorial-setup -->
```sh
mkdir welcome && cd welcome
go mod init example.org/welcome
go get github.com/Bourne-Intelligence-Group/alan@v0.4.0
```

Create `main.go`. Start it with `package main` and put the following sections
after it, in order.

<!-- tutorial:imports -->
```go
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
```

## 2. Declare the program

The program is a value, built with the `author` package and compiled into
something the store can keep. Its parts are:

- **Data shapes.** `schema.Record` lists the fields and their sizes. ALAN
  checks every input and every result against them.
- **A port**, `signups`, through which inputs arrive.
- **An effect**, `send_welcome`, which the `mail` capability performs. A
  capability is a name; which Go code serves it is decided when the program
  runs, not here.
- **Steps.** Receive a signup, request the email, await the outcome, and
  succeed if the email was delivered or fail otherwise.

<!-- tutorial:program -->
```go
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
```

`Request` only records what the program wants. `Await` is where the program
waits for the outcome, and `schema.ResultValid` is `true` only when the
adapter reported a result that matches `sent`. A run is one program instance
in the store; this store has one, `welcomer/1`.

## 3. Write the adapter

`effects.Func` turns a Go function into an adapter. ALAN calls the function
once for each committed request, and what it returns decides what the store
keeps:

| The function returns | The store keeps |
| --- | --- |
| fields and `nil` | a result, checked against `sent` |
| `effects.Known("reason")` | a known failure with that reason |
| any other error | an **unknown** outcome: the email may have been sent |

The mailer "sends" by appending a line to a file next to the store, which
stands in for a real email service. With `crash` set, it kills its own process
right after writing the line, before ALAN can save the result. That is the
moment where a real program could lose track of a real email.

<!-- tutorial:mailer -->
```go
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
```

A real email service would also get `r.Key`, which names this one request, as
its idempotency key, so that the service itself can refuse a duplicate. ALAN's
promise is narrower than "exactly once": within its fault model, it does not
send a committed request twice by itself. Whether the email is delivered
exactly once is the service's guarantee, not ALAN's. Before you send that key
over HTTP, read [Calling an HTTP service from a tool](http-tools.md): Go's
ordinary client can repeat such a request by itself.

## 4. Add the commands

The `host` package supplies the commands every ALAN program needs: `init`
creates the store, `admit` delivers an input, `run` advances the program with
the adapters you register, `status` shows where everything is, and `replay`
checks the store's history offline without calling anything. You supply what
is yours: the provision, how to turn arguments into an input, and the
adapters.

<!-- tutorial:app -->
```go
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
}
```

`TransportID` identifies the delivery: admitting the same signup twice does
not start a second welcome.

One more command is your own, `release`, which section 7 explains. `main`
runs it, or else hands the command line to `app`.

<!-- tutorial:release -->
```go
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
```

## 5. Run it

`go mod tidy` adds the checksums of ALAN's own dependencies, such as the
SQLite driver. The first build compiles SQLite and takes a minute.

<!-- tutorial-run -->
```sh
go mod tidy
go build -o welcome .
./welcome init   bob.sqlite
./welcome admit  bob.sqlite bob@example.org Bob
./welcome status bob.sqlite
./welcome run    bob.sqlite
./welcome status bob.sqlite
./welcome replay bob.sqlite
cat bob.sqlite.outbox
```

<!-- tutorial-output -->
```text
created bob.sqlite: runs=1
accepted signup:bob@example.org for welcomer
welcomer/1 open
run: steps=5 dispatched=1 open=0
welcomer/1 succeeded
  message_id: welcome/bob@example.org
replay: commits=5 requests=1 succeeded=1; no calls made
To: bob@example.org | Welcome aboard, Bob!
```

Read it line by line:

- `init` created the store with one run, `welcomer/1`, which is `open`.
- `admit` saved Bob's signup. Nothing ran yet: `status` still shows the run
  open.
- `run` took five steps, from receiving the signup to succeeding, and
  dispatched one request, the email.
- `status` shows the run `succeeded` and the result it kept.
- `replay` re-checked every recorded step against the program without calling
  the mailer: `no calls made`.

Each of these was a new process. You could have stopped between any two of
them, for a second or a week, and the next command would carry on from the
store.

## 6. Pull the plug

Now Ada signs up, and the process dies right after her email is written and
before ALAN saves the result. `--crash` makes the mailer send itself SIGKILL,
which no program can catch.

<!-- tutorial-run -->
```sh
./welcome init   ada.sqlite
./welcome admit  ada.sqlite ada@example.org Ada
./welcome run    ada.sqlite --crash || echo "killed (exit status $?)"
./welcome status ada.sqlite
./welcome run    ada.sqlite
cat ada.sqlite.outbox
```

<!-- tutorial-output -->
```text
created ada.sqlite: runs=1
accepted signup:ada@example.org for welcomer
killed (exit status 137)
welcomer/1 open waiting for adapter send_welcome
  mail send_welcome: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again
run: steps=0 dispatched=0 open=1 unresolved=1
To: ada@example.org | Welcome aboard, Ada!
```

The store knows that the request was handed to the mailer, because it saved
that before calling it. It does not know what happened next. So `status` says
the call was sent with no result retained, and the next `run` sends nothing:
zero steps, zero dispatched, one unresolved call. The outbox holds Ada's email
once.

### What this shows, and what it does not

A program that retried here would send Ada a second email; a program that
assumed the send had failed would do the same. ALAN did neither.

Be careful about what the single line in the outbox proves. It shows that
**ALAN did not create a duplicate automatically**: it dispatched the committed
request at most once, within its fault model (one process writing the store,
on a local filesystem, which may be killed at any point). It does **not** show
exactly-once delivery, and ALAN does not promise it. This mailer appends one
line and never retries on its own, so here "ALAN sent it once" and "it arrived
once" happen to coincide. A real email service can deliver twice (its own
retries, a client library retrying after a timeout) or accept a message and
never deliver it, and none of that is visible to the store. Exactly-once
delivery at the service, where it exists, is the service's guarantee, usually
through an idempotency key such as `r.Key`.

What ALAN contributes is something else: it **keeps the uncertainty** instead
of guessing it away, and it makes explicit **who may resolve it, and how**.
The store says exactly what it knows (the request was handed over) and what it
does not (what happened next), and the next section shows the one, recorded
way to move on.

A crash, a power cut or `kill -9` from another terminal at the same moment
would leave the store in the same state. So can a single Ctrl-C: it ends the
context of a call in progress, and an HTTP request made with that context is
cut off. This mailer ignores its context and finishes at once, so its result
would be saved ([interrupts and crashes](host.md#interrupts-and-crashes)).

## 7. Settle what ALAN cannot know

Only someone outside ALAN can find out what happened, for example by checking
the email service. Here, you can see the email in the outbox. The `release`
command records that decision, with your reason, and lets the run continue.

<!-- tutorial-run -->
```sh
./welcome release ada.sqlite "outbox shows the email went out"
./welcome run     ada.sqlite
./welcome status  ada.sqlite
./welcome replay  ada.sqlite
```

<!-- tutorial-output -->
```text
released welcomer/1: outbox shows the email went out
run: steps=3 dispatched=0 open=0 unresolved=1
welcomer/1 failed
  mail send_welcome: sent with no result retained; in flight if a run is active, otherwise unresolved and never sent again
replay: commits=5 requests=1 failed=1; no calls made
```

A release does not invent a result. The program's `Await` receives
`valid=false`, with the reason `released_unknown`, so this program takes its
failure branch and ends `failed`. The store still says the send's outcome was
never recorded, because that remains true; the release and its reason are kept
beside it, and `replay` checks both. Nothing was sent again.

### Why `failed` is the right answer, although the email was sent

The email went out: it is in the outbox. So `failed` can look like ALAN got it
wrong. It is the opposite. There are two different things here:

- **The world**, where Ada's email was written.
- **What the program can justify knowing about the world**, which is only what
  the store holds: a request handed to the mailer, no result, and a person's
  decision to go on without one.

`valid=true` means "the adapter reported a result that matches the declared
output". No such report exists, so `valid=false` is the only true value. The
release is an **authority to continue without knowing**, not evidence of
success: ALAN keeps your reason word for word, but does not check it and does
not turn it into a result. If it did, a person who misread the outbox would
have created a success that never happened, and the store would hold a receipt
nobody issued. So `failed` here means "this program could not confirm the
email", not "the email was not sent".

What the program does with that is your choice. This one stops and leaves the
follow-up to a person. Another could map `schema.ResultDisposition` in its
`Await` and take a separate branch for `released_unknown`, such as "sent,
unconfirmed". Either way, the program's knowledge stays honest about where it
came from.

The rules behind `release` are in
[releasing an unknown call](tool-loop.md#releasing-an-unknown-call). In short:
only a later process than the one that sent the call can release it, and the
store must be created with `Provision.UnknownRelease`.

## 8. Test it

`alantest.CheckRestarts` runs your program twice in temporary stores: once
straight through, and once stopping and reopening the store after every
committed step. It fails unless both end the same way, replay accepts both,
and no request was sent twice. Create `main_test.go` with `package main` and:

<!-- tutorial:test -->
```go
import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

// TestWelcomeSurvivesRestarts runs the welcomer twice: once straight through,
// and once stopping and reopening the store after every committed step. Both
// must end the same way, and each store must send exactly one email.
func TestWelcomeSurvivesRestarts(t *testing.T) {
	p, err := provision(nil)
	if err != nil {
		t.Fatal(err)
	}
	input, err := app.Input([]string{"ada@example.org", "Ada"})
	if err != nil {
		t.Fatal(err)
	}
	var outboxes []string
	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Inputs:    []runtime.Input{input},
		Adapters: func() map[string]effects.Adapter {
			outbox := filepath.Join(t.TempDir(), "outbox")
			outboxes = append(outboxes, outbox)
			return map[string]effects.Adapter{"mail": mailer(outbox, false)}
		},
	})
	if r, ok := snap.Run(welcomer); !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("welcomer did not succeed: %+v", r)
	}
	for _, outbox := range outboxes {
		raw, err := os.ReadFile(outbox)
		if err != nil || strings.Count(string(raw), "\n") != 1 {
			t.Fatalf("outbox %s: %q %v", outbox, raw, err)
		}
	}
}
```

<!-- tutorial-test -->
```sh
go test ./...
```

`CheckRestarts` stops the program between steps; it does not kill it while
the mailer is running. Section 6 is the way to see that case.
[Testing an agent](testing.md) says what each helper covers.

## What you learned

- The program, its inputs, its requests and their outcomes live in the store,
  so any process can continue the work.
- A request is saved before it is sent. If its outcome is lost, ALAN reports
  it as unresolved and never sends it again by itself. That prevents an
  automatic duplicate from ALAN; it is not a promise of exactly-once delivery
  by the system on the other side.
- ALAN keeps uncertainty instead of guessing. Only an explicit, recorded
  decision by a person lets the program move past it, and the store keeps
  that decision and its reason.
- The program's result records what it can justify knowing, not what happened
  in the world. A `failed` run after a release is the correct, honest outcome
  even when the email was in fact sent.
- `replay` checks the whole history without calling anything, and
  `alantest.CheckRestarts` checks that restarts change nothing.

ALAN is for programs on one host with one process writing each store at a
time; the [guarantees and limits](../README.md#guarantees-and-limits) say
exactly what it promises.

## Next

- [Your first durable agent](first-agent.md): a model chooses the tools,
  a person approves a refund, and a sub-agent does research. It builds on
  everything above.
- [Write a program without a model](programs.md): more than one call, every
  kind of result, and HTTP services.
- [Run an application with `host`](host.md): every command and what happens
  on an interrupt.
- [Tool loops](tool-loop.md): the reference for agents that call tools.
- [Requirements and troubleshooting](troubleshooting.md), if something did not
  build.
