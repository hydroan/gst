package cronjob

import (
	"github.com/hydroan/gst/internal/metrics"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The labels of the cronjob metrics, and the values of the outcome one: how
// a round ended, which is what its log entry says of it — the job returned
// nothing, it failed, with an error of its own or a panic, or the round was
// interrupted, its lease lost or the process shutting down.
const (
	labelName    = "name"
	labelOutcome = "outcome"

	outcomeSuccess     = "success"
	outcomeFailure     = "failure"
	outcomeInterrupted = "interrupted"
)

// The cronjob metrics describe the rounds this process ran, job by job. A
// job shared across the deployment runs each instant on one replica, so the
// replicas' series of a job add up to the job: its rounds are the sum of
// theirs, and its last success the latest of theirs.
var (
	// runDuration times the rounds, by how they ended; the count of the
	// histogram is the count of the rounds. The buckets are the framework's
	// own, no convention naming any: a round takes anything from a fraction
	// of a second to an hour.
	runDuration = metrics.NewHistogramVec(prometheus.HistogramOpts{
		Name:    "gst_cronjob_run_duration_seconds",
		Help:    "Duration of the rounds of a cronjob this process ran, by how they ended.",
		Buckets: []float64{0.1, 0.5, 1, 5, 10, 30, 60, 300, 600, 1800, 3600},
	}, []string{labelName, labelOutcome})

	// lastSuccess is when a round of the job last ended in success, the
	// moment itself and not the time since, so that it is read against the
	// clock of whoever asks. A job has no such moment, and no series, until
	// a round of it succeeds in this process: a zero would read as a
	// success in 1970.
	lastSuccess = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gst_cronjob_last_success_timestamp_seconds",
		Help: "Unix time at which a round of a cronjob last ended in success in this process.",
	}, []string{labelName})

	// activeRuns is the rounds of the job in flight, one at most.
	activeRuns = promauto.NewGaugeVec(prometheus.GaugeOpts{
		Name: "gst_cronjob_active_runs",
		Help: "Number of rounds of a cronjob this process is running.",
	}, []string{labelName})

	// skippedInstants counts the instants of the job's schedule the loop
	// skipped, the ones that came while it was still busy with an earlier
	// one (see nextAfter): a job that keeps overrunning its period runs
	// less often than its schedule says, and this is by how much.
	skippedInstants = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "gst_cronjob_skipped_instants_total",
		Help: "Total instants of a cronjob's schedule this process skipped because it was still busy with an earlier one.",
	}, []string{labelName})
)
