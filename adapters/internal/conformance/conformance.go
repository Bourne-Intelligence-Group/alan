// Package conformance is a provider-neutral check of the protocol subset ALAN
// needs from a model server. The adapters for each protocol (adapters/openai,
// adapters/anthropic) run it from their own tests, offline against fixture
// servers and, when explicitly configured, live against a real server.
//
// Required semantics are what the adapters actually use: one nonstreaming
// request per effect; a system instruction and one user turn whose content
// may be a JSON record carrying a tool loop's transcript (a multi-turn
// continuation is carried in that record, not in native conversation state);
// a closed JSON-schema output with string, integer, boolean, enum and list
// fields; terminal status, refusal and incompleteness; identifiers, the
// returned model and usage where the server supplies them.
//
// ALAN does not use native tool calls, streaming, server-side conversation
// state, prompt caching or automatic retry. A server is never failed for
// lacking them. A reply that uses one anyway (a native tool call, an event
// stream) is protocol_invalid, because the adapters do not repair replies.
//
// A passing live run is evidence about one server version and one model on
// one date, for this subset only. It is not a claim of full protocol
// compatibility, and a successful text reply alone qualifies nothing.
package conformance

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"

	"github.com/Bourne-Intelligence-Group/alan/adapters/internal/sendproof"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// Config is what a Target needs to build an adapter. KeyHeader is empty for
// the adapter's default credential header.
type Config struct {
	Endpoint, Key, KeyHeader, Model   string
	AllowCustomEndpoint               bool
	MaxOutputTokens, MaxResponseBytes int
}

// Target is one protocol adapter under test.
type Target struct {
	// Protocol is the adapter's Prepared.Protocol.
	Protocol string
	New      func(Config) (effects.Adapter, error)
	// DefaultHeader is the header the key travels in when KeyHeader is
	// empty, and DefaultPrefix what precedes the key there.
	DefaultHeader, DefaultPrefix string
	// KeyHeader reports whether Config.KeyHeader is supported.
	KeyHeader bool
	// SetLookup replaces name resolution for plaintext endpoints and returns
	// a restore function.
	SetLookup func(sendproof.Lookup) func()
	// RequestIDHeader is the response header retained as Candidate.RequestID.
	RequestIDHeader string
	Dialect         Dialect
}

// Dialect writes protocol-specific fixture replies. Each returns a complete
// response body.
type Dialect interface {
	// Text is a completed reply whose single output text is text.
	Text(id, model, text string) string
	Refusal() string
	Incomplete() string
	Failed() string
	// NativeToolCall is a completed reply that calls a native tool instead of
	// answering with text. ALAN requests none.
	NativeToolCall() string
	// TwoTexts is a completed reply with two output texts.
	TwoTexts(text string) string
	// NoncanonicalKey is Text with one protocol key in other letter case.
	NoncanonicalKey(text string) string
	// DuplicateKey is Text with a duplicated protocol key.
	DuplicateKey(text string) string
	// UnknownField is Text with one extra top-level field the protocol may add
	// later. Its disposition is recorded, not required.
	UnknownField(text string) string
	// Answer removes reasoning or thinking parts from a reply, for a
	// diagnostic excerpt of what decided the verdict. It returns the input
	// unchanged when it cannot parse it.
	Answer(response string) string
}

// Case is one required semantic check: a request and a validation of the
// reply. Live runs use Cases; fixture runs pair each with a canned reply.
type Case struct {
	Name    string
	Request effects.Request
	// Fixture is the output text a fixture server returns for the case.
	Fixture string
	// Check validates a live or fixture candidate that was validated.
	Check func(map[string]schema.Value) error
}

func retain(r schema.Record) schema.Retained {
	out, err := r.Retain()
	if err != nil {
		panic(err)
	}
	return out
}

// Cases returns the required request shapes, in order: text, structured
// scalars with an enum, list output, and a tool-loop turn whose input
// carries a multi-turn transcript and whose output names the next tool.
//
// String and list bounds are generous on purpose. The adapters do not send
// maxLength or maxItems to the server (bounds are checked on the reply), so a
// tight bound would test a model's brevity, not the protocol. Live run 1 on
// 2026-12-15 failed the list case on 64-byte actions for that reason.
func Cases() []Case {
	str := func(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }
	textIn := retain(schema.Record{"instructions": str(512), "input": str(512)})
	transcriptRow := schema.Record{"turn": {Kind: "int"}, "role": {Kind: "string", MaxBytes: 16, Enum: []string{"model", "tool"}}, "content": str(256)}
	loopIn := retain(schema.Record{"instructions": str(512), "goal": str(256), "transcript": {Kind: "list", MaxItems: 8, MaxBytes: 4096, Element: transcriptRow}})
	return []Case{
		{
			Name:    "text",
			Request: effects.Request{ID: "conf-text", Key: "conf-text", Effect: "ask", Input: textIn, Output: retain(schema.Record{"answer": str(64)}), Payload: map[string]schema.Value{"instructions": schema.Text("Answer with the single word: ready. Put it in the answer field."), "input": schema.Text("Are you ready?")}},
			Fixture: `{"answer":"ready"}`,
			Check: func(v map[string]schema.Value) error {
				if strings.TrimSpace(v["answer"].Text) == "" {
					return errors.New("empty answer")
				}
				return nil
			},
		},
		{
			Name:    "structured",
			Request: effects.Request{ID: "conf-structured", Key: "conf-structured", Effect: "classify", Input: textIn, Output: retain(schema.Record{"color": {Kind: "string", MaxBytes: 16, Enum: []string{"red", "green", "blue"}}, "count": {Kind: "int"}, "even": {Kind: "bool"}, "note": str(64)}), Payload: map[string]schema.Value{"instructions": schema.Text("Fill every field. color: the color of the sky on a clear day. count: the number 12. even: whether 12 is even. note: one short word."), "input": schema.Text("Fill the record.")}},
			Fixture: `{"color":"blue","count":12,"even":true,"note":"sky"}`,
			Check: func(v map[string]schema.Value) error {
				if v["color"].Text == "" || v["count"].Kind != "int" || v["even"].Kind != "bool" {
					return errors.New("structured fields missing")
				}
				return nil
			},
		},
		{
			Name:    "list",
			Request: effects.Request{ID: "conf-list", Key: "conf-list", Effect: "plan", Input: textIn, Output: retain(schema.Record{"steps": {Kind: "list", MaxItems: 5, MaxBytes: 4096, Element: schema.Record{"order": {Kind: "int"}, "action": str(256)}}}), Payload: map[string]schema.Value{"instructions": schema.Text("Return between one and three steps for making tea, numbered from 1. Each action is a few words."), "input": schema.Text("Plan it.")}},
			Fixture: `{"steps":[{"order":1,"action":"boil water"},{"order":2,"action":"steep"}]}`,
			Check: func(v map[string]schema.Value) error {
				rows, err := v["steps"].Records()
				if err != nil || len(rows) == 0 {
					return errors.New("no steps")
				}
				return nil
			},
		},
		{
			Name: "tool-loop-turn",
			Request: effects.Request{ID: "conf-loop", Key: "conf-loop", Effect: "next", Input: loopIn, Output: retain(schema.Record{"tool": {Kind: "string", MaxBytes: 16, Enum: []string{"lookup", "finish"}}, "argument": str(64)}), Payload: map[string]schema.Value{
				"instructions": schema.Text("You run a tool loop. The transcript shows earlier turns. If a lookup result is already in the transcript, choose tool finish with the answer as argument; otherwise choose lookup."),
				"goal":         schema.Text("Find the capital of France."),
				"transcript": schema.List(
					map[string]schema.Value{"turn": schema.Int(0), "role": schema.Text("model"), "content": schema.Text(`lookup "capital of France"`)},
					map[string]schema.Value{"turn": schema.Int(0), "role": schema.Text("tool"), "content": schema.Text("Paris")},
				),
			}},
			Fixture: `{"tool":"finish","argument":"Paris"}`,
			Check: func(v map[string]schema.Value) error {
				if v["tool"].Text != "lookup" && v["tool"].Text != "finish" {
					return errors.New("tool outside enum")
				}
				return nil
			},
		},
	}
}

// LookupAll answers every name with addrs; LookupCount counts the calls.
func LookupAll(addrs ...string) (sendproof.Lookup, *int) {
	calls := 0
	return func(context.Context, string) ([]netip.Addr, error) {
		calls++
		out := make([]netip.Addr, len(addrs))
		for i, a := range addrs {
			out[i] = netip.MustParseAddr(a)
		}
		return out, nil
	}, &calls
}

// evidenceJSON is everything a candidate would retain.
func evidenceJSON(c effects.Candidate) string {
	b, _ := json.Marshal(c)
	return string(b)
}
