package config

import (
	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/internal/gst"
	"github.com/spf13/viper"
)

const (
	AUDIT_ENABLED            = "AUDIT_ENABLED"
	AUDIT_EXCLUDE_OPERATIONS = "AUDIT_EXCLUDE_OPERATIONS"
)

// Audit configures the operation log: whether the framework records what its
// handlers did, and which operations it leaves out. An operation is handed
// to the registered sink in the request that performed it, before the
// request answers; one the sink fails to store is counted and logged, and
// the request answers all the same. An enabled audit needs that sink: a
// process with none registered fails to start.
type Audit struct {
	Enabled           bool            `json:"enabled" mapstructure:"enabled" ini:"enabled" yaml:"enabled"`
	ExcludeOperations []gst.Operation `json:"exclude_operations" mapstructure:"exclude_operations" ini:"exclude_operations" yaml:"exclude_operations"`
}

func (*Audit) setDefaults(v *viper.Viper) {
	v.SetDefault("audit.enabled", false)
	// Reads are left out by default: they are the bulk of the traffic, and an
	// entry per read would cost a write per read.
	v.SetDefault("audit.exclude_operations", []gst.Operation{gst.OperationList, gst.OperationGet})
}

// auditOperations are the operations exclude_operations admits: every
// operation the framework has a name for, the ones no flow records among
// them.
var auditOperations = []gst.Operation{
	gst.OperationCreate, gst.OperationDelete, gst.OperationUpdate, gst.OperationPatch,
	gst.OperationList, gst.OperationGet, gst.OperationExport, gst.OperationImport,
	gst.OperationCreateMany, gst.OperationDeleteMany, gst.OperationUpdateMany, gst.OperationPatchMany,
}

// validate holds exclude_operations to the operations there are, once the
// section is decoded: an entry that is none of them would exclude nothing
// and say nothing. An entry that is one is kept as the framework writes it,
// whatever its letter case.
func (a *Audit) validate() error {
	for i, written := range a.ExcludeOperations {
		operation, err := oneOf([]byte(written), auditOperations...)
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
