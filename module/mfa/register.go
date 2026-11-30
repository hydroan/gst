// Package mfa is the module of multi-factor authentication by TOTP: the
// routes an account binds, confirms and unbinds its authenticator with, the
// administrative routes over the authenticators of other accounts, and the
// second-factor gate of the login. Register wires them into a project.
package mfa

import (
	"github.com/hydroan/gst/authn"
	"github.com/hydroan/gst/internal/apiaction"
	"github.com/hydroan/gst/internal/model"
	modelmfa "github.com/hydroan/gst/internal/modulemodel/mfa"
	servicemfa "github.com/hydroan/gst/internal/moduleservice/mfa"
	"github.com/hydroan/gst/module"
)

// Register wires TOTP-based MFA into the application.
//
// Besides registering the routes below and the internal TOTPDevice table, it
// installs the framework IAM tenant-admin rules as the AccountAdministrator
// behind the administrative routes and installs the login second-factor gate.
// Every one of those is an explicit call below: nothing arms itself through a
// package import, so a copied module reproduces this list from project-owned
// assembly code instead of inheriting hidden initialization. No middleware is
// registered: the endpoints that accept a guessable proof bound guessing inside
// their services, on a budget every replica shares.
//
// Routes:
//   - POST   /api/mfa/totp/bind
//   - POST   /api/mfa/totp/confirm
//   - GET    /api/mfa/totp/status
//   - POST   /api/mfa/totp/unbind
//   - GET    /api/mfa/admin/users/:id/totp
//   - DELETE /api/mfa/admin/users/:id/totp
func Register() {
	servicemfa.SetAccountAdministrator(iamAccountAdministrator{})
	authn.SetLoginSecondFactorVerifier(servicemfa.LoginSecondFactorVerifier)
	model.Register[*modelmfa.TOTPDevice]()

	module.Use(module.NewWrapper("mfa/totp/bind", "id", false, &servicemfa.TOTPBindService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("mfa/totp/confirm", "id", false, &servicemfa.TOTPConfirmService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("mfa/totp/status", "id", false, &servicemfa.TOTPStatusService{}), module.Resource(apiaction.List))
	module.Use(module.NewWrapper("mfa/totp/unbind", "id", false, &servicemfa.TOTPUnbindService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("mfa/admin/users/:id/totp", "id", false, &servicemfa.AdminTOTPStatusService{}), module.Exact(apiaction.Get))
	module.Use(module.NewWrapper("mfa/admin/users/:id/totp", "id", false, &servicemfa.AdminTOTPResetService{}), module.Exact(apiaction.Delete))
}
