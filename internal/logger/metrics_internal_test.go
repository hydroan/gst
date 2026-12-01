package logger

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

// TestEntriesAreCountedByTheLevelTheyAreWrittenAt pins gst_log_messages_total:
// every entry a logger writes is counted once under its level, whichever
// constructor built the logger and whatever was derived from it, an entry below
// the configured level is neither written nor counted, and each entry counted
// is written once. The four levels the loggers write at day to day have their
// counts from the start.
func TestEntriesAreCountedByTheLevelTheyAreWrittenAt(t *testing.T) {
	require.GreaterOrEqual(t, testutil.CollectAndCount(logMessages), 4, "debug, info, warn and error have their counts from the start")
	dir := t.TempDir()
	withLogWriterConfig(t, dir, "counted.log")
	t.Cleanup(stopBufferedLogWriters)
	written := func(level zapcore.Level) float64 {
		return testutil.ToFloat64(logMessages.WithLabelValues(level.String()))
	}
	debug, info, warn, failed := written(zapcore.DebugLevel), written(zapcore.InfoLevel), written(zapcore.WarnLevel), written(zapcore.ErrorLevel)

	stream := New("counted.log")
	stream.Debug("below the configured level")
	stream.Info("served")
	stream.With("sample", "s-1").Info("served a sample")
	stream.Warn("slow")
	stream.Errorz("failed", zap.Error(os.ErrDeadlineExceeded))
	access := newAccess("counted.log")
	access.Info("", zap.Int("status", 200))
	newZap("counted.log").Warn("retried")
	require.NoError(t, stream.zlog.Sync())
	require.NoError(t, access.Sync())

	require.InDelta(t, debug, written(zapcore.DebugLevel), 0)
	require.InDelta(t, info+3, written(zapcore.InfoLevel), 0)
	require.InDelta(t, warn+2, written(zapcore.WarnLevel), 0)
	require.InDelta(t, failed+1, written(zapcore.ErrorLevel), 0)

	data, err := os.ReadFile(filepath.Join(dir, "counted.log"))
	require.NoError(t, err)
	var lines int
	for scanner := bufio.NewScanner(bytes.NewReader(data)); scanner.Scan(); {
		lines++
	}
	require.Equal(t, 6, lines, "each entry counted is written once:\n%s", data)

	problems, err := testutil.CollectAndLint(logMessages)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}
