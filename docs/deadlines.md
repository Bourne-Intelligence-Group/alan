# Sleeps and deadlines

An agent can wait for a time, or wait for a message, a model or a tool only until a time. The wait costs no process and survives a restart. (Since v0.5)

```go
steps := []author.Step{
	author.Token("question"),
	author.Send("ask", map[string]author.Expr{"question": author.Var("question")}),
	author.ReceiveWithin("answer", author.For(48*time.Hour), map[string]string{"decision": "decision"},
		nil,
		[]author.Step{author.Set("decision", author.String("no answer in time"))}).
		Matching(map[string]author.Expr{"question": author.Var("question")}),
	author.Sleep(author.For(24 * time.Hour)),
}
```

| Step | What it does |
| --- | --- |
| `Sleep(d)` | Waits for `d` |
| `ReceiveWithin(port, d, bindings, onMessage, onTimeout)` | Waits for one message for at most `d`, then runs one of the two branches. The bindings are available only in `onMessage`. |
| `AwaitWithin(effect, request, d, bindings, onResult, onTimeout)` | Waits for the result of a call for at most `d`, in the same way. See [deadlines on calls](#deadlines-on-calls). |
| `Token(name)` | Stores a text of `author.TokenBytes` characters that no other step of the store's runs has. It is an identifier, not a secret. |
| `Matching(fields)` | On a `Receive` or `ReceiveWithin`: accepts only a message whose fields have these values. Others stay pending and do not affect the wait. |

`d` is a number of milliseconds from 0 to 3,650 days: `author.For(duration)`, or an integer the program computed.

## Something has to run the agent

**A timer fires at the first run after its deadline, not at the deadline.** ALAN has no background process. `RunReport.NextDeadline` and `RunProgress.NextDeadline` say when to run again, and `host` prints it:

```
run: steps=3 dispatched=1 open=1 next deadline 2026-12-24 09:00 UTC
```

A cron job every few minutes also works; its period is then how late a timer can be. A run that has calls in flight wakes by itself for a deadline that passes meanwhile. A run that waits only for a deadline returns, as it does when it waits only for a message.

## A deadline is a cutoff

The commit that reaches the wait reads the host's clock once and retains the deadline. Reopening the store, or a changed clock, never moves it.

A message counts only if the store admits it before the deadline, by the store's own clock. When it was sent does not matter, and neither does when the next run happens: an answer admitted in time wins even if the agent is next run a week later, and an answer admitted too late loses even if the timeout had not been recorded yet. Which of the two came first is retained in the [admission log](admission-log.md#timed-waits), so `Replay` reaches the same decision without a clock.

**A timeout means that no answer was admitted in time. It does not mean that nobody answered.** It undoes nothing that was sent, and it says nothing about the outcome of a call. A late message is still accepted: `AdmitInput` and `host admit` report success, and the message is retained, but it does not end the wait that timed out.

## Late answers

A late answer stays pending. If the agent asks again on the same port, a plain receive would take it for the answer to the new question. So `Compile` refuses a program that uses `ReceiveWithin` on a port that it receives on more than once, in two places or in a `Repeat` or `ForEach`, unless every receive on that port has `Matching`. Send a `Token` with each question, have the answer repeat it, and match on it, as in the example above.

The compiler sees one program. It cannot see a retry: an input that names no generation goes to the current one, so an answer meant for a failed run can reach its retry. Tokens differ between generations. Use one if the run may be retried.

## Deadlines on calls

```go
steps := []author.Step{
	author.Request("call", "search", map[string]author.Expr{"query": author.Var("query")}, nil),
	author.AwaitWithin("search", "call", author.For(2*time.Minute), map[string]string{"text": "found"},
		nil,
		[]author.Step{author.IfEqual(author.Var("sent"), author.Boolean(true),
			[]author.Step{author.Set("found", author.String("no answer yet; the search may still run"))},
			[]author.Step{author.Set("found", author.String("the search was not made"))}),
		}).Sent("sent"),
}
```

**A timeout is not a failure of the call.** It ends the agent's wait and nothing else. `Sent(variable)` tells the program which of two cases it is in:

| `sent` | What is known | What happens to the call |
| --- | --- | --- |
| `true` | Nothing about the outcome. The call may have taken effect, or may still do so | It is not cancelled and not sent again. A result that arrives later is retained |
| `false` | The call was not made | It is withdrawn: it is never sent |

`true` means that the store had allowed the call to be sent. If the process died at that moment, the request may never have left the host, and nobody can know.

- **The deadline starts when the run reaches `AwaitWithin`**, not when it makes the request. A run often sends a call before it reaches the wait, so `false` is the rarer case: every call slot was taken, or nothing ran the agent in time.
- **It is not a transport timeout.** `RunOptions.ExternalTimeout` bounds one HTTP request, and the adapter reports what it knows. A call that ends there without a known result leaves the run waiting until its deadline, and without one it waits until an operator releases it.
- **The same request is refused.** If the run makes a byte-identical request after a timeout with `sent` true, it gets the known result `unresolved_duplicate`, with `valid=false`. This ends once the run has read the first call's result, not when that result arrives. A request that differs in any byte is sent, two identical requests that were both made before the first timeout are both sent, and a retry of the run is not covered. An endpoint that must not act twice needs its own idempotency key.
- **The run can wait again.** Another `Await` or `AwaitWithin` on the same request reads the result if one arrives. For a withdrawn call it gives `valid=false` and the disposition `withdrawn` at once.
- **An operator can still release the call** before the deadline ([releasing an unknown call](tool-loop.md#releasing-an-unknown-call)). Once the wait has timed out, or is due to, `ReleaseUnknown` refuses with the reason `timed_out`.

`ToolLoop` has the same for its model, its tools and its approvals. [Timeouts in a tool loop](tool-loop.md#timeouts)

## The host's clock

Time is the host's clock, as it stands when it is read.

- If the clock jumps ahead, a timer fires early. If it is set back, a timer fires late.
- If a wait begins while the clock is wrong, its deadline stays wrong. No command changes a deadline. The way out is to cancel or retry the run.
- `Replay` checks that every deadline, timeout and reading fit together. It cannot show that the clock was right.

## Which stores

`Create` makes a timed store exactly when a provisioned program uses one of these steps. There is nothing to configure, and other stores do not change.

| The programs use | Format | With assets or `AssetScopes` |
| --- | --- | --- |
| `Sleep`, `ReceiveWithin`, `Matching` or `Token` | 162 | 164 |
| `AwaitWithin` | 170 | 172 |
| any of these, with `Provision.UnknownRelease` | 170 | 172 |

A store in 170 or 172 accepts `Store.ReleaseUnknown` whether or not `UnknownRelease` was set. A release is always an operator's deliberate act.

- A program with a timed step, together with `Composition` (which sub-agents need), `Reconciliation`, `TemplateAdmission`, `Upgrades`, `PeerSettlement`, `Protocol`, `WithoutAdmissionLog` or `WithoutListSegments`, is refused with `ErrVersion`.
- alan v0.4 and earlier reject these formats with `ErrVersion`. No store is migrated into or out of them.

## Limits

- `AwaitTerminal` and `AwaitLifecycle` cannot have a deadline, and neither can a call to a sub-agent.
- A timeout cancels nothing. The call keeps its slot (`RunOptions.MaxInFlight`) until its transport ends.
- A deadline belongs to one wait. There is no expression for the current time, so a deadline for a whole task has to be divided over its waits.
- A pending message that nothing matches stays until the run ends, and every receive looks at it again.
- A cancelled, abandoned or retired run never times out. A retry starts from the beginning and arms its own waits.

## Testing and watching

`alantest` moves a test clock to the next deadline whenever the agent has nothing else to do, so a 48-hour wait takes milliseconds, and it can keep a call open past its deadline ([testing](testing.md#deadlines)). `status` shows the deadline of a waiting run and the calls that timed out ([host](host.md#commands)), and an observer gets `timer.fired` ([watching a run](observability.md)).

The rules and their reasons are in alan-research's designs for [sleeps and messages](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5b/02-production-design.md) and for [calls](https://github.com/Bourne-Intelligence-Group/alan-research/blob/main/docs/foundational/phase5b/03-call-deadlines-design.md).
