package client

import (
	"context"
	"math/rand/v2"
	"net/http"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
)

// This file holds the circuit breaker WithCircuitBreaker puts in front of the
// requests of a client: the client-side throttling of the Google SRE book
// ("Handling Overload"), the window of counts it decides by, and what a
// request counts as.
//
// A request is dropped, before it is sent, with the probability
//
//	max(0, (requests − K·accepts) / (requests + 1))
//
// over the last ten seconds, where requests are the requests the client meant
// to send, the dropped ones included, and accepts those its server accepted.
// While K times the accepts reach the requests, nothing is dropped; as the
// server fails more, more is, sparing a server that is down or overloaded the
// load and the caller the wait. The requests still let through tell the
// client when the server is back, and the drops fall away as the failures
// age out of the window.
//
// go-zero and kratos keep the same arithmetic in packages of their own,
// inside modules that bring far more than it; it takes a few lines, so the
// package keeps its own.

// The parameters of the breaker, those of the breaker go-zero puts in front of
// the services its HTTP client calls: a window of ten seconds counted in forty
// buckets, so that the counts age out a quarter of a second at a time; K, the
// weight of an accepted request, which drops requests once more than one in
// three fails; and the fewest requests of the window a drop is decided from.
const (
	breakerWindow      = 10 * time.Second
	breakerBuckets     = 40
	breakerK           = 1.5
	breakerMinRequests = 5
)

// breakerBucketSpan is the stretch of time one bucket of the window counts.
const breakerBucketSpan = breakerWindow / breakerBuckets

// ErrCircuitBreakerOpen is what a call of a client built with
// WithCircuitBreaker fails with when the breaker dropped its request, which
// was then not sent; errors.Is finds it in the error the call returns.
var ErrCircuitBreakerOpen = errors.New("circuit breaker is open")

// breakerNow is the clock the window of a breaker is kept by, and breakerDraw
// the draw a drop is decided by; the tests of the package replace both.
var (
	breakerNow  = time.Now
	breakerDraw = rand.Float64
)

// breaker is the circuit breaker of a client, and so of the one server the
// client calls. A nil breaker, that of a client built without
// WithCircuitBreaker, lets every request through and counts none.
type breaker struct {
	mu      sync.Mutex
	buckets [breakerBuckets]breakerBucket
}

// breakerBucket holds the counts of one stretch of the window, the one
// numbered slot in units of breakerBucketSpan.
type breakerBucket struct {
	slot     int64
	requests int64
	accepts  int64
}

// allow reports whether the request about to be sent may go. A request it
// drops counts as one the server did not accept, so the drops go on while
// the failures do; a request it lets go is counted by record once answered.
func (b *breaker) allow() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()

	slot := breakerSlot()
	var requests, accepts int64
	for i := range b.buckets {
		if bucket := &b.buckets[i]; bucket.slot > slot-breakerBuckets {
			requests += bucket.requests
			accepts += bucket.accepts
		}
	}
	if requests < breakerMinRequests {
		return true
	}
	drop := (float64(requests) - breakerK*float64(accepts)) / float64(requests+1)
	if drop <= 0 || breakerDraw() >= drop {
		return true
	}
	b.bucket(slot).requests++
	return false
}

// record counts the request that ended with rsp and err. The server accepted
// it when it answered with a status under 500, and did not when it answered
// with 500 or more or when no answer came, the request timing out or the
// server unreachable; a request its caller canceled says nothing of the
// server and counts for nothing.
func (b *breaker) record(rsp *http.Response, err error) {
	if b == nil || (rsp == nil && errors.Is(err, context.Canceled)) {
		return
	}
	accepted := err == nil
	if rsp != nil {
		accepted = rsp.StatusCode < http.StatusInternalServerError
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	bucket := b.bucket(breakerSlot())
	bucket.requests++
	if accepted {
		bucket.accepts++
	}
}

// bucket returns the bucket of slot, emptied first when it last counted an
// older one.
func (b *breaker) bucket(slot int64) *breakerBucket {
	bucket := &b.buckets[slot%breakerBuckets]
	if bucket.slot != slot {
		*bucket = breakerBucket{slot: slot}
	}
	return bucket
}

// breakerSlot returns the number of the stretch of breakerBucketSpan the
// clock of the breakers stands in.
func breakerSlot() int64 {
	return breakerNow().UnixNano() / int64(breakerBucketSpan)
}
