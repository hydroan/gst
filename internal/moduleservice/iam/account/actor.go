package serviceiamaccount

import (
	"net/http"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/database"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	"github.com/hydroan/gst/internal/moduleservice/iam/adminauth"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
)

// LoadActor resolves the authenticated user for the current request.
//
// IAM admin APIs use the session snapshot only as the authentication source;
// they still reload the user row from the database so status, IDs, and system
// role checks operate on the current persisted user.
func LoadActor(ctx *gst.ServiceContext) (*modeliamuser.User, error) {
	_, session, err := serviceiamsession.CurrentSession(ctx)
	if err != nil {
		return nil, gst.NewErrorWithCause(http.StatusUnauthorized, sessionInvalidMsg, err)
	}
	if session.UserID == "" {
		return nil, gst.NewError(http.StatusUnauthorized, currentUserNotFoundMsg)
	}

	actor := new(modeliamuser.User)
	if err = database.Database[*modeliamuser.User](ctx).Get(actor, session.UserID); err != nil {
		if errors.Is(err, database.ErrRecordNotFound) {
			return nil, gst.NewError(http.StatusUnauthorized, currentUserNotFoundMsg)
		}
		return nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToLoadCurrentUserMsg, err)
	}
	return actor, nil
}

// LoadActorAndTarget resolves the actor and target users used by admin actions.
//
// It intentionally does not authorize the relationship between the two users.
// Callers must pass both users to adminauth.EnsureTenantAdmin so
// target-specific rules, such as tenant membership and system-root protection,
// are evaluated in one place.
func LoadActorAndTarget(ctx *gst.ServiceContext, targetUserID string) (*modeliamuser.User, *modeliamuser.User, error) {
	actor, err := LoadActor(ctx)
	if err != nil {
		return nil, nil, err
	}

	target := new(modeliamuser.User)
	if err = database.Database[*modeliamuser.User](ctx).Get(target, targetUserID); err != nil {
		if errors.Is(err, database.ErrRecordNotFound) {
			return nil, nil, gst.NewError(http.StatusNotFound, userNotFoundMsg)
		}
		return nil, nil, gst.NewErrorWithCause(http.StatusInternalServerError, failedToLoadTargetUserMsg, err)
	}

	return actor, target, nil
}

// EnsureAdminOnUser reports whether the acting user may administer the target
// user under the IAM tenant-admin rules, returning a service error when it may
// not. System-root actors are granted globally; a tenant administrator must
// hold route permission in the current tenant and the target must belong to
// that same tenant, and system-root targets are never manageable through
// tenant-local admin APIs.
//
// This is the seam other modules use to reuse IAM authorization. Resolving
// the two users and evaluating the rules are IAM's own steps, so a caller
// states what it wants to know rather than reproducing the procedure — and
// IAM stays free to change the procedure without touching those modules.
func EnsureAdminOnUser(ctx *gst.ServiceContext, targetUserID string) error {
	actor, target, err := LoadActorAndTarget(ctx, targetUserID)
	if err != nil {
		return err
	}

	return adminauth.EnsureTenantAdmin(ctx, actor, target)
}
