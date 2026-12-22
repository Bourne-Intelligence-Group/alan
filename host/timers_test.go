package host_test

import (
	"bytes"
	"path/filepath"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/host"
	"github.com/Bourne-Intelligence-Group/alan/internal/storeclock"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
)

func TestDeadlinesAreReported(t *testing.T) {
	a := host.App{Name: "test", Provision: func([]string) (runtime.Provision, error) {
		d, err := author.Compile(author.Definition{
			Ports: map[string]author.Port{"approval": {Peer: "local", Local: true, Obligation: "approval", Receive: job}},
			Steps: []author.Step{
				author.ReceiveWithin("approval", author.For(48*time.Hour), nil, nil, nil),
				author.Sleep(author.For(1500 * time.Millisecond)),
				author.Success(),
			},
		})
		if err != nil {
			return runtime.Provision{}, err
		}
		return author.Application{"agent": {Artifact: d}}.Provision()
	}}
	// status compares with the real time, so one wait is far ahead of it and
	// the other far behind.
	now := time.Date(2126, time.March, 1, 9, 0, 0, 0, time.UTC)
	ctx := storeclock.With(t.Context(), func() int64 { return now.UnixMilli() })
	store := filepath.Join(t.TempDir(), "s.sqlite")
	expect := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if err := a.Execute(ctx, args, &out); err != nil || out.String() != want {
			t.Fatalf("%v: %q %v, want %q", args, out.String(), err, want)
		}
	}
	var out bytes.Buffer
	if err := a.Execute(ctx, []string{"init", store}, &out); err != nil {
		t.Fatal(err)
	}
	expect("run: steps=1 dispatched=0 open=1 next deadline 2126-03-03 09:00 UTC\n", "run", store)
	expect("agent/1 open waiting for input approval until 2126-03-03 09:00 UTC\n", "status", store)
	now = now.Add(48 * time.Hour)
	expect("run: steps=1 dispatched=0 open=1 next deadline 2126-03-03 09:00:02 UTC\n", "run", store)
	expect("agent/1 open waiting until 2126-03-03 09:00:02 UTC\n", "status", store)
	now = now.Add(2 * time.Second)
	expect("run: steps=2 dispatched=0 open=0\n", "run", store)

	now = time.Date(2020, time.March, 1, 9, 0, 0, 0, time.UTC)
	store = filepath.Join(t.TempDir(), "past.sqlite")
	if err := a.Execute(ctx, []string{"init", store}, &out); err != nil {
		t.Fatal(err)
	}
	expect("run: steps=1 dispatched=0 open=1 next deadline 2020-03-03 09:00 UTC\n", "run", store)
	expect("agent/1 open waiting for input approval until 2020-03-03 09:00 UTC (passed; times out at the next run)\n", "status", store)
}
