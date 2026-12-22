// Package storeclock is where a store reads the time for its deadlines.
//
// A reading is the wall clock in milliseconds since the Unix epoch. Nothing
// adjusts it: a clock that was set back is read as it stands. Only this
// module's own test support (package alantest and its tests) replaces the
// clock, through the context it passes to the store. Applications cannot.
package storeclock

import (
	"context"
	"time"
)

type key struct{}

// With returns a context under which a store reads now instead of the clock.
func With(ctx context.Context, now func() int64) context.Context {
	return context.WithValue(ctx, key{}, now)
}

// Read returns the current reading.
func Read(ctx context.Context) int64 {
	if now, ok := ctx.Value(key{}).(func() int64); ok {
		return now()
	}
	return time.Now().UnixMilli()
}
