// Package iamconfig declares the configuration of the IAM module, the section
// [iam], for the packages of the module to read.
package iamconfig

import (
	"time"

	"github.com/cockroachdb/errors"
	"github.com/hydroan/gst/config"
)

// The environment variables the keys of the section [iam] resolve from.
//
//nolint:staticcheck // ST1003: each is named after the environment variable it stands for
const (
	IAM_SESSION_EXPIRATION     = "IAM_SESSION_EXPIRATION"
	IAM_SESSION_USER_STATE_TTL = "IAM_SESSION_USER_STATE_TTL"
	IAM_LOGIN_FAILURE_LIMIT    = "IAM_LOGIN_FAILURE_LIMIT"
	IAM_LOGIN_FAILURE_WINDOW   = "IAM_LOGIN_FAILURE_WINDOW"
	IAM_ROOT_PASSWORD          = "IAM_ROOT_PASSWORD"
)

// IAM is the configuration of the module, the section [iam]. A key is what
// its environment variable sets it to, IAM_SESSION_EXPIRATION for
// session_expiration, else what the configuration file sets it to, else its
// default. The framework loads the section with the rest of the
// configuration as the application starts, and the application does not start
// on a value that does not read or that Validate refuses.
type IAM struct {
	// SessionExpiration is how long a session lasts from the login that
	// created it.
	SessionExpiration time.Duration `json:"session_expiration" mapstructure:"session_expiration" default:"8h"`
	// SessionUserStateTTL is how long a cached user state answers for the
	// user, which is how late a disabled account may still be let through.
	SessionUserStateTTL time.Duration `json:"session_user_state_ttl" mapstructure:"session_user_state_ttl" default:"30s"`
	// LoginFailureLimit is how many failed logins from one address against
	// one account refuse the next. The totals of an account and of an
	// address are a multiple of it (see lockout.go of the account package).
	LoginFailureLimit int64 `json:"login_failure_limit" mapstructure:"login_failure_limit" default:"5"`
	// LoginFailureWindow is how long a failed login stays on record.
	//
	// The window is what ends a refusal; nothing else does but a login that
	// proves the password, so a value long enough to be an outage for a user
	// who mistypes their password is the failure mode to watch for when
	// changing it.
	LoginFailureWindow time.Duration `json:"login_failure_window" mapstructure:"login_failure_window" default:"15m"`
	// RootPassword is the password the built-in root account is created
	// with the first time the deployment starts; left empty, none is
	// created (see SeedRoot of the account package).
	RootPassword string `json:"root_password" mapstructure:"root_password"`
}

// Validate holds the section to values the module can run on. The framework
// calls it once the section is loaded, and the application does not start on
// the error it returns.
func (c IAM) Validate() error {
	if c.SessionExpiration <= 0 {
		return errors.Newf("session_expiration must be greater than 0, got %s", c.SessionExpiration)
	}
	if c.SessionUserStateTTL <= 0 {
		return errors.Newf("session_user_state_ttl must be greater than 0, got %s", c.SessionUserStateTTL)
	}
	if c.LoginFailureLimit < 1 {
		return errors.Newf("login_failure_limit must be at least 1, got %d", c.LoginFailureLimit)
	}
	// Redis keeps the window in milliseconds; a fraction of one would have
	// every failure refused the count rather than rounded into it.
	if c.LoginFailureWindow <= 0 || c.LoginFailureWindow%time.Millisecond != 0 {
		return errors.Newf("login_failure_window must be a whole number of milliseconds above zero, got %s", c.LoginFailureWindow)
	}
	return nil
}

// init registers the section of the module, for the framework to load.
func init() {
	config.Register[IAM]()
}
