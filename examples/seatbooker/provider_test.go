package main

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeProviders serves both services and counts the requests that arrive.
type fakeProviders struct {
	*httptest.Server
	booked, mailed atomic.Int32
}

func newProviders(t *testing.T, book, send http.HandlerFunc) *fakeProviders {
	p := &fakeProviders{}
	count := func(n *atomic.Int32, h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			n.Add(1)
			h(w, r)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /book", count(&p.booked, book))
	mux.HandleFunc("POST /send", count(&p.mailed, send))
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func says(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		io.WriteString(w, body)
	}
}

const (
	goodBooking = `{"status":"confirmed","booking_id":"bk-1","seat":"A1"}`
	goodEmail   = `{"status":"sent","message_id":"msg-1"}`
)

// bookVia runs the application against url and returns its status output.
func bookVia(t *testing.T, url string) string {
	t.Helper()
	store := filepath.Join(t.TempDir(), "book.sqlite")
	runCLI(t, "init", store, "GoConf-2026", "Ada Lovelace", "ada@example.com")
	runCLI(t, "run", store, "--booking-url", url, "--email-url", url)
	// A second run must not send an unresolved call again.
	runCLI(t, "run", store, "--booking-url", url, "--email-url", url)
	status := runCLI(t, "status", store)
	runCLI(t, "replay", store)
	return status
}

func expect(t *testing.T, status string, p *fakeProviders, booked, mailed int32, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(status, w) {
			t.Errorf("status lacks %q:\n%s", w, status)
		}
	}
	if b, m := p.booked.Load(), p.mailed.Load(); b != booked || m != mailed {
		t.Errorf("providers received %d bookings and %d emails, want %d and %d", b, m, booked, mailed)
	}
}

func TestGoodAnswersSucceed(t *testing.T) {
	p := newProviders(t, says(200, goodBooking), says(200, goodEmail))
	expect(t, bookVia(t, p.URL), p, 1, 1, "booker/1 succeeded", "booking_id=bk-1 seat=A1", "message_id=msg-1")
}

// An answer that does not confirm the booking leaves it unresolved: the seat
// may be taken, so the call is not a success, not a failure and not repeated.
func TestInsufficientBookingAnswerIsNotSuccess(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"empty object":       says(200, `{}`),
		"null":               says(200, `null`),
		"empty body":         says(200, ``),
		"not JSON":           says(200, `<html>ok</html>`),
		"no booking id":      says(200, `{"status":"confirmed","seat":"A1"}`),
		"blank seat":         says(200, `{"status":"confirmed","booking_id":"bk-1","seat":" "}`),
		"seat too long":      says(200, `{"status":"confirmed","booking_id":"bk-1","seat":"`+strings.Repeat("A", 17)+`"}`),
		"no status":          says(200, `{"booking_id":"bk-1","seat":"A1"}`),
		"pending":            says(200, `{"status":"pending","booking_id":"bk-1","seat":"A1"}`),
		"accepted not done":  says(202, goodBooking),
		"server error":       says(500, goodBooking),
		"unexplained 409":    says(409, `{"error":"version conflict"}`),
		"redirect elsewhere": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", 303) },
	} {
		t.Run(name, func(t *testing.T) {
			p := newProviders(t, h, says(200, goodEmail))
			expect(t, bookVia(t, p.URL), p, 1, 0, "booker/1 open", "booking book_seat: sent with no result retained")
		})
	}
}

func TestInsufficientEmailAnswerIsNotSuccess(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"empty object":  says(200, `{}`),
		"no message id": says(200, `{"status":"sent"}`),
		"bounced":       says(200, `{"status":"bounced","message_id":"msg-1"}`),
		"server error":  says(503, goodEmail),
	} {
		t.Run(name, func(t *testing.T) {
			p := newProviders(t, says(200, goodBooking), h)
			expect(t, bookVia(t, p.URL), p, 1, 1, "booker/1 open", "email send_confirmation: sent with no result retained")
		})
	}
}

func TestSoldOutOverHTTPIsKnown(t *testing.T) {
	p := newProviders(t, says(409, `{"error":"sold_out"}`), says(200, goodEmail))
	expect(t, bookVia(t, p.URL), p, 1, 0, "booker/1 failed", "book_disposition=sold_out")
}

// The email service receives the request and dies without answering. The email
// may have gone out, so it is neither sent again nor recorded as unsent.
func TestEmailLostWithItsServiceIsUnresolved(t *testing.T) {
	for _, dies := range []bool{true, false} {
		t.Run(fmt.Sprintf("dies=%v", dies), func(t *testing.T) {
			var started atomic.Pointer[fakeProviders] // the handler runs on the server's goroutines
			p := newProviders(t, says(200, goodBooking), func(w http.ResponseWriter, _ *http.Request) {
				p := started.Load()
				if p.mailed.Load() > 1 {
					says(200, goodEmail)(w, nil) // a repeat would hide the loss
					return
				}
				if dies {
					p.Listener.Close()
				}
				c, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Error(err)
					return
				}
				c.Close()
			})
			started.Store(p)
			expect(t, bookVia(t, p.URL), p, 1, 1, "booker/1 open", "email send_confirmation: sent with no result retained")
		})
	}
}

// The booking service acts and redirects to a host that is down.
func TestRedirectToADeadHostIsUnresolved(t *testing.T) {
	dead := deadURL(t)
	p := newProviders(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, dead+"/receipt", 307) }, says(200, goodEmail))
	expect(t, bookVia(t, p.URL), p, 1, 0, "booker/1 open", "booking book_seat: sent with no result retained")
}

// Nothing listens, so the request is known not to have been sent.
func TestRefusedConnectionIsKnown(t *testing.T) {
	if status := bookVia(t, deadURL(t)); !strings.Contains(status, "booker/1 failed") || !strings.Contains(status, "book_disposition=connect_failed") {
		t.Fatalf("unexpected status:\n%s", status)
	}
}

func deadURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return "http://" + l.Addr().String()
}
