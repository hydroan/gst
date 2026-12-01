// Package inflight holds the limit the server keeps on the requests it answers
// at once: one count, which the HTTP listener and the gRPC server take their
// slots from alike.
//
// A server that takes every request it is sent answers none of them in time
// once more arrive than it works off: they wait on its database connections
// and fill its memory, each for longer than its client waits, and the work
// done for a request whose client gave up is lost. A request that arrives
// while server.max_in_flight_requests are being answered is refused at once
// instead (see TryAcquire), which keeps the ones taken within the time a
// request is given.
//
// The count is the process's, not a listener's: what the limit protects, the
// connection pools and the memory of the process, is shared by the
// listeners, and so are the slots. Each listener says which of its requests
// take one; a stream, open for as long as its client stays, takes none on
// either.
package inflight

import (
	"sync/atomic"

	"github.com/hydroan/gst/config"
)

// The transports a request arrives over, which TryAcquire counts a refusal
// under, the values of the transport label: the HTTP listener and the gRPC
// server.
const (
	TransportHTTP = "http"
	TransportGRPC = "grpc"
)

// held is the number of requests holding a slot.
//
// The slots are a counter of the package's own rather than the semaphore of
// golang.org/x/sync or a buffered channel. Either has its size fixed as it
// is built, which here would take a step of the bootstrap of its own, once
// the configuration is read, and either takes a lock for every request it
// admits. The counter reads the limit as a request arrives, costs a request
// one compare-and-swap to take its slot and one addition to give it back,
// and a request refused writes nothing.
var held atomic.Int64

// TryAcquire takes a slot for a request that arrived over transport and
// reports whether it got one. It reports false, and counts the refusal under
// transport, when the server holds server.max_in_flight_requests slots
// already; a limit of zero or less refuses no request. The caller that got a
// slot calls Release once, when the request is answered.
func TryAcquire(transport string) bool {
	limit := int64(config.App.Server.MaxInFlightRequests)
	for {
		n := held.Load()
		if limit > 0 && n >= limit {
			rejected.WithLabelValues(transport).Inc()
			return false
		}
		if held.CompareAndSwap(n, n+1) {
			return true
		}
	}
}

// Release gives back the slot a call of TryAcquire that reported true took.
func Release() {
	held.Add(-1)
}
