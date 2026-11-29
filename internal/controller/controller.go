// Package controller serves the actions of the registered routes on both
// transports: over HTTP through the handlers the router mounts (CreateHandler
// and its kind), over gRPC through the call functions the generated pb
// package runs (CreateCall and its kind). An action is one flow — the
// service hooks, the database access, the operation log — with a binding
// and an answer per transport around it.
//
// Application code registers routes through package router or the generated
// code and services through package service. Keeping controller internal
// keeps projects from depending on the handlers or the calls directly, or
// from touching the audit state the package owns.
package controller

import (
	"sync"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/audit"
)

// TODO: Record failed operations.

var (
	// auditLog records the operation log of the flows.
	auditLog *audit.Recorder

	// initMu guards initialized, which records that Init built auditLog.
	initMu      sync.Mutex
	initialized bool
)

// Init builds the recorder of the operation log, from config.App.Audit and
// the sink registered for it, once: a later call leaves it as it is. Taking
// the sink closes its registration. Init fails when the audit is enabled and
// no sink is registered.
func Init() error {
	initMu.Lock()
	defer initMu.Unlock()

	if initialized {
		return nil
	}

	recorder, err := audit.New(&config.App.Audit, audit.CloseRegistration())
	if err != nil {
		return err
	}
	auditLog = recorder

	initialized = true

	return nil
}
