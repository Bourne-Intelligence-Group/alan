// Command seatbooker books a seat with one service and then emails a
// confirmation with another. It has no model and needs no API key: without
// URLs it uses two local files as the services.
//
//	seatbooker init gala.db GoConf-2026 "Ada Lovelace" ada@example.com
//	seatbooker run gala.db [--booking-url URL] [--email-url URL]
//	seatbooker status gala.db
//	seatbooker replay gala.db
//
// services.go shows how a tool should classify an HTTP call. A complete 200
// response that affirms the booking and carries every field the program uses is
// a success. The service's own "sold_out" and a connection that was never made
// are known failures. Everything else is unknown: the run stays open, the call
// is not sent again, and no confirmation goes out.
package main

import (
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

const agentSubject = "booker"

var bookerRun = runtime.RunID{Subject: agentSubject, Generation: 1}

// Bounds of the values the services return.
const (
	maxID   = 64
	maxSeat = 16
)

func text(n int) schema.Field {
	return schema.Field{Kind: "string", MaxBytes: n}
}

func program() (author.Artifact, error) {
	return author.Compile(author.Definition{
		Name: "seat-booking",
		Inputs: schema.Record{
			"event":  text(64),
			"person": text(64),
			"email":  text(128),
		},
		Outputs: schema.Record{
			"booking_id": text(maxID),
			"seat":       text(maxSeat),
			"message_id": text(maxID),
		},
		Effects: map[string]author.Effect{
			"book_seat": {
				Capability: "booking",
				Input: schema.Record{
					"event":  text(64),
					"person": text(64),
					"email":  text(128),
				},
				Output: schema.Record{
					"booking_id": text(maxID),
					"seat":       text(maxSeat),
				},
			},
			"send_confirmation": {
				Capability: "email",
				Input: schema.Record{
					"event":      text(64),
					"person":     text(64),
					"email":      text(128),
					"booking_id": text(maxID),
					"seat":       text(maxSeat),
				},
				Output: schema.Record{
					"message_id": text(maxID),
				},
			},
		},
		Steps: []author.Step{
			author.Request("book_req", "book_seat", map[string]author.Expr{
				"event":  author.Var("event"),
				"person": author.Var("person"),
				"email":  author.Var("email"),
			}, nil),
			author.Await("book_seat", "book_req", map[string]string{
				"booking_id":             "booking_id",
				"seat":                   "seat",
				schema.ResultValid:       "booked",
				schema.ResultDisposition: "book_disposition",
			}),
			author.IfEqual(author.Var("booked"), author.Boolean(true), []author.Step{
				author.Request("email_req", "send_confirmation", map[string]author.Expr{
					"event":      author.Var("event"),
					"person":     author.Var("person"),
					"email":      author.Var("email"),
					"booking_id": author.Var("booking_id"),
					"seat":       author.Var("seat"),
				}, nil),
				author.Await("send_confirmation", "email_req", map[string]string{
					"message_id":             "message_id",
					schema.ResultValid:       "emailed",
					schema.ResultDisposition: "email_disposition",
				}),
				author.IfEqual(author.Var("emailed"), author.Boolean(true),
					[]author.Step{author.Success()},
					[]author.Step{author.Failure()},
				),
			}, []author.Step{
				author.Failure(),
			}),
		},
	})
}

func provision(args []string) (runtime.Provision, error) {
	if len(args) != 3 || args[0] == "" || args[1] == "" || args[2] == "" {
		return runtime.Provision{}, host.ErrUsage
	}
	artifact, err := program()
	if err != nil {
		return runtime.Provision{}, err
	}
	return author.Application{
		agentSubject: {
			Artifact: artifact,
			Inputs: map[string]schema.Value{
				"event":  schema.Text(args[0]),
				"person": schema.Text(args[1]),
				"email":  schema.Text(args[2]),
			},
		},
	}.Provision()
}

func adapters(store string, args []string) (map[string]effects.Adapter, error) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	bookingURL := fs.String("booking-url", "", "optional HTTP base URL for the booking service")
	emailURL := fs.String("email-url", "", "optional HTTP base URL for the email service")
	bookingsFile := fs.String("bookings-file", store+".bookings.json", "path to local bookings JSON file")
	emailsFile := fs.String("emails-file", store+".emails.json", "path to local emails JSON file")
	capacity := fs.Int("capacity", 10, "maximum seats per event for local booking service (negative means 0)")
	if err := fs.Parse(args); err != nil {
		return nil, host.ErrUsage
	}
	if fs.NArg() != 0 {
		return nil, host.ErrUsage
	}
	return map[string]effects.Adapter{
		"booking": bookingAdapter(*bookingURL, *bookingsFile, *capacity),
		"email":   emailAdapter(*emailURL, *emailsFile),
	}, nil
}

func status(snap *runtime.ExecutionSnapshot, out io.Writer) error {
	host.Summarize(snap, out)
	r, ok := snap.Run(bookerRun)
	if !ok {
		return nil
	}
	d := r.Projection.Data
	if v, ok := d["event"]; ok {
		fmt.Fprintf(out, "event=%s person=%s email=%s\n", v.Text, d["person"].Text, d["email"].Text)
	}
	if v, ok := d["booking_id"]; ok && v.Text != "" {
		fmt.Fprintf(out, "booking_id=%s seat=%s\n", v.Text, d["seat"].Text)
	}
	if v, ok := d["message_id"]; ok && v.Text != "" {
		fmt.Fprintf(out, "message_id=%s\n", v.Text)
	}
	if v, ok := d["book_disposition"]; ok && v.Text != "" {
		fmt.Fprintf(out, "book_disposition=%s\n", v.Text)
	}
	if v, ok := d["email_disposition"]; ok && v.Text != "" {
		fmt.Fprintf(out, "email_disposition=%s\n", v.Text)
	}
	return nil
}

var app = host.App{
	Name:      "seatbooker",
	Provision: provision,
	Adapters:  adapters,
	Status:    status,
	Options: runtime.RunOptions{
		MaxSteps:        64,
		MaxDispatch:     16,
		ExternalTimeout: 10 * time.Second,
	},
}

func main() { app.Main() }
