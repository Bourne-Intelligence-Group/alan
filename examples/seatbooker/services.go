package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Bourne-Intelligence-Group/alan/adapters/httpcall"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

// ErrSoldOut indicates the event has no remaining seat capacity.
var ErrSoldOut = errors.New("event sold out")

// The statuses with which the services affirm that they did what was asked.
const (
	bookingConfirmed = "confirmed"
	emailSent        = "sent"
)

// BookRequest is sent to the fake booking service.
type BookRequest struct {
	Event      string `json:"event"`
	Person     string `json:"person"`
	Email      string `json:"email"`
	RequestKey string `json:"request_key,omitempty"`
}

// BookResponse is returned by the fake booking service on success.
type BookResponse struct {
	Status    string `json:"status"`
	BookingID string `json:"booking_id"`
	Seat      string `json:"seat"`
}

// BookingRecord persists one confirmed seat booking.
type BookingRecord struct {
	BookingID  string `json:"booking_id"`
	Event      string `json:"event"`
	Person     string `json:"person"`
	Email      string `json:"email"`
	Seat       string `json:"seat"`
	RequestKey string `json:"request_key,omitempty"`
}

// BookingState is the on-disk state of BookingService.
type BookingState struct {
	Capacity   int             `json:"capacity"`
	TotalCalls int             `json:"total_calls"`
	Bookings   []BookingRecord `json:"bookings"`
}

// BookingService is a local JSON-file-backed fake seat-booking service.
type BookingService struct {
	mu       sync.Mutex
	path     string
	capacity int
}

// NewBookingService returns a BookingService backed by path.
func NewBookingService(path string, capacity int) *BookingService {
	return &BookingService{path: path, capacity: capacity}
}

// State loads and returns a snapshot of the booking service state.
func (s *BookingService) State() (BookingState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *BookingService) loadLocked() (BookingState, error) {
	var st BookingState
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		capVal := s.capacity
		if capVal == 0 {
			capVal = 10
		}
		return BookingState{Capacity: capVal}, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	if s.capacity > 0 && st.Capacity == 0 {
		st.Capacity = s.capacity
	}
	if st.Capacity == 0 {
		st.Capacity = 10
	}
	return st, nil
}

// Book attempts to allocate a seat for req. It intentionally does NOT
// deduplicate silently so tests can observe whether a duplicate call occurred.
func (s *BookingService) Book(req BookRequest) (BookResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.loadLocked()
	if err != nil {
		return BookResponse{}, err
	}
	if s.capacity < 0 {
		st.Capacity = 0
	}
	st.TotalCalls++

	eventCount := 0
	for _, b := range st.Bookings {
		if b.Event == req.Event {
			eventCount++
		}
	}
	if eventCount >= st.Capacity {
		if err := writeJSONAtomic(s.path, st); err != nil {
			return BookResponse{}, err
		}
		return BookResponse{}, ErrSoldOut
	}

	seat := fmt.Sprintf("A%d", eventCount+1)
	bookingID := fmt.Sprintf("bk-%s-%d", sanitizeID(req.Event), len(st.Bookings)+1)
	st.Bookings = append(st.Bookings, BookingRecord{
		BookingID:  bookingID,
		Event:      req.Event,
		Person:     req.Person,
		Email:      req.Email,
		Seat:       seat,
		RequestKey: req.RequestKey,
	})
	if err := writeJSONAtomic(s.path, st); err != nil {
		return BookResponse{}, err
	}
	return BookResponse{Status: bookingConfirmed, BookingID: bookingID, Seat: seat}, nil
}

// Handler serves POST /book over HTTP.
func (s *BookingService) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /book", func(w http.ResponseWriter, r *http.Request) {
		var req BookRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		if req.RequestKey == "" {
			req.RequestKey = r.Header.Get("Idempotency-Key")
		}
		resp, err := s.Book(req)
		if errors.Is(err, ErrSoldOut) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "sold_out"})
			return
		}
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})
	return mux
}

// EmailRequest is sent to the fake email service.
type EmailRequest struct {
	Event      string `json:"event"`
	Person     string `json:"person"`
	Email      string `json:"email"`
	BookingID  string `json:"booking_id"`
	Seat       string `json:"seat"`
	RequestKey string `json:"request_key,omitempty"`
}

// EmailResponse is returned by the fake email service on success.
type EmailResponse struct {
	Status    string `json:"status"`
	MessageID string `json:"message_id"`
}

// EmailRecord persists one sent confirmation email.
type EmailRecord struct {
	MessageID  string `json:"message_id"`
	Event      string `json:"event"`
	Person     string `json:"person"`
	Email      string `json:"email"`
	BookingID  string `json:"booking_id"`
	Seat       string `json:"seat"`
	RequestKey string `json:"request_key,omitempty"`
	Body       string `json:"body"`
}

// EmailState is the on-disk state of EmailService.
type EmailState struct {
	TotalCalls int           `json:"total_calls"`
	Emails     []EmailRecord `json:"emails"`
}

// EmailService is a local JSON-file-backed fake confirmation email service.
type EmailService struct {
	mu   sync.Mutex
	path string
}

// NewEmailService returns an EmailService backed by path.
func NewEmailService(path string) *EmailService {
	return &EmailService{path: path}
}

// State loads and returns a snapshot of the email service state.
func (s *EmailService) State() (EmailState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loadLocked()
}

func (s *EmailService) loadLocked() (EmailState, error) {
	var st EmailState
	raw, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return EmailState{}, nil
	}
	if err != nil {
		return st, err
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		return st, err
	}
	return st, nil
}

// Send appends a confirmation email to the JSON store and returns its ID.
func (s *EmailService) Send(req EmailRequest) (EmailResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.loadLocked()
	if err != nil {
		return EmailResponse{}, err
	}
	st.TotalCalls++

	messageID := fmt.Sprintf("msg-%d", len(st.Emails)+1)
	body := fmt.Sprintf("Hi %s, your seat %s for %s is confirmed (booking %s).", req.Person, req.Seat, req.Event, req.BookingID)
	st.Emails = append(st.Emails, EmailRecord{
		MessageID:  messageID,
		Event:      req.Event,
		Person:     req.Person,
		Email:      req.Email,
		BookingID:  req.BookingID,
		Seat:       req.Seat,
		RequestKey: req.RequestKey,
		Body:       body,
	})
	if err := writeJSONAtomic(s.path, st); err != nil {
		return EmailResponse{}, err
	}
	return EmailResponse{Status: emailSent, MessageID: messageID}, nil
}

// Handler serves POST /send over HTTP.
func (s *EmailService) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /send", func(w http.ResponseWriter, r *http.Request) {
		var req EmailRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
			return
		}
		if req.RequestKey == "" {
			req.RequestKey = r.Header.Get("Idempotency-Key")
		}
		resp, err := s.Send(req)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, resp)
	})
	return mux
}

func bookingAdapter(url, file string, capacity int) effects.Adapter {
	return effects.Func("seat-booking/booking/v2", map[string]effects.ToolFunc{
		"book_seat": func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
			req := BookRequest{
				Event:      r.Payload["event"].Text,
				Person:     r.Payload["person"].Text,
				Email:      r.Payload["email"].Text,
				RequestKey: r.Key,
			}
			var resp BookResponse
			var err error
			if url != "" {
				resp, err = bookOverHTTP(ctx, url, req)
			} else {
				resp, err = NewBookingService(file, capacity).Book(req)
			}
			if errors.Is(err, ErrSoldOut) {
				return nil, effects.Known("sold_out")
			}
			if err != nil {
				return nil, err
			}
			if err := resp.check(); err != nil {
				return nil, err // the seat may be taken, so the outcome is unknown
			}
			return map[string]schema.Value{
				"booking_id": schema.Text(resp.BookingID),
				"seat":       schema.Text(resp.Seat),
			}, nil
		},
	})
}

func bookOverHTTP(ctx context.Context, url string, req BookRequest) (resp BookResponse, err error) {
	status, raw, err := postJSON(ctx, strings.TrimRight(url, "/")+"/book", req.RequestKey, req)
	if err != nil {
		return resp, err
	}
	if status == http.StatusConflict {
		// Only the service's own refusal says that no seat was taken. A bare
		// 409 could come from anything on the way.
		var refusal struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &refusal) == nil && refusal.Error == "sold_out" {
			return resp, ErrSoldOut
		}
	}
	return resp, decodeOK("booking", status, raw, &resp)
}

// check reports whether the response affirms a booking the program can use.
func (r BookResponse) check() error {
	if r.Status != bookingConfirmed || !usable(r.BookingID, maxID) || !usable(r.Seat, maxSeat) {
		return errors.New("booking response does not confirm a booking")
	}
	return nil
}

func emailAdapter(url, file string) effects.Adapter {
	return effects.Func("seat-booking/email/v2", map[string]effects.ToolFunc{
		"send_confirmation": func(ctx context.Context, r effects.Request) (map[string]schema.Value, error) {
			req := EmailRequest{
				Event:      r.Payload["event"].Text,
				Person:     r.Payload["person"].Text,
				Email:      r.Payload["email"].Text,
				BookingID:  r.Payload["booking_id"].Text,
				Seat:       r.Payload["seat"].Text,
				RequestKey: r.Key,
			}
			var resp EmailResponse
			var err error
			if url != "" {
				resp, err = sendOverHTTP(ctx, url, req)
			} else {
				resp, err = NewEmailService(file).Send(req)
			}
			if err != nil {
				return nil, err
			}
			if err := resp.check(); err != nil {
				return nil, err // the email may have gone out
			}
			return map[string]schema.Value{
				"message_id": schema.Text(resp.MessageID),
			}, nil
		},
	})
}

func sendOverHTTP(ctx context.Context, url string, req EmailRequest) (resp EmailResponse, err error) {
	status, raw, err := postJSON(ctx, strings.TrimRight(url, "/")+"/send", req.RequestKey, req)
	if err != nil {
		return resp, err
	}
	return resp, decodeOK("email", status, raw, &resp)
}

// check reports whether the response affirms that the email was sent.
func (r EmailResponse) check() error {
	if r.Status != emailSent || !usable(r.MessageID, maxID) {
		return errors.New("email response does not confirm a sent email")
	}
	return nil
}

// usable reports whether a required response field has content and fits the
// program's declared bound.
func usable(s string, max int) bool { return strings.TrimSpace(s) != "" && len(s) <= max }

// decodeOK decodes the body of a 200 response. Any other status leaves the
// outcome unknown: a 5xx, for example, can follow a completed booking.
func decodeOK(service string, status int, raw []byte, out any) error {
	if status != http.StatusOK {
		return fmt.Errorf("%s service returned HTTP %d", service, status)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decode %s response: %w", service, err)
	}
	return nil
}

// postJSON sends one request. httpcall never repeats it and follows no
// redirect, so "connect_failed" is reported only when nothing was sent.
func postJSON(ctx context.Context, endpoint, idempotencyKey string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", idempotencyKey)
	resp, err := httpcall.Do(req, httpcall.Options{MaxResponseBytes: 1 << 16})
	if httpcall.NotSent(err) {
		return 0, nil, effects.Known("connect_failed")
	}
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, resp.Body, nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONAtomic(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sanitizeID(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case r == '-', r == '_', r == ' ':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "event"
	}
	if len(out) > 32 {
		out = out[:32]
	}
	return out
}
