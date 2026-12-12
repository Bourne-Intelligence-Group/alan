package executor

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Bourne-Intelligence-Group/alan/effects"
	"github.com/Bourne-Intelligence-Group/alan/observe"
)

// emit hands e to o. It never affects the runner: a nil observer is a no-op
// and a panic is recovered and dropped. Callers emit only after the decision
// the event describes has committed.
func emit(ctx context.Context, o observe.Observer, e observe.Event) {
	if o == nil {
		return
	}
	defer func() { _ = recover() }()
	e.Time = time.Now()
	o.Observe(ctx, e)
}

// deliveryEvent describes a processed local delivery. The scheduler leaves
// the kind of a message or terminal-outcome delivery empty; the event names it.
func deliveryEvent(d pendingDelivery) observe.Event {
	e := observe.Event{Kind: observe.DeliveryCompleted, Operation: d.intent, Delivery: d.kind}
	switch {
	case d.kind != "":
	case d.intent != "":
		e.Delivery = "message"
	default:
		e.Delivery, e.Subject, e.Generation = "terminal", d.source.Subject, d.source.Generation
	}
	return e
}

// callStarted describes a call admitted to dispatch.
func callStarted(intent Intent, transport string) observe.Event {
	return observe.Event{Kind: observe.CallStarted, Subject: intent.Run.Subject, Generation: intent.Run.Generation, Operation: intent.ID, Transport: transport, Capability: intent.Target}
}

// observeCall reports an accounted call with its retained disposition. It
// only reads; a read failure is reported as the event's Err.
func (s *Store) observeCall(ctx context.Context, o observe.Observer, result externalCompletion, started map[string]time.Time) {
	if o == nil {
		return
	}
	intent, transport := result.work.attempt.Intent, "external"
	if result.adapter != nil {
		intent, transport = result.adapter.attempt.Intent, "adapter"
	}
	e := observe.Event{Kind: observe.CallFinished, Subject: intent.Run.Subject, Generation: intent.Run.Generation, Operation: intent.ID, Transport: transport, Capability: intent.Target, Disposition: "unknown"}
	if t, ok := started[intent.ID]; ok {
		e.Duration = time.Since(t)
		delete(started, intent.ID)
	}
	if transport == "adapter" {
		s.mu.Lock()
		r, err := loadAdapterResult(ctx, s.conn, intent.ID)
		s.mu.Unlock()
		switch {
		case err == nil:
			e.Disposition = r.Disposition
			e.Usage = copyUsage(r.Candidate.Usage)
		case !errors.Is(err, sql.ErrNoRows):
			e.Err = err.Error()
		}
	} else if result.receipt != nil && result.err == nil {
		e.Disposition = "applied"
	}
	emit(ctx, o, e)
}

func copyUsage(u *effects.Usage) *effects.Usage {
	if u == nil {
		return nil
	}
	c := *u
	c.Details = append([]byte(nil), u.Details...)
	for _, p := range []**int64{&c.InputTokens, &c.OutputTokens, &c.TotalTokens} {
		if *p != nil {
			v := **p
			*p = &v
		}
	}
	return &c
}
