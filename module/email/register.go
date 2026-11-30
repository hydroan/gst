// Package email is the module of email verification, password reset by email
// and email change for IAM accounts. Register adds its routes to a project.
package email

import (
	"github.com/hydroan/gst/internal/apiaction"
	serviceemail "github.com/hydroan/gst/internal/moduleservice/email"
	"github.com/hydroan/gst/module"
)

// Register registers email verification, password reset, and email change
// routes.
//
// Routes:
//   - POST /api/iam/email/verification-request
//   - POST /api/iam/email/verification-resend
//   - POST /api/iam/email/verification-confirm
//   - POST /api/iam/email/password-reset-request
//   - POST /api/iam/email/password-reset-confirm
//   - POST /api/iam/email/change-request
//   - POST /api/iam/email/change-resend
//   - POST /api/iam/email/change-cancel
//   - POST /api/iam/email/change-confirm
func Register() {
	serviceemail.SetAccountGateway(iamAccountGateway{})

	module.Use(module.NewWrapper("/iam/email/verification-request", "id", true, &serviceemail.VerificationRequestService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/verification-resend", "id", true, &serviceemail.VerificationResendService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/verification-confirm", "id", true, &serviceemail.VerificationConfirmService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/password-reset-request", "id", true, &serviceemail.PasswordResetRequestService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/password-reset-confirm", "id", true, &serviceemail.PasswordResetConfirmService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/change-request", "id", false, &serviceemail.ChangeRequestService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/change-resend", "id", false, &serviceemail.ChangeResendService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/change-cancel", "id", true, &serviceemail.ChangeCancelService{}), module.Resource(apiaction.Create))
	module.Use(module.NewWrapper("/iam/email/change-confirm", "id", false, &serviceemail.ChangeConfirmService{}), module.Resource(apiaction.Create))
}
