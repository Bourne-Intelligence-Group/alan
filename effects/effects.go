// Package effects defines one-request deployment capabilities. Implementations are
// trusted infrastructure, not programs or model-selected callbacks.
//
// A program requests an effect by name and capability. At run time the
// application registers one [Adapter] per capability in runtime.RunOptions.
// The runtime calls Prepare, which validates and serializes the request
// without I/O, then reserves an attempt durably, and only then calls Execute
// once. Execute returns a [Candidate] whose Disposition is what the store
// retains:
//
//   - "validated": success; the payload is checked against the declared output.
//   - another explicit disposition: a known outcome, retained with valid=false.
//   - "unknown" or empty: the outcome is not known. The call may have acted,
//     so it is never sent again automatically.
//
// For most tools, [Func] builds an adapter from a Go function per effect and
// maps its error to one of these outcomes. Implement [Adapter] directly when
// the adapter has its own wire format, endpoint or token usage, as the model
// adapters in package adapters do.
package effects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Bourne-Intelligence-Group/alan/internal/sendscope"
	"github.com/Bourne-Intelligence-Group/alan/schema"
	"io"
	"os"
	"unicode/utf8"
)

const MaxAssets = 64
const MaxAssetBytes = 1 << 20
const MaxCorpusBytes = 4 << 20
const MaxWireBytes = 1 << 20

// Asset is a retained UTF-8 document. Source is provenance only, never read on recovery.
type Asset struct{ ID, Source, Version, Content string }

func NewAsset(id, source string, content []byte) (Asset, error) {
	a := Asset{ID: id, Source: source, Content: string(content)}
	sum := sha256.Sum256(content)
	a.Version = hex.EncodeToString(sum[:])
	return a, a.Check()
}
func (a Asset) Check() error {
	sum := sha256.Sum256([]byte(a.Content))
	if schema.CheckIdentifier(a.ID) != nil || len(a.ID) > 512 || len(a.Source) > 4096 || !utf8.ValidString(a.Source) || !utf8.ValidString(a.Content) || len(a.Content) > MaxAssetBytes || a.Version != hex.EncodeToString(sum[:]) {
		return errors.New("invalid corpus asset")
	}
	return nil
}

// Snapshot reads an explicitly selected file once, before Create/Run.
func Snapshot(id, path string) (Asset, error) {
	f, e := os.Open(path)
	if e != nil {
		return Asset{}, e
	}
	defer f.Close()
	b, e := io.ReadAll(io.LimitReader(f, MaxAssetBytes+1))
	if e != nil {
		return Asset{}, e
	}
	return NewAsset(id, path, b)
}
func CheckAssets(assets []Asset) error {
	if len(assets) > MaxAssets {
		return errors.New("too many corpus documents")
	}
	n := 0
	seen := map[string]bool{}
	for _, a := range assets {
		if e := a.Check(); e != nil {
			return e
		}
		if seen[a.ID] {
			return errors.New("duplicate document identity")
		}
		seen[a.ID] = true
		n += len(a.Content)
	}
	if n > MaxCorpusBytes {
		return errors.New("corpus byte limit")
	}
	return nil
}

type Request struct {
	ID, Key, Capability, Effect string
	Input, Output               schema.Retained
	Payload                     map[string]schema.Value
	Assets                      []Asset
}

// Prepared contains all selected non-secret settings and exact wire bytes.
// Endpoint is deployment configuration, never taken from Payload.
type Prepared struct {
	Request                           Request
	Digest                            string
	Protocol, Endpoint, Model         string
	MaxOutputTokens, MaxResponseBytes int
	Wire                              string
}

type attemptKey struct{}

// WithAttempt returns a context that carries attempt for Attempt to read. The
// runtime sets it on the context of each Execute call. A test of an adapter
// can set it too. Each call starts a new attempt, which also scopes the
// evidence of adapters/httpcall: do not call it inside a tool.
func WithAttempt(ctx context.Context, attempt int64) context.Context {
	return context.WithValue(sendscope.With(ctx), attemptKey{}, attempt)
}

// Attempt returns the attempt number of the call that ctx belongs to: the
// owner epoch of the call's one dispatch, or 0 when ctx carries none, as in
// Prepare. An adapter that delivers to another ALAN store passes it as
// runtime.Input.Attempt, so that the receiver's answer names the attempt it is
// about. It is not part of the request, its digest or its retained form.
func Attempt(ctx context.Context) int64 {
	attempt, _ := ctx.Value(attemptKey{}).(int64)
	return attempt
}

// Usage contains optional provider-reported, nonnegative token counts. A nil
// counter means unreported. Details may be nil or a complete JSON value.
type Usage struct {
	InputTokens, OutputTokens, TotalTokens *int64
	Details                                json.RawMessage
}

// Candidate is a response to exactly one Prepared request. Return the supplied
// ID and Key. Use "validated" for a successful payload and another explicit
// disposition for a known rejection. The result then has valid=false and
// typed default payload fields. Empty and "unknown" leave the paid operation
// unresolved across restart. A missing or malformed response cannot establish
// whether the external action happened. An adapter may report a known
// failure such as "connect_failed" only when it can prove the request never
// left the host.
type Candidate struct {
	ID, Key, Disposition string
	Payload              map[string]schema.Value
	// HTTPStatus is zero when absent, or an HTTP status from 100 through 599.
	HTTPStatus                                     int
	RequestID, ResponseID, ReturnedModel, Response string
	Usage                                          *Usage
}

// Adapter.Prepare must be pure, bounded, nonblocking serialization and config
// validation: no I/O, goroutines, Store access or policy. Execute is called only
// in a bounded worker after authorization and durable attempt reservation. It
// performs one effect, has no Store, and must respect context cancellation.
// Implementations are trusted deployment code; this is not a sandbox.
//
// The runner cancels Execute's context when the per-call timeout expires, the
// caller's context ends or the Store closes. It does not cancel an admitted
// call because Run stopped for a budget or an error: Run waits for the call and
// records its result. Two faults are contained rather than trusted away. A
// panic in Execute, and an Execute still running after a fixed grace beyond
// the end of its context, each leave that one operation unknown, exactly as an
// "unknown" candidate does, and Run returns an error. The operation is never
// dispatched again. An abandoned Execute can still send, so its owner keeps the
// store lock until Execute returns or the process exits, even after Close:
// until then Open returns ErrLocked everywhere and no later owner can release
// the operation. A panic in Prepare is returned as an error before any
// reservation, so the request stays available.
type Adapter interface {
	Prepare(Request) (Prepared, error)
	Execute(context.Context, Prepared) Candidate
}

// Copy gives exclusive ownership of nested containers for JSON-round-trippable
// values. It is intended for already-validated ALAN data. For arbitrary input,
// use encoding/json directly and check its marshal and unmarshal errors.
func Copy[T any](v T) T { b, _ := json.Marshal(v); var out T; _ = json.Unmarshal(b, &out); return out }
func Freeze(p Prepared) Prepared {
	p.Digest = ""
	b, _ := json.Marshal(p)
	sum := sha256.Sum256(b)
	p.Digest = hex.EncodeToString(sum[:])
	return p
}
func CheckPrepared(p Prepared) error {
	if p.Digest != "" && Freeze(p).Digest != p.Digest {
		return errors.New("prepared digest mismatch")
	}
	if p.Protocol == "" || !utf8.ValidString(p.Protocol) || len(p.Wire) > MaxWireBytes || !utf8.ValidString(p.Wire) || p.MaxResponseBytes < 1 || p.MaxResponseBytes > MaxWireBytes || p.MaxOutputTokens < 0 || !utf8.ValidString(p.Model) || !utf8.ValidString(p.Endpoint) {
		return errors.New("invalid prepared effect")
	}
	return nil
}

// Result normalizes unsuccessful candidates to typed zeros. The runtime owns the
// envelope and independently validates successful payloads.
func Result(output schema.Record, c Candidate) (map[string]schema.Value, string) {
	d := c.Disposition
	if d == "" || len(d) > 128 || !utf8.ValidString(d) {
		d = "protocol_invalid"
	}
	valid := d == "validated"
	if valid && output.Validate(c.Payload) != nil {
		valid = false
		d = "schema_invalid"
	}
	v := map[string]schema.Value{}
	for k, f := range output {
		if valid {
			v[k] = c.Payload[k].Clone()
		} else {
			v[k] = schema.Default(f)
		}
	}
	v["valid"] = schema.Bool(valid)
	v["disposition"] = schema.Text(d)
	return v, d
}
