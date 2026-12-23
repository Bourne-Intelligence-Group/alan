package alantest_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/author"
	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/runtime"
	"github.com/Bourne-Intelligence-Group/alan/schema"
)

type liveAdapter struct {
	mu   sync.Mutex
	sent map[string]int
	at   map[string]time.Time
}

func (a *liveAdapter) Prepare(r effects.Request) (effects.Prepared, error) {
	return effects.Prepared{Request: r, Protocol: "live/v1", MaxResponseBytes: 4096}, nil
}
func (a *liveAdapter) Execute(ctx context.Context, p effects.Prepared) effects.Candidate {
	a.mu.Lock()
	a.sent[p.Request.ID]++
	a.mu.Unlock()
	time.Sleep(time.Duration(rand.Intn(60)) * time.Millisecond) // ignores ctx
	c := effects.Candidate{ID: p.Request.ID, Key: p.Request.Key, Disposition: "received", Payload: map[string]schema.Value{"text": schema.Text("ok")}}
	if rand.Intn(5) == 0 {
		c.Disposition, c.Payload = "unknown", nil
	}
	return c
}

func TestReviewLive(t *testing.T) {
	d := author.Definition{Effects: echoEffect()}
	for i := 0; i < 8; i++ {
		v := fmt.Sprint("c", i)
		d.Steps = append(d.Steps, author.Request(v, "echo", map[string]author.Expr{"text": author.String(fmt.Sprint("hello", i/2))}, nil),
			author.AwaitWithin("echo", v, author.For(time.Duration(5+25*i)*time.Millisecond), nil, nil, nil).Sent("s"+fmt.Sprint(i)),
			author.AwaitWithin("echo", v, author.For(60*time.Millisecond), nil, nil, nil))
	}
	d.Steps = append(d.Steps, author.Success())
	art, err := author.Compile(d)
	if err != nil {
		t.Fatal(err)
	}
	app := author.Application{}
	for i := 0; i < 12; i++ {
		app[fmt.Sprintf("a%02d", i)] = author.Instance{Artifact: art}
	}
	p, err := app.Provision()
	if err != nil {
		t.Fatal(err)
	}
	ctx, path, limits := t.Context(), filepath.Join(t.TempDir(), "live.sqlite"), runtime.DefaultLimits()
	a := &liveAdapter{sent: map[string]int{}}
	s, err := runtime.Create(ctx, path, p, limits)
	if err != nil {
		t.Fatal(err)
	}
	releases, reopen := 0, 0
	end := time.Now().Add(25 * time.Second)
	for time.Now().Before(end) {
		began := time.Now()
		stop := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				case <-time.After(20 * time.Millisecond):
				}
				bs, err := s.UnknownBases(ctx)
				if err != nil {
					continue
				}
				for _, b := range bs {
					if _, err = s.ReleaseUnknown(ctx, b, "x"); err == nil {
						releases++
					} else if !errors.Is(err, runtime.ErrReleaseRefused) && !errors.Is(err, runtime.ErrStale) {
						t.Error(err)
					}
				}
			}
		}()
		r, err := s.Run(ctx, runtime.RunOptions{MaxSteps: 20 + rand.Intn(100), MaxDispatch: 1000, MaxInFlight: 1 + rand.Intn(6), ExternalTimeout: 25 * time.Millisecond, Adapters: map[string]effects.Adapter{"echo": a}})
		close(stop)
		wg.Wait()
		if err != nil && !errors.Is(err, runtime.ErrLimit) && !errors.Is(err, runtime.ErrAdapterAbandoned) {
			t.Fatal(err)
		}
		t.Log("run", r.Steps, r.Dispatches, time.Since(began))
		done := err == nil && len(r.OpenRuns) == 0
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err = runtime.Replay(ctx, path, limits); err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
		if s, err = runtime.Open(ctx, path, limits); err != nil {
			t.Fatal(err)
		}
		reopen++
	}
	snap, err := runtime.InspectExecution(ctx, path, limits)
	if err != nil {
		t.Fatal(err)
	}
	tally := map[string]int{}
	for _, e := range snap.Effects {
		n := a.sent[e.OperationID]
		tally[fmt.Sprint(e.State, " ", e.ResultDisposition, " timedout=", e.TimedOut)]++
		if n > 1 || e.State == runtime.EffectWithdrawn && n != 0 {
			t.Errorf("%s %s sent %d", e.OperationID, e.State, n)
		}
	}
	open := 0
	for _, r := range snap.Runs {
		if r.Projection.Status == "open" {
			open++
		}
	}
	t.Log("reopened", reopen, "releases", releases, "still open", open, tally)
}
