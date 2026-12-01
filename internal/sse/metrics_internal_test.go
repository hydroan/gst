package sse

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/transport/streamctx"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	io_prometheus_client "github.com/prometheus/client_model/go"
)

// streamSample reads the series of family carrying labels off the default
// registry, the one the metrics endpoint serves, nil when there is none: the
// getters of a nil sample answer zero.
func streamSample(t *testing.T, family string, labels map[string]string) *io_prometheus_client.Metric {
	t.Helper()
	families, err := prometheus.DefaultGatherer.Gather()
	if err != nil {
		t.Fatalf("Failed to gather the default registry: %v", err)
	}
	for _, f := range families {
		if f.GetName() != family {
			continue
		}
	samples:
		for _, m := range f.GetMetric() {
			for _, pair := range m.GetLabel() {
				if want, ok := labels[pair.GetName()]; ok && want != pair.GetValue() {
					continue samples
				}
			}
			return m
		}
	}
	return nil
}

// TestStream_IsCountedAsAStreamTheServerHolds pins what an event stream is to
// the stream metrics: one of the open streams of its transport,
// gst_stream_active_connections, from the moment it opened until its callback
// returned, and then one observation of gst_stream_connection_duration_seconds
// — as a stream that closed normally, or, when the shutdown of the server
// ended it, as one the shutdown ended.
func TestStream_IsCountedAsAStreamTheServerHolds(t *testing.T) {
	held := func() float64 {
		labels := map[string]string{"transport": metrics.TransportServerSentEvents}
		return streamSample(t, "gst_stream_active_connections", labels).GetGauge().GetValue()
	}
	lasted := func(status string) uint64 {
		labels := map[string]string{"transport": metrics.TransportServerSentEvents, "status": status}
		return streamSample(t, "gst_stream_connection_duration_seconds", labels).GetHistogram().GetSampleCount()
	}

	for name, tt := range map[string]struct {
		shutdown bool
		status   string
	}{
		"a stream its callback ended":               {status: "normal_closure"},
		"a stream the shutdown of the server ended": {shutdown: true, status: "app_shutdown"},
	} {
		t.Run(name, func(t *testing.T) {
			heldBefore, lastedBefore := held(), lasted(tt.status)
			shutdown, beginShutdown := context.WithCancel(context.Background())
			defer beginShutdown()
			opened, release := make(chan struct{}), make(chan struct{})
			srv := startStreamServer(t, time.Second, func(w http.ResponseWriter, r *http.Request) {
				r = r.WithContext(streamctx.WithServerShutdown(r.Context(), shutdown))
				_ = serve(w, r, func(conn *Conn) error {
					close(opened)
					select {
					case <-release:
					case <-conn.Context().Done():
					}
					return nil
				})
			})

			rsp := getStream(t, srv.URL, nil)
			defer rsp.Body.Close()
			<-opened
			if got := held(); got != heldBefore+1 {
				t.Errorf("Expected the open stream to be counted, %v streams held, got %v", heldBefore+1, got)
			}

			if tt.shutdown {
				beginShutdown()
			} else {
				close(release)
			}
			if _, err := io.ReadAll(rsp.Body); err != nil {
				t.Errorf("Expected the client to read the end of the stream, got %v", err)
			}
			if got := held(); got != heldBefore {
				t.Errorf("Expected the stream to be out of the count once it is over, %v streams held, got %v", heldBefore, got)
			}
			if got := lasted(tt.status); got != lastedBefore+1 {
				t.Errorf("Expected the stream to be one more that ended as %s, %d, got %d", tt.status, lastedBefore+1, got)
			}
		})
	}
}

// TestHub_CountsWhatItPublishesAndLoses pins gst_sse_events_published_total
// and gst_sse_events_dropped_total: an event published to a hub counts once,
// whoever subscribes, and an event a subscriber lost to its full buffer
// counts as dropped, once per subscriber that lost it.
func TestHub_CountsWhatItPublishesAndLoses(t *testing.T) {
	published, dropped := testutil.ToFloat64(eventsPublishedTotal), testutil.ToFloat64(eventsDroppedTotal)
	hub := NewHub(WithSubscriberBuffer(1))
	defer hub.Close()
	_, cancelFirst := hub.Subscribe("records")
	defer cancelFirst()
	_, cancelSecond := hub.Subscribe("records")
	defer cancelSecond()

	// Nobody reads: three events against buffers of one cost each of the two
	// subscribers its two oldest.
	for i := range 3 {
		hub.Publish("records", Event{Data: i})
	}

	if got := testutil.ToFloat64(eventsPublishedTotal) - published; got != 3 {
		t.Errorf("Expected 3 events published, got %v", got)
	}
	if got := testutil.ToFloat64(eventsDroppedTotal) - dropped; got != 4 {
		t.Errorf("Expected 4 events dropped, two per subscriber, got %v", got)
	}
	for _, counter := range []prometheus.Collector{eventsPublishedTotal, eventsDroppedTotal} {
		problems, err := testutil.CollectAndLint(counter)
		if err != nil || len(problems) > 0 {
			t.Errorf("Expected the counter to be named and described the way Prometheus asks, got %v, %v", problems, err)
		}
	}
}
