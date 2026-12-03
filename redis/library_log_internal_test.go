package redis

import (
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// TestGoRedisWritesItsOwnLinesToTheRedisStream pins that the adapter is the
// logger go-redis writes through, on the redis stream: a client that cannot
// dial its server leaves the line of its connection pool there, where
// go-redis left to itself prints it to standard error; the line is a
// warning, in the words go-redis gave it, and the entry names the line of
// go-redis that logged it, not the adapter that handed it on.
func TestGoRedisWritesItsOwnLinesToTheRedisStream(t *testing.T) {
	// A stream of the logging setup's kind the test can read back: one
	// deriving from the global logger, with the global logger observed.
	core, entries := observer.New(zapcore.InfoLevel)
	t.Cleanup(zap.ReplaceGlobals(zap.New(core, zap.AddCaller())))
	original := logger.Redis
	logger.Redis = logger.Fallback("redis")
	t.Cleanup(func() { logger.Redis = original })
	// An address nothing listens on: the port of a listener just closed.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	unreachable := listener.Addr().String()
	require.NoError(t, listener.Close())
	client, err := New(config.Redis{Addr: unreachable})
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Close() })

	require.Error(t, client.Ping(t.Context()).Err())

	var line observer.LoggedEntry
	require.Eventually(t, func() bool {
		for _, entry := range entries.All() {
			if strings.HasPrefix(entry.Message, "redis: connection pool: failed to dial") {
				line = entry
				return true
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond)
	require.Equal(t, zapcore.WarnLevel, line.Level)
	require.Equal(t, "pool.go", filepath.Base(line.Caller.File))
	require.Contains(t, line.Caller.File, "go-redis")
}

// TestLibraryLinesWithoutTheLoggingSetupAreDropped pins that the adapter
// drops a line while the stream is unset, in a process that never ran the
// logging setup, instead of failing on it.
func TestLibraryLinesWithoutTheLoggingSetupAreDropped(t *testing.T) {
	adapter := libraryLog{stream: new(gst.Logger)}

	require.NotPanics(t, func() { adapter.Printf(t.Context(), "sample") })
}
