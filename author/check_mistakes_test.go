package author_test

// The 20 mistakes of the consumer study of 2026-12-23, made in a seat-booking
// program, with what each one does. The study found that Compile refused 8 and
// that some of the others did real harm: mistake 09 confirms a booking that
// does not exist. This is the regression suite for Check and for Compile's
// errors. An expected refusal or report may improve, but not disappear.

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

type (
	steps = []author.Step
	exprs = map[string]author.Expr
	names = map[string]string
)

func textUpTo(n int) schema.Field { return schema.Field{Kind: "string", MaxBytes: n} }

func v(n string) author.Expr { return author.Var(n) }

// parts is the seat-booking program in pieces that a mistake can replace.
type parts struct {
	def                             author.Definition
	book, awaitBook, email, awaitEm author.Step
	afterBook                       func(p *parts, onBooked steps) steps
	afterEmail                      func(p *parts) steps
}

func seat() *parts {
	trip := schema.Record{"event": textUpTo(64), "person": textUpTo(64), "email": textUpTo(128)}
	return &parts{
		def: author.Definition{Name: "seat-booking", Inputs: trip,
			Outputs: schema.Record{"booking_id": textUpTo(64), "seat": textUpTo(16), "message_id": textUpTo(64)},
			Effects: map[string]author.Effect{
				"book_seat": {Capability: "booking", Input: trip, Output: schema.Record{"booking_id": textUpTo(64), "seat": textUpTo(16)}},
				"send_confirmation": {Capability: "email", Input: schema.Record{"event": textUpTo(64), "person": textUpTo(64), "email": textUpTo(128), "booking_id": textUpTo(64), "seat": textUpTo(16)},
					Output: schema.Record{"message_id": textUpTo(64)}},
			}},
		book:      author.Request("book_req", "book_seat", exprs{"event": v("event"), "person": v("person"), "email": v("email")}, nil),
		awaitBook: author.Await("book_seat", "book_req", names{"booking_id": "booking_id", "seat": "seat", "valid": "booked", "disposition": "book_disposition"}),
		email:     author.Request("email_req", "send_confirmation", emailInput(), nil),
		awaitEm:   author.Await("send_confirmation", "email_req", names{"message_id": "message_id", "valid": "emailed", "disposition": "email_disposition"}),
		afterBook: func(_ *parts, booked steps) steps {
			return steps{author.IfEqual(v("booked"), author.Boolean(true), booked, steps{author.Failure()})}
		},
		afterEmail: func(*parts) steps {
			return steps{author.IfEqual(v("emailed"), author.Boolean(true), steps{author.Success()}, steps{author.Failure()})}
		},
	}
}
func emailInput() exprs {
	return exprs{"event": v("event"), "person": v("person"), "email": v("email"), "booking_id": v("booking_id"), "seat": v("seat")}
}
func (p *parts) definition() author.Definition {
	d := p.def
	d.Steps = append(steps{p.book, p.awaitBook}, p.afterBook(p, append(steps{p.email, p.awaitEm}, p.afterEmail(p)...))...)
	return d
}

type mistake struct {
	id, what string
	edit     func(*parts)
	// world is what the services do; empty means both work.
	world string
}

var catalogue = []mistake{
	{"01", "none (the correct program)", func(*parts) {}, "sold out"},
	{"02", "misspelled effect name", func(p *parts) { p.book = author.Request("book_req", "book_saet", exprs{}, nil) }, ""},
	{"03", "misspelled variable", func(p *parts) {
		x := emailInput()
		x["seat"] = v("seatt")
		p.email = author.Request("email_req", "send_confirmation", x, nil)
	}, ""},
	{"04", "forgotten request field", func(p *parts) {
		x := emailInput()
		delete(x, "seat")
		p.email = author.Request("email_req", "send_confirmation", x, nil)
	}, ""},
	{"05", "wrong type for a field", func(p *parts) {
		x := emailInput()
		x["seat"] = author.Integer(4)
		p.email = author.Request("email_req", "send_confirmation", x, nil)
	}, ""},
	{"06", "arguments of Await in the order of Request", func(p *parts) { p.awaitBook = author.Await("book_req", "book_seat", names{"valid": "booked"}) }, ""},
	{"07", "awaiting the wrong call", func(p *parts) {
		p.awaitEm = author.Await("send_confirmation", "book_req", names{"message_id": "message_id", "valid": "emailed"})
	}, ""},
	{"08", "two fields swapped (person and event)", func(p *parts) {
		p.book = author.Request("book_req", "book_seat", exprs{"event": v("person"), "person": v("event"), "email": v("email")}, nil)
	}, ""},
	{"09", "result used without checking it", func(p *parts) { p.afterBook = func(_ *parts, b steps) steps { return b } }, "sold out"},
	{"10", "check the wrong way round", func(p *parts) {
		p.afterBook = func(_ *parts, b steps) steps {
			return steps{author.IfEqual(v("booked"), author.Boolean(false), b, steps{author.Failure()})}
		}
	}, "sold out"},
	{"11", "both failures lead to success", func(p *parts) { p.afterEmail = func(*parts) steps { return steps{author.Success()} } }, "email refused"},
	{"12", "checked the first call's flag after the second call", func(p *parts) {
		p.afterEmail = func(*parts) steps {
			return steps{author.IfEqual(v("booked"), author.Boolean(true), steps{author.Success()}, steps{author.Failure()})}
		}
	}, "email refused"},
	{"13", "email requested and never awaited", func(p *parts) {
		p.def.Outputs = schema.Record{"booking_id": textUpTo(64), "seat": textUpTo(16)}
		p.awaitEm, p.afterEmail = author.Success(), func(*parts) steps { return nil }
	}, "email refused"},
	{"14", "flag compared with the text \"true\"", func(p *parts) {
		p.afterBook = func(_ *parts, b steps) steps {
			return steps{author.IfEqual(v("booked"), author.String("true"), b, steps{author.Failure()})}
		}
	}, ""},
	{"15", "second result overwrites the first (both bound to \"id\")", func(p *parts) {
		p.def.Outputs = schema.Record{"id": textUpTo(64), "seat": textUpTo(16)}
		p.awaitBook = author.Await("book_seat", "book_req", names{"booking_id": "id", "seat": "seat", "valid": "booked"})
		x := emailInput()
		x["booking_id"] = v("id")
		p.email = author.Request("email_req", "send_confirmation", x, nil)
		p.awaitEm = author.Await("send_confirmation", "email_req", names{"message_id": "id", "valid": "emailed"})
	}, ""},
	{"16", "misspelled disposition", func(p *parts) {
		p.afterBook = func(_ *parts, b steps) steps {
			return steps{author.IfEqual(v("booked"), author.Boolean(true), b, steps{author.IfEqual(v("book_disposition"), author.String("soldout"), steps{author.Failure()}, steps{author.Failure()})})}
		}
	}, "sold out"},
	{"17", "a branch that does not end", func(p *parts) {
		p.afterBook = func(_ *parts, b steps) steps { return steps{author.IfEqual(v("booked"), author.Boolean(true), b, nil)} }
	}, ""},
	{"18", "adapter leaves out a result field", func(*parts) {}, "no seat field"},
	{"19", "adapter returns a longer value than declared", func(*parts) {}, "long seat"},
	{"20", "adapter for one capability not registered", func(*parts) {}, "no email adapter"},
	{"21", "adapter has no function for the effect", func(*parts) {}, "email adapter misnamed"},
}

// mistakeResults gives, for each mistake, the text of Compile's refusal, or
// what the accepted program does and what Check reports.
var mistakeResults = map[string]struct {
	refusal []string
	does    string
	reports []string
}{
	"01": {does: `run=failed bookings=[] emails=[]`},
	"02": {refusal: []string{`steps/0:request: unsupported effect "book_saet"; did you mean "book_seat"?`}},
	"03": {refusal: []string{`value "seatt" is not definitely available`, `did you mean "seat"?`}},
	"04": {refusal: []string{`payload fields differ from schema: missing "seat"`}},
	"05": {refusal: []string{`payload "seat" expects string, and the value is int`}},
	"06": {refusal: []string{`steps/1:await: unsupported effect "book_req"`, `Await takes the effect first`, `Await("book_seat", "book_req", ...)`}},
	"07": {refusal: []string{`"book_req" holds the request for "book_seat"`}},
	"08": {does: `run=succeeded bookings=["Ada/GoConf"] emails=["seat=\"A1\" booking=\"bk-1\""]`},
	"09": {does: `run=succeeded bookings=[] emails=["seat=\"\" booking=\"\""]`, reports: []string{author.CheckUncheckedResult}},
	"10": {does: `run=succeeded bookings=[] emails=["seat=\"\" booking=\"\""]`, reports: []string{author.CheckInvalidResult}},
	"11": {does: `run=succeeded bookings=["GoConf/Ada"] emails=[]`, reports: []string{author.CheckUncheckedResult}},
	"12": {does: `run=succeeded bookings=["GoConf/Ada"] emails=[]`, reports: []string{author.CheckUncheckedResult}},
	"13": {does: `run=succeeded bookings=["GoConf/Ada"] emails=[]`, reports: []string{author.CheckUnawaitedRequest}},
	"14": {refusal: []string{`branch type mismatch: bool and string`, `Boolean(true)`}},
	"15": {does: `run=succeeded bookings=["GoConf/Ada"] emails=["seat=\"A1\" booking=\"bk-1\""]`},
	"16": {does: `run=failed bookings=[] emails=[]`},
	"17": {refusal: []string{`steps/2:if: control requires later terminal step`, `Success or Failure`}},
	"18": {does: `run=failed bookings=["GoConf/Ada"] emails=[]`},
	"19": {does: `run=failed bookings=["GoConf/Ada"] emails=[]`},
	// The second line is the same with RunOptions.RequireAdapters.
	"20": {does: `run=open error="adapter capability unavailable: \"email\"" bookings=["GoConf/Ada"]
run=open error="adapter capability unavailable: no adapter \"email\" for effect \"send_confirmation\"" bookings=[]`},
	"21": {does: `run=open error="adapter configuration/preparation rejected for capability \"email\" effect \"send_confirmation\"" bookings=["GoConf/Ada"]
run=open error="adapter capability unavailable: adapter \"email\" has no function for effect \"send_confirmation\"" bookings=[]`},
}

func TestSeatBookingMistakes(t *testing.T) {
	for _, m := range catalogue {
		t.Run(m.id+" "+m.what, func(t *testing.T) {
			p, want := seat(), mistakeResults[m.id]
			m.edit(p)
			a, err := author.Compile(p.definition())
			if len(want.refusal) > 0 {
				for _, text := range append(want.refusal, "step written at author/check_mistakes_test.go:") {
					if err == nil || !strings.Contains(err.Error(), text) {
						t.Errorf("Compile: %v, want %q", err, text)
					}
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := bookOnce(t, a, m.world); got != want.does {
				t.Errorf("the program does\n%s, want\n%s", got, want.does)
			}
			found, err := author.Check(a)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, d := range found {
				ids = append(ids, d.ID)
			}
			if got := slices.Compact(ids); !slices.Equal(got, want.reports) {
				t.Errorf("Check reports %v, want %v", got, want.reports)
			}
		})
	}
}

func bookOnce(t *testing.T, a author.Artifact, world string) string {
	prov, err := author.Application{"booker": {Artifact: a, Inputs: map[string]schema.Value{
		"event": schema.Text("GoConf"), "person": schema.Text("Ada"), "email": schema.Text("ada@example.com")}}}.Provision()
	if err != nil {
		return "PROVISION: " + err.Error()
	}
	var booked, emails []string
	adapters := func() map[string]effects.Adapter {
		out := map[string]effects.Adapter{
			"booking": effects.Func("b/v1", map[string]effects.ToolFunc{"book_seat": func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
				if world == "sold out" {
					return nil, effects.Known("sold_out")
				}
				booked = append(booked, r.Payload["event"].Text+"/"+r.Payload["person"].Text)
				res := map[string]schema.Value{"booking_id": schema.Text("bk-1"), "seat": schema.Text("A1")}
				if world == "no seat field" {
					delete(res, "seat")
				}
				if world == "long seat" {
					res["seat"] = schema.Text("Balcony row 12 seat 4")
				}
				return res, nil
			}}),
		}
		name := "send_confirmation"
		if world == "email adapter misnamed" {
			name = "send_confirmations"
		}
		if world != "no email adapter" {
			out["email"] = effects.Func("e/v1", map[string]effects.ToolFunc{name: func(_ context.Context, r effects.Request) (map[string]schema.Value, error) {
				if world == "email refused" {
					return nil, effects.Known("mailbox_unavailable")
				}
				emails = append(emails, fmt.Sprintf("seat=%q booking=%q", r.Payload["seat"].Text, r.Payload["booking_id"].Text))
				return map[string]schema.Value{"message_id": schema.Text("msg-1")}, nil
			}})
		}
		return out
	}
	if strings.Contains(world, "email adapter") {
		result := direct(t, prov, adapters(), false) + fmt.Sprintf(" bookings=%q", booked)
		booked = nil
		return result + "\n" + direct(t, prov, adapters(), true) + fmt.Sprintf(" bookings=%q", booked)
	}
	snap := alantest.Run(t, alantest.Agent{Provision: prov, Adapters: adapters})
	r := snap.Runs[0].Projection
	return fmt.Sprintf("run=%s bookings=%q emails=%q", r.Status, booked, emails)
}

// direct is used where alantest.Run would stop the test on the run's error.
func direct(t *testing.T, prov runtime.Provision, adapters map[string]effects.Adapter, required bool) string {
	path := filepath.Join(t.TempDir(), "s.sqlite")
	s, err := runtime.Create(t.Context(), path, prov, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	_, runErr := s.Run(t.Context(), runtime.RunOptions{Adapters: adapters, RequireAdapters: required, MaxSteps: 50, MaxDispatch: 10})
	s.Close()
	snap, err := runtime.InspectExecution(t.Context(), path, runtime.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("run=%s error=%q", snap.Runs[0].Projection.Status, runErr)
}
