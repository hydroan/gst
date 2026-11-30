package dbruntime

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/dbruntime/dbnode"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

func TestReplicaPoolMetricNamesNumberTheReplicasAfterThePrimary(t *testing.T) {
	names := replicaPoolMetricNames("default", []Node{
		{Role: dbnode.RolePrimary},
		{Role: dbnode.RoleReplica},
		{Role: dbnode.RoleReplica},
	})
	require.Equal(t, []string{"default", "default_replica_0", "default_replica_1"}, names)
}

// neverConnecting satisfies sql.OpenDB without a registered driver: the
// collector of a pool only reads the pool's counters, so no connection is
// ever made.
type neverConnecting struct{}

func (neverConnecting) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("the connector never connects")
}
func (neverConnecting) Driver() driver.Driver { return nil }

// TestRegisterPoolStatsServesThePoolUnderItsName pins what registering a pool
// gives the metrics endpoint: the go_sql_* metrics of the standard collector
// on the default registry, labeled db_name with the name the pool was
// registered under. Registering the name again replaces the collector it
// had rather than failing, and a nil handle, which has no pool to serve, is
// refused.
func TestRegisterPoolStatsServesThePoolUnderItsName(t *testing.T) {
	require.Error(t, registerPoolStats(nil, "pool-of-no-handle"))

	pool := sql.OpenDB(neverConnecting{})
	t.Cleanup(func() { _ = pool.Close() })
	require.NoError(t, registerPoolStats(pool, "pool-stats-sample"))

	reopened := sql.OpenDB(neverConnecting{})
	t.Cleanup(func() { _ = reopened.Close() })
	require.NoError(t, registerPoolStats(reopened, "pool-stats-sample"))

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var served []string
	for _, family := range families {
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "db_name" && label.GetValue() == "pool-stats-sample" {
					served = append(served, family.GetName())
				}
			}
		}
	}
	require.Contains(t, served, "go_sql_open_connections")
	require.Contains(t, served, "go_sql_wait_duration_seconds_total")
}
