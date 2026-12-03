package serviceiamaccount_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/hydroan/gst"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	serviceiamaccount "github.com/hydroan/gst/internal/moduleservice/iam/account"
	"github.com/stretchr/testify/require"
)

// TestApplyEmailIdentityChangeHoldsTheAddressToTheRule pins the address an
// email identity takes, wherever one is written: an address by the rule a
// binding tag names email, of at most the 191 characters its columns keep,
// counted in characters rather than in the bytes they take.
func TestApplyEmailIdentityChangeHoldsTheAddressToTheRule(t *testing.T) {
	for _, longest := range []string{addressOfLength(191, "a"), addressOfLength(191, "名")} {
		identity := new(modeliamaccount.EmailIdentity)
		require.NoError(t, serviceiamaccount.ApplyEmailIdentityChange(identity, " "+longest+" ", time.Time{}))
		require.Equal(t, longest, identity.Email)
		require.Equal(t, strings.ToLower(longest), identity.NormalizedEmail)
	}

	for email, wantMsg := range map[string]string{
		"not-an-address":            "email must be a valid email address",
		"Sample <user@example.com>": "email must be a valid email address",
		addressOfLength(192, "a"):   "email must be at most 191 characters long",
	} {
		var refusal *gst.Error
		require.ErrorAs(t, serviceiamaccount.ApplyEmailIdentityChange(new(modeliamaccount.EmailIdentity), email, time.Time{}), &refusal, email)
		require.Equal(t, http.StatusBadRequest, refusal.Status())
		require.Equal(t, wantMsg, refusal.Msg())
	}
}

// addressOfLength returns an address of length characters, for a length from
// 134 to 196: a local part of 64 characters, all of them letter, and a domain
// of labels of at most the 63 characters a label holds.
func addressOfLength(length int, letter string) string {
	return strings.Repeat(letter, 64) + "@" + strings.Repeat("b", 63) + "." + strings.Repeat("c", length-133) + ".com"
}
