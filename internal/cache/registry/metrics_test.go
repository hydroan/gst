package registry_test

import (
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/cache/registry"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
)

// The caches the metrics tests hold in a Store: two that report statistics,
// which a test makes print alike or not through the name each reports, and
// one that reports none.
type (
	reportingFirst  struct{ stats registry.Stats }
	reportingSecond struct{ stats registry.Stats }
	silent          struct{}
)

func (c *reportingFirst) Stats() registry.Stats  { return c.stats }
func (c *reportingSecond) Stats() registry.Stats { return c.stats }

// served returns what the default registry serves under the cache named
// name, each series under its metric and its result, and whether it serves
// anything at all.
func served(t *testing.T, name string) (samples map[string]float64, found bool) {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	samples = map[string]float64{}
	for _, family := range families {
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["cache"] != name {
				continue
			}
			found = true
			samples[family.GetName()+labels["result"]] = series.GetCounter().GetValue() + series.GetGauge().GetValue()
		}
	}
	return samples, found
}

// TestTheCacheMetricsServeWhatACacheReports pins the cache metrics: a cache
// a Store created that reports statistics is served from then on, its hits
// and its misses under gst_cache_gets_total, its evictions under
// gst_cache_evictions_total and its entries under gst_cache_entries, as it
// reports them at the moment of the scrape; two caches reporting one name
// are served as one, their counts added; a cache that reports nothing, and
// one whose creation failed, are served nothing of. The three metrics are
// named and described the way Prometheus asks.
func TestTheCacheMetricsServeWhatACacheReports(t *testing.T) {
	store := registry.New()

	first := registry.Load(store, func() *reportingFirst {
		return &reportingFirst{stats: registry.Stats{Name: "sample.Reported", Hits: 3, Misses: 1, Evictions: 2, Entries: 5}}
	})
	samples, found := served(t, "sample.Reported")
	require.True(t, found)
	require.Equal(t, map[string]float64{
		"gst_cache_gets_totalhit": 3, "gst_cache_gets_totalmiss": 1, "gst_cache_evictions_total": 2, "gst_cache_entries": 5,
	}, samples)

	first.stats.Hits = 4
	samples, _ = served(t, "sample.Reported")
	require.InDelta(t, 4, samples["gst_cache_gets_totalhit"], 0, "the statistics are read as the registry is scraped")

	_, err := registry.LoadE(store, func() (*reportingSecond, error) {
		return &reportingSecond{stats: registry.Stats{Name: "sample.Reported", Hits: 10, Misses: 20, Evictions: 30, Entries: 40}}, nil
	})
	require.NoError(t, err)
	samples, _ = served(t, "sample.Reported")
	require.Equal(t, map[string]float64{
		"gst_cache_gets_totalhit": 14, "gst_cache_gets_totalmiss": 21, "gst_cache_evictions_total": 32, "gst_cache_entries": 45,
	}, samples, "two caches under one name are one cache")

	registry.Load(store, func() *silent { return &silent{} })
	failed := registry.New()
	_, err = registry.LoadE(failed, func() (*reportingFirst, error) {
		return &reportingFirst{stats: registry.Stats{Name: "sample.Failed"}}, errors.New("the cache could not be built")
	})
	require.Error(t, err)
	_, found = served(t, "sample.Failed")
	require.False(t, found, "a cache that was never registered is not served")

	problems, err := testutil.GatherAndLint(prometheus.DefaultGatherer, "gst_cache_gets_total", "gst_cache_evictions_total", "gst_cache_entries")
	require.NoError(t, err)
	require.Empty(t, problems)
}
