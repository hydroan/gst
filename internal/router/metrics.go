package router

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// buildInfo describes the build the process runs, gst_build_info: a metric
// that is always 1, labeled with the version, the revision and the branch
// the application was built from, with the version of Go, the system and the
// architecture it was built for, and with its build tags, commas between
// them. The labels are the ones client_golang's version collector gives the
// <program>_build_info of a program. The series is the framework's own
// because that collector reads the package variables of
// prometheus/common/version, which a build sets through the linker, where
// the build of an application here is the one its configuration describes
// (see config.AppInfo): Init writes the series once the configuration is
// read.
var buildInfo = promauto.NewGaugeVec(prometheus.GaugeOpts{
	Name: "gst_build_info",
	Help: "A metric with a constant '1' value labeled by the version, revision and branch the application was built from, the goversion, goos and goarch it was built with, and its build tags.",
}, []string{"version", "revision", "branch", "goversion", "goos", "goarch", "tags"})

// init registers the metric of the module the binary was built from —
// go_build_info, its path and its version — on the default Prometheus
// registry, the one the metrics endpoint serves (see Init). The registry
// carries the metrics of the Go runtime and of the process on its own, and
// each package of the framework registers there the metrics of what it does.
func init() {
	prometheus.MustRegister(collectors.NewBuildInfoCollector())
}
