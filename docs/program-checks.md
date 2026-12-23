# Checking a program

`author.Compile` accepts every program that the runtime can execute. Some of them do not do what their author meant. The usual example is a program that books a seat, never looks at whether the booking succeeded, and emails an empty seat number.

`author.Check` looks for such mistakes in a compiled program:

```go
diagnostics, err := author.Check(program)
for _, d := range diagnostics {
	fmt.Println(d) // position: severity: id: message. remedy
}
```

It is advice. It does not change the program, its identity, what `Compile` accepts or how anything runs, and nothing in ALAN calls it for you. **It does not prove that a program is correct.** A program without reports can be wrong, and a reported program can be right.

## What it reports

A `Diagnostic` has an `ID`, a `Severity`, the canonical `Position` of the step (the same as in `Compile`'s errors and `Metadata.Positions`), a `Message` and a `Remedy`. An ID keeps its meaning. The wording of messages can change, so do not compare it. Later versions can add IDs, and can report more or fewer cases of an existing one.

| ID | Severity | Meaning |
| --- | --- | --- |
| `unchecked-result` | warning | A step uses a field of a result on a path where the program has not established that the result is valid. An effect without a valid result has empty fields. A sub-agent that did not answer has none, and reading one stops the run. |
| `invalid-result` | warning | A step uses a field of a result only where the program knows that the result is not valid, for example in the wrong branch. |
| `unchecked-outcome` | warning, or notice when the `Await` binds nothing | The run can succeed without having looked at whether a call it awaited succeeded. |
| `unawaited-request` | warning | No step awaits the request. |
| `open-at-success` | warning | The run can succeed on a path that has not awaited a request it made, although another path does. |
| `overwritten-request` | warning | A step overwrites the identity of a request that has not been awaited. Nothing can await it any more. |
| `impossible-comparison` | warning | A comparison with a text that the declared schema does not allow, such as a misspelled `Enum` value, so the two are never equal. |
| `unused-effect` | notice | No reachable step requests a declared effect. |
| `unused-port` | notice | No step sends or receives on a declared port. |
| `analysis-limited` | notice | The program has so many distinct paths that `Check` merged some, which can cause other reports. It never appears alone. |

`Check` follows each path through the program. These count as establishing that a result is valid: comparing `valid` (`schema.ResultValid`) with true, comparing `disposition` with `validated`, finding a value that an empty result cannot have, and for a sub-agent comparing `response_present` with true or `status` with `succeeded`. A copy of one of these in another variable counts too, and so does a flag of your own that is set only where the result was valid. A step that passes the result on together with its `valid` or `disposition` is not reported, because its reader can tell.

## Failing a build

Choose the IDs that your project does not accept, and fail a test on them:

```go
func TestProgram(t *testing.T) {
	diagnostics, err := author.Check(program)
	if err != nil {
		t.Fatal(err)
	}
	fatal := []string{author.CheckUncheckedResult, author.CheckInvalidResult, author.CheckUnawaitedRequest}
	for _, d := range diagnostics {
		if slices.Contains(fatal, d.ID) {
			t.Error(d)
		} else {
			t.Log(d)
		}
	}
}
```

Naming the IDs keeps a new one in a later version from breaking the build. Check each program separately: the templates of sub-agents are programs of their own.

## What it misses

- **Meaning.** It does not know what a value stands for. Two fields given in the wrong order, the wrong event, or a wrong text of the right type are not reported.
- **A disposition that no adapter returns.** Dispositions are chosen by adapters, so a misspelled one looks like any other.
- **A result bound over another result.** When two calls bind their results to the same variable, the second replaces the first without a report.
- **Other programs.** It reads one program. It does not look into the sub-agents it invokes, at the agents it talks to, or at adapters.
- **Lifecycle and admission requests, terminal outcomes and messages.** Only effects and invocations are followed as requests with results.
- **Requests handed on.** A request identity that goes into a list or a message counts as awaited.
- **Results kept from an earlier round of a loop.** A value from an earlier pass is not followed once the same step runs again.
- **Comparisons between two variables** whose allowed values do not overlap, and comparisons with a value computed by `Add`.

## What it reports needlessly

- **A failure that does not matter.** A log entry whose loss is acceptable is still an unchecked outcome. Binding nothing in its `Await` makes it a notice.
- **A check it cannot see**, such as one made by the agent that receives the value, or by an adapter that refuses empty input.
- **Paths that cannot happen** because of how values depend on each other in ways that `Check` does not follow, such as an integer that counts successes. In a large program it also merges paths and then forgets which flags belong together; `analysis-limited` says so.
- **Declarations kept on purpose**, for example an effect that a later version of the program will use.
- **A program built from data**, such as one `Definition` for many inputs, where some inputs leave an effect unused.

Do not change a correct program to silence a report. Leave the ID out of the failing set, or accept that one position in the test, with the reason.

For a step inside `Repeat`, the report is for the first copy that has the problem.
