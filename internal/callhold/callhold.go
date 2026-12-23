// Package callhold lets this module's own test support (package alantest) keep
// a store from sending calls, as if the process were not running when they
// could have been sent. Applications cannot use it.
package callhold

import "context"

type key struct{}

// With returns a context under which a store sends no call to a capability
// that held reports.
func With(ctx context.Context, held func(capability string) bool) context.Context {
	return context.WithValue(ctx, key{}, held)
}

// From returns the function given to With, or nil.
func From(ctx context.Context) func(capability string) bool {
	held, _ := ctx.Value(key{}).(func(string) bool)
	return held
}
