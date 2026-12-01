package freelru_test

import (
	"context"
	"strconv"
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/cache/freelru"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// The value types of the caches the metrics tests read, each cached by one
// test alone, so the counts of its cache are that test's.
type (
	countedReads     string
	countedEvictions string
)

// cacheMetrics returns what the default registry serves of the cache named
// name: its reads by result, the entries it evicted and the entries it
// holds.
func cacheMetrics(t *testing.T, name string) (hits, misses, evictions, entries float64) {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["cache"] != name {
				continue
			}
			switch family.GetName() + labels["result"] {
			case "gst_cache_gets_totalhit":
				hits = series.GetCounter().GetValue()
			case "gst_cache_gets_totalmiss":
				misses = series.GetCounter().GetValue()
			case "gst_cache_evictions_total":
				evictions = series.GetCounter().GetValue()
			case "gst_cache_entries":
				entries = series.GetGauge().GetValue()
			}
		}
	}
	return hits, misses, evictions, entries
}

// TestTheCacheMetricsCountTheReadsOfACache pins what a cache of this backend
// reports to gst_cache_gets_total and gst_cache_entries: it is served under
// the name its value type prints as, a read that found its entry is a hit
// and one that did not a miss, and the entries it holds are counted.
func TestTheCacheMetricsCountTheReadsOfACache(t *testing.T) {
	ctx := context.Background()
	cache := freelru.Cache[countedReads]()
	const name = "freelru_test.countedReads"

	require.NoError(t, cache.Set(ctx, "first", "a", 0))
	require.NoError(t, cache.Set(ctx, "second", "b", 0))
	for _, key := range []string{"first", "second", "first"} {
		_, err := cache.Get(ctx, key)
		require.NoError(t, err)
	}
	_, err := cache.Get(ctx, "third")
	require.Error(t, err)

	hits, misses, evictions, entries := cacheMetrics(t, name)
	require.InDelta(t, 3, hits, 0)
	require.InDelta(t, 1, misses, 0)
	require.InDelta(t, 0, evictions, 0)
	require.InDelta(t, 2, entries, 0)
}

// TestTheCacheMetricsCountTheEntriesACacheEvicts pins
// gst_cache_evictions_total: a cache written past its bound gives up an
// entry for each one it takes, so the entries it evicted and the ones it
// still holds add up to the ones written.
func TestTheCacheMetricsCountTheEntriesACacheEvicts(t *testing.T) {
	bound := config.App.Cache.MaxEntries
	config.App.Cache.MaxEntries = 64
	t.Cleanup(func() { config.App.Cache.MaxEntries = bound })
	ctx := context.Background()
	cache := freelru.Cache[countedEvictions]()

	const written = 5000
	for i := range written {
		require.NoError(t, cache.Set(ctx, "key:"+strconv.Itoa(i), "value", 0))
	}

	_, _, evictions, entries := cacheMetrics(t, "freelru_test.countedEvictions")
	require.Positive(t, evictions)
	require.Positive(t, entries)
	require.InDelta(t, written, evictions+entries, 0)
}
