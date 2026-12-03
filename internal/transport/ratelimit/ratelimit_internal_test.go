package ratelimit

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/transport/inflight"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"golang.org/x/time/rate"
)

// TestTakeRefusesWhenTheStoreFails pins the failure mode: a limiter whose
// store cannot answer refuses the request instead of letting it through, with
// a service error that reports the fault as the server's rather than the
// client's and keeps the cause.
func TestTakeRefusesWhenTheStoreFails(t *testing.T) {
	useBuckets(t, failingStore{})
	limiter := New(inflight.TransportHTTP, Bucket{Capacity: 1, RefillEvery: time.Hour}, false, nil)

	_, _, err := limiter.Take(t.Context(), t.Name())

	var refused *gst.Error
	require.ErrorAs(t, err, &refused)
	require.Equal(t, http.StatusInternalServerError, refused.Status())
	require.Equal(t, UnavailableMsg, refused.Msg())
	require.ErrorIs(t, err, errStoreDown)
}

// TestTakeRestartsTheBucketLifetimeOnEveryRequest pins how a bucket expires:
// it is kept for capacity × refill interval of idle time, long enough to
// refill completely so that dropping it loses nothing, and every request
// restarts that time, the refused one included. A lifetime counted from
// creation would hand a client hammering an empty bucket a full one each time
// it ran out.
func TestTakeRestartsTheBucketLifetimeOnEveryRequest(t *testing.T) {
	store := &recordingStore{buckets: make(map[string]*rate.Limiter)}
	useBuckets(t, store)
	limiter := New(inflight.TransportHTTP, Bucket{Capacity: 2, RefillEvery: time.Minute}, false, nil)

	for _, wantRefused := range []bool{false, false, true} {
		_, retryAfter, err := limiter.Take(t.Context(), t.Name())
		require.NoError(t, err)
		require.Equal(t, wantRefused, retryAfter > 0)
	}

	// The extra millisecond covers the store keeping expiry to the millisecond.
	lifetime := 2*time.Minute + time.Millisecond
	require.Equal(t, []time.Duration{lifetime, lifetime, lifetime}, store.lifetimes)
}

// TestAddressKey carries the examples of the addressKey doc comment, and the
// keys it leaves alone: a zone names an interface of the host, not a client,
// and is dropped with the rest below the prefix.
func TestAddressKey(t *testing.T) {
	for key, want := range map[string]string{
		"2001:db8:1:2::7":     "2001:db8:1:2::/64",
		"198.51.100.7":        "198.51.100.7",
		"::ffff:198.51.100.7": "198.51.100.7",
		"fe80::1%eth0":        "fe80::/64",
		"not an address":      "not an address",
		"":                    "",
	} {
		require.Equal(t, want, addressKey(key), "key %q", key)
	}
}

// TestRejectedCountsTheRefusalsOfEachTransport pins what
// gst_ratelimit_rejected_total counts: a request a limiter refused, under the
// transport the limiter was built for, and no request it let through.
func TestRejectedCountsTheRefusalsOfEachTransport(t *testing.T) {
	bucket := Bucket{Capacity: 1, RefillEvery: time.Hour}
	overHTTP, overGRPC := New(inflight.TransportHTTP, bucket, false, nil), New(inflight.TransportGRPC, bucket, false, nil)
	refused := func(transport string) float64 { return testutil.ToFloat64(rejected.WithLabelValues(transport)) }
	httpBefore, grpcBefore := refused(inflight.TransportHTTP), refused(inflight.TransportGRPC)

	for range 2 {
		_, _, err := overHTTP.Take(t.Context(), t.Name())
		require.NoError(t, err)
	}
	for range 3 {
		_, _, err := overGRPC.Take(t.Context(), t.Name())
		require.NoError(t, err)
	}

	require.InDelta(t, 1, refused(inflight.TransportHTTP)-httpBefore, 0)
	require.InDelta(t, 2, refused(inflight.TransportGRPC)-grpcBefore, 0)
}

// useBuckets puts store behind every limiter for the rest of the test.
func useBuckets(t *testing.T, store gst.Cache[*rate.Limiter]) {
	t.Helper()

	original := buckets
	buckets = func() gst.Cache[*rate.Limiter] { return store }
	t.Cleanup(func() { buckets = original })
}

var errStoreDown = errors.New("bucket store down")

// failingStore is a bucket store whose every operation fails with an error
// other than a miss.
type failingStore struct{}

func (failingStore) Get(context.Context, string) (*rate.Limiter, error) {
	return nil, errStoreDown
}

func (failingStore) Set(context.Context, string, *rate.Limiter, time.Duration) error {
	return errStoreDown
}

func (failingStore) Delete(context.Context, string) error {
	return errStoreDown
}

func (failingStore) Exists(context.Context, string) (bool, error) {
	return false, errStoreDown
}

// recordingStore is a bucket store held in a map that records the lifetime
// of every write.
type recordingStore struct {
	buckets   map[string]*rate.Limiter
	lifetimes []time.Duration
}

func (s *recordingStore) Get(_ context.Context, key string) (*rate.Limiter, error) {
	bucket, ok := s.buckets[key]
	if !ok {
		return nil, gst.ErrEntryNotFound
	}
	return bucket, nil
}

func (s *recordingStore) Set(_ context.Context, key string, bucket *rate.Limiter, ttl time.Duration) error {
	s.buckets[key] = bucket
	s.lifetimes = append(s.lifetimes, ttl)
	return nil
}

func (s *recordingStore) Delete(_ context.Context, key string) error {
	delete(s.buckets, key)
	return nil
}

func (s *recordingStore) Exists(_ context.Context, key string) (bool, error) {
	_, ok := s.buckets[key]
	return ok, nil
}
