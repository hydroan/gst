package controller

import (
	"testing"

	"github.com/hydroan/gst/config"
	"github.com/stretchr/testify/require"
)

// TestInitRefusesAnEnabledAuditWithoutASink pins the start the controller
// refuses: with the audit switched on and no sink registered — no test of
// this package registers one — no operation would be recorded, so Init fails
// rather than leave every request to report it, and builds no recorder.
func TestInitRefusesAnEnabledAuditWithoutASink(t *testing.T) {
	initMu.Lock()
	wasInitialized, previous := initialized, auditLog
	initialized = false
	initMu.Unlock()
	wasEnabled := config.App.Audit.Enabled
	config.App.Audit.Enabled = true
	t.Cleanup(func() {
		config.App.Audit.Enabled = wasEnabled
		initMu.Lock()
		initialized, auditLog = wasInitialized, previous
		initMu.Unlock()
	})

	require.ErrorContains(t, Init(), "the audit is enabled and no sink is registered")
	require.Same(t, previous, auditLog, "a refused start leaves the recorder as it was")
}
