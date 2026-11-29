// Package logmgmt is the module of login logs and operation logs: the two
// models and the routes that read them. Register adds them to a project.
package logmgmt

import (
	"context"
	"os"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/authn"
	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/cronjob"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/audit"
	servicelogmgmt "github.com/hydroan/gst/internal/moduleservice/logmgmt"
	"github.com/hydroan/gst/internal/router"
	"github.com/hydroan/gst/module"
)

// Register registers two modules: LoginLog and OperationLog.
//
// Models:
//   - LoginLog
//   - OperationLog
//
// Routes:
//   - GET /api/log/loginlog
//   - GET /api/log/loginlog/:id
//   - GET /api/log/operationlog
//   - GET /api/log/operationlog/:id
//
// Cronjob:
//   - logmgmt_cleanup trims operationlog and loginlog hourly.
//
// Login rows come from the authn login observer added below, and operation
// rows from the audit sink registered below. Both are explicit calls, like
// every other wiring here: nothing arms itself through a package import, so
// a copied module reproduces this list from project-owned assembly code
// instead of inheriting hidden initialization.
//
// Whether operations are recorded at all stays a deployment decision: the
// module requires AUDIT_ENABLED=true (or the audit.enabled config key) and
// fails startup when it is missing, instead of silently flipping the
// configuration on behalf of the deployment.
func Register() {
	authn.AddLoginObserver(servicelogmgmt.RecordLoginEvent)
	audit.Register(servicelogmgmt.RecordOperation)

	// The check runs on the routes-ready hook: it fires once the
	// configuration is loaded and every route is registered, the earliest
	// point where both are visible.
	router.OnRoutesReady(func(context.Context, map[string][]string) error {
		return requireAuditEnabled()
	})

	module.Use[*LoginLog,
		*LoginLog,
		*LoginLog](
		&LoginLogModule{},
		module.CRUD(
			apiaction.List,
			apiaction.Get,
		),
	)

	module.Use[
		*OperationLog,
		*OperationLog,
		*OperationLog](
		&OperationLogModule{},
		module.CRUD(
			apiaction.List,
			apiaction.Get,
		),
	)

	cronjob.Register(servicelogmgmt.Cleanup, cleanupSchedule(), "logmgmt_cleanup")
}

// cleanupSchedule resolves the cleanup cron expression. Registration happens
// at package initialization, before configuration files are loaded, so the
// schedule is read from the environment key only; the retention itself is
// ordinary configuration read at execution time.
func cleanupSchedule() string {
	if expr := os.Getenv(config.LOGMGMT_CLEANUP_CRON); expr != "" {
		return expr
	}
	return "0 0 * * * *" // hourly
}

// requireAuditEnabled fails startup when the logmgmt module is registered
// without the audit pipeline it depends on: a silently empty operation log
// would look like "no operations happened".
func requireAuditEnabled() error {
	if config.App.Audit.Enabled {
		return nil
	}
	return errors.Newf("module logmgmt requires the audit pipeline: set %s=true or the audit.enabled config key", config.AUDIT_ENABLED)
}
