// Package redis holds the process-wide Redis client, the typed cache backend
// built on it, and the helpers that share its keyspace.
//
// The client is go-redis v9, which speaks to Redis 7 and newer; a deployment
// on Redis 6 or older needs the v8 client instead.
package redis

import (
	"context"
	"crypto/tls"
	"sync"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/metrics"
	"github.com/hydroan/gst/internal/tlsconfig"
	jsoniter "github.com/json-iterator/go"
	"github.com/prometheus/client_golang/prometheus"
	redisotel "github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/extra/redisprometheus/v9"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// json is the encoder every value in this package is stored and read with.
// The sonic library is about twice as fast as the standard library, but is
// not portable to every platform the framework targets.
var json = jsoniter.ConfigCompatibleWithStandardLibrary

// pingTimeout bounds the round trip both connection probes wait for: the one
// Init runs before it accepts a handle, and the one Health runs afterwards.
const pingTimeout = 5 * time.Second

var (
	// cli is the one client handle this package holds. Standalone and cluster
	// connections both satisfy it, so every operation reads the same variable
	// under the same lock: a handle that is absent — never initialized, or
	// closed during shutdown — is absent for all of them at once.
	cli redis.UniversalClient
	mu  sync.RWMutex

	ErrKeyNotExists = errors.New("key no longer exists, may be expired")
	ErrDisabled     = errors.New("redis is disabled")
)

// Init connects the process-wide client and verifies it with a ping, then
// instruments it for tracing when tracing is configured on and serves its
// connection pool on the metrics endpoint, as redis_client_pool_hit_total
// and the rest of go-redis's own collector. A deployment that leaves Redis
// disabled keeps no handle, which every operation reports through Client. A
// second call on a connected process does nothing.
func Init() (err error) {
	cfg := config.App.Redis
	if !cfg.Enabled {
		return nil
	}
	mu.Lock()
	defer mu.Unlock()
	if cli != nil {
		return nil
	}

	if cfg.ClusterMode {
		var cluster *redis.ClusterClient
		if cluster, err = NewCluster(cfg); err != nil {
			return errors.Wrap(err, "failed to connect to redis")
		}
		cli = cluster
		zap.S().Infow("successfully connect to redis", "addrs", cfg.Addrs, "cluster_mode", cfg.ClusterMode)
	} else {
		var client *redis.Client
		if client, err = New(cfg); err != nil {
			return errors.Wrap(err, "failed to connect to redis")
		}
		cli = client
		zap.S().Infow("successfully connect to redis", "addr", cfg.Addr, "db", cfg.DB, "cluster_mode", cfg.ClusterMode)
	}

	ctx, cancel := context.WithTimeout(context.Background(), pingTimeout)
	defer cancel()
	if err = cli.Ping(ctx).Err(); err != nil {
		cli.Close()
		cli = nil
		return errors.Wrap(err, "failed to ping redis")
	}
	// Instrumentation follows the configured flag for the reason
	// dbruntime.InstrumentTracing gives for the database handles: the client
	// connects before the tracing package initializes, and the hook binds
	// its tracer when installed. Left on regardless, every command would
	// still format its full statement and open a non-recording span for
	// nobody, nine allocations per command measured on a SET.
	//
	// No OpenTelemetry metrics hook is installed. The framework never
	// installs a meter provider, so the hook would only build an attribute
	// set for a no-op meter on every command, four allocations more; the
	// commands are measured by the hook New and NewCluster give every
	// client (see durationHook).
	if config.App.OTEL.Enabled {
		// Caller attributes are left off the command spans: redisotel
		// resolves them to the first frame outside go-redis, which is always
		// one of this package's helpers rather than the code that called it,
		// and finding that frame walks the stack on every command. The
		// statement itself stays on the span, as it is what a redis span is
		// read for.
		if err = redisotel.InstrumentTracing(cli, redisotel.WithCallerEnabled(false)); err != nil {
			cli.Close()
			cli = nil
			return errors.WithStack(err)
		}
	}

	// A pool the registry refuses is only logged: the client serves its
	// commands without its pool being scraped.
	poolCollector = redisprometheus.NewCollector(poolMetricsNamespace, poolMetricsSubsystem, cli)
	if refused := prometheus.Register(poolCollector); refused != nil {
		zap.S().Warnw("failed to register redis pool metrics collector", "error", refused)
		poolCollector = nil
	}

	return nil
}

// New builds a standalone client from cfg without installing it as the
// process-wide handle. Init builds its handle with it, and a caller needing a
// connection of its own — one pointed at another database, say — can too.
// Every command the client runs is recorded under
// db_client_operation_duration_seconds (see durationHook).
//
// A command waits for its connection no longer than the deadline of the
// context it is given, the way a call of database/sql or net/http does:
// go-redis leaves that off unless asked, bounding a read or a write by the
// client's own timeouts alone, which would let a server that stopped
// answering hold a request past the deadline its caller set. The client's
// timeouts still apply, whichever ends first.
func New(cfg config.Redis) (*redis.Client, error) {
	opts := &redis.Options{
		Addr:                  cfg.Addr,
		Password:              cfg.Password,
		DB:                    cfg.DB,
		ContextTimeoutEnabled: true,
	}
	if cfg.PoolSize > 0 {
		opts.PoolSize = cfg.PoolSize
	}
	if cfg.DialTimeout > 0 {
		opts.DialTimeout = cfg.DialTimeout
	}
	if cfg.ReadTimeout > 0 {
		opts.ReadTimeout = cfg.ReadTimeout
	}
	if cfg.WriteTimeout > 0 {
		opts.WriteTimeout = cfg.WriteTimeout
	}
	if cfg.MinIdleConns > 0 {
		opts.MinIdleConns = cfg.MinIdleConns
	}
	if cfg.MaxRetries > 0 {
		opts.MaxRetries = cfg.MaxRetries
	}
	if cfg.MinRetryBackoff > 0 {
		opts.MinRetryBackoff = cfg.MinRetryBackoff
	}
	if cfg.MaxRetryBackoff > 0 {
		opts.MaxRetryBackoff = cfg.MaxRetryBackoff
	}
	if cfg.TLSEnabled {
		var tlsConfig *tls.Config
		var err error
		if tlsConfig, err = tlsconfig.Build(cfg.CertFile, cfg.KeyFile, cfg.CAFile, cfg.InsecureSkipVerify); err != nil {
			return nil, errors.Wrap(err, "failed to build TLS config")
		}
		opts.TLSConfig = tlsConfig
	}

	client := redis.NewClient(opts)
	client.AddHook(newDurationHook(cfg.Addr, cfg.DB))
	return client, nil
}

// NewCluster is New for a cluster deployment, reading cfg.Addrs instead of
// the single address. Its commands are recorded with no server named, a
// cluster client being configured for several.
func NewCluster(cfg config.Redis) (*redis.ClusterClient, error) {
	opts := &redis.ClusterOptions{
		Addrs:                 cfg.Addrs,
		Password:              cfg.Password,
		ContextTimeoutEnabled: true,
	}
	if cfg.PoolSize > 0 {
		opts.PoolSize = cfg.PoolSize
	}
	if cfg.DialTimeout > 0 {
		opts.DialTimeout = cfg.DialTimeout
	}
	if cfg.ReadTimeout > 0 {
		opts.ReadTimeout = cfg.ReadTimeout
	}
	if cfg.WriteTimeout > 0 {
		opts.WriteTimeout = cfg.WriteTimeout
	}
	if cfg.MinIdleConns > 0 {
		opts.MinIdleConns = cfg.MinIdleConns
	}
	if cfg.MaxRetries > 0 {
		opts.MaxRetries = cfg.MaxRetries
	}
	if cfg.MinRetryBackoff > 0 {
		opts.MinRetryBackoff = cfg.MinRetryBackoff
	}
	if cfg.MaxRetryBackoff > 0 {
		opts.MaxRetryBackoff = cfg.MaxRetryBackoff
	}
	if cfg.TLSEnabled {
		var tlsConfig *tls.Config
		var err error
		if tlsConfig, err = tlsconfig.Build(cfg.CertFile, cfg.KeyFile, cfg.CAFile, cfg.InsecureSkipVerify); err != nil {
			return nil, errors.Wrap(err, "failed to build TLS config")
		}
		opts.TLSConfig = tlsConfig
	}

	client := redis.NewClusterClient(opts)
	client.AddHook(durationHook{duration: metrics.NewDBClientOperationDuration(dbSystemName, clusterDatabase, "", 0, 0)})
	return client, nil
}

// Client returns the initialized Redis client handle, standalone or
// cluster depending on configuration.
//
// It reports ErrDisabled whenever no handle is held, which covers a
// deployment that never enabled Redis, one whose Init failed, and a process
// past Close. Every operation in this package goes through it, so an absent
// handle is an error at the call site instead of a zero value the caller
// cannot tell from a real answer.
func Client() (redis.UniversalClient, error) {
	mu.RLock()
	defer mu.RUnlock()
	if cli == nil {
		// The sentinel is package-level, so its embedded stack is the useless
		// init-time one; capturing here instead lets the error_stack log field
		// locate the operation that ran without a handle. Every helper in this
		// package forwards this error as-is, so this is its single capture
		// point (see the error-stack contract in the database package doc).
		return nil, errors.WithStack(ErrDisabled)
	}
	return cli, nil
}

// Health reports whether the held connection still answers, which is what a
// readiness probe asks. A process holding no handle reports
// ErrDisabled, the same answer every operation gives it.
//
// A nil ctx is treated as context.Background. The round trip is bounded by
// pingTimeout regardless, so a caller whose own deadline is further out does
// not wait on a connection that is gone.
func Health(ctx context.Context) error {
	client, err := Client()
	if err != nil {
		return err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, cancel := context.WithTimeout(ctx, pingTimeout)
	defer cancel()

	if err := client.Ping(ctx).Err(); err != nil {
		return errors.Wrap(err, "redis health check failed")
	}
	return nil
}

// Close releases the connection and drops the handle, so operations that
// arrive afterwards report ErrDisabled instead of reaching a closed
// connection, and takes the connection pool off the metrics endpoint. A
// process that never connected reports no error.
func Close() error {
	mu.Lock()
	defer mu.Unlock()

	if cli == nil {
		return nil
	}
	if poolCollector != nil {
		prometheus.Unregister(poolCollector)
		poolCollector = nil
	}
	err := cli.Close()
	cli = nil
	if err != nil {
		return errors.Wrap(err, "failed to close redis client")
	}
	zap.S().Infow("successfully close redis client", "cluster_mode", config.App.Redis.ClusterMode)
	return nil
}
