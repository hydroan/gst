package serviceiamaccount_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/hydroan/gst"
	serviceiamaccount "github.com/hydroan/gst/internal/moduleservice/iam/account"
	"github.com/stretchr/testify/require"
)

// TestNormalizeUsername pins the form a username is stored and looked up in:
// the whitespace around it dropped, the whitespace within kept.
func TestNormalizeUsername(t *testing.T) {
	require.Equal(t, "sample name", serviceiamaccount.NormalizeUsername(" \tsample name\n "))
	require.Empty(t, serviceiamaccount.NormalizeUsername(" \t "))
}

// TestValidateUsername pins the rule a username is held to: there is one, and
// it holds at most the 50 characters its column keeps, counted in characters
// rather than in the bytes they take.
func TestValidateUsername(t *testing.T) {
	for name, tt := range map[string]struct {
		username string
		wantMsg  string
	}{
		"empty":                           {"", "username is required"},
		"fifty characters of three bytes": {strings.Repeat("名", 50), ""},
		"fifty-one characters":            {strings.Repeat("a", 51), "username must be at most 50 characters long"},
	} {
		t.Run(name, func(t *testing.T) {
			err := serviceiamaccount.ValidateUsername(tt.username)
			if tt.wantMsg == "" {
				require.NoError(t, err)
				return
			}
			var refusal *gst.Error
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, http.StatusBadRequest, refusal.Status())
			require.Equal(t, tt.wantMsg, refusal.Msg())
		})
	}
}
