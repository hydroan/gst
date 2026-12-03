package serviceiamsession_test

import (
	"testing"
	"time"

	"github.com/hydroan/gst/config"
	"github.com/hydroan/gst/internal/moduleservice/iam/iamconfig"
	serviceiamsession "github.com/hydroan/gst/internal/moduleservice/iam/session"
	"github.com/stretchr/testify/require"
)

func TestNewSessionIDGeneratesOpaqueRandomToken(t *testing.T) {
	first, err := serviceiamsession.NewSessionID()
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{64}$`, first)
	require.NotRegexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, first)

	second, err := serviceiamsession.NewSessionID()
	require.NoError(t, err)
	require.Regexp(t, `^[0-9a-f]{64}$`, second)
	require.NotEqual(t, first, second)
}

// TestIAMSectionLoadsWithItsDefaults pins what the module runs on when
// nothing sets a key: the section the framework loaded at the start of this
// test binary holds the defaults, they pass Validate, and the lifetimes the
// package answers with are the ones of the section.
func TestIAMSectionLoadsWithItsDefaults(t *testing.T) {
	section := config.Get[iamconfig.IAM]()
	require.Equal(t, iamconfig.IAM{
		SessionExpiration:   8 * time.Hour,
		SessionUserStateTTL: 30 * time.Second,
		LoginFailureLimit:   5,
		LoginFailureWindow:  15 * time.Minute,
	}, section)
	require.NoError(t, section.Validate())
	require.Equal(t, 30*time.Second, serviceiamsession.GetSessionUserStateTTL())
}

// TestSetSessionExpirationRefusesALifetimeThatIsNotPositive pins that the
// lifetime a project sets while it registers the module is one a session can
// have: zero and less stop the start rather than leave the configured one in
// force.
func TestSetSessionExpirationRefusesALifetimeThatIsNotPositive(t *testing.T) {
	for _, lifetime := range []time.Duration{0, -time.Second} {
		require.Panics(t, func() { serviceiamsession.SetSessionExpiration(lifetime) }, lifetime.String())
	}
}
