package dbruntime

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/dbruntime/dbnode"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// The names InstrumentMetrics registers its callbacks under: the one that
// begins timing a statement, and the one that records it.
const (
	metricsBeginCallback = "gst:metrics_begin"
	metricsEndCallback   = "gst:metrics_end"
)

// The operations of the statements gorm builds, as the OpenTelemetry semantic
// conventions name the operations of SQL.
const (
	operationInsert = "INSERT"
	operationSelect = "SELECT"
	operationUpdate = "UPDATE"
	operationDelete = "DELETE"
)

// timedStatement is the context a statement runs under while InstrumentMetrics
// times it: the context the statement came with, and when it began. It
// answers for itself under timedStatementKey, so a statement carries its
// timing in one allocation.
type timedStatement struct {
	context.Context

	begin time.Time
	// given is whether the text of the statement was given, the way Raw and
	// Exec give it, rather than built by gorm.
	given bool
	// ended is set as the statement ends. A chain run again runs under the
	// context its last run left it, and a run that is not timed must not be
	// recorded from the timing of the one before it.
	ended bool
}

// timedStatementKey is the key a timedStatement is found under.
type timedStatementKey struct{}

func (t *timedStatement) Value(key any) any {
	if key == (timedStatementKey{}) {
		return t
	}
	return t.Context.Value(key)
}

// InstrumentMetrics makes db record every statement it runs under
// db_client_operation_duration_seconds, through duration, the recorder of
// the client the handle is (see metrics.DBClientOperationDuration). It is
// one of the steps every dialect's New takes on the handle it opens, so a
// handle an application holds is measured like the default one, and the
// statements a replica serves are recorded with the primary's: the server a
// client is labeled with is the one it is configured for, not the node that
// answered.
//
// A statement is timed from just before gorm's callback that runs it to just
// after that callback. What gorm does around the statement is left out: the
// transaction it opens around a write and commits after it, and the
// statements that load what a read preloads, each a statement of its own
// and recorded as one. A dry run sends nothing and is not recorded, and
// neither is a statement that reached gorm with an error already on it or
// one gorm could not build.
//
// The table and the operation label a statement gorm built: the table where
// the statement names one alone, with no join and no table expression, and
// the operation after the callback that ran it, a delete that marks its rows
// deleted being the UPDATE it sends. A statement whose text was given
// carries neither, the conventions keeping both from being read out of the
// text.
//
// A statement that failed is recorded with the code the database answered
// it, which statusCode, the dialect's own, reads from the error (empty for
// an error carrying none); a read that found no row did not fail. The error
// is read before InstallErrorTranslation rewrites it, the driver's error not
// always surviving the translation, so the metrics are installed first: on
// row and raw, the two operations with no callback of gorm's after the
// statement, callbacks run in the order they were registered in.
func InstrumentMetrics(db *gorm.DB, duration metrics.DBClientOperationDuration, statusCode func(err error) string) error {
	callbacks := db.Callback()
	if callbacks.Raw().Get(translateErrorCallback) != nil {
		return errors.New("the database metrics must be installed before the error translation, which rewrites the error they read")
	}

	begin := func(stmt *gorm.DB) {
		if stmt.DryRun || stmt.Error != nil {
			return
		}
		stmt.Statement.Context = &timedStatement{Context: stmt.Statement.Context, begin: time.Now(), given: stmt.Statement.SQL.Len() > 0}
	}
	end := func(operation string) func(stmt *gorm.DB) {
		return func(stmt *gorm.DB) {
			timed, ok := stmt.Statement.Context.Value(timedStatementKey{}).(*timedStatement)
			if !ok || timed.ended {
				return
			}
			timed.ended = true
			if stmt.Statement.SQL.Len() == 0 {
				return
			}
			elapsed := time.Since(timed.begin)

			var collection, name string
			if !timed.given {
				name = operation
				if _, marks := stmt.Statement.Clauses[clause.Update{}.Name()]; marks && operation == operationDelete {
					name = operationUpdate
				}
				if stmt.Statement.TableExpr == nil && len(stmt.Statement.Joins) == 0 {
					collection = stmt.Statement.Table
				}
			}
			var (
				failure error
				code    string
			)
			if err := stmt.Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				failure, code = err, statusCode(err)
			}
			duration.Record(collection, name, code, failure, elapsed)
		}
	}

	// The callback that ends a statement goes right before the first of
	// gorm's own that follows the one running the statement; row and raw
	// have none, and theirs goes after the statement, ahead of whatever is
	// registered later.
	for _, statement := range []struct {
		begin, end func(name string, fn func(*gorm.DB)) error
		operation  string
	}{
		{callbacks.Create().Before("gorm:create").Register, callbacks.Create().Before("gorm:save_after_associations").Register, operationInsert},
		{callbacks.Query().Before("gorm:query").Register, callbacks.Query().Before("gorm:preload").Register, operationSelect},
		{callbacks.Update().Before("gorm:update").Register, callbacks.Update().Before("gorm:save_after_associations").Register, operationUpdate},
		{callbacks.Delete().Before("gorm:delete").Register, callbacks.Delete().Before("gorm:after_delete").Register, operationDelete},
		{callbacks.Row().Before("gorm:row").Register, callbacks.Row().After("gorm:row").Register, operationSelect},
		{callbacks.Raw().Before("gorm:raw").Register, callbacks.Raw().After("gorm:raw").Register, ""},
	} {
		if err := statement.begin(metricsBeginCallback, begin); err != nil {
			return errors.Wrap(err, "failed to register the database metrics")
		}
		if err := statement.end(metricsEndCallback, end(statement.operation)); err != nil {
			return errors.Wrap(err, "failed to register the database metrics")
		}
	}
	return nil
}
