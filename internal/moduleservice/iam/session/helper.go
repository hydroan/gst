package serviceiamsession

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst"
	"github.com/hydroan/gst/config"
	modeliamsession "github.com/hydroan/gst/internal/modulemodel/iam/session"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	"github.com/hydroan/gst/internal/moduleservice/iam/iamconfig"
)

// ensureSessionUserActive verifies that the authenticated user can keep using
// an existing session.
func ensureSessionUserActive(targetUser *modeliamuser.User) error {
	switch targetUser.Status {
	case modeliamuser.UserStatusInactive:
		return gst.NewError(http.StatusForbidden, accountDisabledMsg)
	case modeliamuser.UserStatusLocked:
		return gst.NewError(http.StatusForbidden, accountLockedMsg)
	default:
		return nil
	}
}

// buildSessionView builds the shared response snapshot for session query
// endpoints.
func buildSessionView(sessionData modeliamsession.Session, currentSessionID string) modeliamsession.SessionView {
	sessionID := sessionData.ID
	if sessionID == "" {
		sessionID = currentSessionID
	}
	return modeliamsession.SessionView{
		ID:          sessionID,
		TenantID:    sessionData.TenantID,
		IssuedAt:    sessionData.IssuedAt,
		LastSeenAt:  sessionData.LastSeenAt,
		ExpiresAt:   sessionData.ExpiresAt,
		ClientIP:    sessionData.ClientIP,
		Platform:    sessionData.Platform,
		OS:          sessionData.OS,
		BrowserName: sessionData.BrowserName,
		IsCurrent:   sessionID == currentSessionID,
	}
}

// sessionViewActiveAt returns the timestamp used for stable session ordering.
func sessionViewActiveAt(view modeliamsession.SessionView) time.Time {
	if !view.LastSeenAt.IsZero() {
		return view.LastSeenAt
	}
	return view.IssuedAt
}

// NewSessionID returns an opaque random session identifier.
func NewSessionID() (string, error) {
	buf := make([]byte, sessionIDBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", errors.Wrap(err, "failed to generate session id")
	}
	return hex.EncodeToString(buf), nil
}

// GetSessionExpiration returns the session lifetime: the one
// SetSessionExpiration set, else session_expiration of the section [iam],
// which is 8 hours unless IAM_SESSION_EXPIRATION or the configuration file
// sets another.
func GetSessionExpiration() time.Duration {
	sessionExpirationMu.RLock()
	expiration := sessionExpiration
	sessionExpirationMu.RUnlock()

	if expiration > 0 {
		return expiration
	}
	return config.Get[iamconfig.IAM]().SessionExpiration
}

// GetSessionUserStateTTL returns how long a cached user state answers for the
// user: session_user_state_ttl of the section [iam], which is 30 seconds
// unless IAM_SESSION_USER_STATE_TTL or the configuration file sets another.
func GetSessionUserStateTTL() time.Duration {
	return config.Get[iamconfig.IAM]().SessionUserStateTTL
}

// SetSessionExpiration sets the session lifetime GetSessionExpiration answers
// with in place of the configured one. It is called while the module is
// registered, at the start, and panics on a lifetime that is not positive.
func SetSessionExpiration(expiration time.Duration) {
	if expiration <= 0 {
		panic(errors.Newf("iam: the session expiration must be greater than 0, got %s", expiration))
	}

	sessionExpirationMu.Lock()
	defer sessionExpirationMu.Unlock()
	sessionExpiration = expiration
}
