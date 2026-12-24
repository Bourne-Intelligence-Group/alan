package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/alantest"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/observe"
)

var (
	testBinDir string
	testBin    = sync.OnceValues(func() (string, error) {
		dir, err := os.MkdirTemp("", "seatbooker-bin-")
		if err != nil {
			return "", err
		}
		testBinDir = dir
		path := filepath.Join(dir, "seatbooker")
		args := []string{"build", "-buildvcs=false", "-o", path}
		if info, ok := debug.ReadBuildInfo(); ok {
			for _, s := range info.Settings {
				if s.Key == "-race" && s.Value == "true" {
					args = append(args, "-race")
				}
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "go", append(args, ".")...).CombinedOutput(); err != nil {
			return "", fmt.Errorf("build seatbooker: %w: %s", err, out)
		}
		return path, nil
	})
)

func TestMain(m *testing.M) {
	code := m.Run()
	if testBinDir != "" {
		_ = os.RemoveAll(testBinDir)
	}
	os.Exit(code)
}

func cliCmd(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	bin, err := testBin()
	if err != nil {
		t.Fatal(err)
	}
	return exec.Command(bin, args...)
}

func runCLI(t *testing.T, args ...string) string {
	t.Helper()
	out, err := cliCmd(t, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return string(out)
}

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return -int(ws.Signal())
		}
		return exit.ExitCode()
	}
	return -1000
}

func waitForFile(t *testing.T, path string, timeout time.Duration, onTimeout func()) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			if onTimeout != nil {
				onTimeout()
			}
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestHelperKillAfterBooking(t *testing.T) {
	if os.Getenv("TEST_HELPER_KILL_AFTER_BOOKING") != "1" {
		return
	}
	store := os.Getenv("STORE")
	readyFile := os.Getenv("READY_FILE")
	bookingURL := os.Getenv("BOOKING_URL")
	emailURL := os.Getenv("EMAIL_URL")

	appCopy := app
	appCopy.Options.Observer = observe.Func(func(_ context.Context, e observe.Event) {
		if e.Kind == observe.CallFinished && e.Capability == "booking" {
			_ = os.WriteFile(readyFile, []byte("booked\n"), 0o600)
			select {}
		}
	})
	if err := appCopy.Execute(context.Background(), []string{
		"run", store,
		"--booking-url", bookingURL,
		"--email-url", emailURL,
	}, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "helper error: %v\n", err)
		os.Exit(1)
	}
}

func TestEndToEndCLI(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "book.sqlite")

	runCLI(t, "init", store, "GoConf-2026", "Ada Lovelace", "ada@example.com")
	runOut := runCLI(t, "run", store)
	if !strings.Contains(runOut, "open=0") {
		t.Fatalf("expected open=0, got:\n%s", runOut)
	}

	status := runCLI(t, "status", store)
	for _, want := range []string{"booker/1 succeeded", "seat=A1", "booking_id=", "message_id="} {
		if !strings.Contains(status, want) {
			t.Fatalf("status missing %q:\n%s", want, status)
		}
	}

	bookings, err := NewBookingService(store+".bookings.json", 10).State()
	if err != nil {
		t.Fatal(err)
	}
	if bookings.TotalCalls != 1 || len(bookings.Bookings) != 1 || bookings.Bookings[0].Seat != "A1" {
		t.Fatalf("unexpected bookings state: %+v", bookings)
	}

	emails, err := NewEmailService(store + ".emails.json").State()
	if err != nil {
		t.Fatal(err)
	}
	if emails.TotalCalls != 1 || len(emails.Emails) != 1 || emails.Emails[0].BookingID != bookings.Bookings[0].BookingID {
		t.Fatalf("unexpected emails state: %+v", emails)
	}

	replay := runCLI(t, "replay", store)
	if !strings.Contains(replay, "no calls made") {
		t.Fatalf("unexpected replay output:\n%s", replay)
	}
}

func TestStepByStepRestarts(t *testing.T) {
	p, err := provision([]string{"GoConf-2026", "Ada Lovelace", "ada@example.com"})
	if err != nil {
		t.Fatal(err)
	}

	type storeFiles struct {
		bookings string
		emails   string
	}
	var stores []storeFiles

	snap := alantest.CheckRestarts(t, alantest.Agent{
		Provision: p,
		Adapters: func() map[string]effects.Adapter {
			dir := t.TempDir()
			sf := storeFiles{
				bookings: filepath.Join(dir, "bookings.json"),
				emails:   filepath.Join(dir, "emails.json"),
			}
			stores = append(stores, sf)
			return map[string]effects.Adapter{
				"booking": bookingAdapter("", sf.bookings, 10),
				"email":   emailAdapter("", sf.emails),
			}
		},
	})

	r, ok := snap.Run(bookerRun)
	if !ok || r.Projection.Status != "succeeded" {
		t.Fatalf("unexpected run state: ok=%v run=%+v", ok, r)
	}
	if r.Projection.Data["seat"].Text != "A1" || r.Projection.Data["message_id"].Text == "" {
		t.Fatalf("unexpected projection data: %+v", r.Projection.Data)
	}
	if len(stores) != 2 {
		t.Fatalf("expected 2 stores from CheckRestarts, got %d", len(stores))
	}
	for i, sf := range stores {
		bs, err := NewBookingService(sf.bookings, 10).State()
		if err != nil {
			t.Fatalf("store %d bookings: %v", i, err)
		}
		if bs.TotalCalls != 1 || len(bs.Bookings) != 1 {
			t.Fatalf("store %d unexpected bookings: %+v", i, bs)
		}
		es, err := NewEmailService(sf.emails).State()
		if err != nil {
			t.Fatalf("store %d emails: %v", i, err)
		}
		if es.TotalCalls != 1 || len(es.Emails) != 1 {
			t.Fatalf("store %d unexpected emails: %+v", i, es)
		}
	}
}

func TestSIGKILLAfterBookingBeforeEmailCarriesOn(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "book.sqlite")
	readyFile := filepath.Join(dir, "booked.ready")

	bookingsSvc := NewBookingService(filepath.Join(dir, "bookings.json"), 10)
	emailsSvc := NewEmailService(filepath.Join(dir, "emails.json"))

	bookingSrv := httptest.NewServer(bookingsSvc.Handler())
	defer bookingSrv.Close()
	emailSrv := httptest.NewServer(emailsSvc.Handler())
	defer emailSrv.Close()

	runCLI(t, "init", store, "GoConf-2026", "Ada Lovelace", "ada@example.com")

	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperKillAfterBooking$")
	cmd.Env = append(os.Environ(),
		"TEST_HELPER_KILL_AFTER_BOOKING=1",
		"STORE="+store,
		"READY_FILE="+readyFile,
		"BOOKING_URL="+bookingSrv.URL,
		"EMAIL_URL="+emailSrv.URL,
	)
	out := new(strings.Builder)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	waitForFile(t, readyFile, 30*time.Second, func() {
		_ = cmd.Process.Kill()
		t.Logf("helper output:\n%s", out)
	})

	bsMid, err := bookingsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	esMid, err := emailsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	if bsMid.TotalCalls != 1 || len(bsMid.Bookings) != 1 || esMid.TotalCalls != 0 {
		_ = cmd.Process.Kill()
		t.Fatalf("unexpected mid-crash state: bookings=%+v emails=%+v", bsMid, esMid)
	}

	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(cmd.Wait()); code != -int(syscall.SIGKILL) {
		t.Fatalf("expected SIGKILL exit, got %d\n%s", code, out)
	}

	runOut := runCLI(t, "run", store, "--booking-url", bookingSrv.URL, "--email-url", emailSrv.URL)
	if !strings.Contains(runOut, "open=0") {
		t.Fatalf("restart run did not finish:\n%s", runOut)
	}

	bsEnd, err := bookingsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	esEnd, err := emailsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	if bsEnd.TotalCalls != 1 || len(bsEnd.Bookings) != 1 {
		t.Fatalf("booking ran more than once: %+v", bsEnd)
	}
	if esEnd.TotalCalls != 1 || len(esEnd.Emails) != 1 {
		t.Fatalf("unexpected email state after restart: %+v", esEnd)
	}
	if esEnd.Emails[0].BookingID != bsEnd.Bookings[0].BookingID || esEnd.Emails[0].Seat != "A1" {
		t.Fatalf("email does not match booking: email=%+v booking=%+v", esEnd.Emails[0], bsEnd.Bookings[0])
	}

	status := runCLI(t, "status", store)
	for _, want := range []string{"booker/1 succeeded", "seat=A1", "message_id="} {
		if !strings.Contains(status, want) {
			t.Fatalf("status missing %q:\n%s", want, status)
		}
	}

	replay := runCLI(t, "replay", store)
	if !strings.Contains(replay, "no calls made") {
		t.Fatalf("unexpected replay:\n%s", replay)
	}
	bsReplay, _ := bookingsSvc.State()
	esReplay, _ := emailsSvc.State()
	if bsReplay.TotalCalls != 1 || esReplay.TotalCalls != 1 {
		t.Fatalf("replay triggered calls: bookings=%d emails=%d", bsReplay.TotalCalls, esReplay.TotalCalls)
	}
}

func TestSIGKILLMidBookingNeverBooksTwice(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "book.sqlite")

	bookingsSvc := NewBookingService(filepath.Join(dir, "bookings.json"), 10)
	emailsSvc := NewEmailService(filepath.Join(dir, "emails.json"))

	bookedAndHeld := make(chan struct{}, 1)
	release := make(chan struct{})
	innerBooking := bookingsSvc.Handler()
	holdingBooking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		innerBooking.ServeHTTP(rec, r)
		select {
		case bookedAndHeld <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})

	bookingSrv := httptest.NewServer(holdingBooking)
	defer bookingSrv.Close()
	emailSrv := httptest.NewServer(emailsSvc.Handler())
	defer emailSrv.Close()

	runCLI(t, "init", store, "GoConf-2026", "Ada Lovelace", "ada@example.com")

	cmd := cliCmd(t, "run", store, "--booking-url", bookingSrv.URL, "--email-url", emailSrv.URL)
	out := new(strings.Builder)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-bookedAndHeld:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("booking never reached server:\n%s", out)
	}

	if err := cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(cmd.Wait()); code != -int(syscall.SIGKILL) {
		t.Fatalf("expected SIGKILL, got %d\n%s", code, out)
	}
	close(release)

	runOut := runCLI(t, "run", store, "--booking-url", bookingSrv.URL, "--email-url", emailSrv.URL)
	if !strings.Contains(runOut, "dispatched=0 open=1 unresolved=1") {
		t.Fatalf("expected unresolved call on restart, got:\n%s", runOut)
	}

	bs, err := bookingsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	es, err := emailsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	if bs.TotalCalls != 1 || len(bs.Bookings) != 1 {
		t.Fatalf("booking must not run twice: %+v", bs)
	}
	if es.TotalCalls != 0 || len(es.Emails) != 0 {
		t.Fatalf("email must not be sent for unresolved booking: %+v", es)
	}

	status := runCLI(t, "status", store)
	if !strings.Contains(status, "booker/1 open") || !strings.Contains(status, "booking book_seat: sent with no result retained") {
		t.Fatalf("unexpected status:\n%s", status)
	}

	replay := runCLI(t, "replay", store)
	if !strings.Contains(replay, "no calls made") {
		t.Fatalf("unexpected replay:\n%s", replay)
	}
}

func TestSIGTERMMidBookingLeavesItUnresolvedAndNeverBooksTwice(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "book.sqlite")

	bookingsSvc := NewBookingService(filepath.Join(dir, "bookings.json"), 10)
	emailsSvc := NewEmailService(filepath.Join(dir, "emails.json"))

	bookedAndHeld := make(chan struct{}, 1)
	release := make(chan struct{})
	innerBooking := bookingsSvc.Handler()
	holdingBooking := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		innerBooking.ServeHTTP(rec, r)
		select {
		case bookedAndHeld <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		for k, vs := range rec.Header() {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(rec.Body.Bytes())
	})

	bookingSrv := httptest.NewServer(holdingBooking)
	defer bookingSrv.Close()
	emailSrv := httptest.NewServer(emailsSvc.Handler())
	defer emailSrv.Close()

	runCLI(t, "init", store, "GoConf-2026", "Ada Lovelace", "ada@example.com")

	cmd := cliCmd(t, "run", store, "--booking-url", bookingSrv.URL, "--email-url", emailSrv.URL)
	out := new(strings.Builder)
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-bookedAndHeld:
	case <-time.After(30 * time.Second):
		close(release)
		_ = cmd.Process.Kill()
		t.Fatalf("booking never reached server:\n%s", out)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		close(release)
		t.Fatal(err)
	}
	code := exitCode(cmd.Wait())
	close(release)
	if code != 130 || !strings.Contains(out.String(), "interrupted; retained state is intact, run again to continue") {
		t.Fatalf("expected exit 130 and interrupt message, got %d:\n%s", code, out)
	}

	runOut := runCLI(t, "run", store, "--booking-url", bookingSrv.URL, "--email-url", emailSrv.URL)
	if !strings.Contains(runOut, "dispatched=0 open=1 unresolved=1") {
		t.Fatalf("expected unresolved call on restart, got:\n%s", runOut)
	}

	bs, err := bookingsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	es, err := emailsSvc.State()
	if err != nil {
		t.Fatal(err)
	}
	if bs.TotalCalls != 1 || len(bs.Bookings) != 1 {
		t.Fatalf("booking must not run twice: %+v", bs)
	}
	if es.TotalCalls != 0 || len(es.Emails) != 0 {
		t.Fatalf("email must not be sent for unresolved booking: %+v", es)
	}

	status := runCLI(t, "status", store)
	if !strings.Contains(status, "booker/1 open") || !strings.Contains(status, "booking book_seat: sent with no result retained") {
		t.Fatalf("unexpected status:\n%s", status)
	}

	replay := runCLI(t, "replay", store)
	if !strings.Contains(replay, "no calls made") {
		t.Fatalf("unexpected replay:\n%s", replay)
	}
}

func TestSoldOutKnownFailure(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "book.sqlite")

	runCLI(t, "init", store, "GoConf-2026", "Ada Lovelace", "ada@example.com")
	runOut := runCLI(t, "run", store, "--capacity", "-1")
	if !strings.Contains(runOut, "open=0") {
		t.Fatalf("unexpected run output:\n%s", runOut)
	}

	status := runCLI(t, "status", store)
	if !strings.Contains(status, "booker/1 failed") || !strings.Contains(status, "book_disposition=sold_out") {
		t.Fatalf("unexpected status:\n%s", status)
	}

	es, err := NewEmailService(store + ".emails.json").State()
	if err != nil {
		t.Fatal(err)
	}
	if es.TotalCalls != 0 || len(es.Emails) != 0 {
		t.Fatalf("expected no email on sold out: %+v", es)
	}

	replay := runCLI(t, "replay", store)
	if !strings.Contains(replay, "no calls made") {
		t.Fatalf("unexpected replay:\n%s", replay)
	}
}
