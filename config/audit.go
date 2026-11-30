package config

import (
	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/spf13/viper"
)

const (
	AUDIT_ENABLED            = "AUDIT_ENABLED"
	AUDIT_EXCLUDE_OPERATIONS = "AUDIT_EXCLUDE_OPERATIONS"
)

// Audit configures the operation log: whether the framework records the
// operations its actions run, however they end, and which actions it leaves
// out. An operation is handed to the registered sink in the request that ran
// it, once it ended; one the sink fails to store is counted and logged, and
// the request answers all the same. An enabled audit needs that sink: a
// process with none registered fails to start.
type Audit struct {
	Enabled           bool              `json:"enabled" mapstructure:"enabled" ini:"enabled" yaml:"enabled"`
	ExcludeOperations []apiaction.Phase `json:"exclude_operations" mapstructure:"exclude_operations" ini:"exclude_operations" yaml:"exclude_operations"`
}

func (*Audit) setDefaults(v *viper.Viper) {
	v.SetDefault("audit.enabled", false)
	// The reads of records are left out by default: they are the bulk of the
	// traffic, and an entry per read would cost a write per read. So is the
	// stream of server-sent events, which only reads. An export is recorded:
	// it is rare, and it takes records out of the system.
	v.SetDefault("audit.exclude_operations", []apiaction.Phase{apiaction.List, apiaction.Get, apiaction.SSE})
}

// validate holds exclude_operations to the operations the log records, the
// actions, once the section is decoded: an entry that is none of them, a hook
// phase or a word that is no phase, would exclude nothing and say nothing.
// An entry that is one is kept as the framework writes it, whatever its
// letter case.
func (a *Audit) validate() error {
	recorded := apiaction.Actions()
	for i, written := range a.ExcludeOperations {
		operation, err := oneOf([]byte(written), recorded...)
		if err == nil && operation == "" {
			err = errors.Newf("want one of the operations, got %q", written)
		}
		if err != nil {
			return errors.Wrap(err, "audit.exclude_operations")
		}
		a.ExcludeOperations[i] = operation
	}
	return nil
}
