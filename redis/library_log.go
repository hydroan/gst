package redis

import (
	"context"

	"github.com/hydroan/gst/internal/gst"
	"github.com/hydroan/gst/internal/logger"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

// libraryLog takes what go-redis logs on its own account, a connection it
// could not dial or one it dropped from the pool, into a log stream, as
// warnings: the command that met the fault returns its error to its caller,
// which reports it at the level of its own. Left to itself go-redis prints
// these lines to standard error in a format of its own, beside the streams
// and outside them.
//
// The stream is read on every line, so the logger the logging setup installs
// after this package has loaded receives the lines, and a process that never
// ran the setup, which leaves the stream without a logger of the setup's,
// drops them, the way the kafka and rocketmq providers do with the lines of
// their client libraries.
type libraryLog struct {
	stream *gst.Logger
}

// Printf implements the logger go-redis writes through. The entry names the
// line of go-redis that logged it, as the logger go-redis has of its own
// does: between that line and the entry stand the logger of go-redis handing
// the line on and this method, the one more frame the entry skips than an
// entry a caller writes to the stream itself.
func (l libraryLog) Printf(_ context.Context, format string, v ...any) {
	stream, ok := (*l.stream).(*logger.Logger)
	if !ok {
		return
	}
	stream.ZapLogger().WithOptions(zap.AddCallerSkip(1)).Sugar().Warnf(format, v...)
}

func init() {
	// The logger of go-redis is one for the process, whatever clients it
	// holds, so it is set once, as the package loads, to the redis stream.
	redis.SetLogger(libraryLog{stream: &logger.Redis})
}
