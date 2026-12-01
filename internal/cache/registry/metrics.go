package registry

import (
	"sync"

	"github.com/prometheus/client_golang/prometheus"
)

// The labels of the cache metrics, and the values of the result one: whether
// a read found its entry.
const (
	labelCache  = "cache"
	labelResult = "result"

	resultHit  = "hit"
	resultMiss = "miss"
)

// The cache metrics describe the in-memory caches of the process, whichever
// backend keeps them: how the reads of a cache ended, how many entries it
// gave up to make room for new ones, and how many it holds. They are defined
// here, once for every backend, and read from what each cache reports of
// itself (see StatGetter) at the moment the registry is scraped, so nothing
// is counted on the path of a read on their account.
var (
	getsDesc = prometheus.NewDesc("gst_cache_gets_total",
		"Total reads of an in-memory cache, by whether the entry was found.", []string{labelCache, labelResult}, nil)
	evictionsDesc = prometheus.NewDesc("gst_cache_evictions_total",
		"Total entries an in-memory cache evicted to make room for new ones.", []string{labelCache}, nil)
	entriesDesc = prometheus.NewDesc("gst_cache_entries",
		"Number of entries an in-memory cache holds.", []string{labelCache}, nil)
)

// Stats is what a cache reports of itself for the cache metrics.
type Stats struct {
	// Name is the name the cache is served under: the one its value type
	// prints as.
	Name string
	// Hits and Misses count the reads that found their entry and the ones
	// that did not, an entry past its lifetime being one not found.
	Hits, Misses uint64
	// Evictions counts the entries given up to make room for new ones.
	Evictions uint64
	// Entries is the number of entries the cache holds.
	Entries int
}

// StatGetter is implemented by a cache whose backend keeps statistics of it.
// A cache a Store holds that implements it is one of those the cache metrics
// describe, from the moment it is created; one that does not is served
// nothing of, which is why the backend the framework forwards as its default
// implements it (see the defaultcache package).
//
// A backend reports what its library counts for itself. One whose library
// counts nothing would have to count on the path of every read, every core
// adding to the one counter, and that is a price to weigh for the backend
// when it is chosen, not one taken here for all of them.
type StatGetter interface {
	// Stats returns the statistics of the cache as they are now.
	Stats() Stats
}

// reporters holds the caches that report statistics, every one a Store of
// the process created.
var (
	reportersMu sync.Mutex
	reporters   []StatGetter
)

// track makes instance, one a Store has just created, a cache the cache
// metrics describe, where it reports statistics.
func track(instance any) {
	reporter, ok := instance.(StatGetter)
	if !ok {
		return
	}
	reportersMu.Lock()
	defer reportersMu.Unlock()
	reporters = append(reporters, reporter)
}

// collector serves the cache metrics from reporters.
type collector struct{}

// init registers the cache metrics on the default Prometheus registry, the
// one the metrics endpoint serves.
func init() {
	prometheus.MustRegister(collector{})
}

func (collector) Describe(descs chan<- *prometheus.Desc) {
	descs <- getsDesc
	descs <- evictionsDesc
	descs <- entriesDesc
}

// Collect serves each cache under its name. Two value types can print
// alike, one name declared in two packages; their caches are served as one,
// the counts of both added, where two series under one name would fail the
// scrape.
func (collector) Collect(metrics chan<- prometheus.Metric) {
	reportersMu.Lock()
	defer reportersMu.Unlock()

	named := map[string]Stats{}
	for _, reporter := range reporters {
		reported := reporter.Stats()
		total := named[reported.Name]
		total.Hits += reported.Hits
		total.Misses += reported.Misses
		total.Evictions += reported.Evictions
		total.Entries += reported.Entries
		named[reported.Name] = total
	}
	for name, total := range named {
		for _, sample := range []struct {
			desc   *prometheus.Desc
			kind   prometheus.ValueType
			value  float64
			labels []string
		}{
			{getsDesc, prometheus.CounterValue, float64(total.Hits), []string{name, resultHit}},
			{getsDesc, prometheus.CounterValue, float64(total.Misses), []string{name, resultMiss}},
			{evictionsDesc, prometheus.CounterValue, float64(total.Evictions), []string{name}},
			{entriesDesc, prometheus.GaugeValue, float64(total.Entries), []string{name}},
		} {
			// A sample that cannot be built is served as the error it is,
			// which fails the scrape rather than the process.
			metric, err := prometheus.NewConstMetric(sample.desc, sample.kind, sample.value, sample.labels...)
			if err != nil {
				metric = prometheus.NewInvalidMetric(sample.desc, err)
			}
			metrics <- metric
		}
	}
}
