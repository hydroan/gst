package email

import (
	"net/http"
	"testing"
	"time"

	"github.com/hydroan/gst/internal/gst"
	modeliamaccount "github.com/hydroan/gst/internal/modulemodel/iam/account"
	modeliamuser "github.com/hydroan/gst/internal/modulemodel/iam/user"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"
)

func TestIAMAccountSnapshotMapsMinimalEmailAccountState(t *testing.T) {
	email := "User@Example.COM"
	verifiedAt := time.Date(2026, 3, 31, 15, 30, 0, 0, time.UTC)
	user := &modeliamuser.User{
		ID:     "user-1",
		Status: modeliamuser.UserStatusActive,
	}
	identity := &modeliamaccount.EmailIdentity{
		UserID:     user.ID,
		Email:      email,
		VerifiedAt: &verifiedAt,
	}

	snapshot := iamAccountSnapshot(user, identity)

	require.Equal(t, "user-1", snapshot.ID)
	require.Equal(t, "User@Example.COM", snapshot.Email)
	require.True(t, snapshot.Active)
	require.True(t, snapshot.EmailVerified)
}

func TestIAMAccountSnapshotMarksInactiveAccountsInactive(t *testing.T) {
	user := &modeliamuser.User{
		ID:     "user-2",
		Status: modeliamuser.UserStatusLocked,
	}

	snapshot := iamAccountSnapshot(user, nil)

	require.Equal(t, "user-2", snapshot.ID)
	require.False(t, snapshot.Active)
}

func TestApplyIAMPasswordUpdateHashesPasswordAndClearsChangeFlag(t *testing.T) {
	credential := &modeliamaccount.PasswordCredential{MustChangePassword: true}

	err := applyIAMPasswordUpdate(t.Context(), credential, "new-password-123")

	require.NoError(t, err)
	require.False(t, credential.MustChangePassword)
	require.NotEqual(t, "new-password-123", credential.PasswordHash)
	require.NoError(t, bcrypt.CompareHashAndPassword([]byte(credential.PasswordHash), []byte("new-password-123")))
}

func TestApplyIAMEmailChangeNormalizesAndMarksVerified(t *testing.T) {
	identity := new(modeliamaccount.EmailIdentity)
	changedAt := time.Date(2026, 3, 31, 15, 30, 0, 0, time.FixedZone("CST", 8*60*60))

	err := applyIAMEmailChange(identity, " New@Example.COM ", changedAt)

	require.NoError(t, err)
	require.Equal(t, "New@Example.COM", identity.Email)
	require.Equal(t, "new@example.com", identity.NormalizedEmail)
	require.NotNil(t, identity.VerifiedAt)
	require.Equal(t, changedAt.UTC(), *identity.VerifiedAt)
	require.NotNil(t, identity.LastChangedAt)
	require.Equal(t, changedAt.UTC(), *identity.LastChangedAt)
}

// TestApplyIAMUpdatesAnswerTheRefusalsOfIAM pins what the email flows answer
// a client with when IAM refuses what they hand it: the refusal IAM built, a
// service error the flows pass on as it is.
func TestApplyIAMUpdatesAnswerTheRefusalsOfIAM(t *testing.T) {
	var refusal *gst.Error
	require.ErrorAs(t, applyIAMPasswordUpdate(t.Context(), new(modeliamaccount.PasswordCredential), "1234567"), &refusal)
	require.Equal(t, http.StatusBadRequest, refusal.Status())
	require.Equal(t, "password must be at least 8 characters long", refusal.Msg())

	require.ErrorAs(t, applyIAMEmailChange(new(modeliamaccount.EmailIdentity), "not-an-address", time.Now()), &refusal)
	require.Equal(t, http.StatusBadRequest, refusal.Status())
	require.Equal(t, "email must be a valid email address", refusal.Msg())
}
