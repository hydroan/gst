package defaultcache_test

import (
	"context"
	"testing"

	"github.com/hydroan/gst/internal/cache/defaultcache"
	"github.com/hydroan/gst/internal/cache/freelru"
	"github.com/hydroan/gst/internal/cache/registry"
	"github.com/stretchr/testify/require"
)

// TestCacheIsTheFreelruCache pins the backend the framework forwards as its
// default, the choice the public cache package documents: the cache of a
// type is freelru's, the one instance the process keeps for the type.
func TestCacheIsTheFreelruCache(t *testing.T) {
	forwarded := defaultcache.Cache[int]()
	backend := freelru.Cache[int]()
	require.Same(t, backend, forwarded)
}

// reported is the value type of the cache the statistics test reads.
type reported string

// TestTheDefaultBackendReportsItsStatistics pins that a cache of the default
// backend is one the cache metrics describe: it reports its reads, by
// whether they found their entry, and the entries it holds, under the name
// its value type prints as. A default switched to a backend that reports no
// statistics fails here, where it would otherwise take the cache metrics
// off the endpoint without a word.
func TestTheDefaultBackendReportsItsStatistics(t *testing.T) {
	ctx := context.Background()
	cache := defaultcache.Cache[reported]()
	reporter, ok := cache.(registry.StatGetter)
	require.True(t, ok, "the default backend reports statistics")

	require.NoError(t, cache.Set(ctx, "held", "value", 0))
	_, err := cache.Get(ctx, "held")
	require.NoError(t, err)
	_, err = cache.Get(ctx, "missing")
	require.Error(t, err)

	require.Equal(t, registry.Stats{Name: "defaultcache_test.reported", Hits: 1, Misses: 1, Entries: 1}, reporter.Stats())
}
