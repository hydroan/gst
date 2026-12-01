package lock

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The labels of triesTotal, and the values of the outcome one: how a try at
// the lock ended. The work ran under the lock, whatever the work itself
// returned; the lock was held elsewhere; the lease behind the lock was lost
// while the work ran; or the claim failed, the database not answering it.
const (
	labelName    = "name"
	labelOutcome = "outcome"

	outcomeRan    = "ran"
	outcomeHeld   = "held"
	outcomeLost   = "lost"
	outcomeFailed = "failed"
)

// triesTotal counts the tries at each lock by how they ended (see TryRun). A
// try that found the lock held returns an error to its caller and leaves no
// other trace, so the count is what tells that a lock is contended, and how
// often the work under it is cut short. A try refused for being made inside
// an open transaction is a defect of the caller and is not counted.
var triesTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_lock_tries_total",
	Help: "Total tries to run work under a lock, by how they ended.",
}, []string{labelName, labelOutcome})
