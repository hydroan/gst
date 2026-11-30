package dbruntime

import (
	"database/sql"
	"fmt"
	"sync"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/dbruntime/dbnode"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// defaultPoolMetricName is the name the framework's default database is
// exposed under in the metrics registry. A plain handle registers its one pool
// under it; with replicas attached the primary keeps it and the replicas
// derive theirs from it.
const defaultPoolMetricName = "default"

// registerPoolMetrics exposes the default database's connection pools to the
// metrics registry: the single pool of a plain handle under the stable name
// "default", and with replicas attached, every node — the primary as
// "default" and replicas as "default_replica_N". Failures only log:
// observability must never block startup, and a deployment without a metrics
// endpoint simply leaves the collectors unserved.
func registerPoolMetrics(db *gorm.DB) {
	if nodes := NodesFor(db); len(nodes) > 0 {
		names := replicaPoolMetricNames(defaultPoolMetricName, nodes)
		for i, node := range nodes {
			if err := registerPoolStats(node.DB, names[i]); err != nil {
				zap.S().Warnw("failed to register database pool metrics collector", "db_name", names[i], "error", err)
			}
		}
		return
	}
	sqlDB, err := db.DB()
	if err != nil {
		zap.S().Warnw("failed to reach sql.DB for pool metrics", "error", err)
		return
	}
	if err := registerPoolStats(sqlDB, defaultPoolMetricName); err != nil {
		zap.S().Warnw("failed to register database pool metrics collector",
			"db_name", defaultPoolMetricName, "error", err)
	}
}

// replicaPoolMetricNames names the pool metric of each node for one handle:
// the primary keeps the base name, replicas append their index.
func replicaPoolMetricNames(base string, nodes []Node) []string {
	names := make([]string, 0, len(nodes))
	replicaIndex := 0
	for _, node := range nodes {
		if node.Role == dbnode.RolePrimary {
			names = append(names, base)
			continue
		}
		names = append(names, fmt.Sprintf("%s_replica_%d", base, replicaIndex))
		replicaIndex++
	}
	return names
}

// poolStats holds the collector serving each pool's statistics, by the name
// the pool is exposed under.
var (
	poolStatsMu sync.Mutex
	poolStats   = map[string]prometheus.Collector{}
)

// registerPoolStats exposes the connection pool of db on the default
// Prometheus registry under name, the db_name label of the go_sql_* metrics
// the standard collector serves. The collector reads sql.DB.Stats when the
// registry is scraped, so registering adds no background work.
//
// Registering a name again replaces the collector the name had, which keeps
// re-initialization idempotent: a test harness that reopens the database
// registers again instead of failing, and no collector outlives the handle
// it reads.
func registerPoolStats(db *sql.DB, name string) error {
	if db == nil {
		return errors.New("db cannot be nil")
	}
	poolStatsMu.Lock()
	defer poolStatsMu.Unlock()

	if old, ok := poolStats[name]; ok {
		prometheus.Unregister(old)
		delete(poolStats, name)
	}
	collector := collectors.NewDBStatsCollector(db, name)
	if err := prometheus.Register(collector); err != nil {
		return errors.WithStack(err)
	}
	poolStats[name] = collector
	return nil
}
