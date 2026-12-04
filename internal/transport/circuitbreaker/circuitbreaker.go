// Package circuitbreaker is the circuit breaker the framework's two clients
// put in front of the calls they send, the HTTP client of package httpclient
// and the gRPC client of internal/grpcclient: the client-side throttling of
// the Google SRE book ("Handling Overload"), the window of counts it decides
// by, and the count of the calls it dropped.
//
// A call is dropped, before it is sent, with the probability
//
//	max(0, (requests − K·accepts) / (requests + 1))
//
// over the last ten seconds, where requests are the calls the client meant to
// send, the dropped ones included, and accepts those its server accepted.
// While K times the accepts reach the requests, nothing is dropped; as the
// server fails more, more is, sparing a server that is down or overloaded the
// load and the caller the wait. The calls still let through tell the client
// when the server is back, and the drops fall away as the failures age out of
// the window.
//
// What a call that ended counts as is each client's own to say — an answer
// of 500 or more, a status saying the server failed — and so is which of its
// calls go through the breaker; the package holds the arithmetic, one
// implementation for both.
//
// go-zero and kratos keep the same arithmetic in packages of their own,
// inside modules that bring far more than it; it takes a few lines, so the
// framework keeps its own.
package circuitbreaker

import (
	"math/rand/v2"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
)

// The parameters of the breaker, those of the breaker go-zero puts in front
// of the services its clients call: a window of ten seconds counted in forty
// buckets, so that the counts age out a quarter of a second at a time; the
// multiplier K, the weight of an accepted call, which drops calls once more
// than one in three fails; and the fewest requests of the window a drop is
// decided from.
const (
	window      = 10 * time.Second
	bucketCount = 40
	multiplier  = 1.5
	minRequests = 5
)

// bucketSpan is the stretch of time one bucket of the window counts.
const bucketSpan = window / bucketCount

// ErrOpen is what Allow answers for a call the breaker drops, which is then
// not sent; httpclient.ErrCircuitBreakerOpen and grpc.ErrCircuitBreakerOpen
// forward it, so errors.Is finds the one value in the error of a dropped call
// whichever client dropped it.
var ErrOpen = errors.New("circuit breaker is open")

// clock is the clock the windows of the breakers are kept by, and draw the
// draw a drop is decided by; Stub replaces both.
var (
	clock = time.Now
	draw  = rand.Float64
)

// Breaker is the breaker of the calls a client sends to one server. A nil
// Breaker, that of a client built without one, lets every call through and
// counts none.
type Breaker struct {
	// dropped is the series of rejected the calls it drops are counted in.
	dropped prometheus.Counter

	mu      sync.Mutex
	buckets [bucketCount]bucket
}

// bucket holds the counts of one stretch of the window, the one numbered
// slot in units of bucketSpan.
type bucket struct {
	slot     int64
	requests int64
	accepts  int64
}

// New returns the breaker of the calls a client of transport, http or grpc,
// sends to the server at serverAddress and serverPort, which the calls it
// drops are counted by.
func New(transport, serverAddress, serverPort string) *Breaker {
	return &Breaker{dropped: rejected.WithLabelValues(transport, serverAddress, serverPort)}
}

// Allow reports whether the call about to be sent may go: nil when it may,
// ErrOpen when the breaker drops it. A call it drops counts as one the server
// did not accept, so the drops go on while the failures do; a call it lets
// go is counted by MarkSuccess or MarkFailed once it ended.
func (b *Breaker) Allow() error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	now := slot()
	var requests, accepts int64
	for i := range b.buckets {
		if counted := &b.buckets[i]; counted.slot > now-bucketCount {
			requests += counted.requests
			accepts += counted.accepts
		}
	}
	if requests < minRequests {
		return nil
	}
	chance := (float64(requests) - multiplier*float64(accepts)) / float64(requests+1)
	if chance <= 0 || draw() >= chance {
		return nil
	}
	b.bucket(now).requests++
	b.dropped.Inc()
	return ErrOpen
}

// MarkSuccess counts a call Allow let go that its server accepted.
func (b *Breaker) MarkSuccess() {
	b.mark(true)
}

// MarkFailed counts a call Allow let go that its server failed, or that got
// no answer from it.
func (b *Breaker) MarkFailed() {
	b.mark(false)
}

// mark counts a call that ended, accepted by its server or not.
func (b *Breaker) mark(accepted bool) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	counted := b.bucket(slot())
	counted.requests++
	if accepted {
		counted.accepts++
	}
}

// bucket returns the bucket of slot, emptied first when it last counted an
// older one.
func (b *Breaker) bucket(slot int64) *bucket {
	counted := &b.buckets[slot%bucketCount]
	if counted.slot != slot {
		*counted = bucket{slot: slot}
	}
	return counted
}

// slot returns the number of the stretch of bucketSpan the clock of the
// breakers stands in.
func slot() int64 {
	return clock().UnixNano() / int64(bucketSpan)
}
