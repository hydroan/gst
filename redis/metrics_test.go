package redis_test

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	gstredis "github.com/hydroan/gst/redis"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// commandsRecorded returns how many commands of the suite's client the
// metric holds under each combination of operation, status code and error
// type, the three written with bars between them. The series are found by
// the server the suite's client is configured for, which each of them must
// name.
func commandsRecorded(t *testing.T) map[string]uint64 {
	t.Helper()

	host, port, err := net.SplitHostPort(config.App.Redis.Addr)
	require.NoError(t, err)
	if port == "6379" {
		port = ""
	}
	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	recorded := map[string]uint64{}
	for _, family := range families {
		if family.GetName() != "db_client_operation_duration_seconds" {
			continue
		}
		for _, series := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range series.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if labels["db_system_name"] != "redis" || labels["db_namespace"] != strconv.Itoa(config.App.Redis.DB) {
				continue
			}
			require.Equal(t, host, labels["server_address"])
			require.Equal(t, port, labels["server_port"])
			require.Empty(t, labels["db_collection_name"])
			key := strings.Join([]string{labels["db_operation_name"], labels["db_response_status_code"], labels["error_type"]}, "|")
			recorded[key] += series.GetHistogram().GetSampleCount()
		}
	}
	return recorded
}

// TestEveryCommandIsRecordedUnderItsOperation pins what the client Init
// connected records under db_client_operation_duration_seconds: a command
// under its name, a key that is not there as a command that did not fail,
// an error of the server's under its prefix, the commands of a pipeline and
// of a transaction as one operation and not as commands besides, and a
// command its context canceled as canceled.
func TestEveryCommandIsRecordedUnderItsOperation(t *testing.T) {
	client, err := gstredis.Client()
	require.NoError(t, err)
	ctx := context.Background()
	key := gstredis.Key("redis_test:metrics:" + t.Name())
	t.Cleanup(func() { _ = client.Del(context.Background(), key).Err() })

	before := commandsRecorded(t)
	added := func(operation string) uint64 { return commandsRecorded(t)[operation] - before[operation] }

	require.ErrorIs(t, client.Get(ctx, key).Err(), redis.Nil)
	require.NoError(t, client.Set(ctx, key, "value", time.Minute).Err())
	require.Equal(t, uint64(1), added("get||"), "a key that is not there is an answer")
	require.Equal(t, uint64(1), added("set||"))

	require.ErrorContains(t, client.LPush(ctx, key, "item").Err(), "WRONGTYPE")
	require.Equal(t, uint64(1), added("lpush|WRONGTYPE|WRONGTYPE"))

	_, err = client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Set(ctx, key, "first", time.Minute)
		pipe.Set(ctx, key, "second", time.Minute)
		return nil
	})
	require.NoError(t, err)
	_, err = client.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Get(ctx, key)
		pipe.Set(ctx, key, "third", time.Minute)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), added("PIPELINE set||"))
	require.Equal(t, uint64(1), added("PIPELINE||"))

	_, err = client.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.Get(ctx, key)
		pipe.Set(ctx, key, "fourth", time.Minute)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, uint64(1), added("MULTI||"))
	require.Equal(t, uint64(1), added("set||"), "the commands of a batch are recorded as the batch alone")
	require.Equal(t, uint64(1), added("get||"))

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, client.Get(canceled, key).Err(), context.Canceled)
	require.Equal(t, uint64(1), added("get||canceled"))
}

// poolMetricsServed returns the names of the connection pool metrics the
// default registry serves.
func poolMetricsServed(t *testing.T) []string {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	var served []string
	for _, family := range families {
		if strings.HasPrefix(family.GetName(), "redis_client_pool_") {
			served = append(served, family.GetName())
		}
	}
	return served
}

// TestInitServesTheConnectionPoolUntilClose pins the pool metrics: while the
// process-wide client is held, the six metrics of go-redis's collector are
// served under redis_client_pool_; Close takes them off the registry, and
// connecting again serves them again rather than failing over the names.
func TestInitServesTheConnectionPoolUntilClose(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, gstredis.Init()) })
	require.ElementsMatch(t, []string{
		"redis_client_pool_hit_total",
		"redis_client_pool_miss_total",
		"redis_client_pool_timeout_total",
		"redis_client_pool_conn_total_current",
		"redis_client_pool_conn_idle_current",
		"redis_client_pool_conn_stale_total",
	}, poolMetricsServed(t))

	require.NoError(t, gstredis.Close())
	require.Empty(t, poolMetricsServed(t))

	require.NoError(t, gstredis.Init())
	require.Len(t, poolMetricsServed(t), 6)
}
