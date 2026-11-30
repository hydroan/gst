package router

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
)

// init registers the metric of the build — go_build_info, the module the
// binary was built from and its version — on the default Prometheus
// registry, the one the metrics endpoint serves (see Init). The registry
// carries the metrics of the Go runtime and of the process on its own, and
// each package of the framework registers there the metrics of what it does.
func init() {
	prometheus.MustRegister(collectors.NewBuildInfoCollector())
}
