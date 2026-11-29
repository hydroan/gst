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
type Audit struct {
	Action   string `json:"action"`
	TicketID string `json:"ticket_id,omitempty"` // set for a ticket filed, empty for every other row
	Actor    string `json:"actor"`

	model.Base
}

func (Audit) TableName() string { return "audits" }
func (Audit) Purge() bool       { return true } // deleted for good: a log, not something anyone restores

func (Audit) Design() {
	Migrate()
}
