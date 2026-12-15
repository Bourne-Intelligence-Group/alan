package conformance

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Live runs the required cases against a real server. It is opt-in: it skips
// unless ALAN_CONFORMANCE_PROTOCOL names this adapter (openai or anthropic)
// and ALAN_CONFORMANCE_ENDPOINT and ALAN_CONFORMANCE_MODEL are set.
//
//	ALAN_CONFORMANCE_PROTOCOL   openai | anthropic
//	ALAN_CONFORMANCE_ENDPOINT   full URL, e.g. http://localhost:11434/v1/responses
//	ALAN_CONFORMANCE_MODEL      model identifier to request
//	ALAN_CONFORMANCE_KEY_ENV    name of the environment variable holding the key
//	                            (the key itself is never passed on a command line);
//	                            empty for a keyless loopback server
//	ALAN_CONFORMANCE_KEY_HEADER optional credential header (openai only)
//	ALAN_CONFORMANCE_SERVER     free text recorded as the server and version,
//	                            e.g. "ollama 0.15.2"; the harness cannot learn it
//	ALAN_CONFORMANCE_MAX_TOKENS max output tokens (default 1024)
//	ALAN_CONFORMANCE_REPORT     file to append one JSON line per case to
//
// Every case makes one paid or local inference call. Nothing is retried. The
// report holds dispositions, identifiers and the scheme and host of the
// endpoint, never the key or the response body.
func Live(t *testing.T, tg Target, name string) {
	if os.Getenv("ALAN_CONFORMANCE_PROTOCOL") != name {
		t.Skip("live conformance is opt-in: set ALAN_CONFORMANCE_PROTOCOL=" + name)
	}
	endpoint, model := os.Getenv("ALAN_CONFORMANCE_ENDPOINT"), os.Getenv("ALAN_CONFORMANCE_MODEL")
	if endpoint == "" || model == "" {
		t.Fatal("ALAN_CONFORMANCE_ENDPOINT and ALAN_CONFORMANCE_MODEL are required")
	}
	key := ""
	if env := os.Getenv("ALAN_CONFORMANCE_KEY_ENV"); env != "" {
		if key = os.Getenv(env); key == "" {
			t.Fatalf("%s is empty", env)
		}
	}
	maxTokens := 1024
	if s := os.Getenv("ALAN_CONFORMANCE_MAX_TOKENS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		maxTokens = n
	}
	a, err := tg.New(Config{Endpoint: endpoint, Key: key, KeyHeader: os.Getenv("ALAN_CONFORMANCE_KEY_HEADER"), Model: model, AllowCustomEndpoint: true, MaxOutputTokens: maxTokens, MaxResponseBytes: 1 << 20})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	origin := ""
	if u, err := url.Parse(endpoint); err == nil {
		origin = u.Scheme + "://" + u.Host + u.Path
	}
	alan := "unknown"
	if info, ok := debug.ReadBuildInfo(); ok {
		alan = info.Main.Version
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				alan = s.Value
			}
		}
	}
	var report *os.File
	if path := os.Getenv("ALAN_CONFORMANCE_REPORT"); path != "" {
		if report, err = os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err != nil {
			t.Fatal(err)
		}
		defer report.Close()
	}
	for _, cs := range Cases() {
		t.Run(cs.Name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			p, err := a.Prepare(cs.Request)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			c := a.Execute(ctx, p)
			if key != "" && strings.Contains(evidenceJSON(c), key) {
				t.Fatal("credential in evidence")
			}
			verdict := "pass"
			reason := ""
			if c.Disposition != "validated" {
				verdict, reason = "fail", "disposition "+c.Disposition
			} else if err := cs.Check(c.Payload); err != nil {
				verdict, reason = "fail", err.Error()
			}
			line := map[string]any{
				"date": time.Now().UTC().Format(time.RFC3339), "alan": alan, "protocol": p.Protocol, "endpoint": origin,
				"server": os.Getenv("ALAN_CONFORMANCE_SERVER"), "requested_model": p.Model, "returned_model": c.ReturnedModel,
				"case": cs.Name, "verdict": verdict, "reason": reason, "disposition": c.Disposition, "http_status": c.HTTPStatus,
				"response_id_present": c.ResponseID != "", "request_id_present": c.RequestID != "", "usage_present": c.Usage != nil,
				"elapsed_ms": time.Since(start).Milliseconds(),
			}
			if report != nil {
				b, _ := json.Marshal(line)
				_, _ = report.Write(append(b, '\n'))
			}
			t.Logf("%s: %s %s (model %q, status %d)", cs.Name, verdict, reason, c.ReturnedModel, c.HTTPStatus)
			if verdict != "pass" {
				// Keep a bounded, already scrubbed excerpt for diagnosis.
				excerpt := tg.Dialect.Answer(c.Response)
				if len(excerpt) > 1500 {
					excerpt = excerpt[:1500]
				}
				t.Errorf("%s: %s; response excerpt: %s", cs.Name, reason, excerpt)
			}
		})
	}
}
