package logger

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.uber.org/zap/zapcore"
)

// labelLevel labels a series of logMessages with the level its entries were
// written at, the name zap gives the level: debug, info, warn, error.
const labelLevel = "level"

// logMessages counts the entries the loggers of the process wrote, every
// stream's among them, by the level they were written at. An entry a logger
// left out, its level below the one the configuration sets, was not written
// and is not counted.
var logMessages = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_log_messages_total",
	Help: "Number of log entries written, by level.",
}, []string{labelLevel})

// logMessagesByLevel holds the series of logMessages of the levels the
// loggers write at day to day, debug to error in zap's order, so that
// counting an entry looks no series up and each of the four has its count
// from the start.
var logMessagesByLevel = func() (series [zapcore.ErrorLevel - zapcore.DebugLevel + 1]prometheus.Counter) {
	for level := zapcore.DebugLevel; level <= zapcore.ErrorLevel; level++ {
		series[level-zapcore.DebugLevel] = logMessages.WithLabelValues(level.String())
	}
	return series
}()

// countEntry counts entry in logMessages. It is the hook newLogCore registers
// on the core of every logger, and never fails.
func countEntry(entry zapcore.Entry) error {
	if entry.Level >= zapcore.DebugLevel && entry.Level <= zapcore.ErrorLevel {
		logMessagesByLevel[entry.Level-zapcore.DebugLevel].Inc()
		return nil
	}
	logMessages.WithLabelValues(entry.Level.String()).Inc()
	return nil
}
