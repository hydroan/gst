// Package prometheus stands in for client_golang's prometheus package in the
// fixture: the check reads the constructors by package path and name, so the
// stand-in declares the names the fixture calls and nothing of what they do.
package prometheus

type (
	HistogramOpts struct{ Name string }
	GaugeOpts     struct{ Name string }
	Histogram     struct{}
	HistogramVec  struct{}
	GaugeVec      struct{}
	Registerer    interface{}
)

func NewHistogram(opts HistogramOpts) *Histogram                        { return &Histogram{} }
func NewHistogramVec(opts HistogramOpts, labels []string) *HistogramVec { return &HistogramVec{} }
func NewGaugeVec(opts GaugeOpts, labels []string) *GaugeVec             { return &GaugeVec{} }
