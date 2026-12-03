package serviceemail

import (
	"net/http"
	"strings"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst"
	modelemail "github.com/hydroan/gst/internal/modulemodel/email"
	"github.com/hydroan/gst/service"
	"go.uber.org/zap"
)

// PasswordResetConfirmService handles the token confirmation step that
// finalizes the email-driven password reset flow.
type PasswordResetConfirmService struct {
	service.Base[*modelemail.PasswordResetConfirm, *modelemail.PasswordResetConfirmReq, *modelemail.PasswordResetConfirmRsp]
}

// Create completes the password reset flow: it reads the flow the one-time
// token names, has the configured account gateway set the new password,
// invalidates active sessions, and spends the token. The token is spent once
// the password is set rather than before, so that a password the host
// policy refuses leaves it usable with another; two requests sent with it at
// once may then both set theirs.
func (s *PasswordResetConfirmService) Create(ctx *gst.ServiceContext, req *modelemail.PasswordResetConfirmReq) (rsp *modelemail.PasswordResetConfirmRsp, err error) {
	log := s.WithContext(ctx, ctx.Phase())

	flow, err := loadEmailFlow(emailServiceContext(ctx), iamEmailFlowKindPasswordReset, req.Token)
	if err != nil {
		if errors.Is(err, errEmailFlowNotFound) || errors.Is(err, errEmailFlowExpired) {
			return &modelemail.PasswordResetConfirmRsp{
				Reset: false,
				Msg:   "invalid or expired password reset token",
			}, nil
		}
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToConsumePasswordResetFlowMsg, err)
	}
	if strings.TrimSpace(flow.UserID) == "" {
		return nil, gst.NewError(http.StatusBadRequest, passwordResetAccountIDRequiredMsg)
	}

	gateway := currentAccountGateway()
	user, err := gateway.GetByID(ctx, flow.UserID)
	if err != nil {
		if errors.Is(err, ErrAccountGatewayNotConfigured) {
			log.Errorz("email account gateway is not configured", zap.Error(err))
			return nil, newAccountGatewayNotConfiguredServiceError(err)
		}
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToLoadPasswordResetAccountMsg, err)
	}
	if err = validAccountSnapshot(user, flow.UserID); err != nil {
		log.Errorz("email account gateway returned invalid password reset account", zap.Error(err))
		return nil, newAccountGatewayInvalidAccountServiceError(err)
	}
	if normalizeAccountEmail(user.Email) != normalizeEmailScope(flow.Email) {
		return &modelemail.PasswordResetConfirmRsp{
			Reset: false,
			Msg:   "invalid or expired password reset token",
		}, nil
	}

	if err = gateway.UpdatePassword(ctx, user.ID, req.NewPassword); err != nil {
		if errors.Is(err, ErrAccountGatewayNotConfigured) {
			log.Errorz("email account gateway is not configured", zap.Error(err))
			return nil, newAccountGatewayNotConfiguredServiceError(err)
		}
		return nil, gatewayWriteError(err, failedToUpdatePasswordMsg)
	}

	gateway.InvalidateSessions(ctx, user.ID)
	if err = discardEmailFlow(emailServiceContext(ctx), iamEmailFlowKindPasswordReset, req.Token); err != nil {
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToConsumePasswordResetFlowMsg, err)
	}
	return &modelemail.PasswordResetConfirmRsp{
		Reset: true,
		Msg:   "password reset successfully",
	}, nil
}
