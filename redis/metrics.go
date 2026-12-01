package redis

import (
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/redis/go-redis/v9"
)

// What the commands of a client are labeled with in the metrics: the name
// the OpenTelemetry semantic conventions give Redis; the port a server
// listens on by default, which labels no command; and the one database a
// cluster has, the database of every client of one.
const (
	dbSystemName    = "redis"
	defaultPort     = 6379
	clusterDatabase = "0"
)

// The operations the commands of a batch are recorded as, the conventions'
// names for the two ways a batch is sent: a pipeline, and a transaction,
// whose commands go out between a MULTI and an EXEC.
const (
	operationPipeline = "PIPELINE"
	operationMulti    = "MULTI"
)

// multiCommand is the command go-redis opens the batch of a transaction
// with, which is what tells a hook a transaction from a pipeline.
const multiCommand = "multi"

// The namespace and the subsystem the metrics of the connection pool are
// named under, redis_client_pool_hit_total and the rest: go-redis's collector
// names the metrics and leaves what goes before the names to its caller.
const (
	poolMetricsNamespace = "redis"
	poolMetricsSubsystem = "client"
)

// poolCollector serves the connection pool of the process-wide client on the
// default Prometheus registry while the client is held (see Init and Close).
// It is read and written under mu.
var poolCollector prometheus.Collector

// durationHook records every command a client runs under
// db_client_operation_duration_seconds: a command under its name, written
// the way go-redis writes it, in lower case, and the commands of a pipeline
// or of a transaction as one operation (see batchOperation). A command the
// server answered with an error carries the prefix of the error as its
// status code (see errorPrefix); a reply saying there is no value, redis.Nil,
// is an answer, and is recorded as a command that did not fail.
//
// The hook is the framework's own because go-redis measures the commands of
// a client through its OpenTelemetry module alone, which reports to a meter
// provider the framework never installs; its Prometheus collector serves the
// connection pool and nothing of the commands.
type durationHook struct {
	duration metrics.DBClientOperationDuration
}

var _ redis.Hook = durationHook{}

// newDurationHook returns the hook of a client configured for the database
// at addr, a host and a port or the path of a socket.
func newDurationHook(addr string, database int) durationHook {
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	// A port that is no number leaves the label out, as no port does.
	port, _ := strconv.ParseUint(portText, 10, 16)
	return durationHook{duration: metrics.NewDBClientOperationDuration(dbSystemName, strconv.Itoa(database), host, uint(port), defaultPort)}
}

// DialHook leaves dialing as it is: a connection opened is no command.
func (durationHook) DialHook(next redis.DialHook) redis.DialHook { return next }

// ProcessHook records the command next runs.
func (h durationHook) ProcessHook(next redis.ProcessHook) redis.ProcessHook {
	return func(ctx context.Context, cmd redis.Cmder) error {
		begin := time.Now()
		err := next(ctx, cmd)
		h.record(cmd.FullName(), err, time.Since(begin))
		return err
	}
}

// ProcessPipelineHook records the batch next sends, a pipeline or a
// transaction, as the one operation it is.
func (h durationHook) ProcessPipelineHook(next redis.ProcessPipelineHook) redis.ProcessPipelineHook {
	return func(ctx context.Context, cmds []redis.Cmder) error {
		begin := time.Now()
		err := next(ctx, cmds)
		h.record(batchOperation(cmds), err, time.Since(begin))
		return err
	}
}

// record records operation, which ended with err after elapsed. The prefix
// is asked of a failure alone, so a command that ran pays nothing for the
// question.
func (h durationHook) record(operation string, err error, elapsed time.Duration) {
	if err == nil || errors.Is(err, redis.Nil) {
		h.duration.Record("", operation, "", nil, elapsed)
		return
	}
	h.duration.Record("", operation, errorPrefix(err), err, elapsed)
}

// batchOperation names the operation the commands of a batch are recorded
// as: PIPELINE, or MULTI for the batch of a transaction, followed by the
// command where every command of the batch is the same one. Three SETs sent
// in a pipeline are "PIPELINE set", and a GET and a SET sent in a transaction
// are "MULTI".
func batchOperation(cmds []redis.Cmder) string {
	operation := operationPipeline
	if len(cmds) > 1 && cmds[0].Name() == multiCommand {
		// The commands of a transaction come between the MULTI and the EXEC
		// go-redis wraps them in.
		operation, cmds = operationMulti, cmds[1:len(cmds)-1]
	}
	if len(cmds) == 0 {
		return operation
	}
	name := cmds[0].FullName()
	for _, cmd := range cmds[1:] {
		if cmd.FullName() != name {
			return operation
		}
	}
	return operation + " " + name
}

// errorPrefix returns the prefix of the error the server answered a command
// with, the word in capitals its message opens with: WRONGTYPE in "WRONGTYPE
// Operation against a key holding the wrong kind of value". The conventions
// make the prefix the status code of a Redis command. An error that is not
// the server's has none. go-redis keeps the message whole and gives the
// prefix no name, so it is read from the message here.
func errorPrefix(err error) string {
	var answered redis.Error
	if !errors.As(err, &answered) {
		return ""
	}
	prefix, _, _ := strings.Cut(answered.Error(), " ")
	if prefix != strings.ToUpper(prefix) {
		return ""
	}
	return prefix
}
