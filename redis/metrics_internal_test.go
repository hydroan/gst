package redis

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

// TestBatchOperationNamesTheBatchAfterItsCommands pins the example
// batchOperation documents and the cases around it: a pipeline is PIPELINE
// and the batch of a transaction, which go-redis sends between a MULTI and an
// EXEC, is MULTI, each followed by the command where every command of the
// batch is the same one.
func TestBatchOperationNamesTheBatchAfterItsCommands(t *testing.T) {
	ctx := context.Background()
	set := func() redis.Cmder { return redis.NewStatusCmd(ctx, "set", "key", "value") }
	get := func() redis.Cmder { return redis.NewStringCmd(ctx, "get", "key") }
	inTransaction := func(cmds ...redis.Cmder) []redis.Cmder {
		return append(append([]redis.Cmder{redis.NewStatusCmd(ctx, "multi")}, cmds...), redis.NewSliceCmd(ctx, "exec"))
	}

	require.Equal(t, "PIPELINE set", batchOperation([]redis.Cmder{set(), set(), set()}))
	require.Equal(t, "PIPELINE", batchOperation([]redis.Cmder{get(), set()}))
	require.Equal(t, "PIPELINE", batchOperation(nil))
	require.Equal(t, "MULTI", batchOperation(inTransaction(get(), set())))
	require.Equal(t, "MULTI set", batchOperation(inTransaction(set(), set())))
}

// answered stands in for an error the server answered a command with: an
// error is the server's by carrying go-redis's marker method.
type answered string

func (e answered) Error() string { return string(e) }
func (answered) RedisError()     {}

// TestErrorPrefixReadsTheWordTheServerOpensItsErrorWith pins the example
// errorPrefix documents: the prefix of an error of the server's is the word
// in capitals its message opens with, found behind what wraps the error too,
// and an error that is not the server's has none.
func TestErrorPrefixReadsTheWordTheServerOpensItsErrorWith(t *testing.T) {
	wrongType := answered("WRONGTYPE Operation against a key holding the wrong kind of value")

	require.Equal(t, "WRONGTYPE", errorPrefix(wrongType))
	require.Equal(t, "WRONGTYPE", errorPrefix(errors.Wrap(wrongType, "failed to push")))
	require.Empty(t, errorPrefix(answered("redis: connection pool timeout")))
	require.Empty(t, errorPrefix(errors.New("WRONGTYPE said by no server")))
}

// TestNewDurationHookLabelsTheCommandsWithTheConfiguredServer pins where the
// commands of a standalone client are recorded: under the host of the address
// it is configured for, with the port where it is not the one Redis listens
// on by default, and under the whole address where it is the path of a socket.
func TestNewDurationHookLabelsTheCommandsWithTheConfiguredServer(t *testing.T) {
	// Databases no other test of the package uses tell the series apart.
	const firstDatabase = 9870
	for i, tc := range []struct{ addr, wantAddress, wantPort string }{
		{addr: "cache.internal:6380", wantAddress: "cache.internal", wantPort: "6380"},
		{addr: "cache.internal:6379", wantAddress: "cache.internal", wantPort: ""},
		{addr: "/var/run/redis.sock", wantAddress: "/var/run/redis.sock", wantPort: ""},
	} {
		t.Run(tc.addr, func(t *testing.T) {
			database := firstDatabase + i
			newDurationHook(tc.addr, database).record("ping", nil, time.Millisecond)

			families, err := prometheus.DefaultGatherer.Gather()
			require.NoError(t, err)
			var found int
			for _, family := range families {
				if family.GetName() != "db_client_operation_duration_seconds" {
					continue
				}
				for _, series := range family.GetMetric() {
					labels := map[string]string{}
					for _, label := range series.GetLabel() {
						labels[label.GetName()] = label.GetValue()
					}
					if labels["db_namespace"] != strconv.Itoa(database) {
						continue
					}
					found++
					require.Equal(t, dbSystemName, labels["db_system_name"])
					require.Equal(t, "ping", labels["db_operation_name"])
					require.Equal(t, tc.wantAddress, labels["server_address"])
					require.Equal(t, tc.wantPort, labels["server_port"])
				}
			}
			require.Equal(t, 1, found, "the command is one series of the database")
		})
	}
}
