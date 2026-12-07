// Package externalwire defines the request and receipt exchanged by the
// built-in loopback external profile. The executor sends and retains these
// values, and runtime re-exports them as ExternalRequest and ExternalReceipt,
// so a field change here is a change to the public inspection surface and to
// retained store contents. The test resource in internal/fixture speaks this
// contract; it does not own it.
package externalwire

// Request is the JSON body the executor posts for one external operation.
type Request struct {
	Key, Profile                string
	Subject, Authorization      string
	Generation, Epoch, Sequence int64
	Delta                       int64
}

// Receipt is the endpoint's JSON reply. Process and PID identify the endpoint
// process that applied the request.
type Receipt struct {
	Key, Profile           string
	Delta, Mutation, Total int64
	Process                string
	PID                    int
}
