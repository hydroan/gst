package model

import (
	"github.com/hydroan/gst/datatypes"
	. "github.com/hydroan/gst/dsl"
	"github.com/hydroan/gst/model"
)

// Audit is one row per operation the framework records, written by the
// operation log sink in module, and one per login lifecycle moment, a login
// that succeeded or failed and a logout, written by the login observer in
// module: a table with no API of its own, so its design declares Migrate and
// no action, and no route is generated for it. The job in cronjob purges the
// old rows.
//
// A row says what was done, to which record, how it ended, by whom, from
// where, and in which trace, the id the logs and the spans of the same
// request carry. A row of an operation says what the framework's event
// tells of it: the route of the action, the status and the message a failed
// operation answered with, the record as it was stored before the operation
// and as the operation left it, unless the two were left out for their size,
// and what the service serving the operation told of it beside.
type Audit struct {
	Action      string                            `json:"action"`              // the action of an operation, create or export, or the moment of a login, login_succeeded
	Route       string                            `json:"route,omitempty"`     // the route of the action, its parameters unfilled: /api/meetings/:id
	RecordID    string                            `json:"record_id,omitempty"` // the record the action was about, empty for a login, a list and an operation on a batch
	Status      int                               `json:"status,omitempty"`    // the HTTP status an operation answered with, 200 for a success
	Message     string                            `json:"message,omitempty"`   // the message a failed operation answered with
	Before      string                            `json:"before,omitempty" gorm:"type:text"`
	After       string                            `json:"after,omitempty" gorm:"type:text"`
	Truncated   bool                              `json:"truncated,omitempty"` // Before and After were left out for their size, past what an event holds
	Annotations datatypes.JSON[map[string]string] `json:"annotations"`         // what the service told of the operation beside the rest, by key
	Actor       string                            `json:"actor"`               // the user's name: the one logging in for a login, empty for an operation of an anonymous request
	ClientIP    string                            `json:"client_ip"`
	TraceID     string                            `json:"trace_id"`

	model.Base
}

func (Audit) TableName() string { return "audits" }
func (Audit) Purge() bool       { return true } // deleted for good: a log, not something anyone restores

func (Audit) Design() {
	Migrate()
}
