package effects

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ToolFunc performs one effect for a Func adapter. It receives the authorized
// request, whose Payload has already been checked against the declared input,
// and returns the output fields.
//
// The error decides what the store retains, so return it with care:
//
//   - nil: the call succeeded. The runtime checks the fields against the
//     declared output and retains them as a validated result.
//   - an error made by [Known]: the outcome is known and is the given
//     disposition, for example "no_such_document". The result has valid=false.
//   - any other error, including a context error: the outcome is unknown. The
//     function may have acted before it failed, so the call is never sent
//     again automatically and stays unresolved.
//
// A ToolFunc runs once per committed request. It must honor ctx and may
// perform real side effects. ctx ends at RunOptions.ExternalTimeout and when
// the run is cancelled, which package host does on the first Ctrl-C or
// SIGTERM. A request that ctx cuts off may have been received, so return its
// error as it is: the outcome is unknown.
type ToolFunc func(ctx context.Context, r Request) (map[string]schema.Value, error)

// DefaultFuncResponseBytes is the response bound a Func adapter declares when
// FuncOptions.MaxResponseBytes is zero.
const DefaultFuncResponseBytes = 1 << 16

// NotCalledDisposition is the known result a Func adapter reports when its
// context had already ended before the function was called. Nothing was
// attempted, so the outcome is known rather than unknown.
const NotCalledDisposition = "not_called"

// KnownError reports a known outcome from a ToolFunc. Make one with [Known].
type KnownError struct{ Disposition string }

func (e *KnownError) Error() string { return "effects: known outcome " + e.Disposition }

// Known returns an error that tells a Func adapter the outcome is known: the
// call did not succeed and the store should retain disposition, for example
// "no_match" or "rejected". Use it only when the function knows what happened.
// The disposition must be valid UTF-8, at most 128 bytes, and must not be
// empty, "validated" or "unknown"; otherwise the adapter treats the error as
// unknown. The runtime assigns "grant_denied", "unresolved_duplicate",
// "released_unknown" and "peer_not_applied" itself, and "withdrawn" in a store
// with deadlines on calls (author.AwaitWithin): a call that reports one of
// them is retained as "protocol_invalid".
func Known(disposition string) error { return &KnownError{Disposition: disposition} }

// FuncOptions configures [FuncWith].
type FuncOptions struct {
	// Protocol names the adapter's request format in retained evidence, for
	// example "myapp/corpus/v1". Change it when the meaning of a call changes.
	Protocol string
	// Effects maps each effect name this adapter serves to its function.
	Effects map[string]ToolFunc
	// MaxResponseBytes bounds the response evidence the adapter may return.
	// Zero means DefaultFuncResponseBytes.
	MaxResponseBytes int
}

// Func returns an Adapter that serves each named effect by calling a Go
// function. Register it under the capability that declares those effects:
//
//	corpus := effects.Func("myapp/corpus/v1", map[string]effects.ToolFunc{
//		"search": search,
//		"read":   read,
//	})
//	options.Adapters = map[string]effects.Adapter{"corpus": corpus}
//
// Prepare refuses an effect without a function and a payload that does not
// match the declared input, before any attempt is reserved. Execute calls the
// function once and maps its error as described at [ToolFunc]. A panic in the
// function is contained by the runtime and leaves the call unknown.
func Func(protocol string, fns map[string]ToolFunc) Adapter {
	return FuncWith(FuncOptions{Protocol: protocol, Effects: fns})
}

// FuncWith is Func with every option.
func FuncWith(o FuncOptions) Adapter {
	fns := make(map[string]ToolFunc, len(o.Effects))
	for k, v := range o.Effects {
		fns[k] = v
	}
	if o.MaxResponseBytes == 0 {
		o.MaxResponseBytes = DefaultFuncResponseBytes
	}
	o.Effects = fns
	return funcAdapter{o}
}

type funcAdapter struct{ o FuncOptions }

// HasEffect reports whether the adapter has a function for an effect. The
// runtime uses it to find a missing one before the first call of a run.
func (a funcAdapter) HasEffect(name string) bool { return a.o.Effects[name] != nil }

func (a funcAdapter) Prepare(r Request) (Prepared, error) {
	if a.o.Protocol == "" || !utf8.ValidString(a.o.Protocol) {
		return Prepared{}, errors.New("effects: Func adapter needs a protocol name")
	}
	if a.o.MaxResponseBytes < 1 || a.o.MaxResponseBytes > MaxWireBytes {
		return Prepared{}, fmt.Errorf("effects: Func MaxResponseBytes must be 1 through %d", MaxWireBytes)
	}
	if a.o.Effects[r.Effect] == nil {
		return Prepared{}, fmt.Errorf("effects: Func adapter %s has no function for effect %q", a.o.Protocol, r.Effect)
	}
	if err := r.Input.Record.Validate(r.Payload); err != nil {
		return Prepared{}, fmt.Errorf("effects: %s %s input: %w", a.o.Protocol, r.Effect, err)
	}
	return Prepared{Request: Copy(r), Protocol: a.o.Protocol, MaxResponseBytes: a.o.MaxResponseBytes}, nil
}

func (a funcAdapter) Execute(ctx context.Context, p Prepared) Candidate {
	c := Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "unknown"}
	fn := a.o.Effects[p.Request.Effect]
	if fn == nil {
		return c
	}
	if ctx.Err() != nil {
		c.Disposition = NotCalledDisposition
		return c
	}
	payload, err := fn(ctx, Copy(p.Request))
	if err == nil {
		c.Disposition, c.Payload = "validated", payload
		return c
	}
	var known *KnownError
	if errors.As(err, &known) && knownDisposition(known.Disposition) {
		c.Disposition = known.Disposition
	}
	return c
}

func knownDisposition(d string) bool {
	return d != "" && d != "validated" && d != "unknown" && len(d) <= 128 && utf8.ValidString(d)
}
