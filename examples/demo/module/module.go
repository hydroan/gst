// Package module assembles the application's modules: the built-in iam
// module, which serves login, signup and sessions — its session check is
// mounted in middleware and interceptor, and what it reports about logins
// is written down by the observer in login_audit.go — and helloworld, the
// example of a module of a project's own. It registers the sink of the
// framework's operation log as well, operation_audit.go, which writes down
// what the framework's handlers did.
package module

import (
	"github.com/hydroan/gst/audit"
	"github.com/hydroan/gst/authn"
	"github.com/hydroan/gst/module/helloworld"
	"github.com/hydroan/gst/module/iam"
)

func init() {
	iam.Register()
	helloworld.Register()
	authn.AddLoginObserver(auditLogin)
	audit.Register(auditOperation)
}
