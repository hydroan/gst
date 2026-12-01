package lease

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// lostTotal counts the leases this process held and lost: no renewal
// succeeded in time, or the lease was found taken (see Hold). The name is
// the lease's own, the kind of holder before the name it registered, as in
// cron:name, leader:name and lock:name. A lease lost cuts the work under it
// short, and ends the process when the work will not stop (see Run), so the
// count is what an alert watches. The series of a lease exists, at zero,
// from the first time the process holds it.
var lostTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_lease_lost_total",
	Help: "Total leases this process held and lost before giving them back.",
}, []string{"name"})
