// Package sendscope remembers, for one dispatch attempt of an effect, whether
// any request may have left the host. effects.WithAttempt puts a new Scope on
// the context of each Execute call and adapters/httpcall records into it, so
// evidence about a later call cannot hide an earlier one.
package sendscope

import (
	"context"
	"sync"
)

// Scope is the send history of one attempt. Its zero value is ready to use.
type Scope struct {
	mu      sync.Mutex
	running int
	sent    bool
}

// Begin records that a call is about to run. Each Begin needs one End.
func (s *Scope) Begin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running++
}

// End records that a call finished, and whether it is proved unsent.
func (s *Scope) End(notSent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.running--
	s.sent = s.sent || !notSent
}

// NothingSent reports whether no call is running and every finished call is
// proved unsent.
func (s *Scope) NothingSent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running == 0 && !s.sent
}

type key struct{}

// With returns a context that carries a new, empty Scope.
func With(ctx context.Context) context.Context { return context.WithValue(ctx, key{}, new(Scope)) }

// From returns the Scope of ctx, or nil when it has none.
func From(ctx context.Context) *Scope {
	s, _ := ctx.Value(key{}).(*Scope)
	return s
}
