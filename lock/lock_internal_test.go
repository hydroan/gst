package lock

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/database"
	gstmysql "github.com/hydroan/gst/database/mysql"
	gstpostgres "github.com/hydroan/gst/database/postgres"
	gstsqlite "github.com/hydroan/gst/database/sqlite"
	"github.com/hydroan/gst/internal/dbruntime"
	"github.com/hydroan/gst/internal/execctx"
	"github.com/hydroan/gst/internal/lease"
	"github.com/hydroan/gst/internal/lifecycle"
	"github.com/hydroan/gst/internal/logger"
	"github.com/hydroan/gst/internal/model"
	"github.com/hydroan/gst/internal/testutil"
	"github.com/hydroan/gst/internal/testutil/testcontainer"
	"github.com/prometheus/client_golang/prometheus"
	prometheustest "github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

// TestMain gives the suite a primary database — the dialect under test, so
// the Makefile test target runs the scenarios on every dialect the lease
// engine reads a clock from — prepared the way bootstrap's first phase would,
// without the lifecycle: the locks under test are checked by the tests
// themselves.
func TestMain(m *testing.M) {
	os.Exit(run(m))
}

// run holds the body of TestMain so that the deferred release still happens:
// the os.Exit in TestMain would skip it.
func run(m *testing.M) int {
	release, _, err := testcontainer.SetupDatabase(testutil.DatabaseUnderTest())
	if err != nil {
		panic(err)
	}
	defer func() { _ = release() }()

	logger.Gorm = gormlogger.Discard
	// A write through the database chain logs its outcome; the fallback
	// drops the entry in a process that never initialized the loggers.
	logger.Database = logger.Fallback("database")
	if err := config.Init(); err != nil {
		panic(err)
	}
	// Registered before the database opens, so its table is created with the
	// lease table.
	model.Register[*hookedRecord]()
	if err := errors.Join(gstsqlite.Init(), gstmysql.Init(), gstpostgres.Init()); err != nil {
		panic(err)
	}
	if err := dbruntime.EnsureTables(model.CloseRegistration()); err != nil {
		panic(err)
	}
	return m.Run()
}

// TestTryRunRunsTheWorkUnderTheLock proves the ordinary try: the work runs
// under the lease — its term readable from the context, the caller's
// identity kept — and the name is free again the moment the work returns.
// The try is counted in gst_lock_tries_total as one whose work ran, and a
// try whose claim the database did not answer as one that failed.
func TestTryRunRunsTheWorkUnderTheLock(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	l := New("sample-work")

	ctx := execctx.WithTraceID(context.Background(), "trace-lock")
	var seen tryObservation
	require.NoError(t, l.TryRun(ctx, func(ctx context.Context) error {
		term, leased := lease.TermFromContext(ctx)
		seen = tryObservation{ran: true, term: term, leased: leased, identity: execctx.FromContext(ctx)}
		return nil
	}))

	require.True(t, seen.ran)
	require.True(t, seen.leased, "the work runs under its lease")
	require.EqualValues(t, 1, seen.term)
	require.Equal(t, "trace-lock", seen.identity.TraceID, "the work keeps the caller's identity")
	require.InDelta(t, 1, tries("sample-work", outcomeRan), 0)

	h, claimed, err := lease.Claim(context.Background(), "lock:sample-work")
	require.NoError(t, err)
	require.True(t, claimed, "the name must be free the moment the work returned")
	require.NoError(t, h.Release(context.Background()))

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	require.ErrorIs(t, l.TryRun(canceled, noopWork), context.Canceled)
	require.InDelta(t, 1, tries("sample-work", outcomeFailed), 0)
	require.InDelta(t, 1, tries("sample-work", outcomeRan), 0)

	problems, err := prometheustest.CollectAndLint(triesTotal)
	require.NoError(t, err)
	require.Empty(t, problems, "the metric is named and described the way Prometheus asks")
}

// TestTryRunRefusesAHeldLock proves the try never waits: while the work runs
// under the lock, another try is refused at once with ErrHeld, and once the
// work has returned the next try runs. The refused try is counted as one
// that found the lock held, and the two whose work ran as that.
func TestTryRunRefusesAHeldLock(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	l := New("held-work")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- l.TryRun(context.Background(), func(context.Context) error {
			entered <- struct{}{}
			<-release
			return nil
		})
	}()
	awaitSignal(t, entered, "the work")

	begin := time.Now()
	require.ErrorIs(t, l.TryRun(context.Background(), noopWork), ErrHeld)
	require.Less(t, time.Since(begin), time.Second, "a held lock must be refused at once")
	require.InDelta(t, 1, tries("held-work", outcomeHeld), 0)
	require.InDelta(t, 0, tries("held-work", outcomeRan), 0, "the work under the lock has not returned yet")

	close(release)
	require.NoError(t, awaitError(t, first))
	require.NoError(t, l.TryRun(context.Background(), noopWork), "the next try runs once the work has returned")
	require.InDelta(t, 2, tries("held-work", outcomeRan), 0)
}

// TestTryRunRefusesAnOpenTransaction proves a try made inside an open
// database transaction — a transaction closure on the default database or on
// any other instance, or a model hook, which runs in the transaction its
// write opens — is refused with ErrInTransaction before it claims anything:
// the lock would be given back when the work returns, before the transaction
// carrying the work's writes commits. The same try made outside the
// transaction then runs as the name's first claim.
func TestTryRunRefusesAnOpenTransaction(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	l := New("transactional-work")

	other, err := gstsqlite.New(config.Sqlite{Path: filepath.Join(t.TempDir(), "other.db")})
	require.NoError(t, err)
	t.Cleanup(func() {
		pool, err := other.DB()
		require.NoError(t, err)
		require.NoError(t, pool.Close())
	})

	transactions := []struct {
		name string
		// run makes the try inside the transaction under test.
		run func(ctx context.Context, try func(ctx context.Context) error) error
	}{
		{name: "in a transaction on the default database", run: database.Transaction},
		{name: "in a transaction on another instance", run: func(ctx context.Context, try func(ctx context.Context) error) error {
			return database.TransactionOn(ctx, other, try)
		}},
		{name: "in a model hook", run: func(ctx context.Context, try func(ctx context.Context) error) error {
			return database.Database[*hookedRecord](ctx).Create(&hookedRecord{Name: "sample", afterCreate: try})
		}},
	}
	for _, transaction := range transactions {
		t.Run(transaction.name, func(t *testing.T) {
			// A try that reached the database from inside a transaction on
			// SQLite's single connection would wait for that connection; the
			// deadline turns the wait into a failure instead of a hang.
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			ran := false
			err := transaction.run(ctx, func(ctx context.Context) error {
				return l.TryRun(ctx, func(context.Context) error {
					ran = true
					return nil
				})
			})
			require.ErrorIs(t, err, ErrInTransaction)
			require.ErrorContains(t, err, `lock "transactional-work"`)
			require.False(t, ran, "a refused try must not run the work")
		})
	}

	var term uint64
	require.NoError(t, l.TryRun(context.Background(), func(ctx context.Context) error {
		term, _ = lease.TermFromContext(ctx)
		return nil
	}))
	require.EqualValues(t, 1, term, "the refused tries must not have claimed the name")
	for _, outcome := range []string{outcomeHeld, outcomeLost, outcomeFailed} {
		require.InDelta(t, 0, tries("transactional-work", outcome), 0, "a try refused inside a transaction is not counted")
	}
	require.InDelta(t, 1, tries("transactional-work", outcomeRan), 0)
}

// TestTryRunRunsAfterTheTransactionCommits proves the order the refusal asks
// for works when the lock follows a transaction: a try registered to run
// once the transaction commits receives the context from before it opened,
// so it takes the lock and runs the work.
func TestTryRunRunsAfterTheTransactionCommits(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	l := New("after-commit-work")

	ran := false
	require.NoError(t, database.Transaction(context.Background(), func(ctx context.Context) error {
		return database.AfterCommit(ctx, func(ctx context.Context) error {
			return l.TryRun(ctx, func(context.Context) error {
				ran = true
				return nil
			})
		})
	}))
	require.True(t, ran, "a try after the commit must run the work")
}

// TestTryRunReturnsTheWorkErrorAndRecoversAPanic proves the work's outcome
// is the try's — its error as is, a panic as an error carrying its stack —
// and that a panic is counted with the panics the framework recovered from
// and logged with the stack of the line that panicked.
func TestTryRunReturnsTheWorkErrorAndRecoversAPanic(t *testing.T) {
	dir := withLockLoggerConfig(t)
	resetLockState(t)
	l := New("failing-work")
	mu.Lock()
	log = logger.New("lock.log")
	mu.Unlock()
	recovered := func() float64 {
		n, _ := gathered(t, "gst_panics_recovered_total", map[string]string{"kind": "lock"})
		return n
	}

	require.ErrorContains(t, l.TryRun(context.Background(), func(context.Context) error { return errors.New("sample failure") }), "sample failure")
	before := recovered()
	err := l.TryRun(context.Background(), func(context.Context) error { panic("sample panic") })
	require.ErrorContains(t, err, "sample panic")
	require.Contains(t, fmt.Sprintf("%+v", err), "lock_internal_test.go", "the error must carry the stack of the panic site")
	require.InDelta(t, before+1, recovered(), 0, "the panic counts under the work run under a lock")
	logger.Clean()
	entry := readLogEntry(t, filepath.Join(dir, "lock.log"), "lock work panicked")
	require.Equal(t, "failing-work", entry["name"])
	require.Contains(t, entry["error"], "sample panic")
	require.Contains(t, entry["error_stack"], "lock_internal_test.go", "the stack must locate the line that panicked")
}

// TestTryRunReportsLostEvenWhenTheWorkSucceeded proves a try ends with its
// lease: once another holder has taken the name — the lease ended behind the
// work's back — the work's context ends with ErrLost as the cause, and the
// try reports ErrLost even though the work returned nothing, since another
// holder may have started the same work since. The try is counted as one
// that lost its lease and not as one whose work ran, and the lease as one
// lost.
func TestTryRunReportsLostEvenWhenTheWorkSucceeded(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	withFastLease(t)
	l := New("lost-work")

	entered := make(chan struct{}, 1)
	causes := make(chan error, 1)
	tried := make(chan error, 1)
	go func() {
		tried <- l.TryRun(context.Background(), func(ctx context.Context) error {
			entered <- struct{}{}
			<-ctx.Done()
			causes <- context.Cause(ctx)
			return nil
		})
	}()
	awaitSignal(t, entered, "the work")

	takeOver(t, "lock:lost-work")
	require.ErrorIs(t, awaitError(t, causes), lease.ErrLost)
	require.ErrorIs(t, awaitError(t, tried), ErrLost, "work cut short by a lost lease is reported lost, whatever it returned")
	require.InDelta(t, 1, tries("lost-work", outcomeLost), 0)
	require.InDelta(t, 0, tries("lost-work", outcomeRan), 0)
	lost, found := gathered(t, "gst_lease_lost_total", map[string]string{"name": "lock:lost-work"})
	require.True(t, found)
	require.InDelta(t, 1, lost, 0)
}

// TestDeclarationErrorsFailStartup proves a declaration that cannot be
// honored is neither dropped nor panicked on at declaration time, but
// reported by start, all of them at once, so the process fails at startup.
func TestDeclarationErrorsFailStartup(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)

	New("  ")
	New("twice-work")
	New("twice-work")
	// The lease table holds 191 characters, "lock:" included.
	New(strings.Repeat("n", 187))

	err := start(context.Background())
	require.ErrorContains(t, err, "lock: declared lock has no name")
	require.ErrorContains(t, err, `lock "twice-work": declared twice`)
	require.ErrorContains(t, err, "longer than the 191 the name column holds")
	require.False(t, started, "a failed start must not mark the locks checked")
}

// TestNewAfterStartPanics proves a declaration the start could no longer
// check fails fast instead of being silently accepted.
func TestNewAfterStartPanics(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)

	require.NoError(t, start(context.Background()))
	require.PanicsWithValue(t,
		`lock: "late-work" declared after the locks were checked; declare locks in package variables`,
		func() { New("late-work") })
}

// TestStartRefusesAClickhousePrimary proves a deployment that cannot
// coordinate fails at startup instead of running the work everywhere: on a
// ClickHouse primary database a declared lock fails the start, while a
// process declaring none starts anywhere.
func TestStartRefusesAClickhousePrimary(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	require.NoError(t, startOnClickhouse(), "a process declaring no lock needs no lease")

	resetLockState(t)
	New("clustered-work")
	err := startOnClickhouse()
	require.ErrorIs(t, err, lease.ErrUnsupportedDatabase)
	require.ErrorContains(t, err, `lock "clustered-work" runs its work once at a time across the deployment`)
}

// TestLocksAreALifecycleComponent proves importing the package is what
// enables locks: init registered them as a lifecycle component whose Start
// and logger binding are this package's, so bootstrap checks the
// declarations once the tables are ready and hands the package the dedicated
// lock.log, and every lock declared is on the metrics endpoint from then on,
// its tries counted at zero. The component is driven directly — a lifecycle
// stage starts once per process, which would make the test unrepeatable.
func TestLocksAreALifecycleComponent(t *testing.T) {
	dir := withLockLoggerConfig(t)
	resetLockState(t)

	var component lifecycle.Component
	for _, c := range lifecycle.Components(lifecycle.StageComponent) {
		if c.Name == "lock" {
			component = c
		}
	}
	require.NotNil(t, component.Start, "the locks must register themselves as a lifecycle component")
	require.NotNil(t, component.SetLogger, "the package must take the dedicated logger the lifecycle binds")
	require.Nil(t, component.Stop, "a lock holds nothing between tries, so there is nothing to stop")

	New("component-work")
	component.SetLogger(logger.New("bound_lock.log"))
	require.NoError(t, component.Start(context.Background()))
	require.True(t, started, "the locks must have been checked through the component")
	for _, outcome := range []string{outcomeRan, outcomeHeld, outcomeLost, outcomeFailed} {
		tried, found := gathered(t, "gst_lock_tries_total", map[string]string{labelName: "component-work", labelOutcome: outcome})
		require.True(t, found, "a declared lock has its count of tries that ended %s from the start", outcome)
		require.InDelta(t, 0, tried, 0)
	}

	logger.Clean()
	entry := readLogEntry(t, filepath.Join(dir, "bound_lock.log"), "declared lock")
	require.Equal(t, "component-work", entry["name"])
	require.NoFileExists(t, filepath.Join(dir, "lock.log"), "the bound logger replaces the package's own")
}

// TestWorkThatIgnoresTheLossFailsTheProcess proves the last line behind the
// lease reaches a lock's work too: work still running once its lease is lost
// and the grace has passed would run beside the new holder's, so the process
// is failed. The failure is recorded instead of tripping the process-wide
// one, which is one-way and would keep the test from running twice.
func TestWorkThatIgnoresTheLossFailsTheProcess(t *testing.T) {
	withLockLoggerConfig(t)
	resetLockState(t)
	withFastLease(t)
	failures := withRecordedFailures(t)
	l := New("stubborn-work")

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	tried := make(chan error, 1)
	go func() {
		tried <- l.TryRun(context.Background(), func(context.Context) error {
			entered <- struct{}{}
			<-release
			return nil
		})
	}()
	awaitSignal(t, entered, "the work")

	takeOver(t, "lock:stubborn-work")
	select {
	case err := <-failures:
		require.ErrorContains(t, err, `lease "lock:stubborn-work" was lost`)
	case <-time.After(5 * time.Second):
		t.Fatal("work ignoring the loss must fail the process")
	}
	close(release)
	require.ErrorIs(t, awaitError(t, tried), ErrLost)
}

// tryObservation is what the work saw on its context.
type tryObservation struct {
	ran      bool
	term     uint64
	leased   bool
	identity execctx.Identity
}

// hookedRecord is a model whose CreateAfter hook calls afterCreate, inside
// the transaction the write opens for its hooks.
type hookedRecord struct {
	Name string `gorm:"size:191"`

	// afterCreate is what the hook runs; unexported, so it is no column.
	afterCreate func(ctx context.Context) error

	model.Base
}

func (*hookedRecord) TableName() string { return "lock_hooked_records" }
func (*hookedRecord) Purge() bool       { return true }

func (r *hookedRecord) CreateAfter(ctx context.Context) error {
	return r.afterCreate(ctx)
}

// clickhouseDialector stands in for a ClickHouse primary database: only its
// name is ever read, by the lease engine deciding whether it can run.
type clickhouseDialector struct {
	gorm.Dialector
}

func (clickhouseDialector) Name() string { return "clickhouse" }

// startOnClickhouse checks the locks on a ClickHouse primary database — a
// connection handle that only names its dialect — and puts the suite's
// database back.
func startOnClickhouse() error {
	original := dbruntime.DB
	dbruntime.DB = &gorm.DB{Config: &gorm.Config{Dialector: clickhouseDialector{}}}
	defer func() { dbruntime.DB = original }()
	return start(context.Background())
}

// noopWork is work that returns at once, for tests about the try rather than
// the work.
func noopWork(context.Context) error {
	return nil
}

// takeOver acts as another holder taking the name: the lease is ended in the
// table behind the holder's back and claimed anew. The claim is released once
// the test ends.
func takeOver(t *testing.T, name string) {
	t.Helper()

	require.NoError(t, dbruntime.DB.Exec("UPDATE gst_leases SET expires_at_ms = 0 WHERE name = ?", name).Error)
	h, claimed, err := lease.Claim(context.Background(), name)
	require.NoError(t, err)
	require.True(t, claimed)
	t.Cleanup(func() { _ = h.Release(context.Background()) })
}

// awaitError receives the next error from errs, failing the test when none
// comes in time.
func awaitError(t *testing.T, errs <-chan error) error {
	t.Helper()

	select {
	case err := <-errs:
		return err
	case <-time.After(5 * time.Second):
		t.Fatal("the try did not end")
		return nil
	}
}

// awaitSignal waits for one signal on ch, failing the test when none comes
// in time.
func awaitSignal(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()

	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not run", what)
	}
}

// withFastLease shrinks the lease protocol's timings so a loss and the grace
// after it play out in milliseconds, and restores them afterwards.
func withFastLease(t *testing.T) {
	t.Helper()

	t.Cleanup(lease.SetTimings(300*time.Millisecond, 50*time.Millisecond, 150*time.Millisecond, 100*time.Millisecond))
}

// withRecordedFailures records the process failures the lease engine reports
// instead of ending the test process, and restores the real one afterwards.
func withRecordedFailures(t *testing.T) <-chan error {
	t.Helper()

	failures := make(chan error, 4)
	t.Cleanup(lease.SetFail(func(err error) { failures <- err }))
	return failures
}

// withLockLoggerConfig points config.App at a scratch logger setup so the
// loggers built during the test write under a temporary directory.
func withLockLoggerConfig(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	// The streams hold their entries back for up to a second and a file sink
	// recreates its directory on a write that lands after the removal, so the
	// writers stop before the directory goes: the cleanups run last to first.
	t.Cleanup(logger.Clean)
	original := config.App
	config.App = new(config.Config)
	config.App.Logger.Dir = dir
	config.App.Logger.Level = "info"
	config.App.Logger.Format = "json"

	t.Cleanup(func() { config.App = original })
	return dir
}

// resetLockState rewinds the package-level state and empties the lease
// table, so each test declares its locks from scratch.
func resetLockState(t *testing.T) {
	t.Helper()

	mu.Lock()
	defer mu.Unlock()
	locks = nil
	errDeclare = nil
	log = nil
	started = false
	require.NoError(t, dbruntime.DB.Exec("DELETE FROM gst_leases").Error)
}

// readLogEntry returns the first JSON entry of the log file whose msg field
// equals msg, failing the test when the file has none.
func readLogEntry(t *testing.T, path, msg string) map[string]any {
	t.Helper()

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		entry := make(map[string]any)
		require.NoError(t, json.Unmarshal([]byte(line), &entry), "log line must be JSON: %s", line)
		if entry["msg"] == msg {
			return entry
		}
	}
	require.Failf(t, "missing log entry", "no entry with msg %q in %s", msg, path)
	return nil
}

// tries returns how many tries at the lock named name the metric holds as
// ended in outcome.
func tries(name, outcome string) float64 {
	return prometheustest.ToFloat64(triesTotal.WithLabelValues(name, outcome))
}

// gathered returns the value of the series of metric that carries labels, as
// the default registry serves it — a counter's count, a gauge's value, the
// number of observations of a histogram — and whether there is such a series.
func gathered(t *testing.T, metric string, labels map[string]string) (float64, bool) {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != metric {
			continue
		}
	series:
		for _, series := range family.GetMetric() {
			carried := map[string]string{}
			for _, label := range series.GetLabel() {
				carried[label.GetName()] = label.GetValue()
			}
			for name, value := range labels {
				if carried[name] != value {
					continue series
				}
			}
			return series.GetCounter().GetValue() + series.GetGauge().GetValue() + float64(series.GetHistogram().GetSampleCount()), true
		}
	}
	return 0, false
}
