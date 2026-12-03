package iamconfig_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/moduleservice/iam/iamconfig"
	"github.com/stretchr/testify/require"
)

// TestIAMValidate pins the values the application does not start on, each
// refused with an error naming its key.
func TestIAMValidate(t *testing.T) {
	valid := iamconfig.IAM{
		SessionExpiration:   time.Hour,
		SessionUserStateTTL: time.Second,
		LoginFailureLimit:   1,
		LoginFailureWindow:  time.Millisecond,
		RootPassword:        "12345678",
	}
	require.NoError(t, valid.Validate())

	for key, unset := range map[string]func(*iamconfig.IAM){
		"session_expiration":     func(c *iamconfig.IAM) { c.SessionExpiration = 0 },
		"session_user_state_ttl": func(c *iamconfig.IAM) { c.SessionUserStateTTL = -time.Second },
		"login_failure_limit":    func(c *iamconfig.IAM) { c.LoginFailureLimit = 0 },
		"login_failure_window":   func(c *iamconfig.IAM) { c.LoginFailureWindow = 0 },
	} {
		section := valid
		unset(&section)
		require.ErrorContains(t, section.Validate(), key)
	}

	// Redis keeps the window in milliseconds.
	fraction := valid
	fraction.LoginFailureWindow = 1500 * time.Microsecond
	require.ErrorContains(t, fraction.Validate(), "login_failure_window")
}

// TestIAMEnvironmentVariablesNameTheKeys pins the constants to the keys of
// the section: every key has the constant of the environment variable it
// resolves from, and no constant is left without a key.
func TestIAMEnvironmentVariablesNameTheKeys(t *testing.T) {
	constants := []string{
		iamconfig.IAM_SESSION_EXPIRATION,
		iamconfig.IAM_SESSION_USER_STATE_TTL,
		iamconfig.IAM_LOGIN_FAILURE_LIMIT,
		iamconfig.IAM_LOGIN_FAILURE_WINDOW,
		iamconfig.IAM_ROOT_PASSWORD,
	}

	typ := reflect.TypeFor[iamconfig.IAM]()
	variables := make([]string, 0, typ.NumField())
	for field := range typ.Fields() {
		variables = append(variables, "IAM_"+strings.ToUpper(field.Tag.Get("mapstructure")))
	}
	require.ElementsMatch(t, variables, constants)
}
