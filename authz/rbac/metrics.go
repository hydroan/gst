package rbac

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// The labels of decisionsTotal.
const (
	labelEffect    = "effect"
	labelAllowedBy = "allowed_by"
	labelDeniedBy  = "denied_by"
)

// decisionsTotal counts the authorization decisions, labeled by outcome and
// by the explanation that outcome can carry, all of which are bounded by the
// model rather than by traffic: a decision is allowed, denied or undecidable;
// an allowed one names one of a handful of rule kinds; a denied one names
// which of the two steps behind a grant is missing. Only the label belonging
// to the effect is filled, so the two never multiply into series that cannot
// occur. Neither the tenant nor the subject is a label — those grow with the
// deployment and belong in the authz log, which carries them already.
var decisionsTotal = promauto.NewCounterVec(prometheus.CounterOpts{
	Name: "gst_authz_decisions_total",
	Help: "Total authorization decisions by outcome, granting rule kind and denial reason",
}, []string{labelEffect, labelAllowedBy, labelDeniedBy})

// policyDivergence says whether the policy set this process answers from no
// longer agrees with storage. A process in this state serves authorization
// decisions that disagree with what is stored, and looks healthy from
// everywhere else: the write it lost is already durable, the request that
// made it has returned, and comparing stored rules against the records they
// come from cannot see a disagreement that exists only in one process's
// memory.
var policyDivergence = promauto.NewGauge(prometheus.GaugeOpts{
	Name: "gst_authz_policy_diverged",
	Help: "Whether the in-memory authorization policy set no longer agrees with storage",
})
