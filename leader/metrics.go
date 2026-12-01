package leader

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// labelName labels a series with the name of the work it is of.
const labelName = "name"

// isLeader says whether this process leads the named work: 1 for as long as
// a tenure of it lasts here, from the election to the return of the work,
// and 0 otherwise. Each replica reports its own, so the replicas' values of
// a name add up to whether the work is led at all; a tenure that lost its
// lease still counts until its work has returned, the grace it is given, so
// for that long the sum may read two.
var isLeader = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "gst_leader_is_leader",
	Help: "Whether this process leads the named work: 1 while it does, 0 otherwise.",
}, []string{labelName})
