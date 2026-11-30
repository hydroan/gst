package model

import (
	. "github.com/hydroan/gst/dsl"
	"github.com/hydroan/gst/model"
)

// Audit is one row per ticket filed, written by the service that files it,
// one per login lifecycle moment, a login that succeeded or failed and a
// logout, written by the login observer in module, and one per operation
// the framework records, written by the operation log sink in module: a
// table with no API of its own, so its design declares Migrate and no
// action, and no route is generated for it. The job in cronjob purges the
// old rows.
//
// A row says what was done, to which record, by whom, from where, and in
// which trace, the id the logs and the spans of the same request carry.
type Audit struct {
	Action   string `json:"action"`
	RecordID string `json:"record_id,omitempty"` // the record the action was about, empty for a login, a read and an operation on a batch
	Actor    string `json:"actor"`               // the user's name: the one logging in for a login, empty for an operation of an anonymous request
	ClientIP string `json:"client_ip"`
	TraceID  string `json:"trace_id"`

	model.Base
}

func (Audit) TableName() string { return "audits" }
func (Audit) Purge() bool       { return true } // deleted for good: a log, not something anyone restores

func (Audit) Design() {
	Migrate()
}
